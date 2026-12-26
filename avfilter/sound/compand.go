// Compressor and expander with a free curve
// Copyright (c) 1999 Chris Bagwell
// Copyright (c) 1999 Nick Bailey
// Copyright (c) 2007 Rob Sykes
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

// Ported to Go from libavfilter/af_compand.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "compand", Description: "Compress or expand audio dynamic range.",
		Options: []string{"attacks", "decays", "points", "soft-knee", "gain", "volume", "delay"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newCompand,
	})
}

// curveSegment is a part of the transfer function: y + t*(a*t + b), where t is the distance from x.
type curveSegment struct{ x, y, a, b float64 }

// envelope follows the volume of a channel.
type envelope struct{ attack, decay, volume float64 }

// newEnvelope makes an envelope.
//
// Parameters:
//   - attack, decay: the times in seconds.
//   - volume: the volume before the first sample.
//   - rate: the sample rate.
func newEnvelope(attack, decay, volume, rate float64) envelope {
	speed := func(time float64) float64 {
		if time > 1/rate {
			return 1 - libm.Exp(-1/float64(rate*time))
		}
		return 1
	}
	return envelope{speed(attack), speed(decay), volume}
}

// update moves the volume in the direction of the volume of a sample.
//
// Parameters:
//   - sample: the sample.
func (e *envelope) update(sample float64) {
	delta := math.Abs(sample) - e.volume
	if delta > 0 {
		e.volume += float64(delta * e.attack)
	} else {
		e.volume += float64(delta * e.decay)
	}
}

// compand changes the volume with a function that the user draws as points.
type compand struct {
	context         *avfilter.Context
	attacks, decays []float64 // The times in seconds.
	points          [][2]float64
	knee, gain      float64 // In decibels.
	initial, delay  float64

	curve                  *transferCurve
	channels               []envelope
	past                   [][]float64 // The last samples of each channel, if there is a delay.
	position, count, limit int         // The position of the oldest sample, the number of samples, and its limit.
	next                   int64
}

// newCompand makes the filter.
func newCompand(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	k := &compand{
		context: c, next: avutil.NoTimestamp,
		knee: o.Float("soft-knee", 0.01, 0.01, 900), gain: o.Float("gain", 0, -900, 900),
		initial: o.Float("volume", 0, -900, 0), delay: o.Float("delay", 0, 0, 20),
	}
	var errs [3]error
	k.attacks, errs[0] = parseFields(o.String("attacks", "0"), parseTime)
	k.decays, errs[1] = parseFields(o.String("decays", "0.8"), parseTime)
	k.points, errs[2] = parseFields(o.String("points", "-70/-70|-60/-20|1/0"), parsePoint)
	return k, errors.Join(errs[:]...)
}

// parseTime converts a time in seconds.
//
// Parameters:
//   - text: the text.
func parseTime(text string) (float64, error) {
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || !(v >= 0) {
		err = fmt.Errorf("%q is not a time", text)
	}
	return v, err
}

// parsePoint converts a point of a transfer function. There is the character "/" between the input and the output.
//
// Parameters:
//   - text: the text.
func parsePoint(text string) (p [2]float64, err error) {
	x, y, _ := strings.Cut(text, "/")
	if p[0], err = strconv.ParseFloat(x, 64); err == nil {
		p[1], err = strconv.ParseFloat(y, 64)
	}
	return p, err
}

// parseFields converts the parts of a text. There is a space or the character "|" between the parts.
//
// Parameters:
//   - text: the text.
//   - parse: converts one part.
func parseFields[T any](text string, parse func(string) (T, error)) (values []T, err error) {
	for part := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == ' ' || r == '|' }) {
		v, err := parse(part)
		if err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	if len(values) == 0 {
		return nil, errors.New("a list of numbers is empty")
	}
	return values, nil
}

