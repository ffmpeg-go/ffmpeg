// Copyright (c) 2013 Anton Khirnov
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

// Ported to Go from libavfilter/trim.c and fftools/ffmpeg_mux.c in FFmpeg 9.1.

package main

import (
	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// window is the part of a stream that the user wants. Its times are in microseconds.
//
// Its methods subtract the start time from the times of the frames and packets that they keep.
type window struct {
	start    int64 // avutil.NoTimestamp if all data from the start is necessary.
	duration int64 // unlimited if all data to the end is necessary.

	started bool
	first   int64 // The time of the first frame that the window kept.
}

// offset returns the start of the window.
//
// Parameters:
//   - timeBase: the time base of the result.
func (w *window) offset(timeBase avutil.Rational) int64 {
	if w.start == avutil.NoTimestamp {
		return 0
	}
	return avutil.RescaleTime(w.start, avutil.Microseconds, timeBase)
}

// trim removes the samples of a frame that are not in the window.
//
// Parameters:
//   - f: the frame. An audio frame can become shorter.
//   - timeBase: the time base of the frame.
//
// The result is false if the full frame is before the window. The error is errFinished if it is after the
// window.
func (w *window) trim(f *avutil.Frame, timeBase avutil.Rational) (keep bool, err error) {
	// A video frame is one unit. An audio frame has one unit for each sample.
	units, unitBase := 1, timeBase
	if f.SampleFormat != avutil.SampleNone {
		units, unitBase = f.Samples, avutil.Rational{Num: 1, Den: f.SampleRate}
	}
	pts := avutil.RescaleTime(f.PTS, timeBase, unitBase)
	begin, end := int64(0), int64(units)
	if w.start != avutil.NoTimestamp {
		begin = max(0, w.offset(unitBase)-pts)
	}
	if begin >= end {
		return false, nil
	}
	if !w.started {
		w.started, w.first = true, pts+begin
	}
	if w.duration != unlimited {
		length := avutil.RescaleTime(w.duration, avutil.Microseconds, unitBase)
		end = min(end, w.first+length-pts)
	}
	if begin >= end {
		return false, errFinished
	}
	if begin > 0 || end < int64(units) {
		f.Trim(int(begin), int(end-begin), timeBase)
	}
	f.PTS -= w.offset(timeBase)
	return true, nil
}

// selectPacket tells if a packet is in the window. It does not make packets shorter.
//
// Parameters:
//   - p: the packet.
//   - timeBase: the time base of the packet.
//
// The result and the error have the same meaning as for trim.
func (w *window) selectPacket(p *avcodec.Packet, timeBase avutil.Rational) (keep bool, err error) {
	pts := avutil.RescaleTime(p.PTS, timeBase, avutil.Microseconds)
	start := max(w.start, 0)
	if w.duration != unlimited && pts-start >= w.duration {
		return false, errFinished
	}
	if !w.started && pts < start {
		return false, nil
	}
	w.started = true
	p.PTS -= w.offset(timeBase)
	return true, nil
}
