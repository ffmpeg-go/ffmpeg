// Manifest of the DASH muxer
// Copyright (c) 2014 Martin Storsjo
// Copyright (c) 2018 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/dashenc.c in FFmpeg 9.1.

package dash

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// The namespaces and the profiles of the manifest.
const (
	schema = `<MPD xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
	xmlns="urn:mpeg:dash:schema:mpd:2011"
	xmlns:xlink="http://www.w3.org/1999/xlink"
	xsi:schemaLocation="urn:mpeg:DASH:schema:MPD:2011 ` +
		`http://standards.iso.org/ittf/PubliclyAvailableStandards/MPEG-DASH_schema_files/DASH-MPD.xsd"
`
	profileNameLive = "urn:mpeg:dash:profile:isoff-live:2011"
	profileNameDVB  = "urn:dvb:dash:profile:dvb-dash:2014"
	clockScheme     = "urn:mpeg:dash:utc:http-xsdate:2014"
)

// escapes changes the characters that have a special function in XML.
var escapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "'", "&apos;", `"`, "&quot;")

// date returns a date for the manifest.
//
// Parameters:
//   - t: the date.
func date(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// duration returns a duration in the format of XML, such as "PT1M2.5S".
//
// Parameters:
//   - time: the duration in microseconds.
func duration(time int64) string {
	seconds, tenths := time/second, time%second/(second/10)
	minutes := seconds / 60
	hours := minutes / 60
	text := "PT"
	if hours > 0 {
		text += fmt.Sprintf("%dH", hours)
	}
	if minutes > 0 {
		text += fmt.Sprintf("%dM", minutes%60)
	}
	return text + fmt.Sprintf("%d.%dS", seconds%60, tenths)
}

// manifest makes the text of a manifest.
type manifest struct {
	bytes.Buffer
	m    *muxer
	last bool // The stream is complete.
}

// print adds text.
//
// Parameters: refer to [fmt.Fprintf].
func (w *manifest) print(format string, values ...any) { fmt.Fprintf(&w.Buffer, format, values...) }

// publish writes the manifest and the playlists.
//
// Parameters:
//   - last: the stream is complete.
func (m *muxer) publish(last bool) error {
	if !m.lowLatencyHLS || last {
		for _, r := range m.representations {
			if err := r.publishPlaylist(last, ""); err != nil {
				return err
			}
		}
	}
	w := &manifest{m: m, last: last}
	w.write()
	if err := m.Tolerate(m.Write(m.out.Address, true, w.Bytes())); err != nil {
		return err
	}
	return m.publishMaster(last)
}

// write makes the full manifest.
func (w *manifest) write() {
	m := w.m
	w.print("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n" + schema)
	var names []string
	if m.has(profileLive) {
		names = append(names, profileNameLive)
	}
	if m.has(profileDVB) {
		names = append(names, profileNameDVB)
	}
	w.print("\tprofiles=\"%s\"\n", strings.Join(names, ","))
	if w.last {
		w.print("\ttype=\"static\"\n\tmediaPresentationDuration=\"%s\"\n", duration(m.total))
	} else {
		w.writeUpdates()
	}
	buffer := m.lastLength * 2
	if m.lowLatency && m.longestStep > 0 {
		buffer = m.longestStep
	}
	w.print("\tmaxSegmentDuration=\"%s\"\n\tminBufferTime=\"%s\">\n", duration(m.longestSegment), duration(buffer))
	w.print("\t<ProgramInformation>\n")
	if title, given := m.out.Metadata.Get("title"); given {
		w.print("\t\t<Title>%s</Title>\n", escapes.Replace(title))
	}
	w.print("\t</ProgramInformation>\n")
	w.writeService()
	start := int64(0)
	if first := m.representations[0]; m.window > 0 && len(first.segments) > 0 && !m.template {
		shown, _ := first.shown()
		start = avutil.RescaleTime(shown[0].start, first.stream.TimeBase, avutil.Microseconds)
	}
	w.print("\t<Period id=\"0\" start=\"%s\">\n", duration(start))
	for _, g := range m.groups {
		w.writeGroup(g)
	}
	w.print("\t</Period>\n")
	if m.clock != "" {
		w.print("\t")
		w.writeClock()
	}
	w.print("</MPD>\n")
}

// writeClock writes the address of a page with the present time.
func (w *manifest) writeClock() {
	w.print("<UTCTiming schemeIdUri=\"%s\" value=\"%s\"/>\n", clockScheme, w.m.clock)
}

// writeUpdates writes the attributes that tell a player when it must read the manifest of a live stream again.
func (w *manifest) writeUpdates() {
	m := w.m
	period := m.lastLength / second
	if m.template && !m.timeline {
		period = 500 // The manifest does not change.
	}
	if m.updatePeriod != 0 {
		period = m.updatePeriod
	}
	w.print("\ttype=\"dynamic\"\n\tminimumUpdatePeriod=\"PT%dS\"\n", period)
	switch {
	case m.lowLatency:
	case m.presentationDelay != 0:
		w.print("\tsuggestedPresentationDelay=\"%s\"\n", duration(m.presentationDelay))
	default:
		w.print("\tsuggestedPresentationDelay=\"PT%dS\"\n", m.lastLength/second)
	}
	if m.available != "" {
		w.print("\tavailabilityStartTime=\"%s\"\n", m.available)
	}
	w.print("\tpublishTime=\"%s\"\n", date(time.Now()))
	if m.window > 0 && m.template {
		w.print("\ttimeShiftBufferDepth=\"%s\"\n", duration(m.lastLength*int64(m.window)))
	}
}

// writeService writes the latency and the speed that the player must use.
func (w *manifest) writeService() {
	m, normal := w.m, avutil.Rational{Num: 1, Den: 1}
	w.print("\t<ServiceDescription id=\"0\">\n")
	if !w.last && m.latency != 0 && m.latencyStream >= 0 {
		w.print("\t\t<Latency target=\"%d\"", m.latency/1000)
		if len(m.representations) > 1 {
			w.print(" referenceId=\"%d\"", m.latencyStream)
		}
		w.print("/>\n")
	}
	if m.lowestRate.Compare(normal) != 0 || m.highestRate.Compare(normal) != 0 {
		w.print("\t\t<PlaybackRate min=\"%.2f\" max=\"%.2f\"/>\n", m.lowestRate.Float(), m.highestRate.Float())
	}
	w.print("\t</ServiceDescription>\n")
}

// writeGroup writes an adaptation set.
//
// Parameters:
//   - g: the adaptation set.
func (w *manifest) writeGroup(g *group) {
	m, video := w.m, g.kind == avcodec.Video && g.hasKind
	kind := "audio"
	if video {
		kind = "video"
	}
	w.print("\t\t<AdaptationSet id=\"%d\" contentType=\"%s\" startWithSAP=\"1\" segmentAlignment=\"true\" bitstreamSwitching=\"true\"",
		g.id, kind)
	if video {
		if g.highestRate.Num != 0 && !g.rateUnknown {
			name := "frameRate"
			if g.lowestRate.Compare(g.highestRate) < 0 {
				name = "maxFrameRate"
			}
			w.print(" %s=\"%v\"", name, g.highestRate)
		}
		w.print(" maxWidth=\"%d\" maxHeight=\"%d\" par=\"%d:%d\"", g.width, g.height, g.aspect.Num, g.aspect.Den)
	}
	if language, given := g.metadata.Get("language"); given {
		w.print(" lang=\"%s\"", escapes.Replace(language))
	}
	w.print(">\n")
	if !w.last && m.lowLatency && g.longestFragment != 0 && !m.has(profileDVB) {
		w.print("\t\t\t<Resync dT=\"%d\" type=\"0\"/>\n", g.longestFragment)
	}
	if g.trick >= 0 {
		w.print("\t\t\t<EssentialProperty id=\"%d\" schemeIdUri=\"http://dashif.org/guidelines/trickmode\" value=\"%d\"/>\n",
			g.id, g.trick)
	}
	if role, given := g.metadata.Get("role"); given {
		w.print("\t\t\t<Role schemeIdUri=\"urn:mpeg:dash:role:2011\" value=\"%s\"/>\n", escapes.Replace(role))
	}
	if g.descriptor != "" {
		w.print("\t\t\t%s\n", g.descriptor)
	}
	for _, r := range m.representations {
		if r.group == g {
			w.writeRepresentation(r)
		}
	}
	w.print("\t\t</AdaptationSet>\n")
}

// writeRepresentation writes the description of one stream.
//
// Parameters:
//   - r: the stream.
func (w *manifest) writeRepresentation(r *representation) {
	m, s := w.m, r.stream
	kind := "audio"
	if s.Type == avcodec.Video {
		kind = "video"
	}
	w.print("\t\t\t<Representation id=\"%d\" mimeType=\"%s/%s\" codecs=\"%s\"", r.index, kind, r.container, r.codec)
	if rate := r.rate(w.last); rate > 0 || w.last {
		w.print(" bandwidth=\"%d\"", rate)
	}
	if s.Type == avcodec.Video {
		w.writeVideo(r)
	} else {
		w.print(" audioSamplingRate=\"%d\">\n", s.SampleRate)
		w.print("\t\t\t\t<AudioChannelConfiguration schemeIdUri=\"urn:mpeg:dash:23003:3:audio_channel_configuration:2011\" "+
			"value=\"%d\" />\n", s.Layout.Channels)
	}
	if !w.last && r.producerDate != "" {
		source := "encoder"
		if r.producer.Flags != 0 {
			source = "captured"
		}
		w.print("\t\t\t\t<ProducerReferenceTime id=\"%d\" inband=\"true\" type=\"%s\" wallClockTime=\"%s\" presentationTime=\"0\">\n",
			r.index, source, r.producerDate)
		w.print("\t\t\t\t\t")
		w.writeClock()
		w.print("\t\t\t\t</ProducerReferenceTime>\n")
	}
	isFragmented := r.fragments != oneFragment && (r.fragments != byDuration || r.fragmentLength != r.length)
	if !w.last && m.lowLatency && r.keyDistance != 0 && isFragmented && !m.has(profileDVB) {
		w.print("\t\t\t\t<Resync dT=\"%d\" type=\"1\"/>\n", r.keyDistance)
	}
	w.writeSegments(r)
	w.print("\t\t\t</Representation>\n")
}

// rate returns the bit rate of a stream, or zero if it is not known.
//
// Parameters:
//   - last: the stream is complete. Then the program can calculate the average.
func (r *representation) rate(last bool) int64 {
	switch {
	case r.bitRate > 0:
		return r.bitRate
	case last && r.m.total > 0:
		return r.position * 8 * second / r.m.total
	case last:
		return 0
	}
	return r.firstBitRate
}

// writeVideo writes the attributes of a video stream.
//
// Parameters:
//   - r: the stream.
func (w *manifest) writeVideo(r *representation) {
	g, s := r.group, r.stream
	w.print(" width=\"%d\" height=\"%d\"", s.Width, s.Height)
	switch s.FieldOrder {
	case avcodec.FieldUnknown:
		w.print(" scanType=\"unknown\"")
	case avcodec.FieldProgressive:
	default:
		w.print(" scanType=\"interlaced\"")
	}
	w.print(" sar=\"%d:%d\"", r.pixel.Num, r.pixel.Den)
	if s.AverageRate.Num != 0 && g.lowestRate.Compare(g.highestRate) < 0 {
		w.print(" frameRate=\"%v\"", s.AverageRate)
	}
	if g.trick >= 0 {
		if other := w.m.groups[g.trick]; !g.rateUnknown && !other.rateUnknown {
			w.print(" maxPlayoutRate=\"%d\"", max(int(other.lowestRate.Mul(g.lowestRate.Inverse()).Float()), 1))
		}
	}
	if !r.dependent {
		w.print(" codingDependency=\"false\"")
	}
	w.print(">\n")
}

// shown returns the segments that the manifest contains, and the number of the first one.
func (r *representation) shown() (segments []*segment, number int64) {
	window := r.m.window
	if window == 0 {
		return r.segments, 1
	}
	return r.segments[max(len(r.segments)-window, 0):], max(r.number-int64(window), 1)
}

// writeSegments writes the names or the positions of the segments.
//
// Parameters:
//   - r: the stream.
func (w *manifest) writeSegments(r *representation) {
	m := w.m
	segments, number := r.shown()
	if m.template {
		w.writeTemplate(r, segments, number)
		return
	}
	if m.single {
		w.print("\t\t\t\t<BaseURL>%s</BaseURL>\n", r.initFile)
	}
	w.print("\t\t\t\t<SegmentList timescale=\"%d\" duration=\"%d\" startNumber=\"%d\">\n", second, min(r.length, r.longest), number)
	if m.single {
		w.print("\t\t\t\t\t<Initialization range=\"0-%d\" />\n", r.header-1)
	} else {
		w.print("\t\t\t\t\t<Initialization sourceURL=\"%s\" />\n", r.initFile)
	}
	for _, s := range segments {
		if !m.single {
			w.print("\t\t\t\t\t<SegmentURL media=\"%s\" />\n", s.file)
			continue
		}
		w.print("\t\t\t\t\t<SegmentURL mediaRange=\"%d-%d\" ", s.Position, s.Position+s.Size-1)
		if s.index > 0 {
			w.print("indexRange=\"%d-%d\" ", s.Position, s.Position+s.index-1)
		}
		w.print("/>\n")
	}
	w.print("\t\t\t\t</SegmentList>\n")
}

// writeTemplate writes the template for the names of the segments, and their times.
//
// Parameters:
//   - r: the stream.
//   - segments: the segments.
//   - number: the number of the first segment.
func (w *manifest) writeTemplate(r *representation, segments []*segment, number int64) {
	m, early := w.m, w.m.streaming && r.offset != 0
	scale := r.stream.TimeBase.Den
	if !m.timeline {
		scale, number = second, 1
	}
	w.print("\t\t\t\t<SegmentTemplate timescale=\"%d\" ", scale)
	if !m.timeline {
		w.print("duration=\"%d\" ", r.length)
		if early {
			w.print("availabilityTimeOffset=\"%.3f\" ", r.offset)
		}
	}
	if early && !w.last {
		w.print("availabilityTimeComplete=\"false\" ")
	}
	w.print("initialization=\"%s\" media=\"%s\" startNumber=\"%d\">\n", r.initName, r.mediaName, number)
	if m.timeline {
		w.writeTimeline(segments)
	}
	w.print("\t\t\t\t</SegmentTemplate>\n")
}

// writeTimeline writes the times of the segments. One line can describe several segments with the same duration.
//
// Parameters:
//   - segments: the segments.
func (w *manifest) writeTimeline(segments []*segment) {
	w.print("\t\t\t\t\t<SegmentTimeline>\n")
	time := int64(0)
	for i := 0; i < len(segments); {
		first := segments[i]
		w.print("\t\t\t\t\t\t<S ")
		if i == 0 || first.start != time {
			w.print("t=\"%d\" ", first.start)
		}
		w.print("d=\"%d\" ", first.duration)
		time = first.start + first.duration
		repeat := 0
		for i++; i < len(segments) && segments[i].start == time && segments[i].duration == first.duration; i++ {
			time += first.duration
			repeat++
		}
		if repeat > 0 {
			w.print("r=\"%d\" ", repeat)
		}
		w.print("/>\n")
	}
	w.print("\t\t\t\t\t</SegmentTimeline>\n")
}
