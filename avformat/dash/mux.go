// MPEG-DASH muxer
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

// Package dash reads and writes streams for MPEG-DASH (Dynamic Adaptive Streaming over HTTP). A manifest describes the segments of all
// streams.
package dash

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "dash", LongName: "DASH Muxer", Extensions: []string{"mpd"},
			Options: avformat.OptionNames(new(muxOptions).read),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264,
		NoFile: true, GlobalHeader: true, NegativeTimes: true, New: newMuxer,
	})
}

// container is the format of the segments.
type container int

// These are the values of [container].
const (
	automatic container = iota // The codec selects the format.
	mp4
	webm
)

// String returns the name of the format.
func (c container) String() string { return [...]string{"auto", "mp4", "webm"}[c] }

// fragmentation tells where a segment has a new fragment. A player can use a fragment before the segment is complete.
type fragmentation int

// These are the values of [fragmentation].
const (
	inherited         fragmentation = iota - 1 // Use the option for all streams.
	oneFragment                                // The segment has only one fragment.
	eachFrame                                  // Each frame is a fragment.
	byDuration                                 // The fragments have a constant duration.
	atPredictedFrames                          // A fragment starts at each key frame and at each predicted frame.
)

// fragmentationNames connects the values of [fragmentation] with their names.
var fragmentationNames = map[string]fragmentation{
	"none": oneFragment, "every_frame": eachFrame, "duration": byDuration, "pframes": atPredictedFrames,
}

// profiles is a set of rules for the stream.
type profiles int

// These are the values of [profiles].
const (
	profileLive profiles = 1 << iota
	profileDVB
)

// second is one second in microseconds.
const second = 1_000_000

// muxOptions has the options of the muxer. The times are in microseconds.
type muxOptions struct {
	publish.Site
	sets                       string // The description of the adaptation sets, or empty.
	container                  container
	window, extraWindow        int // The number of segments in the manifest, or zero, and the number of older files to keep.
	format                     map[string]string
	length                     int64 // The duration of a segment.
	fragments                  fragmentation
	fragmentLength             int64
	globalIndex                bool // A single file has one index at its start.
	playlists                  bool // Write playlists for HTTP Live Streaming too.
	masterName                 string
	masterRate                 int
	correctIndex               bool // Correct the number of a segment if it does not agree with the time.
	initName, mediaName        string
	single                     bool // All segments of a stream are in one file.
	singleName                 string
	lowLatency, lowLatencyHLS  bool
	lowestRate, highestRate    avutil.Rational // The limits for the speed of the player.
	profiles                   profiles
	removeFiles                bool // Delete all files at the end.
	start                      int64
	streaming                  bool // Send each fragment immediately.
	presentationDelay, latency int64
	latencyStream              int // The stream that gives the time for the latency, or -1.
	updatePeriod               int64
	template, timeline         bool   // The manifest has a template for the names, and a list of the times.
	clock                      string // The address of a page with the present time.
	producer                   int    // Write the time at which the program got each packet. It is negative for the usual value.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (d *muxOptions) read(o *avutil.Options) {
	const longest = math.MaxInt32
	duration := func(name string, value, most int64) int64 {
		return avutil.Option(o, name, value, func(text string) (int64, error) {
			v, err := avutil.ParseDuration(text)
			if err == nil && (v < 0 || v > most) {
				err = fmt.Errorf("%q is not from 0 to %d microseconds", text, most)
			}
			return v, err
		})
	}
	rate := func(name string) avutil.Rational {
		return avutil.Option(o, name, avutil.Rational{Num: 1, Den: 1}, func(text string) (avutil.Rational, error) {
			v, err := avutil.ParseRational(text)
			if err == nil && (v.Float() < 0.5 || v.Float() > 1.5) {
				err = fmt.Errorf("%q is not from 0.5 to 1.5", text)
			}
			return v, err
		})
	}
	d.Site.Read(o, "http_user_agent")
	for name, value := range o.Pairs("http_opts") {
		d.Set(name, value)
	}
	d.sets = o.String("adaptation_sets", "")
	d.container = avutil.Choice(o, "dash_segment_type", automatic, map[string]container{"auto": automatic, "mp4": mp4, "webm": webm})
	d.window, d.extraWindow = o.Int("window_size", 0, 0, longest), o.Int("extra_window_size", 5, 0, longest)
	d.format, d.length = o.Pairs("format_options"), duration("seg_duration", 5*second, longest)
	d.fragments = avutil.Choice(o, "frag_type", oneFragment, fragmentationNames)
	d.fragmentLength, d.globalIndex = duration("frag_duration", 0, longest), o.Bool("global_sidx", false)
	d.playlists, d.masterName = o.Bool("hls_playlist", false), o.String("hls_master_name", "master.m3u8")
	d.masterRate, d.correctIndex = o.Int("master_m3u8_publish_rate", 0, 0, math.MaxUint32), o.Bool("index_correction", false)
	d.initName = o.String("init_seg_name", "init-stream$RepresentationID$.$ext$")
	d.mediaName = o.String("media_seg_name", "chunk-stream$RepresentationID$-$Number%05d$.$ext$")
	d.singleName = o.String("single_file_name", "")
	d.single = o.Bool("single_file", false) || d.singleName != ""
	d.lowLatency, d.lowLatencyHLS = o.Bool("ldash", false), o.Bool("lhls", false)
	d.lowestRate, d.highestRate = rate("min_playback_rate"), rate("max_playback_rate")
	d.profiles = avutil.Flags(o, "mpd_profile", profileLive, map[string]profiles{"dash": profileLive, "dvb_dash": profileDVB})
	d.removeFiles, d.streaming = o.Bool("remove_at_exit", false), o.Bool("streaming", false)
	d.start = int64(o.Int("availability_start_time_ms", 0, 0, math.MaxInt64/1000)) * 1000
	d.presentationDelay = duration("suggested_presentation_delay", 0, longest*second+second-1)
	d.latency, d.latencyStream = duration("target_latency", 0, longest), -1
	d.updatePeriod = int64(o.Int("update_period", 0, 0, math.MaxInt64))
	d.template, d.timeline = o.Bool("use_template", true) && !d.single, o.Bool("use_timeline", true)
	d.clock, d.producer = o.String("utc_timing_url", ""), o.AutoBool("write_prft")
}

