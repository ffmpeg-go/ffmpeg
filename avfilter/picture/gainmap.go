// a filter that calculates the difference between two pictures for displays with a different brightness
// Copyright (c) the FFmpeg developers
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

// Ported to Go from libavfilter/vf_gainmap.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "gainmap", Description: "Generate a gain map from a base/alternate pair.",
		Options: append([]string{
			"mode", "colorspace", "min", "max", "gamma", "base_offset", "alt_offset", "base_nits", "alt_nits",
		}, avfilter.SyncOptionNames...), Unnamed: 9,
		Inputs:  []avfilter.Pad{{Name: "base", Type: avutil.MediaVideo}, {Name: "alternate", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New:     newGainMapper,
	})
}

// diffuseWhite is the light of white in a picture for a usual display, in candelas for each square metre.
const diffuseWhite = 203

// These are the values from which the filter gainmap calculates the gain.
const (
	gainOfColors = iota // Each color has its own gain.
	gainOfLuma
	gainOfMaximum // The largest of the three colors.
)

// gainMapper calculates how much brighter each pixel of the alternate picture is. The output is a map with values from 0 to 1. Its
// side data tells how to convert the values to a gain.
type gainMapper struct {
	avfilter.Synchronizer
	context           *avfilter.Context
	options           avfilter.SyncOptions
	mode              int
	useAlternate      bool             // The map applies in the color space of the alternate picture.
	low, high, gamma  *avutil.Rational // The parameters of the map. If one is nil, the filter measures it for each frame.
	whites            [2]*avutil.Rational
	offsets           [2]float32 // The light that the filter adds to each picture.
	warned            bool
	curves            [2]lightCurve
	parameters        avcodec.GainMap
	sign              float32 // 1 if the alternate picture is for a brighter display, -1 for a darker one, and 0 for the same.
	luma              [3]float32
	conversion        *matrix[float32] // The conversion of the primaries for one of the two pictures, or nil.
	scale, start, pow [3]float32       // The conversion of the gain of each channel to a value of the map.
}

// newGainMapper returns the filter gainmap.
//
// Parameters:
//   - c: the context of the filter.
//   - o: the options.
func newGainMapper(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	const smallest, brightest = 1e-6, 10000
	usual := avutil.Rational{Num: 1, Den: 64}
	g := &gainMapper{
		context: c, options: avfilter.ParseSyncOptions(o),
		mode:         o.NamedInt("mode", gainOfColors, 0, 2, map[string]int{"rgb": gainOfColors, "luma": gainOfLuma, "maxrgb": gainOfMaximum}),
		useAlternate: o.NamedInt("colorspace", 0, 0, 1, map[string]int{"base": 0, "alternate": 1}) == 1,
		low:          rationalOption(o, "min", nil, -32, 32), high: rationalOption(o, "max", nil, -32, 32),
		gamma:  rationalOption(o, "gamma", nil, 1e-4, 100),
		whites: [2]*avutil.Rational{rationalOption(o, "base_nits", nil, 1, brightest), rationalOption(o, "alt_nits", nil, 1, brightest)},
	}
	base, alternate := *rationalOption(o, "base_offset", &usual, smallest, 1), *rationalOption(o, "alt_offset", &usual, smallest, 1)
	g.offsets = [2]float32{float32(base.Float()), float32(alternate.Float())}
	if g.low != nil && g.high != nil && g.low.Float() >= g.high.Float() {
		return nil, fmt.Errorf("the option min (%g) must be less than the option max (%g)", g.low.Float(), g.high.Float())
	}
	g.parameters.ChannelCount = 3
	if g.mode != gainOfColors {
		g.parameters.ChannelCount = 1
	}
	if !g.useAlternate {
		g.parameters.BaseColors = 1
	}
	for i := range g.parameters.ChannelCount {
		channel := &g.parameters.Channels[i]
		channel.BaseOffset, channel.AlternateOffset = sideRational(base), sideRational(alternate)
	}
	return g, nil
}

