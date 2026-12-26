// Fragments of MP4 files for the output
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// runDefaults contains the values that the samples of a fragment have if the fragment does not give others.
type runDefaults struct{ duration, size, flags uint32 }

// fragmentInfo describes a fragment for the index.
type fragmentInfo struct {
	position       int64
	time, duration int64
	size           int64
	following      int64 // The position of the box in the file that describes the following fragments, or zero.
}

// These are the first bytes of boxes for Smooth Streaming.
var (
	timeBoxID      = []byte{0x6D, 0x1D, 0x9B, 0x05, 0x42, 0xD5, 0x44, 0xE6, 0x80, 0xE2, 0x14, 0x1D, 0xAF, 0xF7, 0x57, 0xB2}
	followingBoxID = []byte{0xD4, 0x80, 0x7E, 0xF2, 0xCA, 0x39, 0x46, 0x95, 0x8E, 0x54, 0x26, 0xCB, 0x9E, 0x46, 0xA7, 0x9F}
)

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error { return m.flush(true) }

// flushTwice completes the present fragment. If the header is not in the file, the first call writes only the header in some
// types of files. Thus a second call is necessary.
//
// Parameters:
//   - force: refer to [muxer.flush].
func (m *muxer) flushTwice(force bool) error {
	hadMovie := m.hasMovie
	err := m.flush(force)
	if err == nil && !hadMovie && m.has(delayMovie) {
		err = m.flush(force)
	}
	return err
}

// flush writes the present fragment.
//
// Parameters:
//   - force: true to write the header also if some tracks do not have samples.
func (m *muxer) flush(force bool) error {
	if !m.has(fragmented) {
		return nil
	}
	if err := m.writeDocuments(); err != nil {
		return err
	}
	m.findEnds()
	if !m.hasMovie {
		return m.flushFirst(force)
	}
	if m.interleave != 0 {
		for _, t := range m.tracks {
			m.mixData(t)
		}
	}
	size := int64(len(m.data))
	var tracks []*outputTrack // The tracks with samples.
	for _, t := range m.tracks {
		if t.offset = 0; !m.has(separateFragments) && m.interleave == 0 {
			t.offset = size
		}
		if len(t.samples) > 0 {
			tracks = append(tracks, t)
			size += int64(len(t.data))
		}
	}
	if size == 0 {
		return nil
	}
	if m.has(separateFragments) {
		for i := range tracks {
			m.writeFragment(tracks[i:i+1], int64(len(tracks[i].data)))
		}
	} else {
		m.writeFragment(tracks, size)
	}
	m.mediaSize = 0
	return m.out.Writer.Err()
}

// fileTimes returns the decoding time and the presentation time that a future packet will have in the file.
//
// Parameters:
//   - t: the track.
//   - p: the packet. It must have a decoding time.
func (m *muxer) fileTimes(t *outputTrack, p *avcodec.Packet) (dts, pts int64) {
	shift := m.out.TimeShift(t.stream)
	dts, pts = p.DTS+shift, p.PTS
	if pts != avutil.NoTimestamp {
		pts += shift
	}
	if t.shift != avutil.NoTimestamp {
		dts += t.shift
	}
	return dts, pts
}

// SetFragmentEnd gives the first packet after the present fragment, before the program ends the fragment. Thus the duration
// of the last sample is exact. The program must write the packet after that.
//
// Parameters:
//   - next: the packet. Its times are in the time base of the stream.
func (m *muxer) SetFragmentEnd(next *avcodec.Packet) {
	t := m.tracks[next.Stream]
	last := len(t.samples) - 1
	if !m.has(fragmented) || next.DTS == avutil.NoTimestamp || last < 0 || t.start == avutil.NoTimestamp {
		return
	}
	dts, pts := m.fileTimes(t, next)
	if duration := dts - t.start; dts > t.samples[last].dts && duration >= 0 && duration < t.duration {
		t.setEnd(next, dts, pts)
		t.endExact = true
	}
}

