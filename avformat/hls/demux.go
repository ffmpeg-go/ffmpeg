// Apple HTTP Live Streaming demuxer
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

// Package hls reads and writes streams for HTTP Live Streaming. A playlist lists the segments of a stream, and a master playlist lists the
// playlists for different qualities and languages.
package hls

import (
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "hls", LongName: "Apple HTTP Live Streaming", Options: avformat.OptionNames(new(options).read),
		},
		Probe: probe, Accepts: accepts, NoGenericSeek: true, Discontinuous: true, NoByteSeek: true, ShowCodes: true, Open: open,
	})
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	text := string(start)
	if !strings.HasPrefix(text, "#EXTM3U") {
		return 0
	}
	for _, tag := range []string{"#EXT-X-STREAM-INF:", "#EXT-X-TARGETDURATION:", "#EXT-X-MEDIA-SEQUENCE:"} {
		if strings.Contains(text, tag) {
			return avformat.ProbeScoreMax
		}
	}
	return 0
}

// contentTypes lists the content types of playlists. Only the first two are in the standard.
var contentTypes = []string{"application/vnd.apple.mpegurl", "audio/mpegurl", "audio/x-mpegurl", "application/x-mpegurl"}

// accepts tells if a file is a playlist. Other files with the same contents can be an attack: they then send the files of the
// computer to a server.
//
// Parameters:
//   - name: the address.
//   - contentType: the content type from the server, or empty.
func accepts(name, contentType string) bool {
	return matches(name, "m3u8,m3u") != 0 ||
		slices.ContainsFunc(contentTypes, func(t string) bool { return strings.EqualFold(t, contentType) })
}

// options has the options of the demuxer.
type options struct {
	liveStart         int  // The number of the first segment of a live stream. A negative value counts from the end.
	lowLatency        bool // Read the parts of a segment before the segment is complete.
	liveEdge          bool // Start as near to the end of a stream with parts as the server permits.
	preferStart       bool // The start in the playlist has priority over liveStart.
	extensions        string
	segmentExtensions string
	picky             bool
	reloads           int // The largest number of attempts to get a new segment.
	holds             int // The largest number of times that the program reads a playlist without new segments.
	persistent        bool
	ahead             bool // Ask for the next segment early.
	seekable          int
	format            map[string]string // The options for the format of the segments.
	retries           int               // The number of new attempts to open a segment.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (h *options) read(o *avutil.Options) {
	h.liveStart, h.preferStart = o.Int("live_start_index", -3, math.MinInt32, math.MaxInt32), o.Bool("prefer_x_start", false)
	h.lowLatency = o.Bool("low_latency", true)
	h.liveEdge = o.String("live_start_index", "") == ""
	h.extensions = o.String("allowed_extensions", usualExtensions)
	h.segmentExtensions = o.String("allowed_segment_extensions", segmentExtensions)
	h.picky = o.Bool("extension_picky", true)
	h.reloads = o.Int("max_reload", 100, 0, math.MaxInt32)
	h.holds = o.Int("m3u8_hold_counters", 1000, 0, math.MaxInt32)
	h.persistent, h.ahead = o.Bool("http_persistent", true), o.AutoBool("http_multiple") != 0
	h.seekable = o.AutoBool("http_seekable")
	h.format = o.Pairs("seg_format_options")
	h.retries = o.Int("seg_max_retry", 0, 0, math.MaxInt32)
}

// quality is a variant with its playlists. The first playlist is the main one.
type quality struct {
	variant
	playlists []*playlist
}

// demuxer reads all playlists of a stream, and puts their packets in order.
type demuxer struct {
	out       *avformat.Input
	load      *loader
	variants  []*quality
	playlists []*playlist

	masterStart   bool // The master playlist gives the start for all playlists.
	started       bool // The user read a packet.
	number        int64
	time          int64 // The time of the last packet in microseconds, or avutil.NoTimestamp.
	firstTime     int64 // The time at the start of the first playlist in microseconds, or avutil.NoTimestamp.
	firstPlaylist *playlist
	startDistance int64 // The time from firstTime to the first packet in microseconds, if the program started at the end of a stream with parts.
	firstLocked   bool  // A seek operation used the first time. Thus it must not change.
}

