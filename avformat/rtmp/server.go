// Commands of RTMP servers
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
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// respond sends a command that does not get an answer.
//
// Parameters:
//   - stream: the stream of the command, or zero.
//   - b: the command.
func (s *session) respond(stream uint32, b amf.Buffer) error {
	return s.send(&message{channel: channelSystem, kind: kindCommand, stream: stream, data: b})
}

// acceptConnection answers the first command of a client.
//
// Parameters:
//   - c: the command.
func (s *session) acceptConnection(c *command) error {
	if !s.listen {
		return errors.New("the RTMP server sent a command of a client")
	}
	if app := c.status("app"); app != s.app {
		s.access.Warn(fmt.Sprintf("The RTMP client asks for the application %q, not for %q", app, s.app))
	}
	const isDynamic = byte(2) // The client can use its own limit.
	if err := errors.Join(
		s.sendNumbers(kindWindow, 0, s.window),
		s.sendNumbers(kindBandwidth, 0, s.window, isDynamic),
		s.sendNumbers(kindUserControl, 0, controlStreamBegin, uint32(0)),
		s.sendNumbers(kindChunkSize, 0, uint32(s.out.size)),
	); err != nil {
		return err
	}
	var b amf.Buffer
	b.Values("_result", c.number)
	b.Object()
	b.Key("fmsVer")
	b.String("FMS/3,0,1,123")
	b.Key("capabilities")
	b.Number(31)
	b.End()
	addStatus(&b, "NetConnection.Connect.Success", "Connection succeeded.", "")
	b = b[:len(b)-3] // Add one more member before the end.
	b.Key("objectEncoding")
	b.Number(0)
	b.End()
	if err := s.respond(0, b); err != nil {
		return err
	}
	b = nil
	b.Values("onBWDone", 0.0, nil, 8192.0)
	return s.respond(0, b)
}

// addStatus adds an object with a status.
//
// Parameters:
//   - b: the command.
//   - code, description: the status.
//   - details: more information, or empty.
func addStatus(b *amf.Buffer, code, description, details string) {
	b.Object()
	for _, member := range [][2]string{{"level", "status"}, {"code", code}, {"description", description}, {"details", details}} {
		if member[1] != "" {
			b.Key(member[0])
			b.String(member[1])
		}
	}
	b.End()
}

// confirm answers a command for which this server has nothing to do.
//
// Parameters:
//   - c: the command.
func (s *session) confirm(c *command) error { return s.returnValues(c) }

// returnValues answers a command.
//
// Parameters:
//   - c: the command.
//   - values: the values for the client.
func (s *session) returnValues(c *command, values ...any) error {
	var b amf.Buffer
	b.Values("_result", c.number, nil)
	b.Values(values...)
	return s.respond(0, b)
}

// createStream gives a number to a new stream.
//
// Parameters:
//   - c: the command.
func (s *session) createStream(c *command) error {
	if s.streams++; s.streams == 0 || s.streams == 2 {
		s.streams++ // The protocol uses these numbers for other functions.
	}
	return s.returnValues(c, float64(s.streams))
}

// preparePublish answers a client that will send a stream.
//
// Parameters:
//   - c: the command.
func (s *session) preparePublish(c *command) error {
	if err := s.examineStream(c, true); err != nil {
		return err
	}
	var b amf.Buffer
	b.String("onFCPublish")
	return s.respond(0, b)
}

// acceptPublish starts to receive a stream.
//
// Parameters:
//   - c: the command.
func (s *session) acceptPublish(c *command) error {
	if err := s.examineStream(c, true); err != nil {
		return err
	}
	name := c.text(1)
	return s.announce(c, "NetStream.Publish.Start", name+" is now published", name)
}

// acceptPlay starts to send a stream.
//
// Parameters:
//   - c: the command.
func (s *session) acceptPlay(c *command) error {
	if err := s.examineStream(c, false); err != nil {
		return err
	}
	s.stream = s.streams
	return s.announce(c, "NetStream.Play.Start", "playing stream", "")
}

// examineStream makes sure that the client and this program do not both send or both receive.
//
// Parameters:
//   - c: the command, which has the name of the stream.
//   - sends: the client sends the stream.
func (s *session) examineStream(c *command, sends bool) error {
	if sends != s.plays {
		return fmt.Errorf("the RTMP client sent the command %q, but the stream has the other direction", c.name)
	}
	path := s.target.Path
	name, expected := c.text(1), path[strings.LastIndexByte(path, '/')+1:]
	if name != expected {
		s.access.Warn(fmt.Sprintf("The RTMP client uses the stream %q, not %q", name, expected))
	}
	s.state = stateReady
	return nil
}

// announce tells a client that a stream starts.
//
// Parameters:
//   - c: the command of the client.
//   - code, description, details: refer to [addStatus].
func (s *session) announce(c *command, code, description, details string) error {
	if err := s.sendNumbers(kindUserControl, 0, controlStreamBegin, s.streams); err != nil {
		return err
	}
	var b amf.Buffer
	b.Values("onStatus", 0.0, nil)
	addStatus(&b, code, description, details)
	return s.respond(c.stream, b)
}
