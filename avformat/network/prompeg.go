// Pro-MPEG code of practice #3 release 2 error correction
// Copyright (c) 2016 Mobibase, France (http://www.mobibase.com)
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

// Ported to Go from libavformat/prompeg.c in FFmpeg 9.1.

package network

import (
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "prompeg", Options: avformat.OptionNames(new(correctorOptions).read),
		Open: func(address string, a *avformat.Access) (avformat.Resource, error) {
			if a.Direction != avformat.ForWriting {
				return nil, avutil.ErrUnsupported
			}
			var o correctorOptions
			if err := a.ReadOptions(address, o.read); err != nil {
				return nil, err
			}
			return o.open(avformat.SplitAddress(address), a)
		},
	})
}

// correctorOptions has the options of the error correction.
type correctorOptions struct{ columns, rows, ttl int }

// read reads the options.
//
// Parameters:
//   - o: the options.
func (c *correctorOptions) read(o *avutil.Options) {
	c.columns, c.rows = o.Int("l", 5, 4, 20), o.Int("d", 5, 4, 20)
	c.ttl = o.Int("ttl", -1, -1, math.MaxInt32)
}

// corrector sends more packets, from which a receiver can calculate the packets that did not arrive.
//
// The program puts consecutive RTP packets in a table with rows and columns. One more packet for each row and for each column contains
// the exclusive or of all their bytes.
type corrector struct {
	avformat.NotSeekable
	correctorOptions
	toColumns, toRows avformat.Resource
	size              int  // The size of the RTP packets. It is zero before the first packet.
	next              int  // The position of the next packet in the table.
	full              bool // The program already filled the table one time.
	row               parity
	column            []parity // The columns of the table that the program fills.
	ready             []parity // The columns of the last table. The program sends them slowly between the other packets.
	columnNumber      uint16
	rowNumber         uint16
	packet            []byte // The memory for a packet.
}

// parity is the exclusive or of some packets.
type parity struct {
	number uint16 // The number of the first packet.
	time   uint32 // Its time.
	bits   []byte // The first two bytes of the header, the time, the size and the payload.
}

// newCorrector makes the error correction for an RTP output.
//
// Parameters:
//   - target: the address of the RTP output.
//   - description: the name of the method and its options, such as "prompeg=l=5:d=5".
//   - ttl: the lifetime of the packets for a multicast group.
//   - a: the access to the network.
func newCorrector(target avformat.Address, description string, ttl int, a *avformat.Access) (*corrector, error) {
	name, list, _ := strings.Cut(description, "=")
	if name != "prompeg" {
		return nil, fmt.Errorf("unsupported FEC protocol %s", name)
	}
	values := map[string]string{"ttl": fmt.Sprint(ttl)}
	for part := range strings.SplitSeq(strings.TrimLeft(list, "="), ":") {
		if key, value, found := strings.Cut(part, "="); found {
			values[key] = value
		} else if part != "" {
			return nil, fmt.Errorf("the FEC option %q has no value", part)
		}
	}
	var o correctorOptions
	options := avutil.NewOptions(values)
	if o.read(options); options.Err() != nil {
		return nil, options.Err()
	}
	return o.open(target, a)
}

// open opens the sockets for the packets of the columns and of the rows.
//
// Parameters:
//   - target: the address of the RTP output.
//   - a: the access to the network.
func (c *correctorOptions) open(target avformat.Address, a *avformat.Access) (*corrector, error) {
	const columnPort, rowPort, mostPackets = 2, 4, 100 // The ports are relative to the port of the RTP packets.
	if c.columns*c.rows > mostPackets {
		return nil, fmt.Errorf("the FEC options l and d multiplied must not be more than %d", mostPackets)
	}
	if target.Port < 1 || target.Port > math.MaxUint16-rowPort {
		return nil, fmt.Errorf("invalid RTP base port %d", target.Port)
	}
	options := map[string]string{}
	if c.ttl > 0 {
		options["ttl"] = fmt.Sprint(min(c.ttl, math.MaxUint8))
	}
	s := &corrector{
		correctorOptions: *c, column: make([]parity, c.columns), ready: make([]parity, c.columns),
		// The numbers are small, as in the RTP output.
		columnNumber: uint16(rand.Uint32() & 0xFFF), rowNumber: uint16(rand.Uint32() & 0xFFF),
	}
	access := a.With(avformat.ForWriting, options)
	lower := avformat.Address{Scheme: "udp", Host: target.Host, Port: target.Port + columnPort}
	var err error
	if s.toColumns, err = access.Open(lower.String()); err != nil {
		return nil, err
	}
	lower.Port = target.Port + rowPort
	if s.toRows, err = access.Open(lower.String()); err != nil {
		s.toColumns.Close()
		return nil, err
	}
	return s, nil
}

