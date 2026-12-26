// List of the samples of a track, and edit lists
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
	"cmp"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// largestSample is the largest permitted size of a sample.
const largestSample = 0x3FFFFFFF

// sampleRange is a list of samples that follow each other. The end is after the last sample.
type sampleRange struct{ start, end int }

// entryLimit returns the largest number of samples for a track. Each sample has a minimum of one byte in a correct file.
// Without the limit, a small damaged file could use all memory.
//
// Parameters:
//   - t: the track.
func (d *demuxer) entryLimit(t *track) int {
	const most = 1 << 26
	if size := d.in.Reader.Size(); size >= 0 && !d.options.externalFiles {
		return int(min(size+1<<16, most))
	}
	const constant = 1 << 22 // The limit if the file does not contain the size of each sample.
	return max(len(t.sizes), constant)
}

// buildIndex makes the list of the samples from the tables of a track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) buildIndex(t *track) {
	s := t.stream
	t.findOpenKeys(d.entryLimit(t))
	time := d.applySimpleEdits(t)

	// Old files with uncompressed audio have one entry with the duration 1 for all samples.
	if s.Type == avcodec.Audio && len(t.durations) == 1 && t.durations[0].duration == 1 {
		if t.chunkCount == 0 || !d.listBlocks(t, time) || t.sampleCount == 0 {
			return
		}
		t.durations = nil
		t.mergeTimes(d.entryLimit(t))
	} else if t.sampleCount == 0 {
		return
	} else {
		t.mergeTimes(d.entryLimit(t))
		if !d.listSamples(t, time-t.dtsShift) {
			return
		}
	}
	if d.fullEdits && !d.options.ignoreEdits {
		d.applyEdits(t)
	}

	if s.Start == avutil.NoTimestamp && s.Type == avcodec.Video && len(s.Entries) > 0 {
		s.Start = avutil.AddSaturated(s.Entries[0].Time, t.dtsShift)
		if len(t.times) != 0 {
			s.Start = avutil.AddSaturated(s.Start, int64(t.times[0].offset))
		}
	}
	t.findDelay()
}

// findOpenKeys finds the key frames of an HEVC stream after which some frames need the frames before.
//
// Parameters:
//   - limit: the largest number of samples.
func (t *track) findOpenKeys(limit int) {
	const cleanRandomAccess = 21 // The type of the NAL unit.
	if t.stream.ID != avcodec.HEVC || len(t.syncGroups) == 0 {
		return
	}
	t.leadOffsets = nil
	for _, run := range t.offsets {
		for range min(int(run.count), limit-len(t.leadOffsets)) {
			t.leadOffsets = append(t.leadOffsets, run.offset)
		}
	}
	group := slices.Index(t.syncTypes, cleanRandomAccess) + 1
	if group == 0 {
		return
	}
	t.openKeys = nil
	sample := 0
	for _, run := range t.syncGroups {
		if run.group == uint32(group) {
			t.openKeys = append(t.openKeys, sampleRange{sample, sample + int(run.count)})
		}
		sample += int(run.count)
	}
	t.shortest = math.MaxUint32
	for _, run := range t.durations {
		t.shortest = min(t.shortest, run.duration)
	}
}

// applySimpleEdits finds the start of the media in the edit list of a track. If the full edit lists do not operate, the
// function returns the decoding time of the first sample.
//
// Parameters:
//   - t: the track.
func (d *demuxer) applySimpleEdits(t *track) int64 {
	if len(t.edits) == 0 {
		return 0
	}
	first, several := 0, false
	var empty, start int64
	for i, e := range t.edits {
		switch {
		case i == 0 && e.time == -1: // The stream starts later than the file.
			empty, first = e.duration, 1
		case i == first && e.time >= 0:
			start = e.time
		default:
			several = true
		}
	}
	if several && !d.fullEdits {
		if d.simpleEdits {
			d.warn("multiple edit list entries, not supported in fragmented MP4 files")
		} else {
			d.warn("multiple edit list entries, Use -advanced_editlist to correctly decode otherwise a/v desync might occur")
		}
	}
	time := int64(0)
	if (empty != 0 || start != 0) && d.timeScale > 0 {
		if empty != 0 {
			empty = avutil.Rescale(empty, int64(t.timeScale), int64(d.timeScale), avutil.RoundNearest)
		}
		t.timeOffset, t.minimumPTS = start-empty, start
		if !d.fullEdits {
			time = -max(t.timeOffset, -math.MaxInt64)
		}
	}
	if s := t.stream; !several && !d.fullEdits && s.ID == avcodec.AAC && start > 0 {
		s.InitialPadding = int(avutil.RescaleTime(start, s.TimeBase, avutil.Rational{Num: 1, Den: s.SampleRate}))
	}
	return time
}

