// An SRT connection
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
	"encoding/binary"
	"errors"
	"io"
	"os"
	"sync"
	"time"
)

// These are the times of the protocol.
const (
	tick          = 10 * time.Millisecond // The time between two confirmations.
	keepAlive     = time.Second           // The program sends a packet if it had nothing to send for this time.
	mostSilence   = 5 * time.Second       // After this time without a packet, the connection is broken.
	leastInterval = 20 * time.Millisecond // The smallest time between two lists of all missing packets.
)

// These are the reasons for the end of a connection.
var (
	errSilence = errors.New("the other program does not answer")
	errEnded   = errors.New("the other program closed the connection")
)

// confirmation is a message about the received packets, for which the program waits for an answer.
type confirmation struct {
	id, number uint32
	at         time.Time
}

// connection is an open connection. One goroutine receives packets, and one goroutine does the work that depends on the time. The methods
// that the documentation does not describe differently need the mutex.
type connection struct {
	*socket
	*options
	mutex sync.Mutex
	settings
	path
	sender   *sender
	receiver *receiver

	readable, writable, wake chan struct{} // They tell the goroutines that the state changed.
	done                     chan struct{}
	fault                    error // The reason for the end of the connection.
	hasEnded                 bool  // The other program closed the connection. The reader gets the packets that already arrived.

	heard, spoke   time.Time // The times of the last packets in the two directions.
	spanned        time.Time // The time of the last list of all missing packets.
	confirmations  []confirmation
	confirmationID uint32
	confirmed      uint32 // The other program knows that this one has all packets before this number.
	reported       uint32 // The number in the last confirmation.
	light          int    // The number of packets since the last confirmation.
	wasFull        bool
	leastTrip      time.Duration
	buffer         []byte
}

// notify tells a goroutine that the state changed.
//
// Parameters:
//   - c: the channel. It has space for one message.
func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default: // The goroutine did not see the last change yet.
	}
}

// newConnection starts a connection after the handshake.
//
// Parameters:
//   - s: the socket.
//   - o: the options.
//   - r: the result of the handshake.
func newConnection(s *socket, o *options, r settings) *connection {
	now := time.Now()
	c := &connection{
		socket: s, options: o, settings: r, path: path{trip: usualTrip, change: usualTrip / 2},
		readable: make(chan struct{}, 1), writable: make(chan struct{}, 1), wake: make(chan struct{}, 1), done: make(chan struct{}),
		heard: now, spoke: now, confirmed: r.peerFirst, reported: r.peerFirst,
	}
	c.receiver = newReceiver(o.receiveBuffer, r.peerFirst)
	c.receiver.isLive, c.receiver.latency, c.receiver.base = !o.isFile, r.latency, r.peerStart
	c.receiver.tolerance = o.tolerance
	if r.keys != nil {
		copied := *r.keys // Each direction changes its keys at a different time.
		c.receiver.keys = &copied
	}
	c.sender = &sender{
		isLive: !o.isFile, limit: o.sendBuffer, start: s.start, target: r.peer, keys: r.keys, first: r.first, end: advance(r.first, r.window),
		refresh: refresher{interval: o.refresh, early: o.announce}, progress: now,
	}
	if r.keys != nil {
		c.sender.key = evenKey
	}
	if o.isFile {
		c.sender.pace = newSearchedSpeed(o, r.first)
	} else {
		c.sender.pace = newConstantSpeed(o)
		if o.dropsLate && o.dropDelay >= 0 {
			const least, more = time.Second, 20 * time.Millisecond
			c.sender.patience = max(r.peerLatency*5/4+o.dropDelay, least) + more
		}
	}
	go c.receive()
	go c.work()
	return c
}

// end stops the connection.
//
// Parameters:
//   - reason: the reason.
func (c *connection) end(reason error) {
	if c.fault == nil {
		c.fault = reason
		close(c.done)
	}
}

