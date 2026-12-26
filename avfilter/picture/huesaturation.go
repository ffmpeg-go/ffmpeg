// filters that change the hue or remove the color of a screen
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/vf_huesaturation.c and libavfilter/vf_despill.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "huesaturation", Description: "Apply hue-saturation-intensity adjustments.",
		Commands: avfilter.AllOptions,
		Options:  []string{"hue", "saturation", "intensity", "colors", "strength", "rw", "gw", "bw", "lightness"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value, low, high float64) float32 { return float32(o.Float(name, value, low, high)) }
			h := &hueSaturation{
				FormatFilter: pixels.NewFormatFilter(c, packedRGB),
				colors: avutil.Flags(o, "colors", allHues, map[string]hueSet{
					"r": redHues, "y": yellowHues, "g": greenHues, "c": cyanHues, "b": blueHues, "m": magentaHues, "a": allHues,
				}),
				strength: number("strength", 1, 0, 100),
			}
			weights := [3]float32{number("rw", .333, 0, 1), number("gw", .334, 0, 1), number("bw", .333, 0, 1)}
			m := newHueMatrix(number("hue", 0, -180, 180), 1+number("saturation", 0, -1, 1), 1+number("intensity", 0, -1, 1), weights, o.Bool("lightness", false))
			for i, row := range m {
				for j, v := range row {
					h.matrix[i][j] = int64(math.RoundToEven(float64(v * 0x10000)))
				}
			}
			return h, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "despill", Description: "Despill video.",
		Commands: avfilter.AllOptions,
		Options:  []string{"type", "mix", "expand", "red", "green", "blue", "brightness", "alpha"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			mix := float32(o.Float("mix", 0.5, 0, 1))
			return &despill{
				FormatFilter: pixels.NewFormatFilter(c, "argb rgba abgr bgra"),
				blue:         o.NamedInt("type", 0, 0, 1, map[string]int{"green": 0, "blue": 1}) == 1,
				red:          mix, other: float32((1 - mix) * (1 - float32(o.Float("expand", 0, 0, 1)))),
				scales: [3]float32{
					float32(o.Float("red", 0, -100, 100)), float32(o.Float("green", -1, -100, 100)), float32(o.Float("blue", 0, -100, 100)),
				},
				brightness: float32(o.Float("brightness", 0, -10, 10)), alpha: o.Bool("alpha", false),
			}, nil
		},
	})
}

// hueSet selects ranges of hues. Each range has one bit.
type hueSet int

const (
	redHues hueSet = 1 << iota
	yellowHues
	greenHues
	cyanHues
	blueHues
	magentaHues
	allHues = 1<<iota - 1
)

// hueSaturation changes the hue, the saturation and the intensity of some colors.
type hueSaturation struct {
	pixels.FormatFilter
	colors   hueSet
	strength float32     // The factor for the part of the new color.
	matrix   [3][3]int64 // The factors for red, green and blue, multiplied by 65536. Each row is for one input.
}

// FilterFrame implements [avfilter.FrameFilter].
func (h *hueSaturation) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(h.Context, frame, func(frame *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			changeHues[uint16](h, frame, func(from, to, part int32) int32 { return from + int32(int64(to-from)*int64(part)/math.MaxUint16) })
		} else {
			changeHues[uint8](h, frame, func(from, to, part int32) int32 { return from + ((to-from)*part+128)*257>>16 })
		}
	})
}

// changeHues changes a picture.
//
// Parameters:
//   - h: the filter.
//   - frame: the picture.
//   - mix: returns a number between two numbers. The largest value of part selects the second number.
func changeHues[T uint8 | uint16](h *hueSaturation, frame *avutil.Frame, mix func(from, to, part int32) int32) {
	limit := int32(^T(0))
	m, all := h.matrix, h.strength >= 99 && h.colors == allHues
	eachRGBRow(frame, func(row rgbRow[T]) {
		for i := 0; i < len(row.r); i += row.step {
			before := [3]int32{int32(row.r[i]), int32(row.g[i]), int32(row.b[i])}
			part := limit
			if !all {
				size := h.colors.amount(before[0], before[1], before[2])
				if size < 0 {
					continue
				}
				part = int32(min(float32(size)*h.strength, float32(limit)))
			}
			var after [3]int32
			for j := range after {
				after[j] = int32((int64(before[0])*m[0][j] + int64(before[1])*m[1][j] + int64(before[2])*m[2][j]) >> 16)
				if !all {
					after[j] = mix(before[j], after[j], part)
				}
				after[j] = min(max(after[j], 0), limit)
			}
			row.r[i], row.g[i], row.b[i] = T(after[0]), T(after[1]), T(after[2])
		}
	})
}

// amount returns how much a color belongs to the selected hues. The result is -1 if it is not one of them.
//
// Parameters:
//   - r, g, b: the color.
func (s hueSet) amount(r, g, b int32) int32 {
	low, high := min(r, g, b), max(r, g, b)
	found := hueSet(0)
	for _, c := range [...]struct {
		is  bool
		set hueSet
	}{{r == high, redHues}, {g == high, greenHues}, {b == high, blueHues}, {r == low, cyanHues}, {g == low, magentaHues}, {b == low, yellowHues}} {
		if c.is {
			found |= c.set
		}
	}
	if s&found == 0 {
		return -1
	}
	size := int32(0)
	if s&redHues != 0 {
		size = max(size, r-max(g, b))
	}
	if s&yellowHues != 0 {
		size = max(size, min(r, g)-b)
	}
	if s&greenHues != 0 {
		size = max(size, g-max(r, b))
	}
	if s&cyanHues != 0 {
		size = max(size, min(g, b)-r)
	}
	if s&blueHues != 0 {
		size = max(size, b-max(r, g))
	}
	if s&magentaHues != 0 {
		size = max(size, min(r, b)-g)
	}
	return size
}