// mergeTimes makes one table with the durations and the time offsets that has one element for each sample.
//
// Parameters:
//   - limit: the largest number of samples.
func (t *track) mergeTimes(limit int) {
	t.hasDurations, t.hasOffsets = len(t.durations) != 0, len(t.offsets) != 0
	limit = min(limit, int(t.sampleCount))
	i := 0
	// element returns the next element of the table. It is nil at the limit.
	element := func() *sampleTime {
		if i == limit {
			return nil
		}
		if i == len(t.times) {
			t.times = append(t.times, sampleTime{})
		}
		i++
		return &t.times[i-1]
	}
	for _, run := range t.offsets {
		for range run.count {
			e := element()
			if e == nil {
				break
			}
			e.offset = run.offset
		}
	}
	i = 0
	for _, run := range t.durations {
		for range run.count {
			e := element()
			if e == nil {
				break
			}
			e.duration = run.duration
		}
	}
}

// keyFinder tells which samples are key frames.
type keyFinder struct {
	t       *track
	shift   int64 // 1 if the numbers of the samples in the tables start at 1, and not at 0.
	key     int   // The positions in the three tables.
	partial int
	group   int
	member  uint32 // The number of samples of the present group that the finder passed.
}

// next tells if the next sample is a key frame.
//
// Parameters:
//   - sample: the number of the sample.
func (f *keyFinder) next(sample int) (key bool) {
	t := f.t
	number := int64(sample) + f.shift
	switch {
	case !t.keysMissing && len(t.keys) == 0:
		key = true
	case !t.keysMissing && number == int64(uint32(t.keys[f.key])):
		key = true
		f.key = min(f.key+1, len(t.keys)-1)
	case len(t.partialKeys) != 0 && number == int64(t.partialKeys[f.partial]):
		key = true
		f.partial = min(f.partial+1, len(t.partialKeys)-1)
	}
	if f.group < len(t.randomGroups) {
		g := &t.randomGroups[f.group]
		key = key || g.group > 0
		if f.member++; f.member == g.count {
			f.member = 0
			f.group++
		}
	}
	if t.keysMissing && len(t.partialKeys) == 0 && len(t.randomGroups) == 0 {
		key = key || t.stream.Type == avcodec.Audio || sample == 0
	}
	return key
}

// listSamples adds each sample to the index of a track.
//
// Parameters:
//   - t: the track.
//   - time: the decoding time of the first sample.
//
// The result is false if the tables are not correct. Then the index contains only the first samples.
func (d *demuxer) listSamples(t *track, time int64) bool {
	s := t.stream
	if len(s.Entries) != 0 {
		return false
	}
	limit := d.entryLimit(t)
	finder := keyFinder{t: t}
	if len(t.keys) != 0 && t.keys[0] > 0 || len(t.partialKeys) != 0 && t.partialKeys[0] > 0 {
		finder.shift = 1
	}
	s.Entries = make(avformat.Index, 0, min(limit, int(t.sampleCount)))
	var sample, distance, total, run int
	for i, position := range t.chunks {
		for run+1 < len(t.runs) && i+1 == t.runs[run+1].first {
			run++
		}
		next := int64(math.MaxInt64)
		if i+1 < len(t.chunks) {
			next = t.chunks[i+1]
		}
		d.fixSampleSize(t, int64(t.runs[run].samples), next-position)

		for range t.runs[run].samples {
			if sample >= int(t.sampleCount) || sample >= limit {
				d.warn("wrong sample count")
				return false
			}
			key := finder.next(sample)
			if key {
				distance = 0
			}
			size := int(t.fixedSize)
			if size == 0 {
				size = int(t.sizes[sample])
			}
			if position > math.MaxInt64-int64(size) {
				d.warn("Current offset %d or sample size %d is too large", position, size)
				return false
			}
			if t.onlyFormat == -1 || t.runs[run].description-1 == t.onlyFormat {
				if size > largestSample {
					d.warn("Sample size %d is too large", size)
					return false
				}
				s.Entries = append(s.Entries,
					avformat.IndexEntry{Position: position, Time: time, Size: size, Distance: distance, Key: key})
				if s.Type == avcodec.Video && len(s.Entries) < 100 {
					s.AddFrameTime(time)
				}
			}
			position += int64(size)
			total += size
			duration := int64(0)
			if len(t.times) != 0 {
				duration = int64(t.times[min(sample, len(t.times)-1)].duration)
			}
			if time > math.MaxInt64-duration {
				return false
			}
			time += duration
			distance++
			sample++
		}
	}
	if s.Duration > 0 {
		s.BitRate = int64(uint64(total) * 8 * uint64(t.timeScale) / uint64(s.Duration))
	}
	return true
}

