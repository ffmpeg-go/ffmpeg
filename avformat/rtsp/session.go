// Session with RTP streams
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtsp.c in FFmpeg 9.1.

// Package rtsp receives and sends sessions with several RTP streams. The description of a session comes from a file in the format SDP, from
// a server with the Real Time Streaming Protocol, or from an announcement with the Session Announcement Protocol.
package rtsp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// track is one stream of a session.
type track struct {
	*media
	receiver  *rtp.Receiver
	conn      *network.RTP // The sockets. It is nil if the packets use the control connection or a [Carrier].
	reports   io.Writer    // Gets the reports about the packets. It is nil if the connection does not lose packets.
	low, high int          // The numbers of the packets on the control connection for the media and for the reports.
	ended     bool
}

// delivery is a packet for a track, or the reason why no more packets come.
type delivery struct {
	track *track
	data  []byte
	err   error
}

// carrier gets the packets of a session from the network.
type carrier interface {
	// next waits for a packet. The track of the result is nil if a different event occurred that is not a problem.
	//
	// Parameters:
	//   - expired: stops the wait with the error [os.ErrDeadlineExceeded]. It can be nil.
	next(expired <-chan time.Time) (delivery, error)

	// close stops the connections.
	close() error
}

// session receives the streams of a session.
type session struct {
	in      *avformat.Input
	tracks  []*track
	carrier carrier

	// These fields are for a transport stream of MPEG-2, which has its own streams.
	transport     bool            // One of the tracks contains a transport stream.
	transportData []byte          // The data that its demuxer did not read yet.
	inner         *avformat.Input // The demuxer of the transport stream. It is nil before the first packet.
	added         []*avformat.Stream
}

// sessionOptions has the options that all demuxers and muxers for sessions have.
type sessionOptions struct {
	bufferSize   int
	packetSize   int
	localAddress string
	queueSize    int // The number of packets that wait for a packet with a lower number, or -1.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (s *sessionOptions) read(o *avutil.Options) {
	s.bufferSize = o.Int("buffer_size", -1, -1, 1<<31-1)
	s.packetSize = o.Int("pkt_size", 1472, -1, 1<<31-1)
	s.localAddress = o.String("localaddr", "")
	s.queueSize = o.Int("reorder_queue_size", -1, -1, 1<<31-1)
}

// open opens the sockets for a stream.
//
// Parameters:
//   - access: the access to the network.
//   - address: the address, with the options for the stream.
//   - direction: the direction of the media.
func (s *sessionOptions) open(access *avformat.Access, address string, direction avformat.Direction) (*network.RTP, error) {
	own := access.With(direction, map[string]string{
		"buffer_size": strconv.Itoa(s.bufferSize), "pkt_size": strconv.Itoa(s.packetSize), "localaddr": s.localAddress,
	})
	// These options have a different meaning for the session.
	for _, name := range []string{"timeout", "rw_timeout", "ttl"} {
		delete(own.Options, name)
	}
	resource, err := own.Open(address)
	if err != nil {
		return nil, err
	}
	conn, ok := resource.(*network.RTP)
	if !ok {
		resource.Close()
		return nil, errors.New("not an RTP connection")
	}
	return conn, nil
}

// usualDelay is the longest wait for a missing packet in microseconds.
const usualDelay = 500_000

// queueLength returns the number of packets that can wait for a packet with a lower number.
//
// Parameters:
//   - in: the input.
//   - ordered: true if the network does not change the order of the packets.
func (s *sessionOptions) queueLength(in *avformat.Input, ordered bool) int {
	const usualLength = 500
	switch {
	case s.queueSize >= 0:
		return s.queueSize
	case ordered || in.MaxDelay == 0:
		return 0
	}
	return usualLength
}

// accept is the function that accepts all types of streams.
func accept(avcodec.MediaType) bool { return true }

// describe adds the streams of a description to the input.
//
// Parameters:
//   - d: the description.
func (s *session) describe(d *description) {
	in := s.in
	if in.MaxDelay < 0 {
		in.MaxDelay = usualDelay
	}
	if d.title != "" {
		in.Metadata.Set("title", d.title)
	}
	if d.comment != "" {
		in.Metadata.Set("comment", d.comment)
	}
	if d.start != avutil.NoTimestamp {
		in.Start = d.start
		if d.end != avutil.NoTimestamp {
			in.SetDuration(d.end - d.start)
		}
	}
	for _, m := range d.media {
		s.tracks = append(s.tracks, &track{media: m, high: -1})
	}
}

