// Fragments of MP4 files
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
	"io"
	"math"
	"slices"
	"sort"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// none is the position of an element that does not exist.
const none = -1

// fragmentTrack is the information about one track in a fragment. The times are avutil.NoTimestamp if they are not known.
type fragmentTrack struct {
	id          int
	segmentTime int64 // The time from the index of the segments. The time base of the track is its unit.
	startTime   int64 // The time in the fragment.
	accessTime  int64 // The time from the index at the end of the file.
	nextTime    int64 // The time after the samples that the program read from the fragment.
	base        int   // The position of the first sample of the fragment in the index of the track, or none.
	entry       int   // The same for the last list of samples in the fragment.
	description int   // The number of the sample description, or none.
	encryption  *encryptionIndex
}

// time returns the best time for the start of the fragment.
func (f *fragmentTrack) time() int64 {
	if f.segmentTime != avutil.NoTimestamp {
		return f.segmentTime
	}
	if f.accessTime != avutil.NoTimestamp {
		return f.accessTime
	}
	return f.startTime
}

// fragmentItem is a known fragment.
type fragmentItem struct {
	position int64
	read     bool // The program read the header of the fragment.
	current  int  // The position of the track that the program reads, or none.
	tracks   []fragmentTrack
}

// track returns the information about a track, or nil.
//
// Parameters:
//   - id: the number of the track.
func (f *fragmentItem) track(id int) *fragmentTrack {
	for i := range f.tracks {
		if f.tracks[i].id == id {
			return &f.tracks[i]
		}
	}
	return nil
}

// fragmentIndex contains the known fragments in the order of their positions.
type fragmentIndex struct {
	items    []fragmentItem
	current  int  // The position of the fragment that the program reads, or none.
	complete bool // The index contains all fragments of the file.
}

// find returns the position of the first fragment that is not before a position in the file.
//
// Parameters:
//   - position: the position in the file.
func (x *fragmentIndex) find(position int64) int {
	n := len(x.items)
	if n == 0 || x.items[n-1].position < position { // This is the usual condition.
		return n
	}
	return sort.Search(n, func(i int) bool { return x.items[i].position >= position })
}

// at tells if there is a fragment at a position in the file, and finds it.
//
// Parameters:
//   - position: the position in the file.
func (x *fragmentIndex) at(position int64) (i int, found bool) {
	i = x.find(position)
	return i, i < len(x.items) && x.items[i].position == position
}

// add returns the fragment at a position in the file. It adds the fragment if it is not known.
//
// Parameters:
//   - position: the position in the file.
//   - tracks: the tracks of the file.
//
// The result is none if the tracks have no numbers.
func (x *fragmentIndex) add(position int64, tracks []*track) int {
	i, found := x.at(position)
	if found {
		return i
	}
	item := fragmentItem{position: position, tracks: make([]fragmentTrack, len(tracks))}
	for j, t := range tracks {
		if t.id < 0 {
			return none
		}
		item.tracks[j] = fragmentTrack{
			id: t.id, segmentTime: avutil.NoTimestamp, startTime: avutil.NoTimestamp, accessTime: avutil.NoTimestamp,
			nextTime: avutil.NoTimestamp, base: none, entry: none, description: none,
		}
	}
	x.items = slices.Insert(x.items, i, item)
	if i <= x.current {
		x.current++
	}
	return i
}

// present returns the information about the track that the program reads in the present fragment, or nil.
func (x *fragmentIndex) present() *fragmentTrack {
	if x.current < 0 || x.current >= len(x.items) {
		return nil
	}
	item := &x.items[x.current]
	if item.current < 0 || item.current >= len(item.tracks) {
		return nil
	}
	return &item.tracks[item.current]
}

// selectTrack selects the track that the program reads in the present fragment.
//
// Parameters:
//   - id: the number of the track.
func (x *fragmentIndex) selectTrack(id int) {
	if x.current >= 0 && x.current < len(x.items) {
		item := &x.items[x.current]
		item.current = slices.IndexFunc(item.tracks, func(t fragmentTrack) bool { return t.id == id })
	}
}

// fragmentDefaults contains the usual properties of the samples of a track in a fragment.
type fragmentDefaults struct {
	track       int
	description uint32
	duration    uint32
	size        uint32
	flags       uint32
}

// fragment is the state of the fragment that the program reads.
type fragment struct {
	fragmentDefaults
	found    bool  // The fragment has the header of a track.
	position int64 // The position of the fragment in the file.
	base     int64 // The position to which the positions of the samples are relative.
	implicit int64 // The position after the last sample.
}

