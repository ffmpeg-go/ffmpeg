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

package hls

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// clockState tells if the ID3 tags of the segments give the times.
type clockState int

const (
	unknownClock clockState = iota
	noClock
	tagClock
)

// clockBase is the unit of the times in transport streams, and in the ID3 tags.
var clockBase = avutil.Rational{Num: 1, Den: 90000}

// playlist reads the segments of one media playlist. It has its own demuxer.
type playlist struct {
	media
	*demuxer
	address    string
	index      int
	start      *int64 // Refer to document.
	renditions []*rendition
	subtitles  bool
	broken     bool
	active     bool // The program reads the playlist.
	loaded     time.Time

	usedHint  span  // The program has the data of this hint.
	badHint   span  // The server did not have the data of this hint.
	firstPart int   // The part at which to start in the current segment.
	skipped   int64 // The duration of the parts before it, in microseconds.

	current int64 // The number of the segment that the demuxer reads.
	first   int64 // The number of the first segment that the program read, or -1.
	highest int64 // The largest number of a segment that the program waited for.
	waits   int   // The number of times that the program waited for this segment.

	source  source
	in      *avformat.Input    // It reads the format of the segments.
	streams []*avformat.Stream // The streams of the program for the streams of the segments.
	packet  avcodec.Packet
	waiting bool  // The packet has data.
	failure error // The error that stopped the playlist, or nil at its usual end.

	clock     clockState
	tagTime   int64 // The time in the last tag, in units of clockBase.
	tagOffset int64 // The duration since the tag, in the time base of the stream. It is negative if it is not known.
	tag       *id3.Tag
	setup     audioSetup

	offset     int64 // The difference between the first times of this playlist and of the first one, or avutil.NoTimestamp.
	seek       int64 // Discard the packets before this time, in microseconds, or avutil.NoTimestamp.
	seekFlags  avformat.SeekFlags
	seekStream int // The stream that must have a key frame at the new position, or -1.

	timedTags *avutil.Dict // The last metadata from the first stream with timed ID3 tags.
	timedID3  int          // The position of this stream, or -1.
}

// newPlaylist makes a playlist without contents.
//
// Parameters:
//   - d: the demuxer.
//   - address: the address of the playlist.
func newPlaylist(d *demuxer, address string) *playlist {
	pl := &playlist{
		demuxer: d, address: address, first: -1, tagTime: avutil.NoTimestamp, offset: avutil.NoTimestamp, seek: avutil.NoTimestamp,
		timedID3: -1,
	}
	pl.source.playlist = pl
	return pl
}

// warn sends a message to the user.
//
// Parameters:
//   - format, values: refer to [fmt.Sprintf].
func (d *demuxer) warn(format string, values ...any) { d.out.Warn(fmt.Sprintf(format, values...)) }

// interval returns the time after which the program can read a playlist again.
func (pl *playlist) interval() time.Duration {
	microseconds := pl.target
	if n := len(pl.segments); n > 0 {
		microseconds = pl.segments[n-1].duration
	}
	return time.Duration(microseconds) * time.Microsecond
}

// isNeeded tells if the user wants one of the streams.
func (pl *playlist) isNeeded() bool {
	if (pl.in == nil || len(pl.streams) == 0) && !pl.subtitles {
		return true // The streams are not known yet.
	}
	if !slices.ContainsFunc(pl.streams, func(s *avformat.Stream) bool { return s.Discard < avcodec.DiscardAll }) {
		return false
	}
	// All streams of a playlist are in the same programs.
	return slices.ContainsFunc(pl.out.ProgramsWith(pl.streams[0].Index), func(p *avformat.Program) bool {
		return p.Discard < avcodec.DiscardAll
	})
}

// goTo changes the current segment.
//
// Parameters:
//   - number: the number of the segment.
func (pl *playlist) goTo(number int64) { pl.current, pl.demuxer.number = number, number }

// await waits until the current segment is in the playlist. The error is io.EOF if this never occurs.
func (pl *playlist) await() error {
	if !pl.isNeeded() {
		return io.EOF
	}
	if pl.partTarget > 0 {
		return pl.awaitWithParts()
	}
	interval := pl.interval()
	for reloads := 0; ; reloads++ {
		if reloads >= pl.load.reloads {
			return io.EOF
		}
		if !pl.finished && time.Since(pl.loaded) >= interval {
			if err := pl.reload(); err != nil {
				pl.warn("Failed to reload playlist %d: %v", pl.index, err)
				return err
			}
			// If there are still no new segments, try again sooner.
			interval = time.Duration(pl.target) * time.Microsecond / 2
		}
		pl.skipExpired()
		switch {
		case pl.current > pl.highest:
			pl.highest, pl.waits = pl.current, 0
		case pl.current == pl.highest:
			if pl.waits++; pl.waits >= pl.load.holds {
				return io.EOF
			}
		default:
			pl.warn("The m3u8 list sequence may have been wrapped.")
		}
		if pl.current < pl.end() {
			return nil
		}
		if pl.finished || pl.subtitles {
			return io.EOF
		}
		select {
		case <-pl.load.Access.Context.Done():
			return pl.load.Access.Context.Err()
		case <-time.After(time.Until(pl.loaded.Add(interval))):
		}
	}
}

