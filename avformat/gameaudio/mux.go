// Muxers for the audio files of games
// Copyright (C) 2012 James Almer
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

// Ported to Go from libavformat/alp.c, apm.c, astenc.c, kvag.c and westwood_audenc.c in FFmpeg 9.1.

package gameaudio

import (
	"errors"
	"fmt"
	"math"
	"path"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

// newFile is a file that a muxer writes.
type newFile = audiofile.NewFile

func init() {
	registerMuxer("kvag", "Simon & Schuster Interactive VAG", "adpcm_ima_ssi", []string{"vag"}, nil, createKVAG)
	registerMuxer("wsaud", "Westwood Studios audio", "adpcm_ima_ws", []string{"aud"}, nil, createAUD)
	registerMuxer("alp", "LEGO Racers ALP", "adpcm_ima_alp", []string{"tun", "pcm"}, []string{"type"}, createALP)
	registerMuxer("apm", "Ubisoft Rayman 2 APM", "adpcm_ima_apm", []string{"apm"}, nil, createAPM)
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "ast", LongName: "AST (Audio Stream)", Extensions: []string{"ast"}, Options: []string{"loopstart", "loopend"},
		},
		AudioCodec: astPCM, Tags: avformat.TagTables{{{ID: "adpcm_afc", Tag: 0}, {ID: astPCM, Tag: 1}}},
	}, createAST)
}

// registerMuxer adds a muxer for one codec.
//
// Parameters:
//   - name, longName: the names of the format.
//   - codec: the codec.
//   - extensions: the extensions of the file names.
//   - options: the names of the options.
//   - create: prepares the muxer. Refer to [audiofile.RegisterMuxer].
func registerMuxer(name, longName string, codec avcodec.ID, extensions, options []string, create func(f *newFile) error) {
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: name, LongName: longName, Extensions: extensions, Options: options},
		AudioCodec: codec, OnlyUsualCodecs: true,
	}, create)
}

// createKVAG prepares the muxer for KVAG files.
//
// Parameters:
//   - f: the file.
func createKVAG(f *newFile) error {
	const header = 14
	if err := f.LimitChannels(2); err != nil {
		return err
	}
	if err := f.MustSeek(); err != nil {
		return err
	}
	f.Header = func() {
		f.WriteString("KVAG")
		f.Uint32(0) // The size of the data.
		f.Uint32(uint32(f.Stream.SampleRate))
		f.Uint16(uint16(f.Stream.Layout.Channels - 1))
	}
	f.End = func(size int64) error {
		if size -= header; size < math.MaxUint32 {
			f.Patch(4, func() { f.Uint32(uint32(size)) })
		} else {
			f.Out.Warn("the file is too large for KVAG, thus other programs cannot read it")
		}
		return nil
	}
	return nil
}

// createAUD prepares the muxer for the AUD files of Westwood.
//
// Parameters:
//   - f: the file.
func createAUD(f *newFile) error {
	const (
		stereo      = 1
		words       = 2  // The decoded samples have 16 bits.
		compression = 99 // IMA ADPCM.
		mark        = 0xDEAF
		ratio       = 4 // Each byte has two samples of 16 bits.
	)
	size, decoded := 0, 0
	f.Header = func() {
		flags := byte(words)
		if f.Stream.Layout.Channels == 2 {
			flags |= stereo
		}
		f.Uint16(uint16(f.Stream.SampleRate))
		f.Zeros(8) // The sizes.
		f.Byte(flags)
		f.Byte(compression)
	}
	f.Packet = func(p *avcodec.Packet) error {
		n := len(p.Data)
		if n > math.MaxUint16/ratio {
			return fmt.Errorf("a packet of %d bytes is too large: %w", n, avutil.ErrInvalidData)
		}
		f.Uint16(uint16(n))
		f.Uint16(uint16(n * ratio))
		f.Uint32(mark)
		f.Write(p.Data)
		size, decoded = size+n+8, decoded+n*ratio
		return nil
	}
	f.End = func(int64) error {
		f.Patch(2, func() {
			f.Uint32(uint32(size))
			f.Uint32(uint32(decoded))
		})
		return nil
	}
	return f.MustSeek()
}

// alpType is the variant of an ALP file.
type alpType int

const (
	alpAuto alpType = iota // The file name selects the variant.
	alpMusic
	alpSound
)

// createALP prepares the muxer for ALP files.
//
// Parameters:
//   - f: the file.
func createALP(f *newFile) error {
	const musicRate, highestRate = 22050, 44100
	variant := avutil.Choice(f.Options, "type", alpAuto, map[string]alpType{"auto": alpAuto, "tun": alpMusic, "pcm": alpSound})
	if variant == alpAuto {
		if variant = alpMusic; strings.EqualFold(path.Ext(f.Out.Address), ".pcm") {
			variant = alpSound
		}
	}
	rate := f.Stream.SampleRate
	if err := f.LimitChannels(2); err != nil {
		return err
	}
	if rate > highestRate || variant == alpMusic && rate != musicRate {
		return fmt.Errorf("the format does not support the sample rate %d", rate)
	}
	f.Header = func() {
		size := uint32(8)
		if variant == alpSound {
			size += 4
		}
		f.WriteString("ALP ")
		f.Uint32(size)
		f.WriteString("ADPCM\x00\x00")
		f.Byte(byte(f.Stream.Layout.Channels))
		if variant == alpSound {
			f.Uint32(uint32(rate))
		}
	}
	return nil
}

