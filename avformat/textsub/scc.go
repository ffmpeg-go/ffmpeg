// Files with closed captions in the format of Scenarist
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavformat/sccdec.c and libavformat/sccenc.c in FFmpeg 9.1.

package textsub

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	captions        avcodec.ID = "eia_608"
	captionsMark               = "Scenarist_SCC V1.0"
	captionSize                = 3    // A byte with the type, and two characters.
	captionMarker              = 0xFC // The type of a valid caption in the first field.
	captionDuration            = 11   // In milliseconds, for each byte of a packet.
	captionFrame               = 33   // The duration of a video frame in milliseconds. The files use 30 frames for a second.
)

func init() {
	d := avformat.Descriptor{Name: "scc", LongName: "Scenarist Closed Captions", Extensions: []string{"scc"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probeCaptions, Open: openCaptions})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: captions, OneStreamPerType: true, OnlyUsualCodecs: true, GlobalHeader: true,
		VariableRate: true, EqualTimes: true, New: newCaptionsMuxer,
	})
}

// probeCaptions is the Probe function for SCC.
//
// Parameters:
//   - start: the first bytes of the file.
func probeCaptions(start []byte) int {
	r := newProbeReader(start)
	r.skipLineBreaks()
	for i := range len(captionsMark) {
		if r.read() != captionsMark[i] {
			return 0
		}
	}
	return avformat.ProbeScoreMax
}

// openCaptions reads an SCC file. Each line has a time and the bytes of the captions as hexadecimal numbers.
//
// Parameters:
//   - in: the input.
func openCaptions(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const shortestLine, textStart = 14, 12
	addStream(in, captions, milliseconds)
	q := &queue{}
	r := newTextReader(in.Reader)
	var line []byte
	var last *avcodec.Packet
	for {
		position := r.position()
		var ok bool
		if line, ok = r.line(line, longestLine); !ok || len(line) < shortestLine {
			if r.atEnd() {
				break
			}
			continue
		}
		var clock [4]int
		if cscan.Scan(string(line), "%d:%d:%d%*[:;]%d", &clock[0], &clock[1], &clock[2], &clock[3]) != len(clock) {
			continue
		}
		frame := clock[3]
		clock[3] = 0
		start := clockTime(clock, 1000) + int64(frame)*captionFrame
		if last != nil {
			last.Duration = start - last.PTS
		}

		data := make([]byte, 0, longestLine)
		for text := string(line[textStart:]); len(data) < longestLine; {
			word, rest, _ := strings.Cut(strings.TrimLeft(text, " "), " ")
			if len(word) < 4 {
				break
			}
			first, second := hexadecimal(word[0])<<4|hexadecimal(word[1]), hexadecimal(word[2])<<4|hexadecimal(word[3])
			const eraseScreen = "942c"
			if len(data) > 12 && first == 0x94 && second == 0x20 && len(rest) >= 4 && strings.EqualFold(rest[:4], eraseScreen) {
				// The line contains more than one caption. The next one starts here.
				last = q.add(data, position, start, int64(len(data))*captionDuration)
				position += int64(len(data))
				start += last.Duration
				data = data[:0]
			}
			data = append(data, captionMarker, first, second)
			text = rest
		}
		last = q.add(data, position, start, 0)
	}
	q.complete(in)
	return q, nil
}

// hexadecimal returns the value of a digit. As in FFmpeg, other characters give a value that has no meaning.
//
// Parameters:
//   - c: the digit.
func hexadecimal(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// captionsMuxer writes SCC files.
type captionsMuxer struct {
	fileMuxer
	last   [4]int32 // The time of the last packet: the hours, the minutes, the seconds and the frames.
	inLine bool     // The line of the last packet is not complete.
	count  int      // The number of captions in the line.
}

// newCaptionsMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newCaptionsMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].TimeBase = milliseconds
	return &captionsMuxer{fileMuxer: fileMuxer{out}, last: [4]int32{-1, -1, -1, -1}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *captionsMuxer) WriteHeader() error {
	m.out.Writer.WriteString(captionsMark + "\n")
	return nil
}

// hasCaption tells if a caption of the first field has text.
//
// Parameters:
//   - caption: the caption.
func hasCaption(caption []byte) bool {
	const empty = 0x80 // A zero with its parity bit.
	return caption[0] == captionMarker && (caption[1] != empty || caption[2] != empty)
}

// WritePacket implements [avformat.Muxer].
func (m *captionsMuxer) WritePacket(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp {
		m.out.Warn("Insufficient timestamps.")
		return nil
	}
	now := [4]int32{
		int32(p.PTS / 3600000), int32(p.PTS/60000) % 60, int32(p.PTS/1000) % 60, int32(p.PTS%1000) / captionFrame,
	}
	w := m.out.Writer
	hasText := false
	for data := p.Data; len(data) >= captionSize; data = data[captionSize:] {
		if !hasCaption(data) {
			continue
		}
		hasText = true
		if !m.inLine {
			w.Printf("\n%02d:%02d:%02d:%02d\t", now[0], now[1], now[2], now[3])
			m.inLine = true
		}
		if m.count > 0 {
			w.Byte(' ')
		}
		w.Printf("%02x%02x", data[1], data[2])
		m.count++
	}
	if !hasText {
		return nil
	}
	if now != m.last {
		w.Byte('\n')
		m.inLine, m.count = false, 0
	}
	m.last = now
	return nil
}
