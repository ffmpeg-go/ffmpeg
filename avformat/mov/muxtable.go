// Tables of the samples in MP4 files for the output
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
	"iter"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// outputSample is an entry in the tables of a track. It contains one packet. For audio with a constant size of the
// samples, a packet has many samples.
type outputSample struct {
	position    int64 // The position in the file. The value [outputTrack.offset] is not in it.
	dts, pts    int64
	size        uint32
	offset      int32  // The difference between the presentation time and the decoding time.
	description int    // The index of the sample description.
	entries     int    // The number of samples in the packet.
	inChunk     int    // The number of samples in the chunk, if this is its first entry.
	chunk       uint32 // The number of the chunk if this is its first entry, or zero.
	flags       sampleFlags
	producer    *avcodec.ProducerTime // The time at which the producer made the packet, or nil.
}

// sampleFlags contains the properties of a sample.
type sampleFlags uint8

// These are the values of [sampleFlags].
const (
	syncSample        sampleFlags = 1 << iota // A decoder can start here.
	partialSyncSample                         // A decoder can start here, but the first frames can be damaged.
	disposableSample                          // Other samples do not need this sample.
)

// groupRuns returns the values of a table and the number of times that each value occurs together.
//
// Parameters:
//   - count: the number of entries in the table.
//   - value: a function that returns the value of an entry.
func groupRuns(count int, value func(i int) int32) iter.Seq2[int, int32] {
	return func(yield func(int, int32) bool) {
		for start := 0; start < count; {
			v, end := value(start), start+1
			for end < count && value(end) == v {
				end++
			}
			if !yield(end-start, v) {
				return
			}
			start = end
		}
	}
}

// durationOf returns the duration of a packet in the tables.
//
// Parameters:
//   - i: the index of the packet.
func (t *outputTrack) durationOf(i int) int {
	if i >= len(t.samples) {
		return 0
	}
	next := t.duration + t.start
	if i+1 < len(t.samples) {
		next = t.samples[i+1].dts
	}
	return int(next - t.samples[i].dts)
}

// sampleTable writes the box with the tables of a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) sampleTable(b *boxes, t *outputTrack) (err error) {
	id, isVideo := t.format.ID, t.format.Type == avcodec.Video
	b.box("stbl", func() {
		if err = m.descriptionTable(b, t); err != nil {
			return
		}
		t.timeTable(b)
		canHaveKeys := isVideo || id == "truehd" || id == "mpegh_3d_audio" || t.isHint() ||
			id == "aac" && t.format.Profile == avcodec.KnownGrade(profileUSAC)
		if canHaveKeys && t.keys > 0 && t.keys < len(t.samples) {
			t.syncTable(b, "stss", syncSample)
		}
		if isVideo && t.hasDisposable && len(t.samples) > 0 {
			t.dependencyTable(b)
		}
		if t.mode == modeMOV && t.hasPartialSync {
			t.syncTable(b, "stps", partialSyncSample)
		}
		if isVideo && t.hasOffsets && len(t.samples) > 0 {
			version := byte(0)
			if m.has(negativeOffsets) {
				version = 1
			}
			b.fullBox("ctts", version, 0, func() {
				b.runs(groupRuns(len(t.samples), func(i int) int32 { return t.samples[i].offset }))
			})
		}
		t.chunkTable(b)
		t.sizeTable(b)
		t.offsetTable(b)
		if t.encryptor != nil && len(t.samples) > 0 {
			t.encryptor.writeTables(b, m.moviePosition)
		}
		if id == avcodec.Opus || id == "aac" {
			t.rollTable(b)
		}
	})
	return err
}

// profileUSAC is the number of the profile of extended HE-AAC.
const profileUSAC = 41

// runs writes the number of runs, and the length and the value of each run.
//
// Parameters:
//   - runs: the runs.
func (b *boxes) runs(runs iter.Seq2[int, int32]) {
	b.counted(func() (count int) {
		for length, value := range runs {
			b.numbers(uint32(length), uint32(value))
			count++
		}
		return count
	})
}

// timeTable writes the box with the durations of the samples.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) timeTable(b *boxes) {
	b.fullBox("stts", 0, 0, func() {
		if t.format.Type == avcodec.Audio && !t.variableSize {
			b.numbers(1, uint32(t.sampleCount), 1)
			return
		}
		b.runs(groupRuns(len(t.samples), func(i int) int32 {
			duration := t.durationOf(i)
			if t.immersive != nil && t.format.ID == avcodec.Opus {
				duration = int(avutil.Rescale(int64(duration), 48000, int64(t.format.SampleRate), avutil.RoundNearest))
			}
			return int32(duration)
		}))
	})
}

// syncTable writes a box with the numbers of samples that have a flag.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - name: the name of the box.
//   - flag: the flag.
func (t *outputTrack) syncTable(b *boxes, name string, flag sampleFlags) {
	b.fullBox(name, 0, 0, func() {
		b.counted(func() (count int) {
			for i := range t.samples {
				if t.samples[i].flags&flag != 0 {
					b.u32(uint32(i + 1))
					count++
				}
			}
			return count
		})
	})
}

