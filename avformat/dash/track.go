// Dynamic Adaptive Streaming over HTTP demux
// Copyright (c) 2017 samsamsam@o2.pl based on HLS demux
// Copyright (c) 2017 Steven Liu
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

// Ported to Go from libavformat/dashdec.c in FFmpeg 9.1.

package dash

import (
	"math"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// run is a sequence of segments with the same duration. The times are in the units of the track.
type run struct{ start, duration, count int64 }

// end returns the time after the last segment.
func (r *run) end() int64 { return r.start + r.count*r.duration }

// track is one representation of the media in a manifest. There are three methods to find its segments:
//
//   - The field files has their addresses.
//   - The field runs has their times. The template then gives the addresses.
//   - All segments have the same duration. The template then gives the addresses.
type track struct {
	kind       avcodec.MediaType
	id         string
	language   string
	dependency string // The track to which this one adds information, or empty.
	codecs     string
	bandwidth  int64

	header   *fetch.Span // The part with the header of the format, or nil.
	template string
	files    []fetch.Span
	runs     []run

	scale    int64 // The number of time units in one second.
	duration int64 // The duration of each segment.
	offset   int64 // The time at the start of the period.
	first    int64 // The number of the first segment.
	last     int64 // The number of the last segment if the server gives it, or zero.
}

// isWhole tells if the track has only one file. Then the file has all information about its contents.
func (t *track) isWhole() bool { return len(t.files) == 1 && t.header == nil && t.files[0].Size < 0 }

// units converts a duration to the units of the track.
//
// Parameters:
//   - microseconds: the duration.
func (t *track) units(microseconds int64) int64 {
	return avutil.Rescale(microseconds, t.scale, second, avutil.RoundDown)
}

// fields returns the values for the template.
//
// Parameters:
//   - number: the number of the segment.
func (t *track) fields(number int64) *fields {
	return &fields{representation: t.id, bandwidth: t.bandwidth, number: number, time: t.startOf(number)}
}

// place returns the position of a segment. The second result is false if the manifest does not contain the segment.
//
// Parameters:
//   - number: the number of the segment.
func (t *track) place(number int64) (fetch.Span, bool) {
	if len(t.files) == 0 {
		return fetch.Span{Address: fill(t.template, t.fields(number)), Size: -1}, true
	}
	if i := number - t.first; i >= 0 && i < int64(len(t.files)) {
		return t.files[i], true
	}
	return fetch.Span{}, false
}

// startOf returns the time at the start of a segment. After the last segment, it is the end of the stream.
//
// Parameters:
//   - number: the number of the segment.
func (t *track) startOf(number int64) int64 {
	index := number - t.first
	if len(t.runs) == 0 {
		return t.offset + index*t.duration
	}
	for i := range t.runs {
		r := &t.runs[i]
		if index < r.count {
			return r.start + max(index, 0)*r.duration
		}
		index -= r.count
	}
	return t.runs[len(t.runs)-1].end()
}

// find returns the number of the first segment that ends after a time. This is the segment that contains the time.
//
// Parameters:
//   - time: the time.
func (t *track) find(time int64) int64 {
	number := t.first
	if len(t.runs) == 0 {
		if t.duration > 0 && time > t.offset {
			number += (time - t.offset) / t.duration
		}
		return number
	}
	for i := range t.runs {
		r := &t.runs[i]
		if time < r.end() {
			if time > r.start {
				number += (time - r.start) / r.duration
			}
			return number
		}
		number += r.count
	}
	return number
}

// segments returns the number of segments in the manifest, or -1 if the clock or the duration of the stream gives it.
func (t *track) segments() int64 {
	if len(t.runs) == 0 && len(t.files) == 0 {
		return -1
	}
	n := int64(len(t.files))
	if n > 0 {
		return n
	}
	for i := range t.runs {
		n += t.runs[i].count
	}
	return n
}

// highest returns the number of the last segment that is available.
//
// Parameters:
//   - t: the track.
//   - now: the present time.
func (p *presentation) highest(t *track, now time.Time) int64 {
	if t.last > 0 {
		return t.last
	}
	if n := t.segments(); n >= 0 {
		return t.first + n - 1
	}
	last := int64(math.MaxInt64)
	if t.duration > 0 && p.length > 0 {
		last = t.first + avutil.Rescale(p.length, t.scale, t.duration*second, avutil.RoundUp) - 1
	}
	if t.duration > 0 && p.live {
		last = min(last, t.first+t.units(now.Sub(p.available).Microseconds())/t.duration-1)
	}
	return last
}

// lowest returns the number of the first segment that the server still has.
//
// Parameters: refer to highest.
func (p *presentation) lowest(t *track, now time.Time) int64 {
	if !p.live || p.depth == 0 || t.duration == 0 || t.segments() >= 0 {
		return t.first
	}
	return max(t.first, t.first+t.units(now.Sub(p.available).Microseconds()-p.depth)/t.duration)
}

// liveDistance is the distance from the end of a timeline at which a live stream starts, in seconds.
const liveDistance = 60

// start returns the number of the segment at which to start.
//
// Parameters: refer to highest.
func (p *presentation) start(t *track, now time.Time) int64 {
	switch {
	case !p.live || len(t.files) > 0:
		return t.first
	case len(t.runs) > 0:
		return t.find(t.runs[len(t.runs)-1].end() - liveDistance*t.scale)
	case t.duration == 0:
		return t.first
	}
	now = now.Add(-time.Duration(p.delay) * time.Microsecond)
	return max(p.highest(t, now), p.lowest(t, now), t.first)
}

// follow returns the number of a segment in a new version of the manifest. The server can remove old segments, and it can start again
// with a different number.
//
// Parameters:
//   - old: the track in the last version.
//   - number: the number of the segment in this version.
func (t *track) follow(old *track, number int64) int64 {
	switch {
	case len(t.runs) > 0 && len(old.runs) > 0:
		return t.find(old.startOf(number))
	case len(t.files) > 0:
		if before, known := old.place(number - 1); known {
			if i := slices.Index(t.files, before); i >= 0 {
				return t.first + int64(i) + 1
			}
		}
		if end := t.first + int64(len(t.files)); number < t.first || number > end {
			return t.first
		}
	}
	return number
}
