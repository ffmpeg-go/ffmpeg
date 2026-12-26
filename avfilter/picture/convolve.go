// The filters convolve, deconvolve and xcorrelate.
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

// Ported to Go from libavfilter/vf_convolve.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	formats := withoutFormats(blurFormats, "yuv440p10 yuva422p12 yuva444p12")
	register := func(name, description, impulse string, inputs [2]string, options []string, make func(c convolver, noise float32) pairMethod) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: append(append(options, "planes", impulse), avfilter.SyncOptionNames...),
			Inputs:  []avfilter.Pad{{Name: inputs[0], Type: avutil.MediaVideo}, {Name: inputs[1], Type: avutil.MediaVideo}},
			Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return newPairFilter(c, o, formats, impulse, make(convolver{}, float32(o.Float("noise", 0.0000001, 0, 1)))), nil
			},
		})
	}
	pads := [2]string{"main", "impulse"}
	register("convolve", "Convolve first video stream with second video stream.", "impulse", pads, []string{"noise"},
		func(c convolver, noise float32) pairMethod {
			c.combine = func(a, b complex32) complex32 { return multiplyComplex(a, complex32{Re: b.Re + noise, Im: b.Im}) }
			return &c
		})
	register("deconvolve", "Deconvolve first video stream with second video stream.", "impulse", pads, []string{"noise"},
		func(c convolver, noise float32) pairMethod {
			c.combine = func(a, b complex32) complex32 { return divideComplex(a, b, noise) }
			return &c
		})
	register("xcorrelate", "Cross-correlate first video stream with second video stream.", "secondary", [2]string{"primary", "secondary"}, nil,
		func(c convolver, _ float32) pairMethod { return &correlator{c} })
}

// convolver combines the spectrum of a plane with the spectrum of a second plane, the impulse. The convolution of two pictures is the
// product of their spectrums.
type convolver struct {
	depth    int
	combine  func(a, b complex32) complex32 // Calculates a coefficient of the result.
	planes   []convolverPlane
	row      []float32
	picture  []complex32 // The square with the picture in its center.
	spectrum []complex32
}

// convolverPlane has the data for a plane.
type convolverPlane struct {
	*spectrumTransform
	impulse []complex32 // The spectrum of the impulse.
}

// start implements pairMethod.
func (c *convolver) start(main, second *avfilter.Link) error {
	if main.Width != second.Width || main.Height != second.Height {
		return errors.New("the two videos must have the same size")
	}
	return c.allocate(main)
}

// allocate prepares the planes.
//
// Parameters:
//   - main: the first input.
func (c *convolver) allocate(main *avfilter.Link) error {
	d := main.PixelFormat.Descriptor()
	c.depth, c.row, c.planes = d.Component[0].Depth, make([]float32, main.Width), nil
	transforms, largest := map[int]*spectrumTransform{}, 0
	for plane := range d.Planes() {
		size := 1 << (bits.Len(uint(2*max(d.PlaneWidth(plane, main.Width), d.PlaneHeight(plane, main.Height))-1)) - 1)
		if transforms[size] == nil {
			var err error
			if transforms[size], err = newSpectrumTransform(size); err != nil {
				return err
			}
		}
		c.planes = append(c.planes, convolverPlane{transforms[size], make([]complex32, size*size)})
		largest = max(largest, size)
	}
	c.picture, c.spectrum = make([]complex32, largest*largest), make([]complex32, largest*largest)
	return nil
}

// loadSecond implements pairMethod. It divides the impulse by the sum of its values.
func (c *convolver) loadSecond(plane int, src pixels.RowSet) {
	total := float32(0)
	c.eachRow(src, func(_ int, row []float32) {
		for _, v := range row {
			total += v
		}
	})
	c.loadCentered(plane, src, 1/max(1, total))
	p := &c.planes[plane]
	p.analyze(p.impulse, c.picture, p.size)
}

// eachRow calls a function with each row of a plane.
//
// Parameters:
//   - src: the plane.
//   - f: the function. It gets the index and the values of the row.
func (c *convolver) eachRow(src pixels.RowSet, f func(y int, row []float32)) {
	row := c.row[:c.columns(src)]
	for y := range src.Height {
		loadFloats(row, src.Row(y), c.depth)
		f(y, row)
	}
}

// columns returns the number of values in a row.
//
// Parameters:
//   - src: the plane.
func (c *convolver) columns(src pixels.RowSet) int {
	if c.depth > 8 {
		return src.Width / 2
	}
	return src.Width
}

// loadCentered puts a plane in the center of the square picture. The nearest value of the plane fills the area around it.
//
// Parameters:
//   - plane: the index of the plane.
//   - src: the plane.
//   - scale: the factor for the values.
func (c *convolver) loadCentered(plane int, src pixels.RowSet, scale float32) {
	size := c.planes[plane].size
	left, top := (size-c.columns(src))/2, (size-src.Height)/2
	line := func(y int) []complex32 { return c.picture[y*size:][:size] }
	c.eachRow(src, func(y int, row []float32) {
		dst := line(top + y)
		for x, v := range row {
			dst[left+x] = complex32{Re: v * scale}
		}
		for x := range left {
			dst[x] = dst[left]
		}
		for x := left + len(row); x < size; x++ {
			dst[x] = dst[left+len(row)-1]
		}
	})
	for y := range top {
		copy(line(y), line(top))
	}
	for y := top + src.Height; y < size; y++ {
		copy(line(y), line(top+src.Height-1))
	}
}

