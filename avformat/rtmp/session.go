// RTMP network protocol
// Copyright (c) 2009 Konstantin Shishkov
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

// Ported to Go from libavformat/rtmpproto.c in FFmpeg 9.1.

package rtmp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// state tells what the two programs agreed.
type state int

// These are the values of [state].
const (
	stateStart   state = iota
	stateReady         // The stream can start.
	stateSeeking       // The messages before the answer to the seek operation are not useful.
	stateStopped
)

// session is a connection to a server or, if the program is the server, to a client.
type session struct {
	options
	access *avformat.Access
	target avformat.Address
	plays  bool // This program receives the stream.

	conn        avformat.Resource
	in          *chunkReader
	state       state
	calls       map[float64]string // The commands without an answer.
	streams     uint32             // The number of the last stream that this server made.
	stream      uint32             // The stream for the audio and the video.
	window      uint32             // How many bytes a program can send without a report.
	reportAfter uint32
	reported    int64   // The number of bytes in the last report.
	duration    float64 // The duration of the stream in seconds, or zero.

	verification []byte // The answer for a server that examines the player.
	login        string // The part of the address that has the answer for the password.
	triedLogin   bool
	reconnects   bool // Connect again with the login.

	guard  sync.Mutex // It protects the output, because the player and the reader of the messages can send.
	out    *chunkWriter
	number float64 // The number of the last command.
}

// open connects, and then waits until the stream can start.
func (s *session) open() (err error) {
	if s.verifyAddress != "" {
		if err := s.fetchPlayer(); err != nil {
			return err
		}
	}
	for {
		if s.conn, err = s.dial(); err != nil {
			return err
		}
		if err = s.start(); err != nil {
			s.conn.Close()
			return err
		}
		if !s.reconnects {
			return nil
		}
		s.reconnects = false
		s.conn.Close()
	}
}

// start does the handshake and sends or receives the first commands.
func (s *session) start() error {
	s.in, s.out = newChunkReader(s.conn), newChunkWriter(s.conn)
	s.calls, s.number, s.state = map[float64]string{}, 0, stateStart
	s.window, s.reportAfter, s.reported = 2500000, 1<<20, 0
	if s.listen {
		if err := greetClient(s.conn, s.access.Warn); err != nil {
			return err
		}
	} else {
		key, err := greetServer(s.conn, s.plays)
		if err != nil {
			return err
		}
		if s.playerSize > 0 && s.plays {
			if err := s.verifyPlayer(key); err != nil {
				return err
			}
		}
	}
	app, stream := splitPath(s.target.Path, s.app)
	s.app = app
	if s.playPath == "" {
		s.playPath = stream
	}
	if !s.listen {
		if err := s.connect(); err != nil {
			return err
		}
	}
	for s.state == stateStart && !s.reconnects {
		if _, err := s.receive(); err != nil {
			if err == io.EOF {
				err = errors.New("the other program closed the RTMP connection")
			}
			return err
		}
	}
	return nil
}

// send sends a message.
//
// Parameters:
//   - m: the message.
func (s *session) send(m *message) error {
	s.guard.Lock()
	defer s.guard.Unlock()
	return s.out.write(m)
}

// sendNumbers sends a message with big-endian numbers in the channel for the network.
//
// Parameters:
//   - kind: the type of the message.
//   - time: the time.
//   - numbers: the numbers. Each type has the size that it needs.
func (s *session) sendNumbers(kind byte, time uint32, numbers ...any) error {
	var data []byte
	for _, number := range numbers {
		data, _ = binary.Append(data, binary.BigEndian, number) // These types have no errors.
	}
	return s.send(&message{channel: channelNetwork, kind: kind, time: time, data: data})
}

// call sends a command that has a number.
//
// Parameters:
//   - channel: the channel.
//   - stream: the stream of the command, or zero.
//   - name: the name of the command.
//   - arguments: the values. Refer to [amf.Buffer.Values].
func (s *session) call(channel int, stream uint32, name string, arguments ...any) error {
	b := s.newCall(name)
	b.Null()
	b.Values(arguments...)
	return s.send(&message{channel: channel, kind: kindCommand, stream: stream, data: b})
}

