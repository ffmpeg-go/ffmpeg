// filters that combine two pictures with a formula
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_blend.c, libavfilter/blend_modes.c and libavfilter/vf_blend_init.h in FFmpeg 9.1.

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
	var options []string
	for _, name := range []string{"mode", "expr", "opacity"} {
		for i := range 4 {
			options = append(options, fmt.Sprintf("c%d_%s", i, name))
		}
		options = append(options, "all_"+name)
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "blend", Description: "Blend two video frames into each other.",
		Commands: avfilter.Except("eof_action", "shortest", "repeatlast", "ts_sync_mode"),
		Options:  append(options[:len(options):len(options)], avfilter.SyncOptionNames...), Timeline: avfilter.InternalTimeline,
		Inputs:  []avfilter.Pad{{Name: "top", Type: avutil.MediaVideo}, {Name: "bottom", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &blend{combiner: newCombiner(c, o), options: avfilter.ParseSyncOptions(o)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "tblend", Description: "Blend successive frames.", Options: options, Timeline: avfilter.InternalTimeline,
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &blendPrevious{combiner: newCombiner(c, o)}, nil
		},
	})
}

// blendMode calculates a value from the values of the top picture and the bottom picture.
//
// Parameters:
//   - a, b: the values of the top picture and the bottom picture.
//   - limit: the largest value.
type blendMode func(a, b, limit int) int

// blendModes has the formulas. The mode "normal" is not in it, because it uses only the opacity.
var blendModes = map[string]blendMode{
	"addition":     func(a, b, limit int) int { return min(limit, a+b) },
	"addition128":  mergeGrain,
	"grainmerge":   mergeGrain,
	"and":          func(a, b, _ int) int { return a & b },
	"average":      func(a, b, _ int) int { return (a + b) / 2 },
	"burn":         burn,
	"darken":       func(a, b, _ int) int { return min(a, b) },
	"difference":   func(a, b, _ int) int { return max(a-b, b-a) },
	"grainextract": extractGrain, "difference128": extractGrain,
	"divide": func(a, b, limit int) int {
		if b == 0 {
			return limit
		}
		return min(limit*a/b, limit)
	},
	"dodge":     dodge,
	"exclusion": func(a, b, limit int) int { return a + b - 2*a*b/limit },
	"extremity": func(a, b, limit int) int { return max(limit-a-b, a+b-limit) },
	"freeze":    func(a, b, limit int) int { return heat(b, a, limit) },
	"glow":      glow,
	"hardlight": func(a, b, limit int) int { return overlayMode(b, a, limit) },
	"hardmix": func(a, b, limit int) int {
		if a < limit-b {
			return 0
		}
		return limit
	},
	"heat":    heat,
	"lighten": func(a, b, _ int) int { return max(a, b) },
	"linearlight": func(a, b, limit int) int {
		if b < half(limit) {
			return clamp(b+2*a-limit, limit)
		}
		return clamp(b+2*(a-half(limit)), limit)
	},
	"multiply": func(a, b, limit int) int { return a * b / limit },
	"multiply128": func(a, b, limit int) int {
		product := float32((a-half(limit))*b) / (0.125 * float32(limit+1))
		return clamp(int(product+float32(half(limit))), limit)
	},
	"negation": func(a, b, limit int) int { return limit - max(limit-a-b, a+b-limit) },
	"or":       func(a, b, _ int) int { return a | b },
	"overlay":  overlayMode,
	"phoenix":  func(a, b, limit int) int { return min(a, b) - max(a, b) + limit },
	"pinlight": func(a, b, limit int) int {
		if b < half(limit) {
			return min(a, 2*b)
		}
		return max(a, 2*(b-half(limit)))
	},
	"reflect": func(a, b, limit int) int { return glow(b, a, limit) },
	"screen":  func(a, b, limit int) int { return limit - (limit-a)*(limit-b)/limit },
	"softlight": func(a, b, limit int) int {
		return clamp(a*a/limit+2*(b*(a*(limit-a)/limit)/limit), limit)
	},
	"subtract": func(a, b, _ int) int { return max(0, a-b) },
	"vividlight": func(a, b, limit int) int {
		if a < half(limit) {
			return burn(2*a, b, limit)
		}
		return dodge(2*(a-half(limit)), b, limit)
	},
	"xor": func(a, b, _ int) int { return a ^ b },
	"softdifference": func(a, b, limit int) int {
		switch {
		case a > b && b != limit:
			return clamp((a-b)*limit/(limit-b), limit)
		case a <= b && b != 0:
			return clamp((b-a)*limit/b, limit)
		}
		return 0
	},
	"geometric": func(a, b, _ int) int {
		return int(math.RoundToEven(float64(float32(math.Sqrt(float64(float32(a * b)))))))
	},
	"harmonic": func(a, b, _ int) int {
		if a == 0 && b == 0 {
			return 0
		}
		return 2 * a * b / (a + b)
	},
	"bleach": func(a, b, limit int) int { return limit - a - b },
	"stain":  func(a, b, limit int) int { return 2*limit - a - b },
	"interpolate": func(a, b, limit int) int {
		cosine := func(v int) float32 {
			return float32(math.Cos(float64(float32(float64(float64(v)*math.Pi) / float64(limit)))))
		}
		sum := float32(float32(limit) * (2 - cosine(a) - cosine(b)))
		return int(math.RoundToEven(float64(float32(sum * 0.25))))
	},
	"hardoverlay": func(a, b, limit int) int {
		switch {
		case a == limit:
			return limit
		case a > half(limit):
			return min(limit, limit*b/(2*limit-2*a))
		}
		return min(limit, 2*a*b/limit)
	},
}