// skipExpired goes to the first segment of the playlist if the server removed the current one.
func (pl *playlist) skipExpired() {
	if pl.current < pl.sequence {
		pl.warn("skipping %d segments ahead, expired from playlists", pl.sequence-pl.current)
		pl.current, pl.firstPart = pl.sequence, 0
	}
}

// reload reads the playlist again.
func (pl *playlist) reload() error { return pl.reloadFrom(pl.address) }

// reloadFrom reads the playlist again.
//
// Parameters:
//   - address: the address of the playlist. It can contain requests for the server.
func (pl *playlist) reloadFrom(address string) error {
	started := time.Now()
	document, err := pl.load.readPlaylist(address, true)
	if err == nil {
		err = pl.replace(document)
	} else if errors.Is(err, errMixed) {
		pl.segments = nil // The file is a master playlist now. After other errors, the program continues with the old segments.
	}
	pl.loaded = started
	return err
}

// replace gives the playlist its new contents.
//
// Parameters:
//   - document: the contents of the file.
func (pl *playlist) replace(document *document) error {
	var format *avformat.DemuxerDescriptor
	if pl.in != nil {
		format = pl.in.Format
	}
	for i := range document.media.segments {
		if err := pl.load.check(document.media.segments[i].address, format); err != nil {
			return err
		}
	}
	if !pl.load.lowLatency || pl.subtitles || document.media.finished {
		document.media.delivery = delivery{}
	}
	if s := document.media.incomplete; s != nil {
		for i := range s.parts {
			if err := pl.load.check(s.parts[i].address, format); err != nil {
				return err
			}
		}
	}
	if hint := document.media.hint; hint != nil {
		if err := pl.load.check(hint.address, format); err != nil {
			return err
		}
	}
	old := pl.media
	pl.media = *document.media
	if document.start != nil && !pl.masterStart {
		pl.start = document.start
	}
	switch {
	case len(old.segments) == 0:
	case pl.sequence > old.sequence && pl.demuxer.firstTime != avutil.NoTimestamp && pl.firstPlaylist == pl:
		pl.demuxer.firstTime += old.duration(pl.sequence - old.sequence) // The start of the list moved.
	case pl.sequence < old.sequence:
		pl.warn("Media sequence changed unexpectedly: %d -> %d", old.sequence, pl.sequence)
	}
	pl.updateDuration()
	return nil
}

// openStreams finds the format of the segments, and adds their streams to the output of the demuxer.
func (pl *playlist) openStreams() error {
	var err error
	if pl.subtitles {
		err = pl.openInput(avformat.NewMemoryResource([]byte("WEBVTT\n")), nil, map[string]string{}, true)
	} else {
		err = pl.openSegments()
	}
	if err != nil {
		return err
	}
	pl.addStreams()
	if len(pl.streams) > 0 {
		pl.in.Metadata.All()(func(key, value string) bool { pl.streams[0].Metadata.Set(key, value); return true })
	}
	pl.describeRenditions()
	if pl.subtitles {
		// Each segment is a full file. The program opens them only after the user selects the stream.
		pl.in, pl.active = nil, false
		for _, s := range pl.streams {
			s.Discard = avcodec.DiscardAll
		}
	}
	return nil
}

