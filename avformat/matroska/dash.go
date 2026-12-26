// WebM DASH manifest demuxer
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "webm_dash_manifest", LongName: "WebM DASH Manifest", Options: []string{"live", "bandwidth"},
		},
		Open: openManifest,
	})
}

// These are the names of the metadata that the demuxer gives to the muxer for the manifest.
const (
	manifestInitialization  = "webm_dash_manifest_initialization_range"
	manifestCuesStart       = "webm_dash_manifest_cues_start"
	manifestCuesEnd         = "webm_dash_manifest_cues_end"
	manifestFileName        = "webm_dash_manifest_file_name"
	manifestBandwidth       = "webm_dash_manifest_bandwidth"
	manifestDuration        = "webm_dash_manifest_duration"
	manifestClusterKeyframe = "webm_dash_manifest_cluster_keyframe"
	manifestCueTimestamps   = "webm_dash_manifest_cue_timestamps"
	manifestTrackNumber     = "webm_dash_manifest_track_number"
)

// manifestDemuxer reads only the properties of a WebM file that are necessary for a manifest. It gives no packets.
type manifestDemuxer struct{ *demuxer }

// openManifest reads the header and the index of a file.
//
// Parameters:
//   - in: the input.
//   - options: the options "live" and "bandwidth".
func openManifest(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	live, bandwidth := options.Bool("live", false), options.Int("bandwidth", 0, 0, math.MaxInt32)
	d, err := open(in, live)
	if err != nil {
		return nil, fmt.Errorf("failed to read file headers: %w", err)
	}
	if len(d.file.Tracks.Entries) == 0 || len(in.Streams) == 0 {
		return nil, fmt.Errorf("no track found: %w", avutil.ErrInvalidData)
	}
	metadata := &in.Streams[0].Metadata
	set := func(key string, value int64) { metadata.Set(key, strconv.FormatInt(value, 10)) }
	initialization := in.Reader.Tell() - 5 // The reader is after the number of the first cluster.
	if !live {
		metadata.Set(manifestDuration, strconv.FormatFloat(d.file.Info.Duration, 'g', 6, 64))
		set(manifestInitialization, initialization)
	}
	metadata.Set(manifestFileName, in.Address[strings.LastIndexByte(in.Address, '/')+1:])
	set(manifestTrackNumber, int64(d.file.Tracks.Entries[0].Number))
	if !live {
		if err := d.describeCues(initialization, set); err != nil {
			return nil, fmt.Errorf("error parsing cues: %w", err)
		}
	}
	if bandwidth > 0 {
		set(manifestBandwidth, int64(bandwidth))
	}
	return &manifestDemuxer{d}, nil
}

// ReadPacket implements [avformat.Demuxer]. There are no packets.
func (d *manifestDemuxer) ReadPacket(*avcodec.Packet) error { return io.EOF }

// describeCues sets the metadata that comes from the index of the file.
//
// Parameters:
//   - initialization: the last byte of the header.
//   - set: the function that sets a value.
func (d *demuxer) describeCues(initialization int64, set func(key string, value int64)) error {
	damaged := fmt.Errorf("the file has no correct index: %w", avutil.ErrInvalidData)
	start := int64(-1)
	for _, e := range d.file.SeekHead.Entries {
		if e.ID == idCues {
			start = int64(e.Position) + d.segmentStart
			break
		}
	}
	if start < 0 {
		return damaged
	}
	// Read the size of the index.
	r := d.in.Reader
	before := r.Tell()
	if err := r.SeekTo(start); err != nil {
		return err
	}
	id, _, err := d.number(4, false)
	if err != nil || id != idCues&0xFFFFFFF {
		return damaged
	}
	length, size, err := d.length()
	if err != nil {
		return err
	}
	if err := r.SeekTo(before); err != nil {
		return err
	}
	d.readCues()
	s := d.in.Streams[0]
	if len(s.Entries) == 0 {
		return damaged
	}
	set(manifestCuesStart, start)
	set(manifestCuesEnd, start+4+int64(size)+int64(length)-1)
	if start <= initialization {
		set(manifestInitialization, start-1) // The header does not include the index.
	}
	info := &d.file.Info
	cues := cueList{
		entries: s.Entries, start: start, segment: d.segmentStart,
		scale: int64(info.TimeScale), duration: info.Duration, total: info.Duration * float64(info.TimeScale),
	}
	bandwidth := cues.bandwidth()
	if bandwidth < 0 {
		return damaged
	}
	set(manifestBandwidth, bandwidth)
	aligned := int64(0)
	if d.startWithKeyFrames(s) {
		aligned = 1
	}
	set(manifestClusterKeyframe, aligned)
	// The muxer uses the times to find if the streams have the same segments.
	times := make([]string, len(s.Entries))
	for i, e := range s.Entries {
		times[i] = strconv.FormatInt(e.Time, 10)
	}
	s.Metadata.Set(manifestCueTimestamps, strings.Join(times, ","))
	return nil
}

// startWithKeyFrames tells if all clusters start with a key frame.
//
// Parameters:
//   - s: the stream.
func (d *demuxer) startWithKeyFrames(s *avformat.Stream) bool {
	i := s.Entries.Search(0, 0)
	if i < 0 {
		return false
	}
	r, id, before := d.in.Reader, d.id, d.in.Reader.Tell()
	defer func() { _ = d.reset(id, before) }() // An error occurs again at the next read operation.
	for position := s.Entries[i].Position; r.SeekTo(position) == nil; {
		number, _, err := d.number(4, true)
		if err != nil || number != idCluster&0xFFFFFFF {
			break // There are no more clusters.
		}
		length, size, err := d.length()
		if err != nil || d.reset(0, position) != nil {
			break
		}
		d.clearQueue()
		if d.readCluster() != nil || len(d.queue) == 0 {
			break
		}
		if !d.queue[d.next].Key {
			return false
		}
		position += 4 + int64(size) + int64(length)
	}
	return true
}

