// The receiver of SRT
// Copyright (c) 2026 The ffmpeg-go authors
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

package srt

import (
	"time"
)

// incoming is a packet that the program did not read yet.
type incoming struct {
	data   []byte
	due    time.Time // The time at which the program can read the packet. It is zero for a file.
	exists bool
}

// receiver puts the packets in the correct order, and keeps them until their time.
type receiver struct {
	isLive  bool
	latency time.Duration // The time from the sender to the reader.
	base    time.Time     // The local time for the time zero of the sender.
	keys    *keys

	ring  []incoming // The packet with the number first is at the position start.
	start int
	first uint32 // The number of the next packet for the reader.
	next  uint32 // The number after the last packet that arrived.
	have  uint32 // The program has all packets before this number.

	time      int64         // The time of the last packet in microseconds.
	drift     time.Duration // The sum of the last differences between the two clocks.
	drifts    int           // The number of these differences.
	late      []lateSpan    // The missing packets that the program did not ask for yet, because they can still arrive.
	tolerance int           // The number of packets that can overtake a packet.

	arrivals arrivals
	missing  int // The number of packets that did not arrive in time.
	unknown  int // The number of packets with an unknown key.
}

// lateSpan is a range of missing packets.
type lateSpan struct {
	span
	left int // Ask for them after this number of packets.
}

// newReceiver makes a receiver.
//
// Parameters:
//   - size: the largest number of packets in the memory.
//   - first: the number of the first packet.
func newReceiver(size int, first uint32) *receiver {
	return &receiver{ring: make([]incoming, size), first: first, next: first, have: first}
}

// at returns the place of a packet.
//
// Parameters:
//   - i: the distance from the next packet for the reader.
func (r *receiver) at(i int) *incoming { return &r.ring[(r.start+i)%len(r.ring)] }

// space returns the number of packets for which there is memory.
func (r *receiver) space() int { return len(r.ring) - distance(r.first, r.have) }

// moment returns the local time of a packet.
//
// Parameters:
//   - stamp: the time in the packet. It has only 32 bits.
func (r *receiver) moment(stamp uint32) time.Time {
	passed := r.time + int64(int32(stamp-uint32(r.time)))
	r.time = max(r.time, passed)
	return r.base.Add(time.Duration(passed) * time.Microsecond)
}

// receive keeps a packet. The result has the numbers of the packets that are missing before it.
//
// Parameters:
//   - h: the header.
//   - data: the data. The function makes a copy.
//   - now: the present time.
func (r *receiver) receive(h *header, data []byte, now time.Time) (lost []span) {
	r.arrivals.add(h.info, now, h.message&isSentAgain != 0)
	position := distance(r.first, h.info)
	if position < 0 || position >= len(r.ring) {
		return nil
	}
	p := r.at(position)
	if p.exists {
		return nil
	}
	p.exists, p.data = true, append(p.data[:0], data...)
	if key := int(h.message >> keyShift & 3); key != noKey && (r.keys == nil || !r.keys.apply(p.data, h.info, key)) {
		p.data = p.data[:0] // The reader ignores the packet.
		r.unknown++
	}
	if p.due = (time.Time{}); r.isLive {
		p.due = r.moment(h.time).Add(r.latency)
	}
	if gap := distance(r.next, h.info); gap >= 0 {
		if gap > 0 {
			lost = r.lose(span{r.next, advance(h.info, -1)})
		}
		r.next = advance(h.info, 1)
	} else {
		r.arrived(h.info)
	}
	r.advance()
	return append(lost, r.overtaken()...)
}

// lose returns the packets that the program must ask for immediately.
//
// Parameters:
//   - s: the missing packets.
func (r *receiver) lose(s span) []span {
	if r.tolerance == 0 {
		return []span{s}
	}
	r.late = append(r.late, lateSpan{s, r.tolerance + 1})
	return nil
}

// arrived removes a packet from the list of late packets.
//
// Parameters:
//   - number: the number.
func (r *receiver) arrived(number uint32) {
	for i, l := range r.late {
		if distance(l.first, number) < 0 || distance(number, l.last) < 0 {
			continue
		}
		rest := r.late[i+1:]
		list := r.late[:i:i]
		if l.first != number {
			list = append(list, lateSpan{span{l.first, advance(number, -1)}, l.left})
		}
		if l.last != number {
			list = append(list, lateSpan{span{advance(number, 1), l.last}, l.left})
		}
		r.late = append(list, rest...)
		return
	}
}

// overtaken returns the late packets that the program must ask for now.
func (r *receiver) overtaken() (lost []span) {
	kept := r.late[:0]
	for _, l := range r.late {
		if l.left--; l.left <= 0 {
			lost = append(lost, l.span)
		} else {
			kept = append(kept, l)
		}
	}
	r.late = kept
	return lost
}

