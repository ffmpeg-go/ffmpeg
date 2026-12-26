// WAV muxer
// Copyright (c) 2001, 2002 Fabrice Bellard
//
// Sony Wave64 muxer
// Copyright (c) 2012 Paul B Mahol
//
// WAV muxer RF64 support
// Copyright (c) 2013 Daniel Verkamp <daniel@drv.nu>
//
// EBU Tech 3285 - Supplement 3 - Peak Envelope Chunk encoder
// Copyright (c) 2014 Georg Lippitsch <georg.lippitsch@gmx.at>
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

// Ported to Go from libavformat/wavenc.c in FFmpeg 9.1.

package wav

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// rf64Mode tells when to use the RF64 format, which has no limit for the size of a file.
type rf64Mode int

const (
	rf64Auto   rf64Mode = -1 // Only if the file becomes too large for the usual format.
	rf64Never  rf64Mode = 0
	rf64Always rf64Mode = 1
)

// ds64Size is the size of the contents of a "ds64" chunk.
const ds64Size = 28

func init() {
	d := description
	d.Extensions = []string{"wav"}
	d.Options = []string{"write_bext", "write_peak", "rf64", "peak_block_size", "peak_format", "peak_ppv"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: avcodec.PCMS16LE, OneStreamPerType: true, EqualTimes: true, New: newMuxer,
	})
}

// muxer writes a WAVE file.
type muxer struct {
	avformat.RawMuxer
	stream         *avformat.Stream
	rf64           rf64Mode
	writeBroadcast bool
	peak           *peakWriter // Nil if there is no peak chunk.
	onlyPeak       bool        // The file contains only the peak chunk.

	// These fields are positions in the file.
	data, fact, ds64 int64

	// These fields are times in samples.
	first, last, lastDuration int64
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{RawMuxer: avformat.RawMuxer{Out: out}, stream: out.Streams[0], first: math.MaxInt64}
	m.writeBroadcast = options.Bool("write_bext", false)
	m.rf64 = avutil.Choice(options, "rf64", rf64Never,
		map[string]rf64Mode{"auto": rf64Auto, "never": rf64Never, "always": rf64Always})
	peak := avutil.Choice(options, "write_peak", peakOff,
		map[string]peakMode{"off": peakOff, "on": peakOn, "only": peakOnly})
	writer := &peakWriter{
		blockSize:   options.Int("peak_block_size", 256, 0, 65536),
		valueSize:   options.Int("peak_format", 2, 1, 2),
		valuesCount: options.Int("peak_ppv", 2, 1, 2),
	}
	if options.Err() != nil {
		return nil, nil // The caller reports the error.
	}

	if m.stream.Layout.Channels <= 0 {
		return nil, errors.New("invalid number of channels")
	}
	m.onlyPeak = peak == peakOnly
	if m.onlyPeak && m.rf64 == rf64Always {
		return nil, errors.New("write_peak=only is not compatible with RF64")
	}
	if m.rf64 == rf64Auto && (m.onlyPeak || !out.Writer.Seekable()) {
		m.rf64 = rf64Never
	}
	if peak != peakOff {
		if err := writer.setFormat(&m.stream.Parameters); err != nil {
			return nil, err
		}
		m.peak = writer
	}
	m.stream.Tag, _ = avformat.TagTables{riff.AudioTags}.Tag(m.stream.ID)
	return m, nil
}

// WriteHeader writes all chunks before the samples.
func (m *muxer) WriteHeader() error {
	out, w := m.Out, m.Out.Writer
	if m.rf64 == rf64Always {
		w.WriteString("RF64")
	} else {
		w.WriteString("RIFF")
	}
	w.Uint32(math.MaxUint32)
	w.WriteString("WAVE")
	if m.rf64 == rf64Always {
		m.ds64 = m.reserve("ds64")
	}
	if !m.onlyPeak {
		start, err := m.writeFormat()
		if err != nil {
			return err
		}
		if m.rf64 == rf64Auto {
			// If the file becomes large, the chunk "ds64" replaces this chunk and "fmt ".
			m.reserve("JUNK")
			m.ds64 = start
		}
	}
	if m.stream.Tag != riff.TagPCM && w.Seekable() {
		m.fact = riff.StartChunk(w, "fact")
		w.Uint32(0)
		riff.EndChunk(w, m.fact)
	}
	if m.writeBroadcast {
		writeBroadcast(out)
	}
	m.stream.TimeBase = avutil.Rational{Num: 1, Den: m.stream.SampleRate}
	if !m.onlyPeak {
		riff.WriteInfo(out)
		m.data = riff.StartChunk(w, "data")
	}
	return nil
}

