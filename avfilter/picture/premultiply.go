// filters that multiply colors with alpha, or divide colors by alpha
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vf_premultiply.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name, description string, divide bool) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Timeline: avfilter.InternalTimeline, Options: []string{"planes", "inplace"},
			Inputs:  []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "alpha", Type: avutil.MediaVideo}},
			Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				m := alphaMultiplier{context: c, divide: divide, planes: o.Int("planes", 15, 0, 15)}
				if o.Bool("inplace", false) {
					c.SetInputs([]avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}})
					return &multiplyOwnAlpha{m}, nil
				}
				return &multiplyOtherAlpha{alphaMultiplier: m}, nil
			},
		})
	}
	register("premultiply", "PreMultiply first stream with first plane of second stream.", false)
	register("unpremultiply", "UnPreMultiply first stream with first plane of second stream.", true)
	avfilter.Register(&avfilter.Descriptor{
		Name: "premultiply_dynamic", Description: "Premultiply or unpremultiply an image in-place, as needed.",
		Options: []string{"planes", "inplace"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			o.Bool("inplace", false) // It has no effect.
			return &adjustAlpha{multiplyOwnAlpha{alphaMultiplier{context: c, planes: o.Int("planes", 15, 0, 15)}}}, nil
		},
	})
}

// alphaMultiplier multiplies colors with alpha, or divides them by alpha.
type alphaMultiplier struct {
	context *avfilter.Context
	divide  bool
	planes  int // The planes to change. Each plane has one bit.
}

// setFormats sets the formats of all links.
//
// Parameters:
//   - formats: the names of the formats.
func (m *alphaMultiplier) setFormats(formats string) {
	m.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(formats)...)})
}

// negotiate sets the formats and the alpha mode of the output.
//
// Parameters:
//   - formats: the names of the formats.
func (m *alphaMultiplier) negotiate(formats string) {
	m.setFormats(formats)
	mode := avutil.AlphaPremultiplied
	if m.divide {
		mode = avutil.AlphaStraight
	}
	m.context.Outputs[0].From.Alphas = avfilter.NewList(mode)
}

// send calculates a frame and sends it.
//
// Parameters:
//   - frame: the frame with the colors.
//   - alpha: the frame with the alpha.
//   - plane: the plane with the alpha.
func (m *alphaMultiplier) send(frame, alpha *avutil.Frame, plane int) error {
	out := m.context.Outputs[0]
	if m.context.Disabled || out.Color.Alpha == frame.Color.Alpha {
		return out.Push(frame)
	}
	values := pixels.PlaneRows(alpha)[plane]
	return pixels.Draw(m.context, frame, func(dst *avutil.Frame) {
		dst.Color.Alpha = out.Color.Alpha
		source := pixels.PlaneRows(frame)
		for i, rows := range pixels.PlaneRows(dst) {
			if m.planes>>i&1 == 0 || i == 3 {
				rows.CopyFrom(source[i])
				continue
			}
			f := m.row(frame, i)
			for y := range rows.Height {
				f(rows.Row(y), [][]byte{source[i].Row(y), values.Row(y)})
			}
		}
	})
}

// row returns the function that calculates a row from a row of colors and a row of alpha.
//
// Parameters:
//   - frame: the frame.
//   - plane: the index of the plane.
func (m *alphaMultiplier) row(frame *avutil.Frame, plane int) rowCombiner {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	bits := min(depth, 16) // Floating-point values use the offset of 16-bit values.
	zero := 0              // This value does not change.
	switch yuv := d.IsYUV() && d.Components > 1; {
	case yuv && plane > 0:
		zero = 1 << (bits - 1)
	case frame.Color.Range == avutil.RangeLimited, yuv && frame.Color.Range != avutil.RangeFull && !d.ForcedFullRange():
		zero = 16 << (bits - 8)
	}
	chroma := zero == 1<<(bits-1)
	if m.divide {
		return forDepth(depth, divideByAlpha[uint8](zero, chroma), divideByAlpha[uint16](zero, chroma), divideFloats(zero))
	}
	return forDepth(depth, multiplyAlpha[uint8](zero, chroma), multiplyAlpha[uint16](zero, chroma), multiplyFloats(zero))
}

// multiplyAlpha returns a function that multiplies the values of the first row with the alpha in the second row.
//
// Parameters:
//   - zero: the value that does not change.
//   - chroma: do not round the result.
func multiplyAlpha[T uint8 | uint16](zero int, chroma bool) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, depth int) {
		colors, alpha := inputs[0][:len(dst)], inputs[1][:len(dst)]
		rounding := 1 << (depth - 1)
		if chroma {
			rounding = 0
		}
		for x, v := range colors {
			dst[x] = T(((int(v)-zero)*int(alpha[x])+rounding)>>depth + zero)
		}
	}
}

