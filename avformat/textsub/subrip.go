// SubRip files
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (c) 2012 Nicolas George <nicolas.george@normalesup.org>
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

// Ported to Go from libavformat/srtdec.c and libavformat/srtenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	d := avformat.Descriptor{Name: "srt", LongName: "SubRip subtitle"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probeSubRip, Open: openSubRip})
	d.Extensions = []string{"srt"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: avcodec.SubRip, OneStreamPerType: true, VariableRate: true, EqualTimes: true, New: newSubRipMuxer,
	})
}

const (
	longestProbeLine = 63
	longestLine      = 4095
)

// probeSubRip is the Probe function for SubRip. The first line must start with a number, and the second line must have the
// times.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSubRip(start []byte) int {
	r := newProbeReader(start)
	r.skipLineBreaks()
	line, ok := r.line(nil, longestProbeLine)
	if number, _, found := cscan.Cut(string(line)); !ok || !found || number < 0 {
		return 0
	}
	line, ok = r.line(line, longestProbeLine)
	text := string(line)
	var last int
	if digits := strings.TrimPrefix(text, "-"); ok && digits != "" && digits[0] >= '0' && digits[0] <= '9' && strings.Contains(text, " --> ") &&
		cscan.Scan(text, "%*d:%*d:%*d%*1[,.]%*d --> %*d:%*d:%*d%*1[,.]%d", &last) == 1 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// subRipEvent is the line with the times of a subtitle.
type subRipEvent struct {
	start, duration int64
	file            int64  // The position in the file.
	position        []byte // The contents of [avcodec.SideSubtitlePosition], or nil.
}

// parseSubRipTimes reads the line with the times of a subtitle. The result ok is false for all other lines.
//
// Parameters:
//   - line: the line.
//   - file: its position in the file.
func parseSubRipTimes(line []byte, file int64) (e subRipEvent, ok bool) {
	if !bytes.Contains(line, []byte("-->")) { // This is faster than Scan.
		return e, false
	}
	var from, to [4]int
	left, right, top, bottom := -1, -1, -1, -1
	count := cscan.Scan(string(line), "%d:%d:%d%*1[,.]%d --> %d:%d:%d%*1[,.]%d%*[ ]X1:%d X2:%d Y1:%d Y2:%d",
		&from[0], &from[1], &from[2], &from[3], &to[0], &to[1], &to[2], &to[3], &left, &right, &top, &bottom)
	if count < len(from)+len(to) {
		return e, false
	}
	e.file, e.start = file, clockTime(from, 1000)
	e.duration = int64(int32(clockTime(to, 1000) - e.start))
	if left != -1 {
		for _, corner := range []int{left, top, right, bottom} {
			e.position = binary.LittleEndian.AppendUint32(e.position, uint32(corner))
		}
	}
	return e, true
}

// clockTime converts hours, minutes, seconds and a fraction to a number.
//
// Parameters:
//   - clock: the parts of the time.
//   - rate: the number of units in one second. The fraction has this unit.
func clockTime(clock [4]int, rate int64) int64 {
	return (int64(clock[0])*3600+int64(clock[1])*60+int64(clock[2]))*rate + int64(clock[3])
}

// openSubRip reads a SubRip file.
//
// Many files have empty lines in the text, or have no empty line between two subtitles. Thus the function uses only the lines
// with times to find a subtitle. If the line before such a line is a number, it is the number of the subtitle.
//
// Parameters:
//   - in: the input.
func openSubRip(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	addStream(in, avcodec.SubRip, milliseconds)
	q := &queue{}
	r := newTextReader(in.Reader)
	var line, text, number []byte // The variable number has a line that is a part of the text, or the number of the next subtitle.
	var event subRipEvent
	started := false
	// finish adds the subtitle that is complete.
	finish := func(useNumber bool) {
		if useNumber && len(number) > 0 {
			text = append(append(text, number...), '\n')
		}
		number = number[:0]
		if text = bytes.TrimRight(text, "\n"); len(text) > 0 {
			s := q.add(text, event.file, event.start, event.duration)
			if event.position != nil {
				s.SideData.Set(avcodec.SideSubtitlePosition, event.position)
			}
		}
		text = text[:0]
	}
	for !r.atEnd() {
		position := r.position()
		var ok bool
		if line, ok = r.line(line, longestLine); !ok {
			break
		}
		if len(line) == 0 {
			continue
		}
		if next, isTime := parseSubRipTimes(line, position); isTime {
			if started {
				value, rest, found := cscan.Cut(string(number))
				isNumber := found && value >= 0 && rest == ""
				finish(len(text) == 0 && !isNumber)
			}
			started, event = true, next
			continue
		}
		if !started {
			continue
		}
		if len(number) > 0 {
			text = append(append(text, number...), '\n')
			number = number[:0]
		}
		if value, _, found := cscan.Cut(string(line)); found && value >= 0 {
			number = append(number, line...)
		} else {
			text = append(append(text, line...), '\n')
		}
	}
	if started {
		finish(true) // A number at the end is usually a part of the text, such as a year.
	}
	q.complete(in)
	return q, nil
}

// subRipMuxer writes SubRip files.
type subRipMuxer struct {
	fileMuxer
	number int // The number of the next subtitle.
}

// newSubRipMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newSubRipMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	if s.ID != avcodec.Text && s.ID != avcodec.SubRip {
		return nil, fmt.Errorf("subtitles codec %s in a SubRip file: %w", s.ID, avutil.ErrUnsupported)
	}
	s.TimeBase = milliseconds
	return &subRipMuxer{fileMuxer{out}, 1}, nil
}

// WritePacket implements [avformat.Muxer].
func (m *subRipMuxer) WritePacket(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp || p.Duration < 0 {
		m.out.Warn(fmt.Sprintf("Insufficient timestamps in event number %d.", m.number))
		return nil
	}
	w := m.out.Writer
	w.Printf("%d\n%s --> %s", m.number, subRipTime(p.PTS), subRipTime(p.PTS+p.Duration))
	if position := p.SideData.Get(avcodec.SideSubtitlePosition); position != nil {
		corners := [4]int32{-1, -1, -1, -1}
		if len(position) == 16 {
			for i := range corners {
				corners[i] = int32(binary.LittleEndian.Uint32(position[4*i:]))
			}
		}
		w.Printf("  X1:%03d X2:%03d Y1:%03d Y2:%03d", corners[0], corners[2], corners[1], corners[3])
	}
	w.Byte('\n')
	w.Write(p.Data)
	w.WriteString("\n\n")
	m.number++
	return nil
}

// subRipTime returns a time as text, such as "01:02:03,456".
//
// Parameters:
//   - time: the time in milliseconds.
func subRipTime(time int64) string {
	// As in FFmpeg, the parts have 32 bits.
	return fmt.Sprintf("%02d:%02d:%02d,%03d", int32(time/3600000), int32(time/60000)%60, int32(time/1000)%60, time%1000)
}

// fileMuxer is the part that is the same for all muxers. It writes no header and no trailer.
type fileMuxer struct{ out *avformat.Output }

// WriteHeader implements [avformat.Muxer].
func (fileMuxer) WriteHeader() error { return nil }

// WriteTrailer implements [avformat.Muxer].
func (fileMuxer) WriteTrailer() error { return nil }
