// Tests of the parsers for DVD streams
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

package dvd

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// parse gives packets to a parser and returns the frames.
//
// Parameters:
//   - id: the codec.
//   - packets: the packets.
func parse(id avcodec.ID, packets ...[]byte) (frames [][]byte) {
	p, stream := avcodec.NewParser(id), &avcodec.Parameters{ID: id}
	for _, data := range packets {
		if frame, _ := p.Parse(stream, data, avutil.NoTimestamp, avutil.NoTimestamp, 0); len(frame) > 0 {
			frames = append(frames, bytes.Clone(frame))
		}
	}
	return frames
}

// TestSubtitles joins pictures with the two types of headers. A packet that is too long removes its picture.
func TestSubtitles(t *testing.T) {
	small := append([]byte{0, 200}, bytes.Repeat([]byte{7}, 198)...)
	large := append([]byte{0, 0, 0, 1, 0, 0}, bytes.Repeat([]byte{8}, 65530)...)
	frames := parse(avcodec.DVDSubtitle, small[:50], small[50:], large[:2000], large[2000:], small[:50], small, small)
	if len(frames) != 3 || !bytes.Equal(frames[0], small) || !bytes.Equal(frames[1], large) || !bytes.Equal(frames[2], small) {
		t.Errorf("got %d frames", len(frames))
	}
}

// TestNavigation joins the parts of navigation packets. The parser ignores parts from different blocks.
func TestNavigation(t *testing.T) {
	part := func(size, at int, block, start, end uint32) []byte {
		b := make([]byte, size)
		binary.BigEndian.PutUint32(b[at:], block)
		if size == searchSize {
			b[0] = 1
			return b
		}
		binary.BigEndian.PutUint32(b[0x0D:], start)
		binary.BigEndian.PutUint32(b[0x11:], end)
		return b
	}
	first, second, other := part(presentationSize, 1, 5, 100, 400), part(searchSize, 5, 5, 0, 0), part(searchSize, 5, 6, 0, 0)
	frames := parse(navigation, first, other, second, first, second)
	if len(frames) != 1 || !bytes.Equal(frames[0], append(first, second...)) {
		t.Errorf("got %d frames", len(frames))
	}
}