// fixSampleSize corrects the constant size of the samples if the sample description has a different size.
//
// Parameters:
//   - t: the track.
//   - samples: the number of samples in the present chunk.
//   - space: the number of bytes between the present chunk and the next one.
func (d *demuxer) fixSampleSize(t *track, samples, space int64) {
	switch {
	case space > 0 && t.sampleSize > 0 && t.sampleSize < t.fixedSize && samples*int64(t.fixedSize) > space:
		d.warn("STSZ sample size %d invalid (too large), ignoring", t.fixedSize)
	case t.fixedSize > 0 && t.fixedSize < t.sampleSize:
		d.warn("STSZ sample size %d invalid (too small), ignoring", t.fixedSize)
	default:
		return
	}
	t.fixedSize = t.sampleSize
}

// blockSize returns the largest number of samples for one packet of uncompressed audio.
func (t *track) blockSize() int {
	const usual = 1024
	frame := int(t.samplesPerFrame)
	switch {
	case frame >= 160: // GSM
		return frame
	case frame > 1:
		return usual / frame * frame
	}
	return usual
}

// listBlocks adds groups of samples to the index of an audio track. Each sample in the file has the duration 1.
//
// Parameters:
//   - t: the track.
//   - time: the time of the first sample.
//
// The result is false if the tables are not correct.
func (d *demuxer) listBlocks(t *track, time int64) bool {
	frame, block := int(t.samplesPerFrame), t.blockSize()
	total := 0
	for i, run := range t.runs {
		if i != len(t.runs)-1 && frame != 0 && run.samples%frame != 0 {
			d.warn("error unaligned chunk")
			return false
		}
		count := (run.samples + block - 1) / block
		if frame >= 160 {
			count = run.samples / block
		}
		total += t.chunksIn(i) * count
	}
	if total >= math.MaxUint32/32 {
		return false
	}
	total = min(total, d.entryLimit(t))

	s := t.stream
	run := 0
	for i, position := range t.chunks {
		if run+1 < len(t.runs) && i+1 == t.runs[run+1].first {
			run++
		}
		for left := t.runs[run].samples; left > 0; {
			if frame > 1 && t.bytesPerFrame == 0 {
				d.warn("Zero bytes per frame, but %d samples per frame", frame)
				return false
			}
			samples := min(block, left)
			size := samples * int(t.sampleSize)
			switch {
			case frame >= 160:
				samples, size = frame, int(t.bytesPerFrame)
			case frame > 1:
				size = samples / frame * int(t.bytesPerFrame)
			}
			if len(s.Entries) >= total {
				d.warn("wrong chunk count %d", total)
				return false
			}
			if size > largestSample {
				d.warn("Sample size %d is too large", size)
				return false
			}
			s.Entries = append(s.Entries, avformat.IndexEntry{Position: position, Time: time, Size: size, Key: true})
			position += int64(size)
			if time > math.MaxInt64-int64(samples) {
				return false
			}
			time += int64(samples)
			left -= samples
		}
	}
	return true
}

// searchFrame finds the frame at which a decoder must start to show a time.
//
// Parameters:
//   - t: the track.
//   - index, times: the samples before the function applyEdits changes them.
//   - time: the presentation time.
//   - flags: SeekAny if the frame can be other than a key frame.
//
// The result is the number of the frame, or -1.
func (t *track) searchFrame(index avformat.Index, times []sampleTime, time int64, flags avformat.SeekFlags) int {
	time -= t.dtsShift
	found := index.Search(time, flags|avformat.SeekBackward)
	if found < 0 {
		return -1
	}
	for i := found; i > 0 && index[i].Time == index[i-1].Time; i-- {
		if flags&avformat.SeekAny != 0 || index[i-1].Key {
			found = i - 1
		}
	}
	// The index has decoding times. Thus find a key frame that also has an earlier presentation time.
	if t.hasOffsets {
		for found >= 0 && found < len(times) &&
			(!index[found].Key || index[found].Time+int64(times[found].offset) > time) {
			found--
		}
	}
	return found
}

