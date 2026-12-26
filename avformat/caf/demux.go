// Core Audio Format demuxer
// Copyright (c) 2007 Justin Ruggles
// Copyright (c) 2009 Peter Ross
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

// Ported to Go from libavformat/cafdec.c and libavformat/caf.c in FFmpeg 9.1.

// Package caf contains the demuxer and the muxer for the Core Audio Format of Apple.
//
// A file has one audio stream and a list of chunks. If the size or the duration of the packets is not constant, the file
// also has a table with one entry for each packet. The demuxer puts this table in the index of the stream.
package caf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// description is the part that the demuxer and the muxer have in common.
var description = avformat.Descriptor{Name: "caf", LongName: "Apple CAF (Core Audio Format)"}

// tags lists the codes of the codecs. A code with a number has the letters "ms" and the number of the codec in a WAVE file.
var tags = avformat.ParseTags(`
aac: 0x20636161 aacl
ac3: ac-3
adpcm_ima_qt: ima4
adpcm_ima_wav: 0x1100736D
adpcm_ms: 0x0200736D
alac: alac
amr_nb: samr
gsm: agsm
gsm_ms: 0x3100736D
ilbc: ilbc
flac: flac
mace3: MAC3
mace6: MAC6
mp1: .mp1
mp2: .mp2
mp3: .mp3 0x5500736D
opus: opus
pcm_alaw: alaw
pcm_mulaw: ulaw
qcelp: Qclp
qdm2: QDM2
qdmc: QDMC
pcm_s8: lpcm
pcm_s16le: lpcm
pcm_s16be: lpcm
pcm_s24le: lpcm
pcm_s24be: lpcm
pcm_s32le: lpcm
pcm_s32be: lpcm
pcm_f32le: lpcm
pcm_f32be: lpcm
pcm_f64le: lpcm
pcm_f64be: lpcm`[1:])

// These are the flags of uncompressed audio.
const (
	flagFloat        = 1
	flagLittleEndian = 2
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: description, Probe: probe, Open: open})
}

// demuxer reads a CAF file.
type demuxer struct {
	in     *avformat.Input
	stream *avformat.Stream

	// These fields are zero if they are different for each packet.
	packetSize    int64
	packetSamples int64

	tableSize  int64 // The number of bytes that all packets of the packet table have.
	tableCount int64 // The number of packets in the packet table.
	remainder  int64 // The number of samples to remove from the last packet.

	dataStart int64 // Zero before the program finds the data.
	dataSize  int64 // Negative if it is not known.

	packet int64 // The number of the next packet.
	time   int64 // The time of the next packet in samples.
}

// damaged returns the error for a file that is not correct.
//
// Parameters:
//   - format, values: the message, as in [fmt.Sprintf].
func damaged(format string, values ...any) error {
	return fmt.Errorf("caf: "+format+": %w", append(values, avutil.ErrInvalidData)...)
}

// probe examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probe(start []byte) int {
	const header = "desc\x00\x00\x00\x00\x00\x00\x00\x20"
	if len(start) < 20 || string(start[:6]) != "caff\x00\x01" || string(start[8:20]) != header {
		return 0
	}
	return avformat.ProbeScoreMax
}

