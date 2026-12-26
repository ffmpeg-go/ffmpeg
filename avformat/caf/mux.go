// Core Audio Format muxer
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

// Ported to Go from libavformat/cafenc.c in FFmpeg 9.1.

package caf

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := description
	d.Extensions = []string{"caf"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: "pcm_s16be", Tags: avformat.TagTables{tags}, OneStreamPerType: true, New: newMuxer,
	})
}

// muxer writes a CAF file.
type muxer struct {
	out    *avformat.Output
	stream *avformat.Stream

	packetSamples int64  // The number of samples in each packet, or zero if it is not constant.
	needsTable    bool   // The size or the duration of the packets is not constant.
	table         []byte // The entries of the packet table.

	data     int64 // The position of the size of the data.
	packets  int64 // The number of packets in the file.
	duration int64 // The sum of the durations in samples.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	switch s.ID {
	case avcodec.AAC, avcodec.Opus:
		return nil, fmt.Errorf("caf: muxing codec %s: %w", s.ID, avutil.ErrUnsupported)
	}
	if _, found := out.Format.Tags.Tag(s.ID); !found {
		return nil, fmt.Errorf("caf: unsupported codec %s", s.ID)
	}
	m := &muxer{out: out, stream: s, packetSamples: samplesPerPacket(&s.Parameters)}
	m.needsTable = s.BlockAlign == 0 || m.packetSamples == 0
	if m.needsTable && !out.Writer.Seekable() {
		return nil, errors.New("caf: packets with a variable size or duration are not possible if the output is not seekable")
	}
	return m, nil
}

// samplesPerPacket returns the number of samples in each packet of a stream, or zero if it is not constant.
//
// Parameters:
//   - p: the format of the stream.
func samplesPerPacket(p *avcodec.Parameters) int64 {
	channels := p.Layout.Channels
	switch p.ID {
	case "pcm_s8", "pcm_s16le", "pcm_s16be", "pcm_s24le", "pcm_s24be", "pcm_s32le", "pcm_s32be", "pcm_f32le", "pcm_f32be",
		"pcm_f64le", "pcm_f64be", "pcm_alaw", "pcm_mulaw":
		return 1
	case "mace3", "mace6":
		return 6
	case "adpcm_ima_qt":
		return 64
	case "amr_nb", "gsm", "ilbc", "qcelp":
		return 160
	case "gsm_ms":
		return 320
	case avcodec.MP1:
		return 384
	case avcodec.MP3:
		if p.FrameSize == 576 {
			return 576
		}
		return 1152
	case avcodec.MP2:
		return 1152
	case avcodec.AC3:
		return 1536
	case "qdm2", "qdmc":
		return int64(2048 * channels)
	case avcodec.ALAC:
		return 4096
	case "adpcm_ima_wav":
		if channels > 0 {
			return int64((p.BlockAlign-4*channels)*8/(4*channels) + 1)
		}
	case "adpcm_ms":
		if channels > 0 {
			return int64((p.BlockAlign-7*channels)*2/channels + 2)
		}
	}
	return 0
}

// formatFlags returns the flags of uncompressed audio. The result is zero for other codecs.
//
// Parameters:
//   - id: the codec.
func formatFlags(id avcodec.ID) uint32 {
	switch id {
	case "pcm_f32be", "pcm_f64be":
		return flagFloat
	case "pcm_s16le", "pcm_s24le", "pcm_s32le":
		return flagLittleEndian
	case "pcm_f32le", "pcm_f64le":
		return flagFloat | flagLittleEndian
	}
	return 0
}

// startChunk writes the header of a chunk.
//
// Parameters:
//   - tag: the type of the chunk.
//   - size: the number of bytes in its contents.
func (m *muxer) startChunk(tag string, size int) {
	m.out.Writer.WriteString(tag)
	m.out.Writer.Big64(uint64(size))
}

