// Common code for the Vorbis encoder and decoder
// Copyright (c) 2005 Denes Balatoni ( dbalatoni programozo hu )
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

// Ported to Go from libavcodec/vorbis.c and libavcodec/vorbis_data.c in FFmpeg 9.1.

package vorbis

import (
	"fmt"
	"math"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

const longName = "Vorbis"

// channelOrder gives the position of each channel of a frame in the stream. The index is the number of channels minus one.
var channelOrder = [8][]uint8{
	{0},
	{0, 1},
	{0, 2, 1},
	{0, 1, 2, 3},
	{0, 2, 1, 3, 4},
	{0, 2, 1, 5, 3, 4},
	{0, 2, 1, 6, 5, 3, 4},
	{0, 2, 1, 7, 5, 6, 3, 4},
}

// layoutNames contains the layouts of the streams with 1 to 8 channels.
var layoutNames = [8]string{"mono", "stereo", "3.0", "quad", "5.0", "5.1", "6.1", "7.1"}

// layoutOf returns the layout for a number of channels.
//
// Parameters:
//   - channels: the number of channels.
func layoutOf(channels int) avutil.ChannelLayout {
	if channels > len(layoutNames) {
		return avutil.ChannelLayout{Channels: channels}
	}
	layout, _ := avutil.ParseLayout(layoutNames[channels-1])
	return layout
}

// newWindow returns the first half of the window function for a block.
//
// Parameters:
//   - size: the number of samples in the block.
func newWindow(size int) []float32 {
	window := make([]float32, size/2)
	for i := range window {
		v := libm.Sin((float64(i) + 0.5) / float64(size) * math.Pi)
		v = libm.Sin(math.Pi / 2 * v * v)
		window[i] = float32(math.Round(v*1e10) / 1e10) // The table of FFmpeg has 10 digits.
	}
	return window
}

// assignCodes finds the codes of a codebook from their lengths. Each code is the first one that is free. The result is an
// error if the codes do not fit, or if some codes are not in use.
//
// Parameters:
//   - lengths: the lengths, from 0 to 32. Zero means that there is no code.
func assignCodes(lengths []uint8) ([]uint32, error) {
	codes := make([]uint32, len(lengths))
	incorrect := fmt.Errorf("the lengths of the Vorbis codes are not correct: %w", avutil.ErrInvalidData)
	var free [33]uint32 // For each length, a code that is free. Zero shows that there is none, because all zeros is the first code.
	count := 0
	for i, length := range lengths {
		if length == 0 {
			continue
		}
		if count++; count == 1 {
			for j := range length {
				free[j+1] = 1 << j
			}
			continue
		}
		// Take the longest free code that is not longer than necessary. The rest of its codes is free after that.
		from := length
		for from > 0 && free[from] == 0 {
			from--
		}
		if from == 0 {
			return nil, incorrect
		}
		code := free[from]
		free[from] = 0
		for j := from + 1; j <= length; j++ {
			free[j] = code + 1<<(j-1)
		}
		codes[i] = code
	}
	if count > 1 && free != [33]uint32{} {
		return nil, incorrect
	}
	return codes, nil
}

// rootOf returns the largest integer whose power is not larger than a number.
//
// Parameters:
//   - number: the number.
//   - exponent: the exponent of the power. It is more than zero.
func rootOf(number, exponent int) int {
	for root := 1; ; root++ {
		power := uint32(root)
		for range exponent - 1 {
			power *= uint32(root)
		}
		if power > uint32(number) {
			return root - 1
		}
	}
}

// curve is the form of a floor of type 1. It has points at fixed positions, and straight lines between them.
type curve struct {
	points []point
	order  []int // The points from the lowest position to the highest one.
}

// point is a point of a [curve]. The decoder predicts its height from two of the points before it in the list.
type point struct{ x, low, high int }

// newCurve prepares a curve.
//
// Parameters:
//   - positions: the positions of the points. The first two are the start and the end.
func newCurve(positions []int) (*curve, error) {
	c := &curve{make([]point, len(positions)), make([]int, len(positions))}
	for i, x := range positions {
		p := point{x: x, low: 0, high: 1}
		for j := 2; j < i; j++ {
			other := positions[j]
			if other < x && other > positions[p.low] {
				p.low = j
			}
			if other >= x && other < positions[p.high] {
				p.high = j
			}
		}
		c.points[i], c.order[i] = p, i
	}
	slices.SortStableFunc(c.order, func(a, b int) int { return positions[a] - positions[b] })
	for i, index := range c.order[1:] {
		if positions[index] == positions[c.order[i]] {
			return nil, fmt.Errorf("a Vorbis floor has two points at the same position: %w", avutil.ErrInvalidData)
		}
	}
	return c, nil
}

// predict calculates the height of a point from the line between two points before it.
//
// Parameters:
//   - index: the point.
//   - heights: the heights of the points before it.
func (c *curve) predict(index int, heights []uint16) int {
	p := c.points[index]
	low, high := c.points[p.low], c.points[p.high]
	change := int(heights[p.high]) - int(heights[p.low])
	return int(heights[p.low]) + change*(p.x-low.x)/(high.x-low.x)
}

// render writes the values of the curve.
//
// Parameters:
//   - dst: the function fills it.
//   - heights: the heights of the points.
//   - used: tells which points are in use. The first one always is.
//   - multiplier: the function multiplies the heights by it.
func (c *curve) render(dst []float32, heights []uint16, used []bool, multiplier int) {
	x, y := 0, int(heights[0])*multiplier
	for _, index := range c.order[1:] {
		if x >= len(dst) {
			return
		}
		if used[index] {
			nextX, nextY := c.points[index].x, int(heights[index])*multiplier
			renderLine(dst, x, y, min(nextX, len(dst)), nextY)
			x, y = nextX, nextY
		}
	}
	if x < len(dst) {
		renderLine(dst, x, y, len(dst), y)
	}
}

// renderLine writes the values of a line. It uses only integers, as the algorithm of Bresenham.
//
// Parameters:
//   - dst: the values.
//   - x0, y0: the start.
//   - x1, y1: the end. It is not a part of the line.
func renderLine(dst []float32, x0, y0, x1, y1 int) {
	width, change, step := x1-x0, y1-y0, 1
	base := change / width
	rest := change - base*width
	if change < 0 {
		step, rest = -1, -rest
	}
	y, e := y0, -width
	for i := range dst[x0:x1] {
		dst[x0+i] = decibels[min(max(y, 0), 255)]
		y += base
		if e += rest; e >= 0 {
			e -= width
			y += step
		}
	}
}

// decibels converts a height of a [curve] to a factor. Each step is approximately 0.55 dB.
var decibels = [256]float32{
	1.0649863e-07, 1.1341951e-07, 1.2079015e-07, 1.2863978e-07, 1.3699951e-07, 1.4590251e-07, 1.5538408e-07, 1.6548181e-07,
	1.7623575e-07, 1.8768855e-07, 1.9988561e-07, 2.128753e-07, 2.2670913e-07, 2.4144197e-07, 2.5713223e-07, 2.7384213e-07,
	2.9163793e-07, 3.1059021e-07, 3.3077411e-07, 3.5226968e-07, 3.7516214e-07, 3.9954229e-07, 4.2550680e-07, 4.5315863e-07,
	4.8260743e-07, 5.1396998e-07, 5.4737065e-07, 5.8294187e-07, 6.2082472e-07, 6.6116941e-07, 7.0413592e-07, 7.4989464e-07,
	7.9862701e-07, 8.5052630e-07, 9.0579828e-07, 9.6466216e-07, 1.0273513e-06, 1.0941144e-06, 1.1652161e-06, 1.2409384e-06,
	1.3215816e-06, 1.4074654e-06, 1.4989305e-06, 1.5963394e-06, 1.7000785e-06, 1.8105592e-06, 1.9282195e-06, 2.0535261e-06,
	2.1869758e-06, 2.3290978e-06, 2.4804557e-06, 2.6416497e-06, 2.8133190e-06, 2.9961443e-06, 3.1908506e-06, 3.3982101e-06,
	3.6190449e-06, 3.8542308e-06, 4.1047004e-06, 4.3714470e-06, 4.6555282e-06, 4.9580707e-06, 5.2802740e-06, 5.6234160e-06,
	5.9888572e-06, 6.3780469e-06, 6.7925283e-06, 7.2339451e-06, 7.7040476e-06, 8.2047000e-06, 8.7378876e-06, 9.3057248e-06,
	9.9104632e-06, 1.0554501e-05, 1.1240392e-05, 1.1970856e-05, 1.2748789e-05, 1.3577278e-05, 1.4459606e-05, 1.5399272e-05,
	1.6400004e-05, 1.7465768e-05, 1.8600792e-05, 1.9809576e-05, 2.1096914e-05, 2.2467911e-05, 2.3928002e-05, 2.5482978e-05,
	2.7139006e-05, 2.8902651e-05, 3.0780908e-05, 3.2781225e-05, 3.4911534e-05, 3.7180282e-05, 3.9596466e-05, 4.2169667e-05,
	4.4910090e-05, 4.7828601e-05, 5.0936773e-05, 5.4246931e-05, 5.7772202e-05, 6.1526565e-05, 6.5524908e-05, 6.9783085e-05,
	7.4317983e-05, 7.9147585e-05, 8.4291040e-05, 8.9768747e-05, 9.5602426e-05, 0.00010181521, 0.00010843174, 0.00011547824,
	0.00012298267, 0.00013097477, 0.00013948625, 0.00014855085, 0.00015820453, 0.00016848555, 0.00017943469, 0.00019109536,
	0.00020351382, 0.00021673929, 0.00023082423, 0.00024582449, 0.00026179955, 0.00027881276, 0.00029693158, 0.00031622787,
	0.00033677814, 0.00035866388, 0.00038197188, 0.00040679456, 0.00043323036, 0.00046138411, 0.00049136745, 0.00052329927,
	0.00055730621, 0.00059352311, 0.00063209358, 0.00067317058, 0.00071691700, 0.00076350630, 0.00081312324, 0.00086596457,
	0.00092223983, 0.00098217216, 0.0010459992, 0.0011139742, 0.0011863665, 0.0012634633, 0.0013455702, 0.0014330129,
	0.0015261382, 0.0016253153, 0.0017309374, 0.0018434235, 0.0019632195, 0.0020908006, 0.0022266726, 0.0023713743,
	0.0025254795, 0.0026895994, 0.0028643847, 0.0030505286, 0.0032487691, 0.0034598925, 0.0036847358, 0.0039241906,
	0.0041792066, 0.0044507950, 0.0047400328, 0.0050480668, 0.0053761186, 0.0057254891, 0.0060975636, 0.0064938176,
	0.0069158225, 0.0073652516, 0.0078438871, 0.0083536271, 0.0088964928, 0.009474637, 0.010090352, 0.010746080,
	0.011444421, 0.012188144, 0.012980198, 0.013823725, 0.014722068, 0.015678791, 0.016697687, 0.017782797,
	0.018938423, 0.020169149, 0.021479854, 0.022875735, 0.024362330, 0.025945531, 0.027631618, 0.029427276,
	0.031339626, 0.033376252, 0.035545228, 0.037855157, 0.040315199, 0.042935108, 0.045725273, 0.048696758,
	0.051861348, 0.055231591, 0.058820850, 0.062643361, 0.066714279, 0.071049749, 0.075666962, 0.080584227,
	0.085821044, 0.091398179, 0.097337747, 0.10366330, 0.11039993, 0.11757434, 0.12521498, 0.13335215,
	0.14201813, 0.15124727, 0.16107617, 0.17154380, 0.18269168, 0.19456402, 0.20720788, 0.22067342,
	0.23501402, 0.25028656, 0.26655159, 0.28387361, 0.30232132, 0.32196786, 0.34289114, 0.36517414,
	0.38890521, 0.41417847, 0.44109412, 0.46975890, 0.50028648, 0.53279791, 0.56742212, 0.60429640,
	0.64356699, 0.68538959, 0.72993007, 0.77736504, 0.82788260, 0.88168307, 0.9389798, 1.,
}
