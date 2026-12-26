// The demuxer and the muxer for WavPack files
// Copyright (c) 2011 Carl Eugen Hoyos
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavformat/wvdec.c, libavformat/wvenc.c and libavformat/wv.c in FFmpeg 9.1.

// Package wavpack reads and writes WavPack files, which contain lossless, lossy or DSD audio.
package wavpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

const (
	signature     = "wvpk"
	headerSize    = 32
	largestBlock  = 1 << 20
	oldestVersion = 0x402
	newestVersion = 0x410
)

// These are the flags of a block.
const (
	flagMono  = 1 << 2
	flagFirst = 1 << 11 // The first block of the channels of a packet.
	flagLast  = 1 << 12
	flagDSD   = 1 << 31
)

// sampleRates lists the usual sample rates. The code after them tells that the block contains the rate.
var sampleRates = [16]int{6000, 8000, 9600, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000, 192000, -1}

// The usual masks of the channels.
const (
	maskMono   = 4
	maskStereo = 3
)

func init() {
	d := avformat.Descriptor{Name: "wv", LongName: "WavPack"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
	d.LongName, d.Extensions = "raw WavPack", []string{"wv"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: "wavpack", OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

// block is the header of a block.
type block struct {
	size    int // The number of bytes after the header.
	version uint16
	total   uint32 // The number of samples in the file.
	first   uint32 // The number of the first sample.
	samples uint32
	flags   uint32
}

// parse reads the header of a block.
//
// Parameters:
//   - data: at least 32 bytes.
func (b *block) parse(data []byte) error {
	size := little.Uint32(data[4:])
	if string(data[:4]) != signature || size < 24 || size > largestBlock {
		return fmt.Errorf("invalid block header: %w", avutil.ErrInvalidData)
	}
	*b = block{
		size: int(size) - 24, version: little.Uint16(data[8:]), total: little.Uint32(data[12:]),
		first: little.Uint32(data[16:]), samples: little.Uint32(data[20:]), flags: little.Uint32(data[24:]),
	}
	return nil
}

// isSupported tells whether the demuxer can read a version of the format.
//
// Parameters:
//   - version: the version.
func isSupported(version uint16) bool { return version >= oldestVersion && version <= newestVersion }

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	var b block
	if len(start) <= headerSize || b.parse(start) != nil || !isSupported(b.version) {
		return 0
	}
	return avformat.ProbeScoreMax
}

// format is the format of the audio.
type format struct {
	rate, channels, bits int
	mask                 uint32
}

// demuxer reads the blocks of all channels into one packet.
type demuxer struct {
	in       *avformat.Input
	header   [headerSize]byte
	block    block
	position int64  // The position of the block.
	format   format // The format of the first block.
	started  bool   // The program read at least one packet. Before that, the header of the next block is there.
	tag      int64  // The position of the APE tag, or zero.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	d := &demuxer{in: in}
	for {
		if err := d.readHeader(); err != nil {
			return nil, err
		}
		if d.block.samples != 0 {
			break
		}
		r.Skip(int64(d.block.size))
	}
	f := &d.format
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "wavpack", Extradata: little.AppendUint16(nil, d.block.version),
		Layout: avutil.LayoutFromMask(uint64(f.mask)), SampleRate: f.rate, BitsPerCodedSample: f.bits,
	}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(f.rate))
	s.Start = 0
	if d.block.total != math.MaxUint32 {
		s.Duration = int64(d.block.total)
	}
	if r.Seekable() {
		d.tag = apetag.Read(in)
		if in.Metadata.Len() == 0 {
			id3.ReadOld(in)
		}
	}
	return d, nil
}

