// The connection with WebRTC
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

package webrtc

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/dtls/v3"
	dtlsnet "github.com/pion/dtls/v3/pkg/net"

	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
)

// check is a request for which the program waits.
type check struct {
	number transaction
	target netip.AddrPort
	final  bool // The program uses this address if the other computer answers.
}

// link is the connection to a server. One UDP socket carries the checks of ICE, the handshake of DTLS, and the encrypted media.
type link struct {
	context context.Context
	fail    context.CancelCauseFunc // It stops the connection. The first call gives the reason.
	workers sync.WaitGroup

	socket     *net.UDPConn
	own, other credentials
	breaker    [8]byte // A random number for the checks.
	targets    []netip.AddrPort
	target     atomic.Pointer[netip.AddrPort] // The address that answered. It is nil before the first answer.
	answered   chan struct{}                  // It gets a value after the first answer if there are several addresses.
	ready      chan struct{}                  // The program closes it when the final address is known.
	isReady    sync.Once
	heard      atomic.Int64 // The time of the last answer in nanoseconds.

	guard  sync.Mutex
	checks []check

	handshakes chan []byte // The packets for DTLS.
	media      chan []byte // The encrypted packets of RTP and RTCP.
	secure     *dtls.Conn
}

// openLink opens the socket and starts to receive packets.
//
// Parameters:
//   - ctx: the context that stops the connection.
//   - own: the user and the password of this side.
//   - a: the answer of the server.
//   - bufferSize: the size of the buffers of the operating system, or -1 for the usual size.
func openLink(ctx context.Context, own credentials, a *answer, bufferSize int) (*link, error) {
	const handshakeQueue, mediaQueue, usualBuffer = 64, 4096, 384 * 1024
	l := &link{
		own: own, other: a.credentials, answered: make(chan struct{}, 1), ready: make(chan struct{}),
		handshakes: make(chan []byte, handshakeQueue), media: make(chan []byte, mediaQueue),
	}
	rand.Read(l.breaker[:])
	var unknown error
	for _, c := range a.candidates {
		target, err := network.Resolve(ctx, c.host, c.port)
		if err != nil {
			unknown = err // A different candidate can be correct.
			continue
		}
		l.targets = append(l.targets, target)
	}
	if len(l.targets) == 0 {
		return nil, unknown
	}
	socket, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	if bufferSize < 0 {
		bufferSize = usualBuffer
	}
	// The operating system can have a lower limit, thus an error is not important.
	socket.SetReadBuffer(bufferSize)
	socket.SetWriteBuffer(bufferSize)
	l.socket = socket
	l.context, l.fail = context.WithCancelCause(ctx)
	context.AfterFunc(l.context, func() { socket.Close() })
	l.workers.Go(l.receive)
	return l, nil
}

// receive reads the packets from the socket until the end of the connection.
func (l *link) receive() {
	const largestPacket, mostErrors = 65536, 100
	buffer := make([]byte, largestPacket)
	for failures := 0; ; {
		n, sender, err := l.socket.ReadFromUDPAddrPort(buffer)
		if err != nil {
			// Some operating systems report here that a computer rejected an earlier packet.
			if failures++; failures > mostErrors || errors.Is(err, net.ErrClosed) {
				l.fail(err)
				return
			}
			continue
		}
		failures = 0
		if n == 0 {
			continue
		}
		const firstHandshake, lastHandshake, firstMedia, lastMedia = 20, 63, 128, 191 // Refer to RFC 7983.
		packet := buffer[:n]
		switch first := packet[0]; {
		case isMessage(packet):
			l.readMessage(packet, netip.AddrPortFrom(sender.Addr().Unmap(), sender.Port()))
		case first >= firstHandshake && first <= lastHandshake:
			offerPacket(l.handshakes, packet)
		case first >= firstMedia && first <= lastMedia:
			offerPacket(l.media, packet)
		}
	}
}

// offerPacket puts a copy of a packet in a queue. If the queue is full, the packet is lost. The checks must continue although the program does
// not read the media.
//
// Parameters:
//   - queue: the queue.
//   - packet: the packet.
func offerPacket(queue chan<- []byte, packet []byte) {
	select {
	case queue <- slices.Clone(packet):
	default:
	}
}

