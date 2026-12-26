// The format of the game console Playdate
// Copyright (c) 2023 Paul B Mahol
// Copyright (c) 2026 Priyanshu Thapliyal <priyanshuthapliyal2005@gmail.com>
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

// Ported to Go from libavformat/pdvdec.c and libavformat/pdvenc.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the values of Playdate files.
const (
	playdateMark    = "Playdate VID\x00\x00\x00\x00"
	playdateMost    = math.MaxUint16 // The largest number of frames.
	playdateLargest = 1<<30 - 1      // The largest position of a frame.
)

func init() {
	d := avformat.Descriptor{Name: "pdv", LongName: "PlayDate Video", Extensions: []string{"pdv"}}
	register(avformat.DemuxerDescriptor{Descriptor: d}, isMark(playdateMark), openPlaydate)
	d.Options = []string{"max_frames"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: "pdv", OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newPlaydateMuxer,
	})
}

// openPlaydate reads the header and the table of the frames.
//
// Parameters:
//   - f: the file.
func openPlaydate(f *file) error {
	const typeMask, keyFlag = 3, 1
	f.Skip(int64(len(playdateMark)))
	frames := f.half()
	f.Skip(2)
	rate := avutil.FromFloat(float64(math.Float32frombits(f.Uint32(little))), math.MaxInt32)
	width, height := f.half(), f.half()
	s := f.addVideo("pdv", width, height, int64(rate.Den), int64(rate.Num))
	s.Start, s.Duration, s.Frames, s.AverageRate = 0, int64(frames), int64(frames), rate

	table := make([]uint32, frames+1)
	for i := range table {
		table[i] = f.Uint32(little)
	}
	start, total := f.Tell(), f.Size()
	for i, entry := range table[:frames] {
		position, size := start+int64(entry>>2), int32(table[i+1]>>2-entry>>2)
		if entry&typeMask == 0 || size <= 0 || f.Seekable() && position+int64(size) > total {
			break
		}
		s.AddEntry(avformat.IndexEntry{Position: position, Time: int64(i), Size: int(size), Key: entry&keyFlag != 0})
	}

	next := 0
	f.read = func(p *avcodec.Packet) error {
		if next >= frames {
			return io.EOF
		}
		if next >= len(s.Entries) {
			return fmt.Errorf("the table has no frame %d: %w", next, avutil.ErrInvalidData)
		}
		e := s.Entries[next]
		if f.SeekTo(e.Position); f.EOF() {
			return io.EOF
		}
		if err := f.ReadPacket(p, e.Size); err != nil {
			return err
		}
		p.Key, p.PTS, p.Duration = e.Key, int64(next), 1
		next++
		return nil
	}
	f.seek = func(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
		found, err := f.in.SeekIndex(s, time, flags)
		if err == nil {
			next = found
		}
		return err
	}
	return nil
}

// playdateMuxer writes Playdate files. The table of the frames is before the frames, thus the program reserves space for it.
type playdateMuxer struct {
	avformat.RawMuxer
	most    int      // The number of frames in the reserved table.
	entries []uint32 // The position and the type of each frame.
	header  int64    // The position of the number of frames.
	table   int64
	start   int64 // The position of the first frame.
}

// newPlaydateMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the option max_frames, which is necessary.
func newPlaydateMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	return &playdateMuxer{RawMuxer: avformat.RawMuxer{Out: out}, most: options.Int("max_frames", -1, -1, playdateMost)}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *playdateMuxer) WriteHeader() error {
	w, s := m.Out.Writer, m.Out.Streams[0]
	if !w.Seekable() {
		return errors.New("the output must be a file that the program can change")
	}
	if s.Width > math.MaxUint16 || s.Height > math.MaxUint16 {
		return fmt.Errorf("the dimensions %dx%d are too large", s.Width, s.Height)
	}
	rate := s.AverageRate
	if rate.Num == 0 || rate.Den == 0 {
		rate = s.TimeBase.Inverse()
	}
	if rate.Num <= 0 || rate.Den <= 0 {
		return errors.New("the frame rate is not correct")
	}
	if m.most < 1 {
		return fmt.Errorf("the option max_frames must have a value from 1 to %d", playdateMost)
	}
	w.WriteString(playdateMark)
	m.header = w.Tell()
	w.Zeros(4)
	w.Uint32(math.Float32bits(float32(float64(rate.Num) / float64(rate.Den))))
	w.Uint16(uint16(s.Width))
	w.Uint16(uint16(s.Height))
	m.table = w.Tell()
	w.Zeros(4 * (m.most + 1))
	m.start = w.Tell()
	return w.Err()
}

// WritePacket implements [avformat.Muxer].
//
// Parameters:
//   - p: the packet.
func (m *playdateMuxer) WritePacket(p *avcodec.Packet) error {
	const key, difference = 1, 2
	w := m.Out.Writer
	position := w.Tell() - m.start
	switch {
	case len(p.Data) == 0:
		return fmt.Errorf("a packet has no data: %w", avutil.ErrInvalidData)
	case len(m.entries) >= m.most:
		return fmt.Errorf("the file can have only %d frames", m.most)
	case position+int64(len(p.Data)) > playdateLargest-4*int64(m.most):
		return errors.New("the file is too large")
	}
	kind := uint32(difference)
	if p.Key {
		kind = key
	}
	m.entries = append(m.entries, uint32(position)<<2|kind)
	w.Write(p.Data)
	return w.Err()
}

// WriteTrailer implements [avformat.Muxer]. The positions are relative to the end of the used part of the table.
func (m *playdateMuxer) WriteTrailer() error {
	w := m.Out.Writer
	end := w.Tell()
	unused := uint32(4 * (m.most - len(m.entries)))
	if end-m.start > playdateLargest-int64(unused) {
		return errors.New("the file is too large")
	}
	w.SeekTo(m.header)
	w.Uint16(uint16(len(m.entries)))
	w.SeekTo(m.table)
	for _, entry := range append(m.entries, uint32(end-m.start)<<2) {
		w.Uint32(entry + unused<<2)
	}
	w.SeekTo(end)
	return w.Err()
}
