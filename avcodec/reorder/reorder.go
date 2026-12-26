// Presentation times from the output order of the pictures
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

// Ported to Go from libavcodec/bsf/dts2pts.c in FFmpeg 9.1.

// Package reorder contains the bitstream filter dts2pts. It calculates the presentation times of a video stream that has only
// decoding times. The packages of the codecs find the positions of the pictures in the output order.
package reorder

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "dts2pts", New: newFilter, Codecs: []avcodec.ID{avcodec.H264, avcodec.HEVC},
	})
}

// Finder finds the pictures in the packets of a codec.
type Finder interface {
	// Find gives the pictures of a packet to the queue. It must call [Queue.Add] for each picture. If it does not call this
	// function, the filter removes the packet. The error is not nil if the packet is not correct.
	//
	// Parameters:
	//   - units: the units of the packet.
	//   - q: the queue.
	Find(units []cbs.Unit, q *Queue) error
}

// ErrNoPicture is the error of a finder for a packet that has no slices.
var ErrNoPicture = fmt.Errorf("the packet has no picture: %w", avutil.ErrInvalidData)

// Codec tells how to use the filter for a codec.
type Codec struct {
	Waiting int   // The number of packets that the filter keeps to know the times of all pictures before them.
	Types   []int // The units that the finder needs. It is nil for all units.

	// New makes a finder for one stream, and sets the first position in the queue.
	//
	// Parameters:
	//   - syntax: reads the units. It contains the active parameter sets.
	//   - delay: the number of frames that the decoder of the stream keeps.
	//   - q: the queue.
	New func(syntax cbs.Codec, delay int, q *Queue) Finder
}

var codecs = map[avcodec.ID]*Codec{}

// Register adds a codec. Call it only from an init function.
//
// Parameters:
//   - id: the codec.
//   - c: the description.
func Register(id avcodec.ID, c *Codec) { codecs[id] = c }

// place identifies a picture in the output order.
type place struct {
	position int
	sequence int // The number of the sequence. The positions start again in each sequence.
}

// compare compares two places. The position has priority over the sequence, as in FFmpeg.
//
// Parameters:
//   - other: the other place.
func (p place) compare(other place) int {
	return cmp.Or(cmp.Compare(p.position, other.position), cmp.Compare(p.sequence, other.sequence))
}

// slot is the time for a place in the output order. A picture gives it, but frequently a different picture has this place.
type slot struct {
	place
	time, duration int64
	serial         int64 // The number of slots that the queue made before this slot.
}

// waitingPacket is a packet in a [Queue].
type waitingPacket struct {
	*avcodec.Packet
	place
	fields int // The number of positions that the picture has.
}

// Queue contains the packets that wait for their times.
type Queue struct {
	// Next is the position for the time of the next picture. The times are in the order of the packets, and the positions in the
	// output order. Thus the queue gives the first time to the lowest position.
	Next int

	sequence, mostSequences int
	slots                   []slot // In the order of their places.
	packets                 []waitingPacket
	pending                 int // The number of positions that the packets have.
	serial                  int64

	current *avcodec.Packet // The packet that the finder examines. It is nil when the packet is in the queue.
	time    int64           // The decoding time and the duration of this packet.
	length  int64
}

// Sequence returns the number of the current sequence.
func (q *Queue) Sequence() int { return q.sequence }

// NextSequence returns the number after the number of a sequence. The numbers repeat.
//
// Parameters:
//   - sequence: the number.
func (q *Queue) NextSequence(sequence int) int { return (sequence + 1) % q.mostSequences }

// StartSequence starts a new sequence at position zero.
func (q *Queue) StartSequence() { q.Next, q.sequence = 0, q.NextSequence(q.sequence) }

// ShiftAll moves all times to lower positions.
//
// Parameters:
//   - distance: the number of positions.
func (q *Queue) ShiftAll(distance int) {
	for i := range q.slots {
		q.slots[i].position -= distance
	}
}

// ShiftSequence moves the times of the current sequence to lower positions.
//
// Parameters:
//   - distance: the number of positions.
func (q *Queue) ShiftSequence(distance int) {
	for i := range q.slots {
		if s := &q.slots[i]; s.sequence == q.sequence {
			s.position -= distance
		}
	}
	slices.SortFunc(q.slots, func(a, b slot) int { return a.compare(b.place) })
}

// Add adds a picture of the current packet.
//
// Parameters:
//   - position: the position in the output order.
//   - fields: the number of positions that the picture has.
func (q *Queue) Add(position, fields int) {
	q.addSlots(place{q.Next, q.sequence}, q.time, q.length, fields)
	q.Next += fields
	if q.current == nil {
		return // The packet has a second picture.
	}
	q.packets = append(q.packets, waitingPacket{q.current.Share(), place{position, q.sequence}, fields})
	q.pending += fields
	q.current = nil
}

// addSlots gives times to positions.
//
// Parameters:
//   - first: the first position.
//   - time: its time.
//   - duration: the duration of all positions.
//   - count: the number of positions.
func (q *Queue) addSlots(first place, time, duration int64, count int) {
	for i := range count {
		if i > 0 && time != avutil.NoTimestamp {
			time += duration / int64(count)
		}
		s := slot{first, time, duration, q.serial}
		q.serial++
		if at, found := q.find(first); found {
			q.slots[at] = s
		} else {
			q.slots = slices.Insert(q.slots, at, s)
		}
		first.position++
	}
}