// has tells if the user selected a profile.
//
// Parameters:
//   - profile: the profile.
func (d *muxOptions) has(profile profiles) bool { return d.profiles&profile != 0 }

// complete corrects the options that do not agree with other options.
//
// Parameters:
//   - out: the output. It gets the messages.
func (d *muxOptions) complete(out *avformat.Output) error {
	if d.profiles == 0 {
		return errors.New("at least one profile must be enabled")
	}
	if d.lowLatencyHLS && out.Strict > avutil.ComplianceExperimental {
		return errors.New("LHLS is experimental, set -strict experimental to enable it")
	}
	if (d.lowLatencyHLS || d.lowLatency) && !d.streaming {
		out.Warn("Enabling streaming because a mode with a low latency is enabled")
		d.streaming = true
	}
	d.playlists = d.playlists || d.lowLatencyHLS
	if d.globalIndex && (!d.single || d.streaming) {
		out.Warn("Global SIDX option will be ignored, because it needs single_file without streaming")
		d.globalIndex = false
	}
	if d.fragments == oneFragment && d.streaming {
		d.fragments = eachFrame
	}
	if d.producer < 0 {
		d.producer = 0
		if d.lowLatency {
			d.producer = 1
		}
	}
	if d.producer > 0 && (d.clock == "" || !d.streaming) {
		out.Warn("Producer Reference Time element option will be ignored, because it needs utc_timing_url and streaming")
		d.producer = 0
	}
	if d.lowLatency && d.producer == 0 {
		out.Warn("Low Latency mode enabled without Producer Reference Time element option! Resulting manifest may not be compliant")
	}
	if d.latency > 0 && d.producer == 0 {
		out.Warn("Target latency option will be ignored as Producer Reference Time element will not be written")
		d.latency = 0
	}
	if d.highestRate.Compare(d.lowestRate) < 0 {
		out.Warn("Minimum playback rate value is higher than the Maximum. Both will be ignored")
		d.lowestRate, d.highestRate = avutil.Rational{Num: 1, Den: 1}, avutil.Rational{Num: 1, Den: 1}
	}
	return nil
}

// muxer divides the streams into segments and writes the manifest.
type muxer struct {
	muxOptions
	out             *avformat.Output
	directory       string // The directory of the manifest, with the separator.
	groups          []*group
	representations []*representation
	videos          int // The number of video streams.
	completeVideos  int // The number of video streams that have a new segment after the last manifest.

	started                     time.Time // The time of the first packet.
	available                   string    // The date at which the first segment was available.
	lastLength, total           int64     // The duration of the last segment and of the full stream in microseconds.
	longestSegment, longestStep int64     // The largest duration of a segment, and between two key frames.
	masterWritten               bool
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out}
	m.muxOptions.read(options)
	if err := options.Err(); err != nil {
		return nil, err
	}
	m.Site.Start(out)
	if err := m.complete(out); err != nil {
		return nil, err
	}
	directory, name := publish.Split(out.Address)
	m.directory = directory
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		name = name[:dot]
	}
	hasMP4 := false
	for i, s := range out.Streams {
		r := newRepresentation(m, i, s)
		m.representations = append(m.representations, r)
		hasMP4 = hasMP4 || r.container == mp4
	}
	if err := m.parseGroups(); err != nil {
		return nil, err
	}
	if m.playlists && !hasMP4 {
		out.Warn("No mp4 streams, disabling HLS manifest generation")
		m.playlists = false
	}
	for _, r := range m.representations {
		if err := r.open(name); err != nil {
			m.release()
			return nil, err
		}
	}
	if m.videos == 0 && m.length <= 0 {
		m.release()
		return nil, errors.New("no video stream and no seg duration set")
	}
	return m, nil
}