// reserve writes a chunk that has space for the sizes of a large file.
//
// Parameters:
//   - tag: the identifier of the chunk.
//
// The result is the position of the contents.
func (m *muxer) reserve(tag string) int64 {
	w := m.Out.Writer
	start := riff.StartChunk(w, tag)
	w.Zeros(ds64Size)
	riff.EndChunk(w, start)
	return start
}

// writeFormat writes the "fmt " chunk and returns the position of its contents.
func (m *muxer) writeFormat() (int64, error) {
	w := m.Out.Writer
	start := riff.StartChunk(w, "fmt ")
	if err := riff.WriteWaveHeader(m.Out.Writer, &m.stream.Parameters, riff.WaveOptions{
		Unofficial: m.Out.Strict < avutil.ComplianceNormal, Warn: m.Out.Warn,
	}); err != nil {
		return 0, err
	}
	riff.EndChunk(w, start)
	return start, nil
}

// WritePacket writes the samples in a packet.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if !m.onlyPeak {
		if err := m.RawMuxer.WritePacket(p); err != nil {
			return err
		}
	}
	if m.peak != nil {
		m.peak.add(p.Data)
	}
	m.first = min(m.first, p.PTS)
	m.last = max(m.last, p.PTS)
	m.lastDuration = p.Duration
	return nil
}

// WriteTrailer writes the peak chunk and all sizes. This is possible only if the output is seekable.
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if !w.Seekable() {
		return nil
	}
	dataSize := w.Tell() - m.data
	if !m.onlyPeak && dataSize < math.MaxUint32 {
		riff.EndChunk(w, m.data)
	}
	if m.peak != nil {
		m.peak.write(m.Out)
	}

	fileSize := w.Tell()
	large := false
	switch {
	case m.rf64 == rf64Always || m.rf64 == rf64Auto && fileSize-8 > math.MaxUint32:
		large = true
	case fileSize-8 <= math.MaxUint32:
		w.SeekTo(4)
		w.Uint32(uint32(fileSize - 8))
	default:
		m.Out.Warn(fmt.Sprintf("file size %d invalid for wav, output file will be broken; the option -rf64 auto prevents this", fileSize))
	}

	samples := int64(0)
	if m.first <= m.last {
		samples = m.last - m.first + m.lastDuration
	}
	if m.fact != 0 {
		w.SeekTo(m.fact)
		if large || m.rf64 == rf64Auto && samples > math.MaxUint32 {
			large = true
			w.Uint32(math.MaxUint32)
		} else {
			w.Uint32(uint32(samples))
		}
	}
	if large {
		if err := m.writeLargeSizes(fileSize, dataSize, samples); err != nil {
			return err
		}
	}
	w.SeekTo(fileSize)
	return nil
}

// writeLargeSizes changes the file to the RF64 format.
//
// Parameters:
//   - fileSize, dataSize: the number of bytes in the file and in the "data" chunk.
//   - samples: the number of samples in each channel.
func (m *muxer) writeLargeSizes(fileSize, dataSize, samples int64) error {
	w := m.Out.Writer
	w.SeekTo(0)
	w.WriteString("RF64")
	w.Uint32(math.MaxUint32)

	w.SeekTo(m.ds64 - 8)
	w.WriteString("ds64")
	w.Uint32(ds64Size)
	w.Uint64(uint64(fileSize - 8))
	w.Uint64(uint64(dataSize))
	w.Uint64(uint64(samples))
	w.Uint32(0) // The number of other large chunks.
	if _, err := m.writeFormat(); err != nil {
		return err
	}
	w.SeekTo(m.data - 4)
	w.Uint32(math.MaxUint32)
	return nil
}

// writeBroadcast writes a "bext" chunk from the metadata.
//
// Parameters:
//   - out: the output.
func writeBroadcast(out *avformat.Output) {
	w := out.Writer
	chunk := riff.StartChunk(w, "bext")
	for _, t := range broadcastTexts {
		text, _ := out.Metadata.Get(t.key)
		text = text[:min(len(text), t.size)]
		w.WriteString(text)
		w.Zeros(t.size - len(text))
	}
	text, _ := out.Metadata.Get("time_reference")
	reference, _ := strconv.ParseInt(text, 10, 64)
	w.Uint64(uint64(reference))
	w.Uint16(1) // The version.

	// The text of the identifier starts with "0x".
	text, _ = out.Metadata.Get("umid")
	id, _ := hex.DecodeString(strings.TrimPrefix(text, "0x"))
	id = id[:min(len(id)&^7, broadcastIDSize)]
	w.Write(id)
	w.Zeros(broadcastIDSize - len(id) + broadcastReservedSize)
	if history, found := out.Metadata.Get("coding_history"); found {
		w.WriteString(history + "\x00")
	}
	riff.EndChunk(w, chunk)
}
