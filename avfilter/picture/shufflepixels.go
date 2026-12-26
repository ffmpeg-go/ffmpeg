// filter that changes the sequence of the blocks in a picture
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_shufflepixels.c in FFmpeg 9.1.

package picture

import (
	"math"
	"math/rand/v2"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// fullPlaneFormats are the formats whose planes all have the size of the picture. FFmpeg does not permit all depths.
const fullPlaneFormats = "gray gray9 gray10 gray14 gray16 yuv444p yuva444p yuv444p9 yuva444p9 yuv444p10 yuva444p10 yuv444p12 yuv444p14 " +
	"yuv444p16 yuva444p16 " + planarRGB

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "shufflepixels", Description: "Shuffle video pixels.", Options: []string{"direction", "mode", "width", "height", "seed"},
		Aliases: map[string]string{"d": "direction", "m": "mode", "w": "width", "h": "height", "s": "seed"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &shufflePixels{
				FormatFilter: pixels.NewFormatFilter(c, fullPlaneFormats),
				inverse:      o.NamedInt("direction", 0, 0, 1, map[string]int{"forward": 0, "inverse": 1}) == 1,
				mode: avutil.Choice(o, "mode", shuffleColumns, map[string]shuffleMode{
					"horizontal": shuffleColumns, "vertical": shuffleRows, "block": shuffleBlocks, "0": shuffleColumns, "1": shuffleRows, "2": shuffleBlocks,
				}),
				width: o.Int("width", 10, 1, 8000), height: o.Int("height", 10, 1, 8000),
			}
			seed := o.Int("seed", -1, -1, math.MaxUint32)
			if s.seed = uint32(seed); seed < 0 {
				s.seed = rand.Uint32()
			}
			return s, nil
		},
	})
}

// shuffleMode tells which parts of a picture move.
type shuffleMode int

const (
	shuffleColumns shuffleMode = iota
	shuffleRows
	shuffleBlocks
)

// shufflePixels moves parts of a picture to other positions.
type shufflePixels struct {
	pixels.FormatFilter
	inverse       bool // The filter puts the parts back to their initial positions.
	mode          shuffleMode
	width, height int // The size of a block.
	seed          uint32

	lines  []int           // The input column or the input row for each column or row of the output.
	points []pictureOffset // In the mode shuffleBlocks, the input position for each pixel of the output.
}

// pictureOffset is the position of a pixel.
type pictureOffset struct{ x, y int32 }

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *shufflePixels) ConfigureInput(in *avfilter.Link) error {
	switch s.mode {
	case shuffleColumns:
		s.lines = s.shuffleLine(in.Width, s.width)
	case shuffleRows:
		s.lines = s.shuffleLine(in.Height, s.height)
	case shuffleBlocks:
		s.points = make([]pictureOffset, in.Width*in.Height)
		columns := in.Width / s.width
		s.each(columns*(in.Height/s.height), func(to, from int) {
			for y := range s.height {
				row := s.points[(to/columns*s.height+y)*in.Width+to%columns*s.width:][:s.width]
				for x := range row {
					row[x] = pictureOffset{int32(from%columns*s.width + x), int32(from/columns*s.height + y)}
				}
			}
		})
	}
	return nil
}

// shuffleLine returns the input position for each position in a sequence of columns or rows.
//
// Parameters:
//   - length: the number of columns or rows.
//   - size: the number of columns or rows in a block. The last block can be smaller.
func (s *shufflePixels) shuffleLine(length, size int) []int {
	positions := make([]int, length+size)
	start := 0 // The first position of the next block. Its size is not always the full size.
	s.each((length+size-1)/size, func(to, from int) {
		if s.inverse {
			count := min(size, length-start)
			for i := range count {
				positions[to*size+i] = start + i
			}
			start += count
			return
		}
		count := min(size, length-from*size)
		for i := range count {
			positions[start+i] = from*size + i
		}
		start += count
	})
	return positions[:length]
}

// each calls a function for each block with a different random block.
//
// Parameters:
//   - count: the number of blocks.
//   - f: gets the index of the block in the output and in the input.
func (s *shufflePixels) each(count int, f func(to, from int)) {
	random := lfg.New(s.seed)
	used := make([]bool, count)
	for block := 0; block < count; {
		if other := int(random.Next() % uint32(count)); !used[other] {
			used[other] = true
			if s.inverse {
				f(other, block)
			} else {
				f(block, other)
			}
			block++
		}
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *shufflePixels) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		in := pixels.PlaneRows(frame)
		for plane, dst := range pixels.PlaneRows(out) {
			if s.mode == shuffleRows {
				for y := range dst.Height {
					copy(dst.Row(y), in[plane].Row(s.lines[y]))
				}
			} else if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
				shufflePlane[uint16](s, dst, in[plane])
			} else {
				shufflePlane[uint8](s, dst, in[plane])
			}
		}
	})
}

// shufflePlane moves the columns or the blocks of a plane.
//
// Parameters:
//   - s: the filter.
//   - dst: receives the plane.
//   - src: the plane of the input.
func shufflePlane[T uint8 | uint16](s *shufflePixels, dst, src pixels.RowSet) {
	if s.mode == shuffleColumns {
		for y := range dst.Height {
			row, from := avutil.View[T](dst.Row(y)), avutil.View[T](src.Row(y))
			for x, position := range s.lines[:len(row)] {
				row[x] = from[position]
			}
		}
		return
	}
	data, stride := avutil.View[T](src.Data), src.Stride/int(unsafe.Sizeof(T(0)))
	points := s.points
	for y := range dst.Height {
		row := avutil.View[T](dst.Row(y))
		for x, p := range points[:len(row)] {
			row[x] = data[int(p.y)*stride+int(p.x)]
		}
		points = points[len(row):]
	}
}
