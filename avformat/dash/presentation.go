// Dynamic Adaptive Streaming over HTTP demux
// Copyright (c) 2017 samsamsam@o2.pl based on HLS demux
// Copyright (c) 2017 Steven Liu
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

// Ported to Go from libavformat/dashdec.c in FFmpeg 9.1.

package dash

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

// presentation is the contents of a manifest. All durations are in microseconds.
type presentation struct {
	live      bool
	available time.Time // The time at which the server started the period of a live stream.
	delay     int64     // The distance to the live position that the server recommends.
	depth     int64     // The server keeps the segments of a live stream for this duration. It is zero if it keeps all.
	update    int64     // The time between two versions of the manifest, or zero.
	total     int64     // The duration of the full presentation, or zero.
	length    int64     // The duration of the period, or zero.
	tags      [][2]string
	tracks    []*track // The videos, then the audio tracks, then the subtitles.
}

// kinds has the types of tracks in the order of the streams.
var kinds = []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle}

// reader reads the elements of a manifest.
type reader struct {
	*presentation
	now  time.Time
	warn func(format string, values ...any)
}

// parse reads a manifest. If it has more than one period, the result contains the longest one.
//
// Parameters:
//   - text: the manifest.
//   - address: the address of the manifest.
//   - now: the present time.
//   - warn: gets messages about errors that do not stop the operation. Its parameters are those of [fmt.Sprintf].
func parse(text []byte, address string, now time.Time, warn func(format string, values ...any)) (*presentation, error) {
	document, err := xmltree.Parse(text)
	if document == nil {
		return nil, fmt.Errorf("the manifest %s: %w: %w", address, err, avutil.ErrInvalidData)
	}
	if err != nil {
		warn("The manifest %s has an error: %v", address, err)
	}
	root := document.Root
	if !strings.EqualFold(root.Name, "MPD") {
		return nil, fmt.Errorf("the root of the manifest %s is %q and not MPD: %w", address, root.Name, avutil.ErrInvalidData)
	}
	r := &reader{&presentation{live: strings.EqualFold(attribute(root, "type"), "dynamic")}, now, warn}
	r.delay, r.depth = r.duration(root, "suggestedPresentationDelay"), r.duration(root, "timeShiftBufferDepth")
	r.update, r.total = r.duration(root, "minimumUpdatePeriod"), r.duration(root, "mediaPresentationDuration")
	r.readTags(child(root, "ProgramInformation"))

	var period *xmltree.Node
	for n := range elements(root, "Period") {
		if length := r.duration(n, "duration"); period == nil || length >= r.length {
			period, r.length = n, length
		}
	}
	if period == nil {
		return nil, fmt.Errorf("the manifest %s has no period: %w", address, avutil.ErrInvalidData)
	}
	start := r.duration(period, "start")
	switch {
	case r.length == 0:
		r.length = max(r.total-start, 0)
	case start > 0 || r.total == 0:
		r.total = r.length // Only this period is available.
	}
	r.available = time.Unix(0, 0)
	if value := attribute(root, "availabilityStartTime"); value != "" {
		if r.available, err = parseTime(value); err != nil {
			warn("The manifest has an incorrect availabilityStartTime: %v", err)
		}
	}
	r.available = r.available.Add(time.Duration(start) * time.Microsecond)
	r.readPeriod(period, base(base(address, root), period))
	return r.presentation, nil
}

// elements returns the children of an element that have a name.
//
// Parameters:
//   - n: the element, or nil.
//   - name: the name.
func elements(n *xmltree.Node, name string) func(yield func(*xmltree.Node) bool) {
	return func(yield func(*xmltree.Node) bool) {
		if n == nil {
			return
		}
		for _, c := range n.Children {
			if strings.EqualFold(c.Name, name) && !yield(c) {
				return
			}
		}
	}
}

// child returns the first child of an element that has a name, or nil.
//
// Parameters:
//   - n: the element, or nil.
//   - name: the name.
func child(n *xmltree.Node, name string) *xmltree.Node {
	for c := range elements(n, name) {
		return c
	}
	return nil
}

