// Second-order recursive filters, for example equalizers
// Copyright (c) 2006-2008 Rob Sykes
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

// Ported to Go from libavfilter/af_biquads.c in FFmpeg 9.1.

package sound

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// biquadAliases gives the short names of the options.
var biquadAliases = map[string]string{
	"f": "frequency", "t": "width_type", "w": "width", "g": "gain", "p": "poles", "m": "mix", "c": "channels",
	"n": "normalize", "o": "order", "a": "transform", "r": "precision", "b": "blocksize",
}

func init() {
	register := func(name, description string, kind *biquadKind, frequency, width float64, own []string, last ...string) {
		names := append([]string{"frequency", "width_type", "width"}, own...)
		if kind == nil {
			names = own
		}
		names = append(names, "mix", "channels", "normalize")
		if last == nil {
			last = []string{"transform", "precision", "blocksize"}
		}
		names = append(names, last...)
		aliases := map[string]string{}
		for short, long := range biquadAliases {
			if slices.Contains(names, long) {
				aliases[short] = long
			}
		}
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: names, Aliases: aliases,
			Commands: avfilter.Except("poles", "transform", "precision", "blocksize"),
			Inputs:   avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return newBiquad(c, o, kind, frequency, width), nil
			},
		})
	}
	gain, shelves := []string{"gain"}, []string{"gain", "poles"}
	poles := []string{"poles"}
	register("equalizer", "Apply two-pole peaking equalization (EQ) filter.", &equalizerKind, 0, 1, gain)
	register("bass", "Boost or cut lower frequencies.", &bassKind, 100, 0.5, shelves)
	register("lowshelf", "Apply a low shelf filter.", &lowShelfKind, 100, 0.5, shelves)
	register("treble", "Boost or cut upper frequencies.", &trebleKind, 3000, 0.5, shelves)
	register("highshelf", "Apply a high shelf filter.", &highShelfKind, 3000, 0.5, shelves)
	register("tiltshelf", "Apply a tilt shelf filter.", &tiltShelfKind, 3000, 0.5, shelves)
	register("bandpass", "Apply a two-pole Butterworth band-pass filter.", &bandPassKind, 3000, 0.5, []string{"csg"})
	register("bandreject", "Apply a two-pole Butterworth band-reject filter.", &bandRejectKind, 3000, 0.5, nil)
	register("lowpass", "Apply a low-pass filter with 3dB point frequency.", &lowPassKind, 500, 0.707, poles)
	register("highpass", "Apply a high-pass filter with 3dB point frequency.", &highPassKind, 3000, 0.707, poles)
	register("allpass", "Apply a two-pole all-pass filter.", &allPassKind, 3000, 0.707, nil,
		"order", "transform", "precision")
	register("biquad", "Apply a biquad IIR filter with the given coefficients.", nil, 0, 0,
		[]string{"a0", "a1", "a2", "b0", "b1", "b2"})
}

// biquadStructure is the structure of the calculation.
type biquadStructure int

const (
	structureDI biquadStructure = iota
	structureDII
	structureTDI
	structureTDII
	structureLattice
	structureState
	structureZeroDelay
)

// biquad is a recursive filter with two poles and two zeros.
type biquad struct {
	context   *avfilter.Context
	kind      *biquadKind // This is nil if the user gives the coefficients.
	design    biquadDesign
	custom    biquadCoefficients // The coefficients from the user.
	mix       float64
	channels  string
	normalize bool
	structure biquadStructure
	precision int

	section biquadSection // This is nil if the filter does nothing.
	states  []biquadState // The state of each channel.
	active  []bool        // Tells which channels the filter changes.

	// These fields are for the mode that filters blocks forward and backward.
	block   int // The number of samples in a block, or 0.
	blocks  []biquadBlock
	samples int   // The number of samples in the block before.
	pts     int64 // The time of the block before.
	ended   bool
}