// Negotiate implements [avfilter.Negotiator].
func (k *compand) Negotiate() error {
	k.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (k *compand) ConfigureOutput(out *avfilter.Link) error {
	k.channels = make([]envelope, out.Layout.Channels)
	attacks, decays := min(len(k.attacks), len(k.channels)), min(len(k.decays), len(k.channels))
	if attacks != decays {
		return fmt.Errorf("there are %d attacks and %d decays", attacks, decays)
	}
	rate := float64(out.SampleRate)
	for i := range k.channels {
		source := min(i, attacks-1) // The last times are for all remaining channels.
		k.channels[i] = newEnvelope(k.attacks[source], k.decays[source], libm.Exp10(k.initial/20), rate)
	}
	var err error
	if k.curve, err = newTransferCurve(k.points, k.knee, k.gain); err != nil {
		return err
	}
	if k.limit = int(k.delay * rate); k.limit > 0 {
		k.past = make([][]float64, len(k.channels))
		for i := range k.past {
			k.past[i] = make([]float64, k.limit)
		}
	}
	return nil
}

// transferCurve is the function that gives the new volume for each volume.
type transferCurve struct {
	segments            []curveSegment
	lowestIn, lowestOut float64 // Sounds below the first limit get the second volume.
}

// newTransferCurve calculates the function from its points.
//
// Parameters:
//   - points: the volume of the input and the volume of the output for each point, in decibels.
//   - knee: the size of the smooth corners in decibels.
//   - gain: a number to add to each volume of the output, in decibels.
func newTransferCurve(points [][2]float64, knee, gain float64) (*transferCurve, error) {
	// Each second segment is for a point. The segments between them are the smooth corners.
	segments := make([]curveSegment, (len(points)+4)*2)
	at := func(i int) *curveSegment { return &segments[2*i] }
	for i, p := range points {
		if i > 0 && points[i-1][0] > p[0] {
			return nil, errors.New("the input values of the points must increase")
		}
		at(i+1).x, at(i+1).y = p[0], p[1]-p[0]
	}
	count := len(points)
	if at(count).x != 0 {
		count++ // Add the point 0/0.
	}
	at(0).x, at(0).y = at(1).x-(knee+knee), at(1).y
	count++

	// Remove points that are on a line between their neighbors.
	for i := 2; i < count; i++ {
		before := float64((at(i-1).y - at(i-2).y) * (at(i).x - at(i-1).x))
		after := float64((at(i).y - at(i-1).y) * (at(i-1).x - at(i-2).x))
		if before != after {
			continue
		}
		count--
		i--
		for j := i; j < count; j++ {
			*at(j) = *at(j + 1)
		}
	}

	const scale = float64(math.Ln10) / 20
	for i := 0; i < len(segments); i += 2 {
		s := &segments[i]
		s.x, s.y = float64(s.x*scale), float64((s.y+gain)*scale)
	}
	radius := float64(knee*math.Ln10) / 20
	for i := 4; i < len(segments); i += 2 {
		roundCorner((*[5]curveSegment)(segments[i-4:]), radius)
	}
	// The part after the last point has a constant gain.
	segments[len(segments)-3].x, segments[len(segments)-3].y = 0, segments[len(segments)-2].y
	return &transferCurve{segments, libm.Exp(segments[1].x), libm.Exp(segments[1].y)}, nil
}

// roundCorner replaces the corner between two lines with a curve.
//
// Parameters:
//   - s: the start of the first line, the curve, the corner, the next curve and the end of the second line.
//   - radius: the size of the curve.
func roundCorner(s *[5]curveSegment, radius float64) {
	start, curve, corner, end := &s[0], &s[1], &s[2], &s[4]
	start.a, start.b = 0, (corner.y-start.y)/(corner.x-start.x)
	corner.a, corner.b = 0, (end.y-corner.y)/(end.x-corner.x)

	angle := libm.Atan2(corner.y-start.y, corner.x-start.x)
	r := min(radius, libm.Hypot(corner.x-start.x, corner.y-start.y))
	curve.x = corner.x - float64(r*libm.Cos(angle))
	curve.y = corner.y - float64(r*libm.Sin(angle))

	angle = libm.Atan2(end.y-corner.y, end.x-corner.x)
	r = min(radius, float64(libm.Hypot(end.x-corner.x, end.y-corner.y)/2))
	x := corner.x + float64(r*libm.Cos(angle))
	y := corner.y + float64(r*libm.Sin(angle))

	centerX, centerY := (curve.x+corner.x+x)/3, (curve.y+corner.y+y)/3
	corner.x, corner.y = x, y
	in1, out1 := centerX-curve.x, centerY-curve.y
	in2, out2 := corner.x-curve.x, corner.y-curve.y
	curve.a = (out2/in2 - out1/in1) / (in2 - in1)
	curve.b = out1/in1 - float64(curve.a*in1)
}

// factor returns the gain for a volume.
//
// Parameters:
//   - volume: the volume of the input.
func (c *transferCurve) factor(volume float64) float64 {
	if volume < c.lowestIn {
		return c.lowestOut
	}
	in := libm.FastLog(volume)
	i := 1
	for i < len(c.segments) && !(in <= c.segments[i].x) {
		i++
	}
	s := &c.segments[i-1]
	in -= s.x
	return libm.FastExp(s.y + float64(in*(float64(s.a*in)+s.b)))
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *compand) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if k.limit > 0 {
		return k.filterDelayed(frame)
	}
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	for c, plane := range frame.Data {
		e, samples := &k.channels[c], avutil.View[float64](plane)
		for i, x := range samples {
			e.update(x)
			samples[i] = float64(x * k.curve.factor(e.volume))
		}
	}
	return k.context.Outputs[0].Push(frame)
}