// attribute returns the value of an attribute from the first element that has it, or an empty text.
//
// Parameters:
//   - n: the element.
//   - name: the name of the attribute.
//   - others: more elements. All elements can be nil.
func attribute(n *xmltree.Node, name string, others ...*xmltree.Node) string {
	if n != nil {
		for _, a := range n.Attributes {
			if a.Name.Space == "" && strings.EqualFold(a.Name.Local, name) {
				return strings.TrimSpace(a.Value)
			}
		}
	}
	if len(others) == 0 {
		return ""
	}
	return attribute(others[0], name, others[1:]...)
}

// contents returns the text in an element.
//
// Parameters:
//   - n: the element.
func contents(n *xmltree.Node) string {
	var text strings.Builder
	for _, c := range n.Children {
		text.WriteString(c.Text)
	}
	return strings.TrimSpace(text.String())
}

// base returns the address to which the addresses in an element are relative.
//
// Parameters:
//   - address: the address for the parent of the element.
//   - n: the element.
func base(address string, n *xmltree.Node) string {
	if b := child(n, "BaseURL"); b != nil {
		if text := contents(b); text != "" {
			return avformat.ResolveAddress(address, text)
		}
	}
	return address
}

// readTags reads the information about the program.
//
// Parameters:
//   - n: the element with the information, or nil.
func (r *reader) readTags(n *xmltree.Node) {
	for _, name := range []string{"Title", "Source", "Copyright"} {
		if c := child(n, name); c != nil {
			r.tags = append(r.tags, [2]string{name, contents(c)})
		}
	}
}

// mostUnits is the largest number that a manifest can contain. Thus the sum of some numbers always fits in 64 bits.
const mostUnits = math.MaxInt64 / 8

// number reads an integer. A negative or incorrect number becomes zero.
//
// Parameters:
//   - name: the name of the attribute.
//   - nodes: the elements that can have it.
func (r *reader) number(name string, nodes ...*xmltree.Node) int64 {
	text := attribute(nil, name, nodes...)
	if text == "" {
		return 0
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 || value > mostUnits {
		r.warn("The manifest has an incorrect value for %s: %q", name, text)
		return 0
	}
	return value
}

// duration reads a duration in microseconds.
//
// Parameters:
//   - n: the element.
//   - name: the name of the attribute.
func (r *reader) duration(n *xmltree.Node, name string) int64 {
	text := attribute(n, name)
	if text == "" {
		return 0
	}
	value, err := parseDuration(text)
	if err != nil {
		r.warn("The manifest has an incorrect value for %s: %v", name, err)
	}
	return value
}

// These are the durations of the units in a date.
const (
	hour = 3600 * second
	day  = 24 * hour
)

// parseDuration reads a duration in the format of ISO 8601, such as "PT1H2M3.5S", in microseconds.
//
// Parameters:
//   - text: the duration.
func parseDuration(text string) (int64, error) {
	days, times, _ := strings.Cut(strings.TrimPrefix(text, "P"), "T")
	total := 0.0
	for _, part := range []struct {
		text  string
		units map[byte]float64
	}{
		{days, map[byte]float64{'Y': 365 * day, 'M': 30 * day, 'W': 7 * day, 'D': day}},
		{times, map[byte]float64{'H': hour, 'M': 60 * second, 'S': second}},
	} {
		for rest := part.text; rest != ""; {
			i := strings.IndexFunc(rest, func(c rune) bool { return c != '.' && (c < '0' || c > '9') })
			if i < 0 {
				return 0, fmt.Errorf("the duration %q has no unit", text)
			}
			value, err := strconv.ParseFloat(rest[:i], 64)
			unit, known := part.units[rest[i]]
			if err != nil || !known {
				return 0, fmt.Errorf("the duration %q is not correct", text)
			}
			total += float64(value * unit)
			rest = rest[i+1:]
		}
	}
	if total > math.MaxInt64/4 {
		return 0, fmt.Errorf("the duration %q is too long", text)
	}
	return int64(math.Round(total)), nil
}

// parseTime reads a date in the format of ISO 8601. Without a time zone, it is in UTC.
//
// Parameters:
//   - text: the date.
func parseTime(text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		if t, err = time.Parse("2006-01-02T15:04:05", text); err != nil {
			return time.Unix(0, 0), err
		}
	}
	return t, nil
}

