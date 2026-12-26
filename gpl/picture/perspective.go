// a filter that corrects the perspective
// Copyright (c) 2002 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_perspective.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "perspective", Description: "Correct the perspective of video.", Timeline: avfilter.GenericTimeline,
		Options: []string{"x0", "y0", "x1", "y1", "x2", "y2", "x3", "y3", "interpolation", "sense", "eval"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newPerspective,
	})
}

const (
	perspectiveBits   = 8 // The number of bits of the fraction in a position.
	perspectiveUnit   = 1 << perspectiveBits
	perspectiveWeight = 11 // The number of bits of the fraction in a cubic factor.
)

// perspective moves the corners of a picture to different positions.
type perspective struct {
	pixels.FormatFilter
	texts     [8]string // The expressions for x and y of the corners: top left, top right, bottom left and bottom right.
	outward   bool      // The corners are positions in the output, and not in the input.
	cubic     bool      // Calculate each value from 16 values, and not from 4.
	eachFrame bool      // Calculate the expressions again for each frame.

	positions [][2]int32 // For each pixel of the output, the position in the input.
	weights   [perspectiveUnit][4]int
}

// newPerspective makes the filter perspective.
func newPerspective(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	p := &perspective{
		FormatFilter: pixels.NewFormatFilter(c, "yuva444p yuva422p yuva420p yuvj444p yuvj440p yuvj422p yuvj420p yuvj411p yuv444p yuv440p "+
			"yuv422p yuv420p yuv411p yuv410p gbrp gbrap gray"),
		outward:   o.NamedInt("sense", 0, 0, 1, map[string]int{"source": 0, "destination": 1}) == 1,
		cubic:     o.NamedInt("interpolation", 0, 0, 1, map[string]int{"linear": 0, "cubic": 1}) == 1,
		eachFrame: o.NamedInt("eval", 0, 0, 1, map[string]int{"init": 0, "frame": 1}) == 1,
	}
	for i, value := range []string{"0", "0", "W", "0", "0", "H", "W", "H"} {
		p.texts[i] = o.String(fmt.Sprintf("%c%d", "xy"[i%2], i/2), value)
	}
	for i := range p.weights {
		p.weights[i] = cubicWeights(float64(i) / perspectiveUnit)
	}
	return p, nil
}

// cubicWeights returns the factors for 4 values in a row.
//
// Parameters:
//   - position: the position between the second and the third value, from 0 to 1.
func cubicWeights(position float64) (weights [4]int) {
	const a = -0.6
	var values [4]float64
	sum := 0.
	for i := range values {
		d := math.Abs(float64(i) - position - 1)
		square := float64(d * d)
		if d < 1 {
			values[i] = 1 - float64((a+3)*d*d) + float64((a+2)*d*d*d)
		} else if d < 2 {
			values[i] = -4*a + float64(8*a*d) - float64(5*a*d*d) + float64(a*square*d)
		}
		sum += values[i]
	}
	for i, v := range values {
		weights[i] = int(math.RoundToEven(float64((1<<perspectiveWeight)*v) / sum))
	}
	return weights
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *perspective) ConfigureInput(in *avfilter.Link) error {
	p.positions = make([][2]int32, in.Width*in.Height)
	if p.eachFrame {
		return nil
	}
	return p.locate(in)
}

// locate calculates the position in the input for each pixel of the output.
//
// Parameters:
//   - in: the input.
func (p *perspective) locate(in *avfilter.Link) error {
	w, h := float64(in.Width), float64(in.Height)
	values := []float64{w, h, float64(in.FramesOut + 1), float64(p.Context.Outputs[0].FramesIn + 1)}
	var corners [4][2]float64
	for i, text := range p.texts {
		v, err := eval.Calculate(text, []string{"W", "H", "in", "on"}, values)
		if err != nil {
			return err
		}
		corners[i/2][i%2] = v
	}
	m := inwardMatrix(corners, w, h)
	if p.outward {
		m = outwardMatrix(corners, w, h)
	}
	for i := range p.positions {
		x, y := float64(i%in.Width), float64(i/in.Width)
		// line calculates one of the three polynomials.
		line := func(c []float64) float64 { return float64(c[0]*x) + float64(c[1]*y) + c[2] }
		divisor := line(m[6:])
		p.positions[i] = [2]int32{
			roundPosition(perspectiveUnit * line(m[:]) / divisor), roundPosition(perspectiveUnit * line(m[3:]) / divisor),
		}
	}
	return nil
}

// roundPosition rounds a number. If the number is too large, the result is 0, as in the C version on x86.
//
// Parameters:
//   - v: the number.
func roundPosition(v float64) int32 {
	if !(math.Abs(v) < 1<<63) {
		return 0
	}
	return int32(int64(math.RoundToEven(v)))
}

// inwardMatrix returns the matrix that moves the corners of the output to positions in the input. The first three numbers are
// for x, the next three are for y, and the last three are for the divisor.
//
// Parameters:
//   - c: the positions of the corners.
//   - w, h: the size of the picture.
func inwardMatrix(c [4][2]float64, w, h float64) (m [9]float64) {
	sumX, sumY := c[0][0]-c[1][0]-c[2][0]+c[3][0], c[0][1]-c[1][1]-c[2][1]+c[3][1]
	m[6] = (float64(sumX*(c[2][1]-c[3][1])) - float64(sumY*(c[2][0]-c[3][0]))) * h
	m[7] = (float64(sumY*(c[1][0]-c[3][0])) - float64(sumX*(c[1][1]-c[3][1]))) * w
	q := float64((c[1][0]-c[3][0])*(c[2][1]-c[3][1])) - float64((c[2][0]-c[3][0])*(c[1][1]-c[3][1]))
	for i := range 2 {
		m[3*i] = float64(q*(c[1][i]-c[0][i])*h) + float64(m[6]*c[1][i])
		m[3*i+1] = float64(q*(c[2][i]-c[0][i])*w) + float64(m[7]*c[2][i])
		m[3*i+2] = q * c[0][i] * w * h
	}
	m[8] = q * w * h
	return m
}

