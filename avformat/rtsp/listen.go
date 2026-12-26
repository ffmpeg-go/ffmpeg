// RTSP server for one client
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

// Ported to Go from libavformat/rtspdec.c in FFmpeg 9.1.

package rtsp

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
)

// commands has the commands that a client can send in each state.
var commands = map[sessionState]string{
	idle: "ANNOUNCE OPTIONS GET_PARAMETER TEARDOWN", paused: "OPTIONS GET_PARAMETER SETUP RECORD TEARDOWN",
	streaming: "OPTIONS GET_PARAMETER PAUSE TEARDOWN",
}

// containsWord tells if a list has a word. Spaces or commas are between the words.
//
// Parameters:
//   - list: the list.
//   - word: the word.
func containsWord(list, word string) bool {
	return slices.Contains(strings.FieldsFunc(list, func(r rune) bool { return r == ' ' || r == ',' }), word)
}

// listen waits for a client and does its commands until it starts to send the streams.
func (p *player) listen() error {
	protocol, err := p.split(p.in.Address)
	if err != nil {
		return err
	}
	wait := -1
	if seconds := p.options.listenTimeout; seconds > 0 {
		wait = min(seconds, 1<<20) * 1000 // It is in milliseconds.
	}
	target := avformat.Address{Scheme: protocol, Host: p.address.Host, Port: p.address.Port}
	timeout := p.timeout
	p.timeout = 0 // The options have a different time for the wait for the client.
	l, err := p.link(func(access *avformat.Access) (connection, error) {
		return network.Dial(target.String(), access, map[string]string{
			"listen": "1", "listen_timeout": fmt.Sprint(wait),
		})
	})
	if p.timeout = timeout; err != nil {
		return err
	}
	p.use(l)
	p.control.answer = p.serve
	p.control.alive.Stop() // The client must keep the session alive.
	for err == nil && p.state != streaming {
		select {
		case a := <-p.control.arrived:
			if a.packet == nil {
				err = p.control.take(a)
			}
		case <-p.access.Context.Done():
			err = p.access.Context.Err()
		}
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		err = errors.New("the client ended the session before it started to send")
	}
	p.control.close("")
	return err
}

// serve does a command of the client.
//
// Parameters:
//   - m: the command.
func (p *player) serve(m *message) error {
	const names = "Public: ANNOUNCE, PAUSE, SETUP, TEARDOWN, RECORD, GET_PARAMETER"
	// reject tells the client that a command failed, and ends the session.
	reject := func(status int, reason string) error {
		p.control.reply(m, status)
		return fmt.Errorf("the client sent an incorrect command %s: %s", m.method, reason)
	}
	if !containsWord(commands[p.state], m.method) {
		return reject(statusWrongState, "it is not possible in this state")
	}
	if session, _ := m.session(); p.control.identifier != "" && session != p.control.identifier &&
		!(session == "" && (m.method == "OPTIONS" || m.method == "GET_PARAMETER")) {
		return reject(statusSessionNotFound, "the identifier of the session is not correct")
	}
	session := "Session: " + p.control.identifier
	switch m.method {
	case "OPTIONS":
		return p.control.reply(m, statusOK, names)
	case "ANNOUNCE":
		if kind, _, _ := strings.Cut(m.get("content-type"), ";"); !strings.EqualFold(kind, "application/sdp") {
			return reject(statusUnsupportedMedia, "the type of the description is "+kind)
		}
		p.uri = m.target
		if p.useDescription(string(m.body)); len(p.tracks) == 0 {
			return reject(statusBadRequest, errNoStreams.Error())
		}
		p.state = paused
		return p.control.reply(m, statusOK)
	case "SETUP":
		return p.serveSetup(m, reject)
	case "RECORD":
		p.tracks = slices.DeleteFunc(p.tracks, func(t *track) bool { return t.conn == nil && t.high < t.low })
		if len(p.tracks) == 0 {
			return reject(statusWrongState, "there was no command SETUP")
		}
		if p.carrier == nil {
			if err := p.startReceivers(); err != nil {
				return reject(statusUnsupportedMedia, err.Error())
			}
		}
		p.state = streaming
		return p.control.reply(m, statusOK, session)
	case "PAUSE":
		p.state = paused
	case "TEARDOWN":
		p.control.reply(m, statusOK, session)
		return io.EOF
	}
	return p.control.reply(m, statusOK, session)
}

// serveSetup makes the connection for a track.
//
// Parameters:
//   - m: the command SETUP.
//   - reject: rejects the command.
func (p *player) serveSetup(m *message, reject func(status int, reason string) error) error {
	wanted := avformat.SplitAddress(m.target).Path
	i := slices.IndexFunc(p.tracks, func(t *track) bool { return avformat.SplitAddress(t.control).Path == wanted })
	if i < 0 {
		return reject(statusNotFound, "the stream "+m.target+" is not in the description")
	}
	t := p.tracks[i]
	if p.carrier != nil {
		return reject(statusWrongState, "the streams already started")
	}
	closeSockets(p.tracks[i : i+1])
	fields := m.transports()
	i = slices.IndexFunc(fields, func(f transportField) bool { return f.records && f.method&(overTCP|overUDP) != 0 })
	if i < 0 {
		return reject(statusUnsupportedTransport, "it has no transport that is possible")
	}
	f := fields[i]
	p.active = f.method
	reply := ""
	if f.method == overTCP {
		if f.first < 0 {
			return reject(statusUnsupportedTransport, "it has no numbers for the packets")
		}
		t.low, t.high = f.first, f.last
		reply = fmt.Sprintf("RTP/AVP/TCP;unicast;mode=record;interleaved=%d-%d", f.first, f.last)
	} else {
		var err error
		target := avformat.Address{Scheme: "rtp", Host: p.peer, Port: f.client}
		if t.conn, _, err = p.openPorts(target, p.firstPort); err != nil {
			return reject(statusUnsupportedTransport, err.Error())
		}
		if p.flags&onlyServer != 0 {
			if err := t.conn.SetTarget(p.peer, f.client, true); err != nil {
				return reject(statusUnsupportedTransport, err.Error())
			}
		}
		source := p.address.Host
		if host, _, err := net.SplitHostPort(p.control.conn.(link).LocalAddr().String()); err == nil {
			source = host
		}
		reply = "RTP/AVP/UDP;unicast;mode=record;source=" + source + ";client_port=" + pair(f.client) +
			";server_port=" + pair(t.conn.LocalPort())
	}
	if p.control.identifier == "" {
		p.control.identifier = fmt.Sprintf("%016d", rand.Uint64N(1e16)) // The standard needs a minimum of 8 digits.
	}
	return p.control.reply(m, statusOK, "Transport: "+reply, "Session: "+p.control.identifier)
}