// readPeriod reads the tracks of a period.
//
// Parameters:
//   - period: the period.
//   - address: the address to which its contents are relative.
func (r *reader) readPeriod(period *xmltree.Node, address string) {
	found := map[avcodec.MediaType][]*track{}
	for set := range elements(period, "AdaptationSet") {
		for n := range elements(set, "Representation") {
			kind := kindOf(n, child(set, "ContentComponent"), set)
			if kind == avcodec.Unknown {
				continue
			}
			t := &track{
				kind: kind, id: attribute(n, "id"), language: attribute(set, "lang"), codecs: attribute(n, "codecs", set),
				dependency: attribute(n, "dependencyId"), bandwidth: r.number("bandwidth", n),
			}
			if err := r.readSegments(t, base(base(address, set), n), n, set, period); err != nil {
				r.warn("Representation %q: %v", t.id, err)
				continue
			}
			found[kind] = append(found[kind], t)
		}
	}
	for _, kind := range kinds {
		r.tracks = append(r.tracks, found[kind]...)
	}
}

// kindOf returns the type of a track, or avcodec.Unknown.
//
// Parameters:
//   - nodes: the elements that can have the type. The first ones have priority.
func kindOf(nodes ...*xmltree.Node) avcodec.MediaType {
	for _, n := range nodes {
		for _, name := range []string{"mimeType", "contentType"} {
			value := strings.ToLower(attribute(n, name))
			for i, word := range []string{"video", "audio", "text"} {
				if strings.Contains(value, word) {
					return kinds[i]
				}
			}
		}
	}
	return avcodec.Unknown
}

// errNoSegments is the error for a track without a list of its segments.
var errNoSegments = errors.New("the manifest does not tell how to find the segments")

// readSegments reads the information about the segments of a track. An element can be in the track, in its set, or in the period. The
// attributes in the track have priority.
//
// Parameters:
//   - t: the track.
//   - address: the address to which the names are relative.
//   - n, set, period: the elements of the track, of its set, and of the period.
func (r *reader) readSegments(t *track, address string, n, set, period *xmltree.Node) error {
	template, list := "SegmentTemplate", "SegmentList"
	templates := []*xmltree.Node{child(n, template), child(set, list), child(set, template), child(period, template), child(period, list)}
	lists := []*xmltree.Node{child(n, list), child(set, list), child(period, list)}
	name := strings.NewReplacer("$RepresentationID$", t.id, "$Bandwidth$", strconv.FormatInt(t.bandwidth, 10))
	resolve := func(text string) string { return name.Replace(avformat.ResolveAddress(address, text)) }

	switch hasOwnFile := child(n, "BaseURL") != nil; {
	case cmp.Or(templates[0], templates[2], templates[3]) != nil:
		t.template = attribute(nil, "media", templates...)
		if t.template == "" {
			return errNoSegments
		}
		t.template = resolve(t.template)
		r.readCommon(t, resolve, templates)
		r.readLast(t, set)
	case lists[0] != nil || !hasOwnFile && cmp.Or(lists...) != nil:
		for url := range elements(cmp.Or(lists...), "SegmentURL") {
			if span, ok := r.span(url, "media", "mediaRange", resolve); ok {
				t.files = append(t.files, span)
			}
		}
		if len(t.files) == 0 {
			return errNoSegments
		}
		r.readCommon(t, resolve, lists)
	case hasOwnFile:
		t.files = []fetch.Span{{Address: resolve(""), Size: -1}}
	default:
		return errNoSegments
	}
	return nil
}

