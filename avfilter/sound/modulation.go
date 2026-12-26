// filters that change sound with a slow wave
// Copyright (c) 2015 Kyle Swanson <k@ylo.ph>
// Copyright (c) 2013 Paul B Mahol
// Copyright (c) 2006 Rob Sykes <robs@users.sourceforge.net>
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

// Ported to Go from libavfilter/af_tremolo.c, libavfilter/af_vibrato.c, libavfilter/af_flanger.c and libavfilter/af_aphaser.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(
		effectKind{
			name: "tremolo", description: "Apply tremolo effect.", options: []string{"f", "d"}, timeline: avfilter.GenericTimeline,
			formats: []avutil.SampleFormat{avutil.SampleDouble},
			make: func(o *avutil.Options) (processor, error) {
				return &tremolo{frequency: o.Float("f", 5, 0.1, 20000), depth: o.Float("d", 0.5, 0, 1)}, nil
			},
		},
		effectKind{
			name: "vibrato", description: "Apply vibrato effect.", options: []string{"f", "d"}, timeline: avfilter.GenericTimeline,
			formats: []avutil.SampleFormat{avutil.SampleDoublePlanar},
			make: func(o *avutil.Options) (processor, error) {
				return &vibrato{frequency: o.Float("f", 5, 0.1, 20000), depth: o.Float("d", 0.5, 0, 1)}, nil
			},
		},
		effectKind{
			name: "flanger", description: "Apply a flanging effect to the audio.",
			options: []string{"delay", "depth", "regen", "width", "speed", "shape", "phase", "interp"},
			formats: []avutil.SampleFormat{avutil.SampleDoublePlanar}, make: newFlanger,
		},
		effectKind{
			name: "aphaser", description: "Add a phasing effect to the audio.",
			options: []string{"in_gain", "out_gain", "delay", "decay", "speed", "type"},
			formats: []avutil.SampleFormat{
				avutil.SampleDouble, avutil.SampleDoublePlanar, avutil.SampleFloat, avutil.SampleFloatPlanar,
				avutil.SampleS32, avutil.SampleS32Planar, avutil.SampleS16, avutil.SampleS16Planar,
			},
			make: func(o *avutil.Options) (processor, error) {
				return &phaser{
					inGain: o.Float("in_gain", 0.4, 0, 1), outGain: o.Float("out_gain", 0.74, 0, 1e9), delay: o.Float("delay", 3, 0, 5),
					decay: o.Float("decay", 0.4, 0, 0.99), speed: o.Float("speed", 0.5, 0.1, 2),
					shape: avutil.Choice(o, "type", waveTriangle, waveShapeNames),
				}, nil
			},
			wrap: func(e *effect) avfilter.Filter {
				p := e.processor.(*phaser)
				if p.inGain > 1-float64(p.decay*p.decay) {
					e.context.Log("in_gain may cause clipping")
				}
				if p.inGain/(1-p.decay) > 1/p.outGain {
					e.context.Log("out_gain may cause clipping")
				}
				return e
			},
		},
	)
}

// tremolo changes the volume periodically.
type tremolo struct {
	frequency, depth float64
	table            []float64 // The factors for one period.
	next             int
}

// configure implements [processor].
func (t *tremolo) configure(in *avfilter.Link) error {
	rate := float64(in.SampleRate)
	t.table = make([]float64, int(math.RoundToEven(rate/t.frequency+0.5)))
	offset := 1 - float64(t.depth/2)
	for i := range t.table {
		turn := math.Mod(t.frequency*float64(i)/rate+0.25, 1)
		t.table[i] = float64(libm.Sin(2*math.Pi*turn)*(1-math.Abs(offset))) + offset
	}
	return nil
}

