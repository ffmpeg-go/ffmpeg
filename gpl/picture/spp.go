// a simple filter that removes the noise of a video codec
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2013 Clément Bœsch <u pkh me>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_spp.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// simpleLevels is the largest quality of the filter spp.
const simpleLevels = 6

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "spp", Description: "Apply a simple post processing filter.", Timeline: avfilter.InternalTimeline,
		Options: []string{"quality", "qp", "mode", "use_bframe_qp"}, Commands: avfilter.Only("quality"),
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &simplePostProcessor{
				quality: o.Int("quality", 3, 0, simpleLevels),
				soft:    o.NamedInt("mode", 0, 0, 1, map[string]int{"hard": 0, "soft": 1}) == 1,
			}
			s.postProcessor = postProcessor{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuvj444p yuvj422p yuvj420p yuvj440p "+
					"yuv444p10 yuv422p10 yuv420p10 yuv444p9 yuv422p9 yuv420p9 gray gbrp gbrp9 gbrp10"),
				constant: o.Int("qp", 0, 0, 63), skipB: !o.Bool("use_bframe_qp", false), inactive: s.quality == 0,
			}
			return s, nil
		},
	})
}

// simplePostProcessor removes small coefficients from the transform of blocks at many positions, and calculates the mean value of the
// results.
type simplePostProcessor struct {
	postProcessor
	quality int  // The base-2 logarithm of the number of positions.
	soft    bool // Make also the large coefficients smaller.
	sums    []uint16
}

// Succeed implements [avfilter.Successor].
func (s *simplePostProcessor) Succeed(previous avfilter.Filter) {
	s.saved = previous.(*simplePostProcessor).saved
}

// simplePositions has the positions of the blocks. The positions for the quality n start at the index 1<<n.
var simplePositions = [2 << simpleLevels][2]int{
	{}, {0, 0},
	{0, 0}, {4, 4},
	{0, 0}, {2, 2}, {6, 4}, {4, 6},
	{0, 0}, {5, 1}, {2, 2}, {7, 3}, {4, 4}, {1, 5}, {6, 6}, {3, 7},

	{0, 0}, {4, 0}, {1, 1}, {5, 1}, {3, 2}, {7, 2}, {2, 3}, {6, 3},
	{0, 4}, {4, 4}, {1, 5}, {5, 5}, {3, 6}, {7, 6}, {2, 7}, {6, 7},

	{0, 0}, {0, 2}, {0, 4}, {0, 6}, {1, 1}, {1, 3}, {1, 5}, {1, 7},
	{2, 0}, {2, 2}, {2, 4}, {2, 6}, {3, 1}, {3, 3}, {3, 5}, {3, 7},
	{4, 0}, {4, 2}, {4, 4}, {4, 6}, {5, 1}, {5, 3}, {5, 5}, {5, 7},
	{6, 0}, {6, 2}, {6, 4}, {6, 6}, {7, 1}, {7, 3}, {7, 5}, {7, 7},

	{0, 0}, {4, 4}, {0, 4}, {4, 0}, {2, 2}, {6, 6}, {2, 6}, {6, 2},
	{0, 2}, {4, 6}, {0, 6}, {4, 2}, {2, 0}, {6, 4}, {2, 4}, {6, 0},
	{1, 1}, {5, 5}, {1, 5}, {5, 1}, {3, 3}, {7, 7}, {3, 7}, {7, 3},
	{1, 3}, {5, 7}, {1, 7}, {5, 3}, {3, 1}, {7, 5}, {3, 5}, {7, 1},
	{0, 1}, {4, 5}, {0, 5}, {4, 1}, {2, 3}, {6, 7}, {2, 7}, {6, 3},
	{0, 3}, {4, 7}, {0, 7}, {4, 3}, {2, 1}, {6, 5}, {2, 5}, {6, 1},
	{1, 0}, {5, 4}, {1, 4}, {5, 0}, {3, 2}, {7, 6}, {3, 6}, {7, 2},
	{1, 2}, {5, 6}, {1, 6}, {5, 2}, {3, 0}, {7, 4}, {3, 4}, {7, 0},
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *simplePostProcessor) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	limit := 1<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
	return s.process(frame, func(p *postPlane) {
		// The sums have the same positions as the pixels with the border.
		stride := p.width + 3*postBorder
		if size := stride * (p.height + 3*postBorder); len(s.sums) < size {
			s.sums = make([]uint16, size)
		}
		read, forward, inverse := blocks.Read.Best, blocks.Forward.Best, blocks.Inverse.Best
		if p.pixelBytes == 2 {
			read, forward, inverse = readDeepPixels, blocks.ForwardDeep.Best, blocks.InverseDeep.Best
		}
		positions := simplePositions[1<<s.quality:][:1<<s.quality]
		var block blocks.Block
		for y := 0; y < p.height+8; y += 8 {
			clear(s.sums[(y+8)*stride:][:8*stride])
			for x := 0; x < p.width+8; x += 8 {
				threshold := int32(16*max(p.quantizer(x, y), 1) - 1)
				for _, position := range positions {
					left, top := x+position[0], y+position[1]
					read(&block, p.src.Data[top*p.src.Stride+left*p.pixelBytes:], p.src.Stride)
					forward(&block)
					s.limit(&block, threshold)
					inverse(&block)
					addToSums(s.sums[top*stride+left:], stride, &block)
				}
			}
			if y == 0 {
				continue
			}
			for row := range min(8, p.height+8-y) {
				sums, dither := s.sums[(y+row)*stride+8:][:p.width], &blockDither[row]
				if p.pixelBytes == 1 {
					storeSums(p.dst.Row(y-8+row), sums, dither, simpleLevels-s.quality, 6, 0, limit)
				} else {
					storeSums(avutil.View[uint16](p.dst.Row(y-8+row)), sums, dither, simpleLevels-s.quality, 5, 1, limit)
				}
			}
		}
	})
}

