// the filter surround, which makes a sound with more channels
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

// Ported to Go from libavfilter/af_surround.c in FFmpeg 9.1.

package sound

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

// upmixNames has the channels that the filter surround supports, with the names in the options.
var upmixNames = []struct{ channel, option string }{
	{"FL", "fl"}, {"FR", "fr"}, {"FC", "fc"}, {"LFE", "lfe"}, {"BL", "bl"}, {"BR", "br"}, {"BC", "bc"}, {"SL", "sl"}, {"SR", "sr"},
}

// upmixLayouts has the layouts for the output of the filter surround.
var upmixLayouts = []string{
	"mono", "stereo", "2.1", "3.0(back)", "quad(side)", "3.0", "3.1", "quad", "4.0", "4.1", "5.0(side)", "5.1(side)", "5.0", "5.1", "6.0", "6.1",
	"7.0", "7.1", "octagonal",
}

func init() {
	options := []string{
		"chl_out", "chl_in", "level_in", "level_out", "lfe", "lfe_low", "lfe_high", "lfe_mode", "smooth", "angle", "focus", "allx", "ally",
		"win_size", "win_func", "overlap",
	}
	for _, name := range upmixNames {
		options = append(options, name.option+"_in", name.option+"_out")
		if name.option != "lfe" {
			options = append(options, name.option+"x", name.option+"y")
		}
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "surround", Description: "Apply audio surround upmix filter.", Options: options, Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: newSurround,
	})
}

// surround makes a sound with more channels.
type surround struct {
	overlapped
	from, to         avutil.ChannelLayout
	settings         upmixSettings
	lowCut, highCut  int // The range in Hz where the filter for low frequencies becomes zero.
	forward, inverse *tx.Transform[float32]
	levels, gains    []float32               // The gains for the channels of the input and of the output.
	spectra, results [][]tx.Complex[float32] // The spectra of the inputs and of the outputs.
	block            []float32
	mixer            spectrumMixer
}

// spectrumMixer calculates the spectra of the outputs.
type spectrumMixer interface {
	// mix calculates all outputs for one time.
	mix(out, in [][]tx.Complex[float32])
}

// upmixSettings has the options for the positions of the sound.
type upmixSettings struct {
	bass, subtract  bool // Make a channel for low frequencies, and remove it from the other channels.
	smooth          float32
	angle, focus    float32
	spread          map[avutil.Channel][2]float32 // The exponents for the horizontal and the vertical distance to a channel.
	lowCut, highCut float32                       // The limits for the low frequencies, as indexes in a spectrum.
}

// newSurround makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSurround(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &surround{
		to: avutil.Option(o, "chl_out", layoutNamed("5.1"), avutil.ParseLayout), from: avutil.Option(o, "chl_in", avutil.Stereo, avutil.ParseLayout),
		lowCut: o.Int("lfe_low", 128, 0, 256), highCut: o.Int("lfe_high", 256, 0, 512),
		settings: upmixSettings{
			bass: o.Bool("lfe", true), subtract: o.NamedInt("lfe_mode", 0, 0, 1, map[string]int{"add": 0, "sub": 1}) == 1,
			smooth: single(o, "smooth", 0, 0, 1), angle: single(o, "angle", 90, 0, 360), focus: single(o, "focus", 0, -1, 1),
			spread: map[avutil.Channel][2]float32{},
		},
	}
	// As in FFmpeg, the levels of the channels replace these levels.
	o.Float("level_in", 1, 0, 10)
	o.Float("level_out", 1, 0, 10)
	s.context, s.process, s.size = c, s.upmix, o.Int("win_size", 4096, 1024, 65536)
	s.levels, s.gains = make([]float32, s.from.Channels), make([]float32, s.to.Channels)
	allX, allY := single(o, "allx", -1, -1, 15), single(o, "ally", -1, -1, 15)
	for _, name := range upmixNames {
		channel, _ := avutil.ParseChannel(name.channel)
		in, out := single(o, name.option+"_in", 1, 0, 10), single(o, name.option+"_out", 1, 0, 10)
		if i := slices.Index(s.from.List(), channel); i >= 0 {
			s.levels[i] = in
		}
		if i := slices.Index(s.to.List(), channel); i >= 0 {
			s.gains[i] = out
		}
		var spread [2]float32
		if channel != lowFrequencies {
			spread = [2]float32{single(o, name.option+"x", 0.5, 0.06, 15), single(o, name.option+"y", 0.5, 0.06, 15)}
		}
		if allX >= 0 {
			spread[0] = allX
		}
		if allY >= 0 {
			spread[1] = allY
		}
		s.settings.spread[channel] = spread
	}
	if s.lowCut >= s.highCut {
		return nil, fmt.Errorf("the option lfe_low (%d) must be less than lfe_high (%d)", s.lowCut, s.highCut)
	}
	shape := window.Function(o.NamedInt("win_func", int(window.Hann), 0, int(window.Kaiser), window.Names))
	overlap := single(o, "overlap", 0.5, 0, 1)
	if overlap == 1 {
		overlap = shape.Overlap()
	}
	s.hop = max(1, int(float64(s.size)*(1-float64(overlap))))
	s.makeWindow(shape)
	return s, s.selectMixer()
}

