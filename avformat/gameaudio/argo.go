// Files of the games of Argonaut
// Copyright (C) 2020 Zane van Iperen (zane@zanevaniperen.com)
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

// Ported to Go from libavformat/argo_asf.c, argo_brp.c and argo_cvg.c in FFmpeg 9.1.

package gameaudio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	argoCodec       avcodec.ID = "adpcm_argo"
	argoFileHeader             = 24 // The size of the header of an ASF file.
	argoChunkHeader            = 20 // The size of the header of a chunk.
	argoSamples                = 32 // The number of samples of a block.
	argoName                   = 8  // The largest number of letters of a title.
	argoBlocks                 = 32 // The number of blocks in a packet.
)

// These are the flags of a chunk.
const (
	argoWords  = 1 << 0 // The decoded samples have 16 bits.
	argoStereo = 1 << 1
	argoAlways = 1<<2 | 1<<3
)

func init() {
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "argo_asf", LongName: "Argonaut Games ASF"}}, probeArgoASF, openArgoASF)
	registerMuxer("argo_asf", "Argonaut Games ASF", argoCodec, nil, []string{"version_major", "version_minor", "name"}, createArgoASF)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "argo_cvg", LongName: "Argonaut Games CVG"}, ProbeFile: probeCVG,
	}, nil, openCVG)
	registerMuxer("argo_cvg", "Argonaut Games CVG", "adpcm_psx", []string{"cvg"}, []string{"skip_rate_check", "loop", "reverb"}, createCVG)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "argo_brp", LongName: "Argonaut Games BRP"},
		Probe: func(start []byte) int {
			if head(start).Has(0, "BRPP") {
				return avformat.ProbeScoreExtension + 1
			}
			return 0
		},
		Open: openBRP,
	})
}

// argoFile is the header of an ASF file. BRP files also contain it.
type argoFile struct {
	major, minor uint16 // The version.
	chunks       uint32
	start        int64 // The position of the first chunk.
	title        string
}

