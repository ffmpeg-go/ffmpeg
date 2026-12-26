// Apple HTTP Live Streaming demuxer
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

package hls

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/attributes"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// encryption is the method that protects a segment.
type encryption int

const (
	unencrypted     encryption = iota
	encryptedFile              // AES-128 encrypts the full segment.
	encryptedFrames            // SAMPLE-AES encrypts a part of each frame.
)

// protection tells how to decrypt a segment.
type protection struct {
	method  encryption
	address string // The address of the key.
	iv      [16]byte
}

// span is a file, or a part of a file.
type span struct {
	address string
	offset  int64
	size    int64 // It is -1 for a full file.
	protection
}

// place returns the position of the data.
func (s *span) place() fetch.Span {
	return fetch.Span{Address: s.address, Offset: s.offset, Size: s.size}
}

// segment is a part of the media.
type segment struct {
	span
	duration int64 // In microseconds.
	header   *span // The part with the header of the format, or nil.
	parts    []part
}

// continues tells if a segment directly follows a different one in the same file. Then one request can read both.
//
// Parameters:
//   - before: the other segment.
func (s *segment) continues(before *segment) bool {
	return before.size >= 0 && s.size >= 0 && s.address == before.address && s.offset == before.offset+before.size &&
		before.method == unencrypted && s.method == unencrypted && sameSpan(before.header, s.header)
}

// sameSpan compares two parts of files. They can be nil.
//
// Parameters:
//   - a, b: the parts.
func sameSpan(a, b *span) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.place() == b.place() && (a.method == unencrypted && b.method == unencrypted || a.protection == b.protection)
}

// growth tells how a playlist can change.
type growth int

const (
	sliding growth = iota // The server can add new segments and remove old ones.
	event                 // The server can only add segments.
	fixed
)

// media is the contents of a media playlist, which lists segments.
type media struct {
	growth
	delivery
	finished bool  // The server adds no more segments.
	target   int64 // The largest duration of a segment, in microseconds.
	sequence int64 // The number of the first segment.
	segments []segment
}

// duration returns the duration of the first segments in microseconds.
//
// Parameters:
//   - count: the number of segments.
func (m *media) duration(count int64) (sum int64) {
	for i := range min(max(count, 0), int64(len(m.segments))) {
		sum += m.segments[i].duration
	}
	return sum
}

// end returns the number of the segment after the last one.
func (m *media) end() int64 { return m.sequence + int64(len(m.segments)) }

// at returns the segment with a number, or nil. It can be the incomplete segment at the end.
//
// Parameters:
//   - number: the number.
func (m *media) at(number int64) *segment {
	if number == m.end() {
		return m.incomplete
	}
	if number < m.sequence || number > m.end() {
		return nil
	}
	return &m.segments[number-m.sequence]
}

// variant is an entry of a master playlist for one quality.
type variant struct {
	address                string
	bandwidth              int
	audio, video, subtitle string // The groups of the renditions.
}

// group returns the name of the group for a type of rendition.
//
// Parameters:
//   - kind: the type.
func (v *variant) group(kind avcodec.MediaType) string {
	return map[avcodec.MediaType]string{avcodec.Audio: v.audio, avcodec.Video: v.video, avcodec.Subtitle: v.subtitle}[kind]
}

// rendition is an entry of a master playlist for an alternative stream, such as a different language.
type rendition struct {
	kind        avcodec.MediaType
	address     string // It is empty if the playlist of the variant contains the stream.
	group       string
	language    string
	name        string
	disposition avformat.Disposition
}

// document is the contents of one playlist file.
type document struct {
	variants   []variant
	renditions []rendition
	playlists  []string // The addresses of the variants and of the renditions, in the order of the file.
	media      *media   // It is nil if the file only lists other playlists.
	start      *int64   // The preferred start in microseconds, or nil. A negative value is from the end.
}

var (
	errNoPlaylist = errors.New("the file does not start with #EXTM3U")
	errMixed      = errors.New("the media playlist contains a tag of a master playlist")
)

// parser reads a playlist.
type parser struct {
	document
	base string
	warn func(string)

	protection
	hasIV    bool
	header   *span
	variant  *variant // The next line is its address.
	duration *int64   // The next line is the address of a segment.
	offset   int64
	size     int64
	finished bool
	parts    []part // The parts of the next segment.
}

