// The script with the list of files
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

// Ported to Go from libavformat/concatdec.c in FFmpeg 9.1.

package concat

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// spaces contains the characters between the words of a line.
const spaces = " \n\t\r"

// errUnsafe is the error for the name of a file that can be outside of the directory of the script.
var errUnsafe = errors.New("the name of the file is not safe; to permit it, use the option -safe 0")

// words reads the words of a line.
type words string

// next returns the next word. It is empty if there are no more words.
func (w *words) next() string {
	text := strings.TrimLeft(string(*w), spaces)
	end := strings.IndexAny(text, spaces)
	if end < 0 {
		end = len(text)
	}
	*w = words(strings.TrimLeft(text[end:], spaces))
	return text[:end]
}

// text returns the next text. It can have quotation marks and backslashes.
func (w *words) text() (string, error) {
	text, rest := avutil.NextToken(string(*w), spaces)
	if *w = words(rest); text == "" {
		return "", fmt.Errorf("string required: %w", avutil.ErrInvalidData)
	}
	return text, nil
}

// time returns the next word as a time in microseconds.
func (w *words) time() (int64, error) { return avutil.ParseDuration(w.next()) }

// setting returns the next word and the text after it.
func (w *words) setting() (name, value string, err error) {
	name = w.next()
	value, err = w.text()
	return name, value, err
}

// setIn adds the next word and the text after it to a dictionary.
//
// Parameters:
//   - tags: the dictionary.
func (w *words) setIn(tags *avutil.Dict) error {
	name, value, err := w.setting()
	if err == nil {
		tags.Set(name, value)
	}
	return err
}

// directive is a command in a script.
type directive struct {
	needsFile, needsStream bool // The command changes the last file or the last stream.
	unsafe                 bool // The command needs the option -safe 0.
	run                    func(d *demuxer, w *words) error
}

// errEnd stops the script without an error.
var errEnd = errors.New("end of the script")

// directives lists the commands.
var directives = map[string]directive{
	"ffconcat": {run: func(_ *demuxer, w *words) error {
		if name, version := w.next(), w.next(); name != "version" || version != "1.0" {
			return fmt.Errorf("invalid version: %w", avutil.ErrInvalidData)
		}
		return nil
	}},
	"file": {run: (*demuxer).addFile},
	"duration": {needsFile: true, run: func(d *demuxer, w *words) (err error) {
		d.last().given, err = w.time()
		return err
	}},
	"inpoint": {needsFile: true, run: func(d *demuxer, w *words) (err error) {
		d.last().in, err = w.time()
		return err
	}},
	"outpoint": {needsFile: true, run: func(d *demuxer, w *words) (err error) {
		d.last().out, err = w.time()
		return err
	}},
	"file_packet_meta": {needsFile: true, run: func(d *demuxer, w *words) error { return w.setIn(&d.last().metadata) }},
	"file_packet_metadata": {needsFile: true, run: func(d *demuxer, w *words) error {
		text, err := w.text()
		if err != nil {
			return err
		}
		name, value := avutil.NextToken(text, "=")
		if value, _ = avutil.NextToken(strings.TrimPrefix(value, "="), ""); name == "" || value == "" {
			return fmt.Errorf("failed to parse metadata string: %w", avutil.ErrInvalidData)
		}
		d.last().metadata.Set(name, value)
		d.outer.Warn("'file_packet_metadata key=value:key=value' is deprecated, use multiple 'file_packet_meta key value' instead")
		return nil
	}},
	"option": {needsFile: true, unsafe: true, run: func(d *demuxer, w *words) error {
		name, value, err := w.setting()
		if err == nil {
			d.last().options[name] = value
		}
		return err
	}},
	"stream": {run: func(d *demuxer, _ *words) error {
		d.outer.AddStream(avcodec.Parameters{}, avutil.Rational{Num: 1, Den: 90000})
		return nil
	}},
	"exact_stream_id":  {needsStream: true, run: func(d *demuxer, w *words) error { d.lastStream().Code = int(int32(integer(w.next()))); return nil }},
	"stream_meta":      {needsStream: true, run: func(d *demuxer, w *words) error { return w.setIn(&d.lastStream().Metadata) }},
	"stream_codec":     {needsStream: true, run: (*demuxer).setCodec},
	"stream_extradata": {needsStream: true, run: func(d *demuxer, w *words) error { d.lastStream().Extradata = fromHex(w.next()); return nil }},
	"chapter": {run: func(d *demuxer, w *words) error {
		code := integer(w.next())
		start, startErr := w.time()
		end, endErr := w.time()
		if err := errors.Join(startErr, endErr); err != nil {
			return err
		}
		if d.outer.AddChapter(code, avutil.Microseconds, start, end, "") == nil {
			d.outer.Warn(fmt.Sprintf("Chapter end time %d before start %d", end, start))
			return errEnd // As in FFmpeg, the program ignores the subsequent lines.
		}
		return nil
	}},
}

// integer reads a number that can be decimal, hexadecimal or octal, as the C function strtol. The result is zero if the word is
// not a number.
//
// Parameters:
//   - word: the word.
func integer(word string) int64 {
	digits := strings.TrimLeft(word, "+-")
	base := int64(10)
	if len(digits) > 1 && digits[0] == '0' {
		base = 8
		if digits[1]|0x20 == 'x' {
			base = 16
		}
	}
	value, _ := cscan.Integer(word, base)
	return value
}

