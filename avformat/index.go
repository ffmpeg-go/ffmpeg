// Index of the positions in a media file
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

// Ported to Go from libavformat/seek.c in FFmpeg 9.1.

package avformat

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// IndexEntry is a known position in a file.
type IndexEntry struct {
	Position int64
	Time     int64 // In the time base of the stream.
	Size     int
	Distance int  // The smallest number of bytes between this entry and the key frame before it.
	Key      bool // A decoder can start at the entry.
	Discard  bool // The frame must not be shown.
}

// Index is a list of positions in the order of time.
type Index []IndexEntry

// SeekFlags changes the result of a search for a time.
type SeekFlags int

// These are the values of [SeekFlags]. They can be combined.
const (
	SeekBackward SeekFlags = 1 << 0 // Use the nearest entry before the time, not after it.
	SeekByte     SeekFlags = 1 << 1 // The time is a position in bytes.
	SeekAny      SeekFlags = 1 << 2 // Also use entries at which a decoder cannot start.
)

// Search finds the entry that is the nearest to a time.
//
// Parameters:
//   - time: the time.
//   - flags: they tell which entries to use.
//
// The result is the position of the entry in the list, or -1.
func (x Index) Search(time int64, flags SeekFlags) int {
	a, b := -1, len(x)
	if b > 0 && x[b-1].Time < time {
		a = b - 1 // This is frequent when a demuxer adds entries at the end.
	}
	for b-a > 1 {
		m := (a + b) >> 1
		// Find the next entry that is shown.
		for x[m].Discard && m < b && m < len(x)-1 {
			if m++; m == b && x[m].Time >= time {
				m = b - 1
				break
			}
		}
		if t := x[m].Time; t >= time {
			b = m
			if t == time {
				a = m
			}
		} else {
			a = m
		}
	}
	m, step := b, 1
	if flags&SeekBackward != 0 {
		m, step = a, -1
	}
	if flags&SeekAny == 0 {
		for m >= 0 && m < len(x) && !x[m].Key {
			m += step
		}
	}
	if m >= len(x) {
		return -1
	}
	return m
}

// Add adds an entry. It replaces the entry with the same time.
//
// Parameters:
//   - e: the entry.
//
// The result is the position of the entry in the list, or -1 if the entry is not correct.
func (x *Index) Add(e IndexEntry) int {
	if e.Time == avutil.NoTimestamp || e.Size < 0 || e.Size > 0x3FFFFFFF {
		return -1
	}
	e.Time = absoluteTime(e.Time)
	i := x.Search(e.Time, SeekAny)
	switch {
	case i < 0:
		*x = append(*x, e)
		return len(*x) - 1
	case (*x)[i].Time != e.Time:
		if (*x)[i].Time < e.Time {
			return -1
		}
		*x = slices.Insert(*x, i, e)
		return i
	case (*x)[i].Position == e.Position:
		e.Distance = max(e.Distance, (*x)[i].Distance)
	}
	(*x)[i] = e
	return i
}

// reduce removes each second entry if the index has too many entries.
//
// Parameters:
//   - most: the largest number of entries.
func (x *Index) reduce(most int) {
	if len(*x) < most {
		return
	}
	n := (len(*x) + 1) / 2
	for i := range n {
		(*x)[i] = (*x)[2*i]
	}
	*x = (*x)[:n]
}

// AddEntry adds a position to the index of the stream.
//
// Parameters:
//   - e: the entry. Its time can be from before the times started at zero again.
func (s *Stream) AddEntry(e IndexEntry) int {
	e.Time = s.unwrap(e.Time)
	return s.Entries.Add(e)
}

// ReduceIndex removes entries from the index of a stream if the index is too large. Demuxers use it before they add an
// entry while they read packets.
//
// Parameters:
//   - s: the stream.
func (in *Input) ReduceIndex(s *Stream) { s.Entries.reduce(in.options.indexEntries) }