// WriteHeader writes all chunks before the data.
func (m *muxer) WriteHeader() error {
	w, s := m.out.Writer, m.stream
	tag, _ := m.out.Format.Tags.Tag(s.ID)
	w.WriteString("caff")
	w.Big16(1) // The version.
	w.Big16(0) // The flags.

	m.startChunk("desc", 32)
	w.Big64(math.Float64bits(float64(s.SampleRate)))
	w.Uint32(tag)
	w.Big32(formatFlags(s.ID))
	w.Big32(uint32(s.BlockAlign))
	w.Big32(uint32(m.packetSamples))
	w.Big32(uint32(s.Layout.Channels))
	w.Big32(uint32(s.ID.BitsPerSample()))

	if s.Layout.Mask != 0 {
		m.startChunk("chan", 12)
		w.Write(isom.AppendLayoutMask(nil, s.Layout.Mask))
	}
	m.writeCookie()

	m.out.NormalizeCreationTime()
	if count := m.out.Metadata.Len(); count > 0 {
		size := 4
		for key, value := range m.out.Metadata.All() {
			size += len(key) + len(value) + 2
		}
		m.startChunk("info", size)
		w.Big32(uint32(count))
		for key, value := range m.out.Metadata.All() {
			w.WriteString(key + "\x00" + value + "\x00")
		}
	}

	m.startChunk("data", -1) // WriteTrailer writes the correct size.
	m.data = w.Tell() - 8
	w.Big32(0) // The number of the edit.
	return nil
}

// writeCookie writes the header of the codecs that need one.
func (m *muxer) writeCookie() {
	var cookie string
	switch m.stream.ID {
	case avcodec.ALAC:
		cookie = "\x00\x00\x00\x0cfrmaalac" + string(m.stream.Extradata)
	case "amr_nb":
		// The configuration permits all modes and all changes of the mode. Each packet has one frame.
		cookie = "\x00\x00\x00\x0cfrmasamr\x00\x00\x00\x11samrFFMP\x00\x81\xFF\x00\x01"
	case "qdm2", "qdmc":
		cookie = string(m.stream.Extradata)
	default:
		return
	}
	m.startChunk("kuki", len(cookie))
	m.out.Writer.WriteString(cookie)
}

// appendLength adds a number for the packet table to a slice. Each byte has 7 bits.
//
// Parameters:
//   - dst: the slice.
//   - number: the number.
func appendLength(dst []byte, number uint32) []byte {
	for shift := 28; shift > 0; shift -= 7 {
		// As in FFmpeg, a byte is there only if it or the bytes before it are not zero.
		if top := number >> shift; top != 0 {
			dst = append(dst, byte(top)|0x80)
		}
	}
	return append(dst, byte(number&0x7F))
}

// WritePacket writes the data of a packet and adds the packet to the table.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if m.stream.BlockAlign == 0 {
		m.table = appendLength(m.table, uint32(len(p.Data)))
	}
	if m.packetSamples == 0 {
		m.table = appendLength(m.table, uint32(p.Duration))
	}
	m.packets++
	m.duration += p.Duration
	m.out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer writes the size of the data and the packet table. This is possible only if the output is seekable.
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	if !w.Seekable() {
		return nil
	}
	end := w.Tell()
	w.SeekTo(m.data)
	w.Big64(uint64(end - m.data - 8))
	w.SeekTo(end)

	valid := m.duration
	if m.packetSamples != 0 {
		valid = m.packets * m.packetSamples
	}
	remainder := uint32(max(valid-m.duration, 0))
	priming := m.stream.InitialPadding
	if !m.needsTable && priming == 0 && remainder == 0 {
		return nil
	}
	count := m.packets
	if !m.needsTable {
		count = 0
	}
	m.startChunk("pakt", 24+len(m.table))
	w.Big64(uint64(count))
	w.Big64(uint64(valid - int64(priming) - int64(remainder)))
	w.Big32(uint32(priming))
	w.Big32(remainder)
	w.Write(m.table)
	return nil
}