// editor changes the index of a track so that it contains only the samples in the edit list, and the samples that are
// necessary to decode them.
type editor struct {
	d     *demuxer
	t     *track
	old   avformat.Index
	times []sampleTime // The times of the samples in the old index.
	next  int          // The number of samples that the program added.
	limit int          // The largest number of samples in the new index.
	skip  int64        // The number of audio samples to remove at the start.
	ended bool         // The new index has too many samples.
}

// applyEdits changes the index of a track as its edit list tells.
//
// Parameters:
//   - t: the track.
func (d *demuxer) applyEdits(t *track) {
	s := t.stream
	if len(t.edits) == 0 || len(s.Entries) == 0 || d.timeScale <= 0 {
		return
	}
	e := editor{d: d, t: t, old: s.Entries, times: t.times, limit: len(s.Entries)*16 + 1<<16}
	s.Entries, t.times, t.ranges = nil, nil, nil
	t.minimumPTS = -1

	start := -t.dtsShift
	end := start
	empty := int64(0) // The duration of the empty edits before the first edit with media.
	parts := 0
	for i, part := range t.edits {
		part.duration = avutil.Rescale(part.duration, int64(t.timeScale), int64(d.timeScale), avutil.RoundNearest)
		if part.duration < 0 || part.time > math.MaxInt64-part.duration {
			part.duration = 0
		}
		time := end
		if end = avutil.AddSaturated(end, part.duration); end == math.MaxInt64 {
			d.warn("Cannot calculate dts entry length with duration %d", part.duration)
			break
		}
		if part.time == -1 {
			if parts == 0 {
				empty += part.duration
			}
			continue
		}
		parts++
		if e.add(part, i+1, time, parts == 1); e.ended {
			break
		}
	}

	if !t.hasOffsets {
		// FFmpeg does not apply the edit list to the durations if the file does not give the presentation times. They always
		// start with the duration of the first sample in the file.
		t.times = e.times[:min(e.next, len(e.times))]
	}
	t.minimumPTS -= empty
	if s.Type == avcodec.Video && t.minimumPTS > 0 { // The first presentation time must be zero.
		for i := range s.Entries {
			s.Entries[i].Time -= t.minimumPTS
		}
	}
	s.Start = empty
	s.Duration = min(s.Duration, end-start)
	s.InitialPadding = int(e.skip)
	s.SkipSamples(s.InitialPadding)
}