// openSegments finds the format of the segments and reads their header.
func (pl *playlist) openSegments() error {
	isAudio := len(pl.renditions) > 0 && pl.renditions[0].kind == avcodec.Audio
	framesEncrypted := pl.at(pl.current).method == encryptedFrames
	if framesEncrypted && isAudio {
		pl.source.peek(1) // The tag at the start of the segment has the format.
	}
	var format *avformat.DemuxerDescriptor
	name := pl.segments[0].address
	if framesEncrypted && pl.clock != noClock && pl.setup.id != "" {
		var err error
		if format, err = avformat.DemuxerByName(string(pl.setup.id)); err != nil {
			return err
		}
	} else {
		if format, _ = avformat.DetectFormat(name, "", avformat.UsualProbeSize, pl.source.peek, pl.out.Warn); format == nil {
			return cmp.Or(pl.load.Access.Context.Err(), fmt.Errorf("the first segment %s: %w: %w", name, errUnknownFormat, avutil.ErrInvalidData))
		}
		for i := range pl.segments {
			if err := pl.load.check(pl.segments[i].address, format); err != nil {
				return err
			}
		}
	}
	options := maps.Clone(pl.load.format)
	if options == nil {
		options = map[string]string{}
	}
	if s := pl.at(pl.current); framesEncrypted && s != nil && format.HasOption("decryption_key") {
		key, err := pl.load.key(s.protection.address)
		if err != nil {
			return err
		}
		options["decryption_key"] = fmt.Sprintf("%x", key)
	}
	// The durations of the packets are necessary to calculate the times after a tag.
	analyze := pl.clock != noClock || isAudio
	if framesEncrypted && len(pl.setup.data) > 0 {
		analyze = false // The search for the information cannot read encrypted frames.
	}
	return pl.openInput(&pl.source, format, options, !analyze)
}

// openInput starts the demuxer for the format of the segments.
//
// Parameters:
//   - resource: the data.
//   - format: the format, or nil to find it.
//   - options: the options of the format.
//   - headerOnly: refer to [avformat.InputOptions].
func (pl *playlist) openInput(resource avformat.Resource, format *avformat.DemuxerDescriptor, options map[string]string, headerOnly bool) error {
	hints := map[string]string{"analyzeduration": "4000000"}
	for _, name := range []string{"analyzeduration", "probesize", "fflags"} {
		if value, given := pl.load.Access.Options[name]; given {
			hints[name] = value
		}
	}
	name := pl.segments[0].address
	if s := pl.at(pl.current); pl.subtitles && s != nil {
		name = s.address
	}
	in, err := avformat.NewInput(resource, name, avformat.InputOptions{
		Context: pl.load.Access.Context, Format: format, Private: options, Hints: hints, Warn: pl.out.Warn,
		HeaderOnly: headerOnly, Contained: true, Prepare: pl.applyTag,
	})
	if err != nil {
		return err
	}
	pl.in = in
	return nil
}

// packedAudio lists the formats of the segments that have no container.
var packedAudio = []string{"aac", "ac3", "eac3", "mp3"}

// applyTag adds the contents of the first tag to a new input. The source removed the tag from the data.
//
// Parameters:
//   - in: the input.
func (pl *playlist) applyTag(in *avformat.Input) error {
	if len(in.Streams) == 1 && pl.setup.id != "" {
		if err := pl.setup.apply(in.Streams[0]); err != nil {
			return err
		}
	}
	if pl.tag == nil {
		return nil
	}
	in.Metadata.Merge(&pl.tag.Metadata)
	if len(in.Streams) != 1 || !slices.Contains(packedAudio, in.Format.Name) {
		pl.tag.AddPrivates(&in.Metadata)
		return nil
	}
	pl.tag.Apply(in)
	for _, s := range in.Streams[1:] {
		p := s.Picture.Share()
		p.Stream = s.Index
		in.QueuePacket(p)
	}
	return nil
}

// These are the owners of the private data that a tag can contain.
const (
	clockOwner = "com.apple.streaming.transportStreamTimestamp"
	setupOwner = "com.apple.streaming.audioDescription"
)

// useTags reads the tags at the start of a segment.
//
// Parameters:
//   - data: the tags.
func (pl *playlist) useTags(data []byte) {
	tag := id3.Read(&avformat.Input{Reader: avformat.NewMemoryReader(data), Warn: pl.out.Warn}, "ID3")
	for _, private := range tag.Privates {
		switch {
		case len(private.Data) == 8 && strings.EqualFold(private.Owner, clockOwner):
			if t := binary.BigEndian.Uint64(private.Data); t < 1<<33 {
				pl.tagTime, pl.tagOffset, pl.clock = int64(t), 0, tagClock
			} else {
				pl.warn("Invalid HLS ID3 audio timestamp %d", t)
			}
		case strings.EqualFold(private.Owner, setupOwner):
			pl.setup.read(private.Data)
		}
	}
	if pl.tag == nil {
		pl.tag = tag
		return
	}
	for key, value := range tag.Metadata.All() {
		if old, _ := pl.tag.Metadata.GetExact(key); old != value {
			pl.warn("Changing ID3 metadata in HLS audio elementary stream is not supported")
			pl.tag.Metadata.Set(key, value) // Give the message only one time for each change.
			return
		}
	}
}

