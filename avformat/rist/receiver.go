// The receiver of RIST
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

package rist

import (
	"errors"
	"math"
	"slices"
	"time"
)

// ringSize is the number of packets in the memory. The packets have numbers of 16 bits, thus it cannot be larger.
const ringSize = 1 << 15

// incoming is the place for a packet that the program did not read yet.
type incoming struct {
	data   []byte
	time   time.Time // The time at which the sender sent the packet, on the local clock.
	exists bool
}

// request is a missing packet.
type request struct {
	number int64
	next   time.Time // The time for the next message to the sender.
	count  int       // The number of messages.
}

// receiver puts the packets in the correct order, and keeps them until their time.
type receiver struct {
	*options
	ring    []incoming
	flow    uint32
	started bool
	first   int64 // The number of the next packet for the reader.
	next    int64 // The number after the last packet that arrived.
	base    time.Time
	ticks   int64 // The time of the last packet in units of the clock.
	late    int   // The number of packets in sequence that are too old.
	missing int   // The number of packets that did not arrive in time.

	requests []request
	samples  []time.Duration // The differences between the times of the packets and the local time.
}

// newReceiver makes a receiver.
//
// Parameters:
//   - o: the options.
func newReceiver(o *options) *receiver {
	return &receiver{options: o, ring: make([]incoming, ringSize)}
}

// at returns the place of a packet.
//
// Parameters:
//   - number: the number.
func (r *receiver) at(number int64) *incoming { return &r.ring[number%ringSize] }

// restart prepares the receiver for a new stream.
//
// Parameters:
//   - p: the first packet.
//   - now: the present time.
func (r *receiver) restart(p *dataPacket, now time.Time) {
	for i := range r.ring {
		r.ring[i].exists = false
	}
	r.flow, r.started, r.late = p.flow, true, 0
	const numbers = 1 << 16 // The full numbers are always positive.
	r.first = numbers + int64(p.number)
	r.next = r.first
	r.ticks = int64(p.stamp)
	r.requests, r.samples = r.requests[:0], r.samples[:0]
	r.base = now.Add(-r.elapsed(r.ticks))
}

// elapsed converts units of the clock.
//
// Parameters:
//   - ticks: the number of units.
func (r *receiver) elapsed(ticks int64) time.Duration {
	return time.Duration(ticks/clock)*time.Second + time.Duration(ticks%clock)*time.Second/clock
}

// moment returns the local time at which the sender sent a packet.
//
// Parameters:
//   - p: the packet.
//   - number: the full number of the packet.
//   - now: the present time.
func (r *receiver) moment(p *dataPacket, number int64, now time.Time) time.Time {
	if r.usesArrival {
		for n := number + 1; p.isAgain && n < r.next; n++ {
			if other := r.at(n); other.exists {
				return other.time
			}
		}
		return now
	}
	ticks := r.ticks + int64(int32(p.stamp-uint32(r.ticks)))
	if p.isAgain {
		return r.base.Add(r.elapsed(ticks))
	}
	const jump = 2 * time.Second
	if passed := now.Sub(r.base.Add(r.elapsed(ticks))); passed.Abs() > jump+r.latency {
		// The clock of the sender started again.
		r.base, r.samples = r.base.Add(passed), r.samples[:0]
	} else {
		r.adjust(passed)
	}
	r.ticks = max(r.ticks, ticks)
	return r.base.Add(r.elapsed(ticks))
}

// adjust corrects the difference between the speeds of the two clocks.
//
// Parameters:
//   - passed: the time between the calculated time of a packet and its arrival.
func (r *receiver) adjust(passed time.Duration) {
	const enough = 2048
	if r.samples = append(r.samples, passed); len(r.samples) == enough {
		slices.Sort(r.samples)
		r.base, r.samples = r.base.Add(r.samples[enough/2]), r.samples[:0]
	}
}

