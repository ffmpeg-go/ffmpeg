// The source avsynctest, which shows if the sound and the picture agree
// Copyright (c) 2017-2022 Paul B Mahol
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

// Ported to Go from libavfilter/src_avsynctest.c in FFmpeg 9.1.

package source

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "avsynctest", Description: "Generate an Audio Video Sync Test.",
		Options: []string{"size", "framerate", "samplerate", "amplitude", "period", "delay", "cycle", "duration", "fg", "bg", "ag"},
		Aliases: map[string]string{
			"s": "size", "fr": "framerate", "sr": "samplerate", "a": "amplitude", "p": "period", "dl": "delay", "c": "cycle", "d": "duration",
		},
		Outputs: []avfilter.Pad{{Name: "audio", Type: avutil.MediaAudio}, {Name: "video", Type: avutil.MediaVideo}},
		New:     newSyncTest,
	})
}

// syncTest is the source avsynctest. It makes a beep and a flash at the same time, and a mark that moves to the center.
type syncTest struct {
	context           *avfilter.Context
	size              [2]int
	rate              avutil.Rational
	sampleRate        int
	amplitude         float32
	period            int // The number of seconds between two beeps.
	delay             int // The number of frames that the picture is before the sound.
	cycle             bool
	duration          int64           // In samples, or zero for no end.
	rgba              [3][4]uint8     // The colors of the foreground, the background and the other texts.
	samples, frames   int64           // The number of samples and frames until now.
	beep, beepSamples int             // The number of samples of the present beep, and the number of samples of each beep.
	flash             int             // The number of seconds from the last flash.
	direction         int             // The change of the delay after each flash.
	limit             avutil.Rational // The largest delay, which is half a second.
	lastPosition      int64           // The position of the mark in the last frame.
	drawer            *draw.Drawer
	colors            [3]draw.Color
}

// newSyncTest makes the source.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSyncTest(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &syncTest{
		context: c, size: avfilter.OptionSize(o, "size", [2]int{1280, 720}),
		rate:       avutil.Option(o, "framerate", avutil.Rational{Num: 30, Den: 1}, avutil.ParseFrameRate),
		sampleRate: o.Int("samplerate", 44100, 8000, 384000), amplitude: float32(o.Float("amplitude", 0.7, 0, 1)),
		period: o.Int("period", 3, 1, 99), delay: o.Int("delay", 0, -30, 30), cycle: o.Bool("cycle", false),
		direction: 1, lastPosition: math.MinInt64,
	}
	s.duration = avutil.Rescale(o.Duration("duration", 0), int64(s.sampleRate), 1e6, avutil.RoundNearest)
	for i, name := range []string{"fg", "bg", "ag"} {
		s.rgba[i] = avutil.Option(o, name, [3][4]uint8{{255, 255, 255, 255}, {3: 255}, {128, 128, 128, 255}}[i], avutil.ParseColor)
	}
	if s.rate.Num <= 0 || s.rate.Den <= 0 {
		return nil, fmt.Errorf("the frame rate %s is not positive", s.rate)
	}
	return s, nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *syncTest) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(avutil.SampleS32), Rates: avfilter.NewList(s.sampleRate), Layouts: avfilter.NewList(avutil.DefaultLayout(1)),
		PixelFormats: avfilter.AnyPixelFormat(draw.Supported),
	})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *syncTest) ConfigureOutput(out *avfilter.Link) (err error) {
	if out.Type == avutil.MediaAudio {
		out.TimeBase = avutil.Rational{Num: 1, Den: s.sampleRate}
		s.beepSamples = int(s.perFrame(avutil.RoundNearest))
		return nil
	}
	out.Width, out.Height, out.SampleAspect = s.size[0], s.size[1], avutil.Rational{Num: 1, Den: 1}
	out.FrameRate, out.TimeBase = s.rate, s.rate.Inverse()
	s.limit = s.rate.Mul(avutil.Rational{Num: 1, Den: 2})
	if s.drawer, err = draw.New(out.PixelFormat, out.Color); err != nil {
		return err
	}
	for i, color := range s.rgba {
		s.colors[i] = s.drawer.Color(color)
	}
	return nil
}

