// Sessions of Media over QUIC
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

package moq

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// handler does the requests and gets the media of a session.
type handler interface {
	// answer does a request from the other side. The session calls it in a goroutine for each request, and closes the stream afterwards.
	//
	// Parameters:
	//   - r: the stream of the request.
	//   - m: the first message.
	answer(r *request, m *message)

	// expect tells that a stream with one direction started, before its header is known.
	//
	// Parameters:
	//   - number: the number of the stream. The numbers ascend in the order in which the other side started the streams.
	expect(number uint64)

	// identify tells that a stream contains no media.
	//
	// Parameters:
	//   - number: the number of the stream.
	identify(number uint64)

	// receive reads a media stream until its end. An error of type [sessionError] ends the session.
	//
	// Parameters:
	//   - r: the stream. It is after the type of the header.
	//   - kind: the type of the header.
	//   - number: the number of the stream.
	receive(r receivingStream, kind, number uint64) error

	// receivePacket reads an object from a packet that is not part of a stream.
	//
	// Parameters:
	//   - data: the packet.
	receivePacket(data []byte) error
}

// noMedia has the methods of a [handler] that needs no media from the other side.
type noMedia struct{}

// expect implements [handler].
func (noMedia) expect(uint64) {}

// identify implements [handler].
func (noMedia) identify(uint64) {}

// receive implements [handler].
func (noMedia) receive(r receivingStream, _, _ uint64) error {
	r.stop()
	return nil
}

// receivePacket implements [handler].
func (noMedia) receivePacket([]byte) error { return nil }

// session is one session of Media over QUIC. Both sides can send requests and media.
type session struct {
	connection
	options *connectionOptions
	handler handler
	warn    func(text string)

	context context.Context
	fail    context.CancelCauseFunc // It ends the session. The first call gives the reason.
	workers sync.WaitGroup

	control sendingStream
	started chan struct{} // The session closes it after the first message of the other side.

	guard      sync.Mutex
	nextNumber uint64 // The number of the next request.
}

// openSession opens the connection and exchanges the first messages.
//
// Parameters:
//   - access: the access to the network.
//   - a: the address.
//   - o: the options.
//   - h: gets the requests and the media.
//   - name: the name of this program for the other side.
func openSession(access *avformat.Access, a *address, o *connectionOptions, h handler, name string) (*session, error) {
	parent := access.Context
	if parent == nil {
		parent = context.Background()
	}
	attempt, cancel := parent, context.CancelFunc(func() {})
	if !o.listen { // There is no limit for the time until a client connects.
		attempt, cancel = context.WithTimeout(parent, o.timeout)
	}
	defer cancel()
	conn, err := o.connect(attempt, a)
	if err != nil {
		return nil, err
	}
	s := &session{connection: conn, options: o, handler: h, warn: access.Warn, started: make(chan struct{})}
	if s.warn == nil {
		s.warn = func(string) {}
	}
	if o.listen {
		s.nextNumber = 1
	}
	s.context, s.fail = context.WithCancelCause(parent)
	// Without this, a write operation continues to wait for a slow receiver.
	context.AfterFunc(parent, func() { conn.close(noError, "") })
	if err := s.start(a, name); err != nil {
		s.fail(err)
		s.end()
		return nil, err
	}
	return s, nil
}

// start sends the first message and waits for the first message of the other side.
//
// Parameters: refer to [openSession].
func (s *session) start(a *address, name string) error {
	const pathOption, hostOption, nameOption = 0x01, 0x05, 0x07
	hello := &message{kind: setup}
	if s.needsAddress() && !s.options.listen {
		hello.properties = properties{{kind: pathOption, data: []byte(a.path)}, {kind: hostOption, data: []byte(a.HostPort())}}
	}
	hello.properties = append(hello.properties, property{kind: nameOption, data: []byte(name)})
	var err error
	if s.control, err = s.openData(s.context); err != nil {
		return err
	}
	if _, err := s.control.Write(hello.appendTo(nil)); err != nil {
		return err
	}
	s.workers.Go(s.acceptData)
	s.workers.Go(s.acceptRequests)
	s.workers.Go(s.acceptPackets)
	select {
	case <-s.started:
		return nil
	case <-time.After(s.options.timeout):
		return fmt.Errorf("MoQ: no answer from the other side: %w", context.DeadlineExceeded)
	case <-s.context.Done():
		return s.reason()
	}
}

// ended tells if the session ended.
func (s *session) ended() bool { return s.context.Err() != nil || s.connection.Context().Err() != nil }

// reason returns the error that ended the session. The error is [io.EOF] if the other side ended it without a problem.
func (s *session) reason() error {
	if err := context.Cause(s.context); err != nil {
		return explain(err)
	}
	return explain(context.Cause(s.connection.Context())) // The goroutines did not see the end yet.
}

// wait waits until the first messages arrived. The result is false if the session ended.
func (s *session) wait() bool {
	select {
	case <-s.started:
		return true
	case <-s.context.Done():
		return false
	}
}

// acceptData starts a goroutine for each media stream.
func (s *session) acceptData() {
	for {
		r, err := s.connection.acceptData(s.context)
		if err != nil {
			s.fail(err)
			return
		}
		s.handler.expect(r.place)
		s.workers.Go(func() {
			if err := s.readData(r); err != nil {
				if problem, serious := errors.AsType[*sessionError](err); serious {
					s.fail(problem)
				}
				r.stop()
			}
		})
	}
}

