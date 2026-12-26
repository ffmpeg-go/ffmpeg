// LRC files with the lyrics of songs
// Copyright (c) 2014 StarBrilliant <m13253@hotmail.com>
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

// Ported to Go from libavformat/lrcdec.c, libavformat/lrcenc.c and libavformat/lrc.c in FFmpeg 9.1.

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

// lyricsNames connects the metadata tags of LRC with their general names.
var lyricsNames = []avutil.TagName{
	{Native: "ti", Generic: "title"}, {Native: "al", Generic: "album"}, {Native: "ar", Generic: "artist"},
	{Native: "au", Generic: "author"}, {Native: "by", Generic: "creator"}, {Native: "re", Generic: "encoder"},
	{Native: lyricsVersion, Generic: "encoder_version"},
}

const (
	lyricsVersion     = "ve"
	lyricsTick        = 1_000_000         // The number of units of time in one second.
	largestLyricsTime = math.MaxInt64 / 4 // A larger time becomes this time.
)

func init() {
	d := avformat.Descriptor{Name: "lrc", LongName: "LRC lyrics"}
	register(d.Name, d.LongName, nil, probeLyrics, openLyrics)
	d.Extensions, d.Options = []string{"lrc"}, []string{"precision"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: avcodec.SubRip, OneStreamPerType: true, GlobalHeader: true, VariableRate: true,
		NegativeTimes: true, EqualTimes: true, New: newLyricsMuxer,
	})
}

// probeLyrics is the Probe function for LRC. The score is low, because many formats start with a bracket.
//
// Parameters:
//   - start: the first bytes of the file.
func probeLyrics(start []byte) int {
	const scoreTime, scoreTag, scoreBracket = 50, 40, 5
	start = bytes.TrimLeft(bytes.TrimPrefix(start, []byte(byteOrderMark)), "\r\n")
	if len(start) == 0 || start[0] != '[' {
		return 0
	}
	text := string(start[1:min(len(start), longestLine)])
	if strings.HasPrefix(text, "offset:") {
		return scoreTag
	}
	var minutes, seconds, fraction int64
	if cscan.Scan(text, "%d:%u.%u]", &minutes, &seconds, &fraction) == 3 {
		return scoreTime
	}
	for _, name := range lyricsNames {
		if strings.HasPrefix(text, name.Native+":") {
			return scoreTag
		}
	}
	return scoreBracket
}

// openLyrics reads an LRC file. A line has a metadata tag, or it has a text with one or more times at its start.
//
// Parameters:
//   - in: the input.
func openLyrics(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	addStream(in, avcodec.Text, avutil.Rational{Num: 1, Den: lyricsTick})
	q := &queue{}
	offset := int64(0)
	var line []byte
	for !in.Reader.EOF() {
		position := in.Reader.Tell()
		line = readLyricsLine(in.Reader, line)
		text := string(cText(line))
		if isLyricsTag(text) {
			if key, value, ok := lyricsTag(text); ok {
				if key != "offset" || cscan.Scan(value, "%d", &offset) != 1 {
					in.Metadata.Set(key, value)
				}
				offset = limitLyricsTime(offset)
			}
			continue
		}
		words := line[lyricsTimesSize(text):]
		for {
			start, size := cutLyricsTime(text)
			if size == 0 {
				break
			}
			q.add(words, position, limitLyricsTime(start)-offset, -1)
			text = text[size:]
		}
	}
	q.complete(in)
	in.Metadata.ToGeneric(lyricsNames)
	return q, nil
}

// limitLyricsTime makes a time smaller if it is too large.
//
// Parameters:
//   - time: the time.
func limitLyricsTime(time int64) int64 {
	return min(max(time, math.MinInt64/4), largestLyricsTime)
}

// readLyricsLine reads a line. It omits the carriage returns. As in FFmpeg, the last line gets a zero byte if it has no line break.
//
// Parameters:
//   - in: the file.
//   - line: the memory for the line.
func readLyricsLine(in *avformat.Reader, line []byte) []byte {
	line = line[:0]
	for !in.EOF() {
		c := in.Byte()
		if c != '\r' {
			line = append(line, c)
		}
		if c == '\n' {
			break
		}
	}
	return line
}

// isLyricsTag tells if a line has a metadata tag, such as "[ti:My song]".
//
// Parameters:
//   - line: the line.
func isLyricsTag(line string) bool {
	line = strings.TrimLeft(line, " \t")
	return len(line) > 1 && line[0] == '[' && line[1] >= 'a' && line[1] <= 'z'
}