// withID returns the track with a number, or nil.
//
// Parameters:
//   - id: the number.
func (d *demuxer) withID(id int) *track {
	for _, t := range d.tracks {
		if t.id == id {
			return t
		}
	}
	return nil
}

// fragmentTrack returns the track that the fragment describes at present, or nil.
func (d *demuxer) fragmentTrack() *track {
	t := d.withID(d.fragment.track)
	if t == nil {
		d.warn("could not find corresponding track id %d", d.fragment.track)
		return nil
	}
	if t.onlyFormat != -1 && uint32(t.onlyFormat+1) != d.fragment.description {
		return nil
	}
	return t
}

// readFragment reads a fragment.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFragment(a atom) error {
	d.fragment.found = false
	if !d.searchedAccess && d.options.accessTimes != timesAutomatic {
		d.searchedAccess = true
		if d.r.Seekable() {
			d.readRandomAccess()
		}
	}
	d.fragment.position = d.r.Tell() - 8
	d.fragment.implicit = d.fragment.position
	d.fragments.current = d.fragments.add(d.fragment.position, d.tracks)
	return d.readAtoms(a)
}

// readDefaults reads the usual properties of the samples in all fragments of a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDefaults(atom) error {
	r := d.r
	d.in.SetDuration(avutil.NoTimestamp) // The duration in the header does not include the fragments.
	d.readVersion()
	d.defaults = append(d.defaults, fragmentDefaults{
		track: int(int32(r.Big32())), description: r.Big32(), duration: r.Big32(), size: r.Big32(), flags: r.Big32(),
	})
	return nil
}

// These flags tell which fields the header of a track in a fragment has.
const (
	headerHasBase        = 1 << 0
	headerHasDescription = 1 << 1
	headerHasDuration    = 1 << 3
	headerHasSize        = 1 << 4
	headerHasFlags       = 1 << 5
	headerBaseIsFragment = 1 << 17
)

// readFragmentHeader reads the header of a track in a fragment.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFragmentHeader(atom) error {
	f, r := &d.fragment, d.r
	_, flags := d.readVersion()
	id := int(int32(r.Big32()))
	if id == 0 {
		return damaged("a fragment has no track")
	}
	i := slices.IndexFunc(d.defaults, func(e fragmentDefaults) bool { return e.track == id })
	if i < 0 {
		d.warn("could not find corresponding trex (id %d)", id)
		return nil
	}
	f.found = true
	f.fragmentDefaults = d.defaults[i]
	d.fragments.selectTrack(id)

	switch {
	case flags&headerHasBase != 0:
		f.base = int64(r.Big64())
	case flags&headerBaseIsFragment != 0:
		f.base = f.position
	default:
		f.base = f.implicit
	}
	for _, field := range []struct {
		flag  uint32
		value *uint32
	}{
		{headerHasDescription, &f.description}, {headerHasDuration, &f.duration}, {headerHasSize, &f.size}, {headerHasFlags, &f.flags},
	} {
		if flags&field.flag != 0 {
			*field.value = r.Big32()
		}
	}
	if info := d.fragments.present(); info != nil {
		info.nextTime, info.description = avutil.NoTimestamp, int(int32(f.description))
	}
	return nil
}

// readFragmentTime reads the time of the first sample in a fragment.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFragmentTime(atom) error {
	t := d.fragmentTrack()
	if t == nil {
		return nil
	}
	version, _ := d.readVersion()
	t.endTime = d.readDuration(min(version, 1))
	if info := d.fragments.present(); info != nil {
		info.startTime = t.endTime
	}
	return nil
}

// These flags tell which fields a list of samples has.
const (
	runHasOffset     = 1 << 0
	runHasFirstFlags = 1 << 2
	runHasDurations  = 1 << 8
	runHasSizes      = 1 << 9
	runHasFlags      = 1 << 10
	runHasTimes      = 1 << 11

	notKeyFrame = 1<<16 | 1<<24 // The flags of a sample that is not a key frame.
)

