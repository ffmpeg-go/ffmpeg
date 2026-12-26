// The start of an SRT connection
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
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/netip"
	"time"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// errOld is the error if the other program has a library before version 1.3.
var errOld = errors.New("the version of the other program is too old")

// randomNumber returns a random number that is not zero.
func randomNumber() uint32 {
	var b [4]byte
	for {
		rand.Read(b[:])
		if v := binary.BigEndian.Uint32(b[:]) % sequenceNumbers; v != 0 {
			return v
		}
	}
}

// message returns a full packet for a greeting.
//
// Parameters:
//   - g: the greeting.
//   - target: the number of the socket of the other program, or zero.
func (s *socket) message(g *greeting, target uint32) []byte {
	g.id, g.address = s.id, s.address.Addr()
	h := header{kind: typeHandshake, time: uint32(time.Since(s.start).Microseconds()), target: target}
	return g.append(h.append(nil))
}

// arrivedGreeting is a greeting from the network.
type arrivedGreeting struct {
	*greeting
	source netip.AddrPort
	start  time.Time // The time zero of the other program.
	isData bool      // The packet is not a greeting. The other program thus thinks that the connection is open.
}

// exchange sends a message regularly until the other program answers.
//
// Parameters:
//   - ctx: the context that stops the function.
//   - message: returns the message, or nil if there is nothing to send.
//   - use: examines a greeting. The function returns when the first result is true, or after an error.
func (s *socket) exchange(ctx context.Context, message func() []byte, use func(arrivedGreeting) (bool, error)) error {
	const interval = 250 * time.Millisecond
	defer context.AfterFunc(ctx, func() { s.conn.SetReadDeadline(time.Unix(1, 0)) })()
	defer s.conn.SetReadDeadline(time.Time{})
	buffer := make([]byte, 1<<16)
	for next := time.Now(); ; {
		if now := time.Now(); !now.Before(next) {
			if b := message(); b != nil {
				s.write(b)
			}
			next = now.Add(interval)
		}
		s.conn.SetReadDeadline(next)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, source, err := s.receivePacket(buffer)
		if err != nil {
			if isClosed(err) {
				return err
			}
			continue // The time ended, or no program uses the port at this time.
		}
		h, contents, valid := parse(buffer[:n])
		if !valid || s.address.IsValid() && source != s.address || h.target != s.id && h.target != 0 {
			continue
		}
		a := arrivedGreeting{source: source, isData: h.kind != typeHandshake}
		if !a.isData {
			a.start = time.Now().Add(-time.Duration(h.time) * time.Microsecond)
			if a.greeting, err = parseGreeting(contents); err != nil {
				continue
			}
		}
		if done, err := use(a); done || err != nil {
			return err
		}
	}
}

// base returns the fields that all greetings of this program have.
//
// Parameters:
//   - first: the number of the first packet.
func (o *options) base(first uint32) greeting {
	return greeting{version: version, first: first, segment: uint32(o.segment), window: uint32(min(o.window, o.receiveBuffer))}
}

// newKeys makes the keys for a new connection, or returns nil without a password.
//
// Parameters:
//   - size: the size that the other program wants, or zero.
func (o *options) newKeys(size int) *keys {
	const usual = 16
	if o.password == "" {
		return nil
	}
	if o.keySize > 0 {
		size = o.keySize
	} else if size != 24 && size != 32 {
		size = usual
	}
	return newKeys(o.password, size)
}