// layoutNamed returns a layout with a name that is always correct.
//
// Parameters:
//   - name: the name.
func layoutNamed(name string) avutil.ChannelLayout {
	layout, _ := avutil.ParseLayout(name)
	return layout
}

// makeWindow calculates the window for the transforms. The largest sum of all windows at one time is 1.
//
// Parameters:
//   - shape: the window function.
func (s *surround) makeWindow(shape window.Function) {
	s.window = window.New(shape, s.size)
	sums, largest := make([]float32, s.size), float32(0)
	root := mathOf[float32]().sqrt
	for i := range s.window {
		s.window[i] = root(s.window[i] / float32(s.size))
	}
	for start := 0; start < s.size; start += s.hop {
		for i, v := range s.window {
			sums[(i+start)%s.size] += v
		}
	}
	for _, v := range sums {
		largest = max(largest, v)
	}
	gain := 1 / (largest * root(float32(s.size)))
	for i := range s.gains {
		s.gains[i] *= gain
	}
}

// selectMixer selects the calculation for the layouts.
func (s *surround) selectMixer() error {
	is := func(layout avutil.ChannelLayout, names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return layoutNamed(name) == layout })
	}
	switch known := is(s.to, upmixLayouts...); {
	case known && is(s.from, "stereo", "2.1", "3.0"):
		s.mixer = newFrontUpmixer(&s.settings, s.from, s.to, s.size/2+1)
	case is(s.to, "7.1") && is(s.from, "5.0(side)", "5.1", "5.1(side)"):
		s.mixer = &sideUpmixer{
			upmixSettings: &s.settings, bassInput: s.from.Channels == 6, back: is(s.from, "5.1"), speakers: newSpeakers(s.to, s.settings.spread),
		}
	default:
		return fmt.Errorf("the filter cannot convert the layout %q to %q", s.from, s.to)
	}
	return nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *surround) Negotiate() error {
	s.context.Inputs[0].To.Layouts, s.context.Outputs[0].From.Layouts = avfilter.NewList(s.from), avfilter.NewList(s.to)
	s.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *surround) ConfigureInput(in *avfilter.Link) (err error) {
	half := float64(in.SampleRate) * 0.5
	s.settings.lowCut = float32(float64(s.lowCut) / half * float64(s.size/2))
	s.settings.highCut = float32(float64(s.highCut) / half * float64(s.size/2))
	spectra := func(channels int) [][]tx.Complex[float32] {
		out := make([][]tx.Complex[float32], channels)
		for i := range out {
			out[i] = make([]tx.Complex[float32], s.size/2+1)
		}
		return out
	}
	s.spectra, s.results, s.block = spectra(s.from.Channels), spectra(s.to.Channels), make([]float32, s.size)
	s.makeBlocks()
	s.forward, s.inverse, err = newTransforms(tx.RDFT, s.size, 1)
	return err
}

// upmix adds the sound for the output to the sums.
func (s *surround) upmix(*avutil.Frame) {
	for c, input := range s.inputs {
		for i, v := range input {
			s.block[i] = v * s.window[i] * s.levels[c]
		}
		s.forward.Real(tx.FromComplex(s.spectra[c]), s.block, 1)
	}
	s.mixer.mix(s.results, s.spectra)
	for c, sum := range s.sums {
		s.inverse.Real(s.block, tx.FromComplex(s.results[c]), 1)
		s.addWindowed(sum, s.block, s.gains[c])
	}
}