// addStreams adds the new streams of the segments to the output of the demuxer.
func (pl *playlist) addStreams() {
	for i := len(pl.streams); i < len(pl.in.Streams); i++ {
		from := pl.in.Streams[i]
		s := pl.out.AddStream(avcodec.Parameters{}, clockBase)
		s.Code = pl.index
		pl.streams = append(pl.streams, s)
		pl.addToPrograms(s)
		pl.copyParameters(s, from)
		if pl.demuxer.firstTime != avutil.NoTimestamp {
			s.Start = avutil.RescaleTime(pl.demuxer.firstTime+pl.startDistance, avutil.Microseconds, s.TimeBase)
		}
		if from.ID == timedID3 {
			if pl.timedID3 < 0 {
				pl.timedID3 = i
			} else {
				pl.warn("Playlist has multiple timed ID3 streams; only stream %d will be used for metadata propagation", pl.timedID3)
			}
		}
	}
}

// timedID3 is the codec for metadata that changes during the stream.
const timedID3 avcodec.ID = "timed_id3"

// copyParameters gives a stream the format of the stream in the segments.
//
// Parameters:
//   - to: the stream of the output.
//   - from: the stream of the segments.
func (pl *playlist) copyParameters(to, from *avformat.Stream) {
	to.Parameters = from.Parameters
	if pl.clock != noClock {
		to.SetTimeBase(33, 1, 90000)
	} else {
		to.SetTimeBase(from.WrapBits, int64(from.TimeBase.Num), int64(from.TimeBase.Den))
	}
	to.Disposition |= from.Disposition
	for key, value := range from.Metadata.All() {
		to.Metadata.Set(key, value)
	}
	to.Changed()
}

// addToPrograms adds a stream to the program of each variant that contains the playlist.
//
// Parameters:
//   - s: the stream.
func (pl *playlist) addToPrograms(s *avformat.Stream) {
	rates := map[int]bool{}
	for i, v := range pl.variants {
		if slices.Contains(v.playlists, pl) {
			pl.out.AddToProgram(i, s.Index)
			rates[v.bandwidth] = true
		}
	}
	for rate := range rates {
		if len(rates) == 1 {
			s.Metadata.Set("variant_bitrate", fmt.Sprint(rate))
		}
	}
}

// describeRenditions adds the language and the name of each rendition to the streams.
func (pl *playlist) describeRenditions() {
	for _, kind := range []avcodec.MediaType{avcodec.Audio, avcodec.Video, avcodec.Subtitle} {
		i := slices.IndexFunc(pl.streams, func(s *avformat.Stream) bool { return s.Type == kind })
		if i < 0 {
			continue
		}
		// As in FFmpeg, the first stream of a type gets the information of all renditions.
		s := pl.streams[i]
		for _, r := range pl.renditions {
			if r.kind != kind {
				continue
			}
			if r.language != "" {
				s.Metadata.Set("language", r.language)
			}
			if r.name != "" {
				s.Metadata.Set("comment", r.name)
			}
			s.Disposition |= r.disposition
		}
	}
}

// timeBase returns the unit of the times of the packet that waits.
func (pl *playlist) timeBase() avutil.Rational {
	if pl.clock != noClock {
		return clockBase
	}
	return pl.in.Streams[pl.packet.Stream].TimeBase
}

// readPacket reads the next packet of the segments.
func (pl *playlist) readPacket() error {
	if !pl.subtitles {
		return pl.in.ReadPacket(&pl.packet)
	}
	for {
		if err := pl.await(); err != nil {
			return err
		}
		if pl.in == nil {
			file, err := pl.load.openPart(&pl.at(pl.current).span, pl.source.requestEnd(pl.current))
			if err != nil {
				return err
			}
			pl.source.open = file
			if pl.first < 0 {
				pl.first = pl.current
			}
			format, err := avformat.DemuxerByName("webvtt")
			if err == nil {
				err = pl.openInput(file, format, maps.Clone(pl.load.format), true)
			}
			if err != nil {
				pl.source.Close()
				return err
			}
		}
		if err := pl.in.ReadPacket(&pl.packet); err == nil {
			return nil
		}
		pl.closeSubtitles()
		pl.goTo(pl.current + 1)
	}
}

// closeSubtitles closes the file of a subtitle segment.
func (pl *playlist) closeSubtitles() {
	pl.source.Close()
	pl.in = nil
}

