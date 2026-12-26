// The index of an MXF file
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/mxfdec.c in FFmpeg 9.1.

package mxf

import (
	"cmp"
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// indexEntry gives the position of an edit unit.
type indexEntry struct {
	reorder  int8 // The distance to the edit unit that has the essence of this one, because a file has the pictures in coded order.
	predicts bool // The picture needs other pictures.
	offset   int64
}

// indexSegment is a part of the index. All edit units have the same size, or each edit unit has an entry.
type indexSegment struct {
	setBase
	unitSize          uint32 // The number of bytes of an edit unit, or zero.
	indexSID, bodySID int32
	editRate          avutil.Rational
	first             uint64 // The number of the first edit unit.
	duration          uint64 // The number of edit units.
	entries           []indexEntry
	offset            int64 // The position of the first edit unit in the essence container, if all edit units have the same size.
}

func (s *indexSegment) read(r *avformat.Reader, tag int, _ int64, _ *ul) error {
	switch tag {
	case 0x3F05:
		s.unitSize = r.Big32()
	case 0x3F06:
		s.indexSID = int32(r.Big32())
	case 0x3F07:
		s.bodySID = int32(r.Big32())
	case 0x3F0A:
		return s.readEntries(r)
	case 0x3F0B:
		if s.editRate = readRational(r); s.editRate.Num <= 0 || s.editRate.Den <= 0 {
			return fmt.Errorf("the index has the edit rate %v: %w", s.editRate, avutil.ErrInvalidData)
		}
	case 0x3F0C:
		s.first = r.Big64()
	case 0x3F0D:
		s.duration = r.Big64()
	}
	return nil
}

// readEntries reads the positions of the edit units.
//
// Parameters:
//   - r: the file.
func (s *indexSegment) readEntries(r *avformat.Reader) error {
	const used = 11 // The number of bytes of an entry that the demuxer reads.
	count, size := r.Big32(), int64(int32(r.Big32()))
	if s.entries != nil || count > math.MaxInt32 || count > 0 && size < used {
		return fmt.Errorf("the index has %d entries with %d bytes: %w", count, size, avutil.ErrInvalidData)
	}
	s.entries = []indexEntry{}
	for range count {
		// A skip to a position after the end does not show the end of the file.
		if size := r.Size(); r.EOF() || size >= 0 && r.Tell() > size {
			return fmt.Errorf("the index is too short: %w", avutil.ErrInvalidData)
		}
		e := indexEntry{reorder: int8(r.Byte())}
		r.Byte() // The distance to the key frame.
		e.predicts = r.Byte()&0x30 != 0
		e.offset = int64(r.Big64())
		s.entries = append(s.entries, e)
		r.Skip(size - used)
	}
	return nil
}

// step returns the number of entries for each edit unit. Avid writes two entries, one for each field.
func (s *indexSegment) step() int {
	if uint64(len(s.entries)) == 2*s.duration+1 {
		return 2
	}
	return 1
}

// indexTable is the index of one essence container.
type indexTable struct {
	indexSID, bodySID int32
	segments          []*indexSegment // In the order of the edit units.

	// These fields are empty if the index has no information about the order of the pictures.
	firstDTS int64          // The decoding time of the first edit unit.
	times    []int64        // The presentation time of each edit unit in the file, or avutil.NoTimestamp.
	shown    avformat.Index // The edit units in the order of the presentation times.
	reorder  []int8         // The distance from a position in shown to the edit unit in the file.
}

// end returns the number of the edit unit after the last one.
func (t *indexTable) end() int64 {
	last := t.segments[len(t.segments)-1]
	return avutil.AddSaturated(int64(last.first), int64(last.duration))
}

// findIndex returns the index with a number, or nil.
//
// Parameters:
//   - sid: the number.
func (d *demuxer) findIndex(sid int32) *indexTable {
	for _, t := range d.indexes {
		if t.indexSID == sid {
			return t
		}
	}
	return nil
}

// sortSegments returns the segments of all indexes in the order of the essence containers, the indexes and the edit units. A
// file can contain the same segment several times. Then the result has only the longest one.
func (d *demuxer) sortSegments() []*indexSegment {
	var segments []*indexSegment
	for _, set := range d.sets[setIndexSegment].list {
		if s := set.(*indexSegment); s.unitSize != 0 || len(s.entries) > 0 {
			segments = append(segments, s)
		}
	}
	order := func(a, b *indexSegment) int {
		return cmp.Or(cmp.Compare(a.bodySID, b.bodySID), cmp.Compare(a.indexSID, b.indexSID), cmp.Compare(a.first, b.first))
	}
	slices.SortStableFunc(segments, func(a, b *indexSegment) int {
		return cmp.Or(order(a, b), cmp.Compare(b.duration, a.duration))
	})
	return slices.CompactFunc(segments, func(a, b *indexSegment) bool { return order(a, b) == 0 })
}

// makeIndexes makes the indexes from their segments.
func (d *demuxer) makeIndexes() error {
	for _, s := range d.sortSegments() {
		last := len(d.indexes) - 1
		if last < 0 || d.indexes[last].indexSID != s.indexSID {
			d.indexes = append(d.indexes, &indexTable{indexSID: s.indexSID, bodySID: s.bodySID, segments: []*indexSegment{s}})
			continue
		}
		if t := d.indexes[last]; t.bodySID != s.bodySID {
			return fmt.Errorf("the index %d has two essence containers: %w", t.indexSID, avutil.ErrInvalidData)
		} else {
			t.segments = append(t.segments, s)
		}
	}
	for _, t := range d.indexes {
		t.computeTimes()
		if err := d.computeOffsets(t); err != nil {
			return err
		}
	}
	return nil
}

// computeOffsets corrects the edit rate and the duration of the segments if they are missing, and calculates the positions of
// the segments.
//
// Parameters:
//   - t: the index.
func (d *demuxer) computeOffsets(t *indexTable) error {
	var user *track // The first stream that uses the index.
	if i := slices.IndexFunc(d.tracks, func(track *track) bool { return track != nil && track.indexSID == t.indexSID }); i >= 0 {
		user = d.tracks[i]
	}
	offset := int64(0)
	for _, s := range t.segments {
		if user != nil && (s.editRate.Num == 0 || s.editRate.Den == 0) {
			s.editRate = user.editRate
		}
		s.offset = offset
		high, size := bits.Mul64(uint64(s.unitSize), s.duration)
		if high != 0 || size > uint64(math.MaxInt64-offset) {
			return fmt.Errorf("the index %d is too large: %w", t.indexSID, avutil.ErrInvalidData)
		}
		offset += int64(size)
		if s.duration == 0 {
			// As in FFmpeg, only the first segment without a duration gets the duration of the stream.
			if user != nil {
				s.duration = uint64(user.duration)
			}
			break
		}
	}
	return nil
}

// computeTimes calculates the times of the edit units from the order of the pictures.
//
// The index gives the distance from the position of a picture on the display to its position in the file. The first times to
// decode are negative, so that no picture is on the display before the program decodes it. For example, for the distances
// 0 1 1 -2 1 1 -2 the decoding times are -1 0 1 2 3 4 5, and the presentation times are 0 3 1 2 6 4 5.
func (t *indexTable) computeTimes() {
	count := uint64(0)
	for _, s := range t.segments {
		entries := uint64(len(s.entries))
		if entries == 0 || s.duration > math.MaxInt32-count || entries != s.duration && entries != s.duration+1 && entries != 2*s.duration+1 {
			return
		}
		count += s.duration
	}
	if count == 0 {
		return
	}
	t.times = make([]int64, count)
	t.reorder = make([]int8, count)
	t.shown = make(avformat.Index, count)
	key := make([]bool, count)
	for i := range t.times {
		t.times[i] = avutil.NoTimestamp
	}
	unit, most := 0, -128
	for _, s := range t.segments {
		step, entries := s.step(), s.entries
		if uint64(len(entries)) == uint64(step)*s.duration+1 {
			entries = entries[:len(entries)-1] // The last entry gives only the size of the essence container.
		}
		for i := 0; i < len(entries) && unit < len(t.times); i, unit = i+step, unit+1 {
			key[unit] = !entries[i].predicts
			distance := int(entries[i].reorder) / step
			if stored := unit + distance; stored >= 0 && stored < len(t.times) {
				t.reorder[unit] = int8(distance)
				t.times[stored] = int64(unit)
				most = max(most, distance)
			}
		}
	}
	for i := range t.shown {
		t.shown[i].Time = int64(i)
		if time := t.times[i]; time != avutil.NoTimestamp {
			t.shown[time].Key = key[i]
		}
	}
	t.firstDTS = int64(-most)
}

// segmentOf returns the segment with an edit unit, or nil. The search starts at the most probable segment, because the segments
// usually have the same duration. If the segments overlap, the start of the search decides which one is the result.
//
// Parameters:
//   - unit: the number of the edit unit.
func (t *indexTable) segmentOf(unit int64) *indexSegment {
	count := int64(len(t.segments))
	guess := int64(0)
	if duration := avutil.AddSaturated(t.end(), -int64(t.segments[0].first)); duration > 0 && unit <= math.MaxInt64/count {
		guess = min(count*unit/duration, count-1)
	}
	for i, step := guess, int64(0); i >= 0 && i < count; i += step {
		s := t.segments[i]
		if s.first <= uint64(unit) && uint64(unit) < s.first+s.duration {
			return s
		}
		if step == 0 {
			if step = 1; uint64(unit) < s.first {
				step = -1
			}
		}
	}
	return nil
}

// These are the errors if the index does not have an edit unit. The demuxer can find them for each packet.
var (
	errNoUnit     = fmt.Errorf("the index does not contain the edit unit: %w", avutil.ErrInvalidData)
	errNoPosition = fmt.Errorf("the file does not contain a position of the index: %w", avutil.ErrInvalidData)
)

// location is the result of a search in the index.
type location struct {
	unit      int64 // The number of the edit unit, with the rate of the index.
	position  int64 // The position in the file.
	partition *partition
}

// locate finds an edit unit in the file.
//
// Parameters:
//   - t: the index.
//   - unit: the number of the edit unit.
//   - rate: the edit rate of the number.
func (d *demuxer) locate(t *indexTable, unit int64, rate avutil.Rational) (at location, err error) {
	unit = avutil.RescaleTime(unit, t.segments[0].editRate, rate)
	first, end := t.segments[0].first, t.end()
	if unit = min(unit, end); uint64(unit) <= first {
		unit = int64(first)
	}
	if unit < 0 {
		return at, errNoUnit
	}
	s := t.segmentOf(unit)
	if s == nil {
		return at, errNoUnit
	}
	n := unit - int64(s.first)
	offset := s.offset
	if s.unitSize != 0 {
		high, size := bits.Mul64(uint64(s.unitSize), uint64(n))
		if high != 0 || size > uint64(math.MaxInt64-offset) {
			return at, errNoUnit
		}
		offset += int64(size)
	} else {
		if n *= int64(s.step()); n < 0 || n >= int64(len(s.entries)) {
			return at, errNoUnit
		}
		offset = s.entries[n].offset
	}
	at.unit = avutil.RescaleTime(unit, rate, s.editRate)
	at.position, at.partition, err = d.positionOf(t.bodySID, offset)
	return at, err
}

// positionOf converts a position in an essence container to a position in the file.
//
// Parameters:
//   - bodySID: the number of the essence container.
//   - offset: the position in the container.
func (d *demuxer) positionOf(bodySID int32, offset int64) (int64, *partition, error) {
	if offset < 0 {
		return 0, nil, errNoPosition
	}
	// Find the last partition of the container that starts at or before the position. The partitions of the other containers can
	// be between the partitions of this one.
	low, high := -1, len(d.partitions)
	for high-low > 1 {
		middle := (low + high) >> 1
		m := middle
		for m < high && d.partitions[m].bodySID != bodySID {
			m++
		}
		if m < high && d.partitions[m].bodyOffset <= offset {
			low = m
		} else {
			high = middle
		}
	}
	if low >= 0 {
		p := d.partitions[low]
		if n := offset - p.bodyOffset; p.essenceLength == 0 || p.essenceLength > n {
			return p.essenceStart + n, p, nil
		}
	}
	return 0, nil, errNoPosition
}

// endOf returns the position after the essence of a container, or zero if it is not known.
//
// Parameters:
//   - bodySID: the number of the essence container.
func (d *demuxer) endOf(bodySID int32) int64 {
	for _, p := range slices.Backward(d.partitions) {
		if p.bodySID == bodySID {
			if p.essenceLength == 0 {
				return 0
			}
			return p.essenceStart + p.essenceLength
		}
	}
	return 0
}

// guessIndex adds an index for a stream that has all its essence in one part of the file, if the file has no index for it and
// the size of the edit units can be calculated.
//
// Parameters:
//   - s: the stream.
//   - t: the track of the stream.
func (d *demuxer) guessIndex(s *avformat.Stream, t *track) {
	if t == nil || t.wrapping != wrappedClip {
		return
	}
	for _, set := range d.sets[setIndexSegment].list {
		if set.(*indexSegment).bodySID == t.bodySID {
			return
		}
	}
	var p *partition
	for _, other := range d.partitions {
		if other.bodySID == t.bodySID {
			if p != nil {
				return // The essence is in several partitions.
			}
			p = other
		}
	}
	if p == nil {
		return
	}
	size := int64(0)
	if s.Type == avcodec.Audio && isPCM(s.ID) {
		size = int64(int32(s.ID.BitsPerSample()*s.Layout.Channels) >> 3)
	} else if s.Duration > 0 && p.firstEssence.length > 0 && p.firstEssence.length%s.Duration == 0 {
		size = int64(int32(p.firstEssence.length / s.Duration))
	}
	if size <= 0 {
		return
	}
	d.in.Warn(fmt.Sprintf("the index for stream %d is missing; the demuxer uses edit units with %d bytes", s.Index, size))
	if t.indexSID == 0 {
		t.indexSID = t.bodySID // An index and an essence container cannot have the same number.
	}
	d.addSet(setIndexSegment, &indexSegment{
		unitSize: uint32(size), duration: uint64(s.Duration), editRate: s.TimeBase.Inverse(), indexSID: t.indexSID, bodySID: p.bodySID,
	})
}