// parseArgoFile reads the header of an ASF file.
//
// Parameters:
//   - data: the header.
func parseArgoFile(data []byte) (h argoFile, err error) {
	title, _, _ := strings.Cut(string(data[16:argoFileHeader]), "\x00")
	h = argoFile{little.Uint16(data[4:]), little.Uint16(data[6:]), little.Uint32(data[8:]), int64(little.Uint32(data[12:])), title}
	if string(data[:4]) != "ASF\x00" || h.chunks == 0 || h.start < argoFileHeader {
		err = fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	return h, err
}

// argoChunk is the header of a chunk.
type argoChunk struct {
	blocks, samples uint32
	unknown1        uint32
	rate, unknown2  uint16
	flags           uint32
}

// readArgoChunk reads the header of a chunk.
//
// Parameters:
//   - r: the reader.
func readArgoChunk(r *avformat.Reader) (c argoChunk, err error) {
	data, err := r.Bytes(argoChunkHeader)
	if err != nil {
		return c, fmt.Errorf("the header of a chunk is too short: %w", avutil.ErrInvalidData)
	}
	return argoChunk{
		little.Uint32(data), little.Uint32(data[4:]), little.Uint32(data[8:]), little.Uint16(data[12:]), little.Uint16(data[14:]), little.Uint32(data[16:]),
	}, nil
}

// format returns the format of the stream.
//
// Parameters:
//   - h: the header of the file.
func (c *argoChunk) format(h *argoFile) (p avcodec.Parameters, err error) {
	if c.samples != argoSamples {
		return p, fmt.Errorf("a block has %d samples: %w", c.samples, avutil.ErrInvalidData)
	}
	if c.flags&^argoStereo != argoAlways|argoWords {
		return p, fmt.Errorf("the flags %#08x are not supported", c.flags)
	}
	p = avcodec.Parameters{
		Type: avcodec.Audio, ID: argoCodec, SampleFormat: avutil.SampleS16Planar, SampleRate: int(c.rate),
		Layout: oneOrTwo(c.flags&argoStereo != 0), BitsPerCodedSample: 4,
	}
	if h.major == 1 && h.minor == 1 {
		p.SampleRate = 22050 // The header always has 44100.
	}
	channels := p.Layout.Channels
	p.BlockAlign, p.BitRate = channels*(1+argoSamples/2), int64(4*channels*p.SampleRate)
	return p, nil
}

func probeArgoASF(start head) int {
	if !start.Has(0, "ASF\x00") {
		return 0
	}
	switch start.Number(big, 4) {
	case 0x01000100, 0x01000200, 0x02000100: // The versions 1.1, 1.2 and 2.1.
		return avformat.ProbeScoreExtension + 1
	}
	return avformat.ProbeScoreExtension / 2
}

func openArgoASF(f *file) error {
	data, err := f.Bytes(argoFileHeader)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	h, err := parseArgoFile(data)
	if err != nil {
		return err
	}
	if h.chunks != 1 {
		return fmt.Errorf("the file has %d chunks: %w", h.chunks, avutil.ErrInvalidData)
	}
	f.Skip(h.start - argoFileHeader)
	chunk, err := readArgoChunk(f.Reader)
	if err != nil {
		return err
	}
	if f.Format, err = chunk.format(&h); err != nil {
		return err
	}
	f.In.Metadata.Set("title", h.title)
	f.AtZero, f.Duration, f.Frames = true, int64(chunk.blocks*argoSamples), int64(chunk.blocks)
	f.readBlocks(chunk.blocks, argoSamples, func(time int64) (uint32, error) {
		block := uint32(time / argoSamples)
		if block >= chunk.blocks {
			return 0, errors.New("the time is after the end of the file")
		}
		return block, nil
	})
	return nil
}

// readBlocks sets the functions that read blocks and go to a block. The reader must be at the first block.
//
// Parameters:
//   - count: the number of blocks.
//   - samples: the number of samples of a block.
//   - find: returns the block for a time.
func (f *file) readBlocks(count, samples uint32, find func(time int64) (uint32, error)) {
	start, done := f.Tell(), uint32(0)
	f.ReadBlock = func(p *avcodec.Packet) error {
		if done >= count {
			return io.EOF
		}
		size := f.Format.BlockAlign
		if err := f.ReadPacket(p, size*int(min(argoBlocks, count-done))); err != nil {
			return err
		}
		if len(p.Data)%size != 0 {
			return fmt.Errorf("the last block is too short: %w", avutil.ErrInvalidData)
		}
		blocks := uint32(len(p.Data) / size)
		p.Duration, p.PTS, p.Corrupt = int64(samples*blocks), int64(done*samples), false
		done += blocks
		return nil
	}
	f.SeekBlock = func(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
		block, err := find(time)
		if err != nil {
			return err
		}
		if err = f.SeekTo(start + int64(block)*int64(f.Format.BlockAlign)); err == nil {
			done = block
		}
		return err
	}
}

// createArgoASF prepares the muxer for ASF files.
//
// Parameters:
//   - f: the file.
func createArgoASF(f *newFile) error {
	s := f.Stream
	major, minor := f.Options.Int("version_major", 2, 0, math.MaxUint16), f.Options.Int("version_minor", 1, 0, math.MaxUint16)
	title := f.Options.String("name", "")
	if title == "" {
		if title, _ = f.Out.Metadata.Get("title"); title == "" {
			title = path.Base(f.Out.Address)
			title = strings.TrimSuffix(title, path.Ext(title))
		}
	}
	old := major == 1 && minor == 1
	if old && s.SampleRate != 22050 || s.SampleRate > math.MaxUint16 {
		return fmt.Errorf("the version %d.%d of the format does not support the sample rate %d", major, minor, s.SampleRate)
	}
	if err := f.LimitChannels(2); err != nil {
		return err
	}
	if s.BlockAlign != (1+argoSamples/2)*s.Layout.Channels {
		return fmt.Errorf("the format does not support blocks of %d bytes", s.BlockAlign)
	}
	f.Header = func() {
		rate, flags := uint16(s.SampleRate), uint32(argoWords|argoAlways)
		if old {
			rate = 44100
		}
		if s.Layout.Channels == 2 {
			flags |= argoStereo
		}
		f.WriteString("ASF\x00")
		f.Uint16(uint16(major))
		f.Uint16(uint16(minor))
		f.Uint32(1) // The number of chunks.
		f.Uint32(argoFileHeader)
		var name [argoName]byte
		copy(name[:], title)
		f.Write(name[:])
		f.Uint32(0) // The number of blocks.
		f.Uint32(argoSamples)
		f.Uint32(0)
		f.Uint16(rate)
		f.Uint16(math.MaxUint16)
		f.Uint32(flags)
	}
	blocks := 0
	f.Packet = func(p *avcodec.Packet) error {
		if len(p.Data)%s.BlockAlign != 0 || blocks+len(p.Data)/s.BlockAlign > math.MaxUint32 {
			return fmt.Errorf("a packet has %d bytes after %d blocks: %w", len(p.Data), blocks, avutil.ErrInvalidData)
		}
		blocks += len(p.Data) / s.BlockAlign
		f.Write(p.Data)
		return nil
	}
	f.End = func(int64) error {
		f.Patch(argoFileHeader, func() { f.Uint32(uint32(blocks)) })
		return nil
	}
	return f.MustSeek()
}

const cvgHeader = 12 // The size of the header of a CVG file.

// probeCVG examines a header without a mark. Thus the extension of the name is necessary.
//
// Parameters:
//   - name: the name of the file.
//   - start: the start of the file.
func probeCVG(name string, start []byte) int {
	if !strings.EqualFold(path.Ext(name), ".cvg") || len(start) < cvgHeader || little.Uint32(start) < 8 ||
		little.Uint32(start[4:]) > 1 || little.Uint32(start[8:]) > 1 {
		return 0
	}
	return avformat.ProbeScoreMax/4 + 1
}

// cvgFile contains the values that identify a CVG file.
type cvgFile struct{ size, loop, reverb, checksum uint32 }

// cvgRates gives the sample rates of the files that do not have the usual sample rate.
var cvgRates = map[string]struct {
	cvgFile
	rate int
}{
	"CRYS.CVG":     {cvgFile{23592, 0, 1, 2495499}, 88200},
	"REDCRY88.CVG": {cvgFile{38280, 0, 1, 4134848}, 88200},
	"DANLOOP1.CVG": {cvgFile{54744, 1, 0, 5684641}, 37800},
	"PICKUP88.CVG": {cvgFile{12904, 0, 1, 1348091}, 48000},
	"SELECT1.CVG":  {cvgFile{5080, 0, 1, 549987}, 44100},
}

func openCVG(f *file) error {
	data, err := f.Bytes(cvgHeader)
	if err != nil || little.Uint32(data) < 8 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	h := cvgFile{size: little.Uint32(data), loop: little.Uint32(data[4:]), reverb: little.Uint32(data[8:])}
	if f.Seekable() {
		if err := f.SeekTo(int64(h.size + 4)); err != nil {
			return err
		}
		sum, err := f.Bytes(4)
		if err != nil {
			return fmt.Errorf("the file has no checksum: %w", avutil.ErrInvalidData)
		}
		h.checksum = little.Uint32(sum)
		if err := f.SeekTo(cvgHeader); err != nil {
			return err
		}
	}
	for _, tag := range []struct {
		name  string
		value uint32
	}{{"loop", h.loop}, {"reverb", h.reverb}, {"checksum", h.checksum}} {
		f.Metadata.Set(tag.name, strconv.Itoa(int(int32(tag.value))))
	}
	p := &f.Format
	p.ID, p.SampleRate, p.Layout, p.BitsPerCodedSample, p.BlockAlign = "adpcm_psx", 22050, avutil.DefaultLayout(1), 4, psxBlock
	if special, found := cvgRates[strings.ToUpper(path.Base(f.In.Address))]; found && special.cvgFile == h {
		p.SampleRate = special.rate
	}
	p.BitRate = int64(4 * p.SampleRate)
	blocks := (h.size - 8) / psxBlock
	f.AtZero, f.Duration, f.Frames = true, int64(blocks*psxSamples), int64(blocks)
	f.readBlocks(blocks, psxSamples, func(time int64) (uint32, error) {
		if time != 0 {
			return 0, errors.New("the demuxer can only go to the start of the file")
		}
		return 0, nil
	})
	return nil
}

// createCVG prepares the muxer for CVG files.
//
// Parameters:
//   - f: the file.
func createCVG(f *newFile) error {
	anyRate := f.Options.Bool("skip_rate_check", false)
	loop, reverb := f.Options.Bool("loop", false), f.Options.Bool("reverb", true)
	if s := f.Stream; s.Layout.Channels != 1 || s.BlockAlign != psxBlock || !anyRate && s.SampleRate != 22050 {
		return fmt.Errorf("the format does not support %d channels, the sample rate %d and blocks of %d bytes", s.Layout.Channels, s.SampleRate, s.BlockAlign)
	}
	size, checksum := 8, uint32(0)
	f.Header = func() {
		f.Uint32(0) // The size.
		for _, flag := range []bool{loop, reverb} {
			value := uint32(0)
			if flag {
				value = 1
			}
			checksum += value
			f.Uint32(value)
		}
	}
	f.Packet = func(p *avcodec.Packet) error {
		if len(p.Data)%psxBlock != 0 {
			return fmt.Errorf("a packet has %d bytes: %w", len(p.Data), avutil.ErrInvalidData)
		}
		if f.Write(p.Data); size+len(p.Data) > math.MaxUint32 {
			return fmt.Errorf("the file is too large: %w", avutil.ErrInvalidData)
		}
		size += len(p.Data)
		for _, b := range p.Data {
			checksum += uint32(b)
		}
		return nil
	}
	f.End = func(int64) error {
		for _, b := range binary.LittleEndian.AppendUint32(nil, uint32(size)) {
			checksum += uint32(b)
		}
		f.Uint32(checksum)
		f.Patch(0, func() { f.Uint32(uint32(size)) })
		return nil
	}
	return f.MustSeek()
}

// brpStream is a stream of a BRP file.
type brpStream struct {
	*avformat.Stream
	codec  string // The four letters in the file.
	frames uint32 // The number of pictures.
}

// brpDemuxer reads BRP files. They contain video, audio with the format of ASF files, and masks.
type brpDemuxer struct {
	in      *avformat.Input
	streams []brpStream
	audio   int       // The position of the audio stream, or -1.
	chunk   argoChunk // The first chunk of the audio.
}

func openBRP(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const most = 32 // The largest number of streams.
	r := in.Reader
	header, err := r.Bytes(12)
	if err != nil || string(header[:4]) != "BRPP" {
		return nil, fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	count := little.Uint32(header[4:])
	if count > most {
		return nil, fmt.Errorf("%d streams are not supported", count)
	}
	d := &brpDemuxer{in: in, audio: -1}
	var file argoFile
	for i := range count {
		if err := d.openStream(int(i), &file); err != nil {
			return nil, fmt.Errorf("stream %d: %w", i, err)
		}
	}
	if d.audio >= 0 {
		start := r.Tell()
		if err := d.findAudio(&file); err != nil {
			return nil, err
		}
		if err := r.SeekTo(start); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// openStream reads the header of a stream.
//
// Parameters:
//   - number: the position of the stream.
//   - file: receives the header of the audio.
func (d *brpDemuxer) openStream(number int, file *argoFile) error {
	r := d.in.Reader
	header, err := r.Bytes(20)
	if err != nil || little.Uint32(header[4:]) != uint32(number) {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	code, size := string(header[:4]), int64(little.Uint32(header[16:]))
	s := d.in.AddStream(avcodec.Parameters{BitRate: int64(int32(little.Uint32(header[12:]) * 8))}, avutil.Rational{Num: 1, Den: 1000})
	s.Duration = int64(little.Uint32(header[8:]))
	stream := brpStream{Stream: s, codec: code}
	defer func() { d.streams = append(d.streams, stream) }()
	wanted := map[string]int64{"BVID": 16, "BASF": argoFileHeader, "MASK": 12}[code]
	if wanted == 0 {
		d.in.Warn(fmt.Sprintf("the codec %q is not known", code))
		return r.Skip(size)
	}
	if size != wanted {
		return fmt.Errorf("the parameters of the codec %s have %d bytes: %w", code, size, avutil.ErrInvalidData)
	}
	data, err := r.Bytes(size)
	if err != nil {
		return err
	}
	stream.frames = little.Uint32(data)
	switch code {
	case "BVID":
		s.Type, s.ID = avcodec.Video, "argo"
		width, height, depth := little.Uint32(data[4:]), little.Uint32(data[8:]), little.Uint32(data[12:])
		if stream.frames == 0 || width > math.MaxUint16 || height > math.MaxUint16 || depth > 24 || depth%8 != 0 {
			return fmt.Errorf("the size %dx%dx%d is not correct: %w", width, height, depth, avutil.ErrInvalidData)
		}
		s.Width, s.Height, s.BitsPerCodedSample = int(width), int(height), int(depth)
	case "BASF":
		if d.audio >= 0 {
			return errors.New("two audio streams are not supported")
		}
		s.Type, s.ID, d.audio = avcodec.Audio, argoCodec, number
		if *file, err = parseArgoFile(data); err != nil {
			return err
		}
		stream.frames = file.chunks
	case "MASK":
		s.Type = avcodec.Data
	}
	s.Frames = int64(stream.frames)
	return nil
}

// brpBlock is the header of a block. The number of the stream is -1 at the end of the file.
type brpBlock struct {
	stream      int32
	start, size uint32 // The time is in milliseconds.
}

// readHeader reads the header of a block.
func (d *brpDemuxer) readHeader() (b brpBlock, err error) {
	data, err := d.in.Reader.Bytes(12)
	if err != nil {
		return b, err
	}
	return brpBlock{int32(little.Uint32(data)), little.Uint32(data[4:]), little.Uint32(data[8:])}, nil
}

// findAudio reads the header of the first audio chunk, because it contains the format of the stream.
//
// Parameters:
//   - file: the header of the audio.
func (d *brpDemuxer) findAudio(file *argoFile) error {
	const most = 10 // The number of blocks to examine.
	for i := range most {
		b, err := d.readHeader()
		if err != nil {
			return err
		}
		if b.stream == -1 {
			return nil // The file can still have a correct video stream.
		}
		if b.stream != int32(d.audio) {
			if err := d.in.Reader.Skip(int64(b.size)); err != nil {
				return err
			}
			continue
		}
		if b.size < argoChunkHeader {
			return fmt.Errorf("an audio block has %d bytes: %w", b.size, avutil.ErrInvalidData)
		}
		if d.chunk, err = readArgoChunk(d.in.Reader); err != nil {
			return err
		}
		if i != 0 && file.major == 1 && file.minor == 1 {
			file.minor = 2 // The sample rate in the header is correct if the first block is not audio.
		}
		s := d.streams[d.audio]
		if s.Parameters, err = d.chunk.format(file); err != nil {
			return err
		}
		rate := int64(s.SampleRate)
		s.SetTimeBase(64, 1, rate)
		s.Start = avutil.Rescale(int64(b.start), rate, 1000, avutil.RoundUp)
		s.Duration = avutil.Rescale(s.Duration, rate, 1000, avutil.RoundUp)
		if file.chunks == 1 {
			s.Frames = int64(d.chunk.blocks)
		}
		return nil
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *brpDemuxer) ReadPacket(p *avcodec.Packet) error {
	b, err := d.readHeader()
	if err != nil {
		return err
	}
	if b.stream == -1 {
		return io.EOF
	}
	if b.stream < 0 || int(b.stream) >= len(d.streams) {
		return fmt.Errorf("there is no stream %d: %w", b.stream, avutil.ErrInvalidData)
	}
	s := d.streams[b.stream]
	time, duration := int64(b.start), int64(0)
	switch {
	case int(b.stream) == d.audio:
		c, err := readArgoChunk(d.in.Reader)
		if err != nil {
			return err
		}
		if b.size < argoChunkHeader || c.rate != d.chunk.rate || c.flags != d.chunk.flags || c.unknown1 != d.chunk.unknown1 || c.unknown2 != d.chunk.unknown2 {
			return fmt.Errorf("the format of the audio changed: %w", avutil.ErrInvalidData)
		}
		b.size -= argoChunkHeader
		duration = int64(int32(c.samples * c.blocks))
		if c.rate != 0 {
			time = avutil.Rescale(time, int64(c.rate), 1000, avutil.RoundUp)
		}
	case s.codec == "BVID":
		duration = avutil.Rescale(1, s.Duration, int64(s.frames), avutil.RoundUp)
	}
	if err := d.in.Reader.ReadPacket(p, int(int32(b.size))); err != nil {
		return err
	}
	if len(p.Data) != int(b.size) {
		return fmt.Errorf("a block is too short: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS, p.Duration = int(b.stream), time, duration
	return nil
}