// outwardMatrix returns the matrix that moves positions in the output to the corners of the input. Refer to [inwardMatrix].
//
// Parameters:
//   - c: the positions of the corners.
//   - w, h: the size of the picture.
func outwardMatrix(c [4][2]float64, w, h float64) (m [9]float64) {
	// area returns two times the area of the triangle between three corners.
	area := func(i, j, k int) float64 {
		return float64(c[i][0]*(c[k][1]-c[j][1])) + float64(c[j][0]*(c[i][1]-c[k][1])) + float64(c[k][0]*(c[j][1]-c[i][1]))
	}
	t0, t1, t2 := area(0, 1, 3), area(1, 3, 2), area(0, 2, 3)
	t3 := float64(c[0][0]*(c[1][1]-c[2][1])) + float64(c[1][0]*(c[2][1]-c[0][1])) + float64(c[2][0]*(c[0][1]-c[1][1]))
	a, b, d := t0*t1, t1*t2, t0*t3
	m[0] = a * w * (c[2][1] - c[0][1])
	m[1] = a * w * (c[0][0] - c[2][0])
	m[2] = a * w * (float64(c[0][1]*c[2][0]) - float64(c[0][0]*c[2][1]))
	m[3] = b * h * (c[1][1] - c[0][1])
	m[4] = b * h * (c[0][0] - c[1][0])
	m[5] = b * h * (float64(c[0][1]*c[1][0]) - float64(c[0][0]*c[1][1]))
	m[6] = float64(b*(c[1][1]-c[0][1])) + float64(d*(c[2][1]-c[3][1]))
	m[7] = float64(b*(c[0][0]-c[1][0])) + float64(d*(c[3][0]-c[2][0]))
	m[8] = float64(b*(float64(c[0][1]*c[1][0])-float64(c[0][0]*c[1][1]))) + float64(d*(float64(c[2][0]*c[3][1])-float64(c[2][1]*c[3][0])))
	return m
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *perspective) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if p.eachFrame {
		if err := p.locate(in); err != nil {
			frame.Release()
			return err
		}
	}
	return pixels.Draw(p.Context, frame, func(out *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		from, to := pixels.PlaneRows(frame), pixels.PlaneRows(out)
		for plane := range from {
			shiftX, shiftY := 0, 0
			if plane == 1 || plane == 2 {
				shiftX, shiftY = d.ChromaShiftX, d.ChromaShiftY
			}
			width, height := pixels.PlaneSize(frame, plane)
			for y := range height {
				row, positions := to[plane].Row(y), p.positions[y<<shiftY*frame.Width:]
				for x := range row[:width] {
					at := positions[x<<shiftX]
					u, v := int(at[0]>>shiftX), int(at[1]>>shiftY)
					if p.cubic {
						row[x] = p.cubicValue(from[plane], width, height, u, v)
					} else {
						row[x] = linearValue(from[plane], width, height, u, v)
					}
				}
			}
		}
	})
}

// linearValue calculates a value from the 4 values around a position. Outside the picture, the values are equal to the nearest
// value in the picture.
//
// Parameters:
//   - src: the plane.
//   - width, height: the size of the plane.
//   - u, v: the position with [perspectiveBits] bits for the fraction.
func linearValue(src pixels.RowSet, width, height, u, v int) uint8 {
	right, below := u&(perspectiveUnit-1), v&(perspectiveUnit-1)
	u, v = u>>perspectiveBits, v>>perspectiveBits
	x0, x1 := min(max(u, 0), width-1), min(max(u+1, 0), width-1)
	top, bottom := src.Row(min(max(v, 0), height-1)), src.Row(min(max(v+1, 0), height-1))
	first := (perspectiveUnit-right)*int(top[x0]) + right*int(top[x1])
	second := (perspectiveUnit-right)*int(bottom[x0]) + right*int(bottom[x1])
	return uint8(((perspectiveUnit-below)*first + below*second + 1<<(2*perspectiveBits-1)) >> (2 * perspectiveBits))
}

// cubicValue calculates a value from the 16 values around a position.
//
// Parameters: refer to [linearValue].
func (p *perspective) cubicValue(src pixels.RowSet, width, height, u, v int) uint8 {
	across, down := &p.weights[u&(perspectiveUnit-1)], &p.weights[v&(perspectiveUnit-1)]
	u, v = u>>perspectiveBits, v>>perspectiveBits
	sum := 1 << (2*perspectiveWeight - 1)
	if inside := u > 0 && u < width-2; inside {
		for i, weight := range down {
			row := src.Row(min(max(v+i-1, 0), height-1))[u-1:][:4]
			sum += weight * (across[0]*int(row[0]) + across[1]*int(row[1]) + across[2]*int(row[2]) + across[3]*int(row[3]))
		}
	} else {
		for i, weight := range down {
			row := src.Row(min(max(v+i-1, 0), height-1))
			for j, factor := range across {
				sum += weight * factor * int(row[min(max(u+j-1, 0), width-1)])
			}
		}
	}
	return pixels.ClipUint8(sum >> (2 * perspectiveWeight))
}