// open reads all chunks. If the file is not seekable, it stops at the data.
//
// Parameters:
//   - in: the input.
//   - options: the private options. There are none.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in}
	r := in.Reader
	r.Skip(8) // The identifier, the version and the flags of the file.
	if r.Tag() != "desc" || r.Big64() != 32 {
		return nil, damaged("the audio description is not at the start")
	}
	if err := d.readDescription(); err != nil {
		return nil, err
	}
	for !r.EOF() && (d.dataStart == 0 || d.dataSize >= 0 && r.Seekable()) {
		tag, size := r.Tag(), int64(r.Big64())
		if r.EOF() {
			break
		}
		start := r.Tell()
		last, err := d.readChunk(tag, size)
		if err != nil {
			return nil, err
		}
		if last {
			break
		}
		if size > 0 && r.Seekable() {
			if start > math.MaxInt64-size {
				return nil, damaged("the size of a chunk is too large")
			}
			if err := r.SeekTo(start + size); err != nil {
				return nil, err
			}
		}
	}
	if d.dataStart == 0 {
		return nil, damaged("there is no data")
	}
	if err := d.finishStream(); err != nil {
		return nil, err
	}
	if d.dataSize >= 0 {
		if err := r.SeekTo(d.dataStart); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// readDescription reads the audio description and adds the stream.
func (d *demuxer) readDescription() error {
	r := d.in.Reader
	rate := math.Float64frombits(r.Big64())
	if !(rate > 0) {
		rate = 0
	}
	p := avcodec.Parameters{Type: avcodec.Audio, SampleRate: int(min(rate, math.MaxInt32))}
	p.Tag = r.Uint32(binary.LittleEndian)
	flags := int(r.Big32())
	d.packetSize, d.packetSamples = int64(int32(r.Big32())), int64(int32(r.Big32()))
	p.BlockAlign = int(d.packetSize)
	if d.packetSamples != 1 {
		p.FrameSize = int(d.packetSamples)
	}
	p.Layout.Channels = int(int32(r.Big32()))
	p.BitsPerCodedSample = int(int32(r.Big32()))
	if d.packetSize < 0 || d.packetSamples < 0 || p.Layout.Channels < 0 {
		return damaged("the audio description is not correct")
	}
	if d.packetSize > 0 && d.packetSamples > 0 {
		p.BitRate = int64(uint64(p.SampleRate) * uint64(d.packetSize) * 8 / uint64(d.packetSamples))
	}
	if p.Tag == avformat.MakeTag("lpcm") {
		const isBig, isSigned = 2, 4 // The first of these flags has the opposite value in CAF.
		p.ID = isom.PCMFormat(p.BitsPerCodedSample, flags^flagLittleEndian|isSigned)
	} else {
		p.ID = avformat.CodecFor(tags, p.Tag)
	}
	d.stream = d.in.AddStream(p, avutil.Rational{Num: 1, Den: max(p.SampleRate, 1)})
	return nil
}

// readChunk reads the contents of one chunk.
//
// Parameters:
//   - tag, size: the type and the size of the chunk.
//
// The result last is true if the program must not read other chunks.
func (d *demuxer) readChunk(tag string, size int64) (last bool, err error) {
	r, s := d.in.Reader, d.stream
	switch tag {
	case "data":
		r.Skip(4) // The number of the edit.
		d.dataStart, d.dataSize = r.Tell(), max(size-4, -1)
		if size < 0 {
			d.dataSize = -1
		}
		if d.dataSize > math.MaxInt64-d.dataStart {
			return false, damaged("the data is too large")
		}
	case "chan":
		s.Layout, err = isom.ReadChannels(r, size, s.Layout, d.in.Detection&avformat.DetectExplode != 0, d.in.Warn)
	case "kuki":
		err = d.readCookie(size)
	case "pakt":
		err = d.readPacketTable(size)
	case "info":
		d.readInformation(size)
	default:
		d.in.Warn(fmt.Sprintf("skipping CAF chunk: %q, size %d", tag, size))
		fallthrough
	case "free":
		if size < 0 {
			if d.dataStart != 0 {
				return true, nil
			}
			return false, damaged("the size of the chunk %q is not correct", tag)
		}
	}
	return false, err
}

// readCookie reads the header of the codec, which has a different structure for each codec.
//
// Parameters:
//   - size: the size of the chunk.
func (d *demuxer) readCookie(size int64) (err error) {
	r, s := d.in.Reader, d.stream
	switch s.ID {
	case avcodec.AAC:
		start := r.Tell()
		if err := isom.ReadStreamDescriptor(r, &s.Parameters); err != nil {
			return err
		}
		left := size - (r.Tell() - start)
		if left < 0 || len(s.Extradata) == 0 || s.ID != avcodec.AAC {
			return damaged("invalid AAC magic cookie")
		}
		return r.Skip(left)
	case avcodec.ALAC:
		s.Extradata, err = readALACCookie(r, size)
	case avcodec.FLAC:
		s.Extradata, err = d.readFLACCookie(size)
	case avcodec.Opus:
		// The structure of the data is not known. Thus make a header with the usual values.
		if s.Layout.Channels > 2 {
			return fmt.Errorf("caf: multichannel Opus: %w", avutil.ErrUnsupported)
		}
		header := append([]byte("OpusHead\x01"), byte(s.Layout.Channels))
		header = binary.LittleEndian.AppendUint16(header, uint16(s.InitialPadding))
		header = binary.LittleEndian.AppendUint32(header, uint32(s.SampleRate))
		s.Extradata = append(header, 0, 0, 0) // The gain and the type of the channels.
		return r.Skip(size)
	default:
		s.Extradata, err = r.Bytes(size)
	}
	return err
}

// readALACCookie reads the header of ALAC. The result has the form that it has in a QuickTime file.
//
// Parameters:
//   - r: the reader.
//   - size: the size of the chunk.
func readALACCookie(r *avformat.Reader, size int64) ([]byte, error) {
	// The old form has two headers before the configuration. The new form has only the configuration.
	const configuration, oldPreamble, oldSize = 24, 12, 36
	if size < configuration {
		return nil, damaged("invalid ALAC magic cookie")
	}
	cookie, err := r.Bytes(size)
	switch {
	case err != nil:
		return nil, err
	case string(cookie[4:12]) != "frmaalac":
		return append([]byte("\x00\x00\x00\x24alac\x00\x00\x00\x00"), cookie[:configuration]...), nil
	case size < oldPreamble+oldSize:
		return nil, damaged("invalid ALAC magic cookie")
	}
	return cookie[oldPreamble:][:oldSize:oldSize], nil
}

// readFLACCookie reads the header of FLAC, which has the structure of a dfLa box in an MP4 file.
//
// Parameters:
//   - size: the size of the chunk.
func (d *demuxer) readFLACCookie(size int64) ([]byte, error) {
	const headerSize = 16
	if size < headerSize+flac.StreamInfoSize {
		return nil, damaged("invalid FLAC magic cookie")
	}
	cookie, err := d.in.Reader.Bytes(headerSize + flac.StreamInfoSize)
	if err != nil {
		return nil, err
	}
	// The cookie and the box have a version in the first byte. The flags follow.
	if cookie[0] != 0 || string(cookie[4:8]) != "dfLa" || cookie[8] != 0 {
		return nil, damaged("unknown FLAC magic cookie")
	}
	kind, length, last := flac.ParseBlockHeader(cookie[12:])
	if kind != flac.BlockStreamInfo || length != flac.StreamInfoSize {
		return nil, damaged("STREAMINFO must be first FLACMetadataBlock")
	}
	if !last {
		d.in.Warn("non-STREAMINFO FLACMetadataBlock(s) ignored")
	}
	return cookie[headerSize:], nil
}

// maxPackets is the largest number of packets in a packet table.
const maxPackets = math.MaxInt32 / 24

// readPacketTable reads the packet table. It gives the padding, and the size and the duration of the packets if these are
// not constant.
//
// Parameters:
//   - size: the size of the chunk.
func (d *demuxer) readPacketTable(size int64) error {
	r, s := d.in.Reader, d.stream
	start := r.Tell()
	count := int64(r.Big64())
	s.Frames = int64(r.Big64())
	priming := int64(r.Big32())
	d.remainder = int64(r.Big32())
	if count < 0 || count > maxPackets || s.Frames < 0 || math.MaxInt64-priming-d.remainder < s.Frames {
		return damaged("the header of the packet table is not correct")
	}
	d.time = -priming
	s.InitialPadding = int(int32(priming))
	s.Frames += priming + d.remainder
	if s.ID == avcodec.Opus && len(s.Extradata) > 0 {
		binary.LittleEndian.PutUint16(s.Extradata[10:], uint16(priming))
	}

	position := int64(0)
	if d.packetSize > 0 && d.packetSamples > 0 {
		if count == 0 {
			if d.dataSize < 0 {
				return damaged("the number of packets is not known")
			}
			count = d.dataSize / d.packetSize
		}
		s.Duration = d.packetSamples*count - priming
		position = d.packetSize * count
	} else {
		// value returns a constant value, or reads it from the table.
		value := func(constant int64) int64 {
			if constant != 0 {
				return constant
			}
			return int64(isom.ReadLength(r))
		}
		s.Duration = d.time
		for range count {
			if r.EOF() {
				return damaged("the packet table is not complete")
			}
			s.Entries.Add(avformat.IndexEntry{Position: position, Time: s.Duration, Key: true})
			position += value(d.packetSize)
			s.Duration += value(d.packetSamples)
		}
	}
	if s.Duration -= d.remainder; s.Duration < 0 {
		return damaged("the padding is longer than the audio")
	}
	if r.Tell()-start > size || size > math.MaxInt64-start {
		return damaged("error reading packet table")
	}
	d.tableCount, d.tableSize = count, position
	return r.SeekTo(start + size)
}

// readInformation reads the metadata.
//
// Parameters:
//   - size: the size of the chunk.
func (d *demuxer) readInformation(size int64) {
	r := d.in.Reader
	count := int64(r.Big32())
	if 3*count > size {
		return
	}
	for ; count > 0 && !r.EOF(); count-- {
		key, value := readString(r, 31), readString(r, 1023)
		if key != "" {
			d.in.Metadata.Set(key, value)
		}
	}
}

// readString reads a text that ends with a zero byte.
//
// Parameters:
//   - r: the reader.
//   - most: the largest number of bytes to keep.
func readString(r *avformat.Reader, most int) string {
	var text []byte
	for b := r.Byte(); b != 0; b = r.Byte() {
		if len(text) < most {
			text = append(text, b)
		}
	}
	return string(text)
}

// finishStream calculates the values that depend on several chunks.
func (d *demuxer) finishStream() error {
	s := d.stream
	switch {
	case d.packetSize > 0 && d.packetSamples > 0:
		if count := d.dataSize / d.packetSize; d.dataSize > 0 && count < math.MaxInt64/d.packetSamples {
			s.Frames = count * d.packetSamples
		}
	case len(s.Entries) > 0 && s.Duration > 0:
		rate := d.dataSize / s.Duration
		if s.SampleRate != 0 && rate > math.MaxInt64/int64(s.SampleRate)/8 {
			return damaged("the bit rate is too large")
		}
		s.BitRate = int64(s.SampleRate) * 8 * rate
	default:
		return damaged("missing packet table; it is required when block size or frame size are variable")
	}
	s.SetTimeBase(64, 1, int64(s.SampleRate))
	s.Start = 0
	if !s.ID.IsIntraOnly() {
		s.Parsing = avformat.ParseHeaders
	}
	return nil
}

// largestPacket is the number of bytes in a packet of uncompressed audio, and in other packets if the size of the data is
// not known.
const largestPacket = 4096

// ReadPacket reads the next packet. The first packet and the last packet can have samples that are not a part of the audio.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r, x := d.in.Reader, d.stream.Entries
	if r.EOF() {
		return io.EOF
	}
	left := int64(largestPacket)
	if d.dataSize > 0 {
		left = d.dataStart + d.dataSize - r.Tell()
		if left == 0 {
			return io.EOF
		}
		if left < 0 {
			return damaged("the position is after the data")
		}
	}

	size, samples, remainder := d.packetSize, d.packetSamples, int64(0)
	last := int64(len(x)) - 1
	switch {
	case size > 0 && samples == 1:
		size = min(largestPacket/size*size, left)
		samples = size / d.packetSize
	case last >= 0 && d.packet < last:
		next, this := x[d.packet+1], x[d.packet]
		size, samples = next.Position-this.Position, next.Time-this.Time
	case last >= 0 && d.packet == last:
		size, samples = d.tableSize-x[last].Position, d.stream.Duration-x[last].Time
		remainder = d.remainder
	case last >= 0:
		return damaged("the file has more packets than the packet table")
	case d.packet+1 == d.tableCount:
		samples -= d.remainder
		remainder = d.remainder
	}
	if size == 0 || int32(samples) == 0 || size > left {
		return damaged("the size or the duration of a packet is not correct")
	}
	if err := r.ReadPacket(p, int(size)); err != nil {
		return err
	}
	p.SkipEnd = int(remainder)
	if d.packet == 0 {
		p.SkipStart = max(d.stream.InitialPadding, 0)
	}
	p.PTS, p.DTS, p.Duration = d.time, d.time, samples
	d.packet++
	d.time += samples
	return nil
}

// errNoTime is the error for a time that is not in the file.
var errNoTime = errors.New("caf: cannot find the time in the file")

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	s := d.stream
	time = max(time, 0)
	position, packet, start := int64(0), int64(0), int64(0)
	if d.packetSize > 0 && d.packetSamples > 0 {
		number := time / d.packetSamples
		if number > math.MaxInt64/d.packetSize {
			return errNoTime
		}
		position = d.packetSize * number
		if d.dataSize > 0 {
			position = min(position, d.dataSize)
		}
		packet = position / d.packetSize
		start = d.packetSamples*packet - int64(s.InitialPadding)
	} else {
		i := s.Entries.Search(time, flags)
		if i < 0 {
			return errNoTime
		}
		packet, start, position = int64(i), s.Entries[i].Time, s.Entries[i].Position
	}
	if err := d.in.Reader.SeekTo(d.dataStart + position); err != nil {
		return err
	}
	d.packet, d.time = packet, start
	return nil
}