// runStart finds the time of the first sample in a list of samples.
//
// Parameters:
//   - t: the track.
//   - info: the information about the track in the present fragment, or nil.
//
// The second result is true if this is the presentation time.
func (d *demuxer) runStart(t *track, info *fragmentTrack) (time int64, presentation bool) {
	end := avutil.AddSaturated(t.endTime, -t.timeOffset)
	if info == nil {
		return end, false
	}
	if info.nextTime != avutil.NoTimestamp {
		return avutil.AddSaturated(info.nextTime, -t.timeOffset), false
	}
	if info.accessTime != avutil.NoTimestamp && (d.options.accessTimes == timesPTS || d.options.accessTimes == timesDTS) {
		return info.accessTime, d.options.accessTimes == timesPTS
	}
	hasStart, hasSegment := info.startTime != avutil.NoTimestamp, info.segmentTime != avutil.NoTimestamp
	switch {
	case hasStart && (d.options.fragmentTime || !hasSegment):
		return avutil.AddSaturated(info.startTime, -t.timeOffset), false
	case hasSegment: // This is a presentation time, but FFmpeg uses it as a decoding time.
		return info.segmentTime, false
	}
	return end, false
}

// readRun reads a list of samples in a fragment.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readRun(a atom) error {
	f, r := &d.fragment, d.r
	if !f.found {
		return damaged("trun track id unknown, no tfhd was found")
	}
	t := d.fragmentTrack()
	if t == nil {
		return nil
	}
	s := t.stream
	info := d.fragments.present()

	// If the program already read a later fragment, the new samples go before the samples of that fragment.
	at, later := len(s.Entries), none
	for i := d.fragments.current + 1; i < len(d.fragments.items); i++ {
		if next := d.fragments.items[i].track(f.track); next != nil && next.entry >= 0 {
			at, later = next.entry, i
			break
		}
	}

	_, flags := d.readVersion()
	count := int64(r.Big32())
	if count != 0 && f.size == 0 && flags&runHasSizes == 0 {
		return damaged("the samples of a fragment have no size")
	}
	left := a.size - 8
	offset, firstFlags := f.base, f.flags
	if flags&runHasOffset != 0 {
		offset += int64(int32(r.Big32()))
		left -= 4
	}
	if flags&runHasFirstFlags != 0 {
		firstFlags = r.Big32()
		left -= 4
	}
	if most := d.mostSamples(t, flags, left); count > most {
		return damaged("trun sample count %d exceeds the %d samples the input can hold", count, most)
	}
	time, presentation := d.runStart(t, info)
	if count == 0 {
		return nil
	}

	previous := int64(avutil.NoTimestamp)
	if at > 0 {
		previous = s.Entries[at-1].Time
	}
	reserved := min(count, 1<<12) // A damaged file can give a large number.
	samples, times := make(avformat.Index, 0, reserved), make([]sampleTime, 0, reserved)
	distance := 0
	for i := int64(0); i < count && !r.EOF(); i++ {
		sample, own, size := sampleTime{duration: f.duration}, f.flags, f.size
		if i == 0 {
			own = firstFlags
		}
		if flags&runHasDurations != 0 {
			sample.duration = r.Big32()
		}
		if flags&runHasSizes != 0 {
			size = r.Big32()
		}
		if flags&runHasFlags != 0 {
			own = r.Big32()
		}
		if flags&runHasTimes != 0 {
			sample.offset = int32(r.Big32())
		}
		if sample.duration > d.options.longestDuration {
			d.warn("Too large sample duration %d in trun entry %d in st:%d. Clipping to 1.", sample.duration, i, s.Index)
			sample.duration = 1
		}
		t.shiftTimes(sample.offset)
		if presentation && i == 0 {
			time = avutil.AddSaturated(time, -t.dtsShift)
			if flags&runHasTimes != 0 {
				time = avutil.AddSaturated(time, -int64(uint32(sample.offset)))
			} else {
				time = avutil.AddSaturated(time, -t.timeOffset)
			}
		}
		key := own&notKeyFrame == 0
		if key {
			distance = 0
		}
		samples = append(samples, avformat.IndexEntry{
			// The index in FFmpeg has 30 bits for the size. A size that is not correct gives an empty packet.
			Position: offset, Time: time, Size: max(int(int32(size<<2)>>2), 0), Distance: distance, Key: key,
			Discard: previous >= time, // Fragments can have the same times. Then only the first samples are shown.
		})
		times = append(times, sample)
		distance++
		if time > math.MaxInt64-int64(sample.duration) {
			return damaged("the time of a sample is too large")
		}
		time += int64(sample.duration)
		offset += int64(size)
		t.dataSize += int64(size)
		if int64(sample.duration) <= math.MaxInt64-t.countedTime && t.counted < math.MaxInt32 {
			t.countedTime += int64(sample.duration)
			t.counted++
		}
	}

	t.insertSamples(at, samples, times)
	t.hasDurations, t.hasOffsets = true, t.hasOffsets || flags&runHasTimes != 0
	if info != nil {
		info.entry = at
		if info.base < 0 {
			info.base = at
		}
		info.nextTime = avutil.AddSaturated(time, t.timeOffset)
	}
	if later != none {
		for i := later; i < len(d.fragments.items); i++ {
			if next := d.fragments.items[i].track(f.track); next != nil && next.entry >= 0 {
				next.entry += len(samples)
			}
		}
	}
	if err := d.complete(a); err != nil {
		return err
	}
	f.implicit = offset
	t.endTime = avutil.AddSaturated(time, t.timeOffset)
	s.Duration = max(s.Duration, t.endTime)
	return nil
}