// limit removes the small coefficients of a block, and divides the other ones by 8.
//
// Parameters:
//   - b: the block.
//   - threshold: the largest coefficient to remove.
func (s *simplePostProcessor) limit(b *blocks.Block, threshold int32) {
	first := (int32(b[0]) + 4) >> 3
	moved := int32(0)
	if s.soft {
		moved = threshold
	}
	for i, v := range b {
		level := int32(v)
		switch {
		case level > threshold:
			b[i] = int16((level - moved + 4) >> 3)
		case level < -threshold:
			b[i] = int16((level + moved + 4) >> 3)
		default:
			b[i] = 0
		}
	}
	b[0] = int16(first)
}

// readDeepPixels copies pixels with 16 bits to a block.
//
// Parameters:
//   - b: gets the pixels.
//   - src: the pixels.
//   - stride: the distance between two rows in bytes.
func readDeepPixels(b *blocks.Block, src []byte, stride int) {
	for y := range 8 {
		copy(b[y*8:][:8], avutil.View[int16](src[y*stride:][:16]))
	}
}

// addToSums adds a block to the sums.
//
// Parameters:
//   - sums: the sums.
//   - stride: the distance between two rows of the sums.
//   - b: the block.
func addToSums(sums []uint16, stride int, b *blocks.Block) {
	for y := range 8 {
		row, src := sums[y*stride:][:8], b[y*8:][:8]
		for x := range row {
			row[x] += uint16(src[x])
		}
	}
}

// storeSums converts the sums of a row to pixels.
//
// Parameters:
//   - dst: the pixels.
//   - sums: the sums.
//   - dither: the numbers to add before the rounding.
//   - scale: the base-2 logarithm of the factor for the sums.
//   - shift: the number of bits to remove.
//   - ditherShift: the number of bits to remove from the numbers in dither.
//   - limit: the largest pixel.
func storeSums[T uint8 | uint16](dst []T, sums []uint16, dither *[8]uint8, scale, shift, ditherShift, limit int) {
	for x, sum := range sums[:len(dst)] {
		v := (int(int16(sum))<<scale + int(dither[x&7]>>ditherShift)) >> shift
		dst[x] = T(min(max(v, 0), limit))
	}
}
