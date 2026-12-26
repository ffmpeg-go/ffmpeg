// Timecodes
// Copyright (c) 2006 Smartjog S.A.S, Baptiste Coudurier <baptiste.coudurier@gmail.com>
// Copyright (c) 2011-2012 Smartjog S.A.S, Clément Bœsch <clement.boesch@smartjog.com>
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

// Ported to Go from libavutil/timecode.c in FFmpeg 9.1.

package avutil

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Timecode converts the numbers of video frames to texts with hours, minutes, seconds and frames.
type Timecode struct {
	Rate     Rational // The number of frames in one second.
	Drop     bool     // Omit some numbers, so that the timecode agrees with the time for rates such as 30000/1001.
	Wrap     bool     // Start at zero again after 24 hours.
	Negative bool     // Show a minus sign before a negative timecode.
	Start    int      // The number of the first frame.
	frames   int      // The rate as an integer.
}

// NewTimecode makes a timecode that starts at the frame zero.
//
// Parameters:
//   - rate: the number of frames in one second.
//   - drop: refer to [Timecode].
func NewTimecode(rate Rational, drop bool) (*Timecode, error) {
	t := &Timecode{Rate: rate, Drop: drop}
	if rate.Num != 0 && rate.Den != 0 {
		t.frames = int(int32((int64(rate.Num) + int64(rate.Den)/2) / int64(rate.Den)))
	}
	if t.frames <= 0 {
		return nil, errors.New("the frame rate of a timecode must be a minimum of 1")
	}
	if drop && t.frames%30 != 0 {
		return nil, errors.New("only multiples of 30000/1001 frames per second can have a drop frame timecode")
	}
	return t, nil
}

// ParseTimecode reads a timecode such as "01:02:03:04". A different sign than a colon before the frames selects a timecode
// that omits numbers.
//
// Parameters:
//   - rate: the number of frames in one second.
//   - text: the text.
func ParseTimecode(rate Rational, text string) (*Timecode, error) {
	var hours, minutes, seconds, frames int32
	var separator rune
	if n, _ := fmt.Sscanf(text, "%d:%d:%d%c%d", &hours, &minutes, &seconds, &separator, &frames); n != 5 {
		return nil, fmt.Errorf("%q is not a timecode. The syntax is hh:mm:ss[:;.]ff", text)
	}
	t, err := NewTimecode(rate, separator != ':')
	if err != nil {
		return nil, err
	}
	start := (int64(hours)*3600+int64(minutes)*60+int64(seconds))*int64(t.frames) + int64(frames)
	if start < math.MinInt32 || start > math.MaxInt32 {
		return nil, fmt.Errorf("the timecode %q is too large", text)
	}
	if t.Drop {
		total := 60*int64(hours) + int64(minutes)
		start -= int64(t.frames/30*2) * (total - total/10)
	}
	t.Start = int(start)
	return t, nil
}

// FramesPerSecond returns the frame rate as an integer.
func (t *Timecode) FramesPerSecond() int { return t.frames }

// Usual tells if the frame rate is one of the usual rates for timecodes.
func (t *Timecode) Usual() bool {
	return slices.Contains([]int{24, 25, 30, 48, 50, 60, 100, 120, 150}, t.frames)
}

// Text returns the timecode of a frame.
//
// Parameters:
//   - frame: the number of the frame after the first one.
func (t *Timecode) Text(frame int) string {
	fps, separator, sign := t.frames, ':', ""
	frame += t.Start
	if t.Drop {
		frame, separator = addDropped(frame, fps), ';'
	}
	if frame < 0 {
		frame = -frame
		if t.Negative {
			sign = "-"
		}
	}
	hours := frame / (fps * 3600)
	if t.Wrap {
		hours %= 24
	}
	digits := 1
	for limit := 10; limit <= 10000 && fps > limit; limit *= 10 {
		digits++
	}
	return fmt.Sprintf("%s%02d:%02d:%02d%c%0*d", sign, hours, frame/(fps*60)%60, frame/fps%60, separator, digits, frame%fps)
}

// addDropped adds the numbers that a timecode omits. It omits the first numbers in each minute, but not in each tenth minute.
//
// Parameters:
//   - frame: the number of the frame.
//   - fps: the number of frames in one second. It is a multiple of 30.
func addDropped(frame, fps int) int {
	dropped, tenMinutes := fps/30*2, fps/30*17982
	d, m := frame/tenMinutes, frame%tenMinutes
	return frame + 9*dropped*d + dropped*((m-dropped)/(tenMinutes/10))
}