// divideByAlpha returns a function that divides the values of the first row by the alpha in the second row. If the alpha is zero, the value
// does not change.
//
// Parameters:
//   - zero: the value that does not change.
//   - chroma: also permit values below zero.
func divideByAlpha[T uint8 | uint16](zero int, chroma bool) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, depth int) {
		colors, alpha := inputs[0][:len(dst)], inputs[1][:len(dst)]
		limit := 1<<depth - 1
		for x, v := range colors {
			if a := int(alpha[x]); a > 0 && a < limit {
				value := int(v) - zero
				if !chroma {
					value = max(value, 0)
				}
				v = T(max(min(value*limit/a+zero, limit), 0))
			}
			dst[x] = v
		}
	}
}

// multiplyFloats is [multiplyAlpha] for floating-point values.
//
// Parameters:
//   - zero: the 16-bit value that does not change.
func multiplyFloats(zero int) func(dst []float32, inputs [][]float32, depth int) {
	offset := float32(zero) / 65535
	return func(dst []float32, inputs [][]float32, _ int) {
		colors, alpha := inputs[0][:len(dst)], inputs[1][:len(dst)]
		for x, v := range colors {
			dst[x] = float32((v-offset)*alpha[x]) + offset
		}
	}
}

// divideFloats is [divideByAlpha] for floating-point values.
//
// Parameters:
//   - zero: the 16-bit value that does not change.
func divideFloats(zero int) func(dst []float32, inputs [][]float32, depth int) {
	offset := float32(zero) / 65535
	return func(dst []float32, inputs [][]float32, _ int) {
		colors, alpha := inputs[0][:len(dst)], inputs[1][:len(dst)]
		for x, v := range colors {
			if a := alpha[x]; a > 0 {
				v = float32((v-offset)/a) + offset
			}
			dst[x] = v
		}
	}
}

// ownAlphaFormats has the names of the formats for the filters that use the alpha of the frame.
const ownAlphaFormats = "yuva444p yuva444p9 yuva444p10 yuva444p12 yuva444p16 gbrap gbrap10 gbrap12 gbrap16 gbrapf32"

// multiplyOwnAlpha uses the alpha of the frame.
type multiplyOwnAlpha struct{ alphaMultiplier }

// Negotiate implements [avfilter.Negotiator].
func (m *multiplyOwnAlpha) Negotiate() error {
	m.negotiate(ownAlphaFormats)
	mode := avutil.AlphaStraight
	if m.divide {
		mode = avutil.AlphaPremultiplied
	}
	m.context.Inputs[0].To.Alphas = avfilter.NewList(mode)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *multiplyOwnAlpha) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return m.send(frame, frame, 3)
}

// adjustAlpha uses the alpha of the frame. It changes the colors only if a subsequent filter needs a different alpha mode.
type adjustAlpha struct{ multiplyOwnAlpha }

// Negotiate implements [avfilter.Negotiator].
func (a *adjustAlpha) Negotiate() error {
	a.setFormats(ownAlphaFormats)
	a.context.Inputs[0].To.Alphas, a.context.Outputs[0].From.Alphas = avfilter.AnyAlpha(), avfilter.AnyAlpha()
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (a *adjustAlpha) ConfigureOutput(*avfilter.Link) error {
	a.divide = a.context.Inputs[0].Color.Alpha == avutil.AlphaPremultiplied
	return nil
}

// multiplyOtherAlpha uses the first plane of a different input as the alpha.
type multiplyOtherAlpha struct {
	alphaMultiplier
	avfilter.Synchronizer
}

// Negotiate implements [avfilter.Negotiator].
func (m *multiplyOtherAlpha) Negotiate() error {
	m.negotiate("yuv444p yuvj444p yuv444p9 yuv444p10 yuv444p12 yuv444p14 yuv444p16 gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrpf32 " +
		pixels.GrayFormats)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *multiplyOtherAlpha) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(m.context); err != nil {
		return err
	}
	out.TimeBase = m.context.Inputs[0].TimeBase
	input := avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
	return m.Start(m.context, avfilter.SyncOptions{RepeatLast: true}, func() error {
		frame := m.Take(0)
		frame.PTS = avutil.RescaleTime(frame.PTS, m.TimeBase, m.context.Outputs[0].TimeBase)
		return m.send(frame, m.Current(1), 0)
	}, input, input)
}