// find returns the index of the slot with a place. If there is no such slot, the result is the index of the next one.
//
// Parameters:
//   - p: the place.
func (q *Queue) find(p place) (index int, found bool) {
	return slices.BinarySearchFunc(q.slots, p, func(s slot, p place) int { return s.compare(p) })
}

// nearest returns the index of the slot with a position. The slot can be from a different sequence if the correct sequence has
// no such slot.
//
// Parameters:
//   - p: the place.
func (q *Queue) nearest(p place) (index int, found bool) {
	index, found = q.find(p)
	if found || index < len(q.slots) && q.slots[index].position == p.position {
		return index, true
	}
	return index - 1, index > 0 && q.slots[index-1].position == p.position
}

// take removes the first packet from the queue and sets its presentation time. The caller releases the packet.
//
// Parameters:
//   - atEnd: true if no more packets come.
//   - warn: gets a message if the queue does not have the time.
func (q *Queue) take(atEnd bool, warn func(string)) *avcodec.Packet {
	p := q.packets[0]
	q.packets = slices.Delete(q.packets, 0, 1)
	q.pending -= p.fields

	index, found := q.nearest(p.place)
	before := place{p.position - 1, p.sequence}
	if found {
		p.PTS = q.slots[index].time
		if !atEnd {
			q.remove(index, p)
		}
	} else if index, found = q.find(before); atEnd && found {
		// The time of this picture is after the last decoding time. Thus calculate it from the picture before it.
		s := q.slots[index]
		if p.PTS = s.time; s.time != avutil.NoTimestamp {
			p.PTS = avutil.AddSaturated(s.time, s.duration)
		}
		q.addSlots(p.place, p.PTS, p.Duration, p.fields)
	} else {
		warn(fmt.Sprintf("No timestamp for POC %d in tree", p.position))
	}
	if !atEnd {
		q.discardOld(warn)
	}
	return p.Packet
}

// remove removes the slots of a picture.
//
// Parameters:
//   - index: the index of the first slot.
//   - p: the packet of the picture.
func (q *Queue) remove(index int, p waitingPacket) {
	time := q.slots[index].time
	next := p.place
	for range p.fields {
		s := q.slots[index]
		if s.time != time {
			return
		}
		if time != avutil.NoTimestamp {
			time += s.duration / int64(p.fields) // The time of the second field.
		}
		q.slots = slices.Delete(q.slots, index, index+1)
		next.position++
		var found bool
		if index, found = q.find(next); !found {
			return
		}
	}
}

// discardOld removes the oldest slots if there are too many. The slots of damaged pictures stay in the queue, because no packet
// uses them.
//
// Parameters:
//   - warn: gets a message for each slot.
func (q *Queue) discardOld(warn func(string)) {
	const mostDamaged = 32
	for len(q.slots) > q.pending+2*mostDamaged {
		oldest := 0
		for i, s := range q.slots {
			if s.serial < q.slots[oldest].serial {
				oldest = i
			}
		}
		s := q.slots[oldest]
		warn(fmt.Sprintf("Evicting unconsumed POC %d, GOP %d", s.position, s.sequence))
		q.slots = slices.Delete(q.slots, oldest, oldest+1)
	}
}

// filter is the bitstream filter dts2pts.
type filter struct {
	codec  *Codec
	stream *cbs.Stream
	delay  int
	warn   func(string)
	finder Finder
	queue  Queue
}

// newFilter makes the filter dts2pts.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newFilter(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	stream, err := cbs.NewStream(format.ID)
	if err != nil {
		return nil, err
	}
	f := &filter{codec: codecs[format.ID], stream: stream, delay: format.VideoDelay, warn: format.Warn}
	stream.Types = f.codec.Types
	f.start()
	if len(format.Extradata) > 0 {
		if _, err := stream.Read(format.Extradata, true); err != nil {
			f.warn("Failed to parse extradata: " + err.Error())
		}
	}
	return f, nil
}

// start prepares for the first packet, or for the first packet after a seek.
func (f *filter) start() {
	f.queue = Queue{mostSequences: f.codec.Waiting}
	f.finder = f.codec.New(f.stream.Codec, f.delay, &f.queue)
}

// Flush implements [avcodec.Flusher].
func (f *filter) Flush() {
	for _, p := range f.queue.packets {
		p.Release()
	}
	f.stream.Codec.Reset()
	f.start()
}

// Filter implements [avcodec.BitstreamFilter].
func (f *filter) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	atEnd := p == nil
	var err error
	if !atEnd {
		err = f.add(p)
	}
	for len(f.queue.packets) > 0 && (atEnd || len(f.queue.packets) == f.codec.Waiting) {
		p := f.queue.take(atEnd, f.warn)
		emitErr := emit(p)
		p.Release()
		if emitErr != nil {
			return emitErr
		}
	}
	return err
}

// add reads the pictures of a packet and adds the packet to the queue.
//
// Parameters:
//   - p: the packet.
func (f *filter) add(p *avcodec.Packet) error {
	if data := p.SideData.Get(avcodec.SideNewExtradata); data != nil {
		if _, err := f.stream.Read(data, true); err != nil {
			return fmt.Errorf("the new global header: %w", err)
		}
	}
	units, err := f.stream.Read(p.Data, false)
	if err != nil {
		return err
	}
	q := &f.queue
	q.current, q.time, q.length = p, p.DTS, p.Duration
	err = f.finder.Find(units, q)
	q.current = nil
	return err
}
