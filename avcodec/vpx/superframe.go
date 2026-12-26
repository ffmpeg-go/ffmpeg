// Bitstream filters that combine and divide VP9 superframes
// Copyright (c) 2016 Ronald S. Bultje <rsbultje@gmail.com>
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

// Ported to Go from libavcodec/bsf/vp9_superframe.c and libavcodec/bsf/vp9_superframe_split.c in FFmpeg 9.1.

package vpx

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "vp9_superframe", Codecs: []avcodec.ID{avcodec.VP9},
		New: func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
			return &superframes{}, nil
		},
	})
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "vp9_superframe_split", Codecs: []avcodec.ID{avcodec.VP9},
		New: func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
			return splitter{}, nil
		},
	})
}

// A superframe contains several frames in one packet. Only the last frame is visible. An index at the end gives the sizes of
// the frames. The first byte and the last byte of the index are equal: 110 in binary, two bits with the number of bytes
// for each size, and three bits with the number of frames.
const (
	indexMarker = 0xC0
	indexMask   = 0xE0
	mostFrames  = 8
)

// indexLayout reads the last byte of a superframe.
//
// Parameters:
//   - data: the packet. It must not be empty.
//
// The results are the position of the index, the number of frames and the number of bytes for each size. The position is
// negative if the packet is too small.
func indexLayout(data []byte) (start, frames, width int) {
	marker := data[len(data)-1]
	width, frames = int(marker>>3&3)+1, int(marker&7)+1
	return len(data) - 2 - frames*width, frames, width
}

// findIndex returns the position of the index in a superframe. The result is negative if the packet is not a superframe.
//
// Parameters:
//   - data: the packet. It must not be empty.
//
// The other results are the number of frames and the number of bytes for each size.
func findIndex(data []byte) (start, frames, width int) {
	marker := data[len(data)-1]
	start, frames, width = indexLayout(data)
	if marker&indexMask != indexMarker || start < 0 || data[start] != marker {
		return -1, 0, 0
	}
	return start, frames, width
}

// readSizes reads the sizes in the index of a superframe.
//
// Parameters:
//   - data: the index without its first byte.
//   - frames, width: the number of frames and the number of bytes for each size.
func readSizes(data []byte, frames, width int) []int {
	sizes := make([]int, frames)
	for i := range sizes {
		for j, b := range data[i*width:][:width] {
			sizes[i] |= int(b) << (8 * j)
		}
	}
	return sizes
}

// readIndex returns the sizes of the frames in a superframe. The result is nil if the packet is not a superframe.
//
// Parameters:
//   - data: the packet.
func readIndex(data []byte) ([]int, error) {
	if len(data) == 0 {
		return nil, nil
	}
	start, frames, width := findIndex(data)
	if start < 0 {
		return nil, nil
	}
	sizes, total := readSizes(data[start+1:], frames, width), 0
	for _, size := range sizes {
		if total += size; size == 0 || total > start {
			return nil, fmt.Errorf("invalid frame size %d in a superframe: %w", size, avutil.ErrInvalidData)
		}
	}
	return sizes, nil
}

// hidden tells if a decoder does not show a frame.
//
// Parameters:
//   - frame: the frame. It must not be empty.
func hidden(frame []byte) bool {
	// The header starts with two bits for the marker, two bits for the profile and, for profile 3, one reserved bit.
	header := frame[0]
	next := 4
	if header>>4&3 == 3 {
		next++
	}
	// The next bits are "show existing frame", "not a key frame" and "show frame".
	const existing, show = 0x80, 0x20
	flags := header << next
	return flags&existing == 0 && flags&show == 0
}

// superframes puts frames that are not visible in one packet with the next visible frame.
type superframes struct {
	frames [][]byte // The frames that are not visible.
}

// Filter implements [avcodec.BitstreamFilter].
func (s *superframes) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return nil
	}
	if len(p.Data) == 0 {
		// A packet that contains only side data can go through the filter if there are no other data.
		if len(s.frames) > 0 {
			return fmt.Errorf("an empty packet comes after a hidden VP9 frame: %w", avutil.ErrInvalidData)
		}
		return emit(p)
	}
	index, _, _ := findIndex(p.Data)
	isSuperframe, isHidden := index >= 0, hidden(p.Data)
	switch {
	case isSuperframe && len(s.frames) > 0:
		return errors.New("a mixture of superframes and hidden VP9 frames is not supported")
	case len(s.frames) == 0 && (isSuperframe || !isHidden):
		return emit(p)
	case len(s.frames)+1 >= mostFrames:
		return fmt.Errorf("there are too many hidden VP9 frames: %w", avutil.ErrInvalidData)
	case isHidden:
		s.frames = append(s.frames, append([]byte(nil), p.Data...))
		return nil
	}
	s.frames = append(s.frames, p.Data)
	p.SetBuffer(nil, combine(s.frames))
	s.Flush()
	return emit(p)
}

// Flush implements [avcodec.Flusher].
func (s *superframes) Flush() { s.frames = s.frames[:0] }

// combine makes a superframe.
//
// Parameters:
//   - frames: the frames.
func combine(frames [][]byte) []byte {
	most, total := 0, 0
	for _, frame := range frames {
		most, total = max(most, len(frame)), total+len(frame)
	}
	width := max(1, (bits.Len(uint(most))+7)/8) // The number of bytes for each size.
	result := make([]byte, 0, total+2+width*len(frames))
	for _, frame := range frames {
		result = append(result, frame...)
	}
	marker := byte(indexMarker | (width-1)<<3 | (len(frames) - 1))
	result = append(result, marker)
	for _, frame := range frames {
		for i := range width {
			result = append(result, byte(len(frame)>>(8*i)))
		}
	}
	return append(result, marker)
}

// splitter makes one packet from each frame of a superframe.
type splitter struct{}

// Filter implements [avcodec.BitstreamFilter].
func (splitter) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return nil
	}
	return SplitSuperframe(p, emit)
}

// SplitSuperframe makes one packet from each frame of a superframe. The packets of hidden frames have no presentation time.
//
// Parameters:
//   - p: the packet. If it is not a superframe, there is no change.
//   - emit: gets each packet. It stops the function with an error.
func SplitSuperframe(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	sizes, err := readIndex(p.Data)
	if err != nil {
		return err
	}
	if sizes == nil {
		return emit(p)
	}
	offset := 0
	for _, size := range sizes {
		frame := p.Share()
		frame.Data = p.Data[offset:][:size]
		offset += size
		if hidden(frame.Data) {
			frame.PTS = avutil.NoTimestamp
		}
		err := emit(frame)
		frame.Release()
		if err != nil {
			return err
		}
	}
	return nil
}