// rationalOption reads an option that is a fraction or a number.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func rationalOption(o *avutil.Options, name string, value *avutil.Rational, low, high float64) *avutil.Rational {
	return avutil.Option(o, name, value, func(s string) (*avutil.Rational, error) {
		var r avutil.Rational
		num, den, isFraction := strings.Cut(strings.Replace(s, ":", "/", 1), "/")
		n, errNum := strconv.ParseInt(num, 10, 32)
		d, errDen := strconv.ParseInt(den, 10, 32)
		if isFraction && errNum == nil && errDen == nil {
			r = avutil.Rational{Num: int(n), Den: int(d)}
		} else {
			v, err := eval.Calculate(s, nil, nil)
			if err != nil {
				return nil, err
			}
			r = avutil.FromFloat(v, 1<<24)
		}
		if v := r.Float(); !(v >= low && v <= high) {
			return nil, fmt.Errorf("%q is not a number from %g to %g", s, low, high)
		}
		return &r, nil
	})
}

// sideRational converts a fraction to the type for side data.
//
// Parameters:
//   - r: the fraction.
func sideRational(r avutil.Rational) avcodec.SideRational {
	return avcodec.SideRational{Num: int32(r.Num), Den: int32(r.Den)}
}

// Negotiate implements [avfilter.Negotiator].
func (g *gainMapper) Negotiate() error {
	list := func(name string) avfilter.Formats {
		return avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(name)...)}
	}
	colors := list("gbrpf32")
	g.context.Inputs[0].To, g.context.Inputs[1].To, g.context.Outputs[0].From = colors, colors, colors
	if g.mode != gainOfColors {
		g.context.Outputs[0].From = list("grayf32")
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (g *gainMapper) ConfigureOutput(out *avfilter.Link) error {
	base, alternate := g.context.Inputs[0], g.context.Inputs[1]
	if base.Width != alternate.Width || base.Height != alternate.Height {
		return fmt.Errorf("the pictures have different sizes: %dx%d and %dx%d", base.Width, base.Height, alternate.Width, alternate.Height)
	}
	out.Width, out.Height = base.Width, base.Height
	out.Color.Space, out.Color.Range = avutil.SpaceUnspecified, avutil.RangeFull
	err := g.StartPair(g.context, g.options, g.makeFrame)
	out.TimeBase = g.TimeBase
	return err
}

// makeFrame sends the map for a pair of pictures to the output.
func (g *gainMapper) makeFrame() error {
	base, alternate := g.TakePair()
	if alternate == nil {
		base.Release()
		return errors.New("there is no alternate picture")
	}
	if err := g.setColors(base, alternate); err != nil {
		base.Release()
		return err
	}
	return pixels.Draw(g.context, base, func(out *avutil.Frame) {
		out.SideData = out.SideData.WithoutColor()
		out.Color.Primaries, out.Color.Transfer = avutil.PrimariesUnspecified, avutil.TransferUnspecified
		out.Color.Space, out.Color.Range = avutil.SpaceUnspecified, avutil.RangeFull
		g.calculateGain(out, base, alternate)
		out.SideData = avutil.SetFrameData(out.SideData, avcodec.FrameGainMap{GainMap: g.parameters})
	})
}

// peakLight returns the light of the brightest value in candelas for each square metre.
//
// Parameters:
//   - frame: the frame.
func peakLight(frame *avutil.Frame) float64 {
	display, found := avutil.FindFrameData[avcodec.FrameMasteringDisplay](frame.SideData)
	if found && display.HasLuminance != 0 && display.MaxLuminance.Num > 0 {
		return display.MaxLuminance.Rational().Float()
	}
	switch frame.Color.Transfer {
	case avutil.TransferSMPTE2084:
		return 10000
	case avutil.TransferAribStdB67:
		return 1000
	}
	return diffuseWhite
}

// quantizeGain returns a fraction for a parameter of the map.
//
// Parameters:
//   - v: the number.
//   - round: selects an adjacent integer.
func quantizeGain(v float64, round func(v float64) float64) avutil.Rational {
	const scale = 1 << 22
	r, _ := avutil.Reduce(int64(round(v*scale)), scale, math.MaxInt32)
	return r
}

// setColors prepares the conversion of the colors for two pictures.
//
// Parameters:
//   - base, alternate: the pictures.
func (g *gainMapper) setColors(base, alternate *avutil.Frame) error {
	var gamuts [2]avutil.Gamut
	var whites, room [2]float64
	for i, frame := range [2]*avutil.Frame{base, alternate} {
		var known bool
		if gamuts[i], known = frame.Color.Primaries.Gamut(); !known {
			return fmt.Errorf("the color primaries %v are not known", frame.Color.Primaries)
		}
		if whites[i] = peakLight(frame); g.whites[i] != nil {
			whites[i] = g.whites[i].Float()
		}
		if err := g.curves[i].set(frame.Color.Transfer, whites[i]); err != nil {
			return err
		}
		room[i] = max(libm.Log2(whites[i]/diffuseWhite), 0)
	}
	g.parameters.BaseRoom = sideRational(quantizeGain(room[0], math.Round))
	g.parameters.AlternateRoom = sideRational(quantizeGain(room[1], math.Round))
	switch {
	case room[1] > room[0]:
		g.sign = 1
	case room[1] < room[0]:
		g.sign = -1
	default:
		g.sign = 0
		if !g.warned {
			g.context.Log("Base and alternate renditions have the same peak luminance (%.6g nits), gain map will be empty", whites[0])
			g.warned = true
		}
	}

	from, to := gamuts[1], gamuts[0] // The colors of the map are the colors of the base picture.
	if g.useAlternate {
		from, to = to, from
	}
	toXYZ := gamutToXYZ(to)
	for i, v := range toXYZ[1] {
		g.luma[i] = float32(v / to.White.Y.Float())
	}
	g.conversion = nil
	if base.Color.Primaries != alternate.Color.Primaries {
		// A different white point has no effect.
		g.conversion = new(matrix[float32])
		for i, row := range toXYZ.inverse().times(gamutToXYZ(from)) {
			for j, v := range row {
				g.conversion[i][j] = float32(v)
			}
		}
	}
	return nil
}

// calculateGain calculates the map and its parameters.
//
// Parameters:
//   - out: receives the map.
//   - base, alternate: the pictures.
func (g *gainMapper) calculateGain(out, base, alternate *avutil.Frame) {
	channels := int(g.parameters.ChannelCount)
	if g.sign == 0 {
		for i := range channels {
			clear(out.Data[i])
			g.setRange(i, avutil.Rational{Den: 1}, avutil.Rational{Den: 1})
			g.setGamma(i, avutil.Rational{Num: 1, Den: 1})
		}
		return
	}
	low, high, sum := [3]float32{}, [3]float32{}, [3]float64{}
	for i := range channels {
		low[i], high[i] = math.MaxFloat32, -math.MaxFloat32
	}
	for y := range out.Height {
		first, second, rows := colorRows(base, y), colorRows(alternate, y), colorRows(out, y)
		for x := range out.Width {
			for i, gain := range g.gain(g.light(0, first, x), g.light(1, second, x)) {
				if i == channels {
					break
				}
				rows[i][x] = gain
				low[i], high[i] = min(low[i], gain), max(high[i], gain)
				sum[i] += float64(gain)
			}
		}
	}
	for i := range channels {
		lowest, highest := quantizeGain(float64(low[i]), math.Floor), quantizeGain(float64(high[i]), math.Ceil)
		if g.low != nil {
			lowest = *g.low
		}
		if g.high != nil {
			highest = *g.high
		}
		g.setRange(i, lowest, highest)
		if g.gamma != nil {
			g.setGamma(i, *g.gamma)
			continue
		}
		// With this exponent, the mean value of the map is 0.5.
		mean := sum[i] / float64(out.Width*out.Height)
		mean = float64(float64(g.scale[i])*mean) + float64(g.start[i])
		exponent := libm.Log(.5) / libm.Log(min(max(mean, .01), .99))
		g.setGamma(i, quantizeGain(min(max(exponent, 1./8), 8), math.Round))
	}
	for y := range out.Height {
		for i, row := range colorRows(out, y)[:channels] {
			scale, start, exponent := g.scale[i], g.start[i], g.pow[i]
			for x, gain := range row {
				v := min(max(float32(scale*gain)+start, 0), 1)
				if exponent != 1 {
					v = libm.Pow32(v, exponent)
				}
				row[x] = v
			}
		}
	}
}

// colorRows returns a row of the red, green and blue planes. If the picture is gray, only the first slice has values.
//
// Parameters:
//   - frame: the picture.
//   - y: the index of the row.
func colorRows(frame *avutil.Frame, y int) *[3][]float32 {
	rows := new([3][]float32)
	if frame.PixelFormat.Descriptor().Components == 1 {
		rows[0] = pixels.PlaneRow[float32](frame, 0, y, frame.Width)
		return rows
	}
	for i, plane := range [3]int{2, 0, 1} {
		rows[i] = pixels.PlaneRow[float32](frame, plane, y, frame.Width)
	}
	return rows
}

// setRange sets the smallest and the largest gain of a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - low, high: the gain for the values 0 and 1.
func (g *gainMapper) setRange(channel int, low, high avutil.Rational) {
	first, last := float32(low.Float()), float32(high.Float())
	if g.scale[channel], g.start[channel] = 0, 0; high.Float() > low.Float() {
		g.scale[channel] = 1 / (last - first)
		g.start[channel] = -first * g.scale[channel]
	} else {
		high = low
	}
	c := &g.parameters.Channels[channel]
	c.Min, c.Max = sideRational(low), sideRational(high)
}

// setGamma sets the exponent for the values of a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - gamma: the exponent.
func (g *gainMapper) setGamma(channel int, gamma avutil.Rational) {
	g.pow[channel] = float32(gamma.Float())
	g.parameters.Channels[channel].Gamma = sideRational(gamma)
}

// light returns the light of a pixel in the color space of the map. The value 1 is the light of diffuseWhite.
//
// Parameters:
//   - picture: 0 for the base picture, and 1 for the alternate picture.
//   - rows: refer to colorRows.
//   - x: the index of the pixel.
func (g *gainMapper) light(picture int, rows *[3][]float32, x int) [3]float32 {
	v := g.curves[picture].light([3]float32{rows[0][x], rows[1][x], rows[2][x]})
	if g.conversion != nil && g.useAlternate == (picture == 0) {
		v = g.conversion.apply(v)
	}
	return [3]float32{max(v[0], 0), max(v[1], 0), max(v[2], 0)}
}

// gain returns the gain of each channel for a pixel, as a power of two. If the map has only one channel, the other values have no
// meaning.
//
// Parameters:
//   - base, alternate: the light of the two pictures.
func (g *gainMapper) gain(base, alternate [3]float32) (out [3]float32) {
	of := func(base, alternate float32) float32 {
		return g.sign * libm.Log232((alternate+g.offsets[1])/(base+g.offsets[0]))
	}
	switch g.mode {
	case gainOfLuma:
		luma := func(v [3]float32) float32 {
			return float32(g.luma[0]*v[0]) + float32(g.luma[1]*v[1]) + float32(g.luma[2]*v[2])
		}
		out[0] = of(luma(base), luma(alternate))
	case gainOfMaximum:
		out[0] = of(max(base[0], base[1], base[2]), max(alternate[0], alternate[1], alternate[2]))
	default:
		for i := range out {
			out[i] = of(base[i], alternate[i])
		}
	}
	return out
}

// lightCurve converts the values of a picture to light.
type lightCurve struct {
	transfer avutil.ColorTransfer
	white    float64
	table    []float32               // The light for equidistant values from 0 to 1. The last item occurs twice.
	exact    func(color *[3]float64) // Calculates the light if a table for one color is not sufficient, or nil.
}

// set prepares the conversion.
//
// Parameters:
//   - transfer: the transfer function.
//   - white: the light of white.
func (l *lightCurve) set(transfer avutil.ColorTransfer, white float64) error {
	if (l.table != nil || l.exact != nil) && transfer == l.transfer && white == l.white {
		return nil
	}
	display, known := transfer.Display(white, 0)
	if !known {
		return fmt.Errorf("the transfer function %v is not known", transfer)
	}
	*l = lightCurve{transfer: transfer, white: white, exact: display.Light}
	if transfer == avutil.TransferAribStdB67 || transfer == avutil.TransferSMPTE428 {
		return nil // The light of a color depends on the other colors, or it is different for each color.
	}
	const steps = 1024
	l.exact, l.table = nil, make([]float32, steps+2)
	for i := range l.table {
		color := [3]float64{float64(min(i, steps)) / steps}
		display.Light(&color)
		l.table[i] = float32(color[0] / diffuseWhite)
	}
	return nil
}

// light returns the light of a color. The value 1 is the light of diffuseWhite.
//
// Parameters:
//   - v: the color.
func (l *lightCurve) light(v [3]float32) [3]float32 {
	if l.exact != nil {
		color := [3]float64{float64(v[0]), float64(v[1]), float64(v[2])}
		l.exact(&color)
		for i := range v {
			v[i] = float32(color[i] / diffuseWhite)
		}
		return v
	}
	for i := range v {
		position := float32(min(max(v[i], 0), 1) * float32(len(l.table)-2))
		index := int(position)
		first, second := l.table[index], l.table[index+1]
		rest := position - float32(index)
		v[i] = first + float32(rest*(second-first))
	}
	return v
}
