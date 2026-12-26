// Messages of RTSP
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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// message is a command, or the reply to a command.
type message struct {
	method, target string // They are empty for a reply.
	status         int    // It is zero for a command.
	reason         string
	header         map[string][]string // The values of the headers. The names have only small letters.
	body           []byte
}

// arrival is one part of the data on the control connection. It is a message, or a packet of a stream.
type arrival struct {
	message *message
	channel int // The number of the packet. It identifies the stream.
	packet  []byte
	err     error // The reason why no more data comes.
}

const (
	statusOK                   = 200
	statusMultipleChoices      = 300
	statusBadRequest           = 400
	statusUnauthorized         = 401
	statusNotFound             = 404
	statusUnsupportedMedia     = 415
	statusSessionNotFound      = 454
	statusWrongState           = 455
	statusUnsupportedTransport = 461
	statusNotImplemented       = 501
)

// reasons has the text for each status that the program sends.
var reasons = map[int]string{
	statusOK: "OK", statusBadRequest: "Bad Request", statusNotFound: "Not Found", statusUnsupportedMedia: "Unsupported Media Type",
	statusSessionNotFound: "Session Not Found", statusWrongState: "Method Not Valid in This State",
	statusUnsupportedTransport: "Unsupported transport", statusNotImplemented: "Not Implemented",
}

// statusError is the reply of a server that rejected a command.
type statusError struct {
	command, reason string
	status          int
	location        string // The new address, or empty.
}

// Error implements [error].
func (e *statusError) Error() string {
	return fmt.Sprintf("the server rejected the command %s: %d %s", e.command, e.status, e.reason)
}

// packetMark is the byte before a packet on the control connection.
const packetMark = '$'

// readArrival reads a message or a packet from the control connection.
//
// Parameters:
//   - r: the connection.
func readArrival(r *bufio.Reader) (arrival, error) {
	for {
		first, err := r.Peek(1)
		if err != nil {
			return arrival{}, err
		}
		switch first[0] {
		case packetMark:
			var header [4]byte
			if _, err := io.ReadFull(r, header[:]); err != nil {
				return arrival{}, err
			}
			packet := make([]byte, binary.BigEndian.Uint16(header[2:]))
			_, err := io.ReadFull(r, packet)
			return arrival{channel: int(header[1]), packet: packet}, err
		case '\r', '\n': // Some computers send empty lines to keep the connection alive.
			r.Discard(1)
			continue
		}
		m, err := readMessage(r)
		return arrival{message: m}, err
	}
}

// readMessage reads a message with its body.
//
// Parameters:
//   - r: the connection.
func readMessage(r *bufio.Reader) (*message, error) {
	const largestHeader, largestBody = 1 << 16, 1 << 22
	m := &message{header: map[string][]string{}}
	size := 0
	for started := false; ; {
		part, err := r.ReadSlice('\n')
		if size += len(part); size > largestHeader || errors.Is(err, bufio.ErrBufferFull) {
			return nil, errors.New("a message on the control connection is too long")
		}
		if err != nil {
			return nil, err
		}
		line := string(bytes.TrimRight(part, "\r\n"))
		switch {
		case line == "":
			length := leadingNumber(m.get("content-length"))
			if length > largestBody {
				return nil, errors.New("the body of a message on the control connection is too long")
			}
			m.body = make([]byte, length)
			_, err := io.ReadFull(r, m.body)
			return m, err
		case !started:
			m.start(line)
			started = true
		default:
			name, value, _ := strings.Cut(line, ":")
			name = strings.ToLower(strings.TrimSpace(name))
			m.header[name] = append(m.header[name], strings.TrimSpace(value))
		}
	}
}

// start reads the first line of a message.
//
// Parameters:
//   - line: the line.
func (m *message) start(line string) {
	first, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	second, rest, _ := strings.Cut(strings.TrimSpace(rest), " ")
	// The program also uses this function for the replies of a server for HTTP.
	if strings.HasPrefix(first, "RTSP/") || strings.HasPrefix(first, "HTTP/") {
		m.status, m.reason = leadingNumber(second), rest
		return
	}
	m.method, m.target = first, second
}