// newBiquad makes a filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - kind: the type of the filter, or nil if the user gives the coefficients.
//   - frequency, width: the default values.
func newBiquad(c *avfilter.Context, o *avutil.Options, kind *biquadKind, frequency, width float64) *biquad {
	b := &biquad{
		context: c, kind: kind, mix: o.Float("mix", 1, 0, 1), channels: o.String("channels", "all"),
		normalize: o.Bool("normalize", false), block: o.Int("blocksize", 0, 0, 32768), pts: avutil.NoTimestamp,
		precision: o.NamedInt("precision", -1, -1, 3, map[string]int{"auto": -1, "s16": 0, "s32": 1, "f32": 2, "f64": 3}),
		structure: avutil.Choice(o, "transform", structureDI, map[string]biquadStructure{
			"di": structureDI, "dii": structureDII, "tdi": structureTDI, "tdii": structureTDII,
			"latt": structureLattice, "svf": structureState, "zdf": structureZeroDelay}),
	}
	if kind == nil {
		for i, name := range []string{"0", "1", "2"} {
			first := 0.
			if i == 0 {
				first = 1
			}
			b.custom.a[i] = o.Float("a"+name, first, math.MinInt32, math.MaxInt32)
			b.custom.b[i] = o.Float("b"+name, 0, math.MinInt32, math.MaxInt32)
		}
		return b
	}
	b.design = biquadDesign{
		frequency: o.Float("frequency", frequency, 0, 999999),
		width:     o.Float("width", width, 0, 99999),
		widthType: avutil.Choice(o, "width_type", widthQ, map[string]widthType{
			"h": widthHertz, "o": widthOctave, "q": widthQ, "s": widthSlope, "k": widthKilohertz}),
		gain:          o.Float("gain", 0, -900, 900),
		onePole:       o.Int("poles", 2, 1, 2) == 1 || o.Int("order", 2, 1, 2) == 1,
		constantSkirt: o.Bool("csg", false),
	}
	return b
}

// Negotiate implements [avfilter.Negotiator].
func (b *biquad) Negotiate() error {
	formats := []avutil.SampleFormat{avutil.SampleS16Planar, avutil.SampleS32Planar, avutil.SampleFloatPlanar,
		avutil.SampleDoublePlanar}
	if b.precision >= 0 {
		formats = formats[b.precision:][:1]
	}
	b.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(formats...)})
	return nil
}

// coefficients returns the coefficients for the structure of the filter. The result is false if the options are not
// possible. Then FFmpeg does not change the samples.
//
// Parameters:
//   - rate: the sample rate.
func (b *biquad) coefficients(rate int) (biquadCoefficients, bool) {
	c := b.custom
	b.design.rate = float64(rate)
	if b.kind != nil {
		gain := b.design.gain
		if b.kind == &tiltShelfKind {
			gain += gain
		}
		if !b.design.prepare(gain) {
			return c, false
		}
		if b.structure == structureZeroDelay {
			return b.design.zeroDelay(b.kind), true
		}
		c = b.kind.direct(&b.design)
	} else if b.structure == structureZeroDelay {
		return c, true
	}
	c.scale(b.normalize)
	if b.kind == &tiltShelfKind {
		for i := range c.b {
			c.b[i] /= b.design.amplitude
		}
	}
	switch b.structure {
	case structureLattice:
		c = c.lattice()
	case structureState:
		c = c.stateVariable()
	}
	return c, true
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *biquad) ConfigureInput(in *avfilter.Link) error {
	c, ok := b.coefficients(in.SampleRate)
	if !ok {
		return nil
	}
	none := math.Inf(1)
	switch in.SampleFormat {
	case avutil.SampleS16Planar:
		b.section = newSection[int16, float32](b.structure, c, b.mix, math.MinInt16, math.MaxInt16)
	case avutil.SampleS32Planar:
		b.section = newSection[int32, float64](b.structure, c, b.mix, math.MinInt32, math.MaxInt32)
	case avutil.SampleFloatPlanar:
		b.section = newSection[float32, float32](b.structure, c, b.mix, -none, none)
	case avutil.SampleDoublePlanar:
		b.section = newSection[float64, float64](b.structure, c, b.mix, -none, none)
	}
	b.states = make([]biquadState, in.Layout.Channels)
	var err error
	if b.active, err = selectChannels(b.channels, in.Layout); err != nil {
		return err
	}
	if b.block > 0 {
		in.MinSamples, in.MaxSamples = b.block, b.block
		b.blocks = make([]biquadBlock, in.Layout.Channels)
		for i := range b.blocks {
			b.blocks[i] = newBiquadBlock(b.block * in.SampleFormat.Size())
		}
	}
	return nil
}