// process implements [processor].
func (t *tremolo) process(frame *avutil.Frame, _ bool) {
	channels := frame.Layout.Channels
	for samples := avutil.View[float64](frame.Data[0]); len(samples) >= channels; samples = samples[channels:] {
		gain(samples[:channels], t.table[t.next])
		t.next = wrap(t.next+1, len(t.table))
	}
}

// vibrato changes the pitch periodically. It changes the delay of the sound.
type vibrato struct {
	frequency, depth float64
	delays           []position  // The delays for one period. A large value is a short delay.
	rings            [][]float64 // The last samples of each channel.
	next, oldest     int         // The positions in the delays and in the rings.
}

// configure implements [processor].
func (v *vibrato) configure(in *avfilter.Link) error {
	rate := float64(in.SampleRate)
	size := int(math.RoundToEven(float64(rate*0.005) + 0.5))
	table := waveTable(waveSine, int(math.RoundToEven(rate/v.frequency+0.5)), 0, float64(size-1), 3*float64(math.Pi/2))
	v.delays, v.rings = splitTable(table, v.depth), makeRings(in.Layout.Channels, size)
	return nil
}

// makeRings returns a slice for each channel.
//
// Parameters:
//   - channels: the number of channels.
//   - size: the number of samples in each slice.
func makeRings(channels, size int) [][]float64 {
	rings := make([][]float64, channels)
	for c := range rings {
		rings[c] = make([]float64, size)
	}
	return rings
}

// process implements [processor].
func (v *vibrato) process(frame *avutil.Frame, _ bool) {
	next, oldest := v.next, v.oldest
	eachChannel(frame, func(c int, samples []float64, _ int) {
		next, oldest = v.next, v.oldest
		ring := v.rings[c]
		for i, sample := range samples {
			delay := v.delays[next]
			at := wrap(oldest+delay.whole, len(ring))
			first, second := ring[at], ring[wrap(at+1, len(ring))]
			samples[i] = first + float64(delay.part*(second-first))
			ring[oldest] = sample
			next, oldest = wrap(next+1, len(v.delays)), wrap(oldest+1, len(ring))
		}
	})
	v.next, v.oldest = next, oldest
}

// flanger adds a copy of the sound with a short delay that changes.
type flanger struct {
	shortest, depth   float64 // The delay, and the largest quantity that the wave adds to it, in seconds.
	feedback          float64 // The part of the delayed sound that goes into the delay again.
	inGain, delayGain float64
	speed, phase      float64 // The frequency of the wave, and the difference between two channels as a part of a period.
	shape             waveShape
	quadratic         bool // Use three samples for a position between samples. The alternative is two samples.

	delays       []position // The delays for one period.
	rings        [][]float64
	last         []float64 // The last delayed sample of each channel.
	next, newest int       // The positions in the delays and in the rings.
}

// newFlanger makes the filter flanger.
//
// Parameters:
//   - o: the options.
func newFlanger(o *avutil.Options) (processor, error) {
	f := &flanger{
		shortest: o.Float("delay", 0, 0, 30) / 1000, depth: o.Float("depth", 2, 0, 10) / 1000,
		feedback: o.Float("regen", 0, -95, 95) / 100, delayGain: o.Float("width", 71, 0, 100) / 100,
		speed: o.Float("speed", 0.5, 0.1, 10), phase: o.Float("phase", 25, 0, 100) / 100,
		shape:     avutil.Choice(o, "shape", waveSine, waveShapeNames),
		quadratic: avutil.Choice(o, "interp", 0, map[string]int{"linear": 0, "quadratic": 1}) == 1,
	}
	f.inGain = 1 / (1 + f.delayGain)
	f.delayGain = f.delayGain / (1 + f.delayGain) * (1 - math.Abs(f.feedback))
	return f, nil
}

