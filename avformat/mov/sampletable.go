// Tables with the positions and the times of the samples
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// tableTrack returns the track to which a table belongs. It is nil if the table is not in a track.
//
// Parameters:
//   - a: the atom with the table.
func (d *demuxer) tableTrack(a atom) *track {
	if d.present < 0 {
		d.warn("%s outside TRAK", strings.ToUpper(a.kind))
		return nil
	}
	return d.last()
}

// complete returns the error for a table that the file does not contain fully, or nil.
//
// Parameters:
//   - a: the atom with the table.
func (d *demuxer) complete(a atom) error {
	if !d.r.EOF() {
		return nil
	}
	d.warn("reached eof, corrupted %s atom", strings.ToUpper(a.kind))
	return io.ErrUnexpectedEOF
}

// readNumbers reads a table of numbers with 32 bits.
//
// Parameters:
//   - count: the number of elements.
func readNumbers[T int32 | uint32](d *demuxer, count int) []T {
	var numbers []T
	d.entries(count, 4, func(entry []byte) { numbers = append(numbers, T(binary.BigEndian.Uint32(entry))) })
	return numbers
}

// readChunkOffsets reads the positions of the chunks.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readChunkOffsets(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	width := 4
	if a.kind == "co64" {
		width = 8
	}
	count := int(min(int64(d.r.Big32()), max(0, (a.size-8)/int64(width))))
	if count == 0 {
		return nil
	}
	if t.chunks != nil {
		d.warn("Ignoring duplicated STCO atom")
		return nil
	}
	d.entries(count, width, func(entry []byte) {
		if width == 4 {
			t.chunks = append(t.chunks, int64(binary.BigEndian.Uint32(entry)))
			return
		}
		position := int64(binary.BigEndian.Uint64(entry))
		if position < 0 {
			d.warn("Impossible chunk_offset")
			position = 0
		}
		t.chunks = append(t.chunks, position)
	})
	t.chunkCount = len(t.chunks)
	return d.complete(a)
}

// readSampleToChunk reads the number of samples in each chunk.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readSampleToChunk(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	count := int64(d.r.Big32())
	if count*12+4 > a.size {
		return damaged("the table of the samples in each chunk is too long")
	}
	if count == 0 {
		return nil
	}
	if t.runs != nil {
		d.warn("Ignoring duplicated STSC atom")
		return nil
	}
	number := func(b []byte) int { return int(int32(binary.BigEndian.Uint32(b))) }
	d.entries(int(count), 12, func(entry []byte) {
		t.runs = append(t.runs, chunkRun{first: number(entry), samples: number(entry[4:]), description: number(entry[8:])})
	})
	t.runs = d.repairRuns(t.runs)
	return d.complete(a)
}

// repairRuns replaces the elements that are not correct in a table of chunks. The first chunks must increase, and all other
// numbers must be positive.
//
// Parameters:
//   - runs: the table.
func (d *demuxer) repairRuns(runs []chunkRun) []chunkRun {
	for i := len(runs) - 1; i >= 0; i-- {
		e, last, least := &runs[i], i == len(runs)-1, i+1
		if (last || e.first < runs[i+1].first) && (i == 0 || e.first > runs[i-1].first) &&
			e.first >= least && e.samples >= 1 && e.description >= 1 {
			continue
		}
		d.warn("STSC entry %d is invalid (first=%d count=%d id=%d)", i, e.first, e.samples, e.description)
		switch {
		case !last: // Use the values of the next element, which is correct.
			*e = runs[i+1]
			e.first--
		case e.samples == 0 && i > 0:
			runs = runs[:i]
		default:
			e.first = max(e.first, least)
			if i > 0 && e.first <= runs[i-1].first {
				e.first = min(runs[i-1].first+1, math.MaxInt32)
			}
			e.samples, e.description = max(e.samples, 1), max(e.description, 1)
		}
	}
	return runs
}

// chunksIn returns the number of chunks that an element of the table describes.
//
// Parameters:
//   - i: the position of the element.
func (t *track) chunksIn(i int) int {
	if i+1 < len(t.runs) {
		return t.runs[i+1].first - t.runs[i].first
	}
	return max(t.chunkCount-(t.runs[i].first-1), 0)
}