// open reads the playlists and the start of the first segments.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, o *avutil.Options) (avformat.Demuxer, error) {
	settings := &options{}
	settings.read(o)
	d := &demuxer{out: in, load: newLoader(in, settings), time: avutil.NoTimestamp, firstTime: avutil.NoTimestamp}
	started := time.Now()
	document, err := d.load.parsePlaylist(fetch.Rest{Reader: in.Reader}, in.Address, in.Reader.Resource(), false)
	if err != nil {
		return nil, err
	}
	d.masterStart = document.start != nil && document.media == nil
	d.addPlaylists(document, started)
	if len(d.playlists) == 0 {
		in.Warn("Empty playlist")
		return nil, io.EOF
	}
	if err := d.openPlaylists(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// playlist returns the playlist with an address. Different variants and renditions can have the same playlist.
//
// Parameters:
//   - address: the address.
func (d *demuxer) playlist(address string) *playlist {
	if i := slices.IndexFunc(d.playlists, func(pl *playlist) bool { return pl.address == address }); i >= 0 {
		return d.playlists[i]
	}
	pl := newPlaylist(d, address)
	pl.index = len(d.playlists)
	d.playlists = append(d.playlists, pl)
	return pl
}

// addPlaylists makes the playlists and their relations.
//
// Parameters:
//   - file: the contents of the first file.
//   - started: the time at which the program opened the file.
func (d *demuxer) addPlaylists(file *document, started time.Time) {
	groups := map[string][]*playlist{}    // The playlists of the renditions.
	included := map[string][]*rendition{} // The renditions in the main playlist of a variant.
	groupKey := func(kind avcodec.MediaType, name string) string { return kind.String() + ":" + name }

	for _, address := range file.playlists {
		d.playlist(address) // The order of the playlists is also the order of the streams.
	}
	for _, v := range file.variants {
		d.variants = append(d.variants, &quality{v, []*playlist{d.playlist(v.address)}})
	}
	if file.media != nil {
		address := fetch.Location(d.out.Reader.Resource(), d.out.Address)
		pl := d.playlist(address)
		pl.media, pl.loaded, pl.start = *file.media, started, file.start
		d.variants = append(d.variants, &quality{variant{address: address}, []*playlist{pl}})
	}
	for i := range file.renditions {
		r := &file.renditions[i]
		key := groupKey(r.kind, r.group)
		if r.address == "" {
			included[key] = append(included[key], r)
			continue
		}
		pl := d.playlist(r.address)
		pl.renditions = append(pl.renditions, r)
		if r.kind == avcodec.Subtitle {
			pl.subtitles, pl.clock = true, noClock
		}
		groups[key] = append(groups[key], pl)
	}
	for _, v := range d.variants {
		for _, kind := range []avcodec.MediaType{avcodec.Audio, avcodec.Video, avcodec.Subtitle} {
			name := v.group(kind)
			if name == "" {
				continue
			}
			for _, pl := range groups[groupKey(kind, name)] {
				if !slices.Contains(v.playlists, pl) {
					v.playlists = append(v.playlists, pl)
				}
			}
			for _, r := range included[groupKey(kind, name)] {
				if main := v.playlists[0]; !slices.Contains(main.renditions, r) {
					main.renditions = append(main.renditions, r)
				}
			}
		}
	}
	if d.masterStart {
		for _, pl := range d.playlists {
			pl.start = file.start
		}
	}
}

// openPlaylists reads the playlists that the program does not have yet, and opens their first segments.
func (d *demuxer) openPlaylists() error {
	if len(d.playlists) > 1 || len(d.playlists[0].segments) == 0 {
		for _, pl := range d.playlists {
			if err := pl.reload(); err != nil {
				if len(d.playlists) == 1 {
					return err
				}
				d.warn("Failed to read the playlist %s: %v", pl.address, err)
				pl.broken = true
			}
		}
	} else if err := d.playlists[0].replace(&document{media: &d.playlists[0].media}); err != nil {
		return err
	}
	for i, v := range d.variants {
		d.out.AddProgram(i).Metadata.Set("variant_bitrate", strconv.Itoa(v.bandwidth))
	}
	d.updateDuration()

	highest := int64(0)
	for _, pl := range d.playlists {
		if len(pl.segments) == 0 {
			d.warn("Empty segment [%s]", pl.address)
			pl.broken = true
			continue
		}
		pl.current = pl.startSegment()
		highest = max(highest, pl.current)
	}
	d.alignParts()
	for _, pl := range d.playlists {
		if len(pl.segments) == 0 {
			continue
		}
		// The server can add a segment to one playlist before the others. All streams must start at the same time.
		if !pl.finished && pl.partTarget == 0 && pl.current == highest-1 && highest < pl.end() {
			pl.current = highest
		}
		pl.active = true
		if err := pl.openStreams(); err != nil {
			return err
		}
	}
	d.updateNoHeader()
	return nil
}

// alignParts lets all playlists with parts start at approximately the same time. A part of a video playlist must have a key frame, but each
// part of a sound is a possible start.
func (d *demuxer) alignParts() {
	if !d.load.liveEdge {
		return
	}
	longest := int64(0)
	for range 2 {
		for _, pl := range d.playlists {
			if pl.partTarget > 0 && len(pl.segments) > 0 {
				longest = max(longest, pl.startNearEnd(longest))
			}
		}
	}
}

// updateDuration sets the duration of the stream if the first playlist has all segments from the start.
func (d *demuxer) updateDuration() {
	if main := d.variants[0].playlists[0]; main.finished || main.growth == event {
		d.out.SetDuration(main.duration(int64(len(main.segments))))
	}
}

// updateNoHeader tells the program if the segments can still get new streams.
func (d *demuxer) updateNoHeader() {
	d.out.NoHeader = slices.ContainsFunc(d.playlists, func(pl *playlist) bool { return pl.in != nil && pl.in.NoHeader })
}

// selectPlaylists starts and stops playlists after the user changed the selection of streams.
func (d *demuxer) selectPlaylists() {
	for _, pl := range d.playlists {
		if pl.broken {
			continue
		}
		needed := pl.isNeeded()
		switch {
		case needed && !pl.active:
			pl.active, pl.first, pl.skipped = true, -1, 0
			pl.current = pl.startSegment()
			if d.time != avutil.NoTimestamp {
				pl.seek, pl.seekFlags, pl.seekStream = d.time, avformat.SeekAny, -1
				if pl.offset != avutil.NoTimestamp {
					pl.seek = avutil.AddSaturated(pl.seek, pl.offset)
				}
			}
		case !d.started && !needed && pl.active:
			pl.active = false
			if pl.source.Close(); pl.subtitles {
				pl.closeSubtitles()
			}
		}
	}
	d.started = true
}

// ReadPacket implements [avformat.Demuxer]. It returns the packet with the lowest decoding time.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	d.selectPlaylists()
	var next *playlist
	for _, pl := range d.playlists {
		if pl.active && !pl.waiting && !pl.broken {
			if err := pl.fill(); err != nil {
				return err
			}
		}
		if pl.waiting && (next == nil || pl.isBefore(next)) {
			next = pl
		}
	}
	if next == nil {
		for _, pl := range d.playlists {
			if pl.failure != nil {
				return pl.failure
			}
		}
		return io.EOF
	}
	next.give(p)
	return nil
}

