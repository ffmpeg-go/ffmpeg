// Apple HTTP Live Streaming segmenter
// Copyright (c) Copyright (c) 2012, Luca Barbato
// Copyright (c) Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsplaylist.c in FFmpeg 9.1.

// Package m3u8 writes the playlists of HTTP Live Streaming. The muxers for HLS and DASH use it.
package m3u8

import (
	"bytes"
	"fmt"
	"math"
	"time"
)

// Kind tells how a playlist can change.
type Kind int

// These are the types of playlists.
const (
	Live  Kind = iota // The muxer adds segments and removes old ones.
	Event             // The muxer only adds segments.
	Fixed             // The playlist does not change.
)

// Writer makes the text of a playlist.
type Writer struct{ bytes.Buffer }

// print adds text.
//
// Parameters:
//   - format, values: refer to [fmt.Fprintf].
func (w *Writer) print(format string, values ...any) { fmt.Fprintf(&w.Buffer, format, values...) }

// attribute adds an attribute with a text, if the text is not empty.
//
// Parameters:
//   - name: the name of the attribute.
//   - value: the text.
func (w *Writer) attribute(name, value string) {
	if value != "" {
		w.print(",%s=\"%s\"", name, value)
	}
}

// Version writes the first lines of all playlists.
//
// Parameters:
//   - version: the version of the format.
func (w *Writer) Version(version int) { w.print("#EXTM3U\n#EXT-X-VERSION:%d\n", version) }

// Rendition is an alternative stream in a master playlist.
type Rendition struct {
	Group, Name, Language, Address string
	Default                        bool
	Channels                       int // The number of audio channels, or zero.
}

// choice returns the text for a Boolean value.
//
// Parameters:
//   - value: the value.
func choice(value bool) string {
	if value {
		return "YES"
	}
	return "NO"
}

// media writes an alternative stream.
//
// Parameters:
//   - kind: the type of the stream.
//   - r: the stream.
func (w *Writer) media(kind string, r Rendition) {
	w.print("#EXT-X-MEDIA:TYPE=%s,GROUP-ID=\"%s\",NAME=\"%s\",DEFAULT=%s", kind, r.Group, r.Name, choice(r.Default))
	w.attribute("LANGUAGE", r.Language)
	if r.Channels > 0 {
		w.print(",CHANNELS=\"%d\"", r.Channels)
	}
	w.print(",URI=\"%s\"\n", r.Address)
}

// Audio writes an audio stream.
//
// Parameters:
//   - r: the stream.
func (w *Writer) Audio(r Rendition) {
	r.Group = audioGroup(r.Group)
	w.media("AUDIO", r)
}

// Subtitles writes a subtitle stream.
//
// Parameters:
//   - r: the stream.
func (w *Writer) Subtitles(r Rendition) { w.media("SUBTITLES", r) }

// Captions writes closed captions that the video contains.
//
// Parameters:
//   - group, language: refer to [Rendition].
//   - instream: the number of the captions, such as "CC1".
func (w *Writer) Captions(group, language, instream string) {
	w.print("#EXT-X-MEDIA:TYPE=CLOSED-CAPTIONS,GROUP-ID=\"%s\",NAME=\"%s\"", group, instream)
	w.attribute("LANGUAGE", language)
	w.print(",INSTREAM-ID=\"%s\"\n", instream)
}

// audioGroup returns the name of an audio group in the file, or an empty text.
//
// Parameters:
//   - name: the name that the user gave.
func audioGroup(name string) string {
	if name == "" {
		return ""
	}
	return "group_" + name
}

// Variant is a stream with one quality in a master playlist.
type Variant struct {
	Address            string
	Bandwidth, Average int // In bits per second. The average is optional.
	Width, Height      int
	Codecs             string

	Audio, Captions, Subtitles string // The groups, or empty.
}

// Variant writes a stream with one quality.
//
// Parameters:
//   - v: the stream. It must have a bandwidth.
func (w *Writer) Variant(v Variant) {
	w.print("#EXT-X-STREAM-INF:BANDWIDTH=%d", v.Bandwidth)
	if v.Average != 0 {
		w.print(",AVERAGE-BANDWIDTH=%d", v.Average)
	}
	if v.Width > 0 && v.Height > 0 {
		w.print(",RESOLUTION=%dx%d", v.Width, v.Height)
	}
	w.attribute("CODECS", v.Codecs)
	w.attribute("AUDIO", audioGroup(v.Audio))
	w.attribute("CLOSED-CAPTIONS", v.Captions)
	w.attribute("SUBTITLES", v.Subtitles)
	w.print("\n%s\n\n", v.Address)
}

// Header is the first part of a media playlist.
type Header struct {
	Version       int
	Cache         int   // The value 0 or 1 tells if a player can keep the segments. The writer ignores other values.
	Target        int   // The largest duration of a segment in seconds.
	Sequence      int64 // The number of the first segment.
	Kind          Kind
	OnlyKeyFrames bool
}