// readMessage answers a check of the other computer, or uses its answer to a check of this program.
//
// Parameters:
//   - packet: the message.
//   - sender: the address from which it came.
func (l *link) readMessage(packet []byte, sender netip.AddrPort) {
	m, correct := readMessage(packet)
	if !correct {
		return
	}
	switch m.kind {
	case bindingRequest:
		if m.user != l.own.user+":"+l.other.user || !m.isFrom(l.own.password) {
			return
		}
		b := appendAttribute(newMessage(bindingAnswer, m.number), addressAttribute, maskedAddress(sender, m.number))
		l.socket.WriteToUDPAddrPort(finishMessage(b, l.own.password), sender)
		if l.target.Load() == nil {
			// The server can have an address that is not in its answer. Refer to RFC 8445, section 7.3.1.4.
			l.sendCheck(sender, true)
		}
	case bindingAnswer:
		if !m.isFrom(l.other.password) {
			return
		}
		l.guard.Lock()
		defer l.guard.Unlock()
		at := slices.IndexFunc(l.checks, func(c check) bool { return c.number == m.number && c.target == sender })
		if at < 0 {
			return
		}
		l.heard.Store(time.Now().UnixNano())
		isFirst := l.target.CompareAndSwap(nil, &sender)
		switch {
		case !l.checks[at].final:
			if isFirst {
				l.answered <- struct{}{}
			}
		case *l.target.Load() == sender:
			l.isReady.Do(func() { close(l.ready) })
		}
	}
}

// sendCheck asks an address for an answer.
//
// Parameters:
//   - target: the address.
//   - final: true if the program uses this address when the answer arrives.
func (l *link) sendCheck(target netip.AddrPort, final bool) {
	const mostChecks = 64                      // Older checks have no effect.
	const priority = 126<<24 | 65535<<8 | 0xFF // The priority of the address of a network card. Refer to RFC 8445, section 5.1.2.
	c := check{newTransaction(), target, final}
	l.guard.Lock()
	if l.checks = append(l.checks, c); len(l.checks) > mostChecks {
		l.checks = slices.Delete(l.checks, 0, 1)
	}
	l.guard.Unlock()
	b := appendAttribute(newMessage(bindingRequest, c.number), userAttribute, []byte(l.other.user+":"+l.own.user))
	if final {
		b = appendAttribute(b, useAttribute, nil)
	}
	b = appendAttribute(b, priorityAttribute, binary.BigEndian.AppendUint32(nil, priority))
	b = appendAttribute(b, controllingAttribute, l.breaker[:])
	// A lost packet and a packet that the system rejects have the same effect: no answer.
	l.socket.WriteToUDPAddrPort(finishMessage(b, l.other.password), target)
}

// findTarget finds an address of the other computer that answers.
//
// Parameters:
//   - ctx: the context that stops the search.
func (l *link) findTarget(ctx context.Context) error {
	const first, longest = 50 * time.Millisecond, 500 * time.Millisecond
	for wait := first; ; {
		if known := l.target.Load(); known != nil {
			l.sendCheck(*known, true)
		} else {
			for _, target := range l.targets {
				l.sendCheck(target, len(l.targets) == 1)
			}
		}
		select {
		case <-l.ready:
			return nil
		case <-l.answered: // Send the final check immediately.
		case <-time.After(wait):
			wait = min(2*wait, longest)
		case <-l.context.Done():
			return context.Cause(l.context)
		case <-ctx.Done():
			return fmt.Errorf("no address of the server answers: %w", ctx.Err())
		}
	}
}

// packetPipe is the connection that DTLS uses. Its input is a pipe, and its output is the socket of the link.
type packetPipe struct {
	net.Conn
	link *link
}

// Write implements [net.Conn].
func (p *packetPipe) Write(packet []byte) (int, error) { return len(packet), p.link.send(packet) }

// send sends a packet to the other computer.
//
// Parameters:
//   - packet: the packet.
func (l *link) send(packet []byte) error {
	if l.context.Err() != nil {
		return context.Cause(l.context)
	}
	_, err := l.socket.WriteToUDPAddrPort(packet, *l.target.Load())
	return err
}