// findEnds finds the durations of the last samples of the tracks.
func (m *muxer) findEnds() {
	for _, t := range m.tracks[:m.streams] {
		if t.endExact {
			continue
		}
		// The queue can already have the next packet.
		if p := m.out.NextQueued(t.stream.Index); p != nil {
			dts, pts := m.fileTimes(t, p)
			t.setEnd(p, dts, pts)
		}
	}
	for _, t := range m.tracks {
		last := len(t.samples) - 1
		if last < 1 || t.durationOf(last) != 0 {
			continue
		}
		// The duration of the sample before is the best estimate.
		duration := int64(t.durationOf(last - 1))
		t.duration += duration
		t.end += duration
		if !m.warnedDurations {
			m.warn("Estimating the duration of the last packet in a fragment, " +
				"consider setting the duration field in AVPacket instead.")
			m.warnedDurations = true
		}
	}
}

// flushFirst writes the header, and the samples that belong to it.
//
// Parameters:
//   - force: true to write the header also if some tracks do not have samples.
func (m *muxer) flushFirst(force bool) error {
	for _, t := range m.tracks {
		if len(t.samples) == 0 && !t.isCover() && !force {
			return nil
		}
	}
	w := m.out.Writer
	if m.has(delayMovie) && !m.has(hybridFragments) {
		if err := m.writeIdentification(); err != nil {
			return err
		}
	}
	m.moviePosition = w.Tell()
	for _, t := range m.tracks {
		t.offset = m.moviePosition + 8
	}
	movie, err := m.placeMovie()
	if err != nil {
		return err
	}
	w.Write(movie)
	m.hasMovie = true
	if m.has(delayMovie) {
		m.headerPosition = w.Tell()
		return w.Err()
	}
	if len(m.data) > 0 {
		w.Big32(uint32(len(m.data) + 8))
		w.WriteString("mdat")
		w.Write(m.data)
		m.data = m.data[:0]
	}
	m.headerPosition = w.Tell()
	m.mediaSize = 0
	for _, t := range m.tracks {
		m.finishSamples(t, 0)
	}
	return w.Err()
}

// mixData moves the data of a track to the buffer that contains the data of all tracks.
//
// Parameters:
//   - t: the track.
func (m *muxer) mixData(t *outputTrack) {
	offset := int64(len(m.data))
	m.data = append(m.data, t.data...)
	t.data = t.data[:0]
	for i := t.flushed; i < len(t.samples); i++ {
		t.samples[i].position += offset
	}
	t.flushed = len(t.samples)
}

// finishSamples removes the samples of a fragment from a track. The muxer keeps them if it needs them for the final header.
//
// Parameters:
//   - t: the track.
//   - base: the position in the file to which the positions of the samples refer.
func (m *muxer) finishSamples(t *outputTrack, base int64) {
	if len(t.samples) == 0 {
		return
	}
	if t.encryptor != nil {
		t.encryptor.endFragment(m.has(hybridFragments))
	}
	if m.has(hybridFragments) {
		for _, s := range t.samples {
			s.position += base + t.offset
			s.chunk, s.inChunk = 0, s.entries // The first header can already have chunks.
			t.written = append(t.written, s)
		}
	}
	t.samples, t.flushed, t.endExact = t.samples[:0], 0, false
}

// writeFragment writes a fragment.
//
// Parameters:
//   - tracks: the tracks in the fragment.
//   - size: the size of the data of the packets.
func (m *muxer) writeFragment(tracks []*outputTrack, size int64) {
	w := m.out.Writer
	header := int64(len(m.fragmentBox(tracks, 0, 0)))
	total := header + 8 + size
	if m.has(dash) && !m.has(globalIndex|omitIndex) {
		w.Write(indexBoxes(tracks, total))
	}
	if m.producerTime != 0 && tracks[0] == m.tracks[0] {
		w.Write(m.producerBox(tracks[0]))
	}
	if m.has(globalIndex) || !m.has(omitTrailer) || m.lookahead != 0 {
		for _, t := range tracks {
			m.addFragment(t, total)
		}
	}
	w.Write(m.fragmentBox(tracks, w.Tell(), header))
	m.fragment++
	w.Big32(uint32(size + 8))
	w.WriteString("mdat")
	start := w.Tell()
	for _, t := range tracks {
		m.finishSamples(t, start)
		data := &t.data
		if m.interleave != 0 {
			data = &m.data
		}
		w.Write(*data)
		*data = (*data)[:0]
	}
}

