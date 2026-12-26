// The speed of an SRT sender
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
	"math"
	"time"
)

// path is what a sender knows about the connection.
type path struct {
	trip, change time.Duration // The time of a round trip, and its usual difference.
	speed        float64       // The number of packets in a second that the receiver gets.
	capacity     float64       // The number of packets in a second that the network could transport.
}

// usualTrip is the time of a round trip before the first measurement.
const usualTrip = 100 * time.Millisecond

// measure adds a measurement of the round trip.
//
// Parameters:
//   - trip: the time.
//   - first: true for the first measurement.
func (p *path) measure(trip time.Duration, first bool) {
	if first {
		p.trip, p.change = trip, trip/2
		return
	}
	p.change = (3*p.change + (trip - p.trip).Abs()) / 4
	p.trip = (7*p.trip + trip) / 8
}

// patience is the time after which an answer is late.
func (p *path) patience() time.Duration { return p.trip + 4*p.change }

// congestion controls the speed of a sender.
type congestion interface {
	// interval returns the time between two packets.
	interval() time.Duration
	// window returns the largest number of packets that the receiver did not confirm yet.
	window() int
	// onConfirm tells that the receiver has all packets before a number.
	onConfirm(p *path, number uint32, now time.Time)
	// onLoss tells that packets are missing.
	//
	// Parameters: the path, the first missing packet, the last packet that the program sent, and the number of missing packets.
	onLoss(p *path, first, sent uint32, count int)
	// onData tells that the program wants to send data.
	onData(size int, now time.Time)
}

// constantSpeed is the control for live streams. The data has a speed of its own, thus the program only limits it.
type constantSpeed struct {
	limit    float64 // The number of bytes in a second.
	estimate bool    // Calculate the limit from the speed of the data.
	overhead float64 // The part that is available for packets that the program sends again.
	least    float64 // The smallest speed for the estimate.
	size     float64 // The mean size of a packet.

	bytes float64
	since time.Time
}

// fastest is the speed without a limit: 1 Gbit/s.
const fastest = 1e9 / 8

// newConstantSpeed makes a [constantSpeed].
//
// Parameters:
//   - o: the options.
func newConstantSpeed(o *options) *constantSpeed {
	c := &constantSpeed{limit: float64(o.bandwidth), overhead: 1 + float64(o.overhead)/100, size: float64(o.payload + headerSize + networkHeaders)}
	switch {
	case o.bandwidth < 0:
		c.limit = fastest
	case o.bandwidth == 0 && o.inputBandwidth > 0:
		c.limit = float64(o.inputBandwidth) * c.overhead
	case o.bandwidth == 0:
		c.estimate, c.limit = true, fastest
	}
	return c
}

func (c *constantSpeed) interval() time.Duration { return time.Duration(c.size / c.limit * 1e9) }
func (c *constantSpeed) window() int             { return math.MaxInt32 }

func (c *constantSpeed) onConfirm(*path, uint32, time.Time) {}
func (c *constantSpeed) onLoss(*path, uint32, uint32, int)  {}

func (c *constantSpeed) onData(size int, now time.Time) {
	const memory = 128
	size += headerSize + networkHeaders
	c.size = average(c.size, float64(size), memory)
	if !c.estimate {
		return
	}
	if c.since.IsZero() {
		c.since = now
	}
	c.bytes += float64(size)
	if passed := now.Sub(c.since); passed >= time.Second {
		c.limit = c.bytes / passed.Seconds() * c.overhead
		c.bytes, c.since = 0, now
	}
}

// searchedSpeed is the control for files. It finds the largest speed at which the network does not lose packets. Refer to section 5.2 of
// the specification of SRT (draft-sharabayko-srt).
type searchedSpeed struct {
	most     float64 // The shortest time between two packets in microseconds, or zero.
	starting bool    // The number of packets grows until the first loss.
	size     float64 // The largest size of a packet in bits.
	period   float64 // The time between two packets in microseconds.
	packets  float64 // The number of packets that can wait for a confirmation.

	last         uint32    // The last confirmed number.
	changed      time.Time // The time of the last change of the speed.
	hasLoss      bool
	lostPeriod   float64 // The period at the last loss.
	lostAt       uint32  // The last packet that the program sent before it reduced the speed.
	losses, mean float64
	reductions   int
}

