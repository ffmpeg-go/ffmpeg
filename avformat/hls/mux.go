// Apple HTTP Live Streaming segmenter
// Copyright (c) 2012, Luca Barbato
// Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

package hls

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
	"github.com/avsuite-go/ffmpeg/internal/publish"
	"github.com/avsuite-go/ffmpeg/internal/strftime"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "hls", LongName: "Apple HTTP Live Streaming", Extensions: []string{"m3u8"},
			Options: avformat.OptionNames(new(muxOptions).read),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264, SubtitleCodec: avcodec.WebVTT,
		NoFile: true, GlobalHeader: true, NoDimensions: true, New: newMuxer,
	})
}

// muxFlags changes the files that the muxer writes. The option "hls_flags" sets it.
type muxFlags int

// These are the values of [muxFlags].
const (
	singleFile       muxFlags = 1 << iota // All segments are in one file.
	deleteSegments                        // Delete the files that are no longer in the playlist.
	roundDurations                        // Write the durations as integers.
	discontinueStart                      // The start of the playlist does not continue a different stream.
	omitEnd                               // Do not write the mark for the end of the stream.
	splitByTime                           // A segment can start with a frame that is not a key frame.
	appendList                            // Continue the playlist from the last run of the program.
	programDates                          // Write the date of each segment.
	indexInName                           // The name of a segment has a date and also the number of the segment.
	durationInName                        // As before, with the duration in microseconds.
	sizeInName                            // As before, with the size in bytes.
	temporaryFiles                        // Write a segment to a temporary file first.
	changeKeys                            // Read the file with the key again for each segment.
	independent                           // Tell the player that it can start at each segment.
	onlyKeyFrames                         // Tell the player that each frame is a key frame.
)

// muxFlagNames connects the flags with their names.
var muxFlagNames = map[string]muxFlags{
	"single_file": singleFile, "delete_segments": deleteSegments, "round_durations": roundDurations, "discont_start": discontinueStart,
	"omit_endlist": omitEnd, "split_by_time": splitByTime, "append_list": appendList, "program_date_time": programDates,
	"second_level_segment_index": indexInName, "second_level_segment_duration": durationInName, "second_level_segment_size": sizeInName,
	"temp_file": temporaryFiles, "periodic_rekey": changeKeys, "independent_segments": independent, "iframes_only": onlyKeyFrames,
}

// numberSource tells how to select the number of the first segment.
type numberSource int

// These are the values of [numberSource].
const (
	fromOption numberSource = iota
	fromSeconds
	fromDate
	fromMicroseconds
)

// usualInit is the usual name of the file with the header of MP4 segments.
const usualInit = "init.mp4"

// muxOptions has the options of the muxer. The times are in microseconds.
type muxOptions struct {
	publish.Site
	partOptions
	flags         muxFlags
	kind          m3u8.Kind
	start         int64 // The number of the first segment.
	source        numberSource
	length        int64 // The duration of a segment.
	startLength   int64 // The duration of the segments in the first playlist, or zero.
	listSize      int   // The largest number of segments in a playlist, or zero.
	threshold     int   // The number of files to keep after they are no longer in the playlist.
	cache         int
	base          string // The text before the name of each segment in the playlist.
	names         string // The pattern for the names of the segments.
	subtitleName  string // The pattern for the playlist of the subtitles.
	format        map[string]string
	limit         int64 // The largest size of a file, or zero.
	mp4           bool  // The segments are MP4 fragments. If not, they are MPEG transport streams.
	initName      string
	repeatInit    bool // Write the header file again after each segment.
	useDate       bool // The pattern for the names has the conversions of the function strftime.
	makeDirectory bool
	keys          keyOptions

	variants   string
	captions   string
	masterName string
	masterRate int // The number of segments between two versions of the master playlist, or zero.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (h *muxOptions) read(o *avutil.Options) {
	h.Site.Read(o, "http_user_agent")
	h.Set("headers", o.String("headers", ""))
	h.start = int64(o.Int("start_number", 0, 0, math.MaxInt64))
	h.source = avutil.Choice(o, "hls_start_number_source", fromOption, map[string]numberSource{
		"generic": fromOption, "epoch": fromSeconds, "datetime": fromDate, "epoch_us": fromMicroseconds,
	})
	h.length, h.startLength = max(o.Duration("hls_time", 2_000_000), 0), max(o.Duration("hls_init_time", 0), 0)
	h.listSize = o.Int("hls_list_size", 5, 0, math.MaxInt32)
	h.threshold = o.Int("hls_delete_threshold", 1, 1, math.MaxInt32)
	o.String("hls_vtt_options", "") // FFmpeg does not use it.
	h.cache = o.Int("hls_allow_cache", -1, math.MinInt32, math.MaxInt32)
	h.base, h.names = o.String("hls_base_url", ""), o.String("hls_segment_filename", "")
	h.subtitleName = o.String("hls_subtitle_path", "")
	h.format = o.Pairs("hls_segment_options")
	h.limit = int64(o.Int("hls_segment_size", 0, 0, math.MaxInt32))
	h.mp4 = avutil.Choice(o, "hls_segment_type", 0, map[string]int{"mpegts": 0, "fmp4": 1}) == 1
	h.initName, h.repeatInit = o.String("hls_fmp4_init_filename", usualInit), o.Bool("hls_fmp4_init_resend", false)
	h.useDate, h.makeDirectory = o.Bool("strftime", false), o.Bool("strftime_mkdir", false)
	h.flags = avutil.Flags(o, "hls_flags", 0, muxFlagNames)
	h.kind = avutil.Choice(o, "hls_playlist_type", m3u8.Live, map[string]m3u8.Kind{"event": m3u8.Event, "vod": m3u8.Fixed})
	h.keys.read(o)
	h.partOptions.read(o)
	h.variants, h.captions = o.String("var_stream_map", ""), o.String("cc_stream_map", "")
	h.masterName, h.masterRate = o.String("master_pl_name", ""), o.Int("master_pl_publish_rate", 0, 0, math.MaxUint32)
}

