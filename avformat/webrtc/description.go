// The description of a session with WebRTC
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
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// credentials identify one side of a connection for the checks of ICE.
type credentials struct{ user, password string }

// candidate is an address at which the other computer waits.
type candidate struct {
	host string
	port int
}

// answerMedia is one stream in the answer of a server.
type answerMedia struct {
	kind     string // For example "video".
	numbers  []int  // The payload types.
	rejected bool
	lines    []string // The attributes, without "a=".
	sources  []uint32 // The numbers that identify the senders.
}

// answer is the description from a server.
type answer struct {
	credentials
	hash, fingerprint string // The function and the value of the fingerprint of the certificate.
	serverStarts      bool   // The server starts the encrypted connection.
	lite              bool   // The server never sends its own checks.
	candidates        []candidate
	media             []answerMedia
}

// parseAnswer reads the description from a server.
//
// Parameters:
//   - text: the description in the format SDP.
func parseAnswer(text string) (*answer, error) {
	if !strings.HasPrefix(text, "v=") {
		return nil, errors.New("the server did not answer with a description of a session")
	}
	a := new(answer)
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		kind, value, _ := strings.Cut(line, "=")
		switch kind {
		case "m":
			a.addMedia(strings.Fields(value))
		case "a":
			a.attribute(value)
		}
	}
	switch {
	case a.user == "" || a.password == "":
		return nil, errors.New("the answer of the server has no user and password for ICE")
	case a.fingerprint == "":
		// Without it, a computer on the way could replace the encrypted connection with its own one.
		return nil, errors.New("the answer of the server has no fingerprint of its certificate")
	case len(a.candidates) == 0:
		return nil, errors.New("the answer of the server has no address for UDP")
	}
	return a, nil
}

// addMedia adds a stream, such as "video 9 UDP/TLS/RTP/SAVPF 96 97".
//
// Parameters:
//   - words: the words of the line.
func (a *answer) addMedia(words []string) {
	if len(words) < 3 {
		return
	}
	m := answerMedia{kind: words[0], rejected: words[1] == "0"}
	for _, word := range words[3:] {
		if number, err := strconv.Atoi(word); err == nil && number >= 0 && number < 128 {
			m.numbers = append(m.numbers, number)
		}
	}
	m.rejected = m.rejected || len(m.numbers) == 0
	a.media = append(a.media, m)
}

// attribute reads an attribute. All streams use the same connection, thus only the first value is important for most attributes.
//
// Parameters:
//   - text: the attribute.
func (a *answer) attribute(text string) {
	name, value, _ := strings.Cut(text, ":")
	words := strings.Fields(value)
	first := ""
	if len(words) > 0 {
		first = words[0]
	}
	set := func(to *string, value string) {
		if *to == "" {
			*to = value
		}
	}
	switch name {
	case "ice-lite":
		a.lite = true
	case "ice-ufrag":
		set(&a.user, first)
	case "ice-pwd":
		set(&a.password, first)
	case "fingerprint":
		if len(words) == 2 && a.fingerprint == "" {
			a.hash, a.fingerprint = strings.ToLower(first), strings.ToUpper(words[1])
		}
	case "setup":
		a.serverStarts = a.serverStarts || first == "active"
	case "candidate":
		// For example "1 1 udp 2130706431 192.0.2.1 5000 typ host". Refer to RFC 8839, section 5.1.
		if len(words) < 8 || words[1] != "1" || !strings.EqualFold(words[2], "udp") {
			return
		}
		port, err := strconv.ParseUint(words[5], 10, 16)
		if c := (candidate{words[4], int(port)}); err == nil && port > 0 && !slices.Contains(a.candidates, c) {
			a.candidates = append(a.candidates, c)
		}
	}
	if len(a.media) == 0 {
		return
	}
	m := &a.media[len(a.media)-1]
	m.lines = append(m.lines, text)
	switch name {
	case "inactive":
		m.rejected = true
	case "ssrc":
		if source, err := strconv.ParseUint(first, 10, 32); err == nil && !slices.Contains(m.sources, uint32(source)) {
			m.sources = append(m.sources, uint32(source))
		}
	}
}

// repeats returns the payload type of the media that an other payload type sends again. If the payload type has a different purpose, the second
// result is false. Refer to RFC 4588.
//
// Parameters:
//   - number: the payload type.
func (m *answerMedia) repeats(number int) (media int, found bool) {
	if !strings.EqualFold(m.codec(number), "rtx") {
		return 0, false
	}
	prefix := fmt.Sprintf("fmtp:%d apt=", number)
	for _, line := range m.lines {
		if value, isSame := strings.CutPrefix(line, prefix); isSame {
			value, _, _ = strings.Cut(value, ";")
			media, err := strconv.Atoi(strings.TrimSpace(value))
			return media, err == nil
		}
	}
	return 0, false
}

// repeater returns the payload type for packets that a sender sends again. The second result is false if the server does not support it.
//
// Parameters:
//   - number: the payload type of the media.
func (m *answerMedia) repeater(number int) (int, bool) {
	for _, n := range m.numbers {
		if media, found := m.repeats(n); found && media == number {
			return n, true
		}
	}
	return 0, false
}

// codec returns the name of a payload format, or an empty text if the answer does not contain it.
//
// Parameters:
//   - number: the payload type.
func (m *answerMedia) codec(number int) string {
	prefix := fmt.Sprintf("rtpmap:%d ", number)
	for _, line := range m.lines {
		if format, found := strings.CutPrefix(line, prefix); found {
			name, _, _ := strings.Cut(format, "/")
			return name
		}
	}
	return ""
}

// offer has the values that all streams of the own description have in common.
type offer struct {
	credentials
	fingerprint string
	role        string // The part of this computer in the encrypted connection: "active", "passive" or "actpass".
}

// header returns the lines before the first stream.
//
// Parameters:
//   - software: the name of the program that made the description.
//   - number: the number of the session.
//   - name: the name of the session.
//   - streams: the names of the streams.
func (o *offer) header(software, number, name string, streams []string) string {
	return fmt.Sprintf("v=0\r\no=%s %s 2 IN IP4 127.0.0.1\r\ns=%s\r\nt=0 0\r\na=group:BUNDLE %s\r\n"+
		"a=extmap-allow-mixed\r\na=msid-semantic: WMS\r\n", software, number, name, strings.Join(streams, " "))
}

// media returns the first lines of a stream.
//
// Parameters:
//   - kind: "audio" or "video".
//   - name: the name of the stream.
//   - direction: "sendonly" or "recvonly".
//   - numbers: the payload types.
func (o *offer) media(kind, name, direction string, numbers ...int) string {
	list := strings.Trim(fmt.Sprint(numbers), "[]")
	return fmt.Sprintf("m=%s 9 UDP/TLS/RTP/SAVPF %s\r\nc=IN IP4 0.0.0.0\r\na=ice-ufrag:%s\r\na=ice-pwd:%s\r\na=fingerprint:sha-256 %s\r\n"+
		"a=setup:%s\r\na=mid:%s\r\na=%s\r\na=rtcp-mux\r\n", kind, list, o.user, o.password, o.fingerprint, o.role, name, direction)
}