// lyricsTag reads a metadata tag. The result ok is false if the tag is not complete.
//
// Parameters:
//   - line: the line.
func lyricsTag(line string) (key, value string, ok bool) {
	colon, bracket := strings.IndexByte(line, ':'), strings.IndexByte(line, ']')
	if colon < 0 || bracket < 0 {
		return "", "", false
	}
	if value = line[colon+1:]; bracket > colon {
		value = line[colon+1 : bracket]
	}
	return line[1:max(min(colon, bracket), 1)], value, true
}

// lyricsTimesSize returns the size of all times at the start of a line, and of the spaces after them.
//
// Parameters:
//   - line: the line.
func lyricsTimesSize(line string) int {
	open := 0 // The number of brackets that do not have an end yet.
	for i := range len(line) {
		switch c := line[i]; {
		case c == ' ' || c == '\t':
		case c == '[':
			open++
		case open == 0:
			return i
		case c == ']':
			open--
		case c != ':' && c != '.' && c != '-' && (c < '0' || c > '9'):
			return i
		}
	}
	return len(line)
}

// cutLyricsTime reads the time at the start of a line, such as "[01:02.34]".
//
// Parameters:
//   - line: the line.
//
// The second result is the size of the time, or zero if there is no time.
func cutLyricsTime(line string) (time int64, size int) {
	const longestSeconds = 60
	var start string
	var minutes int
	var seconds float64
	if cscan.Scan(line, "%2[[-]%u:%f]", &start, &minutes, &seconds) != 3 || start[0] != '[' || !(seconds >= 0 && seconds <= longestSeconds) {
		return 0, 0
	}
	// As in FFmpeg, the minutes have 32 bits.
	time = int64(math.RoundToEven(float64((float64(uint32(minutes)*60) + seconds) * lyricsTick)))
	if strings.HasSuffix(start, "-") {
		time = -time
	}
	if bracket := strings.IndexByte(line, ']'); bracket >= 0 {
		return time, bracket + 1
	}
	return time, len(line)
}

// lyricsMuxer writes LRC files.
type lyricsMuxer struct {
	fileMuxer
	digits int // The number of digits after the seconds.
}

// newLyricsMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
//   - options: the options of the muxer.
func newLyricsMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	if s.ID != avcodec.Text && s.ID != avcodec.SubRip {
		return nil, fmt.Errorf("subtitles codec %s in an LRC file: %w", s.ID, avutil.ErrUnsupported)
	}
	s.TimeBase = avutil.Rational{Num: 1, Den: lyricsTick}
	return &lyricsMuxer{fileMuxer{out}, options.Int("precision", 2, 1, 6)}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *lyricsMuxer) WriteHeader() error {
	metadata := &m.out.Metadata
	m.out.NormalizeCreationTime()
	metadata.ToNative(lyricsNames)
	if m.out.BitExact {
		metadata.Delete(lyricsVersion)
	} else {
		metadata.Set(lyricsVersion, strings.TrimPrefix(avformat.EncoderName, "Lavf"))
	}
	lineBreaks := strings.NewReplacer("\n", " ", "\r", " ")
	for key, value := range metadata.All() {
		if value != "" {
			m.out.Writer.Printf("[%s:%s]\n", key, lineBreaks.Replace(value))
		}
	}
	m.out.Writer.Byte('\n')
	return nil
}

// WritePacket implements [avformat.Muxer]. Each line of the text gets the time of the packet.
func (m *lyricsMuxer) WritePacket(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp {
		return nil
	}
	sign, time := "", uint64(p.PTS)
	if p.PTS < 0 {
		sign, time = "-", -time
	}
	unit := int64(math.Pow10(m.digits))
	fraction := avutil.Rescale(int64(time%lyricsTick), unit, lyricsTick, avutil.RoundNearest)
	stamp := fmt.Sprintf("[%s%02d:%02d.%0*d]", sign, time/(60*lyricsTick), time/lyricsTick%60, m.digits, fraction)
	for line := range bytes.SplitSeq(bytes.Trim(p.Data, "\r\n"), []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > 0 && line[0] == '[' {
			m.out.Warn("Subtitle starts with '[', may cause problems with LRC format.")
		}
		m.out.Writer.WriteString(stamp)
		m.out.Writer.Write(line)
		m.out.Writer.Byte('\n')
	}
	return nil
}