// perFrame returns the number of samples for each frame.
//
// Parameters:
//   - rounding: the rounding.
func (s *syncTest) perFrame(rounding avutil.Rounding) int64 {
	return avutil.Rescale(int64(s.sampleRate), int64(s.rate.Den), int64(s.rate.Num), rounding)
}

// Activate implements [avfilter.Activator].
func (s *syncTest) Activate() error {
	sound, picture := s.context.Outputs[0], s.context.Outputs[1]
	if !sound.Wanted() && !picture.Wanted() {
		return avfilter.ErrNotReady
	}
	if s.duration > 0 && s.samples >= s.duration {
		sound.Finish(io.EOF, s.samples)
		picture.Finish(io.EOF, s.frames)
		return nil
	}
	if late := avutil.RescaleTime(s.frames, s.rate.Inverse(), sound.TimeBase) - s.samples; late >= 0 {
		rounding := avutil.RoundDown
		if late > 0 {
			rounding = avutil.RoundUp
		}
		if err := s.pushSound(sound, int(s.perFrame(rounding))); err != nil {
			return err
		}
	}
	if avutil.RescaleTime(s.samples, sound.TimeBase, s.rate.Inverse()) < s.frames {
		return nil
	}
	return s.pushPicture(picture)
}

// pushSound makes an audio frame.
//
// Parameters:
//   - out: the output.
//   - count: the number of samples.
func (s *syncTest) pushSound(out *avfilter.Link, count int) error {
	const frequency = 800
	frame := out.NewAudioFrame(count)
	frame.PTS = s.samples
	amplitude := avutil.FromFloat(float64(s.amplitude), 32768)
	samples := avutil.View[int32](frame.Data[0])
	for i := range samples[:count] {
		if s.samples%int64(s.period*s.sampleRate) == 0 {
			s.beep = 1
		}
		samples[i] = 0
		if s.beep > 0 {
			phase := avutil.Rescale(frequency*fullTurn, s.samples, int64(s.sampleRate), avutil.RoundNearest)
			samples[i] = scaledSine(int32(phase), amplitude)
			s.beep++
		}
		if s.beep >= s.beepSamples {
			s.beep = 0
		}
		s.samples++
	}
	return out.Push(frame)
}

// fullTurn is the phase after one period of the function scaledSine.
const fullTurn = 1 << 16

// scaledSine returns the sine with 32 bits. A polynomial with integers calculates it.
//
// Parameters:
//   - phase: the phase.
//   - scale: the amplitude.
func scaledSine(phase int32, scale avutil.Rational) int32 {
	const (
		half = fullTurn / 2
		one  = 1 << 24
	)
	// The conversions of the factors to integers remove the fractions.
	pi := math.Pi
	a, b, c := int64(2*pi*one), int64((12/pi-1-pi)*(1<<7)*one), int64((2+pi-16/pi)*(3<<9)*one)
	x := int64(phase & (fullTurn - 1))
	if x >= 3*half/2 {
		x -= fullTurn
	} else if x > half/2 {
		x = half - x
	}
	squared := x * x
	sum := a + (b+squared*c>>32)*squared>>32
	return int32(avutil.Rescale((sum*x<<8+1<<31)>>17, int64(scale.Num), int64(scale.Den), avutil.RoundNearest))
}