// call connects to a listener.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - address: the address of the listener.
func call(ctx context.Context, o *options, address netip.AddrPort) (*connection, error) {
	s, err := openSocket(o, netip.AddrPortFrom(anyAddress(address.Addr()), 0), address, randomNumber())
	if err != nil {
		return nil, err
	}
	first := randomNumber()
	var cookie uint32
	keySize := 0
	request := o.base(first)
	request.version, request.flags, request.kind = oldVersion, oldExtension, greetInduction
	err = s.exchange(ctx, func() []byte { return s.message(&request, 0) }, func(a arrivedGreeting) (bool, error) {
		switch {
		case a.isData || a.kind != greetInduction:
			return false, a.reason()
		case a.version < version || a.flags != magic:
			return false, errOld
		}
		cookie, keySize = a.cookie, int(a.encryption)*keySizeUnit
		return true, nil
	})
	var r settings
	if err == nil {
		k := o.newKeys(keySize)
		request = o.base(first)
		request.kind, request.cookie = greetConclusion, cookie
		if err = o.request(&request, k); err == nil {
			err = s.exchange(ctx, func() []byte { return s.message(&request, 0) }, func(a arrivedGreeting) (done bool, err error) {
				if a.isData || a.kind != greetConclusion {
					return false, a.reason()
				}
				r, err = o.conclude(a.greeting, k)
				r.first, r.peerStart = first, a.start
				return true, err
			})
		}
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return newConnection(s, o, r), nil
}

// reason returns the error if the message is a rejection.
func (a *arrivedGreeting) reason() error {
	if !a.isData && a.kind >= greetRejection {
		return rejection(a.kind - greetRejection)
	}
	return nil
}

// anyAddress returns the address that means all network cards.
//
// Parameters:
//   - like: an address with the same version of IP.
func anyAddress(like netip.Addr) netip.Addr {
	if like.Is6() {
		return netip.IPv6Unspecified()
	}
	return netip.IPv4Unspecified()
}

// listen waits for the first caller that this program can accept.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - local: the address of this computer.
func listen(ctx context.Context, o *options, local netip.AddrPort) (*connection, error) {
	s, err := openSocket(o, local, netip.AddrPort{}, randomNumber())
	if err != nil {
		return nil, err
	}
	secret := make([]byte, sha256.Size)
	rand.Read(secret)
	cookieFor := func(source netip.AddrPort) uint32 {
		m := hmac.New(sha256.New, secret)
		text, _ := source.MarshalBinary()
		m.Write(text)
		return binary.BigEndian.Uint32(m.Sum(nil))
	}
	var r settings
	err = s.exchange(ctx, func() []byte { return nil }, func(a arrivedGreeting) (bool, error) {
		if a.isData {
			return false, nil
		}
		s.address = a.source // The answer goes to this caller.
		defer func() {
			if r.answer == nil {
				s.address = netip.AddrPort{}
			}
		}()
		answer := o.base(a.first)
		switch {
		case a.kind == greetInduction:
			answer.kind, answer.flags, answer.cookie = greetInduction, magic, cookieFor(a.source)
			answer.encryption = uint16(o.keySize / keySizeUnit)
			s.write(s.message(&answer, a.id))
			return false, nil
		case a.kind != greetConclusion || a.cookie != cookieFor(a.source):
			return false, nil
		}
		answer.kind = greetConclusion
		var err error
		if a.version < version {
			err = rejectOldVersion
		} else {
			r, err = o.answer(a.greeting, &answer)
		}
		var reason rejection
		if errors.As(err, &reason) {
			answer = o.base(a.first)
			answer.kind = greetRejection + int32(reason)
		}
		b := s.message(&answer, a.id)
		s.write(b)
		if err != nil {
			return false, nil // Wait for the next caller.
		}
		r.first, r.peerStart, r.answer = a.first, a.start, b
		return true, nil
	})
	if err != nil {
		s.close()
		return nil, err
	}
	return newConnection(s, o, r), nil
}

// meeting is the state of two programs that call each other. The program with the larger number starts, as a caller does.
type meeting struct {
	*socket
	*options
	first    uint32
	cookie   uint32
	keys     *keys
	isKnown  bool // The program knows which one starts.
	starts   bool
	hasReply bool // The program that does not start sent its answer.
	next     greeting
	target   uint32
	result   settings
}

// meet connects to a program that calls this program at the same time.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - local: the address of this computer.
//   - address: the address of the other program.
func meet(ctx context.Context, o *options, local, address netip.AddrPort) (*connection, error) {
	s, err := openSocket(o, local, address, randomNumber())
	if err != nil {
		return nil, err
	}
	m := &meeting{socket: s, options: o, first: randomNumber(), cookie: randomNumber(), keys: o.newKeys(0)}
	m.prepare(greetWave)
	if err := s.exchange(ctx, func() []byte { return s.message(&m.next, m.target) }, m.use); err != nil {
		s.close()
		return nil, err
	}
	m.result.first = m.first
	m.result.answer = s.message(&m.next, m.target)
	s.write(m.result.answer)
	return newConnection(s, o, m.result), nil
}

// prepare sets the next message.
//
// Parameters:
//   - kind: the type.
func (m *meeting) prepare(kind int32) {
	m.next = m.base(m.first)
	m.next.kind, m.next.cookie = kind, m.cookie
	if m.keys != nil {
		m.next.encryption = uint16(m.keys.size() / keySizeUnit)
	}
}

// use examines a message of the other program. The first result is true if the connection is open.
//
// Parameters:
//   - a: the message.
func (m *meeting) use(a arrivedGreeting) (bool, error) {
	if a.isData {
		return m.hasReply, nil
	}
	if err := a.reason(); err != nil {
		return false, err
	}
	if a.version < version {
		return false, errOld
	}
	if !m.isKnown {
		if a.cookie == m.cookie {
			return false, rejectCookie
		}
		m.isKnown, m.starts = true, int32(m.cookie-a.cookie) > 0
	}
	m.target = a.id
	switch {
	case a.kind == greetWave && !m.hasReply:
		m.prepare(greetConclusion)
		if m.starts {
			if err := m.request(&m.next, m.keys); err != nil {
				return false, err
			}
		}
	case a.kind == greetConclusion && m.starts:
		if len(a.extensions) == 0 {
			m.prepare(greetConclusion)
			return false, errors.Join(m.request(&m.next, m.keys), m.send())
		}
		var err error
		if m.result, err = m.conclude(a.greeting, m.keys); err != nil {
			return false, err
		}
		m.result.peerStart = a.start
		m.prepare(greetAgreement)
		return true, nil
	case a.kind == greetConclusion:
		m.prepare(greetConclusion)
		if len(a.extensions) > 0 {
			var err error
			if m.result, err = m.answer(a.greeting, &m.next); err != nil {
				var reason rejection
				if errors.As(err, &reason) {
					m.next.extensions, m.next.flags = nil, 0
					m.next.kind = greetRejection + int32(reason)
					m.send()
				}
				return false, err
			}
			m.result.peerStart, m.hasReply = a.start, true
		}
	case a.kind == greetAgreement:
		return m.hasReply, nil
	default:
		return false, nil
	}
	return false, m.send()
}

// send sends the next message immediately.
func (m *meeting) send() error {
	m.write(m.message(&m.next, m.target))
	return nil
}

// greet answers a greeting after the connection is open. The other program sends it again if it did not get the last answer.
//
// Parameters: refer to [connection.accept].
func (c *connection) greet(h *header, contents []byte, now time.Time) {
	g, err := parseGreeting(contents)
	if err == nil && g.kind == greetConclusion && g.id == c.peer && c.settings.answer != nil {
		c.write(c.settings.answer)
	}
}

// open starts a connection.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - local: the address of this computer. It can be not valid for a caller.
//   - address: the address of the other program. It is not valid for a listener.
func (o *options) open(ctx context.Context, local, address netip.AddrPort) (*connection, error) {
	switch o.mode {
	case caller:
		return call(ctx, o, address)
	case listener:
		return listen(ctx, o, local)
	case rendezvous:
		return meet(ctx, o, local, address)
	}
	return nil, avutil.ErrUnsupported
}