// createAPM prepares the muxer for APM files.
//
// Parameters:
//   - f: the file.
func createAPM(f *newFile) error {
	s := f.Stream
	if err := f.LimitChannels(2); err != nil {
		return err
	}
	if s.SampleRate > math.MaxInt32/8 {
		return fmt.Errorf("the format does not support the sample rate %d", s.SampleRate)
	}
	if len(s.Extradata) != apmState {
		return fmt.Errorf("the stream does not have the state of the decoder: it has %d bytes of extradata", len(s.Extradata))
	}
	f.Header = func() {
		f.Uint16(apmCodec)
		f.Uint16(uint16(s.Layout.Channels))
		f.Uint32(uint32(s.SampleRate))
		f.Uint32(uint32(s.SampleRate * s.Layout.Channels * 2)) // It is not correct, but the original files have it.
		f.Uint16(uint16(s.BlockAlign))
		f.Uint16(uint16(s.BitsPerCodedSample))
		f.Uint32(apmHeader)
		f.WriteString("vs12")
		f.Zeros(8) // The sizes.
		f.Uint32(math.MaxUint32)
		f.Zeros(4)
		f.Write(s.Extradata)
		f.Zeros(28)
		f.WriteString("DATA")
	}
	f.End = func(size int64) error {
		if size >= math.MaxUint32 {
			return errors.New("the file is too large for APM, thus other programs cannot read it")
		}
		f.Patch(24, func() {
			f.Uint32(uint32(size))
			f.Uint32(uint32(size - 20 - apmHeader))
		})
		return nil
	}
	return f.MustSeek()
}

const astPCM avcodec.ID = "pcm_s16be_planar"

// createAST prepares the muxer for AST files.
//
// Parameters:
//   - f: the file.
func createAST(f *newFile) error {
	const header, blockHeader = 64, 32
	s := f.Stream
	loopStart, loopEnd := f.Options.Int("loopstart", -1, -1, math.MaxInt32), f.Options.Int("loopend", 0, 0, math.MaxInt32)
	if s.ID != astPCM {
		return fmt.Errorf("the muxer does not support the codec %s", s.ID)
	}
	if loopEnd > 0 && loopStart >= loopEnd {
		return errors.New("the end of the loop must be after its start")
	}
	for _, position := range []*int{&loopStart, &loopEnd} { // The options are in milliseconds.
		if *position > 0 {
			*position = *position * s.SampleRate / 1000
		}
		if *position > math.MaxUint32 {
			return fmt.Errorf("the position %d of the loop is too large", *position)
		}
	}
	f.Header = func() {
		f.WriteString("STRM")
		f.Big32(0) // The size of the file.
		f.Big16(1) // The codec.
		f.Big16(16)
		f.Big16(uint16(s.Layout.Channels))
		f.Big16(0) // It tells if there is a loop.
		f.Big32(uint32(s.SampleRate))
		f.Zeros(20) // The number of samples, the loop, and the size of the first block.
		f.Uint32(0x7F)
		f.Zeros(20)
	}
	first := 0 // The size of the first block.
	f.Packet = func(p *avcodec.Packet) error {
		size := len(p.Data) / s.Layout.Channels
		if s.Frames == 0 {
			first = size
		}
		f.WriteString("BLCK")
		f.Big32(uint32(size))
		f.Zeros(blockHeader - 8)
		f.Write(p.Data)
		return nil
	}
	f.SeekableEnd = func(size int64) error {
		samples := int((size - header - blockHeader*s.Frames) / int64(s.BlockAlign))
		if loopStart >= samples && loopStart > 0 {
			f.Out.Warn("the start of the loop is after the end of the file, thus the file has no loop")
			loopStart = -1
		}
		last := samples
		if loopEnd > 0 && loopStart >= 0 {
			if last = min(loopEnd, samples); loopEnd > samples {
				f.Out.Warn("the end of the loop is after the end of the file")
			}
		}
		f.Patch(20, func() {
			f.Big32(uint32(samples))
			f.Big32(uint32(max(loopStart, 0)))
			f.Big32(uint32(last))
			f.Big32(uint32(first))
		})
		f.Patch(4, func() { f.Big32(uint32(size - header)) })
		if loopStart >= 0 {
			f.Patch(14, func() { f.Big16(math.MaxUint16) })
		}
		return nil
	}
	return nil
}