// filterDelayed changes the volume of older samples as a function of the volume of the new samples.
//
// Parameters:
//   - frame: the new samples.
func (k *compand) filterDelayed(frame *avutil.Frame) error {
	defer frame.Release()
	if k.next == avutil.NoTimestamp {
		if k.next = frame.PTS; k.next == avutil.NoTimestamp {
			k.next = 0
		}
	}
	fill := min(k.limit-k.count, frame.Samples) // The number of samples without an output.
	var result *avutil.Frame
	if fill < frame.Samples {
		result = k.newFrame(frame.Samples - fill)
		pts := result.PTS
		result.CopyProperties(frame)
		result.PTS = pts
	}
	position := k.position
	for c, plane := range frame.Data {
		e, past := &k.channels[c], k.past[c]
		var dst []float64
		if result != nil {
			dst = avutil.View[float64](result.Data[c])
		}
		position = k.position
		for i, x := range avutil.View[float64](plane) {
			e.update(x)
			if i >= fill {
				dst[i-fill] = float64(past[position] * k.curve.factor(e.volume))
			}
			past[position] = x
			if position++; position == k.limit {
				position = 0
			}
		}
	}
	k.position = position
	k.count += fill
	if result == nil {
		return nil
	}
	return k.context.Outputs[0].Push(result)
}

// newFrame makes an output frame and updates the time.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (k *compand) newFrame(samples int) *avutil.Frame {
	out := k.context.Outputs[0]
	frame := out.NewAudioFrame(samples)
	frame.PTS = k.next
	k.next += avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	return frame
}

// RequestFrame implements [avfilter.Requester]. After the end of the input, it sends the samples that remain.
func (k *compand) RequestFrame(out *avfilter.Link) error {
	err := k.context.Inputs[0].RequestFrame()
	if err != io.EOF || k.count == 0 {
		return err
	}
	frame := k.newFrame(min(maxSilence, k.count))
	for c, plane := range frame.Data {
		factor := k.curve.factor(k.channels[c].volume)
		for i, dst := 0, avutil.View[float64](plane); i < len(dst); i++ {
			dst[i] = float64(k.past[c][(k.position+i)%k.limit] * factor)
		}
	}
	k.count -= frame.Samples
	k.position = (k.position + frame.Samples) % k.limit
	return out.Push(frame)
}