// fragmentFlags returns the properties of a sample for a fragment.
func (s *outputSample) fragmentFlags() uint32 {
	const dependsNo, dependsYes = 2 << 24, 1 << 24
	if s.flags&syncSample != 0 {
		return dependsNo
	}
	return dependsYes | notKeyFrame
}

// fragmentBox makes the box that describes the samples of a fragment.
//
// Parameters:
//   - tracks: the tracks.
//   - position: the position of the box in the file.
//   - size: the size of the box. If it is not known, the box has the correct size but incorrect positions.
func (m *muxer) fragmentBox(tracks []*outputTrack, position, size int64) (b boxes) {
	b.box("moof", func() {
		b.fullBox("mfhd", 0, 0, func() { b.u32(uint32(m.fragment)) })
		isFirst := true
		for _, t := range tracks {
			if t.encryptor != nil {
				t.protectionHeaders(&b)
			}
			b.box("traf", func() {
				m.fragmentHeader(&b, t, position)
				if m.mode != modeISM {
					b.fullBox("tfdt", 1, 0, func() { b.u64(uint64(t.samples[0].dts - t.start)) })
				}
				start := 0
				for i := 1; i <= len(t.samples); i++ {
					// A run contains samples that are together in the file.
					if i == len(t.samples) || t.samples[i].position != t.samples[i-1].position+int64(t.samples[i-1].size) {
						m.runBox(&b, t, start, i, size, isFirst)
						start, isFirst = i, false
					}
				}
				if m.mode == modeISM {
					m.smoothBoxes(&b, t, position)
				}
				if t.encryptor != nil {
					t.encryptor.writeTables(&b, 0)
				}
			})
		}
	})
	return b
}

// fragmentHeader writes the box with the usual values of the samples, and stores them in the track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
//   - position: the position of the fragment in the file.
func (m *muxer) fragmentHeader(b *boxes, t *outputTrack, position int64) {
	flags := uint32(headerHasSize | headerHasDuration | headerHasBase | headerHasFlags)
	if m.has(omitOffset) {
		flags &^= headerHasBase
	}
	if m.has(baseIsFragment) {
		flags = flags&^headerHasBase | headerBaseIsFragment
	}
	if m.has(cmaf) {
		flags |= headerHasDescription // The fragment must give all values.
	}
	if t.mode == modeISM {
		// Some players do not play files with these values.
		flags &^= headerHasSize | headerHasDuration | headerHasBase | headerHasDescription
	}
	defaults := &t.defaults
	defaults.size = math.MaxUint32
	b.fullBox("tfhd", 0, flags, func() {
		b.u32(t.id)
		if flags&headerHasBase != 0 {
			b.u64(uint64(position))
		}
		if flags&headerHasDescription != 0 {
			b.u32(1)
		}
		if flags&headerHasDuration != 0 {
			defaults.duration = uint32(t.durationOf(0))
			b.u32(defaults.duration)
		}
		if flags&headerHasSize != 0 {
			defaults.size = t.samples[0].size
			b.u32(defaults.size)
		}
		// The first sample is often different, but a run can contain its flags.
		usual := outputSample{flags: syncSample}
		if len(t.samples) > 1 {
			usual = t.samples[1]
		} else if t.format.Type == avcodec.Video {
			usual.flags = 0
		}
		defaults.flags = usual.fragmentFlags()
		b.u32(defaults.flags)
	})
}