// readHeader reads the header of the next block and examines its format.
func (d *demuxer) readHeader() error {
	r, b := d.in.Reader, &d.block
	d.position = r.Tell()
	if d.tag != 0 && d.position >= d.tag {
		return io.EOF
	}
	if r.Read(d.header[:]) < headerSize {
		if err := r.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	if err := b.parse(d.header[:]); err != nil {
		return err
	}
	if !isSupported(b.version) {
		return fmt.Errorf("WV version %#x: %w", b.version, avutil.ErrUnsupported)
	}
	if b.samples == 0 {
		return nil // The block contains no audio.
	}

	isDSD := b.flags&flagDSD != 0
	f := format{rate: sampleRates[b.flags>>23&0xF], channels: 2, bits: int(b.flags&3+1) * 8, mask: maskStereo}
	factor := uint32(1) // The sample rate of DSD audio is a multiple of the number in the header.
	if isDSD {
		f.bits, factor = 0, 4
	}
	if b.flags&flagMono != 0 {
		f.channels, f.mask = 1, maskMono
	}
	isPart := b.flags&(flagFirst|flagLast) != flagFirst|flagLast
	if isPart {
		f.channels, f.mask = d.format.channels, d.format.mask
	}
	if (f.rate == -1 || f.channels == 0 || isDSD) && !d.started {
		if !r.Seekable() {
			return fmt.Errorf("cannot determine additional parameters: %w", avutil.ErrInvalidData)
		}
		start := r.Tell()
		if err := f.readMetadata(r, start+int64(b.size), &factor); err != nil {
			return err
		}
		if f.rate == -1 || uint64(f.rate)*uint64(factor) >= math.MaxInt32 {
			return fmt.Errorf("cannot determine custom sampling rate: %w", avutil.ErrInvalidData)
		}
		if err := r.SeekTo(start); err != nil {
			return err
		}
	}
	return d.compare(f, factor, isPart)
}

// compare keeps the format of the first block, and examines whether the format of a later block is the same.
//
// Parameters:
//   - f: the format of the block.
//   - factor: the factor for the sample rate.
//   - isPart: true if the block contains only a part of the channels.
func (d *demuxer) compare(f format, factor uint32, isPart bool) error {
	first, rate := &d.format, int(int32(uint32(f.rate)*factor))
	if first.bits == 0 {
		first.bits = f.bits
	}
	if first.channels == 0 {
		first.channels = f.channels
	}
	if first.mask == 0 {
		first.mask = f.mask
	}
	if first.rate == 0 {
		first.rate = rate
	}
	name, got, want := "", 0, 0
	switch flags := d.block.flags; {
	case flags == 0:
	case f.bits != first.bits:
		name, got, want = "bits per sample", f.bits, first.bits
	case !isPart && f.channels != first.channels:
		name, got, want = "channels", f.channels, first.channels
	case f.rate != -1 && flags&flagDSD == 0 && rate != first.rate:
		name, got, want = "sampling rate", rate, first.rate
	}
	if name != "" {
		return fmt.Errorf("the %s differ, this block: %d, header block: %d: %w", name, got, want, avutil.ErrInvalidData)
	}
	return nil
}

// These are the types of the parts in a block that change the format, and the flags of the types.
const (
	partChannels = 0x0D
	partDSD      = 0x0E
	partRate     = 0x27
	partMask     = 0x3F
	partIsOdd    = 0x40 // The last byte is not a part of the data.
	partIsLarge  = 0x80 // The size has 24 bits.
)

// readMetadata reads the parts of a block that change the format.
//
// Parameters:
//   - r: the reader.
//   - end: the end of the block.
//   - factor: the factor for the sample rate.
func (f *format) readMetadata(r *avformat.Reader, end int64, factor *uint32) error {
	for r.Tell() < end && !r.EOF() {
		id := r.Byte()
		size := 0
		if id&partIsLarge != 0 {
			size = int(r.Uint16(little)) | int(r.Byte())<<16
		} else {
			size = int(r.Byte())
		}
		size *= 2
		if id&partIsOdd != 0 {
			size--
		}
		switch id & partMask {
		case partChannels:
			if err := f.readChannels(r, size); err != nil {
				return err
			}
		case partDSD:
			if size <= 1 {
				return fmt.Errorf("invalid DSD block: %w", avutil.ErrInvalidData)
			}
			*factor = 1 << (r.Byte() & 0x1F)
			r.Skip(int64(size) - 1)
		case partRate:
			f.rate = int(r.Uint16(little)) | int(r.Byte())<<16
		default:
			r.Skip(int64(size))
		}
		if id&partIsOdd != 0 {
			r.Skip(1)
		}
	}
	return nil
}

// readChannels reads the number of channels and their mask.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
func (f *format) readChannels(r *avformat.Reader, size int) error {
	if size <= 1 || size > 7 {
		return fmt.Errorf("invalid channel info size %d: %w", size, avutil.ErrInvalidData)
	}
	f.channels = int(r.Byte())
	maskSize := size - 1
	if size >= 6 { // There are more than 255 channels.
		r.Skip(1)
		f.channels = (f.channels | int(r.Byte()&0xF)<<8) + 1
		maskSize -= 2
	}
	f.mask = 0
	for i := range maskSize {
		f.mask |= uint32(r.Byte()) << (8 * i)
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if r.EOF() {
		return io.EOF
	}
	if d.started {
		if err := d.readHeader(); err != nil {
			return err
		}
	}
	position := d.position
	for {
		p.SetBuffer(nil, append(p.Data, d.header[:]...))
		size := len(p.Data) + d.block.size
		if err := r.AppendPacket(p, d.block.size); err != nil {
			return err
		}
		if len(p.Data) < size {
			return fmt.Errorf("incomplete block: %w", avutil.ErrInvalidData)
		}
		if d.block.flags&flagLast != 0 {
			break
		}
		if err := d.readHeader(); err != nil {
			return err
		}
	}
	d.started = true
	p.Position, p.PTS = position, int64(d.block.first)
	if d.block.samples > math.MaxInt32 {
		d.in.Warn(fmt.Sprintf("Too many samples in block: %d", d.block.samples))
	} else {
		p.Duration = int64(d.block.samples)
	}
	return nil
}

// muxer writes the blocks, and a tag at the end.
type muxer struct {
	avformat.RawMuxer
	samples int64
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}}, nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	var b block
	if len(p.Data) < headerSize || b.parse(p.Data) != nil {
		return errors.New("invalid WavPack packet")
	}
	m.samples += int64(b.samples)
	return m.RawMuxer.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer]. It also writes the number of samples in the first block.
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if w.Seekable() && m.samples > 0 && m.samples < math.MaxUint32 {
		end := w.Tell()
		w.SeekTo(12)
		w.Uint32(uint32(m.samples))
		w.SeekTo(end)
	}
	apetag.Write(m.Out)
	return nil
}