// receive reads the packets of the network until the program closes the socket. It takes the mutex.
func (c *connection) receive() {
	buffer := make([]byte, 1<<16)
	for {
		n, source, err := c.receivePacket(buffer)
		if err != nil {
			if errors.Is(err, os.ErrClosed) || isClosed(err) {
				return
			}
			continue // The operating system can report a problem of an earlier packet. The time limit finds real problems.
		}
		if source != c.address {
			continue
		}
		if h, contents, valid := parse(buffer[:n]); valid {
			c.mutex.Lock()
			c.accept(&h, contents, time.Now())
			c.mutex.Unlock()
		}
	}
}

// work does the work that depends on the time. It takes the mutex.
func (c *connection) work() {
	timer := time.NewTimer(tick)
	defer timer.Stop()
	next := time.Now().Add(tick)
	for {
		select {
		case <-timer.C:
		case <-c.wake:
		case <-c.done:
			return
		}
		now := time.Now()
		c.mutex.Lock()
		if !now.Before(next) {
			c.check(now)
			next = now.Add(tick)
		}
		c.send(now)
		wait := next.Sub(now)
		if c.canSend() {
			wait = min(wait, c.sender.next.Sub(now))
		}
		c.mutex.Unlock()
		timer.Reset(max(wait, 0))
	}
}

// canSend tells if packets wait only because of the speed limit.
func (c *connection) canSend() bool {
	s := c.sender
	return len(s.missing) > 0 || s.sent < min(len(s.packets), s.pace.window()) && distance(advance(s.first, s.sent), s.end) > 0
}

// check examines the time limits, and sends the regular messages.
//
// Parameters:
//   - now: the present time.
func (c *connection) check(now time.Time) {
	if now.Sub(c.heard) > mostSilence {
		c.end(errSilence)
		return
	}
	if c.hasEnded {
		return
	}
	c.confirm(now)
	interval := c.patience()
	if !c.isFile {
		interval = max(interval/2, leastInterval)
	}
	if c.reportsLoss && now.Sub(c.spanned) > interval {
		if lost := c.receiver.gaps(); len(lost) > 0 {
			c.report(lost, now)
		}
	}
	before := len(c.sender.packets)
	c.sender.check(now, &c.path)
	if len(c.sender.packets) < before {
		notify(c.writable)
	}
	if message := c.sender.changeKey(now, &c.path); message != nil {
		c.command(typeUser, extensionKeys, 0, message, now)
	}
	if now.Sub(c.spoke) > keepAlive {
		c.command(typeKeepAlive, 0, 0, make([]byte, 4), now)
	}
}

// send sends the data for which the time has come.
//
// Parameters:
//   - now: the present time.
func (c *connection) send(now time.Time) {
	if c.hasEnded || c.fault != nil {
		return
	}
	c.sender.send(now, func(b []byte) {
		c.write(b)
		c.spoke = now
	})
}

// command sends a control packet.
//
// Parameters:
//   - kind, subtype, info: refer to [header].
//   - contents: the data after the header. It must not be empty, because some programs do not accept this.
//   - now: the present time.
func (c *connection) command(kind packetType, subtype uint16, info uint32, contents []byte, now time.Time) {
	h := header{kind: kind, subtype: subtype, info: info, time: uint32(now.Sub(c.start).Microseconds()), target: c.peer}
	c.buffer = append(h.append(c.buffer[:0]), contents...)
	c.write(c.buffer)
	c.spoke = now
}

// report asks the sender for missing packets.
//
// Parameters:
//   - lost: the packets.
//   - now: the present time.
func (c *connection) report(lost []span, now time.Time) {
	c.spanned = now
	c.command(typeLoss, 0, 0, appendSpans(nil, lost, c.payload), now)
}

