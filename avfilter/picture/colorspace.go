// The filter colorspace.
// Copyright (c) 2016 Ronald S. Bultje <rsbultje@gmail.com>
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

// Ported to Go from libavfilter/vf_colorspace.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "colorspace", Description: "Convert between colorspaces.",
		Options: []string{"all", "space", "range", "primaries", "trc", "format", "fast", "dither", "wpadapt", "clipgamut", "iall", "ispace", "irange", "iprimaries", "itrc"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline, New: newStandardConverter,
	})
}

// colorStandard is a set of color properties with a name.
type colorStandard struct {
	name  string
	color avutil.Color
}

// colorStandards contains the sets for the options all and iall. The index is the number of FFmpeg.
var colorStandards = []colorStandard{
	{},
	{"bt470m", avutil.Color{Space: avutil.SpaceSMPTE170M, Primaries: avutil.PrimariesBT470M, Transfer: avutil.TransferGamma22}},
	{"bt470bg", avutil.Color{Space: avutil.SpaceBT470BG, Primaries: avutil.PrimariesBT470BG, Transfer: avutil.TransferGamma28}},
	{"bt601-6-525", avutil.Color{Space: avutil.SpaceSMPTE170M, Primaries: avutil.PrimariesSMPTE170M, Transfer: avutil.TransferSMPTE170M}},
	{"bt601-6-625", avutil.Color{Space: avutil.SpaceBT470BG, Primaries: avutil.PrimariesBT470BG, Transfer: avutil.TransferSMPTE170M}},
	{"bt709", avutil.Color{Space: avutil.SpaceBT709, Primaries: avutil.PrimariesBT709, Transfer: avutil.TransferBT709}},
	{"smpte170m", avutil.Color{Space: avutil.SpaceSMPTE170M, Primaries: avutil.PrimariesSMPTE170M, Transfer: avutil.TransferSMPTE170M}},
	{"smpte240m", avutil.Color{Space: avutil.SpaceSMPTE240M, Primaries: avutil.PrimariesSMPTE240M, Transfer: avutil.TransferSMPTE240M}},
	{"bt2020", avutil.Color{Space: avutil.SpaceBT2020NCL, Primaries: avutil.PrimariesBT2020, Transfer: avutil.TransferBT202010}},
}

// These are names that only this filter uses.
var (
	spaceAliases     = map[string]avutil.ColorSpace{"bt2020ncl": avutil.SpaceBT2020NCL}
	primariesAliases = map[string]avutil.ColorPrimaries{"jedec-p22": avutil.PrimariesEBU3213}
	transferAliases  = map[string]avutil.ColorTransfer{"gamma22": avutil.TransferGamma22, "gamma28": avutil.TransferGamma28, "srgb": avutil.TransferIEC6196621, "xvycc": avutil.TransferIEC6196624}
)

// transferCurve is a function between the light and the signal. The lower part of the function is a line.
type transferCurve struct{ alpha, beta, gamma, delta float64 }

// curve709 is the function of many standards.
var curve709 = transferCurve{1.099, 0.018, 0.45, 4.5}

// transferCurves contains the functions that the filter supports.
var transferCurves = map[avutil.ColorTransfer]transferCurve{
	avutil.TransferBT709: curve709, avutil.TransferSMPTE170M: curve709, avutil.TransferIEC6196624: curve709, avutil.TransferBT202010: curve709,
	avutil.TransferGamma22: {1, 0, 1 / 2.2, 0}, avutil.TransferGamma28: {1, 0, 1 / 2.8, 0}, avutil.TransferLinear: {1, 0, 1, 0},
	avutil.TransferSMPTE240M: {1.1115, 0.0228, 0.45, 4}, avutil.TransferIEC6196621: {1.055, 0.0031308, 1 / 2.4, 12.92},
	avutil.TransferBT202012: {1.0993, 0.0181, 0.45, 4.5},
}

