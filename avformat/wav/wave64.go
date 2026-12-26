// The demuxer and the muxer for Wave64 files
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

// Ported to Go from libavformat/wavdec.c, libavformat/wavenc.c and libavformat/w64.c in FFmpeg 9.1.

package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of the chunks. The size of a chunk includes its header, and the next chunk starts at a multiple of 8.
const (
	guidTail   = "\xF3\xAC\xD3\x11\x8C\xD1\x00\xC0\x4F\x8E\xDB\x8A"
	guidRiff   = "riff\x2E\x91\xCF\x11\xA5\xD6\x28\xDB\x04\xC1\x00\x00"
	guidWave   = "wave" + guidTail
	guidFormat = "fmt " + guidTail
	guidFact   = "fact" + guidTail
	guidData   = "data" + guidTail
	guidList   = "\xBC\x94\x5F\x92\x5A\x52\xD2\x11\x86\xDC\x00\xC0\x4F\x8E\xDB\x8A"

	guidSize   = 16
	headerSize = guidSize + 8 // The header of a chunk.

	maxChannels64 = 512 // FFmpeg examines the size of the blocks only if there are fewer channels.
)

func init() {
	d := avformat.Descriptor{Name: "w64", LongName: "Sony Wave64"}
	muxer := avformat.MuxerDescriptor{Descriptor: d, AudioCodec: avcodec.PCMS16LE, OneStreamPerType: true, EqualTimes: true, New: newMuxer64}
	muxer.Extensions = []string{"w64"}
	avformat.RegisterMuxer(&muxer)
	d.Options = []string{"max_size"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe64, Open: open64})
}

// align returns the start of the next chunk.
//
// Parameters:
//   - size: the end of a chunk.
func align(size int64) int64 { return (size + 7) &^ 7 }

// probe64 examines the start of a Wave64 file. Refer to [avformat.DemuxerDescriptor].
func probe64(start []byte) int {
	if len(start) > 40 && string(start[:guidSize]) == guidRiff && string(start[headerSize:headerSize+guidSize]) == guidWave {
		return avformat.ProbeScoreMax
	}
	return 0
}

// open64 reads the chunks of a Wave64 file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open64(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	d := &demuxer{order: binary.LittleEndian}
	d.next = nextData64
	packetSize := options.Int("max_size", 0, 0, 1<<22)
	if string(r.Next(guidSize)) != guidRiff || int64(r.Uint64(d.order)) < 2*guidSize+3*8+guidSize {
		return nil, avutil.ErrInvalidData
	}
	if string(r.Next(guidSize)) != guidWave {
		return nil, fmt.Errorf("could not find wave guid: %w", avutil.ErrInvalidData)
	}
	d.stream = in.AddStream(avcodec.Parameters{}, avutil.Rational{Num: 1, Den: 90000})
	for {
		guid := string(r.Next(guidSize))
		size := int64(r.Uint64(d.order))
		if len(guid) != guidSize {
			break
		}
		if size <= headerSize || math.MaxInt64-size-7 < r.Tell() {
			if d.dataStart != 0 {
				break
			}
			return nil, avutil.ErrInvalidData
		}
		end := r.Tell() + align(size) - headerSize
		if err := d.readChunk64(in, guid, size-headerSize, end); err == errCompleteHeader {
			break
		} else if err != nil {
			return nil, err
		}
		if guid == guidData {
			end = d.dataEnd // As in FFmpeg, the next chunk is not at a multiple of 8.
		}
		r.Skip(end - r.Tell())
	}
	if d.dataStart == 0 {
		return nil, io.EOF
	}
	in.Metadata.ToGeneric(broadcastNames)
	in.Metadata.ToGeneric(riff.InfoNames)
	d.probeSamples()
	d.stream.Parsing = avformat.ParseRaw
	if err := r.SeekTo(d.dataStart); err != nil {
		return nil, err
	}
	d.findBursts(r)
	d.startSamples(in, packetSize)
	return d, options.Err()
}

// errCompleteHeader tells that the samples of a file without random access start.
var errCompleteHeader = errors.New("the header is complete")