// setTagTimes calculates the times of a packet from the tag at the start of the segment.
func (pl *playlist) setTagTimes() {
	p, base := &pl.packet, pl.in.Streams[pl.packet.Stream].TimeBase
	p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
	if pl.tagOffset >= 0 {
		p.DTS = avutil.AddSaturated(pl.tagTime, avutil.RescaleTime(pl.tagOffset, base, clockBase))
		if pl.tagOffset = avutil.AddSaturated(pl.tagOffset, p.Duration); p.Duration == 0 {
			pl.tagOffset = -1
		}
	}
	if p.Duration != 0 {
		p.Duration = avutil.RescaleTime(p.Duration, base, clockBase)
	}
}

// fill reads packets until one waits for the user. The playlist can also end.
func (pl *playlist) fill() error {
	for {
		if err := pl.readPacket(); err != nil {
			pl.packet.Release()
			if pl.failure = nil; err != io.EOF {
				pl.failure = err
			}
			return pl.load.Access.Context.Err() // The other playlists can continue.
		}
		if pl.clock == tagClock && pl.packet.Stream == 0 {
			pl.setTagTimes() // The other streams are pictures.
		}
		pl.findOffset()
		if s := pl.at(pl.current); s != nil && s.method == encryptedFrames && !pl.in.Format.HasOption("decryption_key") {
			if err := pl.decrypt(&s.protection); err != nil {
				pl.warn("The packet has incorrect encrypted data: %v", err)
			}
		}
		if pl.isWanted() {
			pl.waiting = true
			return nil
		}
		pl.packet.Release()
	}
}

// isWanted tells if a packet is after the time of the last seek operation.
func (pl *playlist) isWanted() bool {
	p := &pl.packet
	if pl.seek == avutil.NoTimestamp {
		return true
	}
	if pl.seekStream >= 0 && pl.seekStream != p.Stream {
		return false
	}
	if p.DTS != avutil.NoTimestamp {
		time := avutil.RescaleTimeRounded(p.DTS, pl.timeBase(), avutil.Microseconds, avutil.RoundDown)
		if time < pl.seek || pl.seekFlags&avformat.SeekAny == 0 && !p.Key {
			return false
		}
	}
	pl.seek = avutil.NoTimestamp
	return true
}

// findOffset compares the first times of the playlist with those of the first playlist. The program needs the time at the start
// of the list to find a segment for a time.
func (pl *playlist) findOffset() {
	d, p := pl.demuxer, &pl.packet
	refines := !d.firstLocked && d.firstPlaylist == pl && pl.current <= pl.first+1
	if p.DTS == avutil.NoTimestamp || pl.offset != avutil.NoTimestamp && !refines {
		return
	}
	time := p.PTS
	if time == avutil.NoTimestamp {
		time = p.DTS
	}
	time = avutil.RescaleTime(time, pl.timeBase(), avutil.Microseconds)
	before := pl.duration(pl.first-pl.sequence) + pl.skipped
	time = avutil.AddSaturated(time, -before)
	changed := false
	if d.firstTime == avutil.NoTimestamp {
		d.firstTime, d.firstPlaylist, changed = time, pl, true
		if pl.partTarget > 0 && pl.load.liveEdge {
			// In FFmpeg, a live stream starts at the first segment of the list. Then the option -t gives a file that is too short.
			d.startDistance = before
		}
	} else if earlier := avutil.AddSaturated(d.firstTime, -time); d.firstPlaylist == pl && earlier > 0 && earlier <= pl.target {
		// A different stream in the segment starts before the stream with the first packet.
		d.firstTime, changed = time, true
		for _, other := range d.playlists {
			if other.offset != avutil.NoTimestamp {
				other.offset = avutil.AddSaturated(other.offset, earlier)
			}
		}
	}
	if pl.offset == avutil.NoTimestamp {
		pl.offset = avutil.AddSaturated(time, -d.firstTime)
	}
	if changed {
		for _, s := range d.out.Streams {
			s.Start = avutil.RescaleTime(d.firstTime+d.startDistance, avutil.Microseconds, s.TimeBase)
		}
	}
}

// isBefore tells if the packet of the playlist comes before the packet of a different one. The times can start at zero again.
//
// Parameters:
//   - other: the other playlist.
func (pl *playlist) isBefore(other *playlist) bool {
	a, b := pl.packet.DTS, other.packet.DTS
	if a == avutil.NoTimestamp || b == avutil.NoTimestamp {
		return a == avutil.NoTimestamp
	}
	const wrap = 1 << 33
	difference := avutil.RescaleTime(a, pl.timeBase(), clockBase) - avutil.RescaleTime(b, other.timeBase(), clockBase)
	return difference&(wrap-1) > wrap/2
}

// close releases the data of the playlist.
func (pl *playlist) close() {
	pl.packet.Release()
	pl.waiting = false
	if pl.in != nil {
		pl.in.Close()
	}
	pl.source.Close()
}