// samplesIn returns the number of samples that an element of the table describes.
//
// Parameters:
//   - i: the position of the element.
func (t *track) samplesIn(i int) int { return t.runs[i].samples * t.chunksIn(i) }

// readKeyFrames reads the numbers of the key frames.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readKeyFrames(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	count := int(d.r.Big32())
	if count == 0 {
		t.keysMissing = true
		if s := t.stream; s.Parsing == avformat.ParseNone && s.Type == avcodec.Video {
			s.Parsing = avformat.ParseHeaders
		}
		return nil
	}
	if t.keys != nil {
		d.warn("Duplicated STSS atom")
	}
	t.keys = readNumbers[int32](d, count)
	return d.complete(a)
}

// readPartialKeyFrames reads the numbers of the frames after which a decoder can show only a part of the next frames.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readPartialKeyFrames(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	if t.partialKeys != nil {
		d.warn("Duplicated STPS atom")
	}
	t.partialKeys = readNumbers[uint32](d, int(d.r.Big32()))
	return d.complete(a)
}

// readSampleSizes reads the sizes of the samples.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readSampleSizes(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	bits := 32
	if a.kind == "stsz" {
		t.fixedSize = d.r.Big32()
		if t.sampleSize == 0 { // The size from the sample description has priority.
			t.sampleSize = t.fixedSize
		}
	} else {
		t.fixedSize = 0
		bits = int(d.r.Big32() & 0xFF)
	}
	t.sampleCount = d.r.Big32()
	if t.fixedSize != 0 {
		return nil
	}
	if bits != 4 && bits != 8 && bits != 16 && bits != 32 {
		return damaged("Invalid sample field size %d", bits)
	}
	count := int(t.sampleCount)
	if count == 0 {
		return nil
	}
	if count >= (math.MaxInt32-4-8*64)/bits {
		return damaged("the table of the sample sizes is too long")
	}
	if t.sizes != nil {
		d.warn("Duplicated STSZ atom")
	}
	t.sampleCount, t.sizes = 0, nil
	table, err := d.bytes(int64(count*bits+4) >> 3)
	if err != nil {
		d.warn("STSZ atom truncated")
		return nil
	}
	t.sizes = make([]uint32, count)
	for i := range t.sizes {
		switch bits {
		case 4:
			t.sizes[i] = uint32(table[i/2]>>(4*(1-i%2))) & 15
		case 8:
			t.sizes[i] = uint32(table[i])
		case 16:
			t.sizes[i] = uint32(binary.BigEndian.Uint16(table[2*i:]))
		default:
			t.sizes[i] = binary.BigEndian.Uint32(table[4*i:])
		}
		t.dataSize += int64(t.sizes[i])
	}
	t.sampleCount = uint32(count)
	return nil
}

// readDurations reads the durations of the samples in the order of decoding.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDurations(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	s := t.stream
	d.readVersion()
	count := int(d.r.Big32())
	if t.durations != nil {
		d.warn("Duplicated STTS atom")
		t.durations = nil
	}
	if count >= math.MaxInt32/8 {
		return damaged("the table of the durations is too long")
	}

	// Some programs write negative durations to correct the time. The time in the file is then after the correct time, and the
	// next samples must be shorter.
	var total, samples, present, corrected int64
	d.entries(count, 8, func(entry []byte) {
		run := durationRun{binary.BigEndian.Uint32(entry), binary.BigEndian.Uint32(entry[4:])}
		n := int64(run.count)
		if run.duration > d.options.longestDuration {
			d.warn("Too large sample offset %d in stts entry %d with count %d in st:%d. Clipping to 1.",
				run.duration, len(t.durations), run.count, s.Index)
			change := int64(1)
			if negative := int32(run.duration); negative < 0 {
				change = int64(negative)
			}
			run.duration = 1
			corrected = avutil.AddSaturated(corrected, change*n)
		} else {
			corrected += int64(run.duration) * n
		}
		present += int64(run.duration) * n
		if present > corrected {
			drift := avutil.AddSaturated(present, -corrected) / max(n, 1)
			correction := run.duration - 1
			if int64(run.duration) > drift {
				correction = uint32(drift)
			}
			present -= int64(correction) * n
			run.duration -= correction
		}
		total += int64(run.duration) * n
		samples += n
		t.durations = append(t.durations, run)
	})
	if total > 0 && total <= math.MaxInt64-t.countedTime && samples <= math.MaxInt32-int64(t.counted) {
		t.countedTime += total
		t.counted += int(samples)
	}
	if err := d.complete(a); err != nil {
		return err
	}

	// FFmpeg gives these values to the last stream of the track, and then replaces them with the values of the first stream.
	replaced := t.immersive != nil && len(t.immersive.streams) > 1
	if !replaced {
		s.Frames = samples
	}
	if total != 0 && !replaced {
		s.Duration = min(s.Duration, total)
	} else if total == 0 && len(t.durations) != 0 && s.Type == avcodec.Data {
		// Such samples have the same time as the first sample of the other streams, thus the program would seek for each packet.
		d.warn("All samples in data stream index:id [%d:%d] have zero duration, stream set to be discarded by default. "+
			"Override using AVStream->discard or -discard for ffmpeg command.", s.Index, t.id)
		s.Discard = avcodec.DiscardAll
	}
	t.endTime = total
	return nil
}

