// The connections of RIST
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
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	tick           = 5 * time.Millisecond   // The time between two checks of the state.
	reportInterval = 100 * time.Millisecond // The time between two reports.
	programName    = "ffmpeg"
)

// errClosed is the error for an operation after the end of the connection.
var errClosed = errors.New("RIST: the connection is closed")

// peer is a different program.
type peer struct {
	address   netip.AddrPort
	version   byte      // The version of its tunnel.
	last      time.Time // The arrival of its last packet, or zero.
	hasName   bool      // The program sent its name, thus the connection is open.
	flow      uint32    // The stream that it sends.
	trip      time.Duration
	hasEchoes bool // The program answers the requests that measure the round trip.

	report     uint32    // A part of the time in the last report of this program.
	reportTime time.Time // The local time of the report.
	nextReport time.Time
	nextAlive  time.Time
}

// measure uses a new value for the time of a round trip.
//
// Parameters:
//   - trip: the value.
func (p *peer) measure(trip time.Duration) {
	const memory = 8
	if trip = max(trip, 0); p.trip == 0 {
		p.trip = trip
	}
	p.trip += (trip - p.trip) / memory
}

// role is the part of the protocol that is different for the sender and for the receiver of the data.
type role interface {
	// onData handles a data packet.
	//
	// Parameters:
	//   - from: the program, or nil if it is not known.
	//   - p: the packet.
	//   - now: the present time.
	onData(from *peer, p *dataPacket, now time.Time)

	// onMessage handles a message that only this role gets.
	//
	// Parameters:
	//   - from: the program.
	//   - kind, subtype: the type.
	//   - source: the number of the source.
	//   - body: the other bytes.
	//   - now: the present time.
	onMessage(from *peer, kind, subtype byte, source uint32, body []byte, now time.Time)

	// source returns the number for the messages of this program.
	source() uint32

	// report returns the first message of each packet with messages.
	//
	// Parameters:
	//   - to: the program that gets it.
	//   - now: the present time.
	report(to *peer, now time.Time) []byte

	// check does the work that depends on the time.
	//
	// Parameters:
	//   - now: the present time.
	check(now time.Time)
}

// link has the parts of the protocol that are the same for the sender and for the receiver of the data.
type link struct {
	*options
	role
	tunnel
	target *peer // The program that the user selected. It is nil if this program waits for others.
	id     uint32
	start  uint64    // The network time at the start.
	begin  time.Time // The local time at the start.

	mutex   sync.Mutex // It protects all fields after it, the tunnel and the role.
	peers   map[netip.AddrPort]*peer
	err     error
	changed chan struct{} // It wakes the program that waits for data or for a different program.
	done    chan struct{}
	tasks   sync.WaitGroup
}

