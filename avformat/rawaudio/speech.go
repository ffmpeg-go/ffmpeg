// Audio of telephones and radios without a container
// Copyright (c) 2008 Vladimir Voroshilov
// Copyright (c) 2017 Tomas Härdin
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

// Ported to Go from libavformat/bit.c, codec2.c, g723_1.c, g728dec.c, g729dec.c, gsmdec.c, ilbc.c and rawenc.c in FFmpeg 9.1.

package rawaudio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

// speechRate is the sample rate of all these codecs.
const speechRate = 8000

func init() {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "g723_1", LongName: "G.723.1", Extensions: []string{"tco", "rco", "g723_1"}}, GenericIndex: true,
	}, nil, openG723)
	registerMuxer(avformat.Descriptor{Name: "g723_1", LongName: "raw G.723.1", Extensions: []string{"tco", "rco"}}, "g723_1", avformat.NewRawMuxer)

	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "g728", LongName: "raw G.728", Extensions: []string{"g728"}}, GenericIndex: true,
	}, nil, openG728)

	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "g729", LongName: "G.729 raw format demuxer", Extensions: []string{"g729"}, Options: []string{"bit_rate"},
		}, GenericIndex: true,
	}, nil, openG729)

	gsm := avformat.Descriptor{Name: "gsm", LongName: "raw GSM", Extensions: []string{"gsm"}}
	registerMuxer(gsm, "gsm", avformat.NewRawMuxer)
	gsm.Options = []string{"sample_rate"}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: gsm, GenericIndex: true}, probeGSM, openGSM)

	bit := avformat.Descriptor{Name: "bit", LongName: "G.729 BIT file format", Extensions: []string{"bit"}}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: bit}, probeBit, openBit)
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{Descriptor: bit, AudioCodec: "g729", OnlyUsualCodecs: true}, createBit)

	ilbc := avformat.Descriptor{Name: "ilbc", LongName: "iLBC storage"}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: ilbc, GenericIndex: true}, probeILBC, openILBC)
	ilbc.Extensions = []string{"lbc"}
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{Descriptor: ilbc, AudioCodec: "ilbc", OnlyUsualCodecs: true, NoTimestamps: true}, createILBC)

	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "codec2", LongName: "codec2 .c2 demuxer", Extensions: []string{"c2"}, Options: []string{"frames_per_packet"},
		}, GenericIndex: true,
	}, probeCodec2, openCodec2)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "codec2raw", LongName: "raw codec2 demuxer", Options: []string{"mode", "frames_per_packet"}},
		GenericIndex: true,
	}, nil, openRawCodec2)
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "codec2", LongName: "codec2 .c2 muxer", Extensions: []string{"c2"}},
		AudioCodec: "codec2", OnlyUsualCodecs: true, NoTimestamps: true,
	}, createCodec2)
	registerMuxer(avformat.Descriptor{Name: "codec2raw", LongName: "raw codec2 muxer"}, "codec2", avformat.NewRawMuxer)
}

// setSpeech sets the format of a stream with one channel.
//
// Parameters:
//   - f: the file.
//   - id: the codec.
func setSpeech(f *audiofile.File, id avcodec.ID) {
	f.Format.ID, f.Format.SampleRate, f.Format.Layout = id, speechRate, avutil.DefaultLayout(1)
}

func openG723(f *audiofile.File) error {
	setSpeech(f, "g723_1")
	f.AtZero = true
	f.ReadBlock = func(p *avcodec.Packet) error {
		const samples = 240
		first := f.Byte()
		size := [4]int{24, 20, 4, 1}[first&3] // The first byte tells which bit rate the frame has.
		p.Allocate(size)
		p.Data[0], p.Position, p.Duration = first, -1, samples // As in FFmpeg, the packet has no position.
		if f.Read(p.Data[1:]) < size-1 {
			return io.EOF
		}
		return f.Err()
	}
	return nil
}

func openG728(f *audiofile.File) error {
	const block, samples = 5, 20
	setSpeech(f, "g728")
	f.Format.BitRate, f.Format.BlockAlign = 16000, block
	f.ReadBlock = func(p *avcodec.Packet) error {
		err := f.ReadPacket(p, 204*block)
		p.Corrupt, p.Duration = false, int64(len(p.Data)/block*samples)
		return err
	}
	return nil
}

func openG729(f *audiofile.File) error {
	const framesPerSecond = 100
	setSpeech(f, "g729")
	switch rate := f.Options.Int("bit_rate", 8000, 0, math.MaxInt32); rate {
	case 6400, 8000:
		f.Format.BlockAlign = rate / 8 / framesPerSecond
		f.In.SetBitRate(int64(rate))
	default:
		return fmt.Errorf("the option bit_rate has the value %d, but it can only be 6400 or 8000", rate)
	}
	f.TimeBase = avutil.Rational{Num: 1, Den: framesPerSecond}
	f.ReadBlock = func(p *avcodec.Packet) error { return readFrame(f, p, f.Format.BlockAlign) }
	return nil
}

