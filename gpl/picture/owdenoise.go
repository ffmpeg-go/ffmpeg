// a filter that removes noise with overcomplete wavelets
// Copyright (c) 2007 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavfilter/vf_owdenoise.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "owdenoise", Description: "Denoise using wavelets.", Timeline: avfilter.GenericTimeline,
		Options: []string{"depth", "luma_strength", "chroma_strength"}, Aliases: map[string]string{"ls": "luma_strength", "cs": "chroma_strength"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &overcompleteDenoiser{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva444p yuva422p yuva420p "+pixels.YUVFormats16),
				depth:        o.Int("depth", 8, 8, 16),
				strengths:    [2]float64{o.Float("luma_strength", 1, 0, 1000), o.Float("chroma_strength", 1, 0, 1000)},
			}, nil
		},
	})
}

// waveletTaps are the first five factors of a symmetrical filter with nine factors. The first one is for the middle.
type waveletTaps [5]float64

// newWaveletTaps multiplies the factors by a number.
//
// Parameters:
//   - scale: the number.
//   - taps: the factors.
func newWaveletTaps(scale float64, taps ...float64) (t waveletTaps) {
	for i, v := range taps {
		t[i] = v * scale
	}
	return t
}

var (
	splitLow   = newWaveletTaps(math.Sqrt2, 0.6029490182363579, 0.2668641184428723, -0.07822326652898785, -0.01686411844287495, 0.02674875741080976)
	splitHigh  = waveletTaps{1.115087052456994 / math.Sqrt2, -0.5912717631142470 / math.Sqrt2, -0.05754352622849957 / math.Sqrt2, 0.09127176311424948 / math.Sqrt2}
	joinLow    = waveletTaps{1.115087052456994 / math.Sqrt2, 0.5912717631142470 / math.Sqrt2, -0.05754352622849957 / math.Sqrt2, -0.09127176311424948 / math.Sqrt2}
	joinHigh   = newWaveletTaps(math.Sqrt2, 0.6029490182363579, -0.2668641184428723, -0.07822326652898785, 0.01686411844287495, 0.02674875741080976)
	waveDither = [8][8]uint8{
		{0, 48, 12, 60, 3, 51, 15, 63}, {32, 16, 44, 28, 35, 19, 47, 31}, {8, 56, 4, 52, 11, 59, 7, 55}, {40, 24, 36, 20, 43, 27, 39, 23},
		{2, 50, 14, 62, 1, 49, 13, 61}, {34, 18, 46, 30, 33, 17, 45, 29}, {10, 58, 6, 54, 9, 57, 5, 53}, {42, 26, 38, 22, 41, 25, 37, 21},
	}
)

// waveNeighbors has the rows with the four values before a value, the value, and the four values after it.
type waveNeighbors [9][]float32

// overcompleteDenoiser divides the picture into frequency bands and makes the values in each band smaller. The number of
// values stays the same in each band, thus the result does not depend on the position of the content.
type overcompleteDenoiser struct {
	pixels.FormatFilter
	depth     int
	strengths [2]float64 // For luma and for chroma.

	width, height int            // The size of the plane.
	bands         [][4][]float32 // The bands for each level. The first two bands of each level have the lowest frequencies.
	halves        [2][]float32   // The result of the pass in one direction.
	padded        [2][]float32   // A row with reflected values on the two sides.
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *overcompleteDenoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) {
		for p := range min(len(frame.Data), 3) {
			strength := d.strengths[min(p, 1)]
			if strength == 0 {
				continue
			}
			d.width, d.height = pixels.PlaneSize(frame, p)
			levels := d.allocate()
			image := d.bands[0][0]
			if frame.PixelFormat.Descriptor().Component[0].Depth <= 8 {
				readWaves[uint8](image, frame, p, d.width, d.height)
				d.denoise(levels, strength)
				for y := range d.height {
					roundWaves(pixels.PlaneRow[uint8](frame, p, y, d.width), image[y*d.width:], y)
				}
			} else {
				readWaves[uint16](image, frame, p, d.width, d.height)
				d.denoise(levels, strength)
				for y := range d.height {
					row := pixels.PlaneRow[uint16](frame, p, y, d.width)
					for x, v := range image[y*d.width:][:d.width] {
						row[x] = uint16(int32(v))
					}
				}
			}
		}
	})
}

// allocate makes the memory for a plane, and returns the number of levels that the size permits.
func (d *overcompleteDenoiser) allocate() int {
	levels := d.depth
	for levels > 0 && 1<<levels > min(d.width, d.height) {
		levels--
	}
	size := d.width * d.height
	resize := func(s *[]float32, size int) {
		if cap(*s) < size {
			*s = make([]float32, size)
		}
		*s = (*s)[:size]
	}
	for len(d.bands) <= levels {
		d.bands = append(d.bands, [4][]float32{})
	}
	resize(&d.bands[0][0], size)
	for level := 1; level <= levels; level++ {
		for i := range d.bands[level] {
			resize(&d.bands[level][i], size)
		}
	}
	for i := range d.halves {
		resize(&d.halves[i], size)
		resize(&d.padded[i], d.width+8<<max(levels-1, 0))
	}
	return levels
}

// readWaves converts a plane to real numbers.
//
// Parameters:
//   - dst: the result.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - width, height: the size of the plane.
func readWaves[T uint8 | uint16](dst []float32, frame *avutil.Frame, plane, width, height int) {
	for y := range height {
		for x, v := range pixels.PlaneRow[T](frame, plane, y, width) {
			dst[y*width+x] = float32(v)
		}
	}
}

