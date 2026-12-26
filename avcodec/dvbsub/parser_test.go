// Tests of the DVB subtitle parser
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

package dvbsub

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// segment returns a segment of a page.
//
// Parameters:
//   - kind: the type.
//   - size: the number of bytes after the header.
func segment(kind byte, size int) []byte {
	return append([]byte{segmentStart, kind, 0, 1, byte(size >> 8), byte(size)}, bytes.Repeat([]byte{kind}, size)...)
}

// TestParse divides a packet between calls. The parser must return all segments of the page and no other bytes.
func TestParse(t *testing.T) {
	page := bytes.Join([][]byte{segment(0x10, 2), segment(0x11, 300), segment(0x13, 20), segment(0x80, 0)}, nil)
	packet := append(append([]byte{dataID, 0}, page...), 0xFF)
	for _, first := range []int{len(packet), 2, 5, 50, 340} {
		p := avcodec.NewParser(avcodec.DVBSubtitle)
		stream := &avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.DVBSubtitle}
		var got []byte
		time := int64(900)
		for _, part := range [][]byte{packet[:first], packet[first:]} {
			if len(part) == 0 {
				continue
			}
			frame, used := p.Parse(stream, part, time, time, 0)
			if used != len(part) {
				t.Errorf("the parser used %d of %d bytes", used, len(part))
			}
			if len(frame) > 0 && frame[0] == segmentStart {
				got = append(got, frame...)
			}
			time = avutil.NoTimestamp
		}
		if !bytes.Equal(got, page) {
			t.Errorf("%d bytes in the first part: got %x, want %x", first, got, page)
		}
	}
}

// FuzzParse gives damaged packets to the parser.
func FuzzParse(f *testing.F) {
	f.Add(append([]byte{dataID, 0}, segment(0x10, 5)...), 3)
	f.Fuzz(func(t *testing.T, data []byte, size int) {
		p := avcodec.NewParser(avcodec.DVBSubtitle)
		stream := &avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.DVBSubtitle}
		size = 1 + size&0xFF
		for i := int64(0); len(data) > 0; i++ {
			part := data[:min(size, len(data))]
			p.Parse(stream, part, i/4, i/4, 0)
			data = data[len(part):]
		}
	})
}