// largestRun is the largest number of samples in a list that does not contain data for each sample, if the size of the file is
// not known. Without the limit, a small damaged file could use all memory.
const largestRun = 1 << 20

// mostSamples returns the largest number of samples that a list of samples in a fragment can have.
//
// Parameters:
//   - t: the track.
//   - flags: the flags of the list.
//   - left: the number of bytes in the list.
func (d *demuxer) mostSamples(t *track, flags uint32, left int64) int64 {
	most := int64(math.MaxInt32)
	source := d.r
	if t.reader != nil {
		source = t.reader
	}
	if size := source.Size(); size > 0 {
		most = size - int64(len(t.stream.Entries))
	}
	width := int64(0)
	for _, flag := range [...]uint32{runHasDurations, runHasSizes, runHasFlags, runHasTimes} {
		if flags&flag != 0 {
			width += 4
		}
	}
	if width != 0 {
		if size := d.r.Size(); size >= d.r.Tell() {
			left = min(left, size-d.r.Tell())
		}
		most = min(most, left/width)
	} else if source.Size() <= 0 {
		most = largestRun
	}
	return most
}

// insertSamples adds samples to the index of a track.
//
// Parameters:
//   - at: the position in the index.
//   - samples, times: the samples.
func (t *track) insertSamples(at int, samples avformat.Index, times []sampleTime) {
	s := t.stream
	if missing := len(s.Entries) - len(t.times); missing > 0 {
		t.times = append(t.times, make([]sampleTime, missing)...)
	}
	if at < t.sample {
		t.sample += len(samples)
	}
	s.Entries = slices.Insert(s.Entries, at, samples...)
	t.times = slices.Insert(t.times[:len(s.Entries)-len(samples)], at, times...)

	// Samples of the next fragment that have the same times as the new samples must not be shown.
	next := at + len(samples)
	if next == 0 {
		return
	}
	last := s.Entries[next-1].Time
	for i := next; i < len(s.Entries) && last >= s.Entries[i].Time; i++ {
		s.Entries[i].Discard = true
	}
}

// readSegmentIndex reads the positions and the times of the fragments of a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readSegmentIndex(a atom) error {
	r := d.r
	position := avutil.AddSaturated(r.Tell(), a.size)
	version, _ := d.readVersion()
	if version > 1 {
		d.warn("sidx version %d is not supported", version)
		return nil
	}
	id := int(int32(r.Big32()))
	t := d.withID(id)
	if t == nil {
		d.warn("could not find corresponding track id %d", id)
		return nil
	}
	s := t.stream
	unit := avutil.Rational{Num: 1, Den: int(int32(r.Big32()))}
	if unit.Den <= 0 {
		return damaged("Invalid sidx timescale 1/%d", unit.Den)
	}
	time := d.readDuration(version)
	gap := d.readDuration(version)
	if avutil.AddSaturated(position, gap) != position+gap {
		return damaged("the position of the fragments is not correct")
	}
	position += gap
	r.Skip(2)
	count := int(r.Big16())
	if count == 0 {
		return damaged("the index of the fragments is empty")
	}
	for range count {
		size, duration := r.Big32(), r.Big32()
		if size&(1<<31) != 0 {
			return damaged("an index of the fragments with several levels is not supported")
		}
		r.Skip(4)
		if i := d.fragments.add(position, d.tracks); i >= 0 {
			if info := d.fragments.items[i].track(id); info != nil {
				info.segmentTime = avutil.RescaleTime(time, unit, s.TimeBase)
			}
		}
		if position > math.MaxInt64-int64(size) || time > math.MaxInt64-int64(duration) {
			return damaged("the position of the fragments is not correct")
		}
		position += int64(size)
		time += int64(duration)
	}
	s.Duration, t.endTime = time, time
	t.segmentIndex = true

	complete, err := d.endsFile(position)
	if err != nil || !complete {
		return err
	}
	d.shareDuration()
	d.fragments.complete = d.fragments.complete || gap == 0
	return nil
}