// newCall starts a command with the next number.
//
// Parameters:
//   - name: the name of the command.
func (s *session) newCall(name string) (b amf.Buffer) {
	s.guard.Lock()
	s.number++
	number := s.number
	s.guard.Unlock()
	if name != "FCUnpublish" && name != "deleteStream" { // The program does not wait for these answers.
		s.calls[number] = name
	}
	b.Values(name, number)
	return b
}

// command is a command from the other program.
type command struct {
	name      string
	number    float64
	arguments []any
	stream    uint32
}

// parseCommand reads a command. The result is nil if the message is not a command.
//
// Parameters:
//   - m: the message.
func parseCommand(m *message) *command {
	values, _ := amf.Parse(m.data) // The values before an error are useful.
	if len(values) == 0 {
		return nil
	}
	c := &command{stream: m.stream}
	name, ok := values[0].(string)
	if c.name = name; !ok {
		return nil
	}
	if values = values[1:]; len(values) > 0 {
		c.number, _ = values[0].(float64)
		c.arguments = values[1:]
	}
	return c
}

// text returns an argument that is a text, or an empty text.
//
// Parameters:
//   - i: the number of the argument.
func (c *command) text(i int) string {
	if i < len(c.arguments) {
		text, _ := c.arguments[i].(string)
		return text
	}
	return ""
}

// status finds a value in the objects of the command.
//
// Parameters:
//   - name: the name of the value.
func (c *command) status(name string) string {
	for _, argument := range c.arguments {
		if members, ok := argument.(amf.Members); ok {
			if text := members.Text(name); text != "" {
				return text
			}
		}
	}
	return ""
}

// receive reads one message and does what it tells. The error is io.EOF if the stream ends.
func (s *session) receive() (*message, error) {
	if s.state == stateStopped {
		return nil, io.EOF
	}
	m, err := s.in.read()
	if err != nil {
		return nil, err
	}
	if s.in.count-s.reported > int64(s.reportAfter) {
		if err := s.sendNumbers(kindBytesRead, m.time+1, uint32(s.in.count)); err != nil {
			return nil, err
		}
		s.reported = s.in.count
	}
	if err := s.handle(m); err != nil && s.state != stateSeeking {
		return nil, err
	}
	if s.state == stateStopped {
		return nil, io.EOF
	}
	return m, nil
}

// handle does what a message tells. It ignores the messages with audio and video.
//
// Parameters:
//   - m: the message.
func (s *session) handle(m *message) error {
	var number uint32 // Many messages have one number.
	switch m.kind {
	case kindChunkSize, kindAbort, kindWindow, kindBandwidth:
		if len(m.data) < 4 {
			return fmt.Errorf("an RTMP message of type %d has only %d bytes: %w", m.kind, len(m.data), avutil.ErrInvalidData)
		}
		if number = binary.BigEndian.Uint32(m.data); int32(number) <= 0 {
			return fmt.Errorf("an RTMP message of type %d has the number %d: %w", m.kind, int32(number), avutil.ErrInvalidData)
		}
	}
	switch m.kind {
	case kindChunkSize:
		s.in.size = int(number)
		if !s.plays {
			return s.useChunkSize(m)
		}
	case kindAbort:
		s.in.abort(int(number))
	case kindWindow:
		s.reportAfter = number / 2 // An early report makes sure that the other program does not wait.
	case kindBandwidth:
		s.window = number
	case kindUserControl:
		return s.handleControl(m)
	case kindCommand:
		c := parseCommand(m)
		if c == nil {
			return nil
		}
		if act := commands[c.name]; act != nil {
			return act(s, c)
		}
	}
	return nil
}

// useChunkSize uses the size of the chunks of the other program also for the output.
//
// Parameters:
//   - m: the message with the size.
func (s *session) useChunkSize(m *message) error {
	s.guard.Lock()
	defer s.guard.Unlock()
	if err := s.out.write(m); err != nil {
		return err
	}
	s.out.size = s.in.size
	return nil
}

// These are the types of the messages of kindUserControl.
const (
	controlStreamBegin   = uint16(0)
	controlBufferTime    = uint16(3)
	controlPing          = uint16(6)
	controlPong          = uint16(7)
	controlVerify        = uint16(26)
	controlVerifyAnswer  = uint16(27)
	shortestControlBytes = 2
)

