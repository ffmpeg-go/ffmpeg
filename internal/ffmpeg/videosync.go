// Times of the frames from a filter graph
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_filter.c in FFmpeg 9.1.

package ffmpeg

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// syncMethod tells how the program selects the times of video frames for the encoder. It can use a frame several times
// or discard it.
type syncMethod int

const (
	syncAuto         syncMethod = iota
	syncPass                    // Keep the times.
	syncConstant                // The time between two frames is constant.
	syncVariable                // Keep the times, but do not send two frames with the same time.
	syncLateConstant            // Same as syncConstant, but the first frame can have a time that is not zero.
)

// syncMethods gives the names for the option -fps_mode.
var syncMethods = map[string]syncMethod{"auto": syncAuto, "passthrough": syncPass, "cfr": syncConstant, "vfr": syncVariable}

// baseChoice selects the time base of an encoder.
type baseChoice int

const (
	baseUsual   baseChoice = iota // One frame, or one sample.
	baseDemuxer                   // The time base of the input file.
	baseFilter                    // The time base of the filter graph.
	baseFixed                     // A value from the user.
)

// syncSettings contains the options of the command that apply to all video streams.
type syncSettings struct {
	dropThreshold float64           // A frame with less than this part of its duration left is discarded. Zero has no effect.
	mostRepeats   float64           // The program discards a frame that it would have to repeat more than this.
	warn          func(text string) // Gets messages.
}

// frameTiming converts the times of a filter graph to the times for an encoder.
type frameTiming struct {
	settings *syncSettings
	method   syncMethod
	maxRate  avutil.Rational // The largest frame rate, or zero.

	supported []avutil.Rational // The frame rates that the encoder accepts, or nil.
	limit     int               // The largest numerator and denominator of the frame rate, or zero.

	// The first frame locks these fields.
	locked bool
	base   avutil.Rational // The time base for the encoder.
	rate   avutil.Rational // The frame rate, or zero.

	nextPTS  int64
	count    int64         // The number of frames from this object.
	last     *avutil.Frame // The last frame from the graph. It can be nil.
	previous [3]int64      // The numbers of copies of the last frames that were necessary, with the newest first.
}

// release releases the last frame.
func (t *frameTiming) release() {
	if t.last != nil {
		t.last.Release()
		t.last = nil
	}
}

// setTentative sets the time base and the rate for a stream that has no frames.
//
// Parameters:
//   - p: the properties of the output of the graph.
func (t *frameTiming) setTentative(p avfilter.Properties) {
	if t.locked {
		return
	}
	if t.rate.Num <= 0 {
		t.rate = p.FrameRate
	}
	t.base = p.TimeBase
}

// lockAudio selects the time base for audio.
//
// Parameters:
//   - chosen: the time base that the user selected, or zero.
//   - p: the properties of the output of the graph.
func (t *frameTiming) lockAudio(chosen avutil.Rational, p avfilter.Properties) {
	t.locked, t.base = true, chosen
	if chosen.Num == 0 {
		t.base = avutil.Rational{Num: 1, Den: p.SampleRate}
	}
}

// lockVideo selects the time base and the frame rate for video.
//
// Parameters:
//   - chosen: the time base that the user selected, or zero.
//   - p: the properties of the output of the graph.
func (t *frameTiming) lockVideo(chosen avutil.Rational, p avfilter.Properties) {
	if t.rate.Num == 0 {
		t.rate = p.FrameRate
	}
	if t.method == syncConstant || t.method == syncLateConstant {
		if t.rate.Num == 0 && t.maxRate.Num == 0 {
			t.rate = avutil.Rational{Num: 25, Den: 1}
			t.settings.warn("No information about the input framerate is available. Falling back to a default value of 25fps. " +
				"Use the -r option if you want a different framerate.")
		}
		if t.maxRate.Num != 0 && (t.rate.Num == 0 || t.rate.Float() > t.maxRate.Float()) {
			t.rate = t.maxRate
		}
	}
	if t.rate.Num > 0 && len(t.supported) > 0 {
		t.rate = t.rate.Nearest(t.supported)
	}
	if t.rate.Num > 0 && t.limit > 0 {
		t.rate, _ = avutil.Reduce(int64(t.rate.Num), int64(t.rate.Den), int64(t.limit))
	}
	t.locked, t.base = true, chosen
	if t.base.Num == 0 && t.rate.Num > 0 {
		t.base = t.rate.Inverse()
	}
	if t.base.Num == 0 {
		t.base = p.TimeBase
	}
}