// Header writes the first part of a media playlist.
//
// Parameters:
//   - h: the values.
func (w *Writer) Header(h Header) {
	w.Version(h.Version)
	if h.Cache == 0 || h.Cache == 1 {
		w.print("#EXT-X-ALLOW-CACHE:%s\n", choice(h.Cache == 1))
	}
	w.print("#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n", h.Target, h.Sequence)
	switch h.Kind {
	case Event:
		w.print("#EXT-X-PLAYLIST-TYPE:EVENT\n")
	case Fixed:
		w.print("#EXT-X-PLAYLIST-TYPE:VOD\n")
	}
	if h.OnlyKeyFrames {
		w.print("#EXT-X-I-FRAMES-ONLY\n")
	}
}

// Range is a part of a file.
type Range struct{ Size, Position int64 }

// Map writes the address of the header for the next segments.
//
// Parameters:
//   - address: the address.
//   - part: the part of the file, or nil for the full file.
func (w *Writer) Map(address string, part *Range) {
	w.print("#EXT-X-MAP:URI=\"%s\"", address)
	if part != nil {
		w.print(",BYTERANGE=\"%d@%d\"", part.Size, part.Position)
	}
	w.print("\n")
}

// Key writes how to decrypt the next segments.
//
// Parameters:
//   - address: the address of the key.
//   - iv: the value for the first block in hexadecimal digits, or empty.
func (w *Writer) Key(address, iv string) {
	w.print("#EXT-X-KEY:METHOD=AES-128,URI=\"%s\"", address)
	if iv != "" {
		w.print(",IV=0x%s", iv)
	}
	w.print("\n")
}

// Discontinuity writes that the next segment does not continue the segment before.
func (w *Writer) Discontinuity() { w.print("#EXT-X-DISCONTINUITY\n") }

// Independent writes that a player can start at each segment.
func (w *Writer) Independent() { w.print("#EXT-X-INDEPENDENT-SEGMENTS\n") }

// Segment is an entry of a media playlist.
type Segment struct {
	Address       string
	Discontinuity bool
	Duration      float64 // In seconds.
	Rounded       bool    // Write the duration as an integer.
	Part          *Range  // It is nil for a full file.
	Date          *time.Time
}

// Segment writes an entry.
//
// Parameters:
//   - s: the entry.
func (w *Writer) Segment(s Segment) {
	if s.Discontinuity {
		w.Discontinuity()
	}
	if s.Rounded {
		w.print("#EXTINF:%.0f,\n", math.RoundToEven(s.Duration))
	} else {
		w.print("#EXTINF:%f,\n", s.Duration)
	}
	if s.Part != nil {
		w.print("#EXT-X-BYTERANGE:%d@%d\n", s.Part.Size, s.Part.Position)
	}
	if s.Date != nil {
		w.print("#EXT-X-PROGRAM-DATE-TIME:%s\n", s.Date.Format("2006-01-02T15:04:05.000-0700"))
	}
	w.print("%s\n", s.Address)
}

// Date converts the seconds since 1970 to the date that a playlist shows. It discards the parts of a millisecond.
//
// Parameters:
//   - seconds: the time.
func Date(seconds float64) *time.Time {
	whole := int64(seconds)
	milliseconds := math.RoundToEven(1000 * (seconds - float64(whole)))
	date := time.Unix(whole, int64(min(max(milliseconds, 0), 999))*int64(time.Millisecond))
	return &date
}

// Delivery writes how the server publishes the parts of the segments.
//
// Parameters:
//   - target: the largest duration of a part in seconds.
//   - blocks: true if the server can wait for a new part before it sends the playlist.
func (w *Writer) Delivery(target float64, blocks bool) {
	const parts = 3 // The recommended distance of the player from the end.
	w.print("#EXT-X-SERVER-CONTROL:")
	if blocks {
		w.print("CAN-BLOCK-RELOAD=YES,")
	}
	w.print("PART-HOLD-BACK=%.6f\n#EXT-X-PART-INF:PART-TARGET=%.6f\n", parts*target, target)
}

// Part writes a part of the next segment.
//
// Parameters:
//   - address: the address.
//   - duration: the duration in seconds.
//   - independent: true if the part has a key frame.
func (w *Writer) Part(address string, duration float64, independent bool) {
	w.print("#EXT-X-PART:DURATION=%.6f,URI=\"%s\"", duration, address)
	if independent {
		w.print(",INDEPENDENT=YES")
	}
	w.print("\n")
}

// Hint writes the address of the next part. A player can ask for it before it exists.
//
// Parameters:
//   - address: the address.
func (w *Writer) Hint(address string) { w.print("#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"%s\"\n", address) }

// Prefetch writes the address of a segment that is not complete yet. A player can start to read it.
//
// Parameters:
//   - address: the address.
func (w *Writer) Prefetch(address string) { w.print("#EXT-X-PREFETCH:%s\n", address) }

// End writes that no more segments follow.
func (w *Writer) End() { w.print("#EXT-X-ENDLIST\n") }
