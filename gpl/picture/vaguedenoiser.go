// a filter that removes noise with wavelets
// Copyright (c) 2003 LeFunGus <lefungus@altern.org>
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

// Ported to Go from libavfilter/vf_vaguedenoiser.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// vagueMethod selects how the filter vaguedenoiser changes the values.
type vagueMethod int

const (
	vagueHard    vagueMethod = iota // Make only the small values smaller.
	vagueSoft                       // Move all values nearer to zero.
	vagueGarrote                    // The same, with a small effect on large values.
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "vaguedenoiser", Description: "Apply a Wavelet based Denoiser.", Timeline: avfilter.GenericTimeline,
		Options: []string{"threshold", "method", "nsteps", "percent", "planes", "type"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &vagueDenoiser{
				FormatFilter: pixels.NewFormatFilter(c, pixels.GrayFormats+"yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p yuvj420p yuvj422p "+
					"yuvj440p yuvj444p yuvj411p "+pixels.YUVFormats16+"gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 yuva420p yuva422p yuva444p "+
					pixels.YUVAlphaFormats16+"gbrap gbrap10 gbrap12 gbrap16"),
				threshold: float32(o.Float("threshold", 2, 0, math.MaxFloat64)),
				method:    avutil.Choice(o, "method", vagueGarrote, map[string]vagueMethod{"hard": vagueHard, "soft": vagueSoft, "garrote": vagueGarrote}),
				steps:     o.Int("nsteps", 6, 1, 32),
				percent:   float32(o.Float("percent", 85, 0, 100)),
				planes:    o.Int("planes", 15, 0, 15),
				bayes:     o.NamedInt("type", 0, 0, 1, map[string]int{"universal": 0, "bayes": 1}) == 1,
			}, nil
		},
	})
}

// The factors of the filters that divide a signal into two bands. The filters are symmetrical. Thus only the factors
// from the first one to the middle are here.
var (
	vagueLow  = [5]float32{0.037828455506995, -0.023849465019380, -0.110624404418423, 0.377402855612654, 0.852698679009403}
	vagueHigh = [4]float32{-0.064538882628938, 0.040689417609558, 0.418092273222212, -0.788485616405664}
)

// The factors of the inverse filters.
var (
	vagueInverseLow  = [4]float32{-0.064538882628938, -0.040689417609558, 0.418092273222212, 0.788485616405664}
	vagueInverseHigh = [5]float32{-0.037828455506995, -0.023849465019380, 0.110624404418423, 0.377402855612654, -0.852698679009403}
)

// vagueDenoiser removes small values from the wavelet transform of a picture.
type vagueDenoiser struct {
	pixels.FormatFilter
	threshold, percent float32
	method             vagueMethod
	steps              int
	planes             int
	bayes              bool // Calculate the threshold from the values in each band.

	depth      int
	limit      float32 // The threshold for the depth of the format.
	levels     int     // The number of steps that the size permits.
	image      wavePlane
	scratch    wavePlane
	line       []float32 // A row with reflected values on the two sides.
	secondLine []float32
}

// wavePlane is a rectangle of real numbers.
type wavePlane struct {
	data                  []float32
	stride, width, height int
}

// row returns the values of a row.
//
// Parameters:
//   - y: the index of the row.
func (p *wavePlane) row(y int) []float32 { return p.data[y*p.stride:][:p.width] }

