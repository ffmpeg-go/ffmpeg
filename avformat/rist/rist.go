// The protocol RIST (reliable internet stream transport)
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

// Ported to Go from libavformat/librist.c in FFmpeg 9.1.

// Package rist has the protocol RIST (reliable internet stream transport), which sends live streams over connections that lose packets.
//
// The data uses RTP. The receiver asks for each packet that did not arrive, and gives the data to the program after a constant delay. FFmpeg
// uses the library librist for the protocol. This package is a new program from the specifications (VSF TR-06-1 and TR-06-2).
package rist

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "rist", Options: avformat.OptionNames(new(options).read), Open: open})
}

// These are the values of the option "rist_profile". The library librist also uses the main profile in place of the advanced profile.
const (
	simpleProfile = iota
	mainProfile
	advancedProfile
)

const (
	largestPayload = 10000 - 28
	usualPayload   = 1316
)

// options has the options of a connection.
type options struct {
	profile        int
	packetSize     int
	queue          int // The number of packets that wait for the program.
	ignoresOverrun bool
	timeout        time.Duration // It is not positive if there is no limit.

	latency, mostLatency time.Duration // The delay of a receiver, and the longest delay that a sender must expect.
	reorder              time.Duration
	leastTrip, mostTrip  time.Duration
	keep                 time.Duration // The time for which a sender keeps the packets.
	mostRetries          int
	bandwidth            int // In bits per second.
	usesArrival          bool

	sessionTimeout, keepAliveInterval time.Duration

	password             string
	keySize, keyRotation int
	port                 int
	card                 string
	user                 string
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (s *options) read(o *avutil.Options) {
	s.profile = o.NamedInt("rist_profile", mainProfile, simpleProfile, advancedProfile,
		map[string]int{"simple": simpleProfile, "main": mainProfile, "advanced": advancedProfile})
	s.packetSize = o.Int("pkt_size", usualPayload, 1, largestPayload)
	s.queue = min(o.Int("fifo_size", 8192, 32, 262144), ringSize-1)
	s.ignoresOverrun = o.Bool("overrun_nonfatal", false)
	o.Int("log_level", 6, -1, math.MaxInt32) // The program has its own messages.
	s.timeout = network.Microseconds(o, "timeout", "rw_timeout")

	const longest = 30000
	milliseconds := func(name string, usual, low int) time.Duration {
		return time.Duration(o.Int(name, usual, low, longest)) * time.Millisecond
	}
	both := func(name, least, most string, usualLeast, usualMost int) (time.Duration, time.Duration) {
		if v := milliseconds(name, -1, -1); v >= 0 {
			return v, v
		}
		low := milliseconds(least, usualLeast, 0)
		return low, max(milliseconds(most, usualMost, 0), low)
	}
	low, high := both("buffer", "buffer-min", "buffer-max", 1000, 1000)
	if size := milliseconds("buffer_size", 0, 0); size > 0 {
		low, high = size, size
	}
	s.latency, s.mostLatency = low+(high-low)/2, high
	s.reorder = milliseconds("reorder-buffer", 15, 0)
	const leastTrip = 3 * time.Millisecond
	s.leastTrip, s.mostTrip = both("rtt", "rtt-min", "rtt-max", 5, 500)
	s.leastTrip = max(s.leastTrip, leastTrip)
	s.mostTrip = max(s.mostTrip, s.leastTrip)
	s.keep = s.mostLatency + 2*s.mostTrip
	s.mostRetries = o.Int("max-retries", 20, 1, 100)
	s.bandwidth = o.Int("bandwidth", 100000, 1, math.MaxInt32) * 1000
	s.usesArrival = o.Int("timing-mode", 0, 0, 1) == 1
	s.sessionTimeout = milliseconds("session-timeout", 2000, 1)
	s.keepAliveInterval = milliseconds("keepalive-interval", 1000, 1)

	s.password = o.String("secret", "")
	s.keySize = o.Int("aes-type", o.Int("encryption", 0, 0, 256), 0, 256)
	s.keyRotation = o.Int("key-rotation", 0, 0, math.MaxInt32)
	s.port = o.Int("virt-dst-port", 1968, 1, math.MaxUint16-1)
	s.card, s.user = o.String("miface", ""), o.String("username", "")
}

// validate finds options that are not correct.
func (s *options) validate() error {
	switch {
	case s.keySize != 0 && s.keySize != 128 && s.keySize != 256:
		return errors.New("the option encryption must be 128 or 256")
	case s.keySize != 0 && s.password == "":
		return errors.New("the encryption needs the option secret")
	case s.password != "" && s.keySize == 0:
		return errors.New("the option secret has no effect without the option encryption, which must be 128 or 256")
	case s.password != "" && s.profile == simpleProfile:
		return errors.New("the simple profile has no encryption")
	case s.user != "":
		return errors.New("the program does not support the option username; use the option secret")
	}
	return nil
}

// open opens "rist://host:port", which connects to a different program, or "rist://@host:port", which waits for a different program. The
// host is optional in the second form.
//
// Parameters: refer to [avformat.Protocol].
func open(address string, a *avformat.Access) (avformat.Resource, error) {
	r, err := openResource(address, a)
	if err != nil {
		return nil, fmt.Errorf("RIST: %w", err)
	}
	return r, nil
}

// openResource opens a connection.
//
// Parameters: refer to [avformat.Protocol].
func openResource(address string, a *avformat.Access) (avformat.Resource, error) {
	o := new(options)
	if err := a.ReadOptions(address, o.read); err != nil {
		return nil, err
	}
	if err := o.validate(); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	host, _, _ := strings.Cut(address, "?")
	isWriter, waits := a.Direction&avformat.ForWriting != 0, strings.Contains(host, "@")
	switch {
	case a.Direction == avformat.ForReading|avformat.ForWriting:
		return nil, errors.New("a connection can have only one direction")
	case target.Port <= 0:
		return nil, errors.New("the address has no port")
	case !waits && target.Host == "":
		return nil, errors.New("the address has no host; use rist://@:port to wait for a different program")
	case o.profile == simpleProfile && waits == isWriter:
		return nil, errors.New("in the simple profile, an input must wait (rist://@:port), and an output must connect (rist://host:port)")
	case o.profile == simpleProfile && target.Port%2 != 0:
		return nil, errors.New("the simple profile needs an even port")
	}

	l := newLink(o)
	conns, other, err := l.openTunnel(a.Context, target, waits)
	if err != nil {
		return nil, err
	}
	if !waits {
		l.target = &peer{address: other, version: oldestVersion}
		l.peers[other] = l.target
	}
	if !isWriter {
		in := &input{link: l, receiver: newReceiver(o)}
		l.role = in
		l.run(conns...)
		return &source{input: in, context: a.Context}, nil
	}
	out := &output{link: l, sender: newSender(o, time.Now())}
	l.role = out
	l.run(conns...)
	if err := out.connect(a.Context); err != nil {
		l.close()
		return nil, err
	}
	return &sink{output: out, context: a.Context}, nil
}

// openTunnel opens the sockets. The results are the sockets and the address of the other program.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - target: the address of the user.
//   - waits: true if this program waits for the other program.
func (l *link) openTunnel(ctx context.Context, target avformat.Address, waits bool) ([]*net.UDPConn, netip.AddrPort, error) {
	const bufferSize = 8 << 20
	conn, other, err := network.OpenSocket(ctx, target, waits, l.card, bufferSize)
	if err != nil {
		return nil, other, err
	}
	if l.profile != simpleProfile {
		l.tunnel = newMainTunnel(conn, l.options)
		return []*net.UDPConn{conn}, other, nil
	}
	target.Port++
	control, other, err := network.OpenSocket(ctx, target, waits, l.card, bufferSize)
	if err != nil {
		conn.Close()
		return nil, other, err
	}
	l.tunnel = &simpleTunnel{data: conn, control: control}
	return []*net.UDPConn{conn, control}, other, nil
}

// connect waits for the first receiver. If the user gave the address of the receiver, the wait is short, because the protocol permits
// receivers that do not answer.
//
// Parameters:
//   - ctx: the context that stops the wait.
func (o *output) connect(ctx context.Context) error {
	limited, cancel := o.limited(ctx)
	defer cancel()
	if o.target == nil {
		return o.waitForReceiver(limited)
	}
	short, stop := context.WithTimeout(ctx, o.sessionTimeout)
	defer stop()
	o.waitForReceiver(short)
	return ctx.Err()
}

// source is a connection for a demuxer.
type source struct {
	avformat.NotSeekable
	*input
	context context.Context
	rest    network.Leftover
}

// Read implements [avformat.Resource]. If the buffer is too small for a packet, the next call returns the rest.
func (s *source) Read(p []byte) (int, error) {
	ctx, cancel := s.limited(s.context)
	defer cancel()
	return s.rest.Read(p, func(deliver func([]byte)) error { return s.readPacket(ctx, deliver) })
}

// Write implements [avformat.Resource].
func (s *source) Write([]byte) (int, error) { return 0, errors.New("RIST: the connection is an input") }

// MaxPacketSize implements [avformat.PacketResource].
func (s *source) MaxPacketSize() int { return largestPayload }

// Close implements [avformat.Resource].
func (s *source) Close() error { return s.close() }

// sink is a connection for a muxer.
type sink struct {
	avformat.NotSeekable
	*output
	context context.Context
}

// Read implements [avformat.Resource].
func (s *sink) Read([]byte) (int, error) { return 0, errors.New("RIST: the connection is an output") }

// Write implements [avformat.Resource].
func (s *sink) Write(p []byte) (n int, err error) {
	ctx, cancel := s.limited(s.context)
	defer cancel()
	for n < len(p) {
		size := min(s.packetSize, len(p)-n)
		if err := s.writePacket(ctx, p[n:n+size]); err != nil {
			return n, err
		}
		n += size
	}
	return n, nil
}

// MaxPacketSize implements [avformat.PacketResource].
func (s *sink) MaxPacketSize() int { return s.packetSize }

// Close implements [avformat.Resource]. It first waits until the receivers have all data. FFmpeg does not do this, and loses the end.
func (s *sink) Close() error {
	s.finish(s.context)
	return s.close()
}