// powerFunction calculates a power.
type powerFunction = func(x, y float64) float64

// signal returns the signal for a quantity of light.
//
// Parameters:
//   - pow: the function for the powers.
//   - light: the light. The usual range is from 0 to 1, but smaller and larger numbers are possible.
func (c transferCurve) signal(pow powerFunction, light float64) float64 {
	switch {
	case light <= -c.beta:
		return float64(-c.alpha*pow(-light, c.gamma)) + (c.alpha - 1)
	case light < c.beta:
		return c.delta * light
	}
	return float64(c.alpha*pow(light, c.gamma)) - (c.alpha - 1)
}

// light returns the light for a signal. It is the inverse of the method signal.
//
// Parameters:
//   - pow: the function for the powers.
//   - signal: the signal.
func (c transferCurve) light(pow powerFunction, signal float64) float64 {
	limit, scale, exponent := float64(c.beta*c.delta), 1/c.alpha, 1/c.gamma
	switch {
	case signal <= -limit:
		return -pow(float64((1-c.alpha-signal)*scale), exponent)
	case signal < limit:
		return signal * (1 / c.delta)
	}
	return pow(float64((signal+c.alpha-1)*scale), exponent)
}

// Constants for the values of red, green and blue between the steps of the conversion.
const (
	lightUnit  = 28672 // The value for the light or the signal 1.
	lightBlack = 2048  // The number of negative values in a table.
)

// lightTable returns a table for a function between the light and the signal. The index is a value with 16 bits, without its sign.
//
// Parameters:
//   - f: the function.
//   - clip: limit the results to the range from 0 to 1.
func lightTable(f func(pow powerFunction, v float64) float64, clip bool) *[1 << 16]int16 {
	low, high := math.MinInt16, math.MaxInt16
	if clip {
		low, high = 0, lightUnit
	}
	table := new([1 << 16]int16)
	result := int16(0)
	for i := math.MinInt16; i <= math.MaxInt16; i++ {
		// As in FFmpeg, the function has a different result only for the first values below 0 and above 1.
		if i >= -lightBlack && i < 1<<15-lightBlack || i == math.MinInt16 {
			position := float64(max(i, -lightBlack)) / lightUnit
			v := float64(f(math.Pow, position) * lightUnit)
			if fraction := v - math.Floor(v); math.Abs(fraction-0.5) < 1e-6 {
				v = f(libm.Pow, position) * lightUnit // The slow function is always exact.
			}
			result = int16(min(max(int(math.RoundToEven(v)), low), high))
		}
		table[uint16(i)] = result
	}
	return table
}

// standardConverter converts a video between color standards.
type standardConverter struct {
	context          *avfilter.Context
	input            avutil.Color // The properties that replace the properties of the input.
	output           avutil.Color
	format           avutil.PixelFormat
	allInput         int // An index of colorStandards, or 0.
	allOutput        int
	fast             bool // Ignore the primaries and the transfer functions.
	dither           bool
	adaption         int // An index of coneMatrices. The largest number means no adaption.
	clip             bool
	deepens          bool         // Select the version of BT.2020 for 12 bits if the output has 12 bits.
	last, lastOutput avutil.Color // The properties for the current plan.
	plan             *standardPlan
}