// part returns a rectangle in the plane. The two rectangles use the same memory.
//
// Parameters:
//   - x, y: the position.
//   - width, height: the size.
func (p *wavePlane) part(x, y, width, height int) wavePlane {
	return wavePlane{p.data[min(y*p.stride+x, len(p.data)):], p.stride, width, height}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (v *vagueDenoiser) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	v.depth = d.Component[0].Depth
	v.limit = v.threshold * float32(int(1)<<(v.depth-8))
	size := min(in.Width, in.Height)
	if v.planes&6 != 0 && d.Components > 1 {
		size = min(d.PlaneWidth(1, in.Width), d.PlaneHeight(1, in.Height))
	}
	levels := 1
	for levels < 15 && 1<<levels < size {
		levels++
	}
	if v.levels = min(v.steps, levels-2); v.levels < 0 {
		return errors.New("the picture is too small")
	}
	v.image.data, v.scratch.data = make([]float32, in.Width*in.Height), make([]float32, in.Width*in.Height)
	v.line, v.secondLine = make([]float32, in.Width+2*waveBorder), make([]float32, in.Width+2*waveBorder)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *vagueDenoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(v.Context, frame, func(frame *avutil.Frame) {
		for p := range frame.PixelFormat.Descriptor().Components {
			if v.planes>>p&1 == 0 {
				continue
			}
			width, height := pixels.PlaneSize(frame, p)
			v.image = wavePlane{v.image.data, width, width, height}
			v.scratch = wavePlane{v.scratch.data, width, width, height}
			if v.depth <= 8 {
				readWaves[uint8](v.image.data, frame, p, width, height)
				v.denoise()
				writeWaves[uint8](frame, p, &v.image, v.depth)
			} else {
				readWaves[uint16](v.image.data, frame, p, width, height)
				v.denoise()
				writeWaves[uint16](frame, p, &v.image, v.depth)
			}
		}
	})
}

// writeWaves converts real numbers to the values of a plane.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
//   - src: the numbers.
//   - depth: the number of bits in a value.
func writeWaves[T uint8 | uint16](frame *avutil.Frame, plane int, src *wavePlane, depth int) {
	for y := range src.height {
		row := pixels.PlaneRow[T](frame, plane, y, src.width)
		for x, value := range src.row(y) {
			row[x] = T(min(max(int32(value+0.5), 0), int32(1)<<depth-1))
		}
	}
}

// denoise changes the plane in the field image.
func (v *vagueDenoiser) denoise() {
	regions := make([]wavePlane, v.levels+1) // The lowest band before each step.
	regions[0] = v.image
	for i := range v.levels {
		r := &regions[i]
		v.split(r)
		regions[i+1] = r.part(0, 0, (r.width+1)/2, (r.height+1)/2)
	}
	if !v.bayes {
		v.shrink(v.image, v.limit)
	} else {
		if v.levels > 0 {
			v.shrinkBand(regions[v.levels])
		}
		for i := range v.levels {
			outer, low := &regions[i], &regions[i+1]
			v.shrinkBand(outer.part(low.width, 0, outer.width-low.width, low.height))
			v.shrinkBand(outer.part(0, low.height, low.width, outer.height-low.height))
			v.shrinkBand(outer.part(low.width, low.height, outer.width-low.width, outer.height-low.height))
		}
	}
	for i := v.levels - 1; i >= 0; i-- {
		v.join(&regions[i])
	}
}

// shrinkBand calculates the threshold for a band and makes the values in it smaller.
//
// Parameters:
//   - band: the band.
func (v *vagueDenoiser) shrinkBand(band wavePlane) {
	mean := float32(0)
	for y := range band.height {
		for _, value := range band.row(y) {
			mean += float32(value * value)
		}
	}
	mean /= float32(band.width * band.height)
	deviation := float32(math.Sqrt(float64(mean - v.limit)))
	if !(deviation > epsilon32) { // This is also true if the deviation is not a number.
		deviation = epsilon32
	}
	v.shrink(band, float32(v.limit*v.limit)/deviation)
}

// epsilon32 is the distance between the number 1 and the next number with 32 bits.
const epsilon32 = 1.0 / (1 << 23)