// setAudioTime sets the time and the duration of an audio frame.
//
// Parameters:
//   - frame: the frame.
//   - base: the time base of its time.
//   - offset: the time to subtract, in microseconds.
func (t *frameTiming) setAudioTime(frame *avutil.Frame, base avutil.Rational, offset int64) {
	if frame.PTS == avutil.NoTimestamp {
		frame.PTS = t.nextPTS
	} else {
		frame.PTS = avutil.RescaleTime(frame.PTS, base, t.base) - avutil.RescaleTime(offset, avutil.Microseconds, t.base)
	}
	frame.Duration = avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: frame.SampleRate}, t.base)
	t.nextPTS = frame.PTS + frame.Duration
}

// convert changes the time of a video frame to the time base of the encoder.
//
// Parameters:
//   - frame: the frame.
//   - base: the time base of the frame.
//   - offset: the time to subtract, in microseconds.
//
// The result is the time with a higher precision.
func (t *frameTiming) convert(frame *avutil.Frame, base avutil.Rational, offset int64) float64 {
	extra := min(max(29-(bits.Len(uint(t.base.Den))-1), 0), 16)
	fine := avutil.Rational{Num: t.base.Num, Den: t.base.Den << extra}
	time := float64(avutil.RescaleTime(frame.PTS, base, fine)-avutil.RescaleTime(offset, avutil.Microseconds, fine)) / float64(int(1)<<extra)
	// A small change prevents times that are exactly between two integers.
	if time != math.RoundToEven(time) {
		time += math.Copysign(1.0/(1<<17), time)
	}
	frame.PTS = avutil.RescaleTime(frame.PTS, base, t.base) - avutil.RescaleTime(offset, avutil.Microseconds, t.base)
	return time
}

// countCopies calculates how often the encoder must get a frame.
//
// Parameters:
//   - frame: the frame. The function sets its time and duration.
//   - base: the time base of the frame.
//   - offset: the time to subtract, in microseconds.
//
// The first results of the count use the frame before this frame.
func (t *frameTiming) countCopies(frame *avutil.Frame, base avutil.Rational, offset int64) (count, before int64) {
	duration := float64(frame.Duration) * base.Float() / t.base.Float()
	time := t.convert(frame, base, offset)
	start := time - float64(t.nextPTS)
	end := start + duration
	count = 1
	if start < 0 && end > 0 && t.method != syncPass {
		// Remove the part of the frame that is before the end of the last frame.
		time = float64(t.nextPTS)
		duration += start
		start = 0
	}
	switch t.method {
	case syncLateConstant, syncConstant:
		if t.method == syncLateConstant && t.count == 0 && start >= 0.5 {
			end, start = duration, 0
			t.nextPTS = int64(math.RoundToEven(time))
		}
		switch threshold := t.settings.dropThreshold; {
		case threshold != 0 && end < threshold && t.count > 0, end < -1.1:
			count = 0
		case end > 1.1:
			count = int64(math.RoundToEven(float64(float32(end))))
			if start > 1.1 {
				before = int64(math.RoundToEven(float64(float32(start - 0.6))))
			}
		}
		frame.Duration = 1
	case syncVariable:
		if end <= -0.6 {
			count = 0
		} else if end > 0.6 {
			t.nextPTS = int64(math.RoundToEven(time))
		}
		frame.Duration = int64(math.RoundToEven(duration))
	default:
		t.nextPTS = int64(math.RoundToEven(time))
		frame.Duration = int64(math.RoundToEven(duration))
	}
	return count, before
}

// synchronize sends a video frame as often as necessary.
//
// Parameters:
//   - frame: the frame. It belongs to the function. It is nil at the end of the stream.
//   - base: the time base of the frame.
//   - offset: the time to subtract, in microseconds.
//   - send: gets each frame for the encoder. The frame then belongs to it.
func (t *frameTiming) synchronize(frame *avutil.Frame, base avutil.Rational, offset int64, send func(*avutil.Frame) error) error {
	var count, before int64
	if frame != nil {
		count, before = t.countCopies(frame, base, offset)
	} else {
		// At the end, the last frame occurs as often as the frames before it.
		p := t.previous
		count = max(min(p[0], p[1]), min(max(p[0], p[1]), p[2]))
		before = count
	}
	t.previous = [3]int64{before, t.previous[0], t.previous[1]}
	if float64(count) > t.settings.mostRepeats && count > 1 {
		t.settings.warn("a frame duplication is too large, skipping")
		count = 0
	}
	for i := range count {
		source := frame
		if i < before && t.last != nil {
			source = t.last
		}
		if source == nil {
			break
		}
		output := source.Share()
		output.PTS = t.nextPTS
		if err := send(output); err != nil {
			if frame != nil {
				frame.Release()
			}
			return err
		}
		t.count++
		t.nextPTS++
	}
	if frame != nil {
		t.release()
		t.last = frame
	}
	return nil
}