// half returns the center of the range of the values.
//
// Parameters:
//   - limit: the largest value.
func half(limit int) int { return (limit + 1) / 2 }

// clamp moves a value to the permitted range.
//
// Parameters:
//   - v: the value.
//   - limit: the largest value.
func clamp(v, limit int) int { return min(max(v, 0), limit) }

// These functions are modes, or parts of several modes. Refer to [blendMode].

func mergeGrain(a, b, limit int) int   { return clamp(a+b-half(limit), limit) }
func extractGrain(a, b, limit int) int { return clamp(half(limit)+a-b, limit) }

func burn(a, b, limit int) int {
	if a == 0 {
		return a
	}
	return max(0, limit-(limit-b)*(limit+1)/a)
}

func dodge(a, b, limit int) int {
	if a == limit {
		return a
	}
	return min(limit, b*(limit+1)/(limit-a))
}

func heat(a, b, limit int) int {
	if a == 0 {
		return 0
	}
	return limit - min((limit-b)*(limit-b)/a, limit)
}

func glow(a, b, limit int) int {
	if a == limit {
		return a
	}
	return min(limit, b*b/(limit-a))
}

func overlayMode(a, b, limit int) int {
	if a < half(limit) {
		return 2 * (a * b / limit)
	}
	return limit - 2*((limit-a)*(limit-b)/limit)
}

// combinerVariables are the names of the values in an expression.
var combinerVariables = []string{"X", "Y", "W", "H", "SW", "SH", "T", "N", "A", "B", "TOP", "BOTTOM"}

// componentBlend has the options for one component.
type componentBlend struct {
	mode       string
	opacity    float64
	text       string
	expression *eval.Expression
	// table has the result for each pair of 8-bit values. The value of the bottom picture is in the low bits.
	table []uint8
	// quick calculates the first values of a row and returns their number. It is nil if there is no fast function for the mode.
	quick quickBlend
}

// quickBlend is a fast version of a [blendMode] for a row of bytes.
//
// Parameters:
//   - dst: receives the values.
//   - a, b: the rows of the top picture and the bottom picture.
//
// It returns the number of values that it wrote.
type quickBlend func(dst, a, b []uint8) int

// quickBlends has the fast functions for the modes. Files with vector code add them.
var quickBlends = map[string]quickBlend{}

// combiner has the common parts of the filters that combine two pictures.
type combiner struct {
	context    *avfilter.Context
	components [4]componentBlend
	limit      int // The largest value.
}

// newCombiner reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newCombiner(c *avfilter.Context, o *avutil.Options) combiner {
	parse := func(s string) (string, error) {
		if _, ok := blendModes[s]; !ok && s != "normal" {
			return "", fmt.Errorf("unknown mode %q", s)
		}
		return s, nil
	}
	m := combiner{context: c}
	mode, opacity := avutil.Option(o, "all_mode", "", parse), o.Float("all_opacity", 1, 0, 1)
	text := o.String("all_expr", "")
	for i := range m.components {
		p, prefix := &m.components[i], fmt.Sprintf("c%d_", i)
		p.mode = avutil.Option(o, prefix+"mode", "normal", parse)
		p.opacity = o.Float(prefix+"opacity", 1, 0, 1)
		p.text = o.String(prefix+"expr", text)
		if mode != "" {
			p.mode = mode
		}
		if opacity < 1 {
			p.opacity = opacity
		}
	}
	return m
}

// Negotiate implements [avfilter.Negotiator].
func (m *combiner) Negotiate() error {
	m.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		pixels.YUVFormats8 + pixels.YUVFormats16 + "yuvj411p yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 yuva422p12 yuva444p12 " +
			"yuva420p16 yuva422p16 yuva444p16 " + planarRGB + pixels.GrayFormats)...)})
	return nil
}

// prepare makes the tables and the expressions.
//
// Parameters:
//   - format: the pixel format.
func (m *combiner) prepare(format avutil.PixelFormat) (err error) {
	depth := format.Descriptor().Component[0].Depth
	m.limit = 1<<depth - 1
	for i := range m.components {
		p := &m.components[i]
		if p.expression = nil; p.text != "" {
			if p.expression, err = eval.Parse(p.text, combinerVariables); err != nil {
				return err
			}
		} else if depth == 8 {
			if p.quick = nil; p.opacity == 1 {
				p.quick = quickBlends[p.mode]
			}
			p.table = make([]uint8, 1<<16)
			f := p.formula(m.limit)
			for v := range p.table {
				p.table[v] = uint8(f(v>>8, v&255))
			}
		}
	}
	return nil
}

