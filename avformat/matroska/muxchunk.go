// Muxer for the chunks of a live WebM stream
// Copyright (c) 2015 Vignesh Venkatasubramanian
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

// Ported to Go from libavformat/webm_chunk.c in FFmpeg 9.1.

package matroska

import (
	"bytes"
	"errors"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "webm_chunk", LongName: "WebM Chunk Muxer", Extensions: []string{"chk"},
			Options: []string{"chunk_start_index", "header", "audio_chunk_duration", "method"},
		},
		NoFile: true, GlobalHeader: true, EqualTimes: true, New: newChunkMuxer,
	})
}

// chunkMuxer writes the header of a WebM file to one file, and each chunk with clusters to a different file.
type chunkMuxer struct {
	out    *avformat.Output
	inner  *avformat.Output // It makes the data of the WebM file.
	source *avformat.Stream
	open   bool // There is an open chunk.

	index    int64 // The number of the next chunk.
	duration int64 // The duration of an audio chunk in milliseconds.
	written  int64 // The duration of the audio in the present chunk.
	last     int64 // The time of the last packet, or avutil.NoTimestamp.
}

// chunk is a file that gets all its data when it closes. It is not seekable, thus the muxer does not change old data.
type chunk struct {
	avformat.Resource // It is always nil. The muxer only uses the methods below.
	bytes.Buffer
	access  *avformat.Access
	pattern string // The address with the position of the number.
	number  int64
}

// Read implements [avformat.Resource].
func (c *chunk) Read([]byte) (int, error) { return 0, errors.ErrUnsupported }

// Write implements [avformat.Resource].
func (c *chunk) Write(p []byte) (int, error) { return c.Buffer.Write(p) }

// Seekable implements [avformat.Resource].
func (c *chunk) Seekable() bool { return false }

// Close implements [avformat.Resource].
func (c *chunk) Close() error {
	address, err := avformat.NumberedAddress(c.pattern, c.number)
	if err != nil {
		return err
	}
	file, err := c.access.Open(address)
	if err != nil {
		return err
	}
	_, err = c.WriteTo(file)
	return errors.Join(err, file.Close())
}

// unseekable is a resource that does not permit seek operations.
type unseekable struct{ avformat.Resource }

// Seekable implements [avformat.Resource].
func (unseekable) Seekable() bool { return false }

// newChunkMuxer makes a muxer and writes the header file.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newChunkMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &chunkMuxer{out: out, last: avutil.NoTimestamp}
	m.index = int64(options.Int("chunk_start_index", 0, 0, math.MaxInt32))
	header := options.String("header", "")
	m.duration = int64(options.Int("audio_chunk_duration", 5000, 0, math.MaxInt32))
	options.String("method", "") // Only the protocol HTTP uses it.
	if len(out.Streams) != 1 {
		return nil, errors.New("a DASH stream can only have one track")
	}
	if header == "" {
		return nil, errors.New("no header filename provided")
	}
	if _, err := avformat.NumberedAddress(out.Address, m.index); err != nil {
		return nil, err
	}
	format, err := avformat.MuxerByName(docTypeWebM)
	if err != nil {
		return nil, err
	}
	resource, err := out.Access.Open(header)
	if err != nil {
		return nil, err
	}
	m.inner, m.source = avformat.NewOutput(unseekable{resource}, format), out.Streams[0]
	m.inner.BitExact, m.inner.Warn = out.BitExact, out.Warn
	m.inner.Metadata.Merge(&out.Metadata)
	s := m.inner.AddStream(m.source.Parameters, m.source.TimeBase)
	s.Disposition, s.Aspect = m.source.Disposition, m.source.Aspect
	s.AverageRate, s.BaseRate = m.source.AverageRate, m.source.BaseRate
	s.Metadata.Merge(&m.source.Metadata)
	err = m.inner.WriteHeader(map[string]string{
		"dash": "1", "cluster_time_limit": strconv.FormatInt(m.duration, 10), "live": "1",
		"strict": strconv.Itoa(int(out.Strict)), "avoid_negative_ts": strconv.Itoa(int(out.Avoid)),
	})
	if err = errors.Join(err, m.inner.Writer.Flush(), resource.Close()); err != nil {
		return nil, err
	}
	// The outer output changes the times of the packets. The inner output must not change them again.
	m.source.SetTimeBase(64, int64(s.TimeBase.Num), int64(s.TimeBase.Den))
	m.source.SetLowestTime(s.LowestTime())
	s.SetLowestTime(0)
	out.Avoid, out.AvoidByPTS = m.inner.Avoid, m.inner.AvoidByPTS
	m.inner.Avoid = avformat.AvoidNothing
	return m, nil
}

// WriteHeader implements [avformat.Muxer]. The header file exists already.
func (m *chunkMuxer) WriteHeader() error { return nil }

// startChunk starts a chunk.
func (m *chunkMuxer) startChunk() {
	m.inner.Writer = avformat.NewWriter(&chunk{access: &m.out.Access, pattern: m.out.Address, number: m.index})
	m.index++
	m.open = true
}

// WritePacket implements [avformat.Muxer]. A video chunk starts with a key frame, and an audio chunk has a given duration.
func (m *chunkMuxer) WritePacket(p *avcodec.Packet) error {
	audio := m.source.Type == avcodec.Audio
	if audio {
		if m.last != avutil.NoTimestamp {
			m.written += avutil.RescaleTime(p.PTS-m.last, m.source.TimeBase, avutil.Rational{Num: 1, Den: 1000})
		}
		m.last = p.PTS
	}
	if !m.open || m.source.Type == avcodec.Video && p.Key || audio && m.written >= m.duration {
		m.written = 0
		if m.open {
			if err := errors.Join(m.inner.FlushPackets(), m.inner.Writer.Close()); err != nil {
				return err
			}
		}
		m.startChunk()
	}
	return m.inner.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *chunkMuxer) WriteTrailer() error {
	if !m.open {
		m.startChunk()
	}
	return m.inner.Close()
}