// has tells if the user gave a flag.
//
// Parameters:
//   - flag: the flag.
func (h *muxOptions) has(flag muxFlags) bool { return h.flags&flag != 0 }

// ranges tells if a file can have several segments.
func (h *muxOptions) ranges() bool { return h.has(singleFile) || h.limit > 0 }

// muxer divides the streams into segments and writes the playlists.
type muxer struct {
	muxOptions
	out           *avformat.Output
	feeds         []*feed
	captionGroups []captions
	routes        []route       // One entry for each stream of the output.
	site          *playerServer // The web server for the players, or nil.
	present       int64         // The present duration of a segment in microseconds.
	version       int           // The version of the playlists.
	key           key           // The key that the program made.

	hasDefault bool // The map of the variants tells which one is the default.
	hasVideo   bool // The map of the variants has video streams.

	master        string // The address of the master playlist, or empty.
	masterWritten bool
}

// route is the destination of the packets of a stream.
type route struct {
	*feed  // It is nil if no variant contains the stream.
	stream int
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, routes: make([]route, len(out.Streams))}
	m.muxOptions.read(options)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if m.Site.Start(out); m.UseMethod(http.MethodPut) {
		out.Warn("No HTTP method set, the muxer uses the method PUT.")
	}
	if err := m.parseMaps(); err != nil {
		return nil, err
	}
	if err := m.checkNames(); err != nil {
		return nil, err
	}
	if m.mp4 && m.limit > 0 {
		return nil, errors.New("the option hls_segment_size is not possible with MP4 segments")
	}
	if err := m.checkParts(); err != nil {
		return nil, err
	}
	m.selectStart()
	if m.has(splitByTime) && m.has(independent) {
		m.flags &^= independent // A segment can start without a key frame.
		m.out.Warn("'split_by_time' and 'independent_segments' cannot be enabled together. Disabling 'independent_segments' flag")
	}
	if m.present = m.length; m.startLength > 0 && m.listSize > 0 {
		m.present = m.startLength
	}
	for _, r := range m.feeds {
		if err := r.open(); err != nil {
			return nil, err
		}
	}
	for _, r := range m.feeds {
		m.findCodecs(r)
	}
	if m.server != "" {
		var err error
		target := time.Duration(m.largestDuration(1)) * time.Second
		if m.site, err = startSite(out.Access.Context, &m.partOptions, out.Address, target); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// Write writes a full file. Then the web server can send it.
//
// Parameters: refer to [publish.Site.Write].
func (m *muxer) Write(address string, safe bool, parts ...[]byte) error {
	err := m.Site.Write(address, safe, parts...)
	if err == nil && m.site != nil {
		m.site.add(address)
	}
	return err
}

// remove deletes a file.
//
// Parameters:
//   - address: the address of the file.
func (m *muxer) remove(address string) error {
	if m.site != nil {
		m.site.remove(address)
	}
	return m.Site.Delete(address)
}

// selectStart calculates the number of the first segment from the date, if the user wants this.
func (m *muxer) selectStart() {
	now := time.Now()
	switch m.source {
	case fromSeconds:
		m.start = now.Unix()
	case fromMicroseconds:
		m.start = now.UnixMicro()
	case fromDate:
		m.start, _ = strconv.ParseInt(strftime.Format("%Y%m%d%H%M%S", now), 10, 64)
	}
}

// findCodecs makes the list of the codecs for the master playlist. The list also has the first codec of the audio group.
//
// Parameters:
//   - r: the variant.
func (m *muxer) findCodecs(r *feed) {
	streams := make([]*avformat.Stream, 0, len(r.streams)+1)
	for _, s := range r.streams {
		if s.Type != avcodec.Subtitle {
			streams = append(streams, s)
		}
		if s.ID == avcodec.HEVC && s.Tag != avformat.MakeTag("hvc1") {
			m.out.Warn("Stream HEVC is not hvc1, you should use tag:v hvc1 to set it.")
		}
	}
	if r.videos > 0 && r.audioGroup != "" {
		for _, other := range m.audioGroup(r.audioGroup) {
			streams = append(streams, other.streams[0])
		}
	}
	for _, s := range streams {
		name := isom.CodecString(&s.Parameters, s.AverageRate)
		if name == "" {
			r.codecs = "" // An incomplete list is not permitted.
			return
		}
		if !strings.Contains(strings.ToLower(r.codecs), strings.ToLower(name)) {
			if r.codecs != "" {
				r.codecs += ","
			}
			r.codecs += name
		}
	}
}

// WriteHeader implements [avformat.Muxer]. The files start with the first packets.
func (m *muxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	to := m.routes[p.Stream]
	if to.feed == nil {
		return fmt.Errorf("no variant has stream %d", p.Stream)
	}
	return to.write(p, to.stream)
}

// WriteTrailer implements [avformat.Muxer]. It writes the last segments and the final playlists.
func (m *muxer) WriteTrailer() error {
	var err error
	for _, r := range m.feeds {
		err = errors.Join(err, r.finish())
	}
	if m.site != nil {
		err = errors.Join(err, m.site.Close())
		for _, r := range m.feeds {
			err = errors.Join(err, r.deleteParts(0))
		}
	}
	return errors.Join(err, m.Site.Close())
}
