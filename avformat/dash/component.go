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
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// component reads the segments of one track. Each segment has its own demuxer.
type component struct {
	*track
	*demuxer
	position int // The number of tracks with the same type before this one.

	number   int64 // The number of the current segment.
	failures int   // The number of consecutive segments that the program could not open.
	finished bool

	format  *avformat.DemuxerDescriptor // The format of the segments, or nil if it is not known yet.
	in      *avformat.Input             // It reads the current segment, or nil.
	streams []*avformat.Stream          // The streams of the program for the streams of the segments.
	time    int64                       // The time of the last packet, in units of clockBase.
}

// clockBase is the unit of the times that the program compares.
var clockBase = avutil.Rational{Num: 1, Den: 90000}

// newComponent makes a component that starts at the first segment. For a live stream, it is near the present time.
//
// Parameters:
//   - d: the demuxer.
//   - t: the track.
func newComponent(d *demuxer, t *track) *component {
	c := &component{track: t, demuxer: d, number: d.presentation.start(t, time.Now())}
	for _, other := range d.tracks {
		if other == t {
			break
		}
		if other.kind == t.kind {
			c.position++
		}
	}
	return c
}

// start opens the first segment, and adds its streams to the output of the demuxer.
func (c *component) start() error {
	if err := c.open(); err != nil {
		return err
	}
	if c.in == nil || len(c.in.Streams) == 0 {
		return fmt.Errorf("there is no segment with a stream: %w", avutil.ErrInvalidData)
	}
	for _, from := range c.in.Streams {
		s := c.out.AddStream(from.Parameters, from.TimeBase)
		s.Code = s.Index
		s.SetTimeBase(from.WrapBits, int64(from.TimeBase.Num), int64(from.TimeBase.Den))
		s.Disposition = from.Disposition
		c.streams = append(c.streams, s)
	}
	main := c.streams[0]
	if c.bandwidth > 0 && c.kind != avcodec.Subtitle {
		main.Metadata.Set("variant_bitrate", strconv.FormatInt(c.bandwidth, 10))
	}
	if c.id != "" {
		main.Metadata.Set("id", c.id)
	}
	if c.language != "" && c.kind != avcodec.Video {
		main.Metadata.Set("language", c.language)
	}
	return nil
}

// isNeeded tells if the user wants one of the streams.
func (c *component) isNeeded() bool {
	return slices.ContainsFunc(c.streams, func(s *avformat.Stream) bool { return s.Discard < avcodec.DiscardAll })
}

// await waits until the current segment is available. The error is io.EOF if this never occurs.
func (c *component) await() error {
	interval := c.interval()
	for reloads := 0; ; {
		now := time.Now()
		if lowest := c.lowest(c.track, now); c.number < lowest {
			c.warn("Representation %q: skipping %d segments that expired", c.id, lowest-c.number)
			c.number = max(lowest, c.presentation.start(c.track, now))
		}
		last := c.highest(c.track, now)
		if c.number <= last || c.isExtra(last) {
			return nil
		}
		if !c.live || reloads >= c.reloads {
			return io.EOF
		}
		if err := c.sleep(time.Until(c.loaded.Add(interval))); err != nil {
			return err
		}
		reloads++
		if err := c.reload(); err != nil {
			if stopped := c.load.Access.Context.Err(); stopped != nil {
				return stopped
			}
			c.warn("Failed to read the manifest again: %v", err)
			c.loaded = time.Now()
		}
		// If there are still no new segments, try again sooner.
		interval = c.interval() / 2
	}
}

// isExtra tells if the program must try to read one more segment. The duration in the manifest is frequently not accurate.
//
// Parameters:
//   - last: the number of the last segment that the manifest specifies.
func (c *component) isExtra(last int64) bool {
	return !c.live && c.segments() < 0 && c.number == last+1
}

// interval returns the time after which the server can have a new segment.
func (c *component) interval() time.Duration {
	units := c.duration
	if n := len(c.runs); n > 0 {
		units = c.runs[n-1].duration
	}
	microseconds := avutil.Rescale(units, second, c.scale, avutil.RoundDown)
	if c.update > 0 && (c.update < microseconds || microseconds <= 0) {
		microseconds = c.update
	}
	return time.Duration(min(max(microseconds, second/10), 10*second)) * time.Microsecond
}

// sleep waits for a duration. The user can stop it.
//
// Parameters:
//   - duration: the duration.
func (c *component) sleep(duration time.Duration) error {
	select {
	case <-c.load.Access.Context.Done():
		return c.load.Access.Context.Err()
	case <-time.After(duration):
		return nil
	}
}

// open opens the current segment. If a segment is not available, it uses the segment after it. At the end of the stream there is no
// error, but the component is finished.
func (c *component) open() error {
	const attempts = 4 // A server can be a little late with the last segment of a live stream.
	for failures := 0; ; {
		if err := c.await(); err == io.EOF {
			c.finished = true
			return nil
		} else if err != nil {
			return err
		}
		c.close()
		err := c.openSegment()
		if err == nil {
			c.failures = 0
			return nil
		}
		if stopped := c.load.Access.Context.Err(); stopped != nil {
			return stopped
		}
		last := c.highest(c.track, time.Now())
		if c.isExtra(last) {
			c.finished = true
			return nil
		}
		if failures++; c.live && c.number >= last-1 && failures < attempts {
			if err := c.sleep(c.interval() / attempts); err != nil {
				return err
			}
			continue
		}
		if c.failures++; c.format == nil && !errors.Is(err, errSegment) || c.failures > c.reloads || c.isWhole() {
			return err
		}
		c.warn("Representation %q: failed to open segment %d: %v", c.id, c.number, err)
		c.number++
		failures = 0
	}
}

