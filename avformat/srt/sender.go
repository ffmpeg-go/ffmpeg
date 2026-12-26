// The sender of SRT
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
	"encoding/binary"
	"slices"
	"time"
)

// outgoing is a packet that the receiver does not have yet.
type outgoing struct {
	header
	added     time.Time
	contents  []byte // The memory for the header and the data.
	encrypted bool
	isLost    bool // The receiver asked for the packet.
}

// sender keeps the packets until the receiver has them.
type sender struct {
	pace     congestion
	isLive   bool
	limit    int           // The largest number of packets in the memory.
	patience time.Duration // The age at which a packet is not useful, or zero.
	start    time.Time     // The time zero of the packets.
	target   uint32
	keys     *keys
	key      int // The key that encrypts the packets, or zero.
	refresh  refresher
	first    uint32 // The number of the first packet in the memory.
	packets  []*outgoing
	sent     int      // The number of packets in the memory that the program sent one time or more.
	missing  []uint32 // The numbers of the missing packets, in ascending order.
	end      uint32   // The receiver has no space for this packet and for later packets.
	message  uint32
	next     time.Time // The program can send the next packet at this time.
	progress time.Time // The time of the last progress.
	attempts int       // The number of times that the program sent all packets again without progress.
	free     []*outgoing
}

// add adds a message to the memory. The caller makes sure that there is space.
//
// Parameters:
//   - data: the data.
//   - payload: the largest number of bytes in a packet.
//   - now: the present time.
func (s *sender) add(data []byte, payload int, now time.Time) {
	flags := uint32(isFirst | isOrdered)
	if s.message = (s.message + 1) % messageNumbers; s.message == 0 {
		s.message = 1
	}
	if len(s.packets) == 0 {
		s.progress = now
	}
	for {
		n := min(payload, len(data))
		p := &outgoing{}
		if last := len(s.free) - 1; last >= 0 {
			p, s.free = s.free[last], s.free[:last]
		}
		if n == len(data) {
			flags |= isLast
		}
		number := advance(s.first, len(s.packets))
		*p = outgoing{added: now, contents: p.contents[:0], header: header{
			kind: typeData, info: number, message: flags | s.message, time: uint32(now.Sub(s.start).Microseconds()), target: s.target,
		}}
		p.contents = append(p.append(p.contents), data[:n]...)
		s.packets = append(s.packets, p)
		s.pace.onData(n, now)
		if data, flags = data[n:], flags&^isFirst; len(data) == 0 {
			return
		}
	}
}

// send sends the packets for which the time has come.
//
// Parameters:
//   - now: the present time.
//   - write: sends a packet.
func (s *sender) send(now time.Time, write func([]byte)) {
	const largestDelay = 20 * time.Millisecond // The program was busy. It does not send all packets of a longer time together.
	if s.next.Before(now.Add(-largestDelay)) {
		s.next = now.Add(-largestDelay)
	}
	for !s.next.After(now) {
		p := s.choose()
		if p == nil {
			// The time between packets starts again with the next packet.
			if s.next.Before(now) {
				s.next = now
			}
			return
		}
		write(p.contents)
		s.next = s.next.Add(s.pace.interval())
	}
}

// choose returns the next packet to send, or nil if there is none.
func (s *sender) choose() *outgoing {
	for len(s.missing) > 0 {
		p := s.packets[distance(s.first, s.missing[0])]
		s.missing = s.missing[1:]
		p.isLost = false
		p.message |= isSentAgain
		p.header.append(p.contents[:0])
		return p
	}
	if s.sent == len(s.packets) || s.sent >= s.pace.window() || distance(advance(s.first, s.sent), s.end) <= 0 {
		return nil
	}
	p := s.packets[s.sent]
	s.sent++
	if s.key != noKey && !p.encrypted {
		p.encrypted = true
		p.message |= uint32(s.key) << keyShift
		p.header.append(p.contents[:0])
		s.keys.apply(p.contents[headerSize:], p.info, s.key)
		s.refresh.count++
	}
	return p
}

// remove removes packets from the start of the memory.
//
// Parameters:
//   - count: the number of packets.
func (s *sender) remove(count int) {
	s.free = append(s.free, s.packets[:count]...)
	s.packets = slices.Delete(s.packets, 0, count)
	s.first = advance(s.first, count)
	s.sent = max(s.sent-count, 0)
	for len(s.missing) > 0 && distance(s.first, s.missing[0]) < 0 {
		s.missing = s.missing[1:]
	}
}

// confirm removes the packets that the receiver has.
//
// Parameters:
//   - number: the number of the first packet that the receiver does not have.
//   - now: the present time.
func (s *sender) confirm(number uint32, now time.Time) {
	if count := distance(s.first, number); count > 0 && count <= s.sent {
		s.remove(count)
		s.progress, s.attempts = now, 0
	}
}