// fromHex returns the bytes of a hexadecimal text. It ignores all text after an incorrect character.
//
// Parameters:
//   - text: the text.
func fromHex(text string) []byte {
	const digits = "0123456789abcdefABCDEF"
	size := len(text) - len(strings.TrimLeft(text, digits))
	data, _ := hex.DecodeString(text[:size&^1])
	return data
}

// last returns the last file of the script.
func (d *demuxer) last() *file { return d.files[len(d.files)-1] }

// lastStream returns the last stream of the script.
func (d *demuxer) lastStream() *avformat.Stream { return d.outer.Streams[len(d.outer.Streams)-1] }

// setCodec sets the codec of the last stream.
//
// Parameters:
//   - w: the name of the codec.
func (d *demuxer) setCodec(w *words) error {
	name := w.next()
	info := avcodec.ID(name).Info()
	if name == string(avcodec.None) || string(info.ID) != name {
		return fmt.Errorf("codec %q not found", name)
	}
	s := d.lastStream()
	s.Type, s.ID = info.Type, info.ID
	return nil
}

// isSafe tells if the name of a file has only usual characters and stays in the directory of the script.
//
// Parameters:
//   - name: the name.
func isSafe(name string) bool {
	isUsual := func(c rune) bool {
		return c|0x20 >= 'a' && c|0x20 <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
	}
	start := true // The next character is the first one of a part of the path.
	for _, c := range name {
		if !isUsual(c) && (start || c != '/' && c != '.') {
			return false
		}
		start = c == '/'
	}
	return true
}

// addFile adds a file to the list.
//
// Parameters:
//   - w: the name of the file.
func (d *demuxer) addFile(w *words) error {
	name, err := w.text()
	if err != nil {
		return err
	}
	if d.safe && !isSafe(name) {
		return fmt.Errorf("%q: %w", name, errUnsafe)
	}
	f := &file{
		address: name, start: avutil.NoTimestamp, duration: avutil.NoTimestamp, given: avutil.NoTimestamp, nextTime: avutil.NoTimestamp,
		in: avutil.NoTimestamp, out: avutil.NoTimestamp, options: map[string]string{},
	}
	if p, err := avformat.ProtocolOf(name); err != nil || !strings.HasPrefix(name, p.Name+":") && !strings.HasPrefix(name, p.Name+",") {
		f.address = avformat.ResolveAddress(d.outer.Address, name)
	}
	d.files = append(d.files, f)
	return nil
}

// readScript reads the lines of the script.
func (d *demuxer) readScript() error {
	for number := 1; ; number++ {
		line, err := d.outer.Reader.TextLine(false)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		w := words(line)
		name := w.next()
		if name == "" || name[0] == '#' {
			continue
		}
		command, known := directives[name]
		problem := ""
		switch {
		case !known:
			problem = "unknown keyword"
		case command.unsafe && d.safe:
			problem = "this keyword needs the option -safe 0:"
		case command.needsFile && len(d.files) == 0:
			problem = "no file before"
		case command.needsStream && len(d.outer.Streams) == 0:
			problem = "no stream before"
		}
		if problem != "" {
			return fmt.Errorf("line %d: %s %q: %w", number, problem, name, avutil.ErrInvalidData)
		}
		if err := command.run(d, &w); err == errEnd {
			return nil
		} else if err != nil {
			return fmt.Errorf("line %d: %s: %w", number, name, err)
		}
	}
	if len(d.files) == 0 {
		return avutil.ErrInvalidData
	}
	if f := d.last(); f.in != avutil.NoTimestamp && f.out != avutil.NoTimestamp && (f.in > f.out || f.out-f.in < 0) {
		return fmt.Errorf("the end of %q is before its start: %w", f.address, avutil.ErrInvalidData)
	}
	return nil
}

// addChapters opens all files and adds a chapter for each of them.
func (d *demuxer) addChapters() error {
	code := int64(0)
	for _, c := range d.outer.Chapters {
		code = max(code, avutil.AddSaturated(c.Code, 1))
	}
	for i, f := range d.files {
		if err := d.probe(i); err != nil {
			return err
		}
		end := int64(avutil.NoTimestamp)
		if f.duration != avutil.NoTimestamp {
			if end = avutil.AddSaturated(f.start, f.duration); end == math.MaxInt64 || end < f.start {
				return fmt.Errorf("%q is too long: %w", f.address, avutil.ErrInvalidData)
			}
		}
		if code == math.MaxInt64 {
			return fmt.Errorf("the number of a chapter is too large: %w", avutil.ErrInvalidData)
		}
		f.given = f.duration
		title, found := d.inner.Metadata.Get("title")
		if !found {
			title = path.Base(f.address)
		}
		chapter := d.outer.AddChapter(code, avutil.Microseconds, f.start, end, title)
		code++
		for name, value := range d.inner.Metadata.All() {
			if _, exists := chapter.Metadata.Get(name); !exists {
				chapter.Metadata.Set(name, value)
			}
		}
		if end == avutil.NoTimestamp {
			d.outer.Warn(fmt.Sprintf("Duration of '%s' unknown, no chapters for the files after it", f.address))
			break
		}
	}
	slices.SortStableFunc(d.outer.Chapters, func(a, b *avformat.Chapter) int {
		return avutil.CompareTimes(a.Start, a.TimeBase, b.Start, b.TimeBase)
	})
	return nil
}