// pushPicture makes a video frame.
//
// Parameters:
//   - out: the output.
func (s *syncTest) pushPicture(out *avfilter.Link) error {
	frame, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	width, height := out.Width, out.Height
	foreground, background := &s.colors[0], &s.colors[1]
	s.drawer.Fill(frame, background, 0, 0, width, height)
	s.drawTexts(frame)

	// The mark is in the center one time each second.
	time := s.frames + int64(s.delay)
	second := avutil.Rescale(time, int64(s.rate.Den), int64(s.rate.Num), avutil.RoundNearest)
	position := time - avutil.Rescale(second, int64(s.rate.Num), int64(s.rate.Den), avutil.RoundNearest)
	center := portion(width, 1, 2)
	step := int(avutil.Rescale(int64(width), int64(s.rate.Den), int64(s.rate.Num), avutil.RoundDown))
	left := func(position int) int { return min(max(center+step*position, 0), width-2) }
	x := left(int(position))
	s.drawer.Fill(frame, foreground, x, portion(height, 141, 200), min(portion(step, 2, 3), width-x), portion(height, 1, 25))

	if position == 0 && s.lastPosition != 0 {
		if s.flash >= s.period {
			s.drawer.Fill(frame, foreground, portion(width, 1, 3), portion(height, 1, 3), portion(width, 1, 3), portion(height, 1, 4))
			s.flash = 0
			s.moveDelay()
		}
		s.flash++
	}
	s.lastPosition = position

	// These lines show the positions of the mark.
	limit := int64(s.limit.Num)
	for i := avutil.Rescale(-limit, 1, int64(s.limit.Den), avutil.RoundNearest); i < avutil.Rescale(limit, 1, int64(s.limit.Den), avutil.RoundNearest); i++ {
		s.drawer.Fill(frame, foreground, left(int(i)), portion(height, 7, 10), 1, portion(height, 1, 20))
	}
	frame.PTS, frame.Duration = s.frames, 1
	s.frames++
	return out.Push(frame)
}

// moveDelay changes the delay after a flash. The delay goes up and down between its limits.
func (s *syncTest) moveDelay() {
	if !s.cycle {
		return
	}
	s.delay += s.direction
	delay := avutil.Rational{Num: s.delay, Den: 1}
	if delay.Compare(s.limit) >= 0 {
		s.direction = -1
	}
	if delay.Compare(avutil.Rational{Num: -s.limit.Num, Den: s.limit.Den}) <= 0 {
		s.direction = 1
	}
}

// drawTexts draws the parameters and the time.
//
// Parameters:
//   - frame: the picture.
func (s *syncTest) drawTexts(frame *avutil.Frame) {
	foreground, other := &s.colors[0], &s.colors[2]
	width, height := frame.Width, frame.Height
	for _, t := range []struct {
		color     *draw.Color
		tenth     int // The horizontal position.
		alignment int // The part of the text that is before the position, in units of 1/8 of the width.
		y         int
		text      string
	}{
		{foreground, 1, 0, portion(height, 1, 10), fmt.Sprintf("FRN: %d", s.frames)},
		{foreground, 1, 0, portion(height, 9, 10), "SEC: " + avfilter.TimeText(s.frames, s.rate.Inverse())},
		{foreground, 9, 8, portion(height, 9, 10), fmt.Sprintf("DLY: %d", s.delay)},
		{foreground, 9, 8, portion(height, 1, 10), fmt.Sprintf("FPS: %d/%d", s.rate.Num, s.rate.Den)},
		{other, 5, 4, portion(height, 9, 10), fmt.Sprintf("P: %d", s.period)},
		{other, 5, 4, portion(height, 1, 10), fmt.Sprintf("SR: %d", s.sampleRate)},
		{other, 1, 0, portion(height, 1, 2), fmt.Sprintf("A: %1.2f", s.amplitude)},
		{other, 9, 8, portion(height, 1, 2), fmt.Sprintf("WxH: %dx%d", width, height)},
	} {
		s.drawer.Text(frame, t.color, &draw.CGA, portion(width, t.tenth, 10)-len(t.text)*t.alignment, t.y, t.text, false)
	}
}

// portion returns a part of a size: size*a/b, with rounding up.
func portion(size, a, b int) int {
	return int(avutil.Rescale(int64(size), int64(a), int64(b), avutil.RoundUp))
}
