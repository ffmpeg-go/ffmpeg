// RIFF common functions and data
// Copyright (c) 2000 Fabrice Bellard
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

// Ported to Go from libavformat/riff.c, libavformat/riffdec.c and libavformat/riffenc.c in FFmpeg 9.1.

// Package riff contains the parts that the formats of the RIFF family have in common.
package riff

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// These are codes of codecs in a WAVE header.
const (
	TagPCM        = 0x0001
	tagFloat      = 0x0003
	tagExtensible = 0xFFFE // The code is in a longer header.
)

// waveTag connects a code in a WAVE header with a codec.
type waveTag struct {
	id  avcodec.ID
	tag uint32
}

// waveTags lists the codes for the codecs that the port has. The first codec with a code gives the default.
var waveTags = []waveTag{
	{avcodec.PCMS16LE, TagPCM},
	{avcodec.PCMU8, TagPCM},
	{avcodec.PCMS24LE, TagPCM},
	{avcodec.PCMS32LE, TagPCM},
	{avcodec.PCMS64LE, TagPCM},
	{avcodec.PCMF32LE, tagFloat},
	{avcodec.PCMF64LE, tagFloat},
	{avcodec.PCMAlaw, 0x0006},
	{avcodec.PCMMulaw, 0x0007},
	{avcodec.PCMMulaw, 0x6C75},
}

// WaveTag returns the code for a codec, or zero if a WAVE file cannot contain it.
//
// Parameters:
//   - id: the codec.
func WaveTag(id avcodec.ID) uint32 {
	for _, t := range waveTags {
		if t.id == id {
			return t.tag
		}
	}
	return 0
}

// waveCodec returns the codec for a code.
//
// Parameters:
//   - tag: the code from the header.
//   - bitsPerSample: the size of a sample from the header.
func waveCodec(tag uint32, bitsPerSample int) avcodec.ID {
	byBytes := map[int]avcodec.ID{}
	switch tag {
	case TagPCM:
		byBytes = map[int]avcodec.ID{
			1: avcodec.PCMU8, 2: avcodec.PCMS16LE, 3: avcodec.PCMS24LE, 4: avcodec.PCMS32LE, 8: avcodec.PCMS64LE,
		}
	case tagFloat:
		if bitsPerSample == 32 || bitsPerSample == 64 {
			byBytes = map[int]avcodec.ID{4: avcodec.PCMF32LE, 8: avcodec.PCMF64LE}
		}
	default:
		for _, t := range waveTags {
			if t.tag == tag {
				return t.id
			}
		}
	}
	if id, ok := byBytes[(bitsPerSample+7)/8]; ok {
		return id
	}
	return avcodec.None
}

// These are the last 12 bytes of the identifiers that contain a code in their first 4 bytes.
var extensibleBases = []string{
	"\x00\x00\x10\x00\x80\x00\x00\xAA\x00\x38\x9B\x71",
	"\x21\x07\xD3\x11\x86\x44\xC8\xC1\xCA\x00\x00\x00", // Ambisonics.
	"\x00\x00\x00\x00\x00\x00\x10\x00\x80\x00\x00\xAA", // A usual error in files.
}

// ReadWaveHeader reads the contents of a "fmt " chunk.
//
// Parameters:
//   - in: the input. Its reader is at the start of the contents.
//   - size: the number of bytes in the chunk.
//   - order: the byte order of the numbers.
func ReadWaveHeader(in *avformat.Input, size int64, order binary.ByteOrder) (avcodec.Parameters, error) {
	p := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.None}
	r := in.Reader
	if size < 14 {
		return p, fmt.Errorf("WAVE header with less than 14 bytes: %w", avutil.ErrInvalidData)
	}
	tag := uint32(r.Uint16(order))
	channels := int(r.Uint16(order))
	p.SampleRate = int(int32(r.Uint32(order)))
	p.BitRate = int64(r.Uint32(order)) * 8
	p.BlockAlign = int(r.Uint16(order))
	p.BitsPerCodedSample = 8
	if size > 14 {
		p.BitsPerCodedSample = int(r.Uint16(order))
	}
	if tag != tagExtensible {
		p.Tag = tag
		p.ID = waveCodec(tag, p.BitsPerCodedSample)
	}
	if size >= 18 {
		if order == binary.ByteOrder(binary.BigEndian) {
			return p, fmt.Errorf("extended WAVE header with big-endian numbers: %w", avutil.ErrUnsupported)
		}
		extra := int64(r.Uint16(order))
		size -= 18
		extra = min(size, extra)
		if extra >= 22 && tag == tagExtensible {
			readExtensible(in, &p)
			extra -= 22
			size -= 22
		}
		if extra > 0 {
			p.Extradata = make([]byte, extra)
			if r.Read(p.Extradata) < len(p.Extradata) {
				return p, avutil.ErrInvalidData
			}
			size -= extra
		}
		// The chunk can have unknown data at the end.
		r.Skip(size)
	}
	if p.SampleRate <= 0 {
		return p, fmt.Errorf("invalid sample rate %d: %w", p.SampleRate, avutil.ErrInvalidData)
	}
	if p.Layout.Channels != channels {
		p.Layout = avutil.ChannelLayout{Channels: channels}
	}
	if want := constantBitRate(&p); want != 0 && p.BitRate != want {
		in.Warn(fmt.Sprintf("the header gives %d bytes per second, but the other fields give %d; using the second value", p.BitRate/8, want/8))
		p.BitRate = want
	}
	return p, nil
}