// errNoStreams is the error if there is nothing to receive.
var errNoStreams = errors.New("the description of the session has no streams that the program can use")

// addReceivers makes the receivers of all tracks.
//
// Parameters:
//   - queueSize: refer to [rtp.NewReceiver].
func (s *session) addReceivers(queueSize int) error {
	if len(s.tracks) == 0 {
		return errNoStreams
	}
	for i, t := range s.tracks {
		r, err := rtp.NewReceiver(s.in, t.Format, queueSize)
		if err != nil {
			return err
		}
		if t.suite != "" {
			if err := r.Decrypt(t.suite, t.key); err != nil {
				return err
			}
		}
		t.receiver = r
		if r.Stream == nil {
			s.transport, s.in.NoHeader = true, true
			continue
		}
		r.Stream.Code = i
		if t.frameRate.Num > 0 {
			r.Stream.FrameRate = t.frameRate
		}
		if t.language != "" {
			r.Stream.Metadata.Set("language", t.language)
		}
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (s *session) ReadPacket(p *avcodec.Packet) error {
	for {
		if next := s.nextReady(); next != nil {
			*p = *next
			return nil
		}
		if s.transport {
			return s.readTransport(p)
		}
		if err := s.receive(); err != nil {
			return err
		}
	}
}

// nextReady returns a complete packet, or nil if there is none.
func (s *session) nextReady() *avcodec.Packet {
	for _, t := range s.tracks {
		if t.receiver == nil || t.receiver.Stream == nil {
			continue
		}
		if p := t.receiver.Next(); p != nil {
			return p
		}
	}
	return nil
}

// patience is the wait for the last packets after the end of the streams.
const patience = 50 * time.Millisecond

// receive waits for one packet of the network, and gives it to its receiver. If a packet is missing for too long, the receiver continues
// without it.
func (s *session) receive() error {
	first, expired := s.oldest()
	ended := s.allEnded()
	if ended {
		// The report about the end can arrive before the last media, because it has its own port.
		expired = time.After(patience)
	}
	d, err := s.carrier.next(expired)
	if ended && first == nil && errors.Is(err, os.ErrDeadlineExceeded) {
		return io.EOF
	}
	if first != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		s.in.Warn("max delay reached. need to consume packet")
		first.receiver.SkipMissing()
		s.takeTransport(first)
		return nil
	}
	if err != nil {
		return err
	}
	t := d.track
	if t == nil || t.receiver == nil {
		return nil
	}
	if t.raw {
		s.transportData = append(s.transportData, d.data...)
		return nil
	}
	size, wasEnded := len(d.data), t.receiver.Ended()
	t.receiver.Receive(d.data)
	s.takeTransport(t)
	s.synchronize(t)
	if t.receiver.Ended() && !wasEnded {
		t.ended = true
	}
	s.answer(t, size)
	return nil
}

// oldest finds the track with the packet that waits longest. The result is nil if no packet waits.
//
// The channel sends a value when the wait is too long.
func (s *session) oldest() (*track, <-chan time.Time) {
	var oldest *track
	var since time.Time
	for _, t := range s.tracks {
		if t.receiver == nil {
			continue
		}
		if w := t.receiver.WaitsSince(); !w.IsZero() && (oldest == nil || w.Before(since)) {
			oldest, since = t, w
		}
	}
	if oldest == nil {
		return nil, nil
	}
	return oldest, time.After(time.Until(since.Add(time.Duration(s.in.MaxDelay) * time.Microsecond)))
}

// allEnded tells if the senders of all streams said that the streams ended.
func (s *session) allEnded() bool {
	for _, t := range s.tracks {
		if !t.ended {
			return false
		}
	}
	return true
}

// synchronize uses the date in a report for all streams. Then their times are relative to the same start.
//
// Parameters:
//   - t: the track that got a packet.
func (s *session) synchronize(t *track) {
	date, known := t.receiver.StartDate()
	if !known {
		return
	}
	for _, other := range s.tracks {
		if other.receiver != nil {
			other.receiver.Follow(t.receiver)
		}
	}
	if s.in.RealStart == avutil.NoTimestamp {
		s.in.RealStart = date
	}
}

// answer sends a report to the sender of the packets, if it is time for one.
//
// Parameters:
//   - t: the track.
//   - size: the number of bytes that arrived.
func (s *session) answer(t *track, size int) {
	if t.reports == nil {
		return
	}
	// The program can receive the media although the sender does not accept the reports. Thus it ignores errors.
	if report := t.receiver.Report(size); report != nil {
		t.reports.Write(report)
	}
	if t.feedback {
		if message := t.receiver.Feedback(); message != nil {
			t.reports.Write(message)
		}
	}
}

// takeTransport moves the data of a transport stream from its receiver to its demuxer.
//
// Parameters:
//   - t: the track.
func (s *session) takeTransport(t *track) {
	if t.receiver.Stream != nil {
		return
	}
	for p := t.receiver.Next(); p != nil; p = t.receiver.Next() {
		s.transportData = append(s.transportData, p.Data...)
		p.Release()
	}
}

// transportSource gives the transport stream in the packets to its demuxer.
type transportSource struct {
	avformat.NotSeekable
	*session
}

// Read implements [avformat.Resource].
func (t *transportSource) Read(b []byte) (int, error) {
	for len(t.transportData) == 0 {
		if err := t.receive(); err != nil {
			return 0, err
		}
	}
	n := copy(b, t.transportData)
	if t.transportData = t.transportData[n:]; len(t.transportData) == 0 {
		t.transportData = nil
	}
	return n, nil
}

// Write implements [avformat.Resource].
func (t *transportSource) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [avformat.Resource].
func (t *transportSource) Close() error { return nil }

// readTransport reads a packet of a transport stream.
//
// Parameters:
//   - p: gets the packet.
func (s *session) readTransport(p *avcodec.Packet) error {
	if s.inner == nil {
		format, err := avformat.DemuxerByName("mpegts")
		if err != nil {
			return err
		}
		s.inner, err = avformat.NewInput(&transportSource{session: s}, "", avformat.InputOptions{
			Context: s.in.Access.Context, Format: format, Warn: s.in.Warn, HeaderOnly: true, Contained: true,
		})
		if err != nil {
			return err
		}
	}
	if err := s.inner.ReadPacket(p); err != nil {
		return err
	}
	for i := len(s.added); i < len(s.inner.Streams); i++ {
		from := s.inner.Streams[i]
		to := s.in.AddStream(from.Parameters, from.TimeBase)
		to.SetTimeBase(33, int64(from.TimeBase.Num), int64(from.TimeBase.Den))
		to.Code, to.Parsing = from.Code, avformat.ParseHeaders
		to.Metadata.Merge(&from.Metadata)
		s.added = append(s.added, to)
	}
	p.Stream = s.added[p.Stream].Index
	return nil
}

// Close implements [io.Closer].
func (s *session) Close() error {
	var err error
	if s.carrier != nil {
		err = s.carrier.close()
	} else {
		err = closeSockets(s.tracks)
	}
	if s.inner != nil {
		err = errors.Join(err, s.inner.Close())
	}
	for _, t := range s.tracks {
		if t.receiver != nil {
			t.receiver.Reset()
		}
	}
	return err
}

// connections is the [carrier] for packets that come from sockets or from a control connection.
type connections struct {
	context context.Context
	timeout time.Duration // The longest wait for a packet, or zero.
	arrived chan delivery // The packets from the sockets.
	done    chan struct{}
	tracks  []*track
	control *control         // It is nil if the session has no control connection.
	ended   <-chan struct{}  // The program closes it when the session ends. It can be nil.
	last    <-chan time.Time // It tells that the wait for the last packets is complete. It is nil before the end of the session.
}

// newConnections starts to receive the packets of all tracks.
//
// Parameters:
//   - in: the input.
//   - tracks: the tracks. If a track has no sockets, its packets come from the control connection.
//   - control: the control connection, or nil.
//   - timeout: the longest wait for a packet, or zero.
func newConnections(in *avformat.Input, tracks []*track, control *control, timeout time.Duration) *connections {
	const queueLength = 4096 // If the program is slower, the packets wait in the buffer of the operating system.
	c := &connections{
		context: in.InnerAccess(nil).Context, timeout: timeout, tracks: tracks, control: control,
		arrived: make(chan delivery, queueLength), done: make(chan struct{}),
	}
	for _, t := range tracks {
		if t.conn == nil {
			continue
		}
		t.reports = t.conn
		t.conn.Receive(func(packet []byte, err error) bool {
			select {
			case c.arrived <- delivery{t, packet, err}:
				return true
			case <-c.done:
				return false
			}
		})
	}
	return c
}

// errSilence is the error if no packet arrives for too long.
var errSilence = fmt.Errorf("no packets arrive: %w", os.ErrDeadlineExceeded)

// next implements [carrier].
func (c *connections) next(expired <-chan time.Time) (delivery, error) {
	select {
	case d := <-c.arrived:
		return d, d.err
	default: // Use the packets that arrived before the program looks at the time or at a message about the end.
	}
	var late, alive <-chan time.Time
	var fromControl <-chan arrival
	if c.timeout > 0 {
		timer := time.NewTimer(c.timeout)
		defer timer.Stop()
		late = timer.C
	}
	if c.control != nil {
		fromControl, alive = c.control.arrived, c.control.alive.C
	}
	select {
	case d := <-c.arrived:
		return d, d.err
	case a := <-fromControl:
		if a.packet != nil {
			return delivery{track: c.trackOf(a.channel), data: a.packet}, nil
		}
		err := c.control.take(a)
		if errors.Is(err, io.EOF) && slices.ContainsFunc(c.tracks, func(t *track) bool { return t.conn != nil }) {
			c.finish()
			return delivery{}, nil
		}
		return delivery{}, err
	case <-alive:
		return delivery{}, c.control.keepAlive()
	case <-c.ended:
		c.finish()
		return delivery{}, nil
	case <-c.last:
		c.last = time.After(0) // The caller can ask again after the end.
		return delivery{}, io.EOF
	case <-expired:
		return delivery{}, os.ErrDeadlineExceeded
	case <-late:
		return delivery{}, errSilence
	case <-c.context.Done():
		return delivery{}, c.context.Err()
	}
}

// finish starts the wait for the last packets. They can arrive after the message about the end, because they use other connections.
func (c *connections) finish() { c.control, c.ended, c.last = nil, nil, time.After(patience) }

// trackOf returns the track of a packet from the control connection, or nil.
//
// Parameters:
//   - channel: the number of the packet.
func (c *connections) trackOf(channel int) *track {
	for _, t := range c.tracks {
		if t.conn == nil && channel >= t.low && channel <= t.high {
			return t
		}
	}
	return nil
}

// drain removes the packets from before a pause. It waits, because some of them can still be on the way.
func (c *connections) drain() {
	for late := time.After(patience); ; {
		select {
		case <-c.arrived:
		case <-late:
			return
		}
	}
}

// close implements [carrier]. The control connection stays open.
func (c *connections) close() error {
	close(c.done)
	return closeSockets(c.tracks)
}

// closeSockets closes the sockets of all tracks.
//
// Parameters:
//   - tracks: the tracks.
func closeSockets(tracks []*track) error {
	var err error
	for _, t := range tracks {
		if t.conn != nil {
			err = errors.Join(err, t.conn.Close())
			t.conn, t.reports = nil, nil
		}
	}
	return err
}

// socketAddress returns the address for the sockets of a track.
//
// Parameters:
//   - m: the description of the stream.
//   - options: more options for the address.
func socketAddress(m *media, options ...string) string {
	if len(m.permitted) > 0 {
		options = append(options, "sources="+strings.Join(m.permitted, ","))
	}
	if len(m.blocked) > 0 {
		options = append(options, "block="+strings.Join(m.blocked, ","))
	}
	a := avformat.Address{Scheme: "rtp", Host: m.host, Port: m.port, Path: "?" + strings.Join(options, "&")}
	return a.String()
}
