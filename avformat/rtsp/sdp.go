// SDP parser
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
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// origin tells from where the packets of a stream come.
type origin struct {
	host               string // The address of a multicast group, or of one of the computers. It can be empty.
	ttl                int
	permitted, blocked []string // The addresses of the senders.
}

// media is the description of one stream.
type media struct {
	rtp.Format
	origin
	port       int
	control    string // The address for the commands of RTSP.
	raw        bool   // The packets contain a transport stream without the headers of RTP.
	feedback   bool   // The sender wants to know if packets are missing.
	frameRate  avutil.Rational
	language   string
	suite, key string // The encryption, or empty.
}

// description is the description of a session.
type description struct {
	title, comment string
	control        string
	start, end     int64 // The range of the times in microseconds, or avutil.NoTimestamp.
	media          []*media
}

// mediaTypes gives the type of a stream for its name in a description.
var mediaTypes = map[string]avcodec.MediaType{
	"audio": avcodec.Audio, "video": avcodec.Video, "application": avcodec.Data, "text": avcodec.Subtitle,
}

// descriptionParser reads a description.
type descriptionParser struct {
	description
	accepts  func(avcodec.MediaType) bool
	most     int // The largest number of streams.
	session  origin
	language string
	current  *media // It is nil before the first stream.
	skip     bool   // The program does not use the current stream.
	named    bool   // The current stream has the name of its format.
}

// parseDescription reads a description in the format SDP. It ignores lines that it does not know, because many servers do not follow the
// standard.
//
// Parameters:
//   - text: the description.
//   - control: the usual address for the commands of RTSP.
//   - accepts: tells if the user wants a type of stream.
//   - most: the largest number of streams.
func parseDescription(text, control string, accepts func(avcodec.MediaType) bool, most int) *description {
	p := &descriptionParser{accepts: accepts, most: most, session: origin{ttl: usualLifetime}}
	p.control, p.start, p.end = control, avutil.NoTimestamp, avutil.NoTimestamp
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' || r == 0 }) {
		if line = strings.TrimLeft(line, " \t"); len(line) < 2 || line[1] != '=' {
			continue
		}
		p.line(line[0], line[2:])
	}
	return &p.description
}

// usualLifetime is the lifetime of the packets for a multicast group if the description does not give it.
const usualLifetime = 16

// line reads one line.
//
// Parameters:
//   - kind: the letter before the equals sign.
//   - value: the text after it.
func (p *descriptionParser) line(kind byte, value string) {
	if p.skip && kind != 'm' {
		return
	}
	switch kind {
	case 's':
		p.title = value
	case 'i':
		if p.current == nil {
			p.comment = value
		}
	case 'c':
		p.connection(strings.Fields(value))
	case 'm':
		p.addMedia(strings.Fields(value))
	case 'a':
		name, rest, _ := strings.Cut(value, ":")
		p.attribute(name, strings.TrimLeft(rest, " \t"))
	}
}

// place returns the origin that a line of the description changes.
func (p *descriptionParser) place() *origin {
	if p.current != nil {
		return &p.current.origin
	}
	return &p.session
}

// isNetwork tells if two words are the name of a network, such as "IN IP4".
//
// Parameters:
//   - words: the words.
//   - others: more names that are permitted in place of the IP version.
func isNetwork(words []string, others ...string) bool {
	return len(words) >= 2 && words[0] == "IN" && (words[1] == "IP4" || words[1] == "IP6" || slices.Contains(others, words[1]))
}

// connection reads an address, such as "IN IP4 224.2.1.1/127".
//
// Parameters:
//   - words: the words of the line.
func (p *descriptionParser) connection(words []string) {
	if len(words) < 3 || !isNetwork(words) {
		return
	}
	host, rest, hasLifetime := strings.Cut(words[2], "/")
	if _, err := netip.ParseAddr(host); err != nil {
		return
	}
	o := p.place()
	o.host, o.ttl = host, usualLifetime
	if hasLifetime {
		o.ttl = leadingNumber(rest)
	}
}

// addMedia adds a stream, such as "video 5004 RTP/AVP 96".
//
// Parameters:
//   - words: the words of the line.
func (p *descriptionParser) addMedia(words []string) {
	words = append(words, "", "", "", "")
	kind, known := mediaTypes[words[0]]
	if p.skip = !known || !p.accepts(kind) || len(p.media) >= p.most; p.skip {
		return
	}
	m := &media{origin: p.session, port: leadingNumber(words[1]), control: p.control, language: p.language}
	m.permitted, m.blocked = slices.Clone(m.permitted), slices.Clone(m.blocked)
	m.raw = words[2] == "udp"
	m.feedback = strings.Contains(words[2], "/AVPF") || strings.Contains(words[2], "/SAVPF")
	m.Type, m.Number = kind, leadingNumber(words[3])
	p.current, p.named = m, false
	p.media = append(p.media, m)
}

