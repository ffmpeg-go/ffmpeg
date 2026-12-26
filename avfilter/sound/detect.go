// Filters that measure the volume and find silence
// Copyright (c) 2012 Nicolas George
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavfilter/af_volumedetect.c;af_silencedetect.c in FFmpeg 9.1.

package sound

import (
	"math"
	"math/bits"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "volumedetect", Description: "Detect audio volume.",
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &volumeDetector{context: c}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "silencedetect", Description: "Detect silence.",
		Options: []string{"noise", "duration", "mono"},
		Aliases: map[string]string{"n": "noise", "d": "duration", "m": "mono"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true, New: newSilenceDetector,
	})
}

// quietest is the volume of silence with 16 bits, in decibels below the maximum.
const quietest = 91

// volumeDetector shows the mean and the maximum volume at the end of the sound.
type volumeDetector struct {
	context   *avfilter.Context
	histogram [1<<16 + 1]uint64 // The number of samples for each value. The value 0 is in the middle.
}

// Negotiate implements [avfilter.Negotiator].
func (d *volumeDetector) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleS16, avutil.SampleS16Planar)})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *volumeDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	for _, plane := range frame.Data {
		for _, x := range avutil.View[int16](plane) {
			d.histogram[int(x)+1<<15]++
		}
	}
	return d.context.Outputs[0].Push(frame)
}

// attenuation returns the number of decibels between the maximum power and a power.
//
// Parameters:
//   - power: the square of a sample.
func attenuation(power uint64) float64 {
	if power == 0 {
		return quietest
	}
	return -libm.Log10(float64(power)/(1<<30)) * 10
}

// Close implements [avfilter.Closer]. It shows the result.
func (d *volumeDetector) Close() {
	var count uint64
	for _, n := range d.histogram {
		count += n
	}
	d.context.Log("n_samples: %d", count)
	if count == 0 {
		return
	}
	// The shift prevents an overflow if there are very many samples.
	shift := max(0, bits.Len64(count>>33)-1)
	var shifted, power, loudest uint64
	var levels [quietest + 1]uint64
	for i, n := range d.histogram {
		value := i - 1<<15
		square := uint64(value * value)
		shifted += n >> shift
		power += square * (n >> shift)
		if n > 0 {
			loudest = max(loudest, square)
			levels[int(attenuation(square))] += n
		}
	}
	d.context.Log("mean_volume: %.1f dB", -attenuation((power+shifted/2)/shifted))
	d.context.Log("max_volume: %.1f dB", -attenuation(loudest))
	var sum uint64
	for i, n := range levels {
		if sum >= count/1000 {
			break
		}
		if sum+n == 0 {
			continue
		}
		d.context.Log("histogram_%ddb: %d", i, n)
		sum += n
	}
}

// silenceDetector shows the start and the end of each silence.
type silenceDetector struct {
	context  *avfilter.Context
	noise    float64
	duration int64 // The shortest silence, first in microseconds and then in samples.
	mono     bool

	runs  []silentRun // There is one for each channel, or one for all channels together.
	end   int64       // The time of the end of the last frame.
	check func(frame *avutil.Frame)
}

// silentRun follows the silence in one channel, or in all channels.
type silentRun struct {
	count int64 // The number of silent samples.
	start int64 // The start of the silence, or avutil.NoTimestamp.
}

