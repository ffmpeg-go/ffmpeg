// The list of the segments
// Copyright (c) 2011, Luca Barbato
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

// Ported to Go from libavformat/segment.c in FFmpeg 9.1.

package segment

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// listKind is the format of the list.
type listKind int

// These are the values of [listKind].
const (
	fromExtension listKind = iota - 1 // The extension of the file selects the format.
	flat                              // One name on each line.
	csv
	m3u8
	oldCSV
	ffconcat
)

// listFlags changes the list.
type listFlags int

// These are the values of [listFlags].
const (
	allowCache listFlags = 1 << iota
	live                 // This has no effect, as in FFmpeg.
)

// listOptions has the options of the list.
type listOptions struct {
	path   string // The address of the list, or empty.
	kind   listKind
	flags  listFlags
	most   int    // The largest number of entries, or zero.
	prefix string // The text before each name.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (l *listOptions) read(o *avutil.Options) {
	l.path, l.prefix = o.String("segment_list", ""), o.String("segment_list_entry_prefix", "")
	l.flags = avutil.Flags(o, "segment_list_flags", allowCache, map[string]listFlags{"cache": allowCache, "live": live})
	l.most = o.Int("segment_list_size", 0, 0, math.MaxInt32)
	l.kind = avutil.Choice(o, "segment_list_type", fromExtension, map[string]listKind{
		"flat": flat, "csv": csv, "ext": oldCSV, "ffconcat": ffconcat, "m3u8": m3u8, "hls": m3u8,
	})
}

// selectKind selects the format from the extension of the list, if the user did not select one.
func (l *listOptions) selectKind() {
	if l.kind != fromExtension {
		return
	}
	l.kind = flat
	for kind, extensions := range map[listKind][]string{
		csv: {"csv"}, oldCSV: {"ext"}, m3u8: {"m3u8"}, ffconcat: {"ffcat", "ffconcat"},
	} {
		if avformat.HasExtension(l.path, extensions...) {
			l.kind = kind
		}
	}
}

// entry is a segment in the list.
type entry struct {
	index      int
	name       string
	start, end float64 // In seconds.
	time       int64   // The start in microseconds.
}

// list writes the list of the segments. If the list has a limited size or is a playlist, the program writes it again after each
// segment. If not, the file stays open and grows.
type list struct {
	listOptions
	site    publish.Site
	growing *avformat.Writer // The file that stays open, or nil.
	entries []entry
	count   int // The number of segments that were in the list.
}

// start prepares the list.
//
// Parameters:
//   - out: the output.
//   - options: the options.
func (l *list) start(out *avformat.Output, options listOptions) error {
	l.listOptions = options
	if l.path == "" {
		return nil
	}
	l.site.Start(out)
	if l.selectKind(); l.kind == oldCSV {
		out.Warn("'ext' list type option is deprecated in favor of 'csv'")
	}
	if l.most > 0 || l.kind == m3u8 {
		return nil
	}
	file, err := l.site.Create(l.path)
	if err != nil {
		return fmt.Errorf("failed to open segment list '%s': %w", l.path, err)
	}
	l.growing = avformat.NewWriter(file)
	l.growing.WriteString(l.header())
	return nil
}

// add adds a segment.
//
// Parameters:
//   - e: the segment.
//   - last: this is the last segment.
func (l *list) add(e entry, last bool) error {
	if l.path == "" {
		return nil
	}
	if l.growing != nil {
		l.growing.WriteString(l.describe(&e))
		return l.growing.Flush()
	}
	if l.entries = append(l.entries, e); l.most > 0 && l.count >= l.most {
		l.entries = l.entries[1:]
	}
	l.count++
	var text strings.Builder
	text.WriteString(l.header())
	for i := range l.entries {
		text.WriteString(l.describe(&l.entries[i]))
	}
	if last && l.kind == m3u8 {
		text.WriteString("#EXT-X-ENDLIST\n")
	}
	return l.site.Write(l.path, true, []byte(text.String()))
}

// close closes the file if it is open.
func (l *list) close() error {
	var err error
	if l.growing != nil {
		err = l.growing.Close()
	}
	return errors.Join(err, l.site.Close())
}

// header returns the first lines of the list.
func (l *list) header() string {
	switch l.kind {
	case ffconcat:
		return "ffconcat version 1.0\n"
	case m3u8:
		longest, cache := 0.0, "NO"
		for _, e := range l.entries {
			longest = max(longest, e.end-e.start)
		}
		if l.flags&allowCache != 0 {
			cache = "YES"
		}
		return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-ALLOW-CACHE:%s\n#EXT-X-TARGETDURATION:%d\n",
			l.entries[0].index, cache, int64(math.Ceil(longest)))
	}
	return ""
}

// escaper puts a backslash before the characters that have a function in a script.
var escaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`, " ", `\ `, "\n", "\\\n", "\t", "\\\t", "\r", "\\\r")

// describe returns the lines for a segment.
//
// Parameters:
//   - e: the segment.
func (l *list) describe(e *entry) string {
	switch l.kind {
	case csv, oldCSV:
		name := e.name
		if strings.ContainsAny(name, "\",\n\r") {
			name = `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		}
		return fmt.Sprintf("%s,%f,%f\n", name, e.start, e.end)
	case m3u8:
		return fmt.Sprintf("#EXTINF:%f,\n%s\n", e.end-e.start, e.name)
	case ffconcat:
		return "file " + escaper.Replace(e.name) + "\n"
	}
	return e.name + "\n"
}
