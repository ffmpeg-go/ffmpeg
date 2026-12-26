// filter that shows the phase between two channels of sound
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/avf_aphasemeter.c in FFmpeg 9.1.

package visual

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "aphasemeter", Description: "Convert input audio to phase meter video output.",
		Options: []string{"rate", "size", "rc", "gc", "bc", "mpc", "video", "phasing", "tolerance", "angle", "duration"},
		Aliases: map[string]string{"r": "rate", "s": "size", "t": "tolerance", "a": "angle", "d": "duration"},
		Inputs:  avfilter.AudioPads, New: newPhaseMeter,
	})
}

// phaseMeter measures the phase between the channels of stereo sound. It sends the sound and pictures of the phase. The
// top of a picture shows the present phase, and the older values move down.
type phaseMeter struct {
	pictureOutput
	pictures bool
	contrast [3]int
	middle   *[4]uint8 // The color for the mean phase. If it is nil, the pictures do not show it.
	lastPTS  int64     // The time of the last picture in the time base of the output.
	hits     []int     // The number of samples for each column.

	detect            bool
	shortest          int64   // The shortest duration to report, in microseconds and then in samples.
	inPhase, outPhase float32 // The limits of the phase.
	mono, opposite    phaseEvent
	end               int64 // The time after the last sample.
}

// newPhaseMeter makes the filter aphasemeter.
func newPhaseMeter(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size := avfilter.OptionSize(o, "size", [2]int{800, 400})
	p := &phaseMeter{
		pictureOutput: pictureOutput{
			context: c, width: size[0], height: size[1],
			rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
		},
		pictures: o.Bool("video", true), lastPTS: avutil.NoTimestamp, hits: make([]int, size[0]),
		contrast: [3]int{o.Int("rc", 2, 0, 255), o.Int("gc", 7, 0, 255), o.Int("bc", 1, 0, 255)},
		detect:   o.Bool("phasing", false), shortest: o.Duration("duration", 2e6),
		inPhase:  1 - float32(o.Float("tolerance", 0, 0, 1)),
		outPhase: libm.Cos32(float32(o.Float("angle", 170, 90, 180)) / 180 * math.Pi),
		mono:     phaseEvent{name: "mono"}, opposite: phaseEvent{name: "out_phase"},
	}
	if text := o.String("mpc", "none"); text != "none" {
		color, err := avutil.ParseColor(text)
		if err != nil {
			return nil, err
		}
		p.middle = &color
	}
	pads := []avfilter.Pad{{Name: "out0", Type: avutil.MediaAudio}}
	if p.pictures {
		pads = append(pads, avfilter.Pad{Name: "out1", Type: avutil.MediaVideo})
	}
	c.SetOutputs(pads)
	return p, nil
}