// parse reads a playlist.
//
// Parameters:
//   - text: the contents of the file.
//   - base: the address of the file.
//   - isMedia: true if the file must be a media playlist.
//   - warn: gets messages about incorrect entries.
func parse(text, base string, isMedia bool, warn func(string)) (*document, error) {
	p := &parser{base: base, warn: warn, size: -1}
	if isMedia {
		p.media = &media{}
	}
	first := true
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, " \t\r\n\v\f")
		if first {
			if line != "#EXTM3U" {
				return nil, fmt.Errorf("%w: %w", errNoPlaylist, avutil.ErrInvalidData)
			}
			first = false
			continue
		}
		var err error
		if tag, isTag := strings.CutPrefix(line, "#"); isTag {
			name, value, _ := strings.Cut(tag, ":")
			err = p.tag(name, value)
		} else if line != "" {
			p.address(line)
		}
		if err != nil {
			return nil, fmt.Errorf("the line %q: %w", line, err)
		}
	}
	if first {
		return nil, fmt.Errorf("%w: %w", errNoPlaylist, avutil.ErrInvalidData)
	}
	if p.media != nil {
		p.media.finished = p.finished
		p.endDelivery()
	}
	return &p.document, nil
}

// list returns the contents of the media playlist. The file becomes a media playlist at its first tag for segments.
func (p *parser) list() *media {
	if p.media == nil {
		p.media = &media{}
	}
	return p.media
}

// tag reads one line with a tag.
//
// Parameters:
//   - name: the name without the number sign.
//   - value: the text after the colon.
func (p *parser) tag(name, value string) error {
	switch name {
	case "EXT-X-STREAM-INF", "EXT-X-MEDIA":
		if p.media != nil {
			return fmt.Errorf("%w: %w", errMixed, avutil.ErrInvalidData)
		}
		if values := attributes.Parse(value); name == "EXT-X-MEDIA" {
			p.addRendition(values)
		} else {
			p.variant = &variant{
				bandwidth: cscan.Number(values["bandwidth"]),
				audio:     values["audio"], video: values["video"], subtitle: values["subtitles"],
			}
		}
	case "EXT-X-KEY":
		p.readKey(attributes.Parse(value))
	case "EXT-X-MAP":
		return p.readHeader(attributes.Parse(value))
	case "EXT-X-TARGETDURATION":
		seconds, _, _ := cscan.Cut(value)
		if seconds < 0 || seconds >= math.MaxInt64/second {
			return fmt.Errorf("the duration is not correct: %w", avutil.ErrInvalidData)
		}
		p.list().target = seconds * second
	case "EXT-X-MEDIA-SEQUENCE":
		number, _, _ := cscan.Cut(value)
		p.list().sequence = number & (math.MaxInt64 / 2)
	case "EXT-X-PLAYLIST-TYPE":
		p.list().growth = map[string]growth{"EVENT": event, "VOD": fixed}[value]
	case "EXT-X-START":
		text, found := strings.CutPrefix(value, "TIME-OFFSET=")
		start := cscan.Float(text)
		if !found || math.Abs(start) >= math.MaxInt64/second {
			p.warn("#EXT-X-START value is invalid, it will be ignored")
			return nil
		}
		p.start = new(int64(start * second))
	case "EXT-X-ENDLIST":
		p.finished = true
	case "EXTINF":
		duration := cscan.Float(value) * second
		if duration < 0 || duration > math.MaxInt64 {
			p.warn(fmt.Sprintf("EXTINF %s unsupported", value))
			duration = 0
		}
		p.duration = new(int64(duration))
	case "EXT-X-BYTERANGE":
		return p.readRange(value, &p.offset, &p.size)
	default:
		return p.readDelivery(name, value)
	}
	return nil
}

// second is one second in microseconds.
const second = 1_000_000

// readRange reads a part of a file, such as "1000@5000".
//
// Parameters:
//   - text: the text. The offset is optional.
//   - offset, size: the function changes the values.
func (p *parser) readRange(text string, offset, size *int64) error {
	length, rest, _ := cscan.Cut(text)
	if *size = length; len(rest) > 0 && rest[0] == '@' {
		*offset, _, _ = cscan.Cut(rest[1:])
	}
	if *size < 0 || *offset < 0 || *offset > math.MaxInt64-*size {
		return fmt.Errorf("the range is not correct: %w", avutil.ErrInvalidData)
	}
	return nil
}

