// The index of AVI files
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

// Ported to Go from libavformat/avidec.c in FFmpeg 9.1.

package avi

import (
	"math"
	"math/big"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// maxDepth is the largest number of OpenDML indexes that can contain an index.
const maxDepth = 1000

// indexReader reads the index.
type indexReader struct {
	*demuxer

	separated bool // The index or the header shows that the packets of the streams are not near to each other.

	// These fields find an index that refers to itself.
	depth    int
	used     int64 // The number of bytes that the demuxer read from all indexes.
	farthest int64
}

// readODML reads an OpenDML index, and all indexes to which it refers.
//
// Parameters:
//   - depth: the number of indexes that contain this one.
func (x *indexReader) readODML(depth int) error {
	r := x.in.Reader
	words := x.little16()
	subtype, kind := r.Byte(), r.Byte()
	count, chunk, base := int32(x.little32()), r.Tag(), int64(x.little32())|int64(x.little32())<<32
	const listOfIndexes = 0
	n := (int(chunk[0])-'0')*10 + int(chunk[1]) - '0'
	if n < 0 || n >= len(x.streams) || subtype != 0 || count < 0 {
		return avutil.ErrInvalidData
	}
	s := x.streams[n]
	r.Skip(4)
	if kind > 1 || kind == 1 && words != 2 {
		return avutil.ErrInvalidData
	}
	if x.size > 0 && base >= x.size {
		x.in.Warn("ODML index invalid")
		// Some programs write the low half of the position two times.
		low := base & math.MaxUint32
		if base>>32 != low || low >= x.size || x.size > math.MaxUint32 {
			return avutil.ErrInvalidData
		}
		base = low
	}
	last := int64(-1)
	for range count {
		// If the demuxer read more bytes than there are, it read some of them more than one time.
		if x.farthest = max(x.farthest, r.Tell()); x.used > x.farthest {
			return avutil.ErrInvalidData
		}
		if kind == listOfIndexes {
			if err := x.readNested(depth); err != nil {
				return err
			}
			continue
		}
		position, size := int64(x.little32())+base-8, x.little32()
		x.used += 8
		if r.EOF() {
			return avutil.ErrInvalidData
		}
		key, length := size>>31 == 0, int(size&math.MaxInt32)
		if last == position || position == base-8 {
			x.separated = true
		}
		if last != position && length != 0 {
			s.AddEntry(avformat.IndexEntry{Position: position, Time: s.length, Size: length, Key: key})
		}
		s.length += s.duration(length)
		last = position
	}
	x.indexLoaded = 2
	return nil
}

// readNested reads one entry of a list of indexes, and the index to which it refers. Refer to [indexReader.readODML].
func (x *indexReader) readNested(depth int) error {
	r := x.in.Reader
	x.used += 16
	at := int64(x.little32()) | int64(x.little32())<<32
	r.Skip(8) // The size and the duration.
	if r.EOF() || at > math.MaxInt64-8 {
		return avutil.ErrInvalidData
	}
	if depth > maxDepth {
		x.in.Warn("Too deeply nested ODML indexes")
		return avutil.ErrInvalidData
	}
	back := r.Tell()
	if err := r.SeekTo(at + 8); err != nil {
		return err
	}
	err := x.readODML(depth + 1)
	if err := r.SeekTo(back); err != nil {
		return err
	}
	return err
}

// loadIndex reads the index after the packets, and more metadata.
func (d *demuxer) loadIndex() {
	r := d.in.Reader
	defer r.SeekTo(r.Tell())
	if r.SeekTo(d.listEnd) != nil {
		return
	}
	for found := false; ; {
		name, size := r.Tag(), d.little32()
		if r.EOF() {
			return
		}
		next := r.Tell() + int64(size) + int64(size&1)
		switch {
		case name == "idx1" && d.index.readOld(int64(size)):
			d.indexLoaded, found = 2, true
		case name == "LIST":
			if size < 4 {
				d.in.Warn("Invalid size LIST in index")
				return
			}
			if r.Tag() == "INFO" {
				riff.ReadInfo(d.in, int64(size)-4)
			}
		case found:
			return
		}
		if r.SeekTo(next) != nil {
			return
		}
	}
}

// readOld reads an index that is not from OpenDML.
//
// Parameters:
//   - size: the number of bytes.
//
// The result is false if the index is not complete.
func (x *indexReader) readOld(size int64) bool {
	r, count := x.in.Reader, int32(size)/16
	if count <= 0 {
		return false
	}
	// The positions are relative to the start of the list, or to the start of the file. The first packet shows which.
	start, first, offset := r.Tell(), int64(0), int64(0)
	r.SeekTo(x.listStart + 4)
	if x.findChunk(true) == nil {
		first = r.Tell() - 8
	}
	x.current = -1
	r.SeekTo(start)
	if len(x.in.Streams) == 1 && tagText(x.in.Streams[0].Tag) == "MMES" {
		first, offset = 0, x.listStart
	}

	last, lastAdded := int64(-1), uint32(math.MaxUint32)
	isFirst, anyKey := true, false
	for range count {
		if r.EOF() {
			return false
		}
		const keyFlag = 0x10
		name, key := r.Tag(), x.little32()&keyFlag != 0
		position, length := int64(x.little32()), int(int32(x.little32()))
		n := (int(name[0])-'0')*10 + int(name[1]) - '0'
		if n < 0 || n >= len(x.streams) || name[2:] == "pc" {
			continue
		}
		s := x.streams[n]
		if isFirst && first != 0 {
			if x.listStart+4 != position || position+500 > first {
				offset = first - position
			}
			isFirst = false
		}
		position += offset
		if last == position {
			x.separated = true
		}
		if position != int64(lastAdded) && length != 0 {
			s.AddEntry(avformat.IndexEntry{Position: position, Time: s.length, Size: length, Key: key})
			lastAdded = uint32(position)
		}
		s.length += s.duration(length)
		last = position
		anyKey = anyKey || key
	}
	if !anyKey {
		for _, s := range x.streams {
			if len(s.Entries) > 0 {
				s.Entries[0].Key = true
			}
		}
	}
	return true
}

// splitEntries replaces an entry that contains all samples of a stream with entries for small parts of it.
func (d *demuxer) splitEntries() {
	for _, s := range d.streams {
		if len(s.Entries) != 1 || s.sampleSize == 0 {
			continue
		}
		step := s.sampleSize
		for step < 1024 {
			step += step
		}
		all := s.Entries[0]
		for at := 0; at < all.Size; at += step {
			s.AddEntry(avformat.IndexEntry{Position: all.Position + int64(at), Time: all.Time + int64(at), Size: min(step, all.Size-at), Key: true})
		}
	}
}

// findBitRates calculates the bit rates of the streams from the index, if the index is for the full file.
func (d *demuxer) findBitRates() {
	total, farthest := int64(0), int64(0)
	sizes := make([]int64, len(d.streams))
	for i, s := range d.streams {
		for _, e := range s.Entries {
			sizes[i] += int64(e.Size)
		}
		if n := len(s.Entries); n > 0 {
			farthest = max(farthest, s.Entries[n-1].Position)
		}
		total += sizes[i]
	}
	if farthest < avutil.Rescale(d.realSize, 9, 10, avutil.RoundNearest) || total*9/10 > farthest || total < farthest*9/10 {
		return
	}
	for i, s := range d.streams {
		if len(s.Entries) < 2 || s.BitRate > 0 {
			continue
		}
		duration := s.Entries[len(s.Entries)-1].Time - s.Entries[0].Time
		// The products can have more than 64 bits.
		seconds := new(big.Int).Mul(big.NewInt(duration), big.NewInt(int64(s.TimeBase.Num)))
		bits := new(big.Int).Mul(big.NewInt(8*sizes[i]), big.NewInt(int64(s.TimeBase.Den)))
		bits.Add(bits, new(big.Int).Rsh(seconds, 1))
		if rate := bits.Quo(bits, seconds); rate.IsInt64() && rate.Int64() > 0 {
			s.BitRate = rate.Int64()
		}
	}
}

// areSeparated examines the index. The result is true if the packets of the streams are not near to each other.
func (d *demuxer) areSeparated() bool {
	r := d.in.Reader
	lastStart, firstEnd := int64(0), int64(math.MaxInt64)
	back := r.Tell()
	for i, s := range d.streams {
		n := len(s.Entries)
		if n == 0 {
			continue
		}
		if n >= 2 {
			r.SeekTo(s.Entries[0].Position)
			name, size := r.Tag(), d.little32()
			// The size in the index can include the header of the chunk. Then the times must come from the index.
			if streamNumber(name[0], name[1]) == i &&
				(s.Entries[0].Position+int64(size) > s.Entries[1].Position || size == uint32(s.Entries[0].Size)+8) {
				lastStart = math.MaxInt64
			}
		}
		lastStart = max(lastStart, s.Entries[0].Position)
		firstEnd = min(firstEnd, s.Entries[n-1].Position)
	}
	r.SeekTo(back)
	return lastStart > firstEnd || d.drifts()
}

// drifts tells if the difference between the streams is more than 2 seconds or more than 64 megabytes at any position.
func (d *demuxer) drifts() bool {
	next := make([]int, len(d.streams)) // The first entry of each stream after the present position.
	timeOf := func(s *stream, i int) int64 {
		return avutil.RescaleTime(s.Entries[i].Time/s.divisor(), s.TimeBase, avutil.Microseconds)
	}
	for position := int64(0); ; {
		nearest := int64(math.MaxInt64)
		earliest, latest, largest := int64(math.MaxInt64/2), int64(math.MinInt64/2), int64(0)
		for i, s := range d.streams {
			for next[i] < len(s.Entries) && s.Entries[next[i]].Position < position {
				next[i]++
			}
			if next[i] < len(s.Entries) {
				earliest = min(earliest, timeOf(s, next[i]))
				nearest = min(nearest, s.Entries[next[i]].Position)
			}
		}
		for i, s := range d.streams {
			if next[i] == 0 || earliest == math.MaxInt64/2 {
				continue
			}
			time := timeOf(s, next[i]-1)
			latest = max(latest, time)
			largest = max(largest, avutil.Rescale(avutil.AddSaturated(time, -earliest), s.BitRate, 1_000_000, avutil.RoundNearest))
		}
		if avutil.AddSaturated(latest, -earliest) > 2_000_000 || largest > 64<<20 {
			return true
		}
		if nearest == math.MaxInt64 {
			return false
		}
		position = nearest + 1
	}
}
