// TTML demuxer
// Copyright (C) 2015-2017 VLC authors and VideoLAN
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

// Ported to Go from modules/demux/ttml.c in VLC 4.0 (development version).

package textsub

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/ttml"
	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

func init() {
	register := func(d avformat.Descriptor, probe func([]byte) int, open func(*avformat.Input) (avformat.Demuxer, error)) {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: d, Probe: probe,
			Open: func(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) { return open(in) },
		})
	}
	register(avformat.Descriptor{
		Name: "ttml", LongName: "TTML subtitle", Extensions: []string{"ttml", "dfxp", "itt"},
	}, probeMarkup, openMarkup)
	register(avformat.Descriptor{
		Name: "usf", LongName: "Universal Subtitle Format", Extensions: []string{"usf"},
	}, probeUniversal, openUniversal)
}

// markupRoot finds the root element of a TTML document. The element can have a prefix.
var markupRoot = regexp.MustCompile(`<(?:[A-Za-z_][\w.-]*:)?tt[\s>]`)

// probeMarkup is the Probe function for TTML.
//
// Parameters:
//   - start: the first bytes of the file.
func probeMarkup(start []byte) int {
	text := xmltree.Start(start)
	if !strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "<") || !markupRoot.MatchString(text) {
		return 0
	}
	for _, space := range append([]string{ttml.Space}, ttml.OldSpaces...) {
		if strings.Contains(text, space) {
			return avformat.ProbeScoreMax
		}
	}
	return 0
}

// openMarkup reads a TTML file. Each packet is a complete document for a time in which the text on the screen does not change.
//
// Parameters:
//   - in: the input.
func openMarkup(in *avformat.Input) (avformat.Demuxer, error) {
	data, err := readDocument(in)
	if err != nil {
		return nil, err
	}
	d, err := ttml.Parse(data)
	if d == nil {
		return nil, fmt.Errorf("the TTML file is not correct: %w", err)
	}
	if err != nil {
		in.Warn(fmt.Sprintf("The TTML file has an error, and the text after it is lost: %v", err))
	}
	addStream(in, "ttml", avutil.Microseconds)
	q := &queue{}
	points := d.Points()
	for i := range max(len(points)-1, 0) {
		body := d.Snapshot(points[i])
		if body == nil {
			continue
		}
		start, end := points[i], points[i+1]
		length := int64(0)
		if end != ttml.Forever {
			length = (end - start).Microseconds()
		}
		q.add(d.Part(body, start, end), int64(i), start.Microseconds(), length)
	}
	q.complete(in)
	return q, nil
}

// largestDocument is the largest size of a file that a demuxer reads as an XML document.
const largestDocument = 64 << 20

// readDocument reads a file to its end.
//
// Parameters:
//   - in: the input.
func readDocument(in *avformat.Input) ([]byte, error) {
	const blockSize = 64 << 10
	var data []byte
	for {
		block := in.Reader.Next(blockSize)
		data = append(data, block...)
		if len(block) < blockSize {
			return data, nil
		}
		if len(data) > largestDocument {
			return nil, fmt.Errorf("the file is larger than %d bytes: %w", largestDocument, avutil.ErrInvalidData)
		}
	}
}

// These are the names of elements in a USF file.
const (
	universalRoot      = "USFSubtitles"
	universalSubtitles = "subtitles"
)

// probeUniversal is the Probe function for USF.
//
// Parameters:
//   - start: the first bytes of the file.
func probeUniversal(start []byte) int {
	text := strings.ToLower(xmltree.Start(start))
	if strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "<") && strings.Contains(text, "<"+strings.ToLower(universalRoot)) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openUniversal reads a USF file. As in Matroska files, the extra data is the document without its subtitles, and each packet
// has the elements of one subtitle.
//
// Parameters:
//   - in: the input.
func openUniversal(in *avformat.Input) (avformat.Demuxer, error) {
	data, err := readDocument(in)
	if err != nil {
		return nil, err
	}
	d, err := xmltree.Parse(data)
	if d == nil {
		return nil, fmt.Errorf("the USF file is not correct: %w", err)
	}
	if err != nil {
		in.Warn(fmt.Sprintf("The USF file has an error, and the text after it is lost: %v", err))
	}
	s := addStream(in, "usf", milliseconds)
	header := *d.Root
	header.Children = nil
	q := &queue{}
	for _, n := range d.Root.Children {
		if !strings.EqualFold(n.Name, universalSubtitles) {
			if n.Name != "" {
				header.Children = append(header.Children, n)
			}
			continue
		}
		for i, subtitle := range n.Children {
			if strings.EqualFold(subtitle.Name, "subtitle") {
				q.addUniversal(d, subtitle, int64(i))
			}
		}
	}
	s.Extradata = d.Write(&header)
	q.complete(in)
	return q, nil
}

// addUniversal adds a USF subtitle.
//
// Parameters:
//   - d: the document.
//   - n: the element of the subtitle.
//   - position: the position in the order of the file.
func (q *queue) addUniversal(d *xmltree.Document, n *xmltree.Node, position int64) *avcodec.Packet {
	start, ok := ttml.ParseClock(n.Attribute("", "start"))
	if !ok {
		return nil
	}
	length := int64(-1)
	if end, ok := ttml.ParseClock(n.Attribute("", "stop")); ok {
		length = max(end-start, 0).Milliseconds()
	} else if duration, ok := ttml.ParseClock(n.Attribute("", "duration")); ok {
		length = duration.Milliseconds()
	}
	return q.add(d.WriteChildren(n), position, start.Milliseconds(), length)
}