// runBox writes the box with the samples of a run.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
//   - first, end: the limits of the run in the samples of the track.
//   - size: the size of the box of the fragment.
//   - isFirst: true for the first run of the fragment.
func (m *muxer) runBox(b *boxes, t *outputTrack, first, end int, size int64, isFirst bool) {
	flags, samples := uint32(runHasOffset), t.samples[first:end]
	for i := range samples {
		s := &samples[i]
		if uint32(t.durationOf(first+i)) != t.defaults.duration {
			flags |= runHasDurations
		}
		if s.size != t.defaults.size {
			flags |= runHasSizes
		}
		if i > 0 && s.fragmentFlags() != t.defaults.flags {
			flags |= runHasFlags
		}
	}
	if flags&runHasFlags == 0 && samples[0].fragmentFlags() != t.defaults.flags {
		flags |= runHasFirstFlags
	}
	if t.hasOffsets {
		flags |= runHasTimes
	}
	version := byte(0)
	if m.has(negativeOffsets) {
		version = 1
	}
	b.fullBox("trun", version, flags, func() {
		b.u32(uint32(len(samples)))
		if m.has(omitOffset) && !isFirst {
			b.u32(0) // The run starts immediately after the run before it.
		} else {
			b.u32(uint32(size + 8 + t.offset + samples[0].position))
		}
		if flags&runHasFirstFlags != 0 {
			b.u32(samples[0].fragmentFlags())
		}
		for i := range samples {
			s := &samples[i]
			if flags&runHasDurations != 0 {
				b.u32(uint32(t.durationOf(first + i)))
			}
			if flags&runHasSizes != 0 {
				b.u32(s.size)
			}
			if flags&runHasFlags != 0 {
				b.u32(s.fragmentFlags())
			}
			if flags&runHasTimes != 0 {
				b.u32(uint32(s.offset))
			}
		}
	})
}

// shownRange returns the first presentation time of the present fragment and its duration.
func (t *outputTrack) shownRange() (start, duration int64) {
	start = t.samples[0].dts + int64(t.samples[0].offset)
	return start, t.end - start
}

// positiveRange is the same as shownRange, but without the part before zero. An edit list removes this part.
func (t *outputTrack) positiveRange() (start, duration int64) {
	start, duration = t.shownRange()
	return max(start, 0), duration + min(start, 0)
}

// smoothBoxes writes the boxes for Smooth Streaming: the time of the fragment, and the space for the times of the fragments after
// it.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - t: the track.
//   - position: the position of the fragment in the file.
func (m *muxer) smoothBoxes(b *boxes, t *outputTrack, position int64) {
	b.box("uuid", func() {
		b.bytes(timeBoxID)
		b.u32(1 << 24)
		start, duration := t.shownRange()
		b.u64(uint64(start))
		b.u64(uint64(duration))
	})
	if m.lookahead == 0 {
		return
	}
	if n := len(t.fragments); n > 0 && t.fragments[n-1].following == 0 {
		t.fragments[n-1].following = position + int64(len(*b))
	}
	b.box("free", func() { b.zeros(16 + 4 + 1 + 16*m.lookahead) })
}

// addFragment adds a fragment to the index of a track, and writes its time into the fragments before it.
//
// Parameters:
//   - t: the track.
//   - size: the size of the fragment.
func (m *muxer) addFragment(t *outputTrack, size int64) {
	w := m.out.Writer
	info := fragmentInfo{position: w.Tell(), size: size}
	info.time, info.duration = t.positiveRange()
	t.fragments = append(t.fragments, info)
	last := len(t.fragments) - 1
	for i := last - 1; i >= max(last-m.lookahead, 0); i-- {
		w.SeekTo(t.fragments[i].following)
		w.Write(m.followingBox(t.fragments[i+1:]))
	}
	w.SeekTo(info.position)
	if !m.has(globalIndex) && m.has(omitTrailer) {
		if extra := len(t.fragments) - (m.lookahead + 1); extra > 0 {
			t.fragments = append(t.fragments[:0], t.fragments[extra:]...)
		}
	}
}

// followingBox makes the box with the times of the fragments after a fragment, for Smooth Streaming.
//
// Parameters:
//   - fragments: the fragments.
func (m *muxer) followingBox(fragments []fragmentInfo) (b boxes) {
	b.box("uuid", func() {
		b.bytes(followingBoxID)
		b.u32(1 << 24)
		b.byte(byte(len(fragments)))
		for _, f := range fragments {
			b.u64(uint64(f.time))
			b.u64(uint64(f.duration))
		}
	})
	if left := m.lookahead - len(fragments); left > 0 {
		b.box("free", func() { b.zeros(16*left - 8) })
	}
	return b
}