// roundWaves converts a row to integers with a pattern that hides the rounding.
//
// Parameters:
//   - dst: the result.
//   - src: the numbers.
//   - y: the index of the row.
func roundWaves(dst []uint8, src []float32, y int) {
	var offsets [8]float64
	for x := range offsets {
		offsets[x] = float64(waveDither[x][y&7]) * (1.0 / 64)
	}
	for x, v := range src[:len(dst)] {
		dst[x] = pixels.ClipUint8(int(float64(v) + offsets[x&7] + 1.0/128))
	}
}

// denoise changes the picture in the first band.
//
// Parameters:
//   - levels: the number of times to divide the lowest band.
//   - strength: the number to remove from the values.
func (d *overcompleteDenoiser) denoise(levels int, strength float64) {
	for i := range levels {
		d.split(d.bands[i][0], &d.bands[i+1], 1<<i)
		for _, band := range d.bands[i+1][1:] {
			shrinkWaves(band, strength)
		}
	}
	for i := levels - 1; i >= 0; i-- {
		d.join(d.bands[i][0], &d.bands[i+1], 1<<i)
	}
}

// shrinkWaves moves the values nearer to zero.
//
// Parameters:
//   - band: the values.
//   - strength: the distance.
func shrinkWaves(band []float32, strength float64) {
	for i, v := range band {
		v := float64(v)
		switch {
		case v > strength:
			v -= strength
		case v < -strength:
			v += strength
		default:
			v = 0
		}
		band[i] = float32(v)
	}
}

// split divides a picture into four bands.
//
// Parameters:
//   - src: the picture.
//   - bands: the result.
//   - step: the distance between the values that belong together.
func (d *overcompleteDenoiser) split(src []float32, bands *[4][]float32, step int) {
	for y := range d.height {
		rows := d.columns(0, src, y, step)
		joinTaps(d.row(d.halves[0], y), &rows, &splitLow)
		joinTaps(d.row(d.halves[1], y), &rows, &splitHigh)
	}
	for i, half := range d.halves {
		for y := range d.height {
			rows := d.rows(half, y, step)
			joinTaps(d.row(bands[2*i], y), &rows, &splitLow)
			joinTaps(d.row(bands[2*i+1], y), &rows, &splitHigh)
		}
	}
}

// join is the inverse of [overcompleteDenoiser.split].
//
// Parameters:
//   - dst: the picture.
//   - bands: the bands.
//   - step: the distance between the values that belong together.
func (d *overcompleteDenoiser) join(dst []float32, bands *[4][]float32, step int) {
	for i, half := range d.halves {
		for y := range d.height {
			low, high := d.rows(bands[2*i], y, step), d.rows(bands[2*i+1], y, step)
			joinBands(d.row(half, y), &low, &high)
		}
	}
	for y := range d.height {
		low, high := d.columns(0, d.halves[0], y, step), d.columns(1, d.halves[1], y, step)
		joinBands(d.row(dst, y), &low, &high)
	}
}

// row returns a row of a picture.
//
// Parameters:
//   - data: the picture.
//   - y: the index of the row.
func (d *overcompleteDenoiser) row(data []float32, y int) []float32 {
	return data[y*d.width:][:d.width]
}

// rows returns the neighbors above and below a row.
//
// Parameters:
//   - data: the picture.
//   - y: the index of the row.
//   - step: the distance between the neighbors.
func (d *overcompleteDenoiser) rows(data []float32, y, step int) (n waveNeighbors) {
	first := y % step
	last := (d.height - 1 - first) / step
	for i := range n {
		n[i] = d.row(data, first+step*reflectIndex(y/step+i-4, last))
	}
	return n
}

// columns returns the neighbors at the left and right side of all values in a row.
//
// Parameters:
//   - buffer: the index of the buffer that keeps the values.
//   - data: the picture.
//   - y: the index of the row.
//   - step: the distance between the neighbors.
func (d *overcompleteDenoiser) columns(buffer int, data []float32, y, step int) (n waveNeighbors) {
	border := 4 * step
	padded, row := d.padded[buffer], d.row(data, y)
	copy(padded[border:], row)
	for x := range border {
		first := x % step
		padded[x] = row[first+step*reflectIndex(x/step-4, (d.width-1-first)/step)]
		first = (d.width + x) % step
		padded[border+d.width+x] = row[first+step*reflectIndex((d.width+x)/step, (d.width-1-first)/step)]
	}
	for i := range n {
		n[i] = padded[i*step:][:d.width]
	}
	return n
}

// joinTaps calculates the values of a symmetrical filter.
//
// Parameters:
//   - dst: the result.
//   - n: the neighbors.
//   - taps: the factors.
func joinTaps(dst []float32, n *waveNeighbors, taps *waveletTaps) {
	for x := range dst {
		dst[x] = float32(n.sum(x, taps))
	}
}

// joinBands calculates the mean value of two symmetrical filters.
//
// Parameters:
//   - dst: the result.
//   - low, high: the neighbors in the two bands.
func joinBands(dst []float32, low, high *waveNeighbors) {
	for x := range dst {
		dst[x] = float32((low.sum(x, &joinLow) + high.sum(x, &joinHigh)) * 0.5)
	}
}

// sum returns the sum of the neighbors, multiplied by the factors of a filter.
//
// Parameters:
//   - x: the position of the value.
//   - taps: the factors.
func (n *waveNeighbors) sum(x int, taps *waveletTaps) float64 {
	sum := float64(float64(n[4][x]) * taps[0])
	sum += float64(taps[1] * float64(n[3][x]+n[5][x]))
	sum += float64(taps[2] * float64(n[2][x]+n[6][x]))
	sum += float64(taps[3] * float64(n[1][x]+n[7][x]))
	return sum + float64(taps[4]*float64(n[0][x]+n[8][x]))
}
