// The protocol SRT (secure reliable transport)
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

// Ported to Go from libavformat/libsrt.c in FFmpeg 9.1.

// Package srt has the protocol SRT (secure reliable transport), which sends live streams over connections that lose packets.
//
// The receiver asks for each packet that did not arrive, and gives the data to the program after a constant delay. FFmpeg uses the library
// libsrt for the protocol. This package is a new program from the specification (draft-sharabayko-srt).
package srt

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "srt", Options: avformat.OptionNames(new(options).read), Open: open})
}

// These are the values of the option "mode".
const (
	caller     = iota // The program connects to the other program.
	listener          // The program waits for the other program.
	rendezvous        // The two programs connect to each other at the same time.
)

// options has the options of a connection.
type options struct {
	mode                                   int
	timeout, listenTimeout, connectTimeout time.Duration // They are not positive if there is no limit.
	localAddress                           string

	isFile      bool // The stream is a file. The receiver gets the data as fast as possible.
	hasMessages bool // The receiver gets the same groups of bytes that the sender wrote.
	payload     int  // The largest number of bytes in a packet.
	segment     int  // The largest size of a packet with the headers of the network.
	window      int  // The largest number of packets that wait for a confirmation.

	sendBuffer, receiveBuffer             int // In packets.
	systemSendBuffer, systemReceiveBuffer int // In bytes. Zero is the usual size.
	bandwidth, inputBandwidth, overhead   int
	receiveLatency, sendLatency           time.Duration
	dropsLate                             bool
	dropDelay                             time.Duration // It is negative if the sender keeps all packets.
	reportsLoss                           bool
	tolerance                             int // The number of packets that can overtake a missing packet.
	linger                                time.Duration
	lifetime, class                       int // They are negative if the user did not give them.

	password             string
	keySize              int // Zero lets the other program select the size.
	needsEncryption      bool
	refresh, announce    int
	streamID             string
	leastVersion         int
	hasOnlyLongAddresses int
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (s *options) read(o *avutil.Options) {
	const live, file = 0, 1
	s.mode = o.NamedInt("mode", caller, caller, rendezvous, map[string]int{"caller": caller, "listener": listener, "rendezvous": rendezvous})
	s.timeout, s.listenTimeout = network.Microseconds(o, "timeout"), network.Microseconds(o, "listen_timeout")
	kind := o.NamedInt("transtype", live, live, file, map[string]int{"live": live, "file": file})
	s.isFile = o.NamedInt("smoother", kind, live, file, map[string]int{"live": live, "file": file}) == file
	s.localAddress = o.String("localaddr", "")

	number := func(name string, usual, high int) int {
		if v := o.Int(name, -1, -1, high); v >= 0 {
			return v
		}
		return usual
	}
	isOn := func(name string, usual bool) bool {
		if v := o.AutoBool(name); v >= 0 {
			return v == 1
		}
		return usual
	}
	const wait = 3 * time.Second
	s.connectTimeout = time.Duration(number("connect_timeout", int(wait.Milliseconds()), math.MaxInt32)) * time.Millisecond

	s.segment = max(number("mss", largestMessage, largestMessage), networkHeaders+headerSize+1)
	s.payload = usualPayload
	if s.isFile {
		s.payload = largestPayload
	}
	sizes := map[string]int{"ts_size": usualPayload, "max_size": largestPayload}
	for _, name := range []string{"payload_size", "pkt_size"} {
		if v := o.NamedInt(name, -1, -1, largestPayload, sizes); v > 0 {
			s.payload = v
		}
	}
	s.payload = min(s.payload, s.segment-networkHeaders-headerSize)
	const usualWindow, usualBuffer, leastBuffer, mostBuffer = 25600, 8192, 32, 1 << 20
	s.window = max(number("ffs", usualWindow, math.MaxInt32), leastBuffer)
	buffer := func(name string) int {
		size := number(name, usualBuffer*(s.segment-networkHeaders), math.MaxInt32) / (s.segment - networkHeaders)
		return min(max(size, leastBuffer), mostBuffer)
	}
	s.sendBuffer, s.receiveBuffer = buffer("sndbuf"), min(buffer("rcvbuf"), s.window)
	s.systemSendBuffer = number("send_buffer_size", 0, math.MaxInt32)
	s.systemReceiveBuffer = number("recv_buffer_size", s.receiveBuffer*s.segment, math.MaxInt32)

	s.bandwidth, s.inputBandwidth, s.overhead = o.Int("maxbw", -1, -1, 1<<53), number("inputbw", 0, 1<<53), number("oheadbw", 25, 100)
	latency := network.Microseconds(o, "latency", "tsbpddelay")
	if latency < 0 {
		latency = 120 * time.Millisecond
	}
	delay := func(name string) time.Duration {
		if v := network.Microseconds(o, name); v >= 0 {
			return min(v, largestLatency)
		}
		return min(latency, largestLatency)
	}
	s.receiveLatency, s.sendLatency = delay("rcvlatency"), delay("peerlatency")
	s.dropsLate = isOn("tlpktdrop", true) && isOn("tsbpd", true)
	s.dropDelay = 0
	if v := o.Int("snddropdelay", -2, -2, 1<<53); v != -2 {
		s.dropDelay = time.Duration(v) * time.Microsecond
	}
	s.reportsLoss = isOn("nakreport", true)
	s.tolerance = number("lossmaxttl", 0, math.MaxInt32)
	s.hasMessages = isOn("messageapi", !s.isFile)
	s.linger = time.Duration(number("linger", -1, math.MaxInt32)) * time.Second
	s.lifetime, s.class = o.Int("ipttl", -1, -1, 255), o.Int("iptos", -1, -1, 255)
	s.hasOnlyLongAddresses = o.AutoBool("ipv6only")

	s.password, s.keySize, s.needsEncryption = o.String("passphrase", ""), number("pbkeylen", 0, 32), isOn("enforced_encryption", true)
	const usualRefresh, usualAnnounce = 1 << 24, 1 << 12
	s.refresh = number("kmrefreshrate", usualRefresh, math.MaxInt32)
	s.announce = min(number("kmpreannounce", usualAnnounce, math.MaxInt32), max(s.refresh-1, 0)/2)
	s.streamID = o.String("streamid", o.String("srt_streamid", ""))
	const firstVersion = 0x010000
	s.leastVersion = number("minversion", firstVersion, math.MaxInt32)
}

// check finds options that are not correct.
func (s *options) check() error {
	const shortest, longest = 10, 80
	switch {
	case s.password != "" && (len(s.password) < shortest || len(s.password) > longest):
		return fmt.Errorf("the passphrase must have %d to %d characters", shortest, longest)
	case s.keySize != 0 && s.keySize != 16 && s.keySize != 24 && s.keySize != 32:
		return errors.New("the option pbkeylen must be 16, 24 or 32")
	case len(s.streamID) > largestStreamID:
		return fmt.Errorf("the option streamid has more than %d characters", largestStreamID)
	}
	return nil
}

// open opens "srt://host:port".
//
// Parameters: refer to [avformat.Protocol].
func open(address string, a *avformat.Access) (avformat.Resource, error) {
	o := new(options)
	if err := a.ReadOptions(address, o.read); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	if target.Port <= 0 {
		return nil, errors.New("SRT: the address has no port")
	}
	if err := o.check(); err != nil {
		return nil, fmt.Errorf("SRT: %w", err)
	}
	c, err := o.connect(a.Context, &target)
	if err != nil {
		return nil, fmt.Errorf("SRT: %w", err)
	}
	return &resource{connection: c, context: a.Context, isWriter: a.Direction&avformat.ForWriting != 0}, nil
}

// connect finds the addresses, and starts the connection.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - target: the address of the user.
func (o *options) connect(ctx context.Context, target *avformat.Address) (*connection, error) {
	limit := o.connectTimeout
	if o.mode == rendezvous {
		limit *= 10 // The user needs time to start the other program.
	} else if o.mode == listener {
		limit = o.listenTimeout
	}
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	var address netip.AddrPort
	var err error
	if target.Host != "" {
		if address, err = network.Resolve(ctx, target.Host, target.Port); err != nil {
			return nil, err
		}
	} else if o.mode != listener {
		return nil, errors.New("the address has no host")
	}
	local := address
	switch {
	case o.localAddress != "":
		if local, err = network.Resolve(ctx, o.localAddress, target.Port); err != nil {
			return nil, err
		}
	case o.mode == rendezvous || !address.IsValid():
		any := anyAddress(address.Addr())
		if o.hasOnlyLongAddresses > 0 {
			any = netip.IPv6Unspecified()
		}
		local = netip.AddrPortFrom(any, uint16(target.Port))
	}
	return o.open(ctx, local, address)
}

// resource is a connection for a demuxer or a muxer.
type resource struct {
	avformat.NotSeekable
	*connection
	context  context.Context
	isWriter bool
	rest     []byte // The part of the last message that the program did not read yet.
}

// limited returns the context for one operation.
func (r *resource) limited() (context.Context, context.CancelFunc) {
	if r.timeout > 0 {
		return context.WithTimeout(r.context, r.timeout)
	}
	return r.context, func() {}
}

// Read implements [avformat.Resource]. If the buffer is too small for a message, the next call returns the rest.
func (r *resource) Read(p []byte) (n int, err error) {
	if len(r.rest) == 0 {
		ctx, cancel := r.limited()
		defer cancel()
		return n, r.readMessage(ctx, func(data []byte) {
			n = copy(p, data)
			r.rest = append(r.rest[:0], data[n:]...)
		})
	}
	n = copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// Write implements [avformat.Resource].
func (r *resource) Write(p []byte) (int, error) {
	ctx, cancel := r.limited()
	defer cancel()
	if err := r.writeMessage(ctx, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// MaxPacketSize implements [avformat.PacketResource].
func (r *resource) MaxPacketSize() int { return r.payload }

// Close implements [avformat.Resource]. An output first waits until the other program has all data. FFmpeg does not do this for live
// streams, and loses the end.
func (r *resource) Close() error {
	if r.isWriter {
		const usualLive, usualFile = 3 * time.Second, 180 * time.Second
		limit := r.linger
		if limit < 0 {
			if limit = usualLive; r.isFile {
				limit = usualFile
			}
		}
		r.finish(limit)
	}
	return r.close()
}
