// The filters asubboost and virtualbass, which make low frequencies louder.
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/af_asubboost.c and libavfilter/af_virtualbass.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "asubboost", description: "Boost subwoofer frequencies.",
		commands: avfilter.Except("delay"),
		options:  []string{"dry", "wet", "boost", "decay", "feedback", "cutoff", "slope", "delay", "channels"},
		timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDoublePlanar},
		make: func(o *avutil.Options) (processor, error) {
			return &bassBooster{
				dry: o.Float("dry", 1, 0, 1), wet: o.Float("wet", 1, 0, 1), most: o.Float("boost", 2, 1, 12),
				decay: o.Float("decay", 0, 0, 1), feedback: o.Float("feedback", 0.9, 0, 1), frequency: o.Float("cutoff", 100, 50, 900),
				slope: o.Float("slope", 0.5, 0.0001, 1), delay: o.Float("delay", 20, 1, 100), names: o.String("channels", "all"),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "virtualbass", Description: "Audio Virtual Bass.", Options: []string{"cutoff", "strength"},
		Commands: avfilter.Only("strength"),
		Inputs:   avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &virtualBass{
				upmixer:   upmixer{context: c, layout: "2.1", formats: realFormats[1:]},
				frequency: o.Float("cutoff", 250, 100, 500), strength: o.Float("strength", 3, 0.5, 3),
			}, nil
		},
	})
}

// bassBooster adds the low frequencies of the last samples to the sound.
type bassBooster struct {
	dry, wet, most, decay, feedback, frequency, slope, delay float64
	names                                                    string
	a, b                                                     [3]float64
	channels                                                 []boosterChannel
	buffer                                                   []float64
}

// boosterChannel is the state of a channel.
type boosterChannel struct {
	selected bool
	low      [4]float64 // The state of the lowpass filter.
	ring     []float64  // The last low frequencies.
	position int
	boost    float64 // The factor for the low frequencies. It changes slowly.
}

// configure implements [processor].
func (b *bassBooster) configure(in *avfilter.Link) error {
	w := 2 * math.Pi * b.frequency / float64(in.SampleRate)
	c := crossoverLowPass(libm.Sin(w)/2*math.Sqrt(float64(2*(1/b.slope-1))+2), libm.Cos(w))
	for i := range 3 {
		b.a[i], b.b[i] = c.a[i]/c.a[0], c.b[i]/c.a[0]
	}
	selected, err := selectChannels(b.names, in.Layout)
	if err != nil {
		return err
	}
	size := max(int(float64(float64(in.SampleRate)*b.delay)/1000), 1)
	for _, s := range selected {
		b.channels = append(b.channels, boosterChannel{selected: s, ring: make([]float64, size)})
	}
	return nil
}

// inherit implements [heir].
func (b *bassBooster) inherit(previous any) {
	for i, old := range previous.(*bassBooster).channels {
		old.selected = b.channels[i].selected
		b.channels[i] = old
	}
}

// process implements [processor].
func (b *bassBooster) process(frame *avutil.Frame, disabled bool) {
	mix, wet, dry := 1., b.wet, b.dry
	if disabled {
		mix, wet, dry = 0, 1, 1
	}
	eachChannel(frame, func(channel int, samples []float64, _ int) {
		c := &b.channels[channel]
		if !c.selected {
			return
		}
		const slow = 0.00001
		b.buffer = append(b.buffer[:0], samples...)
		transposedForm2(b.a, b.b, &c.low, b.buffer, b.buffer)
		for i, x := range samples {
			c.ring[c.position] = float64(c.ring[c.position]*b.decay) + float64(b.buffer[i]*b.feedback)
			sum := c.ring[c.position]
			boost := limited((1-math.Abs(x*dry))/math.Abs(sum), 0, b.most)
			if boost > c.boost {
				boost = float64(c.boost*(1-slow)) + float64(slow*boost)
			} else {
				boost = float64(c.boost*slow) + float64((1-slow)*boost)
			}
			c.boost = limited(boost, 0, b.most)
			samples[i] = float64((float64(x*dry) + float64(float64(c.boost*sum)*mix)) * wet)
			c.position = wrap(c.position+1, len(c.ring))
		}
	})
}

// upmixer is the part of a filter that adds a channel to stereo sound.
type upmixer struct {
	context *avfilter.Context
	layout  string // The layout of the output.
	formats []avutil.SampleFormat
}

// Negotiate implements [avfilter.Negotiator].
func (u *upmixer) Negotiate() error {
	layout, err := avutil.ParseLayout(u.layout)
	in, out := u.context.Inputs[0], u.context.Outputs[0]
	in.To.Layouts, out.From.Layouts = avfilter.NewList(avutil.Stereo), avfilter.NewList(layout)
	u.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(u.formats...)})
	return err
}

// add sends a frame with the two channels of the input and a third channel. It releases the input.
//
// Parameters:
//   - frame: the input.
//   - fill: receives the planes of the output. It must write the third one. The first two are copies of the input.
func (u *upmixer) add(frame *avutil.Frame, fill func(planes [][]byte)) error {
	defer frame.Release()
	out := u.context.Outputs[0].NewAudioFrame(frame.Samples)
	out.CopyProperties(frame)
	for i, plane := range frame.Data {
		copy(out.Data[i], plane)
	}
	fill(out.Data)
	return u.context.Outputs[0].Push(out)
}

// virtualBass makes a channel with harmonics of the low frequencies. Thus small loudspeakers seem to have more bass.
type virtualBass struct {
	upmixer
	frequency, strength float64
	a                   [3]float64
	state               [4]float64
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (v *virtualBass) ConfigureInput(in *avfilter.Link) error {
	g := libm.Tan(float64(math.Pi*v.frequency) / float64(in.SampleRate))
	v.a[0] = 1 / (1 + float64(g*(g+1/0.707)))
	v.a[1] = float64(g * v.a[0])
	v.a[2] = float64(g * v.a[1])
	return nil
}

// Succeed implements [avfilter.Successor].
func (v *virtualBass) Succeed(previous avfilter.Filter) {
	v.state = previous.(*virtualBass).state
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *virtualBass) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return v.add(frame, func(planes [][]byte) {
		left, right, low := avutil.View[float64](planes[0]), avutil.View[float64](planes[1]), avutil.View[float64](planes[2])
		for i := range low {
			low[i] = (left[i] + right[i]) * 0.5
		}
		zeroDelayForm(v.a, [3]float64{0, 0, 1}, &v.state, low, low)
		for i, x := range low {
			x *= 0.9
			y := float64(2.5*libm.FastAtan(x)) + float64(2.5*math.Sqrt(1-float64(x*x))) - 2.5
			if y < 0 {
				y = libm.Sin(y)
			}
			low[i] = libm.Sin(float64(y * (math.Pi / v.strength)))
		}
	})
}