// advance finds the first missing packet.
func (r *receiver) advance() {
	if distance(r.have, r.first) > 0 {
		r.have = r.first
	}
	for r.have != r.next && r.at(distance(r.first, r.have)).exists {
		r.have = advance(r.have, 1)
	}
}

// gaps returns all missing packets.
func (r *receiver) gaps() (lost []span) {
	for i, end := distance(r.first, r.have), distance(r.first, r.next); i < end; i++ {
		if r.at(i).exists {
			continue
		}
		number := advance(r.first, i)
		if last := len(lost) - 1; last >= 0 && advance(lost[last].last, 1) == number {
			lost[last].last = number
		} else {
			lost = append(lost, span{number, number})
		}
	}
	return lost
}

// drop ignores packets that the sender does not send.
//
// Parameters:
//   - s: the numbers.
func (r *receiver) drop(s span) {
	if end := distance(r.next, advance(s.last, 1)); end > 0 && end < len(r.ring) {
		r.next = advance(s.last, 1)
	}
	for i := max(distance(r.first, s.first), 0); i <= distance(r.first, s.last) && i < len(r.ring); i++ {
		if p := r.at(i); !p.exists {
			p.exists, p.data, p.due = true, p.data[:0], time.Time{}
			r.missing++
		}
	}
	r.advance()
}

// skip removes the first packet from the memory.
func (r *receiver) skip() {
	r.at(0).exists = false
	r.start = (r.start + 1) % len(r.ring)
	r.first = advance(r.first, 1)
}

// read returns the next packet for the reader. If there is none, the result is nil and the time to wait. The wait is zero if the program
// must first receive a packet.
//
// Parameters:
//   - now: the present time.
//   - ended: true if no more packets can arrive.
//
// The data is valid until the next call of a function.
func (r *receiver) read(now time.Time, ended bool) (data []byte, wait time.Duration) {
	for r.first != r.next {
		i, end := 0, distance(r.first, r.next)
		for i < end && !r.at(i).exists {
			i++
		}
		if i == end {
			break // The last packets are missing.
		}
		p := r.at(i)
		if i > 0 && !r.isLive && !ended {
			break
		}
		if wait := p.due.Sub(now); r.isLive && !p.due.IsZero() && wait > 0 {
			return nil, wait
		}
		// It is time for this packet, thus the missing packets before it are too late.
		for r.missing += i; i > 0; i-- {
			r.skip()
		}
		r.skip()
		r.advance()
		if len(p.data) > 0 {
			return p.data, 0
		}
	}
	return nil, 0
}

// adjust corrects the difference between the clocks of the two computers.
//
// Parameters:
//   - stamp: the time in a packet that the sender sent immediately.
//   - now: the time of its arrival.
//   - later: the difference between the present round trip and the usual one. A longer way is not a different clock.
func (r *receiver) adjust(stamp uint32, now time.Time, later time.Duration) {
	const samples, permitted = 1000, 5 * time.Millisecond
	r.drift += now.Sub(r.moment(stamp)) - later/2
	if r.drifts++; r.drifts == samples {
		if mean := r.drift / samples; mean.Abs() > permitted {
			r.base = r.base.Add(mean)
		}
		r.drift, r.drifts = 0, 0
	}
}

// arrivals measures the speed of the packets.
type arrivals struct {
	last       time.Time
	interval   float64 // The mean time between two packets in seconds.
	pair       time.Time
	pairNumber uint32
	gap        float64 // The mean time between two packets that the sender sent immediately after each other.
}

// add measures a packet.
//
// Parameters:
//   - number: the number.
//   - now: the present time.
//   - isAgain: true if the sender sent the packet again.
func (a *arrivals) add(number uint32, now time.Time, isAgain bool) {
	const memory, pairMask, longest = 16, 15, 1.0
	mean := func(value *float64, passed float64) {
		if *value == 0 {
			*value = passed
		}
		*value = average(*value, passed, memory)
	}
	if passed := now.Sub(a.last).Seconds(); !a.last.IsZero() && passed < longest {
		mean(&a.interval, passed)
	}
	a.last = now
	if isAgain {
		return
	}
	// The sender does not wait after each 16th packet. The time to the next packet shows how fast the network can be.
	if number&pairMask == 0 {
		a.pair, a.pairNumber = now, number
	} else if number&pairMask == 1 && number == a.pairNumber+1 {
		mean(&a.gap, now.Sub(a.pair).Seconds())
	}
}

// speeds returns the number of packets in a second, and the number that the network could transport.
func (a *arrivals) speeds() (speed, capacity float64) {
	const fastest = 1e6
	if a.interval > 0 {
		speed = min(1/a.interval, fastest)
	}
	if a.gap > 0 {
		capacity = min(1/a.gap, fastest)
	}
	return speed, capacity
}