// newSilenceDetector makes the filter.
func newSilenceDetector(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &silenceDetector{
		context: c, noise: o.Float("noise", 0.001, 0, math.MaxFloat64),
		duration: o.Duration("duration", 2_000_000), mono: o.Bool("mono", false),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (d *silenceDetector) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(
		avutil.SampleDouble, avutil.SampleDoublePlanar, avutil.SampleFloat, avutil.SampleFloatPlanar,
		avutil.SampleS32, avutil.SampleS32Planar, avutil.SampleS16, avutil.SampleS16Planar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *silenceDetector) ConfigureInput(in *avfilter.Link) error {
	d.duration = avutil.Rescale(d.duration, int64(in.SampleRate), 1_000_000, avutil.RoundNearest)
	d.runs = make([]silentRun, 1)
	if d.mono {
		d.runs = make([]silentRun, in.Layout.Channels)
	}
	for i := range d.runs {
		d.runs[i].start = avutil.NoTimestamp
	}
	switch in.SampleFormat.Packed() {
	case avutil.SampleDouble:
		d.check = func(frame *avutil.Frame) { findSilence(d, frame, d.noise) }
	case avutil.SampleFloat:
		d.check = func(frame *avutil.Frame) { findSilence(d, frame, float32(d.noise)) }
	case avutil.SampleS32:
		d.check = func(frame *avutil.Frame) { findSilence(d, frame, int32(min(d.noise, 1)*math.MaxInt32)) }
	default:
		d.check = func(frame *avutil.Frame) { findSilence(d, frame, int16(min(d.noise, 1)*math.MaxInt16)) }
	}
	return nil
}

// findSilence examines the samples of a frame.
//
// Parameters:
//   - d: the filter.
//   - frame: the frame.
//   - noise: a sample is silent if its absolute value is less than this limit.
func findSilence[T int16 | int32 | float32 | float64](d *silenceDetector, frame *avutil.Frame, noise T) {
	views, step := channelViews[T](frame)
	needed := d.duration
	if !d.mono {
		needed *= int64(len(views))
	}
	for i := range frame.Samples {
		for c, samples := range views {
			run := &d.runs[c%len(d.runs)]
			x := samples[i*step]
			switch silent := x < noise && x > -noise; {
			case !silent && run.count != 0:
				if run.count = 0; run.start != avutil.NoTimestamp {
					d.finish(run, c, frame.PTS+d.time(int64(i)), frame)
				}
			case silent && run.start == avutil.NoTimestamp:
				if run.count++; run.count >= needed {
					run.start = frame.PTS + d.time(int64(i)+1-d.duration)
					d.log(c, "silence_start: "+d.note(frame, c, "silence_start", run.start))
				}
			}
		}
	}
}

// channelViews returns the samples of each channel of a frame.
//
// The step is the distance between two samples of a channel.
//
// Parameters:
//   - frame: the frame.
func channelViews[T int16 | int32 | float32 | float64](frame *avutil.Frame) (views [][]T, step int) {
	planes, step := frame.SampleFormat.Planes(frame.Layout.Channels)
	views = make([][]T, frame.Layout.Channels)
	for c := range views {
		views[c] = avutil.View[T](frame.Data[c%planes])[c/planes:]
	}
	return views, step
}

// time converts a number of samples to the time base of the input.
//
// Parameters:
//   - samples: the number of samples.
func (d *silenceDetector) time(samples int64) int64 {
	in := d.context.Inputs[0]
	return avutil.RescaleTime(samples, avutil.Rational{Num: 1, Den: in.SampleRate}, in.TimeBase)
}

// finish stops a silence and shows a message.
//
// Parameters:
//   - run: the silence.
//   - channel: the channel.
//   - end: the time of the end.
//   - frame: the present frame, or nil after the last one.
func (d *silenceDetector) finish(run *silentRun, channel int, end int64, frame *avutil.Frame) {
	d.log(channel, "silence_end: "+d.note(frame, channel, "silence_end", end)+
		" | silence_duration: "+d.note(frame, channel, "silence_duration", end-run.start))
	run.start = avutil.NoTimestamp
}

// note puts a time in the metadata of a frame. It returns the text of the time.
//
// Parameters:
//   - frame: the frame, or nil.
//   - channel: the channel.
//   - key: the name of the time.
//   - pts: the time.
func (d *silenceDetector) note(frame *avutil.Frame, channel int, key string, pts int64) string {
	text := d.seconds(pts)
	if d.mono {
		key += "." + strconv.Itoa(channel+1)
	}
	if frame != nil {
		frame.Metadata.Set("lavfi."+key, text)
	}
	return text
}

// log shows a message.
//
// Parameters:
//   - channel: the channel.
//   - text: the text.
func (d *silenceDetector) log(channel int, text string) {
	if d.mono {
		text = "channel: " + strconv.Itoa(channel) + " | " + text
	}
	d.context.Log("%s", text)
}

// seconds returns the text for a time. It has a minimum of six digits after the first digit that is not zero.
//
// Parameters:
//   - pts: the time in the time base of the input.
func (d *silenceDetector) seconds(pts int64) string {
	base := d.context.Inputs[0].TimeBase
	value := float64(base.Num) / float64(base.Den) * float64(pts)
	digits := 6
	if size := math.Abs(value); size > 0 && size < 1 {
		digits = 5 - int(math.Floor(libm.Log10(size)))
	}
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(value, 'f', digits, 64), "0"), ".")
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *silenceDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	d.end = frame.PTS + d.time(int64(frame.Samples))
	d.check(frame)
	return d.context.Outputs[0].Push(frame)
}

// Close implements [avfilter.Closer]. It shows a silence that continues until the end.
func (d *silenceDetector) Close() {
	for c := range d.runs {
		if run := &d.runs[c]; run.start != avutil.NoTimestamp {
			d.finish(run, c, d.end, nil)
		}
	}
}