// configure implements [processor].
func (f *flanger) configure(in *avfilter.Link) error {
	rate, channels := float64(in.SampleRate), in.Layout.Channels
	size := int(float64((f.shortest+f.depth)*rate) + 2.5)
	table := waveTable(f.shape, int(rate/f.speed), math.RoundToEven(f.shortest*rate), float64(size)-2, 3*float64(math.Pi/2))
	for i, v := range table {
		table[i] = float64(float32(v))
	}
	f.delays, f.rings, f.last = splitTable(table, 1), makeRings(channels, size), make([]float64, channels)
	return nil
}

// process implements [processor].
func (f *flanger) process(frame *avutil.Frame, _ bool) {
	next, newest := f.next, f.newest
	eachChannel(frame, func(c int, samples []float64, _ int) {
		next, newest = f.next, f.newest
		ring, last := f.rings[c], f.last[c]
		size, shift := len(ring), int(float64(float64(c*len(f.delays))*f.phase)+0.5)
		for i, sample := range samples {
			newest = wrap(newest+size-1, size)
			ring[newest] = sample + float64(last*f.feedback)
			delay := f.delays[(next+shift)%len(f.delays)]
			at := (newest + delay.whole) % size
			first, second := ring[at], ring[wrap(at+1, size)]
			if !f.quadratic {
				last = first + float64((second-first)*delay.part)
			} else {
				second, third := second-first, ring[(at+2)%size]-first
				a := float64(third*0.5) - second
				b := float64(second*2) - float64(third*0.5)
				last = first + float64((float64(a*delay.part)+b)*delay.part)
			}
			samples[i] = float64(sample*f.inGain) + float64(last*f.delayGain)
			next = wrap(next+1, len(f.delays))
		}
		f.last[c] = last
	})
	f.next, f.newest = next, newest
}

// phaser adds a copy of its own output with a short delay that changes.
type phaser struct {
	inGain, outGain    float64
	delay, decay       float64 // The longest delay in milliseconds, and the volume of the copy.
	speed              float64
	shape              waveShape
	delays             []int // The delays for one period.
	rings              [][]float64
	nextDelay, current int // The positions in the delays and in the rings.
}

// configure implements [processor].
func (p *phaser) configure(in *avfilter.Link) error {
	rate := float64(in.SampleRate)
	size := int(float64(p.delay*0.001*rate) + 0.5)
	if size <= 0 {
		return errors.New("the delay is too small")
	}
	p.rings = makeRings(in.Layout.Channels, size)
	p.delays = roundTable(waveTable(p.shape, int(rate/p.speed+0.5), 1, float64(size), math.Pi/2))
	return nil
}

// process implements [processor].
func (p *phaser) process(frame *avutil.Frame, _ bool) {
	switch frame.SampleFormat.Packed() {
	case avutil.SampleS16:
		addPhases[int16](p, frame, math.MinInt16, math.MaxInt16)
	case avutil.SampleS32:
		addPhases[int32](p, frame, math.MinInt32, math.MaxInt32)
	case avutil.SampleFloat:
		addPhases[float32](p, frame, math.Inf(-1), math.Inf(1))
	case avutil.SampleDouble:
		addPhases[float64](p, frame, math.Inf(-1), math.Inf(1))
	}
}

// addPhases changes the samples of a frame.
//
// Parameters:
//   - p: the filter.
//   - frame: the frame.
//   - low, high: the limits of a sample.
func addPhases[T int16 | int32 | float32 | float64](p *phaser, frame *avutil.Frame, low, high float64) {
	next, current := p.nextDelay, p.current
	eachChannel(frame, func(c int, samples []T, step int) {
		next, current = p.nextDelay, p.current
		ring := p.rings[c]
		for i := 0; i < len(samples); i += step {
			v := float64(float64(samples[i])*p.inGain) + float64(ring[wrap(current+p.delays[next], len(ring))]*p.decay)
			next, current = wrap(next+1, len(p.delays)), wrap(current+1, len(ring))
			ring[current] = v
			samples[i] = T(min(max(v*p.outGain, low), high))
		}
	})
	p.nextDelay, p.current = next, current
}