// readData reads a stream with one direction.
//
// Parameters:
//   - r: the stream.
func (s *session) readData(r receivingStream) error {
	const padding = 0x132B3E28
	kind, err := readNumber(r)
	switch {
	case err != nil:
		s.handler.identify(r.place)
		return err
	case messageKind(kind) == setup:
		s.handler.identify(r.place)
		return s.readControl(r)
	case kind != padding && kind != fetchHeader && !isSubgroup(kind):
		return &sessionError{badStreamHeader, fmt.Sprintf("the type %#x of a stream is not known", kind)}
	case !s.wait():
		return s.reason()
	}
	return s.handler.receive(r, kind, r.place)
}

// readControl reads the control stream of the other side until the end of the session.
//
// Parameters:
//   - r: the stream. It is after the type of the first message.
func (s *session) readControl(r receivingStream) error {
	if _, err := readBody(r, setup); err != nil {
		return err
	}
	select {
	case <-s.started:
		return &sessionError{unexpectedMessage, "the other side has two control streams"}
	default:
		close(s.started)
	}
	for {
		m, err := readMessage(r)
		if err != nil {
			if problem, serious := errors.AsType[*sessionError](err); serious {
				return problem
			}
			// If the full connection ended, the program knows a better reason.
			if s.connection.Context().Err() != nil {
				s.fail(context.Cause(s.connection.Context()))
			}
			return &sessionError{closedControlStream, "the other side closed the control stream"}
		}
		if m.kind != goAway {
			return &sessionError{unexpectedMessage, "a request is on the control stream"}
		}
		text := "The server will stop soon."
		if m.address != "" {
			text += " The stream continues at " + m.address
		}
		s.warn(text)
	}
}

// acceptPackets reads the packets that are not part of a stream.
func (s *session) acceptPackets() {
	for {
		data, err := s.ReceiveDatagram(s.context)
		if err != nil {
			return // acceptData gets the same error.
		}
		if err := s.handler.receivePacket(data); err != nil {
			s.fail(err)
			return
		}
	}
}

// acceptRequests starts a goroutine for each request of the other side.
func (s *session) acceptRequests() {
	for {
		receiver, sender, err := s.acceptRequest(s.context)
		if err != nil {
			s.fail(err)
			return
		}
		r := &request{session: s, receivingStream: receiver, sendingStream: sender}
		s.workers.Go(func() {
			if !s.wait() {
				return
			}
			m, err := r.next()
			if err != nil {
				r.cancel()
				return
			}
			s.handler.answer(r, m)
			r.sendingStream.Close()
			r.receivingStream.stop()
		})
	}
}

// end closes the connection and waits for the goroutines.
func (s *session) end() {
	s.fail(nil)
	code, text := noError, ""
	if problem, found := errors.AsType[*sessionError](context.Cause(s.context)); found {
		code, text = problem.code, problem.text
	}
	s.connection.close(code, text)
	s.workers.Wait()
}

// request is one request and its answers.
type request struct {
	*session
	receivingStream
	sendingStream
	number uint64
}

// cancel ends the request.
func (r *request) cancel() {
	r.receivingStream.stop()
	r.sendingStream.stop()
}

// send sends a message.
//
// Parameters:
//   - m: the message.
func (r *request) send(m *message) error {
	_, err := r.sendingStream.Write(m.appendTo(nil))
	return err
}

// next reads the next message of the other side. An incorrect message ends the session.
func (r *request) next() (*message, error) {
	m, err := readMessage(r.receivingStream)
	if problem, serious := errors.AsType[*sessionError](err); serious {
		r.fail(problem)
	}
	return m, err
}

// reject sends an error and ends the request.
//
// Parameters:
//   - code: the reason.
//   - text: the description.
func (r *request) reject(code requestCode, text string) {
	r.send(&message{kind: requestError, code: uint64(code), reason: text})
}

// ask starts a request. The function adds the number of the request and the password of the user.
//
// Parameters:
//   - m: the first message.
func (s *session) ask(m *message) (*request, error) {
	receiver, sender, err := s.openRequest(s.context)
	if err != nil {
		return nil, err
	}
	s.guard.Lock()
	m.request = s.nextNumber
	s.nextNumber += 2
	s.guard.Unlock()
	if s.options.token != "" {
		const useValue, notInTable = 3, 0
		token := appendNumber(appendNumber(nil, useValue), notInTable)
		m.parameters = append([]parameter{{kind: tokenParameter, data: append(token, s.options.token...)}}, m.parameters...)
	}
	r := &request{session: s, receivingStream: receiver, sendingStream: sender, number: m.request}
	return r, r.send(m)
}

// result waits for the first answer to a request. The error is of the type [refusal] if the other side rejects the request.
func (r *request) result() (*message, error) {
	timer := time.AfterFunc(r.options.timeout, r.receivingStream.stop)
	m, err := r.next()
	inTime := timer.Stop()
	switch {
	case r.ended():
		return nil, r.reason()
	case !inTime:
		return nil, fmt.Errorf("MoQ: no answer to a request: %w", context.DeadlineExceeded)
	case err == io.EOF:
		return nil, errors.New("MoQ: the other side ended a request without an answer")
	case err != nil:
		return nil, err
	case m.kind == requestError:
		return nil, &refusal{requestCode(m.code), m.reason}
	}
	return m, nil
}