// shrink makes the values in a rectangle smaller.
//
// Parameters:
//   - band: the rectangle.
//   - threshold: the largest value that is probably noise.
func (v *vagueDenoiser) shrink(band wavePlane, threshold float32) {
	part := float32(v.percent * 0.01)
	rest := 1 - part
	shift := float32(float32(threshold*0.01) * v.percent)
	square := float32(float32(threshold*threshold) * part)
	for y := range band.height {
		row := band.row(y)
		for x, value := range row {
			size := max(value, -value)
			switch {
			case size <= threshold:
				row[x] = value * rest
			case v.method == vagueSoft:
				if size -= shift; value < 0 {
					size = -size
				}
				row[x] = size
			case v.method == vagueGarrote:
				power := float32(size * size)
				row[x] = value * ((power - square) / power)
			}
		}
	}
}

// waveBorder is the number of reflected values on each side of a row.
const waveBorder = 5

// split divides a rectangle into four bands. The low frequencies are at the left side and at the top.
//
// Parameters:
//   - p: the rectangle.
func (v *vagueDenoiser) split(p *wavePlane) {
	low := (p.width + 1) / 2
	line := v.line[:p.width+2*waveBorder]
	for y := range p.height {
		row := p.row(y)
		copy(line[waveBorder:], row)
		for i := 1; i <= waveBorder; i++ {
			line[waveBorder-i], line[waveBorder+p.width-1+i] = row[reflectIndex(-i, p.width-1)], row[reflectIndex(p.width-1+i, p.width-1)]
		}
		for x := range low {
			n := line[waveBorder-4+2*x:][:9]
			sum := float32(n[0]*vagueLow[0]) + float32(n[1]*vagueLow[1]) + float32(n[2]*vagueLow[2]) + float32(n[3]*vagueLow[3])
			row[x] = sum + float32(n[4]*vagueLow[4]) + float32(n[5]*vagueLow[3]) + float32(n[6]*vagueLow[2]) + float32(n[7]*vagueLow[1]) + float32(n[8]*vagueLow[0])
		}
		for x := range p.width - low {
			n := line[waveBorder-2+2*x:][:7]
			sum := float32(n[0]*vagueHigh[0]) + float32(n[1]*vagueHigh[1]) + float32(n[2]*vagueHigh[2]) + float32(n[3]*vagueHigh[3])
			row[low+x] = sum + float32(n[4]*vagueHigh[2]) + float32(n[5]*vagueHigh[1]) + float32(n[6]*vagueHigh[0])
		}
	}
	low = (p.height + 1) / 2
	var rows [9][]float32
	for y := range p.height {
		middle, taps := 2*y, vagueLow[:]
		if y >= low {
			middle, taps = 2*(y-low)+1, vagueHigh[:]
		}
		count := 2*len(taps) - 1
		for i := range count {
			rows[i] = p.row(reflectIndex(middle+i-len(taps)+1, p.height-1))
		}
		mixRows(v.scratch.row(y)[:p.width], rows[:count], taps)
	}
	for y := range p.height {
		copy(p.row(y), v.scratch.row(y))
	}
}

// mixRows calculates a symmetrical filter for the values in the same column.
//
// Parameters:
//   - dst: the result.
//   - rows: the values. The first row is for the first factor.
//   - taps: the factors from the first one to the middle.
func mixRows(dst []float32, rows [][]float32, taps []float32) {
	clear(dst)
	for i, row := range rows {
		addRow(dst, row, taps[min(i, len(rows)-1-i)])
	}
}

// bandIndex returns the position in a band for a position outside it.
//
// Parameters:
//   - position: the position.
//   - size: the number of values in the band.
//   - left, right: true if the first or the last value occurs two times at the border.
func bandIndex(position, size int, left, right bool) int {
	if position < 0 {
		position = -position
		if left {
			position--
		}
	}
	if position >= size {
		position = 2*(size-1) - position
		if right {
			position++
		}
	}
	return position
}

// inverseTaps is a factor and the position of the value for it.
type inverseTaps struct {
	offset int // The position in the band, relative to half of the position in the output.
	factor float32
}

