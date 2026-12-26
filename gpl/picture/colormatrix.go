// a filter that changes the color matrix
// Copyright (c) 2006-2007 Kevin Stone
// Copyright (c) Wilbert Dijkhof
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

// Ported to Go from libavfilter/vf_colormatrix.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// lumaMatrix describes a color matrix.
type lumaMatrix struct {
	space            avutil.ColorSpace
	green, blue, red float64 // The part of each color in the luma.
}

// lumaMatrices has the matrices that the filter colormatrix supports.
var lumaMatrices = map[string]*lumaMatrix{
	"bt709":     {avutil.SpaceBT709, 0.7152, 0.0722, 0.2126},
	"fcc":       {avutil.SpaceFCC, 0.59, 0.11, 0.3},
	"bt601":     {avutil.SpaceBT470BG, 0.587, 0.114, 0.299},
	"smpte240m": {avutil.SpaceSMPTE240M, 0.701, 0.087, 0.212},
	"bt2020":    {avutil.SpaceBT2020NCL, 0.678, 0.0593, 0.2627},
}

func init() {
	for _, name := range []string{"bt470", "bt470bg", "smpte170m"} {
		lumaMatrices[name] = lumaMatrices["bt601"]
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "colormatrix", Description: "Convert color matrix.", Timeline: avfilter.GenericTimeline,
		Options: []string{"src", "dst"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			parse := func(text string) (*lumaMatrix, error) {
				if m := lumaMatrices[text]; m != nil {
					return m, nil
				}
				return nil, fmt.Errorf("unknown color matrix %q", text)
			}
			m := &matrixChanger{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p uyvy422"),
				source:       avutil.Option(o, "src", nil, parse), target: avutil.Option(o, "dst", nil, parse),
			}
			if m.target == nil {
				return nil, errors.New("the option dst is necessary")
			}
			if m.source == m.target {
				return nil, errors.New("the two color matrices must be different")
			}
			return m, nil
		},
	})
}

// matrixChanger converts the colors from one matrix to a different one.
type matrixChanger struct {
	pixels.FormatFilter
	source, target *lumaMatrix // The source is nil if it comes from the frames.
	from           *lumaMatrix // The source for the current factors.
	factors        matrixFactors
}

// matrixFactors has the effect of the values U and V on the values Y, U and V, in this order. The numbers have 16 bits after
// the point. The luma has no effect on the chroma, and its own factor is always one.
type matrixFactors [3][2]int

// matrix3 is a matrix with three rows and three columns.
type matrix3 [3][3]float64

// fromRGB returns the matrix that converts green, blue and red to Y, U and V.
func (m *lumaMatrix) fromRGB() matrix3 {
	blue, red := 0.5/(m.blue-1), 0.5/(m.red-1)
	return matrix3{
		{m.green, m.blue, m.red},
		{float64(blue * m.green), 0.5, float64(blue * m.red)},
		{float64(red * m.green), float64(red * m.blue), 0.5},
	}
}

// inverse returns the inverse matrix.
func (m *matrix3) inverse() (out matrix3) {
	// minor returns the determinant of the matrix without one row and one column. The sign is correct for each position.
	minor := func(row, column int) float64 {
		a, b, c, d := (row+1)%3, (row+2)%3, (column+1)%3, (column+2)%3
		return float64(m[a][c]*m[b][d]) - float64(m[a][d]*m[b][c])
	}
	determinant := float64(m[0][0]*minor(0, 0)) + float64(m[0][1]*minor(0, 1)) + float64(m[0][2]*minor(0, 2))
	for i := range out {
		for j := range out[i] {
			out[i][j] = float64(1 / determinant * minor(j, i))
		}
	}
	return out
}

// newMatrixFactors calculates the factors of a conversion.
//
// Parameters:
//   - from, to: the matrices.
func newMatrixFactors(from, to *lumaMatrix) (f matrixFactors) {
	source, target := from.fromRGB(), to.fromRGB()
	rgb := source.inverse()
	for i := range f {
		for j := range f[i] {
			sum := 0.0
			for k := range 3 {
				sum += float64(target[i][k] * rgb[k][j+1])
			}
			if sum < 0 {
				f[i][j] = int(float64(sum*65536) - 0.5 + 0x1p-52)
			} else {
				f[i][j] = int(float64(sum*65536) + 0.5)
			}
		}
	}
	return f
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *matrixChanger) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	source := m.source
	if source == nil {
		if source = matrixOfSpace(frame.Color.Space); source == nil {
			frame.Release()
			return errors.New("the frame does not specify a color matrix that the filter supports, thus the option src is necessary")
		}
	}
	if m.from != source {
		m.from, m.factors = source, newMatrixFactors(source, m.target)
	}
	return pixels.Edit(m.Context, frame, func(frame *avutil.Frame) {
		frame.Color.Space = m.target.space
		m.factors.apply(frame)
	})
}

// matrixOfSpace returns the matrix for a color space, or nil if the filter does not support it.
//
// Parameters:
//   - space: the color space.
func matrixOfSpace(space avutil.ColorSpace) *lumaMatrix {
	switch space { // These color spaces have the same matrix as a different one.
	case avutil.SpaceSMPTE170M:
		space = avutil.SpaceBT470BG
	case avutil.SpaceBT2020CL:
		space = avutil.SpaceBT2020NCL
	}
	for _, m := range lumaMatrices {
		if m.space == space {
			return m
		}
	}
	return nil
}

// apply converts a picture.
//
// Parameters:
//   - frame: the picture.
func (f *matrixFactors) apply(frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	columns := (frame.Width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
	offsets := make([]int32, columns) // The number to add to each luma value.
	row := func(component, y int) ([]byte, int) {
		c := d.Component[component]
		return frame.Data[c.Plane][y*frame.Linesize[c.Plane]:][c.Offset:], c.Step
	}
	for y := range d.PlaneHeight(1, frame.Height) {
		us, step := row(1, y)
		vs, _ := row(2, y)
		for x := range offsets {
			// The addition of a half is for the rounding.
			u, v := int(us[x*step])-128, int(vs[x*step])-128
			offsets[x] = int32((f[0][0]*u + f[0][1]*v + 1<<15) >> 16)
			us[x*step] = pixels.ClipUint8((f[1][0]*u+f[1][1]*v+1<<15)>>16 + 128)
			vs[x*step] = pixels.ClipUint8((f[2][0]*u+f[2][1]*v+1<<15)>>16 + 128)
		}
		for lumaY := y << d.ChromaShiftY; lumaY < min((y+1)<<d.ChromaShiftY, frame.Height); lumaY++ {
			lumas, step := row(0, lumaY)
			for x := range frame.Width {
				lumas[x*step] = pixels.ClipUint8(int(lumas[x*step]) + int(offsets[x>>d.ChromaShiftX]))
			}
		}
	}
}