// handleControl answers a control message.
//
// Parameters:
//   - m: the message.
func (s *session) handleControl(m *message) error {
	if len(m.data) < shortestControlBytes {
		return fmt.Errorf("an RTMP control message is too short: %w", avutil.ErrInvalidData)
	}
	switch binary.BigEndian.Uint16(m.data) {
	case controlPing:
		if len(m.data) < 6 {
			return fmt.Errorf("an RTMP ping message is too short: %w", avutil.ErrInvalidData)
		}
		return s.sendNumbers(kindUserControl, m.time+1, controlPong, m.data[2:6])
	case controlVerify:
		if s.verification == nil {
			s.access.Warn("The server wants to examine the Flash player. Use the option rtmp_swfverify.")
			return nil
		}
		return s.sendNumbers(kindUserControl, 0, controlVerifyAnswer, s.verification)
	}
	return nil
}

// commands has the functions for the commands of the other program.
var commands map[string]func(*session, *command) error

func init() {
	// A function also uses this map, thus the map cannot get its value in its declaration.
	commands = map[string]func(*session, *command) error{
		// These are from a server.
		"_error":   (*session).handleError,
		"_result":  (*session).handleResult,
		"onStatus": (*session).handleStatus,
		"onBWDone": func(s *session, _ *command) error { return s.call(channelSystem, 0, "_checkbw") },
		// These are from a client.
		"connect":       (*session).acceptConnection,
		"releaseStream": (*session).confirm,
		"_checkbw":      (*session).confirm,
		"createStream":  (*session).createStream,
		"FCPublish":     (*session).preparePublish,
		"publish":       (*session).acceptPublish,
		"play":          (*session).acceptPlay,
		// The other program sends these at the end of a stream.
		"FCUnpublish":  (*session).finish,
		"closeStream":  (*session).finish,
		"deleteStream": (*session).finish,
	}
}

// finish ends the stream because the other program does not send more data. FFmpeg does not use this command, and gives an error
// at the end of the connection.
//
// Parameters:
//   - c: the command.
func (s *session) finish(*command) error {
	if s.state != stateStart {
		s.state = stateStopped
	}
	return nil
}

// halfCloser is a connection that can tell the other program that there is no more data, and can still receive.
type halfCloser interface{ CloseWrite() error }

// outputOf returns the part of a connection that can end the output, or nil if the connection does not support this.
//
// Parameters:
//   - conn: the connection.
func outputOf(conn avformat.Resource) halfCloser {
	if stream, ok := conn.(*network.Stream); ok {
		if half, ok := stream.Conn.(halfCloser); ok {
			return half
		}
	}
	half, _ := conn.(halfCloser)
	return half
}

// closeWrite ends the output of a connection.
//
// Parameters:
//   - conn: the connection.
func closeWrite(conn avformat.Resource) error {
	if half := outputOf(conn); half != nil {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}

// lastWait is the longest time that the program waits for the other program at the end of a connection.
const lastWait = time.Second

// close tells the other program that the stream ends, and closes the connection.
//
// Parameters:
//   - received: the channel that closes when no part of the program reads from the connection. It is nil if no part reads now.
func (s *session) close(received <-chan struct{}) error {
	var err error
	if s.state != stateStart && !s.plays {
		err = s.call(channelSystem, 0, "FCUnpublish", s.playPath)
	}
	if err == nil {
		err = s.call(channelSystem, 0, "deleteStream", float64(s.stream))
	}
	if received != nil && err == nil && closeWrite(s.conn) == nil {
		// If a connection closes while it receives data, the other program can lose the end of the stream.
		select {
		case <-received:
		case <-time.After(lastWait):
		}
	}
	return errors.Join(err, s.conn.Close())
}

// sampleAccess and metadata are the names of the notifications that a server sends to all players, and setFrame is the
// command that tells the server to do this.
const (
	metadata     = "onMetaData"
	sampleAccess = "|RtmpSampleAccess"
	setFrame     = "@setDataFrame"
)

// startsWith tells if a message starts with a text.
//
// Parameters:
//   - data: the message.
//   - text: the text.
func startsWith(data []byte, text string) bool {
	var b amf.Buffer
	b.String(text)
	return bytes.HasPrefix(data, b)
}
