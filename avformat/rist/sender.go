// The sender of RIST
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
	"math/rand/v2"
	"time"
)

// outgoing is a packet that the sender can send again.
type outgoing struct {
	data  []byte // The packet with its header.
	sent  time.Time
	again time.Time // The time of the last answer to a request.
	count int       // The number of answers.
}

// sender numbers the packets, and keeps them while the receiver can ask for them.
type sender struct {
	*options
	ring  []outgoing
	flow  uint32
	start time.Time
	next  uint16    // The number of the next packet.
	free  time.Time // The time at which the network is free again.
}

// newSender makes a sender.
//
// Parameters:
//   - o: the options.
//   - now: the present time.
func newSender(o *options, now time.Time) *sender {
	return &sender{options: o, ring: make([]outgoing, ringSize), flow: rand.Uint32() &^ againBit, start: now, free: now, next: uint16(rand.Uint32())}
}

// at returns the place of a packet.
//
// Parameters:
//   - number: the number.
func (s *sender) at(number uint16) *outgoing { return &s.ring[number%ringSize] }

// stamp returns the time for a packet in units of the clock.
//
// Parameters:
//   - now: the present time.
func (s *sender) stamp(now time.Time) uint32 {
	const second = uint64(time.Second / time.Microsecond)
	return uint32(uint64(now.Sub(s.start)/time.Microsecond) * clock / second)
}

// wait returns the time until the sender can send the next packet.
//
// Parameters:
//   - now: the present time.
func (s *sender) wait(now time.Time) time.Duration {
	const permitted = 5 * time.Millisecond // The sender can send this quantity of data in one group.
	wait := s.free.Sub(now) - permitted
	if old := s.at(s.next); len(old.data) > 0 {
		wait = max(wait, s.keep-now.Sub(old.sent))
	}
	return max(wait, 0)
}

// spend calculates the time that the network needs for a packet.
//
// Parameters:
//   - size: the size of the packet.
//   - now: the present time.
func (s *sender) spend(size int, now time.Time) {
	const headers, bitsInByte = 28, 8 // The headers of UDP and IP.
	if s.free.Before(now) {
		s.free = now
	}
	s.free = s.free.Add(time.Duration(int64(size+headers) * bitsInByte * int64(time.Second) / int64(s.bandwidth)))
}

// add makes the next packet.
//
// Parameters:
//   - data: the data.
//   - now: the present time.
func (s *sender) add(data []byte, now time.Time) []byte {
	p := s.at(s.next)
	*p = outgoing{data: appendData(p.data[:0], s.flow, s.next, s.stamp(now), data), sent: now}
	s.next++
	s.spend(len(p.data), now)
	return p.data
}

// last returns the last packet and the time at which the program sent it. The packet is empty if there is none.
func (s *sender) last() ([]byte, time.Time) {
	p := s.at(s.next - 1)
	if len(p.data) > 0 {
		p.data[sourcePosition+3] &^= againBit
	}
	return p.data, p.sent
}

// again returns a packet that the receiver asks for. The result is nil if the sender must not send it.
//
// Parameters:
//   - number: the number.
//   - now: the present time.
//   - trip: the time of a round trip. A second request in this time is too early.
func (s *sender) again(number uint16, now time.Time, trip time.Duration) []byte {
	const mostDelay = 100 * time.Millisecond
	p := s.at(number)
	switch {
	case s.next-1-number >= ringSize || len(p.data) == 0 || now.Sub(p.sent) > s.keep || p.count >= s.mostRetries:
		return nil
	case p.count > 0 && now.Sub(p.again) < trip:
		return nil
	case s.free.Sub(now) > mostDelay:
		return nil // More packets would only make the problem larger.
	}
	p.again = now
	p.count++
	p.data[sourcePosition+3] |= againBit
	s.spend(len(p.data), now)
	return p.data
}