// readTimeOffsets reads the differences between the presentation times and the decoding times.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTimeOffsets(a atom) error {
	t := d.tableTrack(a)
	if t == nil {
		return nil
	}
	d.readVersion()
	count := int(d.r.Big32())
	if count == 0 {
		return nil
	}
	t.offsets = nil
	i := 0
	d.entries(count, 8, func(entry []byte) {
		n, offset := int32(binary.BigEndian.Uint32(entry)), int32(binary.BigEndian.Uint32(entry[4:]))
		if n > 0 {
			t.offsets = append(t.offsets, offsetRun{uint32(n), offset})
			// Some files have incorrect values in the last two elements.
			if i+2 < count {
				t.shiftTimes(offset)
			}
		}
		i++
	})
	return d.complete(a)
}

// shiftTimes makes sure that the presentation time of a sample is not before its decoding time.
//
// Parameters:
//   - offset: the difference between the two times in the file.
func (t *track) shiftTimes(offset int32) {
	if offset < 0 {
		t.dtsShift = max(t.dtsShift, min(-int64(offset), math.MaxInt32))
	}
}

// readDependencies reads which samples other samples need.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDependencies(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	d.readVersion()
	if t.dependencies != nil {
		d.warn("Duplicated SDTP atom")
	}
	if a.size < 4 {
		return damaged("the table of the dependencies is too short")
	}
	t.dependencies = nil
	d.entries(int(a.size-4), 1, func(entry []byte) { t.dependencies = append(t.dependencies, entry[0]) })
	return nil
}

// readGroupDescriptions reads the types of the key frames. The program ignores groups for other purposes.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readGroupDescriptions(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	version, _ := d.readVersion()
	if d.r.Tag() != "sync" {
		return nil
	}
	usual := uint32(0)
	if version >= 1 {
		usual = d.r.Big32()
	}
	if version >= 2 {
		d.r.Skip(4)
	}
	count := int64(d.r.Big32())
	if count > a.size {
		return damaged("the table of the groups is too long")
	}
	t.syncTypes = nil
	for range count {
		if d.r.EOF() {
			break
		}
		length := usual
		if version >= 1 && usual == 0 {
			length = d.r.Big32()
		}
		t.syncTypes = append(t.syncTypes, d.r.Byte()&0x3F)
		d.r.Skip(int64(length - 1))
	}
	return d.complete(a)
}

// readGroups reads to which groups the samples belong.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readGroups(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	version, _ := d.readVersion()
	var table *[]groupRun
	switch kind := d.r.Tag(); kind {
	case "rap ":
		table = &t.randomGroups
	case "sync":
		table = &t.syncGroups
	default:
		return nil
	}
	if version == 1 {
		d.r.Skip(4)
	}
	count := int(d.r.Big32())
	if count == 0 {
		return nil
	}
	if *table != nil {
		d.warn("Duplicated SBGP atom")
		*table = nil
	}
	d.entries(count, 8, func(entry []byte) {
		*table = append(*table, groupRun{binary.BigEndian.Uint32(entry), binary.BigEndian.Uint32(entry[4:])})
	})
	return d.complete(a)
}