// give moves the packet that waits to the user, and updates its stream.
//
// Parameters:
//   - p: the packet of the user.
func (pl *playlist) give(p *avcodec.Packet) {
	pl.addStreams()
	if pl.in.MetadataUpdated && len(pl.streams) > 0 {
		pl.in.MetadataUpdated = false
		pl.updateMetadata(pl.streams[0], &pl.in.Metadata)
	}
	pl.updateNoHeader()
	i := pl.packet.Stream
	from, to := pl.in.Streams[i], pl.streams[i]
	if i == pl.timedID3 && from.MetadataUpdated {
		from.MetadataUpdated = false
		// A server can repeat the metadata in each segment. This is not a change.
		if pl.timedTags == nil || !slices.Equal(tagsOf(pl.timedTags), tagsOf(&from.Metadata)) {
			pl.timedTags = &avutil.Dict{}
			pl.timedTags.Merge(&from.Metadata)
			pl.updateMetadata(to, &from.Metadata)
		}
	}
	if base := pl.timeBase(); pl.packet.DTS != avutil.NoTimestamp {
		pl.time = avutil.RescaleTime(pl.packet.DTS, base, avutil.Microseconds)
	}
	*p, pl.packet, pl.waiting = pl.packet, avcodec.Packet{}, false
	p.Stream = to.Index
	if from.ID != to.ID {
		pl.copyParameters(to, from) // The demuxer found the codec from the data.
	}
}

// updateMetadata changes the metadata of a stream during the stream.
//
// Parameters:
//   - s: the stream.
//   - tags: the new metadata.
func (pl *playlist) updateMetadata(s *avformat.Stream, tags *avutil.Dict) {
	for key, value := range tags.All() {
		s.Metadata.Set(key, value)
	}
	s.MetadataUpdated = true
}

// tagsOf returns the metadata in a form that the program can compare.
//
// Parameters:
//   - d: the metadata.
func tagsOf(d *avutil.Dict) (tags [][2]string) {
	for key, value := range d.All() {
		tags = append(tags, [2]string{key, value})
	}
	return tags
}

// Close closes the segments and the connections.
func (d *demuxer) Close() error {
	for _, pl := range d.playlists {
		pl.close()
	}
	return d.load.Close()
}