// Negotiate implements [avfilter.Negotiator].
func (p *phaseMeter) Negotiate() error {
	sound := avfilter.AnyAudio()
	sound.SampleFormats, sound.Layouts = avfilter.NewList(avutil.SampleFloat), avfilter.NewList(avutil.Stereo)
	p.context.Inputs[0].To, p.context.Outputs[0].From = sound, sound
	if p.pictures {
		p.offer()
	}
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *phaseMeter) ConfigureInput(in *avfilter.Link) error {
	p.shortest = avutil.Rescale(p.shortest, int64(in.SampleRate), 1e6, avutil.RoundNearest)
	if p.pictures {
		in.MinSamples = samplesOf(in, p.rate)
		in.MaxSamples = in.MinSamples
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *phaseMeter) ConfigureOutput(out *avfilter.Link) error {
	if out.Type == avutil.MediaVideo {
		p.describe(out)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *phaseMeter) FilterFrame(in *avfilter.Link, sound *avutil.Frame) error {
	phase := p.measure(avutil.View[float32](sound.Data[0])[:sound.Samples*2])
	sound.Metadata.Set("lavfi.aphasemeter.phase", strconv.FormatFloat(float64(phase), 'f', 6, 64))
	if p.detect {
		p.end = sound.PTS + avutil.RescaleTime(int64(sound.Samples), avutil.Rational{Num: 1, Den: sound.SampleRate}, in.TimeBase)
		p.report(&p.mono, sound, p.inPhase-phase < epsilon)
		p.report(&p.opposite, sound, p.outPhase-phase > epsilon)
	}
	if p.pictures {
		if err := p.show(sound.PTS, phase); err != nil {
			sound.Release()
			return err
		}
	}
	return p.context.Outputs[0].Push(sound)
}

// epsilon is the smallest difference between 1 and the next number of the type float32.
const epsilon = 0x1p-23

// column returns the column for a phase.
//
// Parameters:
//   - phase: the phase from -1 to 1.
func (p *phaseMeter) column(phase float32) int { return int((phase + 1) / 2 * (float32(p.width) - 1)) }

// measure returns the mean phase of the samples and counts the samples for each column.
//
// Parameters:
//   - samples: the samples of the two channels.
func (p *phaseMeter) measure(samples []float32) float32 {
	clear(p.hits)
	sum := float32(0)
	for i := 0; i+1 < len(samples); i += 2 {
		left, right := samples[i], samples[i+1]
		phase := left * right / (float32(left*left) + float32(right*right)) * 2
		if phase != phase {
			phase = 1
		}
		p.hits[p.column(phase)]++
		sum += phase
	}
	return sum / float32(len(samples)/2)
}

// show sends a picture with the counted samples.
//
// Parameters:
//   - pts: the time of the sound.
//   - phase: the mean phase.
func (p *phaseMeter) show(pts int64, phase float32) error {
	const present = 10 // The number of rows for the present phase.
	picture, err := p.newPicture(pts)
	if err != nil {
		return err
	}
	top := row(picture, 0)
	for x, hits := range p.hits {
		if hits == 0 {
			continue
		}
		pixel := top[x*4:][:4]
		for i, contrast := range p.contrast {
			pixel[i] = uint8(min(hits*contrast, 255))
		}
		pixel[3] = 255
	}
	if p.middle != nil {
		copy(top[p.column(phase)*4:], p.middle[:])
	}
	for y := 1; y < picture.Height; y++ {
		if y < present {
			copy(row(picture, y), top)
		} else if p.canvas != nil {
			copy(row(picture, y), row(p.canvas, y-1))
		}
	}
	if p.canvas != nil {
		p.canvas.Release()
	}
	p.canvas = picture
	time := avutil.RescaleTime(pts, p.context.Inputs[0].TimeBase, p.output().TimeBase)
	if time == p.lastPTS || p.output().Closed() {
		return nil
	}
	p.lastPTS = time
	return p.send(picture.Share())
}

// phaseEvent is a time in which the phase has a special value.
type phaseEvent struct {
	name     string
	active   bool
	reported bool // The filter reported the start.
	start    int64
}

// report updates an event and writes its start and its end in the metadata and in the log.
//
// Parameters:
//   - e: the event.
//   - sound: the present frame, or nil at the end.
//   - active: the present sound is a part of the event.
func (p *phaseMeter) report(e *phaseEvent, sound *avutil.Frame, active bool) {
	base := p.context.Inputs[0].TimeBase
	set := func(key, value string) {
		if sound != nil {
			sound.Metadata.Set("lavfi.aphasemeter."+e.name+key, value)
		}
	}
	if active {
		if !e.active {
			*e = phaseEvent{name: e.name, active: true, start: sound.PTS}
		}
		if !e.reported && p.end-e.start >= p.shortest {
			start := avfilter.TimeText(e.start, base)
			set("_start", start)
			p.context.Log("%s_start: %s", e.name, start)
			e.reported = true
		}
		return
	}
	if !e.active {
		return
	}
	e.active = false
	end := p.end
	if sound != nil {
		end = sound.PTS
	}
	if end-e.start >= p.shortest {
		stop, duration := avfilter.TimeText(end, base), avfilter.TimeText(end-e.start, base)
		set("_end", stop)
		set("_duration", duration)
		p.context.Log("%s_end: %s | %s_duration: %s", e.name, stop, e.name, duration)
	}
}

// Close implements [avfilter.Closer]. It reports the events that did not end.
func (p *phaseMeter) Close() {
	if p.detect {
		p.report(&p.mono, nil, false)
		p.report(&p.opposite, nil, false)
	}
	p.pictureOutput.Close()
}
