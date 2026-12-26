// Tests of the LCEVC parser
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

package lcevc

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// block returns a block of a unit.
//
// Parameters:
//   - kind: the type.
//   - data: the contents.
func block(kind byte, data ...byte) []byte {
	if len(data) < 6 {
		return append([]byte{byte(len(data))<<5 | kind}, data...)
	}
	return append([]byte{7<<5 | kind, 0x80 | byte(len(data)>>7), byte(len(data)) & 0x7F}, data...)
}

// unit returns a unit with a start code.
//
// Parameters:
//   - kind: the type.
//   - blocks: the blocks.
func unit(kind byte, blocks ...[]byte) []byte {
	data := append([]byte{0, 0, 0, 1, 0x40 | kind<<1 | 1, 0xFF}, bytes.Join(blocks, nil)...)
	return append(data, 0x80)
}

// These are the first bytes of the global configuration. The size is number 26 (1920x1080) or it comes after the tiles.
var (
	usualSize = []byte{26 << 1, 1 << 6}
	otherSize = []byte{
		0x80 | customSize<<1, 1<<6 | 1<<2, // There is a byte for the types of the planes. The format is 4:2:0 with 10 bits.
		0, 0, // No other field has a size of more than zero bits.
		0x21,             // The first plane has the type 2, and the size starts with 4 bits.
		0x23, 0x40, 0x5A, // The width is 0x1234, and the height is 0x05AB.
		0xB0,
	}
)

// TestParse divides a stream into frames.
func TestParse(t *testing.T) {
	const slice, keySlice = nal.LCEVCSlice, nal.LCEVCKeySlice
	frames := [][]byte{
		unit(keySlice, block(SequenceConfig, 0x12, 0), block(GlobalConfig, usualSize...), block(3, testmedia.Noise(700)...)),
		unit(slice, block(3, testmedia.Noise(100)...)),
		unit(keySlice, block(SequenceConfig, 0x01, 0), block(GlobalConfig, otherSize...)),
	}
	type info struct {
		size, profile, level int
		key                  avcodec.KeyState
		width, height        int
		format               avutil.PixelFormat
	}
	want := []info{
		{len(frames[0]), 1, 2, avcodec.KeyYes, 1920, 1080, avutil.PixelFormatYUV420P},
		{len(frames[1]), 1, 2, avcodec.KeyNo, 1920, 1080, avutil.PixelFormatYUV420P},
		{len(frames[2]), 0, 1, avcodec.KeyYes, 0x1234, 0x05AB, avutil.PixelFormatYUV420P10LE},
	}
	data := bytes.Join(frames, nil)
	for _, size := range []int{1, 2, 3, 7, 200, len(data)} {
		p := avcodec.NewParser("lcevc")
		stream := &avcodec.Parameters{Type: avcodec.Video, ID: "lcevc"}
		var got []info
		for rest := data; ; {
			part := rest[:min(size, len(rest))]
			frame, used := p.Parse(stream, part, avutil.NoTimestamp, avutil.NoTimestamp, 0)
			if rest = rest[used:]; len(frame) > 0 {
				got = append(got, info{
					len(frame), stream.Profile.Or(-1), stream.Level.Or(-1), p.Key, p.Width, p.Height, p.Format,
				})
			} else if len(part) == 0 {
				break
			}
		}
		if len(got) != len(want) {
			t.Fatalf("parts of %d bytes: got %d frames", size, len(got))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("parts of %d bytes, frame %d: got %v, want %v", size, i, got[i], want[i])
			}
		}
	}

	if profile, level, err := ReadGrade(data); profile != 1 || level != 2 || err != nil {
		t.Errorf("the profile and the level are %d and %d: %v", profile, level, err)
	}
	if _, _, err := ReadGrade(frames[1]); err == nil {
		t.Error("no error for a global header without a configuration")
	}
}

// FuzzParse gives damaged streams to the functions of the package.
func FuzzParse(f *testing.F) {
	f.Add(unit(28, block(SequenceConfig, 0x12, 0), block(GlobalConfig, otherSize...)))
	f.Fuzz(func(t *testing.T, data []byte) {
		ReadGrade(data)
		p := avcodec.NewParser("lcevc")
		stream := &avcodec.Parameters{Type: avcodec.Video, ID: "lcevc", Extradata: data[:min(len(data), 5)]}
		for len(data) > 0 {
			_, used := p.Parse(stream, data, avutil.NoTimestamp, avutil.NoTimestamp, 0)
			data = data[used:]
		}
		p.Parse(stream, nil, avutil.NoTimestamp, avutil.NoTimestamp, 0)
	})
}