// confirm tells the sender which packets the program has.
//
// Parameters:
//   - now: the present time.
func (c *connection) confirm(now time.Time) {
	number, space := c.receiver.have, c.receiver.space()
	c.light = 0
	hasSpace := c.wasFull && space > 0
	if number == c.confirmed && !hasSpace {
		return
	}
	if last := len(c.confirmations) - 1; last >= 0 && number == c.reported && !hasSpace && now.Sub(c.confirmations[last].at) < c.patience() {
		return // The answer can still arrive.
	}
	c.wasFull, c.reported = space == 0, number
	c.confirmationID++
	const mostWaiting = 1024
	if len(c.confirmations) == mostWaiting {
		c.confirmations = c.confirmations[1:]
	}
	c.confirmations = append(c.confirmations, confirmation{c.confirmationID, number, now})
	a := acknowledgement{number: number, trip: c.trip, change: c.change, space: space}
	a.speed, a.capacity = c.receiver.arrivals.speeds()
	c.command(typeAck, 0, c.confirmationID, a.append(nil, c.segment), now)
}

// accept examines a packet of the other program.
//
// Parameters:
//   - h: the header.
//   - contents: the data after the header.
//   - now: the present time.
func (c *connection) accept(h *header, contents []byte, now time.Time) {
	if h.target != c.id {
		if h.kind == typeHandshake {
			c.greet(h, contents, now)
		}
		return
	}
	c.heard = now
	switch h.kind {
	case typeData:
		c.acceptData(h, contents, now)
	case typeHandshake:
		c.greet(h, contents, now)
	case typeAck:
		c.acceptAcknowledgement(h, contents, now)
	case typeAckAck:
		c.acceptAnswer(h, now)
	case typeLoss:
		c.acceptLoss(contents, now)
	case typeDropRequest:
		if len(contents) >= 8 {
			c.receiver.drop(span{binary.BigEndian.Uint32(contents) % sequenceNumbers, binary.BigEndian.Uint32(contents[4:]) % sequenceNumbers})
			notify(c.readable)
		}
	case typeShutdown:
		c.hasEnded = true
		notify(c.readable)
		notify(c.writable)
	case typeUser:
		c.acceptKeys(h, contents, now)
	}
}

// acceptData keeps a packet with data.
//
// Parameters: refer to [connection.accept].
func (c *connection) acceptData(h *header, contents []byte, now time.Time) {
	const lightInterval = 64
	first, have := c.receiver.next, c.receiver.have
	lost := c.receiver.receive(h, contents, now)
	if len(lost) > 0 {
		c.report(lost, now)
	}
	if c.receiver.have != have || c.receiver.next != first {
		notify(c.readable)
	}
	if c.light++; c.light == lightInterval {
		c.light = 0
		c.command(typeAck, 0, 0, binary.BigEndian.AppendUint32(nil, c.receiver.have), now)
	}
}

// acceptAcknowledgement removes the packets that the other program has.
//
// Parameters: refer to [connection.accept].
func (c *connection) acceptAcknowledgement(h *header, contents []byte, now time.Time) {
	a, err := parseAcknowledgement(contents)
	if err != nil {
		return
	}
	s := c.sender
	s.confirm(a.number, now)
	if a.isFull {
		s.end = advance(a.number, a.space)
		if a.trip > 0 && c.leastTrip == 0 {
			c.trip, c.change = a.trip, a.change // This program does not measure the round trip, because it only sends.
		}
		const memory = 8
		c.speed = average(c.speed, a.speed, memory)
		c.capacity = average(c.capacity, a.capacity, memory)
		c.command(typeAckAck, 0, h.info, make([]byte, 4), now)
	}
	s.pace.onConfirm(&c.path, a.number, now)
	c.send(now)
	notify(c.writable)
	notify(c.wake)
}

// acceptAnswer measures the round trip.
//
// Parameters: refer to [connection.accept].
func (c *connection) acceptAnswer(h *header, now time.Time) {
	for i, known := range c.confirmations {
		if known.id != h.info {
			continue
		}
		trip := now.Sub(known.at)
		c.measure(trip, c.leastTrip == 0)
		if c.leastTrip == 0 || trip < c.leastTrip {
			c.leastTrip = max(trip, 1)
		}
		c.confirmed = known.number
		c.confirmations = c.confirmations[i+1:]
		if !c.isFile {
			c.receiver.adjust(h.time, now, c.trip-c.leastTrip)
		}
		return
	}
}

