// Commands of RTMP clients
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
	"fmt"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// connect sends the command that selects the application.
func (s *session) connect() error {
	if s.targetAddress == "" {
		target := avformat.Address{Scheme: s.target.Scheme, Host: s.target.Host, Port: s.target.Port, Path: "/" + s.app}
		s.targetAddress = target.String()
	}
	if s.flashVersion == "" {
		s.flashVersion = "FMLE/3.0 (compatible; " + avformat.EncoderName + ")"
		if s.plays {
			v := clientVersion
			s.flashVersion = fmt.Sprintf("LNX %d,%d,%d,%d", v[0], v[1], v[2], v[3])
		}
	}
	b := s.newCall("connect")
	b.Object()
	member := func(name string, value any) {
		b.Key(name)
		b.Values(value)
	}
	member("app", s.app+s.login)
	if s.codecs != nil {
		b.Key("fourCcList")
		b.Array(len(s.codecs))
		for _, codec := range s.codecs {
			b.String(codec)
		}
	}
	if !s.plays {
		member("type", "nonprivate")
	}
	member("flashVer", s.flashVersion)
	if s.playerAddress != "" {
		member("swfUrl", s.playerAddress)
	} else if s.verifyAddress != "" {
		member("swfUrl", s.verifyAddress)
	}
	member("tcUrl", s.targetAddress+s.login)
	if s.plays {
		member("fpad", false)
		member("capabilities", 15.0)
		member("audioCodecs", 4071.0) // All codecs that RTMP has.
		member("videoCodecs", 252.0)
		member("videoFunction", 1.0)
		if s.pageAddress != "" {
			member("pageUrl", s.pageAddress)
		}
	}
	b.End()
	for text := range strings.FieldsSeq(s.extra) {
		if err := addExtra(&b, text); err != nil {
			return err
		}
	}
	return s.send(&message{channel: channelSystem, kind: kindCommand, data: b})
}

// addExtra adds a value from the option rtmp_conn.
//
// Parameters:
//   - b: the command.
//   - text: the type, a colon and the value, such as "S:text". If the value is in an object, the type is after the letter N and the
//     name is before the value, such as "NS:name:text".
func addExtra(b *amf.Buffer, text string) error {
	kind, value, found := strings.Cut(text, ":")
	if len(kind) == 2 && kind[0] == 'N' {
		var name string
		name, value, found = strings.Cut(value, ":")
		kind = kind[1:]
		b.Key(name)
	}
	if !found {
		return fmt.Errorf("the option rtmp_conn has the incorrect value %q", text)
	}
	isSet := !strings.HasPrefix(value, "0")
	switch kind {
	case "B":
		b.Bool(isSet)
	case "S":
		b.String(value)
	case "N":
		number, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("the option rtmp_conn: %w", err)
		}
		b.Number(number)
	case "Z":
		b.Null()
	case "O":
		if isSet {
			b.Object()
		} else {
			b.End()
		}
	default:
		return fmt.Errorf("the option rtmp_conn has the unknown type %q", kind)
	}
	return nil
}

// takeCall returns the name of the command to which an answer belongs, or an empty text.
//
// Parameters:
//   - c: the answer.
func (s *session) takeCall(c *command) string {
	name := s.calls[c.number]
	delete(s.calls, c.number)
	return name
}

// handleResult continues with the next command after an answer.
//
// Parameters:
//   - c: the answer.
func (s *session) handleResult(c *command) error {
	switch s.takeCall(c) {
	case "connect":
		return s.prepareStream()
	case "createStream":
		if number, ok := c.result(); ok {
			s.stream = uint32(number)
		} else {
			s.access.Warn("The RTMP server did not give the number of the stream")
		}
		return s.startStream()
	case "getStreamLength":
		s.duration, _ = c.result()
	}
	return nil
}

// result returns the number in an answer.
func (c *command) result() (float64, bool) {
	if len(c.arguments) < 2 {
		return 0, false
	}
	number, ok := c.arguments[1].(float64)
	return number, ok
}

// prepareStream asks for a stream after the server accepted the connection.
func (s *session) prepareStream() error {
	if !s.plays {
		for _, name := range []string{"releaseStream", "FCPublish"} {
			if err := s.call(channelSystem, 0, name, s.playPath); err != nil {
				return err
			}
		}
		return s.call(channelSystem, 0, "createStream")
	}
	if err := s.sendNumbers(kindWindow, 0, s.window); err != nil {
		return err
	}
	if err := s.call(channelSystem, 0, "createStream"); err != nil {
		return err
	}
	name := s.subscribe
	if name == "" && s.live == onlyLive {
		name = s.playPath
	}
	if name == "" {
		return nil
	}
	return s.call(channelSystem, 0, "FCSubscribe", name)
}

// startStream starts to publish or to play.
func (s *session) startStream() error {
	if !s.plays {
		return s.call(channelSource, s.stream, "publish", s.playPath, "live")
	}
	if s.live != onlyLive {
		if err := s.call(channelSource, 0, "getStreamLength", s.playPath); err != nil {
			return err
		}
	}
	if err := s.call(channelSource, s.stream, "play", s.playPath, float64(s.live)*1000); err != nil {
		return err
	}
	return s.sendNumbers(kindUserControl, 1, controlBufferTime, s.stream, uint32(s.bufferTime))
}

// handleError examines an answer that rejects a command.
//
// Parameters:
//   - c: the answer.
func (s *session) handleError(c *command) error {
	name, reason := s.takeCall(c), c.status("description")
	if reason == "" {
		reason = c.status("code")
	}
	switch name {
	case "_checkbw", "releaseStream", "FCSubscribe", "FCPublish", "getStreamLength":
		s.access.Warn(fmt.Sprintf("The RTMP server does not support %s: %s", name, reason))
		return nil // Many servers do not have these commands.
	case "connect":
		if strings.Contains(reason, "authmod=") {
			return s.logIn(reason)
		}
	}
	return fmt.Errorf("the RTMP server rejected the command %q: %s", name, reason)
}

// handleStatus examines a message about the state of the stream.
//
// Parameters:
//   - c: the message.
func (s *session) handleStatus(c *command) error {
	code := c.status("code")
	if c.status("level") == "error" {
		reason := c.status("description")
		if reason == "" {
			reason = code
		}
		return fmt.Errorf("the RTMP server gave an error: %s", reason)
	}
	switch code {
	case "NetStream.Play.Start", "NetStream.Publish.Start", "NetStream.Seek.Notify":
		s.state = stateReady
	case "NetStream.Play.Stop", "NetStream.Play.UnpublishNotify":
		s.state = stateStopped
	}
	return nil
}
