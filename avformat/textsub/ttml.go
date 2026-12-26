// Muxer for TTML subtitles
// Copyright (c) 2020 24i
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

// Ported to Go from libavformat/ttmlenc.c in FFmpeg 9.1.

package textsub

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// ttmlEncoderMark is at the start of the extradata if the packets are from the encoder. Two texts can come after it, and each one ends with a
// zero: the attributes of the element tt, and the elements before the body.
const ttmlEncoderMark = "lavc-ttmlenc"

// ttmlNamespaces are the usual attributes of the element tt.
const ttmlNamespaces = `  xmlns="http://www.w3.org/ns/ttml"
  xmlns:ttm="http://www.w3.org/ns/ttml#metadata"
  xmlns:tts="http://www.w3.org/ns/ttml#styling"
  xmlns:ttp="http://www.w3.org/ns/ttml#parameter"
`

// xmlText changes a text for an attribute of an XML element.
var xmlText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor:    avformat.Descriptor{Name: "ttml", LongName: "TTML subtitle", Extensions: []string{"ttml"}},
		SubtitleCodec: "ttml", OneStreamPerType: true, OnlyUsualCodecs: true, GlobalHeader: true, VariableRate: true, EqualTimes: true,
		New: newTTML,
	})
}

// newTTML makes the muxer for the type of the packets.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newTTML(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	s.SetTimeBase(64, 1, 1000)
	header, fromEncoder := strings.CutPrefix(string(s.Extradata), ttmlEncoderMark)
	if !fromEncoder {
		return &ttmlDocument{fileMuxer: fileMuxer{out}}, nil
	}
	m := &ttmlMuxer{fileMuxer: fileMuxer{out}, attributes: ttmlNamespaces}
	if header != "" {
		var complete, second bool
		m.attributes, header, complete = strings.Cut(header, "\x00")
		m.head, _, second = strings.Cut(header, "\x00")
		if !complete || !second {
			return nil, fmt.Errorf("failed to parse TTML header values from extradata: %w", avutil.ErrInvalidData)
		}
	}
	return m, nil
}

// ttmlDocument writes a packet that contains a full document.
type ttmlDocument struct {
	fileMuxer
	written bool
}

// WritePacket implements [avformat.Muxer].
func (m *ttmlDocument) WritePacket(p *avcodec.Packet) error {
	if m.written {
		return errors.New("a TTML file can have only one document, because an XML file has only one root element")
	}
	m.out.Writer.Write(p.Data)
	m.written = true
	return nil
}

// ttmlMuxer makes a document with one paragraph for each packet.
type ttmlMuxer struct {
	fileMuxer
	attributes string // The attributes of the element tt.
	head       string // The elements before the body.
}

// WriteHeader implements [avformat.Muxer].
func (m *ttmlMuxer) WriteHeader() error {
	language, _ := m.out.Streams[0].Metadata.Get("language")
	m.out.Writer.Printf("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<tt\n%s  xml:lang=\"%s\">\n%s  <body>\n    <div>\n",
		m.attributes, xmlText.Replace(language), m.head)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *ttmlMuxer) WritePacket(p *avcodec.Packet) error {
	w := m.out.Writer
	w.Printf("      <p\n        begin=\"%s\"\n        end=\"%s\">", ttmlTime(p.PTS), ttmlTime(p.PTS+p.Duration))
	w.Write(p.Data)
	w.WriteString("</p>\n")
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *ttmlMuxer) WriteTrailer() error {
	m.out.Writer.WriteString("    </div>\n  </body>\n</tt>\n")
	return nil
}

// ttmlTime returns the text for a time.
//
// Parameters:
//   - time: the time in milliseconds.
func ttmlTime(time int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", time/3600000, time/60000%60, time/1000%60, time%1000)
}