// endsFile tells if there are no more fragments after a position. The index at the end of the file is not a fragment.
//
// Parameters:
//   - position: the position in the file.
func (d *demuxer) endsFile(position int64) (bool, error) {
	r, size := d.r, d.r.Size()
	if position == size {
		return true, nil
	}
	if !r.Seekable() || size <= 0 {
		return false, nil
	}
	if d.accessSize < 0 {
		start := r.Tell()
		if err := r.SeekTo(size - 4); err != nil {
			return false, err
		}
		d.accessSize = int64(r.Big32())
		if err := r.SeekTo(start); err != nil {
			return false, err
		}
	}
	return position == size-d.accessSize, nil
}

// shareDuration gives the duration of a track with an index of the segments to the tracks without such an index.
func (d *demuxer) shareDuration() {
	var known *track
	for i := range d.fragments.items {
		for j, info := range d.fragments.items[i].tracks {
			if known == nil && info.segmentTime != avutil.NoTimestamp {
				known = d.tracks[j]
			}
		}
	}
	if known == nil {
		return
	}
	for _, t := range d.tracks {
		if !t.segmentIndex && known.timeScale > 0 {
			t.endTime = avutil.Rescale(known.stream.Duration, int64(t.timeScale), int64(known.timeScale), avutil.RoundNearest)
			t.stream.Duration = t.endTime
		}
	}
}

// readRandomAccess reads the index at the end of the file. A file does not need to have it, thus errors have no effect.
func (d *demuxer) readRandomAccess() {
	r := d.r
	size, start := r.Size(), r.Tell()
	defer r.SeekTo(start)
	if r.SeekTo(size-4) != nil {
		return
	}
	d.accessSize = int64(r.Big32())
	if d.accessSize == 0 || d.accessSize > size || r.SeekTo(size-d.accessSize) != nil {
		return
	}
	if int64(r.Big32()) != d.accessSize || r.Tag() != "mfra" {
		return
	}
	for {
		more, err := d.readTrackAccess()
		if err != nil {
			return
		}
		if !more {
			break
		}
	}
	d.fragments.complete = true
}

// readTrackAccess reads the positions of the key frames of one track. The first result is false if there are no more tracks.
func (d *demuxer) readTrackAccess() (bool, error) {
	r := d.r
	start, size := r.Tell(), int64(r.Big32())
	if r.Tag() != "tfra" {
		return false, nil
	}
	if size < 24 {
		return false, damaged("Invalid tfra size %d", size)
	}
	version, _ := d.readVersion()
	if version != 1 {
		version = 0
	}
	id, widths, count := int(int32(r.Big32())), r.Big32(), r.Big32()
	rest := int64(widths>>4&3 + widths>>2&3 + widths&3 + 3) // The size of the numbers that the program does not use.
	for range count {
		if r.EOF() {
			return false, io.ErrUnexpectedEOF
		}
		time, position := d.readDuration(version), d.readDuration(version)

		// The first sample in a fragment is always a key frame. Thus its time is the time of the fragment.
		if i := d.fragments.add(position, d.tracks); i >= 0 {
			if info := d.fragments.items[i].track(id); info != nil && info.accessTime == avutil.NoTimestamp {
				info.accessTime = time
			}
		}
		r.Skip(rest)
	}
	return true, r.SeekTo(start + size)
}

// fragmentTime returns the time of a fragment in the time base of a track, or avutil.NoTimestamp.
//
// Parameters:
//   - t: the track.
//   - i: the position of the fragment in the index.
func (d *demuxer) fragmentTime(t *track, i int) int64 {
	info := d.fragments.items[i].track(t.id)
	if info == nil {
		return avutil.NoTimestamp
	}
	time := info.time()
	if t.segmentIndex && info.segmentTime == avutil.NoTimestamp && info.accessTime == avutil.NoTimestamp {
		return avutil.NoTimestamp // Use only fragments that the index of the segments contains.
	}
	return time
}

// searchFragment finds the last fragment that starts before a time. The result is none if there is no such fragment.
//
// Parameters:
//   - t: the track.
//   - time: the time.
func (d *demuxer) searchFragment(t *track, time int64) int {
	a, b := -1, len(d.fragments.items)
	for b-a > 1 {
		middle := (a + b) / 2
		m, start := middle, int64(avutil.NoTimestamp)
		for ; m < b; m++ { // Some fragments do not contain the track.
			if start = d.fragmentTime(t, m); start != avutil.NoTimestamp {
				break
			}
		}
		if m < b && start <= time {
			a = m
		} else {
			b = middle
		}
	}
	return a
}
