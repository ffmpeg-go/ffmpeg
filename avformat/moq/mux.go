// Media over QUIC muxer
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "moq", LongName: "Media over QUIC",
			Options: slices.Concat(avformat.OptionNames(new(muxOptions).read), network.TLSOptionNames),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264, NoFile: true, VariableRate: true, New: newMuxer,
	})
}

// flow tells which side starts the tracks.
type flow int

// These are the values of [flow].
const (
	publishFlow  flow = iota // The muxer sends the tracks, and the server accepts them.
	announceFlow             // The muxer tells the server which tracks it has, and the server asks for them.
)

// mapping tells which frames are in one group.
type mapping int

// These are the values of [mapping].
const (
	groupMapping mapping = iota // A group is a key frame and all frames until the next key frame. It has one stream.
	frameMapping                // Each frame has its own group and its own stream.
)

// muxOptions has the options of the muxer.
type muxOptions struct {
	connectionOptions
	flow    flow
	mapping mapping
	live    bool
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (m *muxOptions) read(o *avutil.Options) {
	m.connectionOptions.read(o)
	m.flow = avutil.Choice(o, "flow", publishFlow, map[string]flow{"publish": publishFlow, "announce": announceFlow})
	m.mapping = avutil.Choice(o, "mapping", groupMapping, map[string]mapping{"group": groupMapping, "frame": frameMapping})
	m.live = o.Bool("live", true)
}

// outbound is a track that the muxer sends.
type outbound struct {
	name       trackName
	alias      uint64
	properties properties
	started    chan struct{} // The muxer closes it when the other side accepts the track.

	guard      sync.Mutex
	request    *request      // The request for the track. It is nil before the other side accepts the track, and after the other side ended the request.
	over       chan struct{} // The muxer closes it when the other side ended the request.
	paused     bool
	joined     bool           // The other side got the start of a group.
	stream     *sendingStream // The stream of the group, or nil.
	streams    uint64         // The number of streams of the request.
	group      uint64         // The number of the next group.
	number     uint64         // The number of the next object in the current group.
	hasObjects bool
	buffer     []byte
}

// outboundMedia is a media track that the muxer sends.
type outboundMedia struct {
	*outbound
	*contents
	video bool
}

// muxer sends the streams to one session. It is a [handler].
type muxer struct {
	noMedia
	muxOptions
	out     *avformat.Output
	address *address
	session *session
	catalog outbound
	text    []byte // The contents of the catalog.
	media   []*outboundMedia
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - given: the private options.
func newMuxer(out *avformat.Output, given *avutil.Options) (avformat.Muxer, error) {
	const videoRate = 90000
	m := &muxer{out: out}
	m.muxOptions.read(given)
	var err error
	if m.address, err = parseAddress(out.Address, &m.connectionOptions); err != nil {
		return nil, err
	}
	m.catalog = outbound{name: m.address.track, started: make(chan struct{})}
	list := &catalog{Version: catalogVersion}
	for i, s := range out.Streams {
		if s.Type != avcodec.Video && s.Type != avcodec.Audio || !supports(s.ID) {
			return nil, fmt.Errorf("MoQ: the codec %s of stream %d is not supported", s.ID, i)
		}
		if s.SetTimeBase(64, 1, videoRate); s.Type == avcodec.Audio {
			s.SetTimeBase(64, 1, int64(s.SampleRate))
		}
		c, view, header, err := newContents(s)
		if err != nil {
			return nil, fmt.Errorf("MoQ: the format of stream %d is not correct: %w", i, err)
		}
		t := describe(view, m.live)
		list.addHeader(t, header)
		list.Tracks = append(list.Tracks, t)
		m.media = append(m.media, &outboundMedia{
			outbound: &outbound{
				name: trackName{m.address.track.namespace, strconv.Itoa(i)}, alias: uint64(i + 1), started: make(chan struct{}),
				properties: properties{{kind: timescaleProperty, value: uint64(s.TimeBase.Den)}},
			},
			contents: c, video: s.Type == avcodec.Video,
		})
	}
	m.text, err = json.Marshal(list)
	return m, err
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	access := m.out.Access.With(avformat.ForWriting, nil)
	var err error
	if m.session, err = openSession(access, m.address, &m.connectionOptions, m, m.out.Vendor()); err != nil {
		return err
	}
	switch {
	case m.listen:
		err = m.waitForPlayer(false)
	case m.flow == announceFlow:
		if err = m.announce(); err == nil {
			err = m.waitForPlayer(true)
		}
	default:
		err = m.publish()
	}
	if err != nil {
		m.session.end()
	}
	return err
}

// waitForPlayer waits until the player asks for the tracks. Some tracks can be absent after a time limit.
//
// Parameters:
//   - isPresent: true if the time limit also includes the time before the player asks for the first track.
func (m *muxer) waitForPlayer(isPresent bool) error {
	const longestWait = 2 * time.Second
	var expired <-chan time.Time
	if isPresent {
		expired = time.After(longestWait)
	}
	one := make(chan struct{}, len(m.media)) // It gets a value for each track.
	for _, t := range m.media {
		m.session.workers.Go(func() {
			select {
			case <-t.started:
				one <- struct{}{}
			case <-m.session.context.Done():
			}
		})
	}
	for range m.media {
		select {
		case <-one:
			if expired == nil {
				expired = time.After(longestWait)
			}
		case <-expired:
			return nil
		case <-m.session.context.Done():
			return m.ended()
		}
	}
	return nil
}

// ended returns the error for the end of the session.
func (m *muxer) ended() error {
	if err := m.session.reason(); err != io.EOF {
		return err
	}
	return errors.New("MoQ: the other side ended the session")
}

// announce tells the server which namespace the tracks have.
func (m *muxer) announce() error {
	r, err := m.session.ask(&message{kind: publishNamespace, track: trackName{namespace: m.address.track.namespace}})
	if err == nil {
		_, err = r.result()
	}
	return m.explain(err, "the tracks")
}

// explain adds a description to an error.
//
// Parameters:
//   - err: the error, or nil.
//   - what: the part that the server does not accept.
func (m *muxer) explain(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case m.session.ended():
		return m.ended()
	}
	return fmt.Errorf("MoQ: the server does not accept %s: %w", what, err)
}

// publish sends the catalog, and offers the tracks to the server.
func (m *muxer) publish() error {
	r, err := m.offer(&m.catalog)
	if err != nil {
		return m.explain(err, "the catalog")
	}
	// Some servers accept the catalog only after its contents.
	if err := m.catalog.sendCatalog(m.session, m.text); err != nil {
		return m.explain(err, "the catalog")
	}
	if err := m.finishOffer(&m.catalog, r); err != nil {
		return m.explain(err, "the catalog")
	}
	requests := make([]*request, len(m.media))
	for i, t := range m.media {
		if requests[i], err = m.offer(t.outbound); err != nil {
			return m.explain(err, fmt.Sprintf("stream %d", i))
		}
	}
	accepted := 0
	for i, t := range m.media {
		err := m.finishOffer(t.outbound, requests[i])
		if refused, ok := errors.AsType[*refusal](err); ok {
			m.out.Warn(fmt.Sprintf("The server does not accept stream %d: %v", i, refused))
			continue
		}
		if err != nil {
			return m.explain(err, fmt.Sprintf("stream %d", i))
		}
		accepted++
	}
	if accepted == 0 {
		return errors.New("MoQ: the server does not accept a stream")
	}
	return nil
}

// offer asks the server to accept a track.
//
// Parameters:
//   - t: the track.
func (m *muxer) offer(t *outbound) (*request, error) {
	r, err := m.session.ask(&message{kind: publish, track: t.name, alias: t.alias, properties: t.properties})
	if err == nil {
		t.accept(r, nil)
	}
	return r, err
}

// finishOffer waits for the answer of the server to a track.
//
// Parameters:
//   - t: the track.
//   - r: the request.
func (m *muxer) finishOffer(t *outbound, r *request) error {
	answer, err := r.result()
	if err != nil {
		t.end(r)
		r.cancel()
		return err
	}
	t.pause(answer)
	m.session.workers.Go(func() {
		t.follow(r)
		r.cancel()
	})
	return nil
}

// answer implements [handler].
func (m *muxer) answer(r *request, asked *message) {
	switch asked.kind {
	case subscribe, trackStatus:
	default:
		r.reject(requestNotSupported, "")
		return
	}
	t := m.find(&asked.track)
	if t == nil {
		r.reject(requestUnknownTrack, "")
		return
	}
	state, hasObjects := t.state()
	if asked.kind == trackStatus {
		r.send(&message{kind: requestOK, parameters: state, properties: t.properties})
		return
	}
	if !t.accept(r, asked) {
		r.reject(requestUnavailable, "the session already has the track")
		return
	}
	if r.send(&message{kind: subscribeOK, alias: t.alias, parameters: state, properties: t.properties}) != nil {
		t.end(r)
		return
	}
	if t == &m.catalog {
		t.sendCatalog(r.session, m.text)
	} else if hasObjects && asked.parameter(fillParameter) != nil {
		t.refuseFill(r.session, asked.request)
	}
	t.guard.Lock()
	t.ready()
	t.guard.Unlock()
	t.follow(r)
}

// find returns a track, or nil.
//
// Parameters:
//   - name: the name of the track.
func (m *muxer) find(name *trackName) *outbound {
	if name.equal(&m.catalog.name) {
		return &m.catalog
	}
	for _, t := range m.media {
		if name.equal(&t.name) {
			return t.outbound
		}
	}
	return nil
}

// refuseFill tells the player that the older objects are not available. For this, it stops a stream after its header.
//
// Parameters:
//   - s: the session.
//   - number: the number of the request.
func (t *outbound) refuseFill(s *session, number uint64) {
	stream, err := s.openData(s.context)
	if err != nil {
		return
	}
	stream.Write(appendNumber(appendNumber(nil, fetchHeader), number))
	stream.stop()
	t.guard.Lock()
	t.streams++
	t.guard.Unlock()
}

// follow reads the messages of the other side about a track until the end of the request.
//
// Parameters:
//   - r: the request.
func (t *outbound) follow(r *request) {
	defer t.end(r)
	for {
		change, err := r.next()
		if err != nil {
			return
		}
		if change.kind != requestUpdate {
			r.fail(&sessionError{roleViolation, "the message is not permitted for a track"})
			return
		}
		t.pause(change)
		if r.send(&message{kind: requestOK}) != nil {
			return
		}
	}
}

// state returns the position of the track as a parameter. The second result is false if the track has no objects.
func (t *outbound) state() ([]parameter, bool) {
	t.guard.Lock()
	defer t.guard.Unlock()
	if !t.hasObjects {
		return nil, false
	}
	return []parameter{{kind: largestObjectParameter, value: t.group - 1, more: t.number - 1}}, true
}

// accept starts a request for the track. The result is false if there is a request already.
//
// Parameters:
//   - r: the request.
//   - asked: the message with the options of the request, or nil.
func (t *outbound) accept(r *request, asked *message) bool {
	t.guard.Lock()
	defer t.guard.Unlock()
	if t.request != nil {
		return false
	}
	t.request, t.over, t.streams, t.paused, t.joined = r, make(chan struct{}), 0, false, false
	if asked != nil {
		t.setPaused(asked)
	}
	return true
}

// ready tells the muxer that the other side accepted the track. The program must hold the lock.
func (t *outbound) ready() {
	select {
	case <-t.started:
	default:
		close(t.started)
	}
}

// pause stops or continues the track if a message tells this.
//
// Parameters:
//   - m: the message.
func (t *outbound) pause(m *message) {
	t.guard.Lock()
	defer t.guard.Unlock()
	t.setPaused(m)
}

// setPaused is [outbound.pause] without the lock.
//
// Parameters:
//   - m: the message.
func (t *outbound) setPaused(m *message) {
	if p := m.parameter(pausedParameter); p != nil {
		t.paused = p.value != 0
	}
}

// end stops the track.
//
// Parameters:
//   - r: the request that ended. The function does nothing if the track has a different request.
func (t *outbound) end(r *request) {
	t.guard.Lock()
	defer t.guard.Unlock()
	if t.request == r {
		t.request = nil
		close(t.over)
		if t.stream != nil {
			t.stream.stop()
			t.stream = nil
		}
	}
}

// sendCatalog sends the catalog as a new group.
//
// Parameters:
//   - s: the session.
//   - text: the catalog.
func (t *outbound) sendCatalog(s *session, text []byte) error {
	t.guard.Lock()
	defer t.guard.Unlock()
	return t.send(s, nil, text, true, true)
}

// send sends an object. If the other side did not ask for the track, the function only counts the object. The program must hold the lock.
//
// Parameters:
//   - s: the session.
//   - p: the properties of the object.
//   - data: the contents.
//   - starts: true if the object is the first one of a group.
//   - ends: true if the object is the last one of its group.
func (t *outbound) send(s *session, p properties, data []byte, starts, ends bool) error {
	if starts {
		t.closeGroup()
		t.group++
		t.number = 0
	}
	t.hasObjects = true
	t.number++
	if t.request == nil || t.paused && starts {
		return nil
	}
	b := t.buffer[:0]
	if starts {
		stream, err := s.openData(s.context)
		if err != nil {
			return err
		}
		t.stream = &stream
		t.streams++
		h := subgroupHeader{kind: subgroupMarker | subgroupStarts | subgroupDefaultPriority, alias: t.alias, group: t.group - 1}
		if p != nil {
			h.kind |= subgroupHasProperties
		}
		if !ends {
			h.kind |= subgroupEndsGroup
		}
		b = h.appendTo(b)
	}
	if t.stream == nil {
		return nil // The player starts with the next group.
	}
	b = appendNumber(b, 0) // The number of the object is the next one.
	if p != nil {
		var list [16]byte
		b = appendBytes(b, p.appendTo(list[:0]))
	}
	if b = appendBytes(b, data); len(data) == 0 {
		b = appendNumber(b, uint64(normalObject))
	}
	if ends {
		// Some servers need an object that marks the end, although the end of the stream has the same function.
		if b = appendNumber(b, 0); p != nil {
			b = appendNumber(b, 0)
		}
		b = appendNumber(appendNumber(b, 0), uint64(endOfGroup))
	}
	t.buffer = b
	if _, err := t.stream.Write(b); err != nil {
		// The other side does not want the rest of the group, or the session ended.
		t.stream.stop()
		t.stream = nil
	} else if ends {
		t.closeGroup()
	}
	return nil
}

// closeGroup ends the stream of the group.
func (t *outbound) closeGroup() {
	if t.stream != nil {
		t.stream.Close()
		t.stream = nil
	}
}

// finish tells the other side that the track is complete. The other side closes the result when it has the media. The result is nil if there is no
// request.
func (t *outbound) finish() <-chan struct{} {
	const trackEnded = 2
	t.guard.Lock()
	defer t.guard.Unlock()
	t.closeGroup()
	if t.request == nil {
		return nil
	}
	t.request.send(&message{kind: publishDone, code: trackEnded, count: t.streams})
	return t.over
}

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	const syncByte, syncBits = 0xFF, 0xF0
	if s.ID == avcodec.AAC && len(p.Data) > 2 && p.Data[0] == syncByte && p.Data[1]&syncBits == syncBits {
		return true, m.out.AddFilter(s, "aac_adtstoasc", nil)
	}
	return true, nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if m.session.ended() {
		return m.ended()
	}
	t := m.media[p.Stream]
	data, err := t.convert(p)
	if err != nil {
		return err
	}
	if p.PTS == avutil.NoTimestamp {
		return errors.New("MoQ: a packet has no time")
	}
	stamp := properties{{kind: timestampProperty, value: uint64(p.PTS)}}
	alone := !t.video || m.mapping == frameMapping
	t.guard.Lock()
	defer t.guard.Unlock()
	if t.joined = t.joined || p.Key; !t.joined && t.video {
		return nil // Without a key frame, the player cannot decode the video.
	}
	if err = t.send(m.session, stamp, data, alone || p.Key, alone); err != nil && m.session.ended() {
		return m.ended()
	}
	return err
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	defer m.session.end()
	text, err := json.Marshal(&catalog{Version: catalogVersion, Complete: true, Tracks: []*catalogTrack{}})
	if err != nil {
		return err
	}
	var requests []<-chan struct{}
	for _, t := range m.media {
		requests = append(requests, t.finish())
	}
	m.waitForEnd(requests)
	m.catalog.sendCatalog(m.session, text)
	m.waitForEnd([]<-chan struct{}{m.catalog.finish()})
	return nil
}

// waitForEnd waits until the other side has the media, because the end of the connection discards the data that is on the way. Some programs do not
// tell this. Thus there is a time limit.
//
// Parameters:
//   - requests: the results of [outbound.finish].
func (m *muxer) waitForEnd(requests []<-chan struct{}) {
	const longestWait = time.Second
	expired := time.After(longestWait)
	for _, over := range requests {
		if over == nil {
			continue
		}
		select {
		case <-over:
		case <-expired:
			return
		case <-m.session.context.Done():
			return
		}
	}
}
