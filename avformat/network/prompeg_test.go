// Tests for the error correction of RTP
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

package network_test

import (
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestCorrection calculates each RTP packet from the other packets of its row and of its column. Refer to SMPTE 2022-1.
func TestCorrection(t *testing.T) {
	const columns, rows, tables, size = 4, 5, 3, 12 + 188
	port := nettest.Port(t, "udp")
	var sockets [3]net.PacketConn // They receive the media, the columns and the rows.
	for i := range sockets {
		var err error
		if sockets[i], err = net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port+2*i)); err != nil {
			t.Fatal(err)
		}
		defer sockets[i].Close()
	}
	out, err := nettest.Open(nettest.Context(t), fmt.Sprintf("rtp://127.0.0.1:%d", port), avformat.ForWriting,
		map[string]string{"fec": fmt.Sprintf("prompeg=l=%d:d=%d", columns, rows)})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	noise := testmedia.Noise(size * 100)
	const firstNumber = 65530 // The numbers have an overflow.
	media := map[uint16][]byte{}
	for i := range columns * rows * tables {
		number := uint16(firstNumber + i)
		header := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16([]byte{0x80, 33}, number), uint32(i)*900)
		media[number] = append(append(header, 1, 2, 3, 4), noise[i*size:][:size-12]...)
		if _, err := out.Write(media[number]); err != nil {
			t.Fatal(err)
		}
	}
	for i, kind := range []struct {
		name               string
		step, count, least int
	}{
		{"column", columns, rows, columns * (tables - 1)}, {"row", 1, columns, rows*tables - 1},
	} {
		socket := sockets[1+i]
		got := 0
		for buffer := make([]byte, 2*size); got < kind.least; got++ {
			socket.SetReadDeadline(time.Now().Add(5 * time.Second))
			n, _, err := socket.ReadFrom(buffer)
			if err != nil {
				t.Fatalf("%s %d: %v", kind.name, got, err)
			}
			const header = 12 + 16
			packet := buffer[:n]
			if n != header+size-12 || int(packet[25]) != kind.step || int(packet[26]) != kind.count {
				t.Fatalf("%s %d: %d bytes with the header % x", kind.name, got, n, packet[:min(n, header)])
			}
			first := binary.BigEndian.Uint16(packet[12:])
			bits, moment := packet[header:], binary.BigEndian.Uint32(packet[20:])
			for j := range kind.count {
				source := media[first+uint16(j*kind.step)]
				if source == nil {
					t.Fatalf("%s %d: there is no packet with the number %d", kind.name, got, first+uint16(j*kind.step))
				}
				for k, b := range source[12:] {
					bits[k] ^= b
				}
				moment ^= binary.BigEndian.Uint32(source[4:])
			}
			for _, b := range bits {
				if b != 0 {
					t.Fatalf("%s %d: the data is not correct", kind.name, got)
				}
			}
			if moment != 0 {
				t.Errorf("%s %d: the time is not correct", kind.name, got)
			}
		}
	}
}
