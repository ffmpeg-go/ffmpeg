// JACOsub files
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavformat/jacosubdec.c and libavformat/jacosubenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	jacoSub              avcodec.ID = "jacosub"
	longestJACOsub                  = 511
	largestJACOsubHeader            = 4096
	jacoSubSpaces                   = " \t\n\v\f\r"
	usualJACOsubRate                = 30
)

func init() {
	d := avformat.Descriptor{Name: "jacosub", LongName: "JACOsub subtitle format"}
	register(d.Name, d.LongName, nil, probeJACOsub, openJACOsub)
	d.Extensions = []string{"jss", "js"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: jacoSub, OneStreamPerType: true, OnlyUsualCodecs: true, EqualTimes: true, New: newJACOsubMuxer,
	})
}

// isJACOsubEvent tells if a line starts with times.
//
// Parameters:
//   - line: the line without spaces at its start.
func isJACOsubEvent(line string) bool {
	var c byte
	var start, end int
	return cscan.Scan(line, "%*u:%*u:%*u.%*u %*u:%*u:%*u.%*u %c", &c) == 1 ||
		cscan.Scan(line, "@%u @%u %c", &start, &end, &c) == 3 && int32(start) < int32(end)
}

// probeJACOsub is the Probe function for JACOsub. The first line that is not a command must have times.
//
// Parameters:
//   - start: the first bytes of the file.
func probeJACOsub(start []byte) int {
	for start = bytes.TrimPrefix(start, []byte(byteOrderMark)); len(start) > 0; {
		start = bytes.TrimLeft(start, jacoSubSpaces)
		line, rest := cutLine(start)
		if len(line) == 0 || line[0] != '#' {
			// The text can be in the next lines, thus the function uses more than one line.
			if isJACOsubEvent(string(start[:min(len(start), longestLine)])) {
				return avformat.ProbeScoreExtension + 1
			}
			return 0
		}
		start = rest
	}
	return 0
}

// jacoSubReader reads the commands and the times of a JACOsub file.
type jacoSubReader struct {
	rate     uint32 // The number of units of time in one second.
	shift    int64  // In units of time.
	hasShift bool   // Only the first command with a shift has an effect.
	header   []byte // The commands that have an effect on the full file.
}

// openJACOsub reads a JACOsub file. The packets contain full lines with the times. A line that ends with a backslash continues
// in the next line.
//
// Parameters:
//   - in: the input.
func openJACOsub(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, jacoSub, centiseconds)
	q := &queue{}
	r := jacoSubReader{rate: usualJACOsubRate}
	var line []byte
	for continues := false; !in.Reader.EOF(); {
		position := in.Reader.Tell()
		line = readLine(in.Reader, line, longestJACOsub)
		text := strings.TrimLeft(string(line), jacoSubSpaces)
		if continues || isJACOsubEvent(text) {
			if continues {
				q.extend(line).Position = position
			} else {
				q.add(line, position, 0, 0)
			}
			continues = bytes.HasSuffix(line, []byte("\\\n"))
			continue
		}
		if command, ok := strings.CutPrefix(text, "#"); ok {
			r.command(command)
		}
	}
	if len(r.header) >= largestJACOsubHeader {
		return nil, fmt.Errorf("jacosub: the header is too large: %w", avutil.ErrInvalidData)
	}
	s.Extradata = r.header
	// The commands can be after a subtitle, thus the times are known only now.
	for i := range q.subtitles {
		p := &q.subtitles[i]
		p.PTS, p.Duration = r.times(string(p.Data))
	}
	q.complete(in)
	return q, nil
}

// command reads a command. The function ignores the commands that have no effect on the times.
//
// Parameters:
//   - text: the command without the character "#". The name of the command can have only its first letter.
func (r *jacoSubReader) command(text string) {
	name := ""
	switch {
	case text == "":
		return
	case text[0]|0x20 == 's':
		name = "SHIFT"
	case text[0]|0x20 == 't':
		name = "TIMERES"
	default:
		return
	}
	size := 1
	if hasPrefixFold([]byte(text), name) {
		size = len(name)
	}
	value := strings.TrimLeft(text[size:], jacoSubSpaces)
	if name == "SHIFT" {
		if !r.hasShift {
			r.shift, r.hasShift = jacoSubShift(value, r.rate), true
		}
	} else {
		rate, _, _ := cscan.Cut(value)
		if rate <= 0 || rate > math.MaxUint32 {
			r.rate = usualJACOsubRate
			return
		}
		r.rate = uint32(rate)
	}
	r.header = fmt.Appendf(r.header, "#%c %s", name[0], value)
}

// jacoSubShift reads the time in a command. It has the form "hours:minutes:seconds.units", without the first parts if they are
// zero. As in FFmpeg, a time with only one part is zero.
//
// Parameters:
//   - text: the time.
//   - rate: the number of units in one second.
//
// The result is zero if the time is not correct.
func jacoSubShift(text string, rate uint32) int64 {
	var parts [4]int
	count := cscan.Scan(text, "%d%*1[.:]%d%*1[.:]%d%*1[.:]%d", &parts[0], &parts[1], &parts[2], &parts[3])
	if parts[0] == math.MinInt32 {
		return 0
	}
	sign := int64(1)
	if parts[0] < 0 || strings.HasPrefix(text, "-") {
		sign, parts[0] = -1, max(parts[0], -parts[0])
	}
	switch count {
	case 1:
		return 0
	case 2:
		parts = [4]int{0, 0, parts[0], parts[1]}
	case 3:
		parts = [4]int{0, parts[0], parts[1], parts[2]}
	}
	seconds, units := int64(parts[0])*3600+int64(parts[1])*60+int64(parts[2]), int64(parts[3])
	if max(seconds, -seconds) > (math.MaxInt64-max(units, -units))/int64(rate) {
		return 0
	}
	shift := sign * (seconds*int64(rate) + units)
	if int64(int32(shift)) != shift {
		return 0
	}
	return shift
}

// times reads the times at the start of a line.
//
// Parameters:
//   - line: the line.
func (r *jacoSubReader) times(line string) (start, duration int64) {
	var from, to [4]int
	var first, last int32
	if cscan.Scan(line, "%u:%u:%u.%u %u:%u:%u.%u", &from[0], &from[1], &from[2], &from[3], &to[0], &to[1], &to[2], &to[3]) == 8 {
		first, last = int32(clockTime(from, int64(r.rate))), int32(clockTime(to, int64(r.rate)))
	} else if cscan.Scan(line, "@%u @%u", &from[0], &to[0]) == 2 {
		first, last = int32(from[0]), int32(to[0])
	} else {
		return 0, 0
	}
	start = (int64(first) + r.shift) * 100 / int64(r.rate)
	return start, (int64(last)+r.shift)*100/int64(r.rate) - start
}

// jacoSubMuxer writes JACOsub files. The packets contain the full lines.
type jacoSubMuxer struct{ avformat.RawMuxer }

// newJACOsubMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newJACOsubMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &jacoSubMuxer{avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *jacoSubMuxer) WriteHeader() error {
	m.Out.Writer.Write(m.Out.Streams[0].Extradata)
	return nil
}
