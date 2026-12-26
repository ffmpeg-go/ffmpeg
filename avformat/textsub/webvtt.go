// WebVTT files
// Copyright (c) 2012 Clément Bœsch
// Copyright (c) 2013 Matthew Heaney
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

// Ported to Go from libavformat/webvttdec.c and libavformat/webvttenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	d := avformat.Descriptor{Name: "webvtt", LongName: "WebVTT subtitle", Extensions: []string{"vtt"}}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: avcodec.WebVTT, OnlyUsualCodecs: true, OneStreamPerType: true, VariableRate: true, EqualTimes: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			out.Streams[0].TimeBase = milliseconds
			return webVTTMuxer{fileMuxer{out}}, nil
		},
	})
	d.Extensions, d.Options = []string{"vtt", "webvtt"}, []string{"kind"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, ContentTypes: []string{"text/vtt"}, Probe: probeWebVTT, Open: openWebVTT})
}

const (
	webVTTMark = "WEBVTT"
	arrow      = "-->"
)

// probeWebVTT is the Probe function for WebVTT.
//
// Parameters:
//   - start: the first bytes of the file.
func probeWebVTT(start []byte) int {
	rest, found := strings.CutPrefix(strings.TrimPrefix(string(start[:min(len(start), 16)]), "\uFEFF"), webVTTMark)
	if found && (rest == "" || strings.IndexByte("\x00\n\r\t ", rest[0]) >= 0) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// webVTTKinds gives the property of the stream for each value of the option "kind".
var webVTTKinds = map[string]int{
	"subtitles": 0, "captions": int(avformat.DispositionCaptions), "descriptions": int(avformat.DispositionDescriptions),
	"metadata": int(avformat.DispositionMetadata),
}

// webVTTIgnored lists the starts of the blocks that are not a subtitle.
var webVTTIgnored = []string{"\uFEFF" + webVTTMark, webVTTMark, "STYLE", "REGION", "NOTE"}

// openWebVTT reads a WebVTT file. The function stops at the first block that is not correct.
//
// Parameters:
//   - in: the input.
//   - options: the options.
func openWebVTT(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, avcodec.WebVTT, milliseconds)
	s.Disposition |= avformat.Disposition(options.NamedInt("kind", 0, 0, math.MaxInt32, webVTTKinds))
	q := &queue{}
	r := &textReader{in: in.Reader}
	var block []byte
blocks:
	for {
		if block = r.chunk(block); len(block) == 0 {
			break
		}
		position := in.Reader.Tell()
		for _, ignored := range webVTTIgnored {
			if bytes.HasPrefix(block, []byte(ignored)) {
				continue blocks
			}
		}
		identifier, times := cutLine(block)
		if bytes.Contains(identifier, []byte(arrow)) {
			identifier, times = nil, block
		}
		start, end, settings, text, ok := parseWebVTTTimes(times)
		if !ok {
			break
		}
		p := q.add(text, position, start, end-start)
		if len(identifier) > 0 {
			p.SideData.Set(avcodec.SideWebVTTIdentifier, bytes.Clone(identifier))
		}
		if len(settings) > 0 {
			p.SideData.Set(avcodec.SideWebVTTSettings, bytes.Clone(settings))
		}
	}
	q.complete(in)
	return q, nil
}

// parseWebVTTTimes reads the line with the times of a subtitle. As in FFmpeg, a line break can be in a time.
//
// Parameters:
//   - block: the line and the lines after it.
//
// The result has the times in milliseconds, the settings after them, and the lines after the times.
func parseWebVTTTimes(block []byte) (start, end int64, settings, text []byte, ok bool) {
	first, last, found := bytes.Cut(block, []byte(arrow))
	if start, ok = parseWebVTTTime(string(first)); !ok || !found {
		return 0, 0, nil, nil, false
	}
	last = bytes.TrimLeft(last, " \t")
	if end, ok = parseWebVTTTime(string(last)); !ok {
		return 0, 0, nil, nil, false
	}
	last = last[max(bytes.IndexAny(last, "\n\r\t "), 0):]
	settings, text = cutLine(bytes.TrimLeft(last, "\t "))
	return start, end, settings, text, true
}

// parseWebVTTTime reads a time, such as "01:02:03.456" or "02:03.456". The result is in milliseconds.
//
// Parameters:
//   - text: the text.
func parseWebVTTTime(text string) (time int64, ok bool) {
	var clock [4]int
	if cscan.Scan(text, "%u:%u:%u.%u", &clock[0], &clock[1], &clock[2], &clock[3]) != 4 {
		if clock[0] = 0; cscan.Scan(text, "%u:%u.%u", &clock[1], &clock[2], &clock[3]) != 3 {
			return 0, false
		}
	}
	for i := range clock {
		clock[i] = int(int32(clock[i])) // As in FFmpeg, a negative number is possible.
	}
	return clockTime(clock, 1000), true
}

// webVTTMuxer writes WebVTT files.
type webVTTMuxer struct{ fileMuxer }

// WriteHeader implements [avformat.Muxer].
func (m webVTTMuxer) WriteHeader() error {
	m.out.Writer.WriteString(webVTTMark + "\n")
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m webVTTMuxer) WritePacket(p *avcodec.Packet) error {
	w := m.out.Writer
	w.Byte('\n')
	if identifier := p.SideData.Get(avcodec.SideWebVTTIdentifier); len(identifier) > 0 {
		w.Write(append(bytes.Clone(identifier), '\n'))
	}
	m.writeTime(p.PTS)
	w.WriteString(" " + arrow + " ")
	m.writeTime(p.PTS + p.Duration)
	if settings := p.SideData.Get(avcodec.SideWebVTTSettings); len(settings) > 0 {
		w.WriteString(" " + string(settings))
	}
	w.Byte('\n')
	w.Write(p.Data)
	w.Byte('\n')
	return nil
}

// writeTime writes a time. It has hours only if they are not zero.
//
// Parameters:
//   - time: the time in milliseconds.
func (m webVTTMuxer) writeTime(time int64) {
	if hours := time / 3600000; hours > 0 {
		m.out.Writer.Printf("%02d:", hours)
	}
	m.out.Writer.Printf("%02d:%02d.%03d", time/60000%60, time/1000%60, time%1000)
}