// receive keeps a packet.
//
// Parameters:
//   - p: the packet. The function copies the data.
//   - now: the present time.
//   - trip: the time of a round trip to the sender.
func (r *receiver) receive(p *dataPacket, now time.Time, trip time.Duration) {
	const mostLate = 100
	if !r.started || r.flow != p.flow || r.late > mostLate {
		if p.isAgain {
			return
		}
		r.restart(p, now)
	}
	number := r.next + int64(int16(p.number-uint16(r.next)))
	if number < r.first {
		if !p.isAgain {
			r.late++
		}
		return
	}
	if number >= r.first+ringSize {
		r.missing += int(number - ringSize - r.first + 1)
		for ; r.first <= number-ringSize; r.first++ {
			r.at(r.first).exists = false
		}
		r.next = max(r.next, r.first)
	}
	r.late = 0
	place := r.at(number)
	if place.exists {
		return
	}
	place.time = r.moment(p, number, now)
	place.data, place.exists = append(place.data[:0], p.data...), true
	// Packets can overtake each other, thus the receiver waits a short time before it asks for a packet.
	for wait := now.Add(max(trip/2, r.reorder)); r.next < number; r.next++ {
		r.requests = append(r.requests, request{number: r.next, next: wait})
	}
	r.next = max(r.next, number+1)
}

// lost returns the packets that the receiver must ask for now.
//
// Parameters:
//   - now: the present time.
//   - trip: the time of a round trip to the sender. The receiver must not ask again before the answer can arrive.
func (r *receiver) lost(now time.Time, trip time.Duration) (numbers []uint16) {
	const most = 200
	kept := r.requests[:0]
	for _, q := range r.requests {
		if q.number < r.first || r.at(q.number).exists || q.count >= r.mostRetries {
			continue
		}
		if len(numbers) < most && !now.Before(q.next) {
			numbers = append(numbers, uint16(q.number))
			q.count++
			q.next = now.Add(trip + trip/10)
		}
		kept = append(kept, q)
	}
	r.requests = kept
	return numbers
}

// lostWords returns the items of a message that asks for packets.
//
// Parameters:
//   - numbers: the packets in ascending order.
func lostWords(numbers []uint16) []uint32 {
	words := []uint32{specialName}
	for i := 0; i < len(numbers); {
		more := 0
		for i+more+1 < len(numbers) && numbers[i+more+1] == numbers[i]+uint16(more+1) && more < math.MaxUint16 {
			more++
		}
		words = append(words, uint32(numbers[i])<<16|uint32(more))
		i += more + 1
	}
	return words
}

// checkQueue examines if the program reads the data fast enough.
//
// Parameters:
//   - now: the present time.
func (r *receiver) checkQueue(now time.Time) error {
	for r.first+int64(r.queue) < r.next {
		if p := r.at(r.first + int64(r.queue)); !p.exists || now.Before(p.time.Add(r.latency)) {
			return nil
		}
		if !r.ignoresOverrun {
			return errors.New("the queue for the packets is full; increase fifo_size, or use overrun_nonfatal to lose packets")
		}
		r.at(r.first).exists = false
		r.first++
		r.missing++
	}
	return nil
}

// read returns the next packet for the reader. If there is none, the result is nil and the time to wait. The wait is zero if the program
// must first receive a packet.
//
// Parameters:
//   - now: the present time.
//
// The data is valid until the next call of a function.
func (r *receiver) read(now time.Time) (data []byte, wait time.Duration) {
	for number := r.first; number < r.next; number++ {
		p := r.at(number)
		if !p.exists {
			continue
		}
		if wait := p.time.Add(r.latency).Sub(now); wait > 0 {
			return nil, wait
		}
		// It is time for this packet, thus the missing packets before it are too late.
		r.missing += int(number - r.first)
		r.first, p.exists = number+1, false
		if len(p.data) > 0 {
			return p.data, 0
		}
	}
	return nil, 0
}
