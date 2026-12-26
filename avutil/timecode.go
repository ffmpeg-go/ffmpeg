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
	t.Start = int(t.Number(int64(hours), int64(minutes), int64(seconds), int64(frames)))
	return t, nil
}

// Number returns the number of the frame that has a timecode. It does not use the field Start.
//
// Parameters:
//   - hours, minutes, seconds, frames: the parts of the timecode.
func (t *Timecode) Number(hours, minutes, seconds, frames int64) int64 {
	number := (hours*3600+minutes*60+seconds)*int64(t.frames) + frames
	if t.Drop {
		total := 60*hours + minutes
		number -= int64(t.frames/30*2) * (total - total/10)
	}
	return number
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
	hours, minutes, seconds, frame := splitFrame(frame, fps)
	if t.Wrap {
		hours %= 24
	}
	digits := 1
	for limit := 10; limit <= 10000 && fps > limit; limit *= 10 {
		digits++
	}
	return fmt.Sprintf("%s%02d:%02d:%02d%c%0*d", sign, hours, minutes, seconds, separator, digits, frame)
}

// Digits returns the parts of the timecode of a frame.
//
// Parameters:
//   - frame: the number of the frame after the first one.
func (t *Timecode) Digits(frame int) (hours, minutes, seconds, frames int) {
	if frame += t.Start; t.Drop {
		frame = addDropped(frame, t.frames)
	}
	return splitFrame(frame, t.frames)
}

// splitFrame divides the number of a frame into the parts of a timecode.
//
// Parameters:
//   - frame: the number of the frame.
//   - fps: the number of frames in one second.
func splitFrame(frame, fps int) (hours, minutes, seconds, frames int) {
	return frame / (fps * 3600), frame / (fps * 60) % 60, frame / fps % 60, frame % fps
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

// BinaryTimecode is a timecode of SMPTE ST 12-1, in which each decimal digit has its own bits. For more than 30 frames per
// second, the number of the frame counts pairs, and a different bit selects the frame of the pair.
type BinaryTimecode uint32

// These bits of a [BinaryTimecode] are not digits.
const (
	timecodeDrops     = 1 << 30
	timecodeSecond    = 1 << 23 // The second frame of a pair.
	timecodeSecond50  = 1 << 7  // The same for 50 frames per second.
	timecodeMostPairs = 40
)

// secondFrame returns the bit for the second frame of a pair, or zero if the rate does not have pairs.
//
// Parameters:
//   - rate: the number of frames in one second.
func secondFrame(rate Rational) BinaryTimecode {
	switch {
	case rate.Num <= 30*rate.Den:
		return 0
	case rate.Num == 50*rate.Den:
		return timecodeSecond50
	}
	return timecodeSecond
}

// NewBinaryTimecode makes a timecode.
//
// Parameters:
//   - rate: the number of frames in one second.
//   - drop: the timecode omits some numbers.
//   - hours, minutes, seconds, frame: the time.
func NewBinaryTimecode(rate Rational, drop bool, hours, minutes, seconds, frame int) (t BinaryTimecode) {
	if pair := secondFrame(rate); pair != 0 {
		if frame%2 == 1 {
			t |= pair
		}
		frame /= 2
	}
	if drop {
		t |= timecodeDrops
	}
	// The hours have the lowest bits.
	for i, value := range [4]int{hours % 24, min(max(minutes, 0), 59), min(max(seconds, 0), 59), frame % timecodeMostPairs} {
		t |= BinaryTimecode(value/10<<4|value%10) << (8 * i)
	}
	return t
}

// Digits returns the timecode without the bit that selects a frame of a pair. Formats can use that bit for other data.
//
// Parameters:
//   - drops: keep the bit that shows that the timecode omits some numbers.
func (t BinaryTimecode) Digits(drops bool) BinaryTimecode {
	t &^= timecodeSecond | timecodeSecond50
	if !drops {
		t &^= timecodeDrops
	}
	return t
}

// Text returns the timecode with hours, minutes, seconds and frames.
//
// Parameters:
//   - rate: the number of frames in one second.
func (t BinaryTimecode) Text(rate Rational) string {
	// number reads two digits.
	number := func(shift int, mask BinaryTimecode) int {
		digits := t >> shift & mask
		if digits&0xF > 9 || digits>>4 > 9 {
			return 0
		}
		return int(digits>>4*10 + digits&0xF)
	}
	frame := number(24, 0x3F)
	if pair := secondFrame(rate); pair != 0 {
		frame *= 2
		if t&pair != 0 {
			frame++
		}
	}
	separator := ':'
	if t&timecodeDrops != 0 {
		separator = ';'
	}
	return fmt.Sprintf("%02d:%02d:%02d%c%02d", number(0, 0x3F), number(8, 0x7F), number(16, 0x7F), separator, frame)
}