// cueList calculates the bandwidth from the index of a file.
type cueList struct {
	entries  avformat.Index
	start    int64   // The position of the index. The clusters end there.
	segment  int64   // The start of the segment.
	scale    int64   // The number of nanoseconds in each unit of time.
	duration float64 // In units of time.
	total    float64 // The duration in nanoseconds.
}

// span is the part of a file between two entries of the index. The times are in nanoseconds.
type span struct {
	startTime, endTime     int64
	startOffset, endOffset int64
}

// at returns the part of the file at a time.
//
// Parameters:
//   - time: the time in nanoseconds.
//
// The second result is false if the file has no such part.
func (l *cueList) at(time int64) (span, bool) {
	if time >= int64(l.total) {
		return span{}, false
	}
	i, last := 0, len(l.entries)-1
	for i < last && !(l.entries[i].Time*l.scale <= time && l.entries[i+1].Time*l.scale > time) {
		i++
	}
	e := l.entries[i]
	if float64(e.Time) > l.duration {
		return span{}, false
	}
	// This assumes that the index is after the clusters.
	c := span{e.Time * l.scale, int64(l.total), e.Position - l.segment, l.start - l.segment}
	if i != last {
		c.endTime, c.endOffset = l.entries[i+1].Time*l.scale, l.entries[i+1].Position-l.segment
	}
	return c, c.startOffset >= 0 && c.endOffset >= 0 && c.endTime >= c.startTime && c.endTime-c.startTime >= 0
}

// perSecond is the number of nanoseconds in one second.
const perSecond = 1e9

// drains tells if a player must stop because its buffer becomes empty.
//
// Parameters:
//   - time: the time at which the player starts, in nanoseconds.
//   - search: the number of seconds to examine.
//   - rate: the bandwidth in bits for one second.
//   - buffer: the number of seconds in the buffer at the start.
//
// The second result is false if there is no data for the time.
func (l *cueList) drains(time int64, search float64, rate int64, buffer float64) (drains, ok bool) {
	c, ok := l.at(time)
	if !ok {
		return false, false
	}
	start, end := float64(time)/perSecond, time+int64(search*perSecond)
	seconds := 0.0 // The increase of the buffer.
	if time > c.startTime {
		// The first part of the cue is not necessary.
		left := c.endTime - time
		part := float64(left) / float64(c.endTime-c.startTime)
		size := float64(c.endOffset-c.startOffset) * part
		seconds += float64(left)/perSecond - size*8/float64(rate)
		if c.endTime >= end {
			seconds *= search / (float64(c.endTime)/perSecond - start)
		}
		if seconds+buffer <= 0 {
			return true, true
		}
		c, ok = l.at(c.endTime)
	}
	for ; ok; c, ok = l.at(c.endTime) {
		seconds += float64(c.endTime-c.startTime)/perSecond - float64(c.endOffset-c.startOffset)*8/float64(rate)
		last := c.endTime >= end
		if last {
			seconds *= search / (float64(c.endTime)/perSecond - start)
		}
		if seconds+buffer <= 0 {
			return true, true
		}
		if last {
			break
		}
	}
	return false, true
}

// bandwidth returns the smallest rate that lets a player start at each entry of the index and then play without a stop,
// after it filled its buffer for one second. The result is negative if the index is damaged.
func (l *cueList) bandwidth() int64 {
	most := 0.0
	for _, e := range l.entries {
		rate, ok := l.bandwidthFrom(e.Time * l.scale)
		if !ok {
			return -1
		}
		most = max(most, rate)
	}
	return int64(most)
}

// bandwidthFrom returns the necessary rate if a player starts at a time.
//
// Parameters:
//   - time: the time in nanoseconds.
//
// The second result is false if the index is damaged.
func (l *cueList) bandwidthFrom(time int64) (float64, bool) {
	const prebuffer = 1.0 // The number of seconds in the buffer when the player starts.
	if time > math.MaxInt64-perSecond {
		return 0, false
	}
	ready := time + perSecond

	// Find the number of bytes in the buffer when the player starts.
	first, ok := l.at(time)
	c, size, left := first, 0.0, int64(perSecond)
	for ok && c.endTime < ready {
		size += float64(c.endOffset - c.startOffset)
		left -= c.endTime - c.startTime
		c, ok = l.at(c.endTime)
	}
	if !ok {
		return 0, l.total < float64(ready) // The buffer can contain the rest of the file.
	}
	if c.endTime <= c.startTime {
		return 0, false
	}
	size += float64(float64(c.endOffset-c.startOffset) * (float64(left) / perSecond / (float64(c.endTime-c.startTime) / perSecond)))

	for ; ok; c, ok = l.at(c.endTime) {
		bytes, duration := c.endOffset-first.startOffset, c.endTime-first.startTime
		if bytes <= 0 || bytes > math.MaxInt64/8 || duration <= 0 {
			return 0, false
		}
		seconds := float64(duration) / perSecond
		if prebuffer >= seconds {
			continue
		}
		// The bytes that are already in the buffer decrease the rate. The rate must be a little higher than the exact value.
		rate := int64(float64(bytes*8)/seconds*((float64(bytes)-size)/float64(bytes))) + 1
		drains, ok := l.drains(ready, l.total/perSecond, rate, prebuffer)
		if !ok {
			return 0, false
		}
		if !drains {
			return float64(rate), true
		}
	}
	return 0, true
}