// span reads the address of a file or of a part of a file. The second result is false if the element has no address.
//
// Parameters:
//   - n: the element.
//   - name, limits: the names of the attributes for the address and for the part.
//   - resolve: returns the full address.
func (r *reader) span(n *xmltree.Node, name, limits string, resolve func(string) string) (fetch.Span, bool) {
	address, part := attribute(n, name), attribute(n, limits)
	s := fetch.Span{Address: resolve(address), Size: -1}
	if part != "" {
		first, last, _ := strings.Cut(part, "-")
		from, err := strconv.ParseInt(first, 10, 64)
		to, err2 := strconv.ParseInt(last, 10, 64)
		if err != nil || err2 != nil || from < 0 || to < from || to == math.MaxInt64 {
			r.warn("The manifest has an incorrect range: %q", part)
			return s, false
		}
		s.Offset, s.Size = from, to-from+1
	}
	return s, address != "" || part != ""
}

// readCommon reads the information that a list and a template can both have.
//
// Parameters:
//   - t: the track.
//   - resolve: returns the full address.
//   - nodes: the elements that can have the information.
func (r *reader) readCommon(t *track, resolve func(string) string, nodes []*xmltree.Node) {
	if name := attribute(nil, "initialization", nodes...); name != "" {
		t.header = &fetch.Span{Address: fill(resolve(name), t.fields(0)), Size: -1}
	} else {
		for _, n := range nodes {
			if i := child(n, "Initialization"); i != nil {
				if span, ok := r.span(i, "sourceURL", "range", resolve); ok {
					t.header = &span
				}
				break
			}
		}
	}
	t.duration, t.offset = r.number("duration", nodes...), r.number("presentationTimeOffset", nodes...)
	t.first, t.scale = 1, max(r.number("timescale", nodes...), 1)
	if attribute(nil, "startNumber", nodes...) != "" {
		t.first = r.number("startNumber", nodes...)
	}
	for _, n := range nodes {
		if line := child(n, "SegmentTimeline"); line != nil {
			r.readTimeline(t, line)
			break
		}
	}
}

// readLast reads the number of the last segment of a live stream that ended.
//
// Parameters:
//   - t: the track.
//   - set: the element that can contain the number.
func (r *reader) readLast(t *track, set *xmltree.Node) {
	for property := range elements(set, "SupplementalProperty") {
		if strings.EqualFold(attribute(property, "schemeIdUri"), "http://dashif.org/guidelines/last-segment-number") {
			t.last = r.number("value", property)
		}
	}
}

// mostSegments is the largest number of segments in a timeline.
const mostSegments = 1 << 24

// readTimeline reads the times of the segments.
//
// Parameters:
//   - t: the track.
//   - line: the element with the times.
func (r *reader) readTimeline(t *track, line *xmltree.Node) {
	time, total, open := int64(0), int64(0), false
	// closeRun calculates the number of segments in a run that continues until a time.
	closeRun := func(end int64) {
		last := &t.runs[len(t.runs)-1]
		if last.duration > 0 {
			last.count = max((end-last.start+last.duration-1)/last.duration, 1)
		}
		total += last.count - 1
		time = last.start + last.count*last.duration
	}
	for n := range elements(line, "S") {
		if start := r.number("t", n); attribute(n, "t") != "" && (start > 0 || len(t.runs) == 0) {
			if open {
				closeRun(start)
			}
			time = start
		}
		run := run{start: time, duration: r.number("d", n), count: 1}
		open = false
		if repeat := attribute(n, "r"); strings.HasPrefix(repeat, "-") {
			open = true
		} else {
			run.count += min(r.number("r", n), mostSegments)
		}
		total += run.count
		t.runs = append(t.runs, run)
		if total > mostSegments || run.duration > mostUnits/mostSegments || run.start > mostUnits {
			r.warn("Representation %q: the timeline is too long", t.id)
			t.runs = nil
			return
		}
		time += run.count * run.duration
	}
	if !open {
		return
	}
	switch last := t.runs[len(t.runs)-1]; {
	case r.length > 0:
		closeRun(t.offset + t.units(r.length))
	case r.live:
		// The last segment that is complete ends before the present time.
		closeRun(max(t.offset+t.units(r.now.Sub(r.available).Microseconds())-last.duration+1, last.start))
	}
	if total > mostSegments {
		r.warn("Representation %q: the timeline is too long", t.id)
		t.runs = nil
	}
}
