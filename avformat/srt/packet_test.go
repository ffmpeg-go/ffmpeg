// Tests for the packets of SRT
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
	"bytes"
	"crypto/aes"
	"encoding/hex"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestWrap compares the protection of a key with the example of RFC 3394, section 4.1.
func TestWrap(t *testing.T) {
	bytesOf := func(text string) []byte { b, _ := hex.DecodeString(text); return b }
	lock, _ := aes.NewCipher(bytesOf("000102030405060708090A0B0C0D0E0F"))
	secret, want := bytesOf("00112233445566778899AABBCCDDEEFF"), bytesOf("1FA68B0A8112B447AEF34BD8FB5A7B829D3E862371D2CFE5")
	if got := wrap(lock, secret); !bytes.Equal(got, want) {
		t.Errorf("got % x, want % x", got, want)
	}
	if got, valid := unwrap(lock, want); !valid || !bytes.Equal(got, secret) {
		t.Errorf("got % x", got)
	}
	want[0]++
	if _, valid := unwrap(lock, want); valid {
		t.Error("no error for a damaged key")
	}
}

// TestNumbers calculates with packet numbers near the overflow.
func TestNumbers(t *testing.T) {
	const last = sequenceNumbers - 1
	if advance(last, 2) != 1 || advance(1, -2) != last || distance(last, 1) != 2 || distance(1, last) != -2 {
		t.Error("the numbers are not correct after an overflow")
	}
	spans := []span{{5, 5}, {last, 3}}
	if got := parseSpans(appendSpans(nil, spans, 100)); !slices.Equal(got, spans) {
		t.Errorf("got %v, want %v", got, spans)
	}
}

// TestReceiver receives packets that are missing, late, or not in the correct order.
func TestReceiver(t *testing.T) {
	const size, first, latency = 8, sequenceNumbers - 2, 100 * time.Millisecond
	start := time.Now()
	r := newReceiver(size, first)
	r.isLive, r.latency, r.base = true, latency, start
	send := func(i int) []span {
		return r.receive(&header{info: advance(first, i), time: uint32(i * 1000)}, []byte{byte(i)}, start)
	}
	send(0)
	if lost := send(3); !slices.Equal(lost, []span{{first + 1, 0}}) {
		t.Errorf("got the missing packets %v", lost)
	}
	send(2)
	send(2)
	if lost := r.gaps(); !slices.Equal(lost, []span{{first + 1, first + 1}}) || r.have != first+1 {
		t.Errorf("got the missing packets %v", lost)
	}
	if data, wait := r.read(start, false); data != nil || wait != latency {
		t.Errorf("got %v and the wait %v before the time", data, wait)
	}
	var got []byte
	for later := start.Add(2 * latency); ; {
		data, _ := r.read(later, false)
		if data == nil {
			break
		}
		got = append(got, data...)
	}
	if want := []byte{0, 2, 3}; !bytes.Equal(got, want) || r.missing != 1 {
		t.Errorf("got the packets %v and %d missing packets, want %v", got, r.missing, want)
	}
	if send(1); r.first != advance(first, 4) {
		t.Error("the program accepted a packet that is too late")
	}
}

// FuzzPackets gives random packets to a connection. The first byte of each packet is its size divided by 4.
func FuzzPackets(f *testing.F) {
	o := new(options)
	o.read(avutil.NewOptions(map[string]string{"passphrase": "a long password", "streamid": "name"}))
	g := o.base(1)
	g.kind = greetConclusion
	if err := o.request(&g, o.newKeys(0)); err != nil {
		f.Fatal(err)
	}
	add := func(h header, contents []byte) {
		h.target = 1
		b := append(h.append(nil), contents...)
		f.Add(append([]byte{byte(len(b) / 4)}, b...))
	}
	add(header{kind: typeHandshake}, g.append(nil))
	add(header{kind: typeUser, subtype: extensionKeys}, g.find(extensionKeys))
	add(header{kind: typeData, info: 3}, make([]byte, 40))
	add(header{kind: typeAck}, new(acknowledgement).append(nil, 100))
	add(header{kind: typeLoss}, appendSpans(nil, []span{{1, 1}, {2, 5}}, 100))
	add(header{kind: typeDropRequest}, make([]byte, 8))

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { conn.Close() })
	f.Fuzz(func(t *testing.T, data []byte) {
		now := time.Now()
		k := o.newKeys(0)
		c := &connection{
			socket: &socket{conn: conn, address: conn.LocalAddr().(*net.UDPAddr).AddrPort(), id: 1, start: now}, options: o,
			settings: settings{peer: 2, keys: k, answer: []byte{1}}, path: path{trip: usualTrip}, receiver: newReceiver(leastFuzzBuffer, 1),
			sender:   &sender{pace: newConstantSpeed(o), limit: leastFuzzBuffer, start: now, first: 1, keys: k, key: evenKey, end: leastFuzzBuffer},
			readable: make(chan struct{}, 1), writable: make(chan struct{}, 1), wake: make(chan struct{}, 1), done: make(chan struct{}),
		}
		c.receiver.keys = k
		for len(data) > 1 {
			size := min(4*int(data[0]), len(data)-1)
			packet := data[1 : 1+size]
			data = data[1+size:]
			if h, contents, valid := parse(packet); valid {
				c.sender.add([]byte{1, 2, 3}, 100, now)
				c.accept(&h, contents, now)
				if g, err := parseGreeting(contents); h.kind == typeHandshake && err == nil {
					answer := o.base(1)
					o.answer(g, &answer)
					o.conclude(g, k)
				}
				now = now.Add(tick)
				c.check(now)
				c.send(now)
				c.receiver.read(now, false)
			}
		}
	})
}

// leastFuzzBuffer is the size of the memory in packets.
const leastFuzzBuffer = 16

// TestAddresses writes and reads a greeting.
func TestAddresses(t *testing.T) {
	g := &greeting{version: version, flags: hasConfig, kind: greetConclusion, address: netip.MustParseAddr("1.2.3.4")}
	g.add(extensionStream, swapWords([]byte("a name")), hasConfig)
	b := g.append(nil)
	if b[32] != 4 || b[35] != 1 {
		t.Errorf("the address is % x", b[32:36])
	}
	got, err := parseGreeting(b)
	if err != nil || got.text(extensionStream) != "a name" {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := parseGreeting(b[:len(b)-1]); err == nil {
		t.Error("no error for a short message")
	}
}
