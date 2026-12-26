// Times of subtitles that stay on the screen until a change
// Copyright (c) 2017 Videolabs, VideoLAN and VLC authors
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

// Ported to Go from modules/codec/cea708.c in VLC 4.0 (development version).

package captions

import (
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// lastDuration is the duration of a screen without an end.
const lastDuration = 10 * time.Second

// timeline makes subtitles from a sequence of screens. The packets of television do not contain the duration of a subtitle.
// Thus the timeline makes the subtitle when it gets the next screen. It is a mixin for the decoders.
type timeline struct {
	joinWords bool // The words of one line come one after the other, and they are one subtitle.

	screen  []string // The text of each region on the screen. It is empty if there is no text.
	start   time.Duration
	order   int             // The position of the next event.
	ready   []*avutil.Frame // The subtitles for the receiver.
	lastEnd time.Duration   // The end of the last packet.
}

// timeOf returns the time of a packet. A packet without a time starts at the end of the packet before it.
//
// Parameters:
//   - p: the packet.
func (t *timeline) timeOf(p *avcodec.Packet) time.Duration {
	if p.PTS == avutil.NoTimestamp || p.TimeBase.Num == 0 {
		return t.lastEnd
	}
	return time.Duration(avutil.RescaleTime(p.PTS, p.TimeBase, avutil.Microseconds)) * time.Microsecond
}

// replace ends the current screen and starts the next one.
//
// Parameters:
//   - screen: the text of each region on the new screen.
//   - now: the time of the change.
func (t *timeline) replace(screen []string, now time.Duration) {
	if slices.Equal(screen, t.screen) {
		return
	}
	if t.joinWords && hasGrown(t.screen, screen) {
		t.screen = screen
		return
	}
	if milliseconds := (now - t.start).Milliseconds(); milliseconds > 0 && len(t.screen) > 0 {
		// Each text is a frame, because some encoders put the regions of a frame into one text without a line break.
		for _, text := range t.screen {
			f := ass.NewFrame(ass.Dialog(t.order, 0, "", "", text))
			t.order++
			f.PTS, f.Subtitle.End = t.start.Microseconds(), uint32(milliseconds)
			t.ready = append(t.ready, f)
		}
	}
	t.screen, t.start = screen, now
}

// hasGrown tells if a screen contains the same text as the screen before it, and more words in the last line of a region.
//
// Parameters:
//   - before, after: the text of each region.
func hasGrown(before, after []string) bool {
	if len(before) == 0 || len(before) != len(after) {
		return false
	}
	for i := range before {
		rest, ok := strings.CutPrefix(after[i], before[i])
		if !ok || strings.Contains(rest, lineBreak) {
			return false
		}
	}
	return true
}

// finish ends the last screen.
func (t *timeline) finish() {
	end := t.lastEnd
	if end <= t.start {
		end = t.start + lastDuration
	}
	t.replace(nil, end)
}

// deliver gives the subtitles that are ready to the receiver.
//
// Parameters:
//   - emit: the receiver.
func (t *timeline) deliver(emit func(*avutil.Frame) error) error {
	defer func() { t.ready = t.ready[:0] }()
	for _, f := range t.ready {
		if err := emit(f); err != nil {
			return err
		}
	}
	return nil
}