// newStandardConverter returns the filter colorspace.
//
// Parameters:
//   - c: the context.
//   - o: the options.
func newStandardConverter(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	names := map[string]int{}
	for i, s := range colorStandards[1:] {
		names[s.name] = i + 1
	}
	s := &standardConverter{
		context: c, fast: o.Bool("fast", false),
		dither:    o.NamedInt("dither", 0, 0, 1, map[string]int{"none": 0, "fsb": 1}) == 1,
		adaption:  o.NamedInt("wpadapt", 0, 0, 2, map[string]int{"bradford": 0, "vonkries": 1, "identity": 2}),
		clip:      o.NamedInt("clipgamut", 0, 0, 1, map[string]int{"none": 0, "rgb": 1}) == 1,
		allOutput: o.NamedInt("all", 0, 0, len(colorStandards)-1, names), allInput: o.NamedInt("iall", 0, 0, len(colorStandards)-1, names),
		format: avutil.Option(o, "format", avutil.PixelNone, avutil.ParsePixelFormat),
		input:  readColor(o, "i", "itrc"), output: readColor(o, "", "trc"),
	}
	target := colorStandards[s.allOutput].color
	s.deepens = s.output.Transfer == avutil.TransferUnspecified && target.Transfer == avutil.TransferBT202010
	target.Override(s.output)
	s.output = target
	if _, ok := s.output.Space.FromRGB(); !ok {
		if s.output.Space == avutil.SpaceUnspecified {
			return nil, errors.New("one of the options all and space is necessary")
		}
		return nil, fmt.Errorf("the filter does not support the output color space %v", s.output.Space)
	}
	return s, nil
}

// readColor reads the options for color properties.
//
// Parameters:
//   - o: the options.
//   - prefix: the first letters of the names.
//   - transfer: the name of the option for the transfer function.
func readColor(o *avutil.Options, prefix, transfer string) avutil.Color {
	return avutil.Color{
		Space:     avutil.Option(o, prefix+"space", avutil.SpaceUnspecified, withAliases(spaceAliases, avutil.ParseColorSpace)),
		Range:     avutil.Option(o, prefix+"range", avutil.RangeUnknown, avutil.ParseColorRange),
		Primaries: avutil.Option(o, prefix+"primaries", avutil.PrimariesUnspecified, withAliases(primariesAliases, avutil.ParseColorPrimaries)),
		Transfer:  avutil.Option(o, transfer, avutil.TransferUnspecified, withAliases(transferAliases, avutil.ParseColorTransfer)),
	}
}

// withAliases returns a function that reads a property and that knows more names.
//
// Parameters:
//   - aliases: the names.
//   - parse: the function for all other names.
func withAliases[T any](aliases map[string]T, parse func(s string) (T, error)) func(s string) (T, error) {
	return func(s string) (T, error) {
		if v, ok := aliases[s]; ok {
			return v, nil
		}
		return parse(s)
	}
}