// add adds the samples for one part of the edit list to the index.
//
// Parameters:
//   - part: the part, with its duration in the time base of the track.
//   - number: the number of the part.
//   - time: the decoding time for the first sample of the part.
//   - first: the part is the first one with media.
func (e *editor) add(part edit, number int, time int64, first bool) {
	d, t, s := e.d, e.t, e.t.stream
	audio := s.Type == avcodec.Audio
	trims := audio && first
	if trims {
		e.skip = 0
	}
	search := part.time
	if audio {
		// Some audio decoders need the samples before a position. One second is sufficient.
		search = max(avutil.AddSaturated(search, -int64(t.timeScale)), e.old[0].Time)
	}
	i := t.searchFrame(e.old, e.times, search, 0)
	if i < 0 {
		d.warn("st: %d edit list: %d Missing key frame while searching for timestamp: %d", s.Index, number, search)
		if i = t.searchFrame(e.old, e.times, search, avformat.SeekAny); i < 0 {
			d.warn("st: %d edit list %d Cannot find an index entry before timestamp: %d.", s.Index, number, search)
			i = 0
		}
	}

	started, keyAfter := false, false
	var dropped []int64 // The durations of the frames before the start of the part.
	// start gives increasing times to the frames before the part. The next frame has the present time.
	start := func() {
		started = true
		before := time
		for j := range dropped {
			before -= dropped[len(dropped)-1-j]
			s.Entries[len(s.Entries)-1-j].Time = before
		}
		dropped = nil
	}
	for ; i < len(e.old); i++ {
		if len(s.Entries) >= e.limit {
			d.warn("Edit list expands the sample index beyond %d entries", e.limit)
			e.ended = true
			return
		}
		entry, offset, duration := e.old[i], int64(0), part.duration
		if i+1 < len(e.old) {
			duration = e.old[i+1].Time - entry.Time
		}
		if t.hasOffsets && i < len(e.times) {
			offset = int64(e.times[i].offset)
			t.times = append(t.times, e.times[i])
		}
		shown := entry.Time + t.dtsShift + offset

		switch {
		case shown >= part.time && shown < part.time+part.duration:
			corrected := time + offset + t.dtsShift
			if t.minimumPTS >= 0 {
				corrected = min(corrected, t.minimumPTS)
			}
			t.minimumPTS = corrected
			if !started {
				start()
			}
		case trims && s.ID != avcodec.Vorbis && shown < part.time && shown+duration > part.time:
			// The part starts in this packet. The program removes the samples before the part after decoding.
			skipped := part.time - shown
			e.skip += skipped
			time -= skipped
			if !started {
				start()
			}
		default:
			entry.Discard = true
			if !started {
				dropped = append(dropped, duration)
				if trims && s.ID != avcodec.Vorbis {
					e.skip += duration
				}
			}
		}

		entry.Time = time
		s.Entries = append(s.Entries, entry)
		if last := len(t.ranges) - 1; last < 0 || t.ranges[last].end != i {
			t.ranges = append(t.ranges, sampleRange{i, i + 1})
		} else {
			t.ranges[last].end++
		}
		if started {
			time += duration
		}

		e.next++

		if shown+duration >= part.time+part.duration && (entry.Key || audio) {
			// Frames that belong to the part can also follow the first key frame after it. Thus wait for a second key frame.
			if !t.hasOffsets || audio || keyAfter {
				return
			}
			keyAfter = true
		}
	}
}

// original returns the number of a sample in the tables of the file.
//
// Parameters:
//   - sample: the position in the index, which the edit list can change.
func (t *track) original(sample int) int {
	for _, r := range t.ranges {
		if sample < r.end-r.start {
			return r.start + sample
		}
		sample -= r.end - r.start
	}
	return sample
}

// findDelay finds how many H.264 frames a decoder must keep to put the frames in the order of their presentation times.
func (t *track) findDelay() {
	const longest = 16
	s := t.stream
	if s.VideoDelay > 0 || !t.hasOffsets || s.ID != avcodec.H264 {
		return
	}
	// The window contains the largest times in increasing order. The number of times that are larger than the time of a new
	// frame is the number of frames before which a decoder must show it.
	var window [longest + 1]int64
	for i := range window {
		window[i] = math.MinInt64
	}
	s.VideoDelay = 0
	for i := range min(len(s.Entries), len(t.times)) {
		time := s.Entries[i].Time + int64(t.times[i].offset)
		later := 0
		for ; later < longest && time < window[longest-later]; later++ {
		}
		at := longest - later
		copy(window[:at], window[1:at+1])
		window[at] = time
		s.VideoDelay = max(s.VideoDelay, later)
	}
}

// updateDurations calculates the durations of video frames from their presentation times. The durations in the file are in
// the order of decoding, which is different if the frame rate changes.
func (t *track) updateDurations() {
	s := t.stream
	index := s.Entries
	if s.Type != avcodec.Video || !t.hasOffsets || len(t.durations) < 2 || len(index) < 2 || len(index) != len(t.times) {
		return
	}
	type frame struct {
		number int
		time   int64
	}
	frames := make([]frame, len(index))
	for i := range frames {
		offset := t.dtsShift + int64(t.times[i].offset)
		time := index[i].Time + offset
		if index[i].Time == avutil.NoTimestamp || time != avutil.AddSaturated(index[i].Time, offset) {
			return
		}
		frames[i] = frame{i, time}
	}
	slices.SortFunc(frames, func(a, b frame) int { return cmp.Compare(a.time, b.time) })
	times := slices.Clone(t.times)
	for i, f := range frames[:len(frames)-1] {
		duration := uint64(frames[i+1].time) - uint64(f.time)
		if duration == 0 || duration > math.MaxUint32 {
			return
		}
		times[f.number].duration = uint32(duration)
	}
	t.times = times
}