// readChunk64 reads the contents of a chunk.
//
// Parameters:
//   - in: the input.
//   - guid: the type of the chunk.
//   - size: the number of bytes.
//   - end: the position of the next chunk.
func (d *demuxer) readChunk64(in *avformat.Input, guid string, size, end int64) error {
	r, s := in.Reader, d.stream
	switch guid {
	case guidFormat:
		p, err := riff.ReadWaveHeader(r, size, d.order, in.Warn)
		if err != nil {
			return err
		}
		if p.BlockAlign != 0 && p.Layout.Channels < maxChannels64 && p.BitsPerCodedSample < 128 {
			if least := (p.BitsPerCodedSample + 7) / 8 * p.Layout.Channels; least > p.BlockAlign {
				in.Warn(fmt.Sprintf("invalid block_align: %d, broken file.", p.BlockAlign))
				p.BlockAlign = least
			}
		}
		s.Parameters = p
		s.SetTimeBase(64, 1, int64(p.SampleRate))
	case guidFact:
		if samples := int64(r.Uint64(d.order)); samples > 0 {
			s.Duration = samples
		}
	case guidData:
		d.dataStart, d.dataEnd = r.Tell(), r.Tell()+size
		if !r.Seekable() {
			return errCompleteHeader
		}
	case guidList:
		return d.readSummary(in, end)
	}
	return nil
}

// readSummary reads a chunk with metadata.
//
// Parameters:
//   - in: the input.
//   - end: the end of the chunk.
func (d *demuxer) readSummary(in *avformat.Input, end int64) error {
	r := in.Reader
	for range r.Uint32(d.order) {
		if r.EOF() || r.Tell() > end-8 {
			break
		}
		key, size := r.Tag(), r.Uint32(d.order)
		if size == math.MaxUint32 || r.Size() >= 0 && int64(size) > r.Size() {
			return avutil.ErrInvalidData
		}
		value, used := r.UTF16(int64(size), d.order)
		r.Skip(int64(size) - used)
		key, _, _ = strings.Cut(key, "\x00")
		in.Metadata.Set(key, value)
	}
	return nil
}

// nextData64 finds the next chunk with samples and returns its size.
//
// Parameters:
//   - r: the reader.
func nextData64(r *avformat.Reader) (int64, error) {
	for {
		guid := string(r.Next(guidSize))
		size := int64(r.Uint64(binary.LittleEndian))
		if len(guid) != guidSize || size <= headerSize || size > math.MaxInt64-8 {
			return 0, io.EOF
		}
		if guid == guidData {
			return size - headerSize, nil
		}
		r.Skip(align(size) - headerSize)
	}
}

// muxer64 writes a Wave64 file.
type muxer64 struct{ *muxer }

// newMuxer64 implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newMuxer64(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	s.Tag, _ = avformat.TagTables{riff.AudioTags}.Tag(s.ID)
	return &muxer64{&muxer{RawMuxer: avformat.RawMuxer{Out: out}, stream: s}}, nil
}

// startChunk writes the header of a chunk and returns its position.
//
// Parameters:
//   - guid: the type of the chunk.
func (m *muxer64) startChunk(guid string) int64 {
	w := m.Out.Writer
	start := w.Tell()
	w.WriteString(guid)
	w.Uint64(math.MaxInt64)
	return start
}

// endChunk writes the size of a chunk.
//
// Parameters:
//   - start: the position of the chunk.
func (m *muxer64) endChunk(start int64) {
	w := m.Out.Writer
	end := align(w.Tell())
	w.Zeros(int(end - w.Tell()))
	w.SeekTo(start + guidSize)
	w.Uint64(uint64(end - start))
	w.SeekTo(end)
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer64) WriteHeader() error {
	w := m.Out.Writer
	w.WriteString(guidRiff)
	w.Uint64(math.MaxUint64)
	w.WriteString(guidWave)
	start := m.startChunk(guidFormat)
	if err := riff.WriteWaveHeader(w, &m.stream.Parameters, riff.WaveOptions{
		Unofficial: m.Out.Strict < avutil.ComplianceNormal, Warn: m.Out.Warn,
	}); err != nil {
		return err
	}
	m.endChunk(start)
	if m.stream.Tag != riff.TagPCM && w.Seekable() {
		m.fact = m.startChunk(guidFact)
		w.Uint64(0)
		m.endChunk(m.fact)
	}
	m.data = m.startChunk(guidData)
	return nil
}

// WriteTrailer implements [avformat.Muxer]. It writes the sizes if the output is seekable.
func (m *muxer64) WriteTrailer() error {
	w := m.Out.Writer
	if !w.Seekable() {
		return nil
	}
	m.endChunk(m.data)
	end := w.Tell()
	w.SeekTo(guidSize)
	w.Uint64(uint64(end))
	if m.fact != 0 {
		base := m.stream.TimeBase
		w.SeekTo(m.fact + headerSize)
		w.Uint64(uint64(avutil.Rescale(m.last-m.first+m.lastDuration, int64(m.stream.SampleRate)*int64(base.Num), int64(base.Den), avutil.RoundNearest)))
	}
	w.SeekTo(end)
	return nil
}