// Negotiate implements [avfilter.Negotiator].
func (s *standardConverter) Negotiate() error {
	in, out := s.context.Inputs[0], s.context.Outputs[0]
	formats := avfilter.NewList(avfilter.PixelFormatsByName("yuv420p yuv422p yuv444p yuv420p10 yuv422p10 yuv444p10 yuv420p12 yuv422p12 yuv444p12 yuvj420p yuvj422p yuvj444p")...)
	in.To.PixelFormats, out.From.PixelFormats = formats, formats
	if s.format != avutil.PixelNone {
		out.From.PixelFormats = avfilter.NewList(s.format)
	}
	out.From.Spaces = avfilter.NewList(s.output.Space)
	if s.output.Range != avutil.RangeUnknown {
		out.From.Ranges = avfilter.NewList(s.output.Range)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *standardConverter) ConfigureOutput(out *avfilter.Link) error {
	if in := s.context.Inputs[0]; in.Width%2 != 0 || in.Height%2 != 0 {
		return fmt.Errorf("the width and the height must be even, but the size is %dx%d", in.Width, in.Height)
	}
	if d := out.PixelFormat.Descriptor(); d.Flags&avutil.PixelRGB != 0 || len(d.Component) < 3 || d.Component[0].Depth > 12 || d.Component[0].Depth == 9 {
		return fmt.Errorf("the filter does not support the output format %v", out.PixelFormat)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *standardConverter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	link := s.context.Outputs[0]
	color := frame.Color
	color.Space, color.Primaries, color.Transfer = s.output.Space, s.output.Primaries, s.output.Transfer
	if s.output.Range != avutil.RangeUnknown {
		color.Range = s.output.Range
	}
	if s.deepens && link.PixelFormat.Descriptor().Component[0].Depth == 12 {
		color.Transfer = avutil.TransferBT202012
	}
	if s.plan == nil || frame.Color != s.last || color != s.lastOutput {
		plan, err := s.newPlan(frame, color, link.PixelFormat)
		if err != nil {
			frame.Release()
			return err
		}
		s.plan, s.last, s.lastOutput = plan, frame.Color, color
	}
	out := frame
	if !s.plan.copies {
		var err error
		if out, err = link.NewVideoFrame(); err != nil {
			frame.Release()
			return err
		}
		out.CopyProperties(frame)
		s.plan.convert(out, frame)
		defer frame.Release()
	}
	if color.Primaries != frame.Color.Primaries || color.Transfer != frame.Color.Transfer {
		out.SideData = out.SideData.WithoutColor()
	}
	out.PixelFormat, out.Color = link.PixelFormat, color
	return link.Push(out)
}

// source returns the color properties of the input, after the changes of the options.
//
// Parameters:
//   - frame: the frame.
func (s *standardConverter) source(frame *avutil.Frame) avutil.Color {
	color := frame.Color
	if s.allInput != 0 {
		color.Override(colorStandards[s.allInput].color)
	}
	color.Override(s.input)
	return color
}

// newPlan prepares the conversion.
//
// Parameters:
//   - frame: a frame with the properties of the input.
//   - target: the color properties of the output.
//   - format: the pixel format of the output.
func (s *standardConverter) newPlan(frame *avutil.Frame, target avutil.Color, format avutil.PixelFormat) (*standardPlan, error) {
	source := s.source(frame)
	gamut, ok := source.Primaries.Gamut()
	if !ok {
		return nil, fmt.Errorf("the filter does not support the input primaries %v", source.Primaries)
	}
	targetGamut, ok := target.Primaries.Gamut()
	if !ok {
		return nil, fmt.Errorf("the filter does not support the output primaries %v", target.Primaries)
	}
	curve, ok := transferCurves[source.Transfer]
	if !ok {
		return nil, fmt.Errorf("the filter does not support the input transfer function %v", source.Transfer)
	}
	targetCurve, ok := transferCurves[target.Transfer]
	if !ok {
		return nil, fmt.Errorf("the filter does not support the output transfer function %v", target.Transfer)
	}
	space, ok := source.Space.FromRGB()
	if !ok {
		return nil, fmt.Errorf("the filter does not support the input color space %v", source.Space)
	}
	targetSpace, _ := target.Space.FromRGB()

	p := &standardPlan{from: newSignalLevels(frame.PixelFormat, source.Range), to: newSignalLevels(format, target.Range)}
	keepsLight := s.fast || gamut == targetGamut && curve == targetCurve
	p.direct = keepsLight && p.from.shiftX == p.to.shiftX && p.from.shiftY == p.to.shiftY
	if p.copies = p.direct && source.Range == target.Range && space == targetSpace && p.from.depth == p.to.depth; p.copies {
		return p, nil
	}
	p.memory = newStandardRows(frame.Width)
	toRGB, toYUV := matrix3(space).inverse(), matrix3(targetSpace)
	if p.direct {
		p.planes = directSteps(toYUV.times(toRGB), p.from, p.to)
		return p, nil
	}
	p.decode, p.encode = decodeSteps(toRGB, p.from), encodeSteps(toYUV, p.to)
	if s.dither {
		p.dither = newErrorSpreaders(p.to, frame.Width)
	}
	if !keepsLight {
		p.linear, p.signal = lightTable(curve.light, s.clip), lightTable(targetCurve.signal, s.clip)
		if gamut != targetGamut {
			steps := gamutSteps(gamut, targetGamut, s.adaption)
			p.gamut = &steps
		}
	}
	return p, nil
}