// change implements pairMethod.
func (c *convolver) change(plane int, dst, src pixels.RowSet) {
	c.loadCentered(plane, src, 1)
	p := &c.planes[plane]
	c.calculate(p)

	// The center of the impulse is at the start of the result. Thus the four quarters of the picture are in the corners of the square.
	width, height, scale := c.columns(dst)/2, dst.Height/2, 1/float32(p.size*p.size)
	for y := range 2 * height {
		row := c.picture[(y-height+p.size)%p.size*p.size:][:p.size]
		storeIntegers(dst.Row(y)[:2*width*((c.depth+7)/8)], c.depth, func(x int) int32 {
			if x -= width; x < 0 {
				x += p.size
			}
			return pixels.ToInt32(float64(row[x].Re * scale))
		})
	}
}

// calculate replaces the square picture with the combination of it and the impulse.
//
// Parameters:
//   - p: the plane.
func (c *convolver) calculate(p *convolverPlane) {
	spectrum := c.spectrum[:p.size*p.size]
	p.analyze(spectrum, c.picture, p.size)
	impulse := p.impulse[:len(spectrum)]
	for i, v := range spectrum {
		spectrum[i] = c.combine(v, impulse[i])
	}
	p.synthesize(c.picture, spectrum, 0, p.size)
}

// multiplyComplex returns the product of two complex numbers.
//
// Parameters:
//   - a, b: the numbers.
func multiplyComplex(a, b complex32) complex32 {
	return complex32{Re: float32(b.Re*a.Re) - float32(b.Im*a.Im), Im: float32(b.Im*a.Re) + float32(b.Re*a.Im)}
}

// divideComplex returns the quotient of two complex numbers.
//
// Parameters:
//   - a: the number to divide.
//   - b: the divisor.
//   - noise: a small number that keeps the result small if the divisor is almost zero.
func divideComplex(a, b complex32, noise float32) complex32 {
	size := float32(b.Re*b.Re) + float32(b.Im*b.Im) + noise
	return complex32{
		Re: (float32(b.Re*a.Re) + float32(b.Im*a.Im)) / size,
		Im: (float32(b.Re*a.Im) - float32(b.Im*a.Re)) / size,
	}
}

// correlator finds the positions where the picture is equal to a smaller picture. A bright value shows such a position.
type correlator struct{ convolver }

// start implements pairMethod.
func (c *correlator) start(main, second *avfilter.Link) error {
	if main.Width <= second.Width || main.Height <= second.Height {
		return errors.New("the second video must be smaller than the first one")
	}
	c.combine = multiplyComplex
	return c.allocate(main)
}

// loadSecond implements pairMethod.
func (c *correlator) loadSecond(plane int, src pixels.RowSet) {
	c.loadNormalized(plane, src)
	p := &c.planes[plane]
	p.analyze(p.impulse, c.picture, p.size)
	scale := 1 / float32(p.size*p.size)
	for i, v := range p.impulse {
		p.impulse[i] = complex32{Re: v.Re * scale, Im: -v.Im * scale}
	}
}

// loadNormalized puts a plane in the top left corner of the square picture. The values get the mean value zero and the standard
// deviation 1. The other part of the square becomes zero.
//
// Parameters:
//   - plane: the index of the plane.
//   - src: the plane.
func (c *correlator) loadNormalized(plane int, src pixels.RowSet) {
	size, count := c.planes[plane].size, float32(c.columns(src)*src.Height)
	sum := float32(0)
	c.eachRow(src, func(_ int, row []float32) {
		for _, v := range row {
			sum += v
		}
	})
	mean := sum / count
	sum = 0
	c.eachRow(src, func(_ int, row []float32) {
		for _, v := range row {
			sum += float32((v - mean) * (v - mean))
		}
	})
	scale := 1 / float32(math.Sqrt(float64(sum/count)))
	clear(c.picture[:size*size])
	c.eachRow(src, func(y int, row []float32) {
		dst := c.picture[y*size:][:len(row)]
		for x, v := range row {
			dst[x].Re = (v - mean) * scale
		}
	})
}

// change implements pairMethod.
func (c *correlator) change(plane int, dst, src pixels.RowSet) {
	c.loadNormalized(plane, src)
	p := &c.planes[plane]
	c.calculate(p)
	scale := 1 / float32(p.size*p.size) * float32((int(1)<<c.depth-1)*16)
	for y := range dst.Height {
		row := c.picture[y*p.size:][:p.size]
		storeIntegers(dst.Row(y), c.depth, func(x int) int32 { return pixels.ToInt32(float64(row[x].Re * scale)) })
	}
}