// readExtensible reads the additional fields of a WAVEFORMATEXTENSIBLE header.
//
// Parameters:
//   - in: the input.
//   - p: the format that the function completes.
func readExtensible(in *avformat.Input, p *avcodec.Parameters) {
	r := in.Reader
	if valid := int(r.Uint16(binary.LittleEndian)); valid != 0 {
		p.BitsPerCodedSample = valid
	}
	p.Layout = avutil.LayoutFromMask(uint64(r.Uint32(binary.LittleEndian)))
	var subformat [16]byte
	r.Read(subformat[:])
	if slices.Contains(extensibleBases, string(subformat[4:])) {
		p.Tag = binary.LittleEndian.Uint32(subformat[:])
		p.ID = waveCodec(p.Tag, p.BitsPerCodedSample)
	} else {
		in.Warn(fmt.Sprintf("unknown WAVE subformat %x", subformat))
	}
}

// constantBitRate returns the correct bit rate, or zero if the header does not agree with a PCM codec.
//
// Parameters:
//   - p: the format from the header.
func constantBitRate(p *avcodec.Parameters) int64 {
	if p.ID.BitsPerSample() == 0 || p.Layout.Channels <= 0 || p.BlockAlign != (p.BitsPerCodedSample+7)/8*p.Layout.Channels {
		return 0
	}
	return int64(p.SampleRate) * int64(p.BlockAlign) * 8
}

// WriteWaveHeader writes the contents of a "fmt " chunk.
//
// Parameters:
//   - out: the output.
//   - p: the format of the stream. Its field Tag must contain the code of the codec.
func WriteWaveHeader(out *avformat.Output, p *avcodec.Parameters) error {
	if p.Tag == 0 || p.Tag > 0xFFFF {
		return fmt.Errorf("codec %s not supported in WAVE format", p.ID)
	}
	w := out.Writer
	sampleBits := p.ID.BitsPerSample()
	if p.BitsPerCodedSample != 0 && p.BitsPerCodedSample != sampleBits {
		out.Warn(fmt.Sprintf("the stream has %d bits for each sample, but the header gives %d", p.BitsPerCodedSample, sampleBits))
	}
	blockAlign := p.BlockAlign
	if blockAlign == 0 {
		blockAlign = sampleBits * p.Layout.Channels / 8
	}
	byteRate := p.BitRate / 8
	switch p.ID {
	case avcodec.PCMU8, avcodec.PCMS16LE, avcodec.PCMS24LE, avcodec.PCMS32LE, avcodec.PCMF32LE, avcodec.PCMF64LE:
		byteRate = int64(p.SampleRate) * int64(blockAlign)
	}
	// A short header is sufficient for the usual mono and stereo formats.
	usualLayout := p.Layout.Mask == 0 || p.Layout == avutil.Mono || p.Layout == avutil.Stereo
	extensible := !usualLayout || p.SampleRate > 48000 || sampleBits > 16 && p.Tag != tagFloat

	tag := uint16(p.Tag)
	if extensible {
		tag = tagExtensible
	}
	w.Uint16(tag)
	w.Uint16(uint16(p.Layout.Channels))
	w.Uint32(uint32(p.SampleRate))
	w.Uint32(uint32(byteRate))
	w.Uint16(uint16(blockAlign))
	w.Uint16(uint16(sampleBits))
	if extensible {
		w.Uint16(uint16(len(p.Extradata) + 22))
		w.Uint16(uint16(sampleBits))
		mask := uint32(0)
		if bits.Len64(p.Layout.Mask) <= 18 { // The standard has 18 loudspeakers.
			mask = uint32(p.Layout.Mask)
		}
		w.Uint32(mask)
		w.Uint32(p.Tag)
		w.WriteString(extensibleBases[0])
	} else if p.Tag != TagPCM || len(p.Extradata) > 0 {
		w.Uint16(uint16(len(p.Extradata)))
	}
	w.Write(p.Extradata)
	if len(p.Extradata)%2 != 0 {
		w.Zeros(1)
	}
	return nil
}

// StartChunk writes the header of a chunk. The result is the position of the contents.
//
// Parameters:
//   - w: the writer.
//   - tag: the identifier, which has 4 characters.
func StartChunk(w *avformat.Writer, tag string) int64 {
	w.WriteString(tag)
	w.Uint32(math.MaxUint32) // This shows that the size is not known.
	return w.Tell()
}

// EndChunk writes the size of a chunk into its header. It makes the total size even.
//
// Parameters:
//   - w: the writer, at the end of the contents.
//   - start: the result of [StartChunk].
func EndChunk(w *avformat.Writer, start int64) {
	end := w.Tell()
	if end%2 != 0 {
		w.Zeros(1)
	}
	next := w.Tell()
	w.SeekTo(start - 4)
	w.Uint32(uint32(end - start))
	w.SeekTo(next)
}
