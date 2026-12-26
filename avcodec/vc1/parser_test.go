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

package vc1

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// parsed is a frame from the parser.
type parsed struct {
	data        []byte
	picture     avutil.PictureType
	repeatPict  int
	order       avcodec.FieldOrder
	codedHeight int
}

// parseAll gives a stream to a new parser and returns the frames.
//
// Parameters:
//   - extradata: the header of the file.
//   - data: the stream.
//   - size: the number of bytes for each call.
func parseAll(extradata, data []byte, size int) []parsed {
	stream := avcodec.Parameters{ID: avcodec.VC1, Type: avcodec.Video, Extradata: extradata}
	p := avcodec.NewParser(avcodec.VC1)
	var frames []parsed
	for isLast := false; !isLast; {
		size = min(size, len(data))
		part := data[:size:size]
		data, isLast = data[size:], size == 0
		for {
			frame, used := p.Parse(&stream, part, 0, 0, 0)
			if len(frame) > 0 {
				frames = append(frames, parsed{bytes.Clone(frame), p.Picture, p.RepeatPict, p.Order, p.CodedHeight})
			}
			if part = part[used:]; len(part) == 0 {
				break
			}
		}
	}
	return frames
}

// TestParser makes sure that the parser finds the packets of random streams, and that the size of the parts is not important.
func TestParser(t *testing.T) {
	for seed := range uint64(20) {
		clip := newRandomStream(seed, avcodec.VC1, "WVC1", randomPictures)
		data := bytes.Join(clip.Packets, nil)
		for _, size := range []int{1, 7, 1000, len(data)} {
			frames := parseAll(clip.Extradata, data, size)
			if len(frames) != len(clip.Packets) {
				t.Errorf("stream %d, parts of %d bytes: got %d frames, want %d", seed, size, len(frames), len(clip.Packets))
				continue
			}
			for i, f := range frames {
				if !bytes.Equal(f.data, clip.Packets[i]) {
					t.Errorf("stream %d, parts of %d bytes: frame %d is not the packet", seed, size, i)
				}
				if want := (clip.Height + 15) &^ 15; f.codedHeight != want {
					t.Errorf("stream %d, frame %d: got the height %d, want %d", seed, i, f.codedHeight, want)
				}
			}
		}
	}
}

// TestParserHeaders compares the properties of the frames with those that the decoder finds.
func TestParserHeaders(t *testing.T) {
	for seed := range uint64(20) {
		clip := newRandomStream(seed, avcodec.VC1, "WVC1", 1)
		parts := parseAll(clip.Extradata, clip.Packets[0], len(clip.Packets[0]))
		if len(parts) != 1 {
			t.Fatalf("stream %d: got %d frames", seed, len(parts))
		}
		got := parts[0]
		clip.Decode(t, func(f *avutil.Frame) error {
			if got.picture != f.Picture || max(got.repeatPict-1, 0) != f.ExtraFields {
				t.Errorf("stream %d: got the type %v and %d fields, want %v and %d",
					seed, got.picture, got.repeatPict-1, f.Picture, f.ExtraFields)
			}
			if got.order == avcodec.FieldTopTop && !f.TopFieldFirst || got.order == avcodec.FieldBottomBottom && f.TopFieldFirst {
				t.Errorf("stream %d: got the order %v", seed, got.order)
			}
			return nil
		})
	}
}

// TestParserFlush makes sure that the parser can continue after the end of data without a start code.
func TestParserFlush(t *testing.T) {
	stream := avcodec.Parameters{ID: avcodec.VC1, Type: avcodec.Video}
	p := avcodec.NewParser(avcodec.VC1)
	for _, data := range []string{"no start code", "", "", "more", ""} {
		p.Parse(&stream, []byte(data), 0, 0, 0)
	}
}

// FuzzParser gives damaged streams to the parser. The parser must not fail with a panic, and it must not lose data.
func FuzzParser(f *testing.F) {
	for seed := range uint64(4) {
		clip := newRandomStream(seed, avcodec.VC1, "WVC1", 2)
		f.Add(clip.Extradata, bytes.Join(clip.Packets, nil), uint8(20))
	}
	f.Fuzz(func(t *testing.T, extradata, data []byte, size uint8) {
		var all []byte
		for _, frame := range parseAll(extradata, data, int(size)+1) {
			all = append(all, frame.data...)
		}
		if !bytes.Equal(all, data) {
			t.Errorf("got %d bytes, want %d", len(all), len(data))
		}
	})
}