// formula returns the function that calculates a value with the opacity. FFmpeg keeps only the low bits of the result.
//
// Parameters:
//   - limit: the largest value.
func (p *componentBlend) formula(limit int) func(a, b int) int {
	opacity := float32(p.opacity)
	mode := blendModes[p.mode]
	switch {
	case mode != nil && opacity == 0 || mode == nil && opacity == 1:
		return func(a, _ int) int { return a }
	case mode == nil:
		return func(a, b int) int { return int(float32(float32(a)*opacity) + float32(float32(b)*(1-opacity))) }
	}
	return func(a, b int) int { return int(float32(a) + float32(float32(mode(a, b, limit)-a)*opacity)) }
}

// combine makes a new picture.
//
// Parameters:
//   - top, bottom: the pictures.
func (m *combiner) combine(top, bottom *avutil.Frame) (*avutil.Frame, error) {
	out, err := m.context.Outputs[0].NewVideoFrame()
	if err != nil {
		return nil, err
	}
	out.CopyProperties(top)
	for i := range top.PixelFormat.Descriptor().Planes() {
		if m.limit > 255 {
			combinePlane[uint16](m, i, out, top, bottom)
		} else {
			combinePlane[uint8](m, i, out, top, bottom)
		}
	}
	return out, nil
}

// combinePlane calculates one plane.
//
// Parameters:
//   - m: the options.
//   - plane: the index of the plane.
//   - out: receives the values.
//   - top, bottom: the pictures.
func combinePlane[T uint8 | uint16](m *combiner, plane int, out, top, bottom *avutil.Frame) {
	p := &m.components[plane]
	width, height := pixels.PlaneSize(out, plane)
	var values []float64
	if p.expression != nil {
		in := m.context.Inputs[0]
		values = []float64{
			0, 0, float64(width), float64(height), float64(width) / float64(out.Width), float64(height) / float64(out.Height),
			in.PTSSeconds(out.PTS), float64(in.FramesOut), 0, 0, 0, 0,
		}
	}
	f := p.formula(m.limit)
	for y := range height {
		dst := pixels.PlaneRow[T](out, plane, y, width)
		a, b := pixels.PlaneRow[T](top, plane, y, width), pixels.PlaneRow[T](bottom, plane, y, width)
		switch {
		case values != nil:
			values[1] = float64(y)
			for x := range dst {
				values[0] = float64(x)
				values[8], values[9] = float64(a[x]), float64(b[x])
				values[10], values[11] = values[8], values[9]
				v := p.expression.Eval(values)
				if !(v > 0) { // This is also true for NaN.
					v = 0
				}
				dst[x] = T(min(v, float64(m.limit)))
			}
		case p.table != nil:
			table, done := p.table[:1<<16], 0
			if bytes, ok := any(dst).([]uint8); ok && p.quick != nil {
				done = p.quick(bytes, any(a).([]uint8), any(b).([]uint8))
			}
			for x := done; x < len(dst); x++ {
				dst[x] = T(table[uint16(a[x])<<8|uint16(b[x])])
			}
		default:
			for x := range dst {
				dst[x] = T(f(int(a[x]), int(b[x])))
			}
		}
	}
}

// blend combines the frames of two inputs.
type blend struct {
	avfilter.Synchronizer
	combiner
	options avfilter.SyncOptions
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (b *blend) ConfigureOutput(out *avfilter.Link) error {
	top, bottom := b.context.Inputs[0], b.context.Inputs[1]
	if top.Width != bottom.Width || top.Height != bottom.Height {
		return fmt.Errorf("the pictures have different sizes: %dx%d and %dx%d", top.Width, top.Height, bottom.Width, bottom.Height)
	}
	if err := b.prepare(top.PixelFormat); err != nil {
		return err
	}
	err := b.StartPair(b.context, b.options, b.makeFrame)
	out.TimeBase = b.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (b *blend) makeFrame() error {
	link := b.context.Outputs[0]
	top, bottom := b.TakePair()
	if bottom == nil {
		return link.Push(top)
	}
	defer top.Release()
	out, err := b.combine(top, bottom)
	if err != nil {
		return err
	}
	return link.Push(out)
}

// blendPrevious combines each frame with the frame before it. There is no output for the first frame.
type blendPrevious struct {
	combiner
	previous *avutil.Frame
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *blendPrevious) ConfigureInput(in *avfilter.Link) error { return b.prepare(in.PixelFormat) }

// Succeed implements [avfilter.Successor].
func (b *blendPrevious) Succeed(previous avfilter.Filter) {
	b.previous = previous.(*blendPrevious).previous
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *blendPrevious) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) (err error) {
	previous := b.previous
	b.previous = frame
	if previous == nil {
		return nil
	}
	defer previous.Release()
	out := frame
	if b.context.Disabled {
		out = frame.Share()
	} else if out, err = b.combine(frame, previous); err != nil {
		return err
	}
	return b.context.Outputs[0].Push(out)
}

// Close releases the last frame.
func (b *blendPrevious) Close() {
	if b.previous != nil {
		b.previous.Release()
		b.previous = nil
	}
}
