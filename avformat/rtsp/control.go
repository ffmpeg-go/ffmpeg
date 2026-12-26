// Control connection of RTSP
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtsp.c in FFmpeg 9.1.

package rtsp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

// control is the connection for the commands. It can also carry the packets of the streams.
//
// One goroutine reads all the data. All other functions are for the goroutine that uses the input or the output.
type control struct {
	context  context.Context // It stops the operations of the user.
	cancel   func()          // It stops the connection.
	conn     io.ReadWriteCloser
	arrived  chan arrival  // The program closes it after the last data.
	finished chan struct{} // The program does not need more data.
	warn     func(string)

	agent          string // The name of the program, or empty.
	user, password string
	auth           httpauth.State
	sequence       int // The number of the last command.
	identifier     string
	limit          time.Duration        // The longest wait for a reply, or zero.
	alive          *time.Ticker         // It tells when the program must send a command, because the server ends silent sessions.
	aliveCommand   string               // The command for that purpose.
	aliveTarget    string               // Its address.
	answer         func(*message) error // It replies to a command from the other computer.
	buffer         []byte               // The memory for a packet with its header.
}

// usualLifetimeOfSession is the time after which a server ends a silent session if it does not tell a different time.
const usualLifetimeOfSession = time.Minute

// newControl starts to read a connection.
//
// Parameters:
//   - ctx: the context of the user.
//   - cancel: stops the connection, or nil.
//   - conn: the connection. The method close closes it.
//   - warn: gets messages about problems.
func newControl(ctx context.Context, cancel func(), conn io.ReadWriteCloser, warn func(string)) *control {
	const queueLength = 256
	c := &control{
		context: ctx, cancel: cancel, conn: conn, warn: warn, aliveCommand: "OPTIONS",
		arrived: make(chan arrival, queueLength), finished: make(chan struct{}), alive: time.NewTicker(usualLifetimeOfSession / 2),
	}
	c.answer = c.answerServer
	go c.read()
	return c
}

// read gives all the data of the connection to the channel.
func (c *control) read() {
	defer close(c.arrived)
	const size = 1 << 14
	r := bufio.NewReaderSize(c.conn, size)
	for {
		a, err := readArrival(r)
		if err != nil {
			a = arrival{err: err}
		}
		select {
		case c.arrived <- a:
		case <-c.finished:
			return
		}
		if err != nil {
			return
		}
	}
}

// setLifetime sets the time after which the server ends a silent session.
//
// Parameters:
//   - lifetime: the time.
func (c *control) setLifetime(lifetime time.Duration) { c.alive.Reset(lifetime / 2) }

// send sends a command, and does not wait for the reply.
//
// Parameters:
//   - method: the name of the command.
//   - target: the address of the session or of a stream.
//   - body: the data after the headers, or nil.
//   - headers: more headers, such as "Accept: application/sdp".
func (c *control) send(method, target string, body []byte, headers ...string) error {
	c.sequence++
	var b strings.Builder
	line := func(format string, values ...any) { fmt.Fprintf(&b, format+"\r\n", values...) }
	line("%s %s RTSP/1.0", method, target)
	for _, header := range headers {
		line("%s", header)
	}
	line("CSeq: %d", c.sequence)
	if c.agent != "" {
		line("User-Agent: %s", c.agent)
	}
	if c.identifier != "" {
		line("Session: %s", c.identifier)
	}
	if c.user != "" {
		if value := c.auth.Header(c.user, c.password, target, method); value != "" {
			line("Authorization: %s", value)
		}
	}
	if len(body) > 0 {
		line("Content-Length: %d", len(body))
	}
	line("")
	b.Write(body)
	_, err := io.WriteString(c.conn, b.String())
	return err
}

// command sends a command, and waits for the reply. If the server needs a password, it sends the command again. The error is a [statusError]
// if the server rejected the command.
//
// Parameters: refer to [control.send].
func (c *control) command(method, target string, body []byte, headers ...string) (*message, error) {
	before := c.auth.Method
	for attempt := 0; ; attempt++ {
		if err := c.send(method, target, body, headers...); err != nil {
			return nil, err
		}
		reply, err := c.wait()
		if err != nil {
			return nil, err
		}
		if reply.status == statusUnauthorized && attempt == 0 && c.user != "" && c.auth.Method != httpauth.None &&
			(before == httpauth.None || c.auth.Stale) {
			continue
		}
		if identifier, _ := reply.session(); c.identifier == "" {
			c.identifier = identifier
		}
		if reply.status != statusOK {
			return reply, &statusError{method, reply.reason, reply.status, reply.get("location")}
		}
		return reply, nil
	}
}