// attribute reads an attribute.
//
// Parameters:
//   - name: the name of the attribute.
//   - value: its value, or empty.
func (p *descriptionParser) attribute(name, value string) {
	words, m := strings.Fields(value), p.current
	switch name {
	case "control":
		p.setControl(value)
		return
	case "range":
		if start, end, valid := parseRange(value); valid {
			p.start, p.end = start, end
		}
		return
	case "source-filter":
		p.filter(words)
		return
	}
	if len(words) == 0 {
		return
	}
	if m == nil {
		if name == "lang" {
			p.language = words[0]
		}
		return
	}
	switch name {
	case "lang":
		m.language = words[0]
	case "rtpmap":
		p.format(words)
	case "fmtp":
		if number, parameters, _ := strings.Cut(value, " "); leadingNumber(number) == m.Number {
			m.Parameters = append(m.Parameters, parameters)
		}
	case "framesize":
		if len(words) > 1 && leadingNumber(words[0]) == m.Number {
			width, height, _ := strings.Cut(words[1], "-")
			m.Width, m.Height = leadingNumber(width), leadingNumber(height)
		}
	case "framerate":
		if rate, err := strconv.ParseFloat(words[0], 64); err == nil && rate > 0 {
			const accuracy = 1<<31 - 1
			m.frameRate = avutil.FromFloat(rate, accuracy)
		}
	case "crypto": // Refer to RFC 4568.
		if len(words) > 2 {
			if key, found := strings.CutPrefix(words[2], "inline:"); found {
				m.suite, m.key = words[1], key
			}
		}
	}
}

// format reads the name of a payload format, such as "96 opus/48000/2".
//
// Parameters:
//   - words: the words of the line.
func (p *descriptionParser) format(words []string) {
	m := p.current
	// Some servers give a wrong number. Then use the first format.
	same := leadingNumber(words[0]) == m.Number
	if len(words) < 2 || p.named || !same && m.Name != "" {
		return
	}
	p.named = same
	parts := append(strings.Split(words[1], "/"), "", "")
	m.Name, m.Rate, m.Channels = parts[0], leadingNumber(parts[1]), leadingNumber(parts[2])
}

// setControl reads the address for the commands of RTSP. The address for a stream can be relative to the address of the session.
//
// Parameters:
//   - value: the address.
func (p *descriptionParser) setControl(value string) {
	isAbsolute := strings.Contains(value, "://")
	switch {
	case p.current == nil:
		if isAbsolute {
			p.control = value
		}
	case isAbsolute:
		p.current.control = value
	default:
		p.current.control = strings.TrimSuffix(p.current.control, "/") + "/" + value
	}
}

// filter reads a list of senders, such as "incl IN IP4 232.3.4.5 192.0.2.10".
//
// Parameters:
//   - words: the words of the line.
func (p *descriptionParser) filter(words []string) {
	if len(words) < 5 || !isNetwork(words[1:], "*") {
		return
	}
	switch o := p.place(); words[0] {
	case "incl":
		o.permitted = append(o.permitted, words[4:]...)
	case "excl":
		o.blocked = append(o.blocked, words[4:]...)
	}
}

// leadingNumber returns the decimal number at the start of a text. If there is no number, it returns zero.
//
// Parameters:
//   - text: the text.
func leadingNumber(text string) int {
	end := strings.IndexFunc(text, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(text)
	}
	const bits = 32
	number, _ := strconv.ParseUint(text[:end], 10, bits)
	return int(min(number, 1<<31-1))
}

// parseRange reads a range of times in seconds, such as "npt=0-12.5". The result is false if the range has a different form.
//
// Parameters:
//   - text: the range.
//
// The end is avutil.NoTimestamp if the range has no end.
func parseRange(text string) (start, end int64, valid bool) {
	const kind = "npt="
	if len(text) < len(kind) || !strings.EqualFold(text[:len(kind)], kind) {
		return 0, 0, false
	}
	first, last, _ := strings.Cut(strings.TrimSpace(text[len(kind):]), "-")
	start, end = avutil.NoTimestamp, avutil.NoTimestamp
	if t, err := avutil.ParseDuration(strings.TrimSpace(first)); err == nil {
		start = t
		if t, err := avutil.ParseDuration(strings.TrimSpace(last)); err == nil {
			end = t
		}
	}
	return start, end, true
}
