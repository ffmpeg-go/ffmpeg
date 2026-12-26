// Tests for the packets of RIST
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
	"bytes"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// usual returns options with some values of the user.
//
// Parameters:
//   - values: the values.
func usual(values map[string]string) *options {
	o := new(options)
	o.read(avutil.NewOptions(values))
	return o
}

// TestData writes and reads data packets, also with the optional parts of the header.
func TestData(t *testing.T) {
	b := appendData(nil, 0x12345678, 65535, 1<<31, []byte("data"))
	p, valid := parseData(b)
	if !valid || !isRTP(b) || isControl(b) || p.flow != 0x12345678 || p.number != 65535 || p.stamp != 1<<31 || p.isAgain || string(p.data) != "data" {
		t.Errorf("got %+v", p)
	}
	b[0] |= padding | extension | 1
	b[sourcePosition+3] |= againBit
	rest := append([]byte{1, 2, 3, 4, 'R', 'I', 0, 1, 0x80, 0x60, 0, 0}, bytes.Repeat([]byte{7}, 188)...)
	p, valid = parseData(append(append(b[:rtpHeaderSize:rtpHeaderSize], rest...), 0, 2))
	if !valid || !p.isAgain || p.flow != 0x12345678 || len(p.data) != 3*188 || p.data[0] != 0x47 || p.data[188+2] != 0xFF || p.data[2*188] != 7 {
		t.Errorf("got %v, %+v", valid, p)
	}
	for size := rtpHeaderSize; size < rtpHeaderSize+len(rest); size++ {
		parseData(append(b[:rtpHeaderSize:rtpHeaderSize], rest...)[:size]) // It must not fail.
	}
}

// TestLost writes and reads the messages that ask for packets.
func TestLost(t *testing.T) {
	want := []uint16{5, 65534, 65535, 0, 9}
	b := appendName(appendMessage(nil, receiverReport, 0, 1), 1, "a name")
	b = appendMessage(b, special, lostRanges, 1, lostWords(want)...)
	b = appendMessage(b, lostBits, 1, 1, 0, 100<<16|0x8001)
	var got []uint16
	count := 0
	eachMessage(b, func(kind, _ byte, _ uint32, body []byte) {
		count++
		if kind == special || kind == lostBits {
			eachLost(body[4:], kind == lostBits, func(n uint16) { got = append(got, n) })
		}
	})
	if want = append(want, 100, 101, 116); !slices.Equal(got, want) || count != 4 {
		t.Errorf("got %v in %d messages, want %v", got, count, want)
	}
}

// TestReceiver receives packets that are missing, late, or not in the correct order, near the overflow of the numbers and of the time.
func TestReceiver(t *testing.T) {
	now := time.Now()
	r := newReceiver(usual(map[string]string{"buffer": "100", "reorder-buffer": "10"}))
	const ticks = clock / 1000 // One packet in each millisecond.
	first, stamp := uint16(65534), ^uint32(0)-ticks
	send := func(i int, isAgain bool) {
		r.receive(&dataPacket{flow: 2, number: first + uint16(i), stamp: stamp + uint32(i*ticks), isAgain: isAgain, data: []byte{byte(i)}},
			now.Add(time.Duration(i)*time.Millisecond), time.Millisecond)
	}
	send(1, true) // The stream does not start with a packet that the sender sends again.
	for _, i := range []int{0, 4, 2, 2, 5} {
		send(i, false)
	}
	if lost := r.lost(now, 0); len(lost) != 0 {
		t.Errorf("the receiver asks for %v too early", lost)
	}
	if lost := r.lost(now.Add(15*time.Millisecond), time.Second); !slices.Equal(lost, []uint16{first + 1, first + 3}) {
		t.Errorf("the receiver asks for %v", lost)
	}
	send(3, true)
	if lost := r.lost(now.Add(20*time.Millisecond), time.Second); len(lost) != 0 {
		t.Errorf("the receiver asks for %v again too early", lost)
	}
	if data, wait := r.read(now); data != nil || wait != 100*time.Millisecond {
		t.Errorf("got %v and the wait %v before the time", data, wait)
	}
	var got []byte
	for {
		data, _ := r.read(now.Add(200 * time.Millisecond))
		if data == nil {
			break
		}
		got = append(got, data...)
	}
	if want := []byte{0, 2, 3, 4, 5}; !bytes.Equal(got, want) || r.missing != 1 {
		t.Errorf("got the packets %v and %d missing packets, want %v", got, r.missing, want)
	}
}

// TestQueue fills the memory of a receiver.
func TestQueue(t *testing.T) {
	for _, value := range []string{"0", "1"} {
		now := time.Now()
		r := newReceiver(usual(map[string]string{"fifo_size": "32", "overrun_nonfatal": value}))
		for i := range uint16(40) {
			r.receive(&dataPacket{number: i, data: []byte{1}}, now, 0)
		}
		if err := r.checkQueue(now); err != nil {
			t.Error("the packets are not too old:", err)
		}
		if err := r.checkQueue(now.Add(2 * time.Second)); (err == nil) != r.ignoresOverrun {
			t.Errorf("got the error %v for the option %s", err, value)
		}
		if r.ignoresOverrun && r.missing != 8 {
			t.Errorf("the program lost %d packets", r.missing)
		}
		for i := range uint16(3) { // A jump of the numbers must not fail.
			r.receive(&dataPacket{number: 41 + i*30000, data: []byte{1}}, now, 0)
		}
	}
}

// nowhere is a tunnel that sends no packets.
type nowhere struct{ mainTunnel }

// send implements [tunnel].
func (*nowhere) send(*peer, []byte, bool) {}

// keepAlive implements [tunnel].
func (*nowhere) keepAlive(*peer) {}

// FuzzPackets gives random packets to an input and to an output. The first byte of each packet is its size divided by 4.
func FuzzPackets(f *testing.F) {
	add := func(b []byte) {
		b = append([]byte{hasNumber, 1 << versionShift, 0x88, 0xB6, 0, 0, 0, 0, 0, 0, 0, 0}, b...)
		f.Add(append([]byte{byte(len(b) / 4)}, b...))
	}
	name := appendName(appendMessage(nil, senderReport, 0, 2, 0, 1, 2, 3, 4), 2, "name")
	add(name)
	add(appendMessage(name, special, echoRequest, 2, specialName, 1, 2, 3))
	add(appendMessage(name, special, lostRanges, 2, lostWords([]uint16{1, 2, 3, 5})...))
	add(appendData(nil, 2, 7, 1, make([]byte, 40)))
	f.Fuzz(func(t *testing.T, data []byte) {
		now := time.Now()
		o := usual(nil)
		in, out := newLink(o), newLink(o)
		i, s := &input{link: in, receiver: newReceiver(o)}, &output{link: out, sender: newSender(o, now)}
		in.role, out.role, in.tunnel, out.tunnel = i, s, new(nowhere), new(nowhere)
		s.sender.next = 0
		address := netip.MustParseAddrPort("127.0.0.1:1000")
		for len(data) > 1 {
			size := min(4*int(data[0]), len(data)-1)
			packet := data[1 : 1+size]
			data = data[1+size:]
			s.sender.add([]byte{1}, now)
			in.accept(bytes.Clone(packet), address, now)
			out.accept(bytes.Clone(packet), address, now)
			now = now.Add(100 * time.Millisecond)
			i.check(now)
			i.receiver.read(now)
		}
	})
}