// wait waits for the reply to the last command. It ignores the packets that arrive before it.
func (c *control) wait() (*message, error) {
	var late <-chan time.Time
	if c.limit > 0 {
		timer := time.NewTimer(c.limit)
		defer timer.Stop()
		late = timer.C
	}
	for {
		var a arrival
		select {
		case a = <-c.arrived:
		case <-late:
			return nil, fmt.Errorf("the server does not reply: %w", os.ErrDeadlineExceeded)
		case <-c.context.Done():
			return nil, c.context.Err()
		}
		if a.message == nil && a.packet != nil {
			continue
		}
		if err := c.take(a); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if a.message.status == 0 {
			continue
		}
		// The reply to a command that keeps the session alive can arrive first.
		if number := leadingNumber(a.message.get("cseq")); number == 0 || number >= c.sequence {
			return a.message, nil
		}
	}
}

// take uses an arrival that is not a packet. It replies to the commands of the other computer. The error [io.EOF] tells that the session ended.
//
// Parameters:
//   - a: the arrival.
func (c *control) take(a arrival) error {
	switch m := a.message; {
	case a.err != nil:
		if errors.Is(a.err, io.ErrUnexpectedEOF) {
			return io.EOF
		}
		return a.err
	case m == nil:
		return io.EOF // The program closed the channel.
	case m.status == 0:
		if err := c.answer(m); err != nil {
			return err
		}
	default:
		for _, value := range m.header["www-authenticate"] {
			c.auth.Challenge(value)
		}
		for _, value := range m.header["authentication-info"] {
			c.auth.Update(value)
		}
	}
	const (
		endReached, startReached, feedEnded, ticketExpired = 2101, 2104, 2306, 2401
		firstError, firstEndOfTerm, lastEndOfTerm          = 4400, 5500, 5599
	)
	switch notice := a.message.notice(); {
	case notice == endReached, notice == startReached, notice == feedEnded:
		return io.EOF
	case notice == ticketExpired, notice >= firstEndOfTerm && notice <= lastEndOfTerm:
		return fmt.Errorf("the server ended the session with the event %d: %w", notice, fs.ErrPermission)
	case notice >= firstError && notice < firstEndOfTerm:
		return fmt.Errorf("the server ended the session with the error %d", notice)
	}
	return nil
}

// answerServer replies to a command from a server.
//
// Parameters:
//   - m: the command.
func (c *control) answerServer(m *message) error {
	if m.method != "OPTIONS" && m.method != "GET_PARAMETER" {
		return c.reply(m, statusNotImplemented)
	}
	if session := m.get("session"); session != "" {
		return c.reply(m, statusOK, "Session: "+session)
	}
	return c.reply(m, statusOK)
}

// reply sends the reply to a command.
//
// Parameters:
//   - m: the command.
//   - status: the result.
//   - headers: more headers.
func (c *control) reply(m *message, status int, headers ...string) error {
	text := fmt.Sprintf("RTSP/1.0 %d %s\r\n", status, reasons[status])
	if number := m.get("cseq"); number != "" {
		headers = append([]string{"CSeq: " + number}, headers...)
	}
	_, err := io.WriteString(c.conn, text+strings.Join(append(headers, "", ""), "\r\n"))
	return err
}

// keepAlive sends a command, because the server ends a session without commands.
func (c *control) keepAlive() error { return c.send(c.aliveCommand, c.aliveTarget, nil) }

// sendPacket sends a packet of a stream.
//
// Parameters:
//   - channel: the number of the packet.
//   - packet: the packet.
func (c *control) sendPacket(channel int, packet []byte) error {
	c.buffer = append(c.buffer[:0], packetMark, byte(channel))
	c.buffer = append(binary.BigEndian.AppendUint16(c.buffer, uint16(len(packet))), packet...)
	_, err := c.conn.Write(c.buffer)
	return err
}

// close ends the session, and closes the connection.
//
// Parameters:
//   - target: the address of the session. If it is empty, the function does not tell the server that the session ends.
func (c *control) close(target string) error {
	if target != "" {
		// The server can use the session for a different client immediately if the program waits for the reply.
		const patience = 500 * time.Millisecond
		c.context, c.limit = context.Background(), patience
		late := time.AfterFunc(patience, c.stop)
		c.command("TEARDOWN", target, nil)
		late.Stop()
	}
	c.alive.Stop()
	c.stop()
	close(c.finished)
	err := c.conn.Close()
	for range c.arrived { // Wait for the end of the goroutine.
	}
	return err
}

// stop interrupts the operations of the connection.
func (c *control) stop() {
	if c.cancel != nil {
		c.cancel()
	}
}
