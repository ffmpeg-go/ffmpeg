// The filter vif.
// Copyright (c) 2017 Ronald S. Bultje
// Copyright (c) 2017 Ashish Pratap Singh
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_vif.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// fidelityScales is the number of picture sizes that the filter vif compares. Each size is half of the size before it.
const fidelityScales = 4

// fidelityFilters contains the smoothing filter for each picture size.
var fidelityFilters = [fidelityScales][]float32{
	{
		0.00745626912, 0.0142655009, 0.0250313189, 0.0402820669, 0.0594526194, 0.0804751068, 0.0999041125, 0.113746084, 0.118773937,
		0.113746084, 0.0999041125, 0.0804751068, 0.0594526194, 0.0402820669, 0.0250313189, 0.0142655009, 0.00745626912,
	},
	{0.0189780835, 0.0558981746, 0.120920904, 0.192116052, 0.224173605, 0.192116052, 0.120920904, 0.0558981746, 0.0189780835},
	{0.054488685, 0.244201347, 0.402619958, 0.244201347, 0.054488685},
	{0.166378498, 0.667243004, 0.166378498},
}

func init() {
	formats := withoutFormats(pixels.YUVFormats8, "yuva420p", "yuva422p", "yuva444p") + " yuvj411p " +
		withoutFormats(pixels.YUVFormats16, "yuv440p10", "yuv440p12") + " " + pixels.GrayFormats
	registerComparison("vif", "Calculate the VIF between two video streams.", nil, nil, func(c comparison, _ *avutil.Options) (avfilter.Filter, error) {
		c.Formats, c.common = formats, true
		return &fidelity{comparison: c}, nil
	})
}

// fidelity calculates the visual information fidelity. It is the part of the information in the second picture that the first picture
// also has. The filter uses only the first plane.
type fidelity struct {
	comparison
	main, second floatPlane
	smoothed     [2]floatPlane // The smooth pictures.
	products     [3]floatPlane // The squares of the two pictures, and their product.
	means        [3]floatPlane // The smooth products.
	row          []float32     // A smooth row, with a copy of the values near its ends.
	lows, highs  [fidelityScales]float64
}

// floatPlane is a plane with floating-point numbers and without space between the rows.
type floatPlane struct {
	values        []float32
	width, height int
}

// row returns a row of the plane.
//
// Parameters:
//   - y: the index of the row.
func (p *floatPlane) row(y int) []float32 { return p.values[y*p.width:][:p.width] }

// resize changes the size of the plane. The memory must be sufficient.
//
// Parameters:
//   - width, height: the new size.
func (p *floatPlane) resize(width, height int) {
	p.width, p.height, p.values = width, height, p.values[:width*height]
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *fidelity) ConfigureOutput(out *avfilter.Link) error {
	in := f.Context.Inputs[0]
	for _, p := range f.planeList() {
		p.values = make([]float32, in.Width*in.Height)
	}
	f.row = make([]float32, in.Width+len(fidelityFilters[0]))
	for i := range f.lows {
		f.lows[i], f.highs[i] = math.MaxFloat64, -math.MaxFloat64
	}
	return f.start(out, [2]string{"yuva", "rgba"}, f.compare)
}

// planeList returns all planes.
func (f *fidelity) planeList() []*floatPlane {
	list := []*floatPlane{&f.main, &f.second}
	for _, group := range [][]floatPlane{f.smoothed[:], f.products[:], f.means[:]} {
		for i := range group {
			list = append(list, &group[i])
		}
	}
	return list
}

// compare compares two frames.
//
// Parameters:
//   - main, second: the frames.
func (f *fidelity) compare(main, second *avutil.Frame) error {
	for _, p := range f.planeList() {
		p.resize(main.Width, main.Height)
	}
	if depth := main.PixelFormat.Descriptor().Component[0].Depth; depth > 8 {
		loadLuma[uint16](&f.main, main, depth)
		loadLuma[uint16](&f.second, second, depth)
	} else {
		loadLuma[uint8](&f.main, main, depth)
		loadLuma[uint8](&f.second, second, depth)
	}
	for scale, filter := range fidelityFilters {
		if scale > 0 {
			f.halve(&f.main, filter)
			f.halve(&f.second, filter)
			for _, p := range f.planeList() {
				p.resize(f.main.width, f.main.height)
			}
		}
		score := float64(f.score(filter))
		note(main, avutil.Format("vif.scale.%d", scale), score)
		f.sums[scale] += score
		f.lows[scale], f.highs[scale] = min(f.lows[scale], score), max(f.highs[scale], score)
	}
	f.frames++
	return nil
}

