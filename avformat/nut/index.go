// Index and search for a time in NUT files
// Copyright (c) 2004-2006 Michael Niedermayer
// Copyright (c) 2003 Alex Beregszaszi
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

// Ported to Go from libavformat/nutdec.c in FFmpeg 9.1.

package nut

import (
	"errors"
	"math"
	"slices"
	"sort"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// addPoint adds a synchronization point to the list, which has the order of the positions.
//
// Parameters:
//   - p: the point.
func (d *demuxer) addPoint(p syncPoint) {
	i := sort.Search(len(d.points), func(i int) bool { return d.points[i].position >= p.position })
	if i == len(d.points) || d.points[i].position != p.position {
		d.points = slices.Insert(d.points, i, p)
	}
}

// neighbors returns the last known point before a value and the first known point after it.
//
// Parameters:
//   - target: the value.
//   - key: returns the value of a point.
//   - result: returns the time that the search needs from a point.
func (d *demuxer) neighbors(target int64, key, result func(syncPoint) int64) (low, high avformat.IndexEntry) {
	low.Time, high.Time = avutil.NoTimestamp, avutil.NoTimestamp
	if i := sort.Search(len(d.points), func(i int) bool { return key(d.points[i]) >= target }); i > 0 {
		low = avformat.IndexEntry{Position: d.points[i-1].position, Time: result(d.points[i-1])}
	}
	if i := sort.Search(len(d.points), func(i int) bool { return key(d.points[i]) > target }); i < len(d.points) {
		high = avformat.IndexEntry{Position: d.points[i].position, Time: result(d.points[i])}
	}
	return low, high
}

// These functions return a value of a synchronization point.
func positionOf(p syncPoint) int64 { return p.position }
func backOf(p syncPoint) int64     { return p.back }
func timeOf(p syncPoint) int64     { return p.time }

// pointReader finds synchronization points for a binary search. It implements [avformat.TimeReader].
type pointReader struct {
	*demuxer
	value func(syncPoint) int64 // Returns the value to find.
}

// ReadTime finds the first correct synchronization point after a position.
func (p pointReader) ReadTime(_ *avformat.Stream, position, _ int64) (at, time int64) {
	for {
		if position = p.find(syncCode, position); position < 0 {
			return position, avutil.NoTimestamp
		}
		if point, err := p.readSyncPoint(); err == nil {
			return position, p.value(point)
		}
		position++
	}
}

// readIndex reads the index, which is at the end of the file. If there is no index, the last synchronization point gives the
// duration.
func (d *demuxer) readIndex() error {
	r := d.in.Reader
	size := r.Size()
	if size < 12 {
		return errors.New("the size of the file is not known")
	}
	if err := r.SeekTo(size - 12); err != nil {
		return err
	}
	if distance := int64(r.Big64()); distance <= 0 || distance > size || r.SeekTo(size-distance) != nil || r.Big64() != indexCode {
		if _, last := d.in.FindLastTime(pointReader{d, timeOf}, nil); last != avutil.NoTimestamp {
			d.in.SetDuration(last)
		}
		return errors.New("no index at the end")
	}
	r, err := d.readHeader(indexCode)
	if err != nil {
		return err
	}
	last, base := d.splitTime(readNumber(r))
	d.in.SetDuration(avutil.RescaleTime(last, base, avutil.Microseconds))
	count := readNumber(r)
	if count == 0 || count > uint64(r.Size()) {
		return damaged("the number of synchronization points %d is not correct", count)
	}
	positions := make([]int64, count)
	position := int64(0)
	for i := range positions {
		distance := readNumber(r)
		if distance == 0 || distance > uint64(size) {
			return damaged("the position of a synchronization point is not correct")
		}
		position += int64(distance)
		positions[i] = 16 * position
	}
	for _, s := range d.in.Streams {
		if err := readKeyFrames(r, s, positions); err != nil {
			return err
		}
	}
	if r.EOF() {
		return damaged("the index is too short")
	}
	return nil
}

// readKeyFrames reads the part of the index for one stream.
//
// Parameters:
//   - r: the reader for the index.
//   - s: the stream. The function adds the key frames to its index.
//   - positions: the positions of the synchronization points.
func readKeyFrames(r *avformat.Reader, s *avformat.Stream, positions []int64) error {
	// Each element tells if there is a key frame before a synchronization point.
	present := make([]bool, 0, len(positions)+1)
	last := int64(-1)
	for done := 0; done < len(positions); {
		present = present[:done]
		number := readNumber(r)
		if number&1 != 0 { // A number of equal elements, and one element that is different.
			isKey, count := number>>1&1 != 0, number>>2
			if count > uint64(len(positions)-done) {
				return damaged("the index has too many elements")
			}
			for range count {
				present = append(present, isKey)
			}
			present = append(present, !isKey)
		} else { // One bit for each element. The highest bit marks the end.
			if number >>= 1; number <= 1 {
				return damaged("the index is not correct")
			}
			for ; number != 1; number >>= 1 {
				if len(present) > len(positions) {
					return damaged("the index has too many elements")
				}
				present = append(present, number&1 != 0)
			}
		}
		if present[0] {
			return damaged("keyframe before first syncpoint in index")
		}
		for ; done < min(len(present), len(positions)); done++ {
			if !present[done] {
				continue
			}
			distance, end := readNumber(r), uint64(0)
			if distance == 0 {
				distance, end = readNumber(r), readNumber(r)
			}
			if r.EOF() {
				return damaged("the index is too short")
			}
			s.AddEntry(avformat.IndexEntry{Position: positions[done-1], Time: last + int64(distance), Key: true})
			last += int64(distance + end)
		}
	}
	return nil
}

// errNoTime is the error for a time that is not in the file.
var errNoTime = errors.New("nut: cannot find the time in the file")

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if d.mode&syncNone != 0 {
		return avutil.ErrUnsupported
	}
	position, err := int64(0), error(nil)
	if len(s.Entries) > 0 {
		i := s.Entries.Search(time, flags)
		if i < 0 {
			i = s.Entries.Search(time, flags^avformat.SeekBackward)
		}
		if i < 0 {
			return errNoTime
		}
		position = s.Entries[i].Position
	} else if position, err = d.search(s, time, flags); err != nil {
		return err
	}

	r := d.in.Reader
	if position = d.find(syncCode, max(position, 0)); position < 0 {
		return errNoTime
	}
	if err := r.SeekTo(position); err != nil {
		return err
	}
	d.next, d.lastSync, d.lastResync = 0, position, 0
	for i := range d.readers {
		d.readers[i].skip = true
		d.readers[i].highest = avutil.NoTimestamp
	}
	return nil
}

// search finds the position for a time if the file has no index.
//
// Parameters:
//   - s: the stream that has the time.
//   - time: the time.
//   - flags: they tell how to find the position.
func (d *demuxer) search(s *avformat.Stream, time int64, flags avformat.SeekFlags) (int64, error) {
	target := int64(min(max(float64(time)*s.TimeBase.Float()*1e6, -math.MaxInt64/2), math.MaxInt64/2))
	low, high := d.neighbors(target, timeOf, timeOf)
	position, err := d.in.SearchBetween(pointReader{d, timeOf}, target, low, high, avformat.SeekBackward)
	if err != nil {
		return 0, err
	}
	if flags&avformat.SeekBackward == 0 {
		// Find the first point from which all streams have a key frame after the time.
		target := position + 16
		low, high := d.neighbors(target, positionOf, backOf)
		if next, err := d.in.SearchBetween(pointReader{d, backOf}, target, low, high, flags); err == nil {
			position = next
		}
	}
	i := slices.IndexFunc(d.points, func(p syncPoint) bool { return p.position == position })
	if i < 0 {
		return 0, errNoTime
	}
	return d.points[i].back - 15, nil
}