// get returns the first value of a header, or an empty text.
//
// Parameters:
//   - name: the name with small letters.
func (m *message) get(name string) string {
	if values := m.header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// session returns the identifier of the session, and the time after which the server closes a session without commands. The time is zero if
// the message does not have it.
func (m *message) session() (identifier string, lifetime time.Duration) {
	identifier, parameters, _ := strings.Cut(m.get("session"), ";")
	if text, found := strings.CutPrefix(strings.ToLower(strings.TrimSpace(parameters)), "timeout="); found {
		lifetime = time.Duration(leadingNumber(text)) * time.Second
	}
	return strings.TrimSpace(identifier), lifetime
}

// notice returns the number of the event that a server reports, or zero.
func (m *message) notice() int {
	return max(leadingNumber(m.get("notice")), leadingNumber(m.get("x-notice")))
}

// startTime returns the start of the range of times in microseconds. The second result is false if the message has no range.
func (m *message) startTime() (int64, bool) {
	start, _, valid := parseRange(m.get("range"))
	return start, valid && start != avutil.NoTimestamp
}

// streamTimes returns the time of the first packet for the address of each stream.
func (m *message) streamTimes() map[string]uint32 {
	times := map[string]uint32{}
	for part := range strings.SplitSeq(m.get("rtp-info"), ",") {
		address := ""
		for field := range strings.SplitSeq(part, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(field), "=")
			switch strings.ToLower(name) {
			case "url":
				address = strings.Trim(value, `"`)
			case "rtptime":
				const bits = 32
				if time, err := strconv.ParseUint(value, 10, bits); err == nil && time != 0 && address != "" {
					times[address] = uint32(time)
				}
			}
		}
	}
	return times
}

// transport is a set of methods to send packets.
type transport int

// These are the values of [transport]. A lower value has priority.
const (
	overUDP transport = 1 << iota
	overTCP
	overMulticast
	overHTTP      transport = 1 << 8 // The control connection looks like a connection to a web server.
	overHTTPS     transport = 1 << 9
	noTransport   transport = 0
	allTransports           = overUDP | overTCP | overMulticast
)

// transportField is one method in the header Transport.
type transportField struct {
	method      transport // It is [noTransport] if the program does not know the method.
	first, last int       // The numbers of the packets on the control connection.
	client      int       // The port of the client, or zero.
	server      int       // The port of the server, or zero.
	port        int       // The port of a multicast group, or zero.
	ttl         int
	source      string // The address of the sender, or empty.
	destination string // The address of the receiver, or empty.
	records     bool   // The client sends the media.
}

// transports reads the header Transport.
func (m *message) transports() []transportField {
	var fields []transportField
	for part := range strings.SplitSeq(m.get("transport"), ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		parameters := strings.Split(part, ";")
		f := transportField{first: -1, last: -1}
		switch words := strings.Split(strings.ToUpper(strings.TrimSpace(parameters[0])), "/"); {
		case words[0] != "RTP" && words[0] != "RAW":
		case len(words) > 2 && words[2] == "TCP":
			f.method = overTCP
		default:
			f.method = overUDP
		}
		for _, parameter := range parameters[1:] {
			f.parameter(strings.TrimSpace(parameter))
		}
		fields = append(fields, f)
	}
	return fields
}

// parameter reads one parameter of a method.
//
// Parameters:
//   - text: the parameter, such as "server_port=5000-5001".
func (f *transportField) parameter(text string) {
	name, value, _ := strings.Cut(text, "=")
	number := leadingNumber(value)
	switch strings.ToLower(name) {
	case "multicast":
		if f.method == overUDP {
			f.method = overMulticast
		}
	case "interleaved":
		f.first, f.last = number, number
		if _, last, found := strings.Cut(value, "-"); found {
			f.last = leadingNumber(last)
		}
	case "client_port":
		f.client = number
	case "server_port":
		f.server = number
	case "port":
		f.port = number
	case "ttl":
		f.ttl = number
	case "source":
		f.source = value
	case "destination":
		f.destination = value
	case "mode":
		f.records = slices.Contains([]string{"record", "receive"}, strings.ToLower(strings.Trim(value, `"`)))
	}
}
