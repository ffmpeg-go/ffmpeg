// structural similarity of two videos
// Copyright (c) 2003 Loren Merritt
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/vf_ssim.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// similarity calculates the structural similarity (SSIM). It uses blocks of 8x8 values with a distance of 4 values.
type similarity struct{ comparison }

// newSimilarity returns the filter ssim.
//
// Parameters:
//   - c: the common part.
//   - o: the options.
func newSimilarity(c comparison, o *avutil.Options) (avfilter.Filter, error) {
	s := &similarity{c}
	s.Formats = pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + "gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 " + pixels.GrayFormats
	var err error
	s.file, err = avfilter.OpenReport(o.String("stats_file", ""))
	return s, err
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *similarity) ConfigureOutput(out *avfilter.Link) error {
	return s.start(out, [2]string{"YUVA", "RGBA"}, s.compare)
}

// decibels converts a similarity to a logarithmic scale.
//
// Parameters:
//   - v: the similarity of a number of frames.
//   - frames: the number of frames.
func decibels(v, frames float64) float64 {
	if math.Abs(frames-v) <= 1e-9 {
		return math.Inf(1)
	}
	return 10 * libm.Log10(frames/(frames-v))
}

// compare compares two frames.
//
// Parameters:
//   - main, second: the frames.
func (s *similarity) compare(main, second *avutil.Frame) error {
	s.warnRanges(main, second)
	compare := planeSimilarity[uint8]
	if main.PixelFormat.Descriptor().Component[0].Depth > 8 {
		compare = planeSimilarity[uint16]
	}
	values, mean := make([]float64, len(s.planes)), 0.0
	for i := range values {
		values[i] = compare(main, second, i, nil)
		mean += float64(s.weights[i] * values[i])
	}
	s.add(values, mean)
	var line strings.Builder
	fmt.Fprintf(&line, "n:%d ", s.frames)
	for i, plane := range s.planes {
		note(main, "ssim."+s.letters[i:i+1], values[plane])
		line.WriteString(avutil.Format("%c:%f ", s.letters[i], values[plane]))
	}
	note(main, "ssim.All", mean)
	note(main, "ssim.dB", decibels(mean, 1))
	if s.file == nil {
		return nil
	}
	_, err := io.WriteString(s.file, line.String()+avutil.Format("All:%f (%f)\n", mean, decibels(mean, 1)))
	return err
}

// Close implements [avfilter.Closer].
func (s *similarity) Close() {
	if s.frames > 0 {
		var text strings.Builder
		count := float64(s.frames)
		for i, plane := range s.planes {
			text.WriteString(avutil.Format(" %c:%f (%f)", s.letters[i], s.sums[plane]/count, decibels(s.sums[plane], count)))
		}
		s.Context.Log("SSIM%s %s", text.String(), avutil.Format("All:%f (%f)", s.sum/count, decibels(s.sum, count)))
		s.frames = 0
	}
	s.closeFile()
	s.Synchronizer.Close()
}

// blockSums has the sums of a block in two pictures.
type blockSums struct {
	first, second int // The sums of the values.
	squares       int // The sum of the squared values of the two pictures.
	products      int // The sum of the products of the two pictures.
}

// add returns the sums for two blocks.
//
// Parameters:
//   - b: the sums of the second block.
func (a blockSums) add(b blockSums) blockSums {
	return blockSums{a.first + b.first, a.second + b.second, a.squares + b.squares, a.products + b.products}
}

// planeSimilarity returns the mean similarity of the blocks in a plane.
//
// Parameters:
//   - main, second: the frames.
//   - plane: the index of the plane.
//   - weights: the weight of each block. If it is nil, all blocks have the same weight.
func planeSimilarity[T uint8 | uint16](main, second *avutil.Frame, plane int, weights []float64) float64 {
	width, height := pixels.PlaneSize(main, plane)
	columns, rows := width/4, height/4
	limit := float64(int(1)<<main.PixelFormat.Descriptor().Component[0].Depth - 1)
	c1, c2 := int(float64(.01*.01*limit*limit*64)+.5), int(float64(.03*.03*limit*limit*64*63)+.5)
	above, below := make([]blockSums, columns), make([]blockSums, columns)
	total, weight := 0.0, 0.0
	for row := range rows {
		above, below = below, above
		var a, b [4][]T
		for i := range a {
			a[i] = pixels.PlaneRow[T](main, plane, 4*row+i, 4*columns)
			b[i] = pixels.PlaneRow[T](second, plane, 4*row+i, 4*columns)
		}
		if x, ok := any(a).([4][]uint8); ok {
			sumByteBlocks.Best(below, x, any(b).([4][]uint8))
		} else {
			sumBlocks(below, a, b)
		}
		if row == 0 {
			continue
		}
		for x := range columns - 1 {
			block := above[x].add(above[x+1]).add(below[x]).add(below[x+1])
			v := float64(block.similarity(c1, c2))
			if weights != nil {
				w := weights[(row-1)*(columns-1)+x]
				v = float64(v * w)
				weight += w
			}
			total += v
		}
	}
	if weights == nil {
		weight = float64((columns - 1) * (rows - 1))
	}
	return total / weight
}

// sumBlocks calculates the sums for a row of blocks with 4x4 values.
//
// Parameters:
//   - sums: receives the sums.
//   - a, b: the rows of the two pictures.
func sumBlocks[T uint8 | uint16](sums []blockSums, a, b [4][]T) {
	for i := range sums {
		var s blockSums
		for y := range a {
			p, q := a[y][4*i:][:4], b[y][4*i:][:4]
			for x := range p {
				v, w := int(p[x]), int(q[x])
				s.first += v
				s.second += w
				s.squares += v*v + w*w
				s.products += v * w
			}
		}
		sums[i] = s
	}
}

// sumByteBlocks is [sumBlocks] for bytes. It has a version with vectors.
var sumByteBlocks = kernel.New(sumBlocks[uint8])

// similarity returns the similarity of a block with 8x8 values.
//
// Parameters:
//   - c1, c2: constants that prevent a division by small numbers.
func (a blockSums) similarity(c1, c2 int) float32 {
	means, powers := a.first*a.second, a.first*a.first+a.second*a.second
	variances, covariance := 64*a.squares-powers, 64*a.products-means
	return float32(2*means+c1) * float32(2*covariance+c2) / (float32(powers+c1) * float32(variances+c2))
}