// newLink makes a link.
//
// Parameters:
//   - o: the options.
func newLink(o *options) *link {
	now := time.Now()
	return &link{
		options: o, id: rand.Uint32(), start: networkTime(now), begin: now,
		peers: map[netip.AddrPort]*peer{}, changed: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

// run starts the goroutines.
//
// Parameters:
//   - conns: the sockets.
func (l *link) run(conns ...*net.UDPConn) {
	for _, c := range conns {
		l.tasks.Go(func() { l.receive(c) })
	}
	l.tasks.Go(l.work)
}

// clock returns a time in the format of the network time protocol. The user can change the clock of the computer without an effect on it.
//
// Parameters:
//   - now: the time.
func (l *link) clock(now time.Time) uint64 {
	passed := uint64(now.Sub(l.begin))
	second := uint64(time.Second)
	return l.start + passed/second<<32 + passed%second<<32/second
}

// receive handles the packets of a socket.
//
// Parameters:
//   - conn: the socket.
func (l *link) receive(conn *net.UDPConn) {
	const largest = 1 << 16
	for b := make([]byte, largest); ; {
		n, address, err := conn.ReadFromUDPAddrPort(b)
		if errors.Is(err, net.ErrClosed) {
			return
		} else if err != nil {
			continue // The system reports that a different packet did not arrive.
		}
		l.mutex.Lock()
		l.accept(b[:n], netip.AddrPortFrom(address.Addr().Unmap(), address.Port()), time.Now())
		l.mutex.Unlock()
	}
}

// accept handles a UDP packet.
//
// Parameters:
//   - b: the packet.
//   - address: the address of the program that sent it.
//   - now: the present time.
func (l *link) accept(b []byte, address netip.AddrPort, now time.Time) {
	var from *peer
	b = l.tunnel.receive(b, func() *peer {
		if from = l.find(address); from != nil {
			from.last = now
		}
		return from
	})
	switch {
	case !isRTP(b):
	case !isControl(b):
		if p, valid := parseData(b); valid {
			l.onData(from, &p, now)
		}
	case from != nil:
		eachMessage(b, func(kind, subtype byte, source uint32, body []byte) {
			l.handle(from, kind, subtype, source, body, now)
		})
	}
}

// find returns the program with an address. The result is nil if this program must ignore it.
//
// Parameters:
//   - address: the address.
func (l *link) find(address netip.AddrPort) *peer {
	const most = 256
	if p := l.peers[address]; p != nil {
		return p
	}
	if l.target != nil && !l.target.address.Addr().IsMulticast() || len(l.peers) >= most {
		return nil
	}
	p := &peer{address: address, version: oldestVersion}
	l.peers[address] = p
	return p
}

// handle handles a message.
//
// Parameters: refer to [role].
func (l *link) handle(from *peer, kind, subtype byte, source uint32, body []byte, now time.Time) {
	const echoSize, delayedEchoSize = 12, 16
	if kind != special {
		if kind == description && !from.hasName {
			from.hasName = true
			l.wake()
		}
		l.onMessage(from, kind, subtype, source, body, now)
		return
	}
	if len(body) < 4 || binary.BigEndian.Uint32(body) != specialName {
		return
	}
	switch {
	case subtype == echoRequest && len(body) >= echoSize:
		b := append(l.report(from, now), appendMessage(nil, special, echoAnswer, source, specialName,
			binary.BigEndian.Uint32(body[4:]), binary.BigEndian.Uint32(body[8:]), 0)...)
		l.send(from, b, true)
	case subtype == echoAnswer && len(body) >= echoSize && source == l.source():
		passed := l.clock(now) - binary.BigEndian.Uint64(body[4:])
		trip := shortDuration(uint32(passed >> 16))
		if len(body) >= delayedEchoSize {
			trip -= time.Duration(binary.BigEndian.Uint32(body[12:])) * time.Microsecond
		}
		from.hasEchoes = true
		from.measure(trip)
	case subtype != echoRequest && subtype != echoAnswer:
		l.onMessage(from, kind, subtype, source, body, now)
	}
}

// limitedTrip returns the time of a round trip in the limits of the user.
//
// Parameters:
//   - p: the program. It can be nil.
func (l *link) limitedTrip(p *peer) time.Duration {
	if p == nil {
		return l.leastTrip
	}
	return min(max(p.trip, l.leastTrip), l.mostTrip)
}

// eachPeer calls a function for each program that gets messages.
//
// Parameters:
//   - f: the function.
func (l *link) eachPeer(f func(p *peer)) {
	if l.target != nil {
		f(l.target)
		return
	}
	for _, p := range l.peers {
		f(p)
	}
}

// work does the work that depends on the time.
func (l *link) work() {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		l.mutex.Lock()
		now := time.Now()
		for address, p := range l.peers {
			if p != l.target && now.Sub(p.last) > l.sessionTimeout {
				delete(l.peers, address)
			}
		}
		l.eachPeer(func(p *peer) { l.greet(p, now) })
		l.check(now)
		l.mutex.Unlock()
		select {
		case <-ticker.C:
		case <-l.done:
			return
		}
	}
}

// greet sends the regular messages to a program.
//
// Parameters:
//   - p: the program.
//   - now: the present time.
func (l *link) greet(p *peer, now time.Time) {
	if !now.Before(p.nextAlive) {
		if p.nextAlive = now.Add(l.keepAliveInterval); p.last.IsZero() {
			p.nextAlive = now.Add(reportInterval)
		}
		l.keepAlive(p)
	}
	if !now.Before(p.nextReport) {
		p.nextReport = now.Add(reportInterval)
		t := l.clock(now)
		l.send(p, append(l.report(p, now), appendMessage(nil, special, echoRequest, l.source(), specialName, uint32(t>>32), uint32(t), 0)...), true)
	}
}

// wake wakes the program that waits.
func (l *link) wake() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// pause waits for a change, or until a time passed. The caller has the mutex, and has it again after the call.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - limit: the time. The wait has no limit if it is not positive.
func (l *link) pause(ctx context.Context, limit time.Duration) error {
	l.mutex.Unlock()
	defer l.mutex.Lock()
	var timer <-chan time.Time
	if limit > 0 {
		timer = time.After(limit)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
		return errClosed
	case <-timer:
	case <-l.changed:
	}
	return nil
}

// limited returns the context for one operation.
//
// Parameters:
//   - ctx: the context of the user.
func (l *link) limited(ctx context.Context) (context.Context, context.CancelFunc) {
	if l.timeout > 0 {
		return context.WithTimeout(ctx, l.timeout)
	}
	return ctx, func() {}
}

// close tells the other programs about the end, and stops the goroutines.
func (l *link) close() error {
	const repetitions = 3 // The network can lose a packet.
	l.mutex.Lock()
	select {
	case <-l.done:
		l.mutex.Unlock()
		return nil
	default:
	}
	for range repetitions {
		l.eachPeer(func(p *peer) {
			l.send(p, appendMessage(l.report(p, time.Now()), farewell, 1, l.source()), true)
		})
	}
	close(l.done)
	err := l.tunnel.close()
	l.mutex.Unlock()
	l.tasks.Wait()
	return err
}

// input receives data.
type input struct {
	*link
	receiver *receiver
	lastData time.Time
	ended    bool // The sender told that there is no more data.
}

// onData implements [role].
func (i *input) onData(from *peer, p *dataPacket, now time.Time) {
	r := i.receiver
	if from != nil {
		if from.flow == r.flow && p.flow != r.flow {
			i.lastData = time.Time{} // The program that sent the present stream starts a new stream.
		}
		from.flow = p.flow
	}
	if r.started && p.flow != r.flow && now.Sub(i.lastData) <= i.sessionTimeout {
		return // The program can receive only one stream.
	}
	i.lastData = now
	r.receive(p, now, i.limitedTrip(i.origin()))
	i.wake()
}

// origin returns the program that can send the packets again in the shortest time, or nil if there is none.
func (i *input) origin() (best *peer) {
	for _, p := range i.peers {
		if (p.flow == i.receiver.flow || i.target != nil) && !p.last.IsZero() && (best == nil || p.trip < best.trip) {
			best = p
		}
	}
	return best
}

// onMessage implements [role].
func (i *input) onMessage(from *peer, kind, subtype byte, source uint32, body []byte, now time.Time) {
	const reportSize = 20
	switch {
	case kind == senderReport && len(body) >= reportSize:
		from.flow, from.report, from.reportTime = source, uint32(binary.BigEndian.Uint64(body)>>16), now
	case kind == description:
		from.flow = source
	case kind == farewell && (!i.receiver.started || source == i.receiver.flow):
		i.ended = true
		i.wake()
	}
}

// source implements [role].
func (i *input) source() uint32 { return i.id }

// report implements [role].
func (i *input) report(to *peer, now time.Time) []byte {
	const oneBlock = 1
	delay := uint32(0)
	if to.report != 0 {
		delay = shortUnits(now.Sub(to.reportTime))
	}
	b := appendMessage(nil, receiverReport, oneBlock, i.id, to.flow, 0, uint32(uint16(i.receiver.next)), 0, to.report, delay)
	return appendName(b, i.id, programName)
}

// check implements [role]. It asks for the missing packets.
func (i *input) check(now time.Time) {
	if err := i.receiver.checkQueue(now); err != nil && i.err == nil {
		i.err = err
		i.wake()
	}
	origin := i.origin()
	if numbers := i.receiver.lost(now, i.limitedTrip(origin)); len(numbers) > 0 && origin != nil {
		b := appendMessage(i.report(origin, now), special, lostRanges, i.receiver.flow, lostWords(numbers)...)
		i.send(origin, b, true)
	}
}

// readPacket waits for the next packet.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - deliver: gets the data. It is valid only during the call.
func (i *input) readPacket(ctx context.Context, deliver func(data []byte)) error {
	i.mutex.Lock()
	defer i.mutex.Unlock()
	for {
		data, wait := i.receiver.read(time.Now())
		switch {
		case data != nil:
			deliver(data)
			return nil
		case i.err != nil:
			return i.err
		case i.ended && wait == 0:
			return io.EOF
		}
		if err := i.pause(ctx, wait); err != nil {
			return err
		}
	}
}

// output sends data.
type output struct {
	*link
	sender *sender
}

// onData implements [role]. A sender gets no data.
func (o *output) onData(*peer, *dataPacket, time.Time) {}

// source implements [role].
func (o *output) source() uint32 { return o.sender.flow }

// report implements [role].
func (o *output) report(_ *peer, now time.Time) []byte {
	t := o.clock(now)
	b := appendMessage(nil, senderReport, 0, o.sender.flow, uint32(t>>32), uint32(t), o.sender.stamp(now), 0, 0)
	return appendName(b, o.sender.flow, programName)
}

// onMessage implements [role].
func (o *output) onMessage(from *peer, kind, subtype byte, _ uint32, body []byte, now time.Time) {
	const reportSize, itemsStart = 24, 4
	send := func(number uint16) {
		to := o.target // All members of a multicast group can use the packet.
		if to == nil {
			to = from
		}
		if b := o.sender.again(number, now, o.limitedTrip(from)); b != nil {
			o.send(to, b, false)
		}
	}
	switch {
	case (kind == special && subtype == lostRanges || kind == lostBits) && len(body) >= itemsStart:
		eachLost(body[itemsStart:], kind == lostBits, send)
	case kind == receiverReport && len(body) >= reportSize && !from.hasEchoes:
		if report := binary.BigEndian.Uint32(body[16:]); report != 0 {
			passed := uint32(o.clock(now)>>16) - report
			from.measure(shortDuration(passed) - shortDuration(binary.BigEndian.Uint32(body[20:])))
		}
	case kind == farewell && from != o.target:
		delete(o.peers, from.address)
	}
}

// check implements [role].
func (o *output) check(time.Time) {}

// isReady tells if a receiver answered.
func (o *output) isReady() bool {
	for _, p := range o.peers {
		if p.hasName {
			return true
		}
	}
	return false
}

// waitForReceiver waits until a receiver answers.
//
// Parameters:
//   - ctx: the context that stops the wait.
func (o *output) waitForReceiver(ctx context.Context) error {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	for !o.isReady() {
		if err := o.pause(ctx, 0); err != nil {
			return err
		}
	}
	return nil
}

// sendToAll sends a data packet to all receivers.
//
// Parameters:
//   - b: the packet.
func (o *output) sendToAll(b []byte) {
	o.eachPeer(func(p *peer) {
		if p.hasName || o.target != nil {
			o.send(p, b, false)
		}
	})
}

// writePacket sends the data of one packet.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - data: the data.
func (o *output) writePacket(ctx context.Context, data []byte) error {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	for {
		now := time.Now()
		wait := o.sender.wait(now)
		if wait == 0 {
			o.sendToAll(o.sender.add(data, now))
			return nil
		}
		if err := o.pause(ctx, wait); err != nil {
			return err
		}
	}
}

// finish waits until the receivers do not ask for more packets. A receiver sees that a packet is missing only when a later packet arrives,
// thus the function sends the last packet again.
//
// Parameters:
//   - ctx: the context that stops the wait.
func (o *output) finish(ctx context.Context) {
	const repetitions, interval = 3, 50 * time.Millisecond
	o.mutex.Lock()
	defer o.mutex.Unlock()
	for i := 1; ; i++ {
		b, sent := o.sender.last()
		if len(b) == 0 || !o.isReady() {
			return
		}
		trip := time.Duration(0)
		for _, p := range o.peers {
			trip = max(trip, o.limitedTrip(p))
		}
		rest := time.Until(sent.Add(o.mostLatency + 2*trip + 2*tick))
		if rest <= 0 || o.pauseFully(ctx, min(rest, interval)) != nil {
			return
		}
		if i <= repetitions {
			o.sendToAll(b)
		}
	}
}

// pauseFully waits for a time, also if there is a change.
//
// Parameters: refer to [link.pause].
func (l *link) pauseFully(ctx context.Context, limit time.Duration) error {
	for end := time.Now().Add(limit); ; {
		rest := time.Until(end)
		if rest <= 0 {
			return nil
		}
		if err := l.pause(ctx, rest); err != nil {
			return err
		}
	}
}