// readKey reads how to decrypt the next segments.
//
// Parameters:
//   - values: the attributes of the tag.
func (p *parser) readKey(values map[string]string) {
	p.protection = protection{method: map[string]encryption{
		"AES-128": encryptedFile, "SAMPLE-AES": encryptedFrames,
	}[values["method"]]}
	digits, hasIV := values["iv"], false
	if len(digits) > 2 && strings.EqualFold(digits[:2], "0x") {
		iv, _ := hex.DecodeString(digits[2:])
		copy(p.iv[:], iv)
		hasIV = true
	}
	if p.hasIV = hasIV; p.method != unencrypted {
		p.protection.address = avformat.ResolveAddress(p.base, values["uri"])
	}
}

// protect returns how to decrypt the next part of the media. Without a value in the playlist, the number of the segment is the
// value for the first block.
func (p *parser) protect() protection {
	own := p.protection
	if !p.hasIV {
		m := p.list()
		binary.BigEndian.PutUint64(own.iv[8:], uint64(m.end()))
	}
	return own
}

// readHeader reads the address of the header for the next segments.
//
// Parameters:
//   - values: the attributes of the tag.
func (p *parser) readHeader(values map[string]string) error {
	if values["uri"] == "" {
		return fmt.Errorf("the header has no address: %w", avutil.ErrInvalidData)
	}
	h := &span{address: avformat.ResolveAddress(p.base, values["uri"]), size: -1, protection: p.protect()}
	if text := values["byterange"]; text != "" {
		if err := p.readRange(text, &h.offset, &h.size); err != nil {
			return err
		}
	}
	p.header = h
	return nil
}

// addRendition reads an alternative stream.
//
// Parameters:
//   - values: the attributes of the tag.
func (p *parser) addRendition(values map[string]string) {
	kinds := map[string]avcodec.MediaType{"AUDIO": avcodec.Audio, "VIDEO": avcodec.Video, "SUBTITLES": avcodec.Subtitle}
	kind, known := kinds[values["type"]]
	r := rendition{kind: kind, group: values["group-id"], language: values["language"], name: values["name"]}
	switch {
	case !known:
		if values["type"] != "CLOSED-CAPTIONS" { // The video contains the captions.
			p.warn(fmt.Sprintf("Can't support the type: %s", values["type"]))
		}
		return
	case values["uri"] != "":
		r.address = avformat.ResolveAddress(p.base, values["uri"])
	case kind == avcodec.Subtitle:
		p.warn("The URI tag is REQUIRED for subtitle.")
		return
	}
	if other := values["assoc-language"]; other != "" {
		r.language += "," + other
	}
	if values["default"] == "YES" {
		r.disposition |= avformat.DispositionDefault
	}
	if values["forced"] == "YES" {
		r.disposition |= avformat.DispositionForced
	}
	for text := range strings.SplitSeq(values["characteristics"], ",") {
		switch text {
		case "public.accessibility.describes-music-and-sound":
			r.disposition |= avformat.DispositionHearingImpaired
		case "public.accessibility.describes-video":
			r.disposition |= avformat.DispositionVisualImpaired
		}
	}
	if p.renditions = append(p.renditions, r); r.address != "" {
		p.playlists = append(p.playlists, r.address)
	}
}

// address reads the address after the tags of a variant or a segment.
//
// Parameters:
//   - text: the address.
func (p *parser) address(text string) {
	address := avformat.ResolveAddress(p.base, text)
	if p.variant != nil {
		p.variant.address = address
		p.variants = append(p.variants, *p.variant)
		p.playlists = append(p.playlists, address)
		p.variant = nil
	}
	if p.duration == nil {
		return
	}
	s := segment{span: span{address: address, size: p.size, protection: p.protect()}, duration: *p.duration, header: p.header, parts: p.parts}
	p.parts = nil
	if s.duration < second/1000 {
		p.warn(fmt.Sprintf("Cannot get correct #EXTINF value of segment %s, set to default value to 1ms.", address))
		s.duration = second / 1000
	}
	if p.duration = nil; p.size >= 0 {
		// A segment without an offset starts at the end of the segment before it.
		s.offset = p.offset
		p.offset += p.size
	} else {
		p.offset = 0
	}
	p.size = -1
	m := p.list()
	m.segments = append(m.segments, s)
}