// indexBoxes makes the boxes that describe fragments for DASH.
//
// Parameters:
//   - tracks: the tracks.
//   - size: the size of the present fragment, or zero to describe all fragments.
func indexBoxes(tracks []*outputTrack, size int64) (b boxes) {
	const offsetPosition = 8 + 4 + 4 + 4 + 8
	var starts []int
	for _, t := range tracks {
		fragments, startsWithKey := t.fragments, uint32(1)
		if len(t.samples) > 0 {
			start, duration := t.positiveRange()
			fragments = []fragmentInfo{{time: start, duration: duration, size: size}}
			startsWithKey = uint32(t.samples[0].flags & syncSample)
		}
		if len(fragments) == 0 {
			continue
		}
		starts = append(starts, len(b))
		b.fullBox("sidx", 1, 0, func() {
			b.numbers(t.id, uint32(t.scale))
			b.u64(uint64(fragments[0].time))
			b.u64(0) // The distance to the fragment. It is not known now.
			b.halves(0, uint16(len(fragments)))
			for _, f := range fragments {
				b.numbers(uint32(f.size)&math.MaxInt32, uint32(f.duration), startsWithKey<<31)
			}
		})
	}
	for i, start := range starts {
		end := len(b)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		binary.BigEndian.PutUint64(b[start+offsetPosition:], uint64(len(b)-end))
	}
	return b
}

// producerBox makes the box with the time at which the producer made a fragment.
//
// Parameters:
//   - t: the first track.
func (m *muxer) producerBox(t *outputTrack) (b boxes) {
	const atWriting, epoch1900 = 24, 2208988800
	first := &t.samples[0]
	if first.pts == avutil.NoTimestamp {
		m.warn("Unable to write PRFT, first PTS is invalid")
		return nil
	}
	flags := uint32(atWriting)
	microseconds := time.Now().UnixMicro()
	if m.producerTime == producerPTS {
		microseconds = avutil.RescaleTime(first.pts, t.stream.TimeBase, avutil.Microseconds)
	} else if first.producer != nil && first.producer.Wallclock != 0 {
		microseconds, flags = first.producer.Wallclock, uint32(first.producer.Flags)
	}
	if m.producerTime == producerClock {
		microseconds -= microseconds % 1000
	}
	total := uint64(microseconds + epoch1900*1000000)
	b.fullBox("prft", 1, flags&0xFFFFFF, func() {
		b.u32(t.id)
		b.numbers(uint32(total/1000000), uint32(total%1000000*math.MaxUint32/1000000))
		b.u64(uint64(first.pts))
	})
	return b
}

// joinFragments completes the last fragment of a file, and prepares the tracks for a header that describes all samples.
func (m *muxer) joinFragments() error {
	if err := m.flushTwice(true); err != nil {
		return err
	}
	m.mediaSize = m.out.Writer.Tell() - m.mediaPosition - 8
	for _, t := range m.tracks {
		t.samples, t.written, t.offset, t.chunks = t.written, nil, 0, 0
		if t.encryptor != nil {
			t.encryptor.restore()
		}
	}
	m.flags &^= emptyMovie
	return nil
}

// finishFragments writes the last fragment and the index of all fragments.
func (m *muxer) finishFragments() error {
	if err := m.flushTwice(true); err != nil {
		return err
	}
	w := m.out.Writer
	size := int64(0) // The size of the index at the start of the file.
	if m.has(globalIndex) {
		index := indexBoxes(m.tracks, 0)
		size = int64(len(index))
		if err := w.MakeSpace(m.headerPosition, size); err != nil {
			return err
		}
		end := w.Tell()
		w.SeekTo(m.headerPosition)
		w.Write(index)
		w.SeekTo(end)
	}
	if m.has(omitTrailer) {
		return w.Err()
	}
	var b boxes
	b.box("mfra", func() {
		if m.has(liveSmooth) {
			return // The empty box tells the server that the stream is complete.
		}
		for _, t := range m.tracks {
			if len(t.fragments) == 0 {
				continue
			}
			b.fullBox("tfra", 1, 0, func() {
				b.numbers(t.id, 0, uint32(len(t.fragments))) // The numbers in the entries have one byte.
				for _, f := range t.fragments {
					b.u64(uint64(f.time))
					b.u64(uint64(f.position + size))
					b.bytes([]byte{1, 1, 1}) // The numbers of the track, the run and the sample in the fragment.
				}
			})
		}
		b.fullBox("mfro", 0, 0, func() { b.u32(uint32(len(b) + 4)) })
	})
	w.Write(b)
	return w.Err()
}