// errSegment is the error for a segment that the program cannot get from the server.
var errSegment = errors.New("cannot open the segment")

// openSegment starts the demuxer for the current segment.
func (c *component) openSegment() error {
	span, known := c.place(c.number)
	if !known {
		return errSegment
	}
	var resource avformat.Resource
	if c.isWhole() {
		file, err := c.load.Open(span.Address, nil)
		if err != nil {
			return err
		}
		resource = file
	} else {
		header, err := c.readHeader()
		if err != nil {
			return err
		}
		file, err := c.load.OpenPart(span, span.End())
		if err != nil {
			return fmt.Errorf("%w: %w", errSegment, err)
		}
		resource = &joined{Part: file, pending: header}
	}
	in, err := c.openInput(resource, span.Address)
	if err != nil {
		resource.Close()
		return err
	}
	c.in, c.format = in, in.Format
	return nil
}

// openInput finds the format of a segment, and reads its header.
//
// Parameters:
//   - resource: the segment.
//   - address: the address of the segment.
func (c *component) openInput(resource avformat.Resource, address string) (*avformat.Input, error) {
	o := avformat.InputOptions{
		Context: c.load.Access.Context, Format: c.format, Hints: map[string]string{"analyzeduration": "4000000"}, Warn: c.out.Warn,
		Contained: true,
		// The list of files does not have accurate times. Thus the program examines the first packets.
		HeaderOnly: len(c.files) == 0 || c.format != nil,
	}
	for _, name := range []string{"analyzeduration", "probesize", "fflags"} {
		if value, given := c.load.Access.Options[name]; given {
			o.Hints[name] = value
		}
	}
	for name, value := range map[string]string{"decryption_key": c.key, "decryption_keys": c.keys} {
		if value != "" {
			o.Hints[name] = value
		}
	}
	return avformat.NewInput(resource, address, o)
}

// readHeader returns the header for the segments.
func (c *component) readHeader() ([]byte, error) {
	if c.header == nil {
		return nil, nil
	}
	if header, known := c.headers[*c.header]; known {
		return header, nil
	}
	file, err := c.load.OpenPart(*c.header, c.header.End())
	if err != nil {
		return nil, fmt.Errorf("the header of the segments: %w", err)
	}
	header, err := fetch.ReadHeader(file)
	if err != nil {
		return nil, fmt.Errorf("the header of the segments: %w", err)
	}
	const most = 1000 // A live stream can change its header for all time.
	if len(c.headers) >= most {
		clear(c.headers)
	}
	c.headers[*c.header] = header
	return header, nil
}

// readPacket reads the next packet. The error is io.EOF at the end of the track.
//
// Parameters:
//   - p: the packet.
func (c *component) readPacket(p *avcodec.Packet) error {
	for c.in != nil {
		err := c.in.ReadPacket(p)
		if err == nil {
			if p.Stream >= len(c.streams) {
				p.Release() // The segment has a stream that the first segment did not have.
				continue
			}
			from, to := c.in.Streams[p.Stream], c.streams[p.Stream]
			if from.TimeBase != to.TimeBase {
				p.Rescale(from.TimeBase, to.TimeBase)
			}
			if p.PTS != avutil.NoTimestamp {
				c.time = avutil.RescaleTime(p.PTS, to.TimeBase, clockBase)
			}
			p.Stream = to.Index
			return nil
		}
		if stopped := c.load.Access.Context.Err(); stopped != nil {
			return stopped
		}
		if c.close(); c.isWhole() {
			c.finished = true
			return err
		}
		if err != io.EOF {
			c.warn("Representation %q: segment %d is not complete: %v", c.id, c.number, err)
		}
		c.number++
		if err := c.open(); err != nil {
			return err
		}
	}
	return io.EOF
}

// seek goes to a time.
//
// Parameters:
//   - to: the time in microseconds.
//   - flags: they tell how to find the position.
func (c *component) seek(to int64, flags avformat.SeekFlags) error {
	c.time, c.finished, c.failures = 0, false, 0
	if !c.isWhole() {
		c.number = min(c.find(c.units(to)), c.highest(c.track, time.Now()))
		c.close()
	}
	if !c.isNeeded() {
		c.close()
		return nil
	}
	if c.in == nil {
		if err := c.open(); err != nil || !c.isWhole() {
			return err
		}
	}
	return c.in.Seek(nil, to, flags)
}

// close closes the current segment.
func (c *component) close() {
	if c.in != nil {
		c.in.Close()
		c.in = nil
	}
}

// joined is a segment with its header.
type joined struct {
	*fetch.Part
	pending []byte // The data of the header that the demuxer did not read yet.
}

// Read implements [avformat.Resource].
func (j *joined) Read(b []byte) (int, error) {
	if len(j.pending) > 0 {
		n := copy(b, j.pending)
		j.pending = j.pending[n:]
		return n, nil
	}
	return j.Part.Read(b)
}