// dependencyTable writes the box that tells which samples depend on others.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) dependencyTable(b *boxes) {
	b.fullBox("sdtp", 0, 0, func() {
		for i := range t.samples {
			const yes, no = 1, 2
			depends, isReference := byte(yes), byte(0)
			if t.samples[i].flags&disposableSample != 0 {
				isReference = no
			}
			if t.samples[i].flags&syncSample != 0 {
				depends = no
			}
			b.byte(depends<<4 | isReference<<2)
		}
	})
}

// chunkTable writes the box with the number of samples in each chunk.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) chunkTable(b *boxes) {
	b.fullBox("stsc", 0, 0, func() {
		b.counted(func() (count int) {
			size, description := -1, -1
			for i := range t.samples {
				s := &t.samples[i]
				if s.chunk != 0 && (s.inChunk != size || s.description != description) {
					b.numbers(s.chunk, uint32(s.inChunk), uint32(s.description+1))
					size, description = s.inChunk, s.description
					count++
				}
			}
			return count
		})
	})
}

// sizeTable writes the box with the sizes of the samples.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) sizeTable(b *boxes) {
	// sizeOf returns the size of each sample in a packet.
	sizeOf := func(s *outputSample) uint32 { return s.size / uint32(s.entries) }
	b.fullBox("stsz", 0, 0, func() {
		count, equal := 0, len(t.samples) > 0
		for i := range t.samples {
			count += t.samples[i].entries
			equal = equal && sizeOf(&t.samples[i]) == sizeOf(&t.samples[0])
		}
		if equal {
			b.numbers(max(sizeOf(&t.samples[0]), 1), uint32(count))
			return
		}
		b.numbers(0, uint32(count))
		for i := range t.samples {
			for range t.samples[i].entries {
				b.u32(sizeOf(&t.samples[i]))
			}
		}
	})
}

// offsetTable writes the box with the positions of the chunks.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) offsetTable(b *boxes) {
	name, version := "stco", byte(0)
	if t.needsLongOffsets() {
		name, version = "co64", 1
	}
	b.fullBox(name, 0, 0, func() {
		b.u32(uint32(t.chunks))
		for i := range t.samples {
			if t.samples[i].chunk != 0 {
				b.time(version, t.samples[i].position+t.offset)
			}
		}
	})
}

// needsLongOffsets tells if the positions of the chunks need more than 32 bits.
func (t *outputTrack) needsLongOffsets() bool {
	return len(t.samples) > 0 && t.samples[len(t.samples)-1].position+t.offset > math.MaxUint32
}

// rollTable writes the boxes that tell how many samples a decoder must decode before a new position gives correct audio.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
func (t *outputTrack) rollTable(b *boxes) {
	if len(t.samples) == 0 {
		return
	}
	runs := func(yield func(int, int32) bool) { yield(t.sampleCount, 1) }
	if t.format.ID == avcodec.Opus {
		var correct bool
		if runs, correct = t.opusRolls(); !correct {
			return
		}
	}
	var distances, groups boxes
	for length, distance := range runs {
		group := 0
		if distance != 0 {
			distances.u16(uint16(-distance))
			group = len(distances) / 2
		}
		groups.numbers(uint32(length), uint32(group))
	}
	if len(distances) == 0 {
		return
	}
	b.fullBox("sgpd", 1, 0, func() {
		b.text("roll")
		b.numbers(2, uint32(len(distances)/2)) // The size and the number of the entries.
		b.bytes(distances)
	})
	b.fullBox("sbgp", 0, 0, func() {
		b.text("roll")
		b.u32(uint32(len(groups) / 8))
		b.bytes(groups)
	})
}

// opusRolls calculates the number of packets before each packet that a decoder of Opus needs. The value is zero if the
// file does not have sufficient packets before it. The second result is false if the packets are too short.
func (t *outputTrack) opusRolls() (iter.Seq2[int, int32], bool) {
	const preroll, longest = 3840, 32 // The time is 80 ms, and a packet has a minimum of 2.5 ms.
	distances := make([]int32, len(t.samples))
	// The window contains the packets before the present one that are necessary for the time.
	first, window := 0, 0
	for i := range distances {
		for first < i && window-t.durationOf(first) >= preroll {
			window -= t.durationOf(first)
			first++
		}
		if window >= preroll {
			if distances[i] = int32(i - first); distances[i] > longest {
				return nil, false
			}
		}
		window += t.durationOf(i)
	}
	return groupRuns(len(distances), func(i int) int32 { return distances[i] }), true
}

// samplesPerPacket returns the number of samples in each packet, or zero if it changes.
func (t *outputTrack) samplesPerPacket() int {
	if !t.variableSize {
		return 1
	}
	if len(t.samples) == 0 {
		return 0
	}
	first := t.durationOf(0)
	for i := range t.samples {
		if t.durationOf(i) != first {
			return 0
		}
	}
	return first
}
