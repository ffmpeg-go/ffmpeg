// Muxer for the manifests of WebM DASH
// Copyright (c) 2014 Vignesh Venkatasubramanian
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

// Ported to Go from libavformat/webmdashenc.c in FFmpeg 9.1.

package matroska

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "webm_dash_manifest", LongName: "WebM DASH Manifest", Extensions: []string{"xml"},
			Options: []string{
				"adaptation_sets", "live", "chunk_start_index", "chunk_duration_ms", "utc_timing_url", "time_shift_buffer_depth",
				"minimum_update_period",
			},
		},
		New: newManifest,
	})
}

// manifest writes an XML file that describes WebM files. The files contain the same video or audio with different
// qualities, and a player selects one of them.
type manifest struct {
	out        *avformat.Output
	sets       []adaptationSet
	nextNumber int // The number of the next file in the manifest.

	// These fields are options.
	live         bool
	firstChunk   int
	duration     int // The duration of a chunk in milliseconds.
	clock        string
	depth        float64
	updatePeriod int
}

// adaptationSet is a set of streams with the same contents.
type adaptationSet struct {
	id      string
	streams []*avformat.Stream
}

// newManifest makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newManifest(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &manifest{out: out}
	sets := options.String("adaptation_sets", "")
	m.live = options.Bool("live", false)
	m.firstChunk = options.Int("chunk_start_index", 0, 0, math.MaxInt32)
	m.duration = options.Int("chunk_duration_ms", 1000, 0, math.MaxInt32)
	m.clock = options.String("utc_timing_url", "")
	m.depth = options.Float("time_shift_buffer_depth", 60, 1, math.MaxFloat64)
	m.updatePeriod = options.Int("minimum_update_period", 0, 0, math.MaxInt32)
	for _, s := range out.Streams {
		if !slices.Contains(webMCodecs, s.ID) || s.ID == avcodec.WebVTT {
			return nil, fmt.Errorf("a WebM DASH manifest cannot have the codec %s", s.ID)
		}
	}
	return m, m.parseSets(sets)
}

// parseSets reads the option with the sets, such as "id=0,streams=0,1 id=1,streams=2".
//
// Parameters:
//   - text: the text of the option.
func (m *manifest) parseSets(text string) error {
	if text == "" {
		return errors.New("the option adaptation_sets is necessary")
	}
	const longestID = 9
	for part := range strings.FieldsFuncSeq(text, func(c rune) bool { return c == ' ' }) {
		id, isSet := strings.CutPrefix(part, "id=")
		id, streams, hasStreams := strings.Cut(id, ",streams=")
		if !isSet || !hasStreams || len(id) > longestID {
			return fmt.Errorf("the set %q in adaptation_sets is not correct", part)
		}
		set := adaptationSet{id: id}
		for number := range strings.SplitSeq(streams, ",") {
			i, err := strconv.ParseUint(number, 10, 31)
			if err != nil || int(i) >= len(m.out.Streams) {
				return fmt.Errorf("invalid stream %q in adaptation_sets", number)
			}
			set.streams = append(set.streams, m.out.Streams[i])
		}
		m.sets = append(m.sets, set)
	}
	return nil
}

// escapeXML replaces the characters with a special meaning in XML.
var escapeXML = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// property returns a value of the metadata of a stream for the XML file. The second result is false if there is no value.
//
// Parameters:
//   - s: the stream.
//   - key: the name of the value.
func property(s *avformat.Stream, key string) (string, bool) {
	text, found := s.Metadata.Get(key)
	return escapeXML.Replace(text), found
}

// seconds returns a duration for the XML file.
//
// Parameters:
//   - duration: the duration in seconds.
func seconds(duration float64) string { return "PT" + strconv.FormatFloat(duration, 'g', 6, 64) + "S" }

