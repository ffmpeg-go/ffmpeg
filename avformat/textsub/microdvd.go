// MicroDVD files
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (c) 2012 Clément Bœsch <u pkh me>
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

// Ported to Go from libavformat/microdvddec.c and libavformat/microdvdenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	microDVD            avcodec.ID = "microdvd"
	microDVDStyle                  = "{DEFAULT}{}" // The start of the line with the style of all subtitles.
	longestMicroDVD                = 2047
	microDVDHeaderLines            = 3 // Only these lines can have the frame rate and the style.
)

func init() {
	d := avformat.Descriptor{Name: "microdvd", LongName: "MicroDVD subtitle format"}
	register(d.Name, d.LongName, nil, probeMicroDVD, openMicroDVD, "subfps")
	d.Extensions = []string{"sub"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: microDVD, OneStreamPerType: true, OnlyUsualCodecs: true, NoTimestamps: true, New: newMicroDVDMuxer,
	})
}

// probeMicroDVD is the Probe function for MicroDVD. Each of the first three lines must start with two numbers in braces, or with
// the style.
//
// Parameters:
//   - start: the first bytes of the file.
func probeMicroDVD(start []byte) int {
	start = bytes.TrimPrefix(start, []byte(byteOrderMark))
	for range microDVDHeaderLines {
		line, rest := cutLine(start)
		// The line break is a character too. Thus an empty text is correct.
		text := string(start[:min(len(line)+1, len(start))])
		var c byte
		if cscan.Scan(text, "{%*d}{}%c", &c) != 1 && cscan.Scan(text, "{%*d}{%*d}%c", &c) != 1 &&
			cscan.Scan(text, microDVDStyle+"%c", &c) != 1 {
			return 0
		}
		start = rest
	}
	return avformat.ProbeScoreMax
}

// openMicroDVD reads a MicroDVD file. The times are the numbers of video frames.
//
// Parameters:
//   - in: the input.
//   - options: the options of the demuxer.
func openMicroDVD(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	rate := avutil.Option(options, "subfps", avutil.Rational{Num: 2997, Den: 125}, avutil.ParseRational)
	s := addStream(in, microDVD, avutil.Rational{Num: rate.Den, Den: rate.Num})
	q := &queue{}
	number := 0
	for position, full := range lines(in.Reader, longestMicroDVD) {
		line := string(trimBreak(bytes.TrimPrefix(full, []byte(byteOrderMark))))
		if line == "" {
			continue
		}
		if number++; number <= microDVDHeaderLines {
			if fileRate, ok := microDVDRate(line); ok {
				s.SetTimeBase(64, int64(fileRate.Den), int64(fileRate.Num))
				continue
			}
			if style := len(microDVDStyle); s.Extradata == nil && len(line) > style && line[:style] == microDVDStyle {
				s.Extradata = []byte(line[style:])
				continue
			}
		}
		text, ok := cutBraces(line)
		if !ok {
			in.Warn(fmt.Sprintf("Invalid event \"%s\" at line %d", line, number))
			continue
		}
		var start, end int
		var c byte
		if text == "" || cscan.Scan(line, "{%d}{%c", &start, &c) != 2 {
			continue
		}
		duration := int64(-1)
		if cscan.Scan(line, "{%d}{%d}", &start, &end) == 2 {
			duration = int64(end) - int64(start)
		}
		q.add([]byte(text), position, int64(start), duration)
	}
	q.complete(in)
	return q, nil
}

// microDVDRate returns the frame rate if a line has it. Then the number of the frame is zero or one.
//
// Parameters:
//   - line: the line.
func microDVDRate(line string) (rate avutil.Rational, ok bool) {
	var frame int
	var fps float64
	if cscan.Scan(line, "{%d}{}%6f", &frame, &fps) != 2 && cscan.Scan(line, "{%d}{%*d}%6f", &frame, &fps) != 2 ||
		frame > 1 || fps <= 3 || fps >= 100 {
		return rate, false
	}
	return avutil.FromFloat(fps, 100000), true
}

// cutBraces returns the text after the two numbers at the start of a line. The result ok is false if there are not two braces.
//
// Parameters:
//   - line: the line.
func cutBraces(line string) (text string, ok bool) {
	parts := strings.SplitN(line, "}", 3)
	return parts[len(parts)-1], len(parts) == 3
}

// microDVDMuxer writes MicroDVD files.
type microDVDMuxer struct{ fileMuxer }

// newMicroDVDMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newMicroDVDMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	// FFmpeg also uses the frame rate, and not the duration of a frame, as the time base.
	s := out.Streams[0]
	s.SetTimeBase(64, int64(s.AverageRate.Num), int64(s.AverageRate.Den))
	return &microDVDMuxer{fileMuxer{out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *microDVDMuxer) WriteHeader() error {
	if style := m.out.Streams[0].Extradata; len(style) > 0 {
		m.out.Writer.Printf(microDVDStyle+"%s\n", style)
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *microDVDMuxer) WritePacket(p *avcodec.Packet) error {
	w := m.out.Writer
	if p.Duration < 0 {
		w.Printf("{%d}{}", p.PTS)
	} else {
		w.Printf("{%d}{%d}", p.PTS, p.PTS+p.Duration)
	}
	w.Write(p.Data)
	w.Byte('\n')
	return nil
}