// These are the sizes of the headers. Refer to RFC 2733 and SMPTE 2022-1.
const (
	rtpHeader        = 12
	correctionHeader = 16
	parityHeader     = 8
)

// add adds an RTP packet to the table, and sends the packets that are complete.
//
// Parameters:
//   - packet: the RTP packet. All packets must have the same size.
func (c *corrector) add(packet []byte) error {
	const transportStream = 33
	if len(packet) < rtpHeader || packet[0]>>6 != 2 || packet[1]&0x7F != transportStream {
		return errors.New("the FEC protocol needs MPEG-TS over RTP")
	}
	if c.size == 0 {
		c.size = len(packet)
		c.row.bits = make([]byte, parityHeader+c.size-rtpHeader)
		for i := range c.column {
			c.column[i].bits, c.ready[i].bits = make([]byte, len(c.row.bits)), make([]byte, len(c.row.bits))
		}
	}
	if len(packet) != c.size {
		return errors.New("the size of the RTP packets must be constant for the FEC protocol; set pkt_size")
	}
	row, column := c.next/c.columns, c.next%c.columns
	if column == 0 && (c.full || c.next > 0) {
		if err := c.send(&c.row, true); err != nil {
			return err
		}
	}
	c.row.add(packet, column == 0)
	if row == 0 && c.full {
		c.column[column], c.ready[column] = c.ready[column], c.column[column]
	}
	c.column[column].add(packet, row == 0)
	if c.full && c.next%c.rows == 0 {
		if err := c.send(&c.ready[c.next/c.rows], false); err != nil {
			return err
		}
	}
	if c.next++; c.next == c.columns*c.rows {
		c.next, c.full = 0, true
	}
	return nil
}

// add adds a packet.
//
// Parameters:
//   - packet: the RTP packet.
//   - first: true to start again with this packet.
func (s *parity) add(packet []byte, first bool) {
	payload := packet[rtpHeader:]
	header := [parityHeader]byte{packet[0] & 0x3F, packet[1], packet[4], packet[5], packet[6], packet[7]}
	binary.BigEndian.PutUint16(header[6:], uint16(len(payload)))
	if first {
		s.number, s.time = binary.BigEndian.Uint16(packet[2:]), binary.BigEndian.Uint32(packet[4:])
		copy(s.bits, header[:])
		copy(s.bits[parityHeader:], payload)
		return
	}
	subtle.XORBytes(s.bits, s.bits, header[:])
	subtle.XORBytes(s.bits[parityHeader:], s.bits[parityHeader:], payload)
}

// send sends the packet for a row or for a column.
//
// Parameters:
//   - s: the exclusive or of the packets.
//   - isRow: true for a row.
func (c *corrector) send(s *parity, isRow bool) error {
	const payloadType, isExtended, rowFlag = 96, 0x80, 0x40
	number, target := &c.columnNumber, c.toColumns
	kind, distance, count := byte(0), byte(c.columns), byte(c.rows)
	if isRow {
		number, target = &c.rowNumber, c.toRows
		kind, distance, count = rowFlag, 1, byte(c.columns)
	}
	*number++
	order, b := binary.BigEndian, s.bits
	p := append(c.packet[:0], 0x80|b[0], b[1]&0x80|payloadType)
	p = order.AppendUint32(order.AppendUint16(p, *number), s.time)
	p = order.AppendUint32(p, 0) // The number of the sender.
	p = append(order.AppendUint16(p, s.number), b[6], b[7], isExtended|b[1], 0, 0, 0)
	p = append(append(p, b[2:6]...), kind, distance, count, 0)
	p = append(p, b[parityHeader:]...)
	c.packet = p
	_, err := target.Write(p)
	return err
}

// Read implements [avformat.Resource].
func (c *corrector) Read([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Write implements [avformat.Resource]. The data is one RTP packet.
func (c *corrector) Write(p []byte) (int, error) {
	if err := c.add(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close implements [avformat.Resource].
func (c *corrector) Close() error { return errors.Join(c.toColumns.Close(), c.toRows.Close()) }
