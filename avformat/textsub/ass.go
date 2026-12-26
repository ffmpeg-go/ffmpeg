// ASS and SSA files
// Copyright (c) 2008 Michael Niedermayer
// Copyright (c) 2014 Clément Bœsch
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

// Ported to Go from libavformat/assdec.c and libavformat/assenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	d := avformat.Descriptor{Name: "ass", LongName: "SSA (SubStation Alpha) subtitle"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probeASS, Open: openASS})
	d.Extensions, d.Options = []string{"ass", "ssa"}, []string{"ignore_readorder"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: avcodec.ASS, OnlyUsualCodecs: true, OneStreamPerType: true,
		GlobalHeader: true, NoTimestamps: true, EqualTimes: true, New: newASSMuxer,
	})
}

// These are parts of an ASS file.
const (
	infoLine       = "[Script Info]"
	eventsLine     = "\n[Events]"
	stylesLine     = "\n[V4+ Styles]"
	formatMark     = "Format:"
	dialogueMark   = "Dialogue: "
	oldLayerPrefix = "Marked="
)

// probeASS is the Probe function for ASS.
//
// Parameters:
//   - start: the first bytes of the file.
func probeASS(start []byte) int {
	r := newProbeReader(start)
	r.skipLineBreaks()
	for i := range len(infoLine) {
		if r.read() != infoLine[i] {
			return 0
		}
	}
	return avformat.ProbeScoreMax
}

// openASS reads an ASS file. All lines that are not a subtitle belong to the header.
//
// Parameters:
//   - in: the input.
func openASS(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, avcodec.ASS, centiseconds)
	q := &queue{}
	r := newTextReader(in.Reader)
	var line []byte
	for {
		position := r.position()
		if line = r.lineWithBreak(line); len(line) == 0 {
			break
		}
		start, duration, layer, text, ok := parseDialogue(string(line))
		if !ok {
			s.Extradata = append(s.Extradata, line...)
			continue
		}
		q.add(fmt.Appendf(nil, "%d,%d,%s", len(q.subtitles), layer, text), position, start, duration)
	}
	q.sort(byTime) // As in FFmpeg, equal subtitles stay in the file.
	return q, nil
}

// lineWithBreak reads a line and its line break. The result is empty at the end of the file.
//
// Parameters:
//   - line: the memory for the line.
func (r *textReader) lineWithBreak(line []byte) []byte {
	line = line[:0]
	for {
		c := r.read()
		if c == 0 {
			return line
		}
		if line = append(line, c); c == '\n' {
			return line
		}
	}
}

// parseDialogue reads the line of a subtitle.
//
// Parameters:
//   - line: the line.
//
// The times are in units of 10 milliseconds. The result ok is false if the line has no subtitle that a player shows. Such a line
// can have the duration zero.
func parseDialogue(line string) (start, duration int64, layer int, text string, ok bool) {
	if !strings.HasPrefix(line, "Dialogue:") {
		return 0, 0, 0, "", false
	}
	var from, to [4]int
	size := 0
	cscan.Scan(line, "Dialogue: %*[^,],%d:%d:%d%*c%d,%d:%d:%d%*c%d,%n",
		&from[0], &from[1], &from[2], &from[3], &to[0], &to[1], &to[2], &to[3], &size)
	if size == 0 {
		return 0, 0, 0, "", false
	}
	start = clockTime(from, 100)
	if duration = int64(int32(clockTime(to, 100) - start)); duration <= 0 {
		return 0, 0, 0, "", false
	}
	// SSA files have the text "Marked=0" instead of the layer.
	layer = cscan.Number(line[len(dialogueMark):])
	return start, duration, layer, strings.TrimRight(line[size:], "\r\n"), true
}

// scriptLine is a line of a subtitle in the file.
type scriptLine struct {
	order int // The position in the original file.
	text  string
}

// assMuxer writes ASS files. It writes the subtitles in the order of the original file.
type assMuxer struct {
	fileMuxer
	next        int // The position of the next line in the original file.
	waiting     []scriptLine
	isOld       bool // The file is SSA.
	ignoreOrder bool
	trailer     []byte // The part of the header after the subtitles.
}

// newASSMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
//   - options: the options.
func newASSMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].TimeBase = centiseconds
	return &assMuxer{fileMuxer: fileMuxer{out}, ignoreOrder: options.Bool("ignore_readorder", false)}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *assMuxer) WriteHeader() error {
	header := m.out.Streams[0].Extradata
	if len(header) == 0 {
		return nil
	}
	hasEvents := false
	if i := bytes.Index(header, []byte(eventsLine)); i >= 0 {
		hasEvents = true
		if format := bytes.Index(header[i:], []byte(formatMark)); format >= 0 {
			i += format
			if end := bytes.IndexByte(header[i:], '\n'); end >= 0 {
				header, m.trailer = header[:i+end+1], header[i+end+1:]
			}
		}
	}
	m.isOld = !bytes.Contains(m.out.Streams[0].Extradata, []byte(stylesLine))
	m.writeLines(header)
	if !hasEvents {
		layer := "Layer"
		if m.isOld {
			layer = "Marked"
		}
		m.out.Writer.WriteString("[Events]\nFormat: " + layer + ", Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	}
	return nil
}

// writeLines writes text with the usual line breaks.
//
// Parameters:
//   - text: the text.
func (m *assMuxer) writeLines(text []byte) {
	for len(text) > 0 {
		var line []byte
		line, text = cutLine(text)
		m.out.Writer.Write(line)
		m.out.Writer.Byte('\n')
	}
}

// WritePacket implements [avformat.Muxer].
func (m *assMuxer) WritePacket(p *avcodec.Packet) error {
	text, _, _ := strings.Cut(string(p.Data), "\x00")
	order, text, _ := cscan.Cut(text)
	line := scriptLine{order: int(int32(order))}
	if line.order < m.next {
		m.out.Warn(fmt.Sprintf("Unexpected ReadOrder %d", line.order))
	}
	text = strings.TrimPrefix(text, ",")
	prefix := ""
	if m.isOld {
		prefix = oldLayerPrefix
		text = strings.TrimPrefix(text, oldLayerPrefix)
	}
	layer, text, _ := cscan.Cut(text)
	text = strings.TrimRight(strings.TrimPrefix(text, ","), "\r\n")
	line.text = fmt.Sprintf("%s%d,%s,%s,%s", prefix, layer, assTime(p.PTS), assTime(p.PTS+p.Duration), text)
	at, _ := slices.BinarySearchFunc(m.waiting, line.order, func(other scriptLine, order int) int {
		if other.order <= order { // A line with the same position comes first.
			return -1
		}
		return 1
	})
	m.waiting = slices.Insert(m.waiting, at, line)
	m.writeReady(m.ignoreOrder)
	return nil
}

// assTime returns a time as text, such as "1:02:03.45".
//
// Parameters:
//   - time: the time in units of 10 milliseconds. The format cannot have more than 9 hours.
func assTime(time int64) string {
	// As in FFmpeg, the parts have 32 bits.
	hours, minutes, seconds, fraction := int32(time/360000), int32(time/6000)%60, int32(time/100)%60, time%100
	if hours > 9 {
		hours, minutes, seconds, fraction = 9, 59, 59, 99
	}
	return fmt.Sprintf("%d:%02d:%02d.%02d", hours, minutes, seconds, fraction)
}

// writeReady writes the lines that wait, if no line before them is missing.
//
// Parameters:
//   - all: true to write all lines.
func (m *assMuxer) writeReady(all bool) {
	written := 0
	for _, line := range m.waiting {
		if line.order != m.next {
			if !all {
				break
			}
			m.out.Warn(fmt.Sprintf("ReadOrder gap found between %d and %d", m.next, line.order))
			m.next = line.order
		}
		m.out.Writer.WriteString(dialogueMark + line.text + "\n")
		m.next++
		written++
	}
	m.waiting = slices.Delete(m.waiting, 0, written)
}

// WriteTrailer implements [avformat.Muxer].
func (m *assMuxer) WriteTrailer() error {
	m.writeReady(true)
	m.writeLines(m.trailer)
	return nil
}