// repeat marks the packets that the receiver asked for. The result has the packets that the program cannot send again.
//
// Parameters:
//   - spans: the numbers.
func (s *sender) repeat(spans []span) (gone []span) {
	for _, r := range spans {
		from, to := distance(s.first, r.first), distance(s.first, r.last)
		if from < 0 {
			gone = append(gone, span{r.first, advance(s.first, min(to, -1))})
		}
		for i := max(from, 0); i <= to && i < s.sent; i++ {
			s.repeatPacket(i)
		}
	}
	return gone
}

// repeatPacket marks a packet that the program must send again.
//
// Parameters:
//   - i: the position in the memory.
func (s *sender) repeatPacket(i int) {
	p := s.packets[i]
	if p.isLost {
		return
	}
	p.isLost = true
	at := len(s.missing)
	for at > 0 && distance(s.missing[at-1], p.info) < 0 {
		at--
	}
	s.missing = slices.Insert(s.missing, at, p.info)
}

// check removes the packets that are too old, and sends the last packets again if the receiver does not confirm them.
//
// The receiver cannot know that the last packets of a stream are missing, because no packet follows them.
//
// Parameters:
//   - now: the present time.
//   - path: the state of the connection.
func (s *sender) check(now time.Time, path *path) {
	if s.patience > 0 {
		count := 0
		for count < len(s.packets) && now.Sub(s.packets[count].added) > s.patience {
			count++
		}
		if count > 0 {
			s.remove(count)
		}
	}
	const extra, mostAttempts = 20 * time.Millisecond, 8
	if s.sent == 0 {
		s.progress = now
	} else if len(s.missing) == 0 && now.Sub(s.progress) > path.patience()*time.Duration(min(s.attempts, mostAttempts)+1)+extra {
		// For a live stream, the last packet is sufficient, because then the receiver asks for the others.
		from := 0
		if s.isLive {
			from = s.sent - 1
		}
		for i := from; i < s.sent; i++ {
			s.repeatPacket(i)
		}
		s.progress = now
		s.attempts++
	}
}

// refresher changes the key after a number of packets.
type refresher struct {
	interval  int // The number of packets for one key. It is zero if the program does not change the key.
	early     int // The number of packets between the message with a new key and its use.
	count     int // The number of packets with the present key.
	message   []byte
	announced bool      // The receiver must get the new key.
	at        time.Time // The time of the last message.
}

// changeKey makes a new key, or starts to use it. The result is the message for the receiver, or nil.
//
// Parameters:
//   - now: the present time.
//   - path: the state of the connection.
func (s *sender) changeKey(now time.Time, path *path) []byte {
	r := &s.refresh
	if s.key == noKey || r.interval == 0 {
		return nil
	}
	other := evenKey + oddKey - s.key
	switch {
	case r.count >= r.interval && r.message != nil:
		s.key, r.count, r.message = other, 0, nil
	case r.count >= r.interval-r.early && r.message == nil:
		s.keys.renew(other, s.keys.size())
		r.message, _ = s.keys.message(evenKey | oddKey)
		r.announced = true
	case !r.announced || now.Sub(r.at) < path.patience():
		return nil
	}
	r.at = now
	return r.message
}

// answered examines the answer to the message with the keys.
//
// Parameters:
//   - message: the message. It is the same as the one of this program.
func (r *refresher) answered(message []byte) {
	if slices.Equal(message, r.message) {
		r.announced = false
	}
}

// acknowledgement is the message in which the receiver tells what it has.
type acknowledgement struct {
	number          uint32 // The first packet that it does not have.
	trip, change    time.Duration
	space           int
	speed, capacity float64
	isFull          bool // The other fields have values.
}

// append writes the message.
//
// Parameters:
//   - b: the function adds the message here.
//   - packetSize: the mean size of a packet.
func (a *acknowledgement) append(b []byte, packetSize int) []byte {
	for _, v := range []uint32{
		a.number, uint32(a.trip.Microseconds()), uint32(a.change.Microseconds()), uint32(a.space),
		uint32(a.speed), uint32(a.capacity), uint32(a.speed * float64(packetSize)),
	} {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return b
}

// parseAcknowledgement reads the message.
//
// Parameters:
//   - b: the message.
func parseAcknowledgement(b []byte) (a acknowledgement, err error) {
	var values [6]uint32
	count := min(len(b)/4, len(values))
	if count == 0 {
		return a, errShort
	}
	for i := range count {
		values[i] = binary.BigEndian.Uint32(b[4*i:])
	}
	const fields = 4
	a = acknowledgement{
		number: values[0] % sequenceNumbers, trip: time.Duration(values[1]) * time.Microsecond, change: time.Duration(values[2]) * time.Microsecond,
		space: int(min(values[3], sequenceNumbers/4)), speed: float64(values[4]), capacity: float64(values[5]), isFull: count >= fields,
	}
	return a, nil
}