// loadLuma converts the first plane of a frame. The numbers are in the range from -128 to 128 for all depths.
//
// Parameters:
//   - dst: receives the numbers.
//   - frame: the frame.
//   - depth: the number of bits in a value.
func loadLuma[T uint8 | uint16](dst *floatPlane, frame *avutil.Frame, depth int) {
	factor := 1 / float32(int(1)<<(depth-8))
	for y := range dst.height {
		row := dst.row(y)
		for x, v := range pixels.PlaneRow[T](frame, 0, y, len(row)) {
			row[x] = float32(float32(v)*factor) - 128
		}
	}
}

// halve smooths a plane and removes each second row and column.
//
// Parameters:
//   - p: the plane.
//   - filter: the smoothing filter.
func (f *fidelity) halve(p *floatPlane, filter []float32) {
	if p.width == 0 || p.height == 0 {
		return // The picture had less than two rows or columns.
	}
	smooth := &f.means[0]
	f.smooth(smooth, p, filter)
	p.resize(p.width/2, p.height/2)
	for y := range p.height {
		row, src := p.row(y), smooth.row(2*y)
		for x := range row {
			row[x] = src[2*x]
		}
	}
}

// smooth applies a filter to the columns and the rows of a plane. The plane continues as a mirror picture at its edges.
//
// Parameters:
//   - dst: receives the result.
//   - src: the plane.
//   - filter: the factors.
func (f *fidelity) smooth(dst, src *floatPlane, filter []float32) {
	half, width := len(filter)/2, src.width
	row := f.row[:width+2*half]
	middle := row[half:][:width]
	for y := range src.height {
		clear(middle)
		for i, factor := range filter {
			audiodsp.MulAdd.Best(middle, src.row(reflectIndex(y+i-half, src.height-1)), factor)
		}
		for i := range half {
			row[i] = middle[reflectIndex(i-half, width-1)]
			row[half+width+i] = middle[reflectIndex(width+i, width-1)]
		}
		result := dst.row(y)
		clear(result)
		for i, factor := range filter {
			audiodsp.MulAdd.Best(result, row[i:][:width], factor)
		}
	}
}

// score compares the pictures in their current size.
//
// Parameters:
//   - filter: the smoothing filter.
func (f *fidelity) score(filter []float32) float32 {
	if f.main.width == 0 || f.main.height == 0 {
		return 1
	}
	f.smooth(&f.smoothed[0], &f.second, filter)
	f.smooth(&f.smoothed[1], &f.main, filter)
	pairs := [3][2]*floatPlane{{&f.second, &f.second}, {&f.main, &f.main}, {&f.second, &f.main}}
	for i, pair := range pairs {
		copy(f.products[i].values, pair[0].values)
		audiodsp.Multiply.Best(f.products[i].values, pair[1].values)
		f.smooth(&f.means[i], &f.products[i], filter)
	}
	var shared, total float32
	for y := range f.main.height {
		a, b := f.information(y)
		shared += a
		total += b
	}
	if total <= 0x1p-23 {
		return 1
	}
	return shared / total
}

// information returns the information of a row that both pictures have, and the information of the second picture.
//
// Parameters:
//   - y: the index of the row.
func (f *fidelity) information(y int) (shared, total float32) {
	const noise, epsilon, gainLimit = 2, 1e-10, 100
	width := f.main.width
	first, second := f.smoothed[0].row(y)[:width], f.smoothed[1].row(y)[:width]
	squaresA, squaresB, products := f.means[0].row(y)[:width], f.means[1].row(y)[:width], f.means[2].row(y)[:width]
	for x, meanA := range first {
		meanB := second[x]
		varianceA := max(squaresA[x]-float32(meanA*meanA), 0)
		varianceB := max(squaresB[x]-float32(meanB*meanB), 0)
		covariance := max(products[x]-float32(meanA*meanB), 0)
		gain := covariance / (varianceA + epsilon)
		rest := varianceB - float32(gain*covariance)
		if varianceA < epsilon {
			gain, rest, varianceA = 0, varianceB, 0
		}
		if varianceB < epsilon {
			gain, rest = 0, 0
		}
		rest, gain = max(rest, epsilon), min(gain, gainLimit)
		shared += libm.Log232(1 + gain*gain*varianceA/(rest+noise))
		total += libm.Log232(1 + float32(varianceA/noise))
	}
	return shared, total
}

// Close implements [avfilter.Closer].
func (f *fidelity) Close() {
	if f.frames > 0 {
		for i, low := range f.lows {
			f.Context.Log("%s", avutil.Format("VIF scale=%d average:%f min:%f: max:%f", i, f.sums[i]/float64(f.frames), low, f.highs[i]))
		}
		f.frames = 0
	}
	f.Synchronizer.Close()
}