// selectChannels tells which channels of a layout are in a list.
//
// Parameters:
//   - names: the layout with the selected channels, or "all".
//   - layout: the layout to examine.
func selectChannels(names string, layout avutil.ChannelLayout) ([]bool, error) {
	selected := make([]bool, layout.Channels)
	if names == "all" {
		for i := range selected {
			selected[i] = true
		}
		return selected, nil
	}
	list, err := avutil.ParseLayout(names)
	if err != nil {
		return nil, err
	}
	for i, channel := range layout.List() {
		selected[i] = slices.Contains(list.List(), channel)
	}
	return selected, nil
}

// Succeed implements [avfilter.Successor].
func (b *biquad) Succeed(previous avfilter.Filter) {
	old := previous.(*biquad)
	b.states, b.blocks, b.samples, b.pts, b.ended = old.states, old.blocks, old.samples, old.pts, old.ended
}

// Activate implements [avfilter.Activator].
func (b *biquad) Activate() error {
	in, out := b.context.Inputs[0], b.context.Outputs[0]
	switch {
	case b.section == nil:
		return b.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) { return frame, nil }, nil)
	case b.block == 0:
		return b.context.Step(b.process, nil)
	}
	if status, _ := in.Status(); status != nil && !b.ended {
		b.ended = true
		if b.pts != avutil.NoTimestamp && !out.Closed() {
			return out.Push(b.processBlock(nil))
		}
	}
	return b.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) {
		result := b.processBlock(frame)
		b.pts, b.samples = frame.PTS, frame.Samples
		frame.Release()
		return result, nil
	}, nil)
}

// process filters a frame.
//
// Parameters:
//   - frame: the frame.
func (b *biquad) process(frame *avutil.Frame) (*avutil.Frame, error) {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return nil, err
	}
	for i, plane := range frame.Data {
		if b.active[i] {
			b.section.filter(plane, plane, &b.states[i], b.context.Disabled)
		}
	}
	return frame, nil
}

// processBlock filters a block and returns the block before it. The result is nil for the first block.
//
// Parameters:
//   - frame: the block, or nil after the last one. The frame stays with the caller.
func (b *biquad) processBlock(frame *avutil.Frame) *avutil.Frame {
	var result *avutil.Frame
	if b.pts != avutil.NoTimestamp {
		result = b.context.Outputs[0].NewAudioFrame(b.samples)
		if frame != nil {
			result.CopyProperties(frame)
		}
		result.PTS = b.pts
	}
	for i := range b.blocks {
		var src, dst []byte
		if frame != nil {
			src = frame.Data[i]
		}
		if result != nil {
			dst = result.Data[i]
		}
		switch block := &b.blocks[i]; {
		case !b.active[i]:
			copy(dst, src)
		case frame == nil:
			copy(dst, block.output[len(block.output)/2:])
		default:
			block.add(b.section, src, &b.states[i], b.context.Disabled)
			copy(dst, block.output)
		}
	}
	return result
}

// biquadBlock keeps the samples of one channel for the filter in the two directions. Each buffer has two blocks.
type biquadBlock struct{ input, output []byte }

// newBiquadBlock makes the buffers.
//
// Parameters:
//   - size: the size of a block in bytes.
func newBiquadBlock(size int) biquadBlock {
	silence := func() []byte { return avutil.Bytes(make([]int64, size/4+1))[:2*size] } // The samples are aligned.
	return biquadBlock{silence(), silence()}
}

// add filters the last block and a new block. After this, the first half of the output is complete. The second half
// is complete only if no other block follows.
//
// Parameters:
//   - s: the filter.
//   - samples: the new block. It can be too short.
//   - state: the state at the start of the last block.
//   - disabled: copy the samples.
func (b *biquadBlock) add(s biquadSection, samples []byte, state *biquadState, disabled bool) {
	half := len(b.input) / 2
	clear(b.input[half+copy(b.input[half:], samples):])
	s.filter(b.output[:half], b.input[:half], state, disabled)
	ahead := *state
	s.filter(b.output[half:], b.input[half:], &ahead, disabled)
	s.reverse(b.output)
	s.filter(b.output, b.output, new(biquadState), disabled)
	s.reverse(b.output)
	copy(b.input, b.input[half:])
}