const (
	searchInterval = 10 * time.Millisecond
	firstWindow    = 16
)

// newSearchedSpeed makes a [searchedSpeed].
//
// Parameters:
//   - o: the options.
//   - first: the number of the first packet.
func newSearchedSpeed(o *options, first uint32) *searchedSpeed {
	s := &searchedSpeed{starting: true, size: float64(o.segment) * 8, period: 1, packets: firstWindow, last: first, lostPeriod: 1, lostAt: advance(first, -1)}
	if o.bandwidth > 0 {
		s.most = float64(o.segment) / float64(o.bandwidth) * 1e6
	}
	return s
}

func (s *searchedSpeed) interval() time.Duration {
	return time.Duration(max(s.period, s.most) * float64(time.Microsecond))
}
func (s *searchedSpeed) window() int           { return int(s.packets) }
func (s *searchedSpeed) onData(int, time.Time) {}

// finish ends the first part of the search.
//
// Parameters:
//   - p: the connection.
func (s *searchedSpeed) finish(p *path) {
	s.starting = false
	if s.period = float64((p.trip + searchInterval).Microseconds()) / s.packets; p.speed > 0 {
		s.period = 1e6 / p.speed
	}
}

func (s *searchedSpeed) onConfirm(p *path, number uint32, now time.Time) {
	const largestWindow = 1 << 14
	if now.Sub(s.changed) < searchInterval {
		return
	}
	s.changed = now
	if s.starting {
		s.packets += float64(distance(s.last, number))
		if s.last = number; s.packets > largestWindow {
			s.finish(p)
		}
		return
	}
	s.packets = float64(p.speed*(p.trip+searchInterval).Seconds()) + firstWindow
	if s.hasLoss {
		s.hasLoss = false
		return
	}
	// The speed grows more if the difference to the capacity of the network is large.
	const share, factor = 9, 1.5e-6
	capacity := min(2e6/s.lostPeriod, p.capacity)
	free := capacity - 1e6/s.period
	if s.period > s.lostPeriod {
		free = min(free, capacity/share)
	}
	least := 8 / s.size
	more := least
	if free > 0 {
		more = max(math.Pow(10, math.Ceil(math.Log10(free*s.size)))*factor*least, least)
	}
	interval := float64(searchInterval.Microseconds())
	s.period = s.period * interval / (float64(s.period*more) + interval)
}

func (s *searchedSpeed) onLoss(p *path, first, sent uint32, count int) {
	const permitted, slower, memory, mostReductions = 0.02, 1.03, 0.03, 5
	if s.starting {
		s.finish(p)
	}
	s.hasLoss = true
	if inFlight := float64(p.trip.Microseconds()) / s.period; float64(count) < permitted*inFlight {
		s.lostPeriod = s.period
		return
	}
	switch {
	case distance(s.lostAt, first) > 0:
		s.lostPeriod = s.period
		s.mean = math.Ceil(float64(s.mean*(1-memory)) + float64(s.losses*memory))
		s.losses, s.reductions = 1, 1
	case s.reductions < mostReductions && math.Mod(s.losses+1, max(s.mean, 1)) == 0:
		s.losses++
		s.reductions++
	default:
		s.losses++
		return
	}
	s.period = math.Ceil(s.period * slower)
	s.lostAt = sent
}

// average changes a mean value a little in the direction of a new value.
//
// Parameters:
//   - mean: the mean value until now.
//   - value: the new value.
//   - memory: the approximate number of values that have an effect on the result.
func average(mean, value, memory float64) float64 { return mean + float64((value-mean)/memory) }
