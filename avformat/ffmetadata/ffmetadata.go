// Text files with metadata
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

// Ported to Go from libavformat/ffmetadec.c and libavformat/ffmetaenc.c in FFmpeg 9.1.

// Package ffmetadata reads and writes text files with the metadata and the chapters of a media file.
package ffmetadata

import (
	"fmt"
	"io"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// These are the parts of a file.
const (
	signature     = ";FFMETADATA"
	chapterHeader = "[CHAPTER]"
	streamHeader  = "[STREAM]"
)

func init() {
	d := avformat.Descriptor{Name: "ffmetadata", LongName: "FFmpeg metadata in text"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	d.Extensions = []string{"ffmeta"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, NoTimestamps: true, NoStreams: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) { return &muxer{out}, nil },
	})
}

func probe(start []byte) int {
	if strings.HasPrefix(string(start[:min(len(start), len(signature))]), signature) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// empty is the demuxer for a file without packets.
type empty struct{}

// ReadPacket implements [avformat.Demuxer].
func (empty) ReadPacket(*avcodec.Packet) error { return io.EOF }

// open reads the metadata.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	tags := &in.Metadata
	for !in.Reader.EOF() {
		switch line := readLine(in.Reader); line {
		case streamHeader:
			tags = &in.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "ffmetadata"}, avutil.Rational{Num: 1, Den: 90000}).Metadata
		case chapterHeader:
			chapter := readChapter(in)
			if chapter == nil {
				return nil, fmt.Errorf("the end of a chapter is before its start: %w", avutil.ErrInvalidData)
			}
			tags = &chapter.Metadata
		default:
			readTag(line, tags)
		}
	}
	in.Start = 0
	if count := len(in.Chapters); count > 0 {
		last := in.Chapters[count-1]
		// As in FFmpeg, the result is a negative number if the end is not known.
		in.SetDuration(avutil.Rescale(last.End, int64(last.TimeBase.Num)*1000000, int64(last.TimeBase.Den), avutil.RoundNearest))
	}
	return empty{}, nil
}

// isComment tells if a line has no contents.
//
// Parameters:
//   - line: the line.
func isComment(line string) bool { return line == "" || strings.IndexByte(";#\x00", line[0]) >= 0 }

// readLine returns the next line that is not a comment. It is empty at the end of the file.
//
// Parameters:
//   - r: the file.
func readLine(r *avformat.Reader) string {
	for {
		line, _ := r.TextLine(true)
		if r.EOF() || !isComment(line) {
			return line
		}
	}
}

// readChapterLine is similar to readLine, but only a line feed or a zero byte ends the line, and a long line loses its end.
//
// Parameters:
//   - r: the file.
func readChapterLine(r *avformat.Reader) string {
	const longest = 255
	for {
		var line []byte
		for b := r.Byte(); b != 0 && b != '\n'; b = r.Byte() {
			if line = append(line, b); b == '\\' {
				line = append(line, r.Byte())
			}
		}
		line = line[:min(len(line), longest)]
		if r.EOF() || !isComment(string(line)) {
			return string(line)
		}
	}
}

// readChapter reads the times of a chapter. The result is nil if the end is before the start.
//
// Parameters:
//   - in: the input.
func readChapter(in *avformat.Input) *avformat.Chapter {
	const baseName = "TIMEBASE="
	line := readChapterLine(in.Reader)
	num, den := 1, 1000000000
	// As in C, a line with only the start of the name is also a time base.
	if cscan.Scan(line, baseName+"%d/%d", &num, &den) > 0 || strings.HasPrefix(baseName, line) {
		line = readChapterLine(in.Reader)
	}
	count := len(in.Chapters)
	start, end := int64(0), int64(avutil.NoTimestamp)
	if cscan.Scan(line, "START=%d", &start) > 0 {
		line = readChapterLine(in.Reader)
	} else {
		in.Warn(fmt.Sprintf("Expected chapter start timestamp, found %s.", line))
		if count > 0 && in.Chapters[count-1].End != avutil.NoTimestamp {
			start = in.Chapters[count-1].End
		}
	}
	if cscan.Scan(line, "END=%d", &end) == 0 {
		in.Warn(fmt.Sprintf("Expected chapter end timestamp, found %s.", line))
	}
	return in.AddChapter(int64(count), avutil.Rational{Num: num, Den: den}, start, end, "")
}

// readTag reads a line with a name and a value. Backslashes make the characters after them a part of the name or the value.
//
// Parameters:
//   - line: the line.
//   - tags: receives the value.
func readTag(line string, tags *avutil.Dict) {
	line, _, _ = strings.Cut(line, "\x00")
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '=':
			tags.Set(unescape(line[:i]), unescape(line[i+1:]))
			return
		case '\\':
			i++
		}
	}
}

// unescape removes the backslashes from a text.
//
// Parameters:
//   - text: the text.
func unescape(text string) string {
	plain := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' {
			if i++; i == len(text) {
				break
			}
		}
		plain = append(plain, text[i])
	}
	return string(plain)
}

// muxer writes the metadata of an output at its end. The metadata can change before.
type muxer struct{ out *avformat.Output }

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	const version = "1"
	m.out.Writer.WriteString(signature + version + "\n")
	return nil
}

// WritePacket implements [avformat.Muxer]. The file has no packets.
func (m *muxer) WritePacket(*avcodec.Packet) error { return nil }

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	m.writeTags(&m.out.Metadata)
	for _, s := range m.out.Streams {
		w.WriteString(streamHeader + "\n")
		m.writeTags(&s.Metadata)
	}
	for _, c := range m.out.Chapters {
		w.WriteString(fmt.Sprintf("%s\nTIMEBASE=%d/%d\nSTART=%d\nEND=%d\n", chapterHeader, c.TimeBase.Num, c.TimeBase.Den, c.Start, c.End))
		m.writeTags(&c.Metadata)
	}
	return nil
}

// escaper adds a backslash before the characters that have a special function.
var escaper = strings.NewReplacer("#", "\\#", ";", "\\;", "=", "\\=", "\\", "\\\\", "\n", "\\\n")

// writeTags writes a line for each tag.
//
// Parameters:
//   - tags: the tags.
func (m *muxer) writeTags(tags *avutil.Dict) {
	for name, value := range tags.All() {
		m.out.Writer.WriteString(escaper.Replace(name) + "=" + escaper.Replace(value) + "\n")
	}
}