// encrypt starts the encryption. It also starts the checks that keep the connection open.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - config: the certificate of this program and the function that checks the certificate of the server.
//   - server: true if the other computer starts the handshake.
//   - limit: the largest size of a packet.
//
// The results are the keys for the media: the key for the packets to the server, and the key for the packets from the server.
func (l *link) encrypt(ctx context.Context, config *tls.Config, server bool, limit int) (own, other string, err error) {
	inner, outer := net.Pipe()
	context.AfterFunc(l.context, func() { outer.Close() })
	l.workers.Go(func() {
		for {
			select {
			case packet := <-l.handshakes:
				outer.Write(packet) // After an error, the connection does not need these packets.
			case <-l.context.Done():
				return
			}
		}
	})
	conn := &packetPipe{inner, l}
	l.secure, err = network.StartDTLS(ctx, dtlsnet.PacketConnFromConn(conn), conn.RemoteAddr(), config, server, limit, true)
	if err != nil {
		return "", "", err
	}
	l.workers.Go(l.awaitEnd)
	l.workers.Go(l.keepAlive)

	state, _ := l.secure.ConnectionState()
	const keySize, saltSize = 16, 14
	keys, err := state.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", nil, 2*(keySize+saltSize))
	if err != nil {
		return "", "", err
	}
	if _, agreed := l.secure.SelectedSRTPProtectionProfile(); !agreed {
		return "", "", errors.New("the server does not support the encryption of the media")
	}
	side := func(i int) string {
		key, salt := keys[i*keySize:(i+1)*keySize], keys[2*keySize+i*saltSize:][:saltSize]
		return base64.StdEncoding.EncodeToString(append(slices.Clone(key), salt...))
	}
	if server {
		return side(1), side(0), nil
	}
	return side(0), side(1), nil
}

// awaitEnd waits until the other computer ends the encrypted connection.
func (l *link) awaitEnd() {
	buffer := make([]byte, 1<<14)
	for {
		if _, err := l.secure.Read(buffer); err != nil {
			l.fail(io.EOF)
			return
		}
	}
}

// keepAlive sends checks. If the other computer does not answer for a long time, the connection ends. Refer to RFC 7675.
func (l *link) keepAlive() {
	const interval, longestSilence = 5 * time.Second, 30 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if time.Since(time.Unix(0, l.heard.Load())) > longestSilence {
				l.fail(errors.New("the server does not answer any more"))
				return
			}
			l.sendCheck(*l.target.Load(), true)
		case <-l.context.Done():
			return
		}
	}
}

// close ends the connection.
func (l *link) close() {
	if l.secure != nil {
		l.secure.Close() // This tells the other computer about the end.
	}
	l.fail(net.ErrClosed)
	l.workers.Wait()
}

// decoder decrypts the packets of a link. Each sender has its own cipher, because each sender counts its packets.
type decoder struct {
	key     string
	reports *rtp.Cipher
	senders map[uint32]*rtp.Cipher
}

// newDecoder makes a decoder.
//
// Parameters:
//   - key: the key of the other computer.
func newDecoder(key string) (*decoder, error) {
	reports, err := rtp.NewCipher(network.MediaKeySuite, key)
	return &decoder{key: key, reports: reports, senders: map[uint32]*rtp.Cipher{}}, err
}

// decrypt decrypts a packet in its own memory. The results are the packet and the number that identifies the sender.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) decrypt(packet []byte) ([]byte, uint32, error) {
	const smallest, mostSenders = 12, 64
	if len(packet) < smallest {
		return nil, 0, io.ErrUnexpectedEOF
	}
	if rtp.IsReport(packet) {
		packet, err := d.reports.Decrypt(packet)
		if err != nil {
			return nil, 0, err
		}
		return packet, binary.BigEndian.Uint32(packet[4:]), nil
	}
	source := binary.BigEndian.Uint32(packet[8:])
	cipher := d.senders[source]
	if cipher == nil {
		var err error
		if cipher, err = rtp.NewCipher(network.MediaKeySuite, d.key); err != nil {
			return nil, 0, err
		}
	}
	packet, err := cipher.Decrypt(packet)
	if err != nil {
		return nil, 0, err
	}
	if len(d.senders) < mostSenders {
		d.senders[source] = cipher
	}
	return packet, source, nil
}

// hexadecimal returns a fingerprint in the form of a description, such as "0A:FF".
//
// Parameters:
//   - sum: the fingerprint.
func hexadecimal(sum []byte) string {
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}