// hueMatrix changes a color. Each row has the factors for one component of the input.
type hueMatrix [3][3]float32

// newHueMatrix returns the matrix for the options of the filter huesaturation.
//
// Parameters:
//   - hue: the angle in degrees.
//   - saturation, intensity: the factors.
//   - weights: the parts of red, green and blue in the lightness.
//   - lightness: true to turn the hue without a change of the lightness.
func newHueMatrix(hue, saturation, intensity float32, weights [3]float32, lightness bool) hueMatrix {
	var gray hueMatrix
	for i := range gray {
		for j := range gray[i] {
			gray[i][j] = float32((1 - saturation) * weights[i])
		}
		gray[i][i] += saturation
	}
	m := hueMatrix{{intensity, 0, 0}, {0, intensity, 0}, {0, 0, intensity}}.then(gray)

	// The gray axis moves to the axis of blue. Then a turn around this axis changes the hue.
	diagonal := float32(math.Sqrt2)
	diagonal = 1 / diagonal
	third := float32(math.Sqrt(3))
	sine, cosine := -1/third, float32(math.Sqrt2/float64(third))
	m = m.then(turnX(diagonal, diagonal)).then(turnY(sine, cosine))
	var shearX, shearY float32
	if lightness {
		var axis [3]float32
		for j := range axis {
			axis[j] = float32(weights[0]*m[0][j]) + float32(weights[1]*m[1][j]) + float32(weights[2]*m[2][j])
		}
		if axis[2] != 0 {
			shearX, shearY = axis[0]/axis[2], axis[1]/axis[2]
		}
		m = m.then(shearDepth(shearX, shearY))
	}
	angle := float32(float64(hue) * math.Pi / 180)
	s, c := libm.Sin32(angle), libm.Cos32(angle)
	m = m.then(hueMatrix{{c, s, 0}, {-s, c, 0}, {0, 0, 1}})
	if lightness {
		m = m.then(shearDepth(-shearX, -shearY))
	}
	return m.then(turnY(-sine, cosine)).then(turnX(-diagonal, diagonal))
}

// then returns a matrix that makes the change of m and then the change of next.
//
// Parameters:
//   - next: the second change.
func (m hueMatrix) then(next hueMatrix) (result hueMatrix) {
	for i := range result {
		for j := range result[i] {
			result[i][j] = float32(m[i][0]*next[0][j]) + float32(m[i][1]*next[1][j]) + float32(m[i][2]*next[2][j])
		}
	}
	return result
}

// turnX and turnY return a rotation around the axis of red and of green.
//
// Parameters:
//   - s, c: the sine and the cosine of the angle.
func turnX(s, c float32) hueMatrix { return hueMatrix{{1, 0, 0}, {0, c, s}, {0, -s, c}} }
func turnY(s, c float32) hueMatrix { return hueMatrix{{c, 0, -s}, {0, 1, 0}, {s, 0, c}} }

// shearDepth returns a matrix that changes the third number of a color in proportion to the two other numbers.
//
// Parameters:
//   - x, y: the changes for the first and the second number.
func shearDepth(x, y float32) hueMatrix { return hueMatrix{{1, 0, x}, {0, 1, y}, {0, 0, 1}} }

// despill removes the light of a green screen or of a blue screen from the picture in front of it.
type despill struct {
	pixels.FormatFilter
	blue       bool       // The screen is blue.
	red, other float32    // The parts of the two other colors that are not from the screen.
	scales     [3]float32 // The factors that change red, green and blue in proportion to the light of the screen.
	brightness float32    // A factor for all colors.
	alpha      bool       // The pixels with light of the screen become transparent.
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *despill) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) {
		eachRGBRow(frame, func(row rgbRow[uint8]) {
			for i := 0; i < len(row.r); i += row.step {
				color := [3]float32{float32(row.r[i]) / 255, float32(row.g[i]) / 255, float32(row.b[i]) / 255}
				screen, other := color[1], color[2]
				if d.blue {
					screen, other = other, screen
				}
				spill := max(screen-(float32(color[0]*d.red)+float32(other*d.other)), 0)
				for j, scale := range d.scales {
					color[j] = max(color[j]+float32(spill*scale)+float32(d.brightness*spill), 0)
				}
				row.r[i], row.g[i], row.b[i] = byteOf(color[0]), byteOf(color[1]), byteOf(color[2])
				if d.alpha {
					row.a[i] = byteOf(1 - spill)
				}
			}
		})
	})
}

// byteOf converts a number to a value with 8 bits. It removes the fraction.
//
// Parameters:
//   - v: the number. The value 1 becomes 255.
func byteOf(v float32) uint8 { return pixels.ClipUint8(int(v * 255)) }