// readFrame reads a frame of a format without a header. The unit of the times is one frame, and the position gives the time.
//
// Parameters:
//   - f: the file.
//   - p: receives the packet.
//   - size: the number of bytes of each frame.
func readFrame(f *audiofile.File, p *avcodec.Packet, size int) error {
	err := f.ReadPacket(p, size)
	time := p.Position / int64(size)
	p.PTS, p.DTS, p.Duration = time, time, 1
	return err
}

const gsmBlock = 33 // The number of bytes of a frame of 160 samples.

// probeGSM examines the first bits of each frame.
//
// Parameters:
//   - start: the start of the file.
func probeGSM(start audiofile.Head) int {
	valid, invalid := 0, 0
	for i := 0; i < len(start)-32; i += gsmBlock {
		if start[i]&0xF0 == 0xD0 {
			valid++
		} else {
			invalid++
		}
	}
	if valid>>5 > invalid {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

func openGSM(f *audiofile.File) error {
	const samples = 160
	setSpeech(f, "gsm")
	rate := f.Options.Int("sample_rate", speechRate, 1, math.MaxInt32/gsmBlock)
	f.Format.SampleRate, f.Format.BitRate = rate, int64(int32(gsmBlock*8*rate)/samples)
	f.TimeBase = avutil.Rational{Num: 1, Den: speechRate / samples} // It does not depend on the sample rate.
	f.ReadBlock = func(p *avcodec.Packet) error {
		err := readFrame(f, p, gsmBlock)
		if p.DTS = avutil.NoTimestamp; err == nil && len(p.Data) < gsmBlock {
			return fmt.Errorf("a frame is too short: %w", avutil.ErrInvalidData)
		}
		return err
	}
	return nil
}

// These are the numbers with 16 bits in a BIT file.
const (
	bitSync = 0x6B21
	bitZero = 0x7F
	bitOne  = 0x81
)

// probeBit examines the start and the size of each frame.
//
// Parameters:
//   - start: the start of the file.
func probeBit(start audiofile.Head) int {
	valid := 0
	for i := 0; 2*i+3 < len(start); {
		bits := int(start.Half(binary.LittleEndian, 2*i+2))
		if start.Half(binary.LittleEndian, 2*i) != bitSync || bits != 0 && bits != 0x10 && bits != 0x40 && bits != 0x50 && bits != 0x76 {
			return 0
		}
		if bits != 0 {
			valid++
		}
		i += 2 + bits
	}
	switch {
	case valid > 10:
		return avformat.ProbeScoreMax
	case valid > 2:
		return avformat.ProbeScoreExtension - 1
	}
	return 0
}

func openBit(f *audiofile.File) error {
	const most = 10 // The number of bytes of the largest frame.
	setSpeech(f, "g729")
	f.Format.Layout, f.Format.BlockAlign, f.TimeBase = avutil.ChannelLayout{Channels: 1}, 16, avutil.Rational{Num: 1, Den: 100}
	f.ReadBlock = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		position := f.Tell()
		f.Uint16(binary.LittleEndian) // The mark of a frame.
		size := int(f.Uint16(binary.LittleEndian)) / 8
		if size > most {
			return fmt.Errorf("a frame has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		bits, err := f.Bytes(int64(16 * size)) // One number for each bit.
		if err != nil || f.EOF() {
			return fmt.Errorf("a frame is not complete: %w", avutil.ErrInvalidData)
		}
		p.Allocate(size)
		clear(p.Data)
		for i := range 8 * size {
			if binary.LittleEndian.Uint16(bits[2*i:]) == bitOne {
				p.Data[i/8] |= 0x80 >> (i % 8)
			}
		}
		p.Position, p.Duration = position, 1
		return nil
	}
	return nil
}

// createBit prepares the muxer for BIT files.
//
// Parameters:
//   - f: the file.
func createBit(f *audiofile.NewFile) error {
	const frame = 10
	if f.Stream.Layout.Channels != 1 {
		return fmt.Errorf("the format supports only 1 channel, but the stream has %d", f.Stream.Layout.Channels)
	}
	f.Stream.BitsPerCodedSample, f.Stream.BlockAlign = 16, 2
	f.Packet = func(p *avcodec.Packet) error {
		if len(p.Data) != frame {
			return fmt.Errorf("the format supports only frames of %d bytes, but the packet has %d", frame, len(p.Data))
		}
		f.Uint16(bitSync)
		f.Uint16(8 * frame)
		for i := range 8 * frame {
			bit := uint16(bitZero)
			if p.Data[i/8]&(0x80>>(i%8)) != 0 {
				bit = bitOne
			}
			f.Uint16(bit)
		}
		return nil
	}
	return nil
}

// ilbcMode is one of the two bit rates of iLBC.
type ilbcMode struct {
	header  string
	block   int // The number of bytes of a frame.
	samples int64
	bitRate int64
}

var ilbcModes = [2]ilbcMode{{"#!iLBC20\n", 38, 160, 15200}, {"#!iLBC30\n", 50, 240, 13333}}

func probeILBC(start audiofile.Head) int {
	if start.Has(0, "#!iLBC") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openILBC(f *audiofile.File) error {
	header, err := f.Bytes(9)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	setSpeech(f, "ilbc")
	f.AtZero = true
	for _, mode := range ilbcModes {
		if string(header) != mode.header {
			continue
		}
		f.Format.BlockAlign, f.Format.BitRate = mode.block, mode.bitRate
		f.ReadBlock = func(p *avcodec.Packet) error {
			err := f.ReadPacket(p, mode.block)
			if p.Duration = mode.samples; err == nil && len(p.Data) < mode.block {
				return fmt.Errorf("a frame is too short: %w", avutil.ErrInvalidData)
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
}

// createILBC prepares the muxer for iLBC files.
//
// Parameters:
//   - f: the file.
func createILBC(f *audiofile.NewFile) error {
	for _, mode := range ilbcModes {
		if f.Stream.BlockAlign == mode.block {
			f.Header = func() { f.WriteString(mode.header) }
			return nil
		}
	}
	return fmt.Errorf("the format does not support frames of %d bytes", f.Stream.BlockAlign)
}

const codec2Mark = "\xC0\xDE\xC2" // The start of a Codec 2 file.

// codec2Modes gives the samples and the bytes of a frame for each mode.
var codec2Modes = [9]struct{ samples, bytes int }{{160, 8}, {160, 6}, {320, 8}, {320, 7}, {320, 7}, {320, 6}, {320, 4}, {320, 4}, {320, 4}}

func probeCodec2(start audiofile.Head) int {
	if start.Has(0, codec2Mark+"\x00") && len(start) > 4 && start[4] >= 8 {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

func openCodec2(f *audiofile.File) error {
	header, err := f.Bytes(7)
	if err != nil {
		return err
	}
	if string(header[:3]) != codec2Mark {
		return fmt.Errorf("the file does not have the mark of Codec 2: %w", avutil.ErrInvalidData)
	}
	if header[3] != 0 {
		return fmt.Errorf("the major version %d of Codec 2 is not supported", header[3])
	}
	return setCodec2(f, header[3:])
}

func openRawCodec2(f *audiofile.File) error {
	names := map[string]int{"3200": 0, "2400": 1, "1600": 2, "1400": 3, "1300": 4, "1200": 5, "700": 6, "700B": 7, "700C": 8}
	mode := f.Options.NamedInt("mode", -1, -1, len(codec2Modes)-1, names)
	if mode < 0 {
		return fmt.Errorf("the option mode is necessary for raw Codec 2 files")
	}
	return setCodec2(f, []byte{0, 8, byte(mode), 0})
}

// setCodec2 sets the format of a Codec 2 file. The reader must be at the first frame.
//
// Parameters:
//   - f: the file.
//   - parameters: the version, the mode and the flags.
func setCodec2(f *audiofile.File, parameters []byte) error {
	if int(parameters[2]) >= len(codec2Modes) {
		return fmt.Errorf("the mode %d of Codec 2 is not known: %w", parameters[2], avutil.ErrInvalidData)
	}
	mode := codec2Modes[parameters[2]]
	setSpeech(f, "codec2")
	p := &f.Format
	p.SampleFormat, p.Extradata = avutil.SampleS16, append([]byte(nil), parameters...)
	p.FrameSize, p.BlockAlign, p.BitRate = mode.samples, mode.bytes, int64(8*speechRate*mode.bytes/mode.samples)
	size := mode.bytes * f.Options.Int("frames_per_packet", 1, 1, math.MaxInt32)
	if size > math.MaxInt32 {
		return fmt.Errorf("a packet cannot have %d bytes", size)
	}
	f.ReadBlock = func(p *avcodec.Packet) error {
		err := f.ReadPacket(p, size)
		p.Duration = int64(len(p.Data) / mode.bytes * mode.samples)
		return err
	}
	f.SeekBlock = (&avformat.PCMDemuxer{In: f.In, DataStart: f.Tell()}).Seek
	return nil
}

// createCodec2 prepares the muxer for Codec 2 files.
//
// Parameters:
//   - f: the file.
func createCodec2(f *audiofile.NewFile) error {
	const size = 4
	if len(f.Stream.Extradata) != size {
		return fmt.Errorf("the format needs %d bytes of extradata, but the stream has %d", size, len(f.Stream.Extradata))
	}
	f.Header = func() {
		f.WriteString(codec2Mark)
		f.Write(f.Stream.Extradata)
	}
	return nil
}