// release closes the files after an error.
func (m *muxer) release() {
	for _, r := range m.representations {
		if r.inner != nil {
			r.inner.Writer.Close()
		}
	}
	m.Site.Close()
}

// WriteHeader implements [avformat.Muxer]. The files start with the first packets.
func (m *muxer) WriteHeader() error { return nil }

// CheckStream implements [avformat.StreamChecker]. The muxer for the segments knows which filter is necessary.
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	inner := m.representations[s.Index].inner
	checker, ok := inner.Muxer().(avformat.StreamChecker)
	if !ok {
		return true, nil
	}
	enough, err := checker.CheckStream(inner.Streams[0], p)
	if enough && err == nil {
		s.TakeFilter(inner.Streams[0])
	}
	return enough, err
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error { return m.representations[p.Stream].write(p) }

// flush completes the present segments, and writes the manifest.
//
// Parameters:
//   - from: the stream that has a key frame now, or nil at the end of the stream.
func (m *muxer) flush(from *representation) error {
	expected, present := int64(-1), int64(0)
	if from != nil {
		present = from.number
		if m.template && !m.timeline && m.correctIndex {
			passed := avutil.RescaleTime(from.lastPTS-from.firstPTS, from.stream.TimeBase, avutil.Microseconds)
			expected = passed/from.length + 1
		}
	}
	for _, r := range m.representations {
		if r.packets > 0 && m.isFlushed(r, from, present) {
			if err := r.finishSegment(expected); err != nil {
				return err
			}
		}
	}
	if m.window > 0 {
		for _, r := range m.representations {
			if err := r.deleteSegments(len(r.segments) - m.window - m.extraWindow); err != nil {
				return err
			}
		}
	}
	if from != nil && m.videos > 0 {
		if m.completeVideos++; m.completeVideos != m.videos {
			return nil
		}
		m.completeVideos = 0
	}
	if from != nil && m.streaming {
		return nil // The manifest is already there since the start of the segment.
	}
	if from == nil {
		for _, r := range m.representations {
			if err := r.close(); err != nil {
				return err
			}
		}
	}
	return m.publish(from == nil)
}

// isFlushed tells if a stream starts a new segment because of a key frame. The audio streams change at the key frames of the
// video streams.
//
// Parameters:
//   - r: the stream.
//   - from: the stream with the key frame, or nil at the end of the stream.
//   - present: the number of the segment of that stream before the operation.
func (m *muxer) isFlushed(r, from *representation, present int64) bool {
	if from == nil || r == from {
		return true
	}
	if r.stream.Type != avcodec.Audio || from.stream.Type != avcodec.Video {
		return false
	}
	return m.videos == 0 || r.number <= present // Each video stream calls the function. The audio must change only once.
}

// WriteTrailer implements [avformat.Muxer]. It writes the last segments and the final manifest.
func (m *muxer) WriteTrailer() error {
	first := m.representations[0]
	if first.firstPTS != avutil.NoTimestamp {
		base := first.stream.TimeBase
		if m.lastLength == 0 {
			m.lastLength = avutil.RescaleTime(first.end-first.start, base, avutil.Microseconds)
		}
		m.total = avutil.RescaleTime(first.end-first.firstPTS, base, avutil.Microseconds)
	}
	err := m.flush(nil)
	if m.removeFiles {
		err = errors.Join(err, m.remove())
	}
	return errors.Join(err, m.Site.Close())
}

// remove deletes all files of the stream.
func (m *muxer) remove() error {
	var err error
	files := []string{m.out.Address}
	for _, r := range m.representations {
		err = errors.Join(err, r.deleteSegments(len(r.segments)))
		files = append(files, m.directory+r.initFile)
		if m.playlists && r.container == mp4 {
			files = append(files, m.directory+r.playlistName())
		}
	}
	if m.masterWritten {
		files = append(files, m.directory+m.masterName)
	}
	for _, file := range files {
		err = errors.Join(err, m.Tolerate(m.Delete(file)))
	}
	return err
}