// acceptLoss sends missing packets again.
//
// Parameters: refer to [connection.accept].
func (c *connection) acceptLoss(contents []byte, now time.Time) {
	spans := parseSpans(contents)
	if len(spans) == 0 {
		return
	}
	s := c.sender
	for _, gone := range s.repeat(spans) {
		message := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, gone.first), gone.last)
		c.command(typeDropRequest, 0, 0, message, now)
	}
	s.pace.onLoss(&c.path, spans[0].first, advance(s.first, s.sent-1), len(s.missing))
	c.send(now)
	notify(c.wake)
}

// acceptKeys reads the new keys of the other program, or its answer to the keys of this program.
//
// Parameters: refer to [connection.accept].
func (c *connection) acceptKeys(h *header, contents []byte, now time.Time) {
	switch {
	case h.subtype == extensionKeysAnswer:
		c.sender.refresh.answered(contents)
	case h.subtype == extensionKeys && c.receiver.keys != nil && c.receiver.keys.read(contents) == nil:
		c.command(typeUser, extensionKeysAnswer, 0, contents, now)
	}
}

// state returns the reason why an operation cannot continue, or nil.
//
// Parameters:
//   - ctx: the context of the operation.
func (c *connection) state(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return c.fault
}

// wait releases the mutex until the state changes.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - changed: the channel that tells about the change.
//   - limit: the longest wait, or zero.
func (c *connection) wait(ctx context.Context, changed chan struct{}, limit time.Duration) {
	var expired <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		expired = timer.C
	}
	c.mutex.Unlock()
	defer c.mutex.Lock()
	select {
	case <-changed:
	case <-expired:
	case <-ctx.Done():
	case <-c.done:
	}
}

// readMessage gives the next data to the program. It takes the mutex.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - use: gets the data. It must not keep the data.
func (c *connection) readMessage(ctx context.Context, use func([]byte)) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for {
		now := time.Now()
		data, wait := c.receiver.read(now, c.hasEnded)
		if data != nil {
			if c.wasFull {
				c.confirm(now)
			}
			use(data)
			return nil
		}
		if c.hasEnded && wait == 0 {
			return io.EOF
		}
		if err := c.state(ctx); err != nil {
			return err
		}
		c.wait(ctx, c.readable, wait)
	}
}

// writeMessage sends data. It waits if there is no space in the memory. It takes the mutex.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - data: the data.
func (c *connection) writeMessage(ctx context.Context, data []byte) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for {
		if err := c.state(ctx); err != nil {
			return err
		}
		if c.hasEnded {
			return errEnded
		}
		if len(c.sender.packets) < c.sender.limit {
			break
		}
		c.wait(ctx, c.writable, 0)
	}
	now := time.Now()
	c.sender.add(data, c.payload, now)
	c.send(now)
	notify(c.wake)
	return nil
}

// finish waits until the other program has all data. It takes the mutex.
//
// Parameters:
//   - limit: the longest wait.
func (c *connection) finish(limit time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for len(c.sender.packets) > 0 && c.state(ctx) == nil && !c.hasEnded {
		c.wait(ctx, c.writable, 0)
	}
	if c.state(ctx) == nil && !c.hasEnded {
		// The other program reads the last packets only after the delay. Many programs discard them if the connection closes earlier.
		const fileDelay = 250 * time.Millisecond
		delay := c.peerLatency + 2*tick
		if c.isFile {
			delay = fileDelay
		}
		c.wait(ctx, nil, delay)
	}
}

// close ends the connection. It takes the mutex.
func (c *connection) close() error {
	c.mutex.Lock()
	if !c.hasEnded {
		const copies = 3 // The other program does not confirm the message.
		for range copies {
			c.command(typeShutdown, 0, 0, make([]byte, 4), time.Now())
		}
	}
	c.end(os.ErrClosed)
	c.mutex.Unlock()
	return c.socket.close()
}