// WriteHeader implements [avformat.Muxer]. It writes the full file.
func (m *manifest) WriteHeader() error {
	w := m.out.Writer
	longest := 0.0
	for _, s := range m.out.Streams {
		text, _ := s.Metadata.Get(manifestDuration)
		duration, _ := strconv.ParseFloat(text, 64)
		longest = max(longest, duration/1000)
	}
	kind, profile := "static", "urn:mpeg:dash:profile:webm-on-demand:2012"
	if m.live {
		kind, profile = "dynamic", "urn:mpeg:dash:profile:isoff-live:2011"
	}
	w.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<MPD
  xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
  xmlns="urn:mpeg:DASH:schema:MPD:2011"
  xsi:schemaLocation="urn:mpeg:DASH:schema:MPD:2011"
`)
	w.Printf("  type=\"%s\"\n", kind)
	if !m.live {
		w.Printf("  mediaPresentationDuration=\"%s\"\n", seconds(longest))
	}
	w.Printf("  minBufferTime=\"%s\"\n  profiles=\"%s\"", seconds(1), profile)
	if m.live {
		m.writeLiveProperties()
	}
	w.WriteString(">\n")
	if m.live && m.clock != "" {
		w.Printf("<UTCTiming\n  schemeIdUri=\"urn:mpeg:dash:utc:http-iso:2014\"\n  value=\"%s\"/>\n", m.clock)
	}
	w.Printf("<Period id=\"0\" start=\"%s\"", seconds(0))
	if !m.live {
		w.Printf(" duration=\"%s\"", seconds(longest))
	}
	w.WriteString(" >\n")
	for _, set := range m.sets {
		if err := m.writeSet(set); err != nil {
			return err
		}
	}
	w.WriteString("</Period>\n</MPD>\n")
	return w.Err()
}

// writeLiveProperties writes the properties of a live signal.
func (m *manifest) writeLiveProperties() {
	now := ""
	if !m.out.BitExact {
		now = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	}
	m.out.Writer.Printf("\n  availabilityStartTime=\"%s\"\n  timeShiftBufferDepth=\"%s\"\n  minimumUpdatePeriod=\"PT%dS\"",
		now, seconds(m.depth), m.updatePeriod)
}

// equal tells if all streams of a set have the same value.
//
// Parameters:
//   - value: the function that reads the value of a stream.
func (a *adaptationSet) equal(value func(s *avformat.Stream) int) bool {
	return !slices.ContainsFunc(a.streams, func(s *avformat.Stream) bool { return value(s) != value(a.streams[0]) })
}

// startEqually tells if the metadata of all streams starts with the value of the first stream.
//
// Parameters:
//   - key: the name of the value.
func (a *adaptationSet) startEqually(key string) bool {
	first, _ := a.streams[0].Metadata.Get(key)
	return !slices.ContainsFunc(a.streams, func(s *avformat.Stream) bool {
		text, found := s.Metadata.Get(key)
		return !found || !strings.HasPrefix(text, first)
	})
}

// canSwitch tells if a player can continue with a different stream of a set without a new configuration of the decoder.
func (a *adaptationSet) canSwitch() bool {
	first := a.streams[0]
	return a.startEqually(manifestTrackNumber) && !slices.ContainsFunc(a.streams, func(s *avformat.Stream) bool {
		return s.ID != first.ID || !bytes.Equal(s.Extradata, first.Extradata)
	})
}

// attribute is a property of a stream that all streams of a set can have in common.
type attribute struct {
	name  string
	value func(s *avformat.Stream) int
}

// These are the attributes for each type of stream.
var (
	videoAttributes = []attribute{
		{"width", func(s *avformat.Stream) int { return s.Width }}, {"height", func(s *avformat.Stream) int { return s.Height }},
	}
	audioAttributes = []attribute{{"audioSamplingRate", func(s *avformat.Stream) int { return s.SampleRate }}}
)

// writeSet writes the description of a set.
//
// Parameters:
//   - set: the set.
func (m *manifest) writeSet(set adaptationSet) error {
	w, first := m.out.Writer, set.streams[0]
	kind, attributes := "audio", audioAttributes
	if first.Type == avcodec.Video {
		kind, attributes = "video", videoAttributes
	}
	w.Printf(`<AdaptationSet id="%s" mimeType="%s/webm" codecs="%s"`, set.id, kind, first.ID)
	if language, found := property(first, "language"); found {
		w.Printf(` lang="%s"`, language)
	}
	// The attributes that are different, and all attributes of a live signal, are in the descriptions of the streams.
	var different []attribute
	for _, a := range attributes {
		if m.live || !set.equal(a.value) {
			different = append(different, a)
			continue
		}
		w.Printf(` %s="%d"`, a.name, a.value(first))
	}
	startsWithKey := 1
	for _, s := range set.streams {
		if text, _ := s.Metadata.Get(manifestClusterKeyframe); !m.live && (text == "" || text[0] == '0') {
			startsWithKey = 0
		}
	}
	w.Printf(" bitstreamSwitching=\"%t\" subsegmentAlignment=\"%t\" subsegmentStartsWithSAP=\"%d\">\n",
		set.canSwitch(), m.live || set.startEqually(manifestCueTimestamps), startsWithKey)
	if m.live {
		name, _, err := splitLiveName(first)
		if err != nil {
			return err
		}
		w.Printf("<ContentComponent id=\"1\" type=\"%s\"/>\n", kind)
		w.Printf(`<SegmentTemplate timescale="1000" duration="%d" media="%s_$RepresentationID$_$Number$.chk"`, m.duration, name)
		w.Printf(" startNumber=\"%d\" initialization=\"%s_$RepresentationID$.hdr\"/>\n", m.firstChunk, name)
	}
	for _, s := range set.streams {
		if err := m.writeStream(s, different); err != nil {
			return err
		}
	}
	w.WriteString("</AdaptationSet>\n")
	return w.Err()
}

// splitLiveName returns the parts of the name of a header file for a live signal. The form of the name is NAME_ID.hdr.
//
// Parameters:
//   - s: the stream.
func splitLiveName(s *avformat.Stream) (name, id string, err error) {
	file, _ := property(s, manifestFileName)
	if i := strings.LastIndexByte(file, '_'); i >= 0 {
		if id, _, found := strings.Cut(file[i+1:], "."); found {
			return file[:i], id, nil
		}
	}
	return "", "", fmt.Errorf("the name %q of the header file does not have the form NAME_ID.hdr", file)
}

// writeStream writes the description of one stream.
//
// Parameters:
//   - s: the stream.
//   - attributes: the attributes that the description of the set does not have.
func (m *manifest) writeStream(s *avformat.Stream, attributes []attribute) error {
	w := m.out.Writer
	id := strconv.Itoa(m.nextNumber)
	if m.live {
		var err error
		if _, id, err = splitLiveName(s); err != nil {
			return err
		}
	}
	m.nextNumber++
	bandwidth, found := property(s, manifestBandwidth)
	kind, usualBandwidth := "audio", "128000"
	if s.Type == avcodec.Video {
		kind, usualBandwidth = "video", "1000000"
	}
	if !found {
		if !m.live {
			return fmt.Errorf("the bandwidth of stream %d is not known", s.Index)
		}
		bandwidth = usualBandwidth
	}
	w.Printf(`<Representation id="%s" bandwidth="%s"`, id, bandwidth)
	for _, a := range attributes {
		w.Printf(` %s="%d"`, a.name, a.value(s))
	}
	if m.live {
		w.Printf(" codecs=\"%s\" mimeType=\"%s/webm\" startsWithSAP=\"1\"></Representation>\n", s.ID, kind)
		return w.Err()
	}
	values := map[string]string{}
	for _, key := range []string{manifestFileName, manifestCuesStart, manifestCuesEnd, manifestInitialization} {
		if values[key], found = property(s, key); !found {
			return fmt.Errorf("stream %d has no metadata %s; use the demuxer webm_dash_manifest", s.Index, key)
		}
	}
	w.Printf(">\n<BaseURL>%s</BaseURL>\n<SegmentBase\n  indexRange=\"%s-%s\">\n<Initialization\n  range=\"0-%s\" />\n",
		values[manifestFileName], values[manifestCuesStart], values[manifestCuesEnd], values[manifestInitialization])
	w.WriteString("</SegmentBase>\n</Representation>\n")
	return w.Err()
}

// WritePacket implements [avformat.Muxer]. The manifest does not need packets.
func (m *manifest) WritePacket(*avcodec.Packet) error { return io.EOF }

// WriteTrailer implements [avformat.Muxer].
func (m *manifest) WriteTrailer() error { return nil }