// The factors for the outputs with an even and an odd position. They have the sequence of the additions.
var (
	inverseLow = [2][]inverseTaps{
		{{-1, vagueInverseLow[1]}, {0, vagueInverseLow[3]}, {1, vagueInverseLow[1]}},
		{{-1, vagueInverseLow[0]}, {0, vagueInverseLow[2]}, {1, vagueInverseLow[2]}, {2, vagueInverseLow[0]}},
	}
	inverseHigh = [2][]inverseTaps{
		{{-2, vagueInverseHigh[1]}, {-1, vagueInverseHigh[3]}, {0, vagueInverseHigh[3]}, {1, vagueInverseHigh[1]}},
		{{-2, vagueInverseHigh[0]}, {-1, vagueInverseHigh[2]}, {0, vagueInverseHigh[4]}, {1, vagueInverseHigh[2]}, {2, vagueInverseHigh[0]}},
	}
)

// join is the inverse of [vagueDenoiser.split].
//
// Parameters:
//   - p: the rectangle.
func (v *vagueDenoiser) join(p *wavePlane) {
	low, even := (p.height+1)/2, p.height%2 == 0
	for y := range p.height {
		dst := v.scratch.row(y)[:p.width]
		clear(dst)
		for _, tap := range inverseLow[y&1] {
			addRow(dst, p.row(bandIndex(y/2+tap.offset, low, false, even)), tap.factor)
		}
		for _, tap := range inverseHigh[y&1] {
			addRow(dst, p.row(low+bandIndex(y/2+tap.offset, p.height-low, true, !even)), tap.factor)
		}
	}
	low, even = (p.width+1)/2, p.width%2 == 0
	lowLine, highLine := v.line[:low+2*waveBorder], v.secondLine[:p.width-low+2*waveBorder]
	for y := range p.height {
		src, row := v.scratch.row(y)[:p.width], p.row(y)
		copy(lowLine[waveBorder:], src[:low])
		copy(highLine[waveBorder:], src[low:])
		for i := 1; i <= 2; i++ {
			lowLine[waveBorder-i], lowLine[waveBorder+low-1+i] = src[bandIndex(-i, low, false, even)], src[bandIndex(low-1+i, low, false, even)]
			high := p.width - low
			highLine[waveBorder-i] = src[low+bandIndex(-i, high, true, !even)]
			highLine[waveBorder+high-1+i] = src[low+bandIndex(high-1+i, high, true, !even)]
		}
		for x := range row {
			a, b := lowLine[waveBorder-1+x/2:][:4], highLine[waveBorder-2+x/2:][:5]
			if x&1 == 0 {
				sum := float32(a[0]*vagueInverseLow[1]) + float32(a[1]*vagueInverseLow[3]) + float32(a[2]*vagueInverseLow[1])
				sum += float32(b[0] * vagueInverseHigh[1])
				row[x] = sum + float32(b[1]*vagueInverseHigh[3]) + float32(b[2]*vagueInverseHigh[3]) + float32(b[3]*vagueInverseHigh[1])
			} else {
				sum := float32(a[0]*vagueInverseLow[0]) + float32(a[1]*vagueInverseLow[2]) + float32(a[2]*vagueInverseLow[2]) + float32(a[3]*vagueInverseLow[0])
				sum += float32(b[0] * vagueInverseHigh[0])
				sum += float32(b[1] * vagueInverseHigh[2])
				row[x] = sum + float32(b[2]*vagueInverseHigh[4]) + float32(b[3]*vagueInverseHigh[2]) + float32(b[4]*vagueInverseHigh[0])
			}
		}
	}
}

// addRow adds a row, multiplied by a factor.
//
// Parameters:
//   - dst: the sums.
//   - src: the row.
//   - factor: the factor.
func addRow(dst, src []float32, factor float32) {
	src = src[:len(dst)]
	for x, value := range src {
		dst[x] += float32(value * factor)
	}
}
