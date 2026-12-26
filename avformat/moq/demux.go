// Media over QUIC demuxer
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
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "moq", LongName: "Media over QUIC",
			Options: slices.Concat(avformat.OptionNames(new(connectionOptions).read), network.TLSOptionNames),
		},
		NoFile: true, Schemes: []string{"moqt"}, Discontinuous: true, NoGenericSeek: true, Open: open,
	})
}

// catalogIndex is the index of the catalog in the receiver.
const catalogIndex = -1

// inboundMedia is a media track.
type inboundMedia struct {
	*avformat.Stream
	rate       int64 // The number of units in one second.
	startCodes startCodes
}

// offered is a track that the other side wants to send.
type offered struct {
	*message
	accept chan bool // The demuxer writes true if it wants the track.
}

// demuxer gets the tracks of a session.
//
// It is a [handler]. As a client, it asks for the tracks. As a server, it also accepts tracks that the other side offers.
type demuxer struct {
	*receiver
	in      *avformat.Input
	session *session
	catalog trackName
	anyName bool            // The user did not give the name of the catalog.
	offers  chan offered    // The tracks that the other side wants to send.
	places  chan trackName  // The catalogs that the other side has. The demuxer can ask for them.
	opened  chan struct{}   // The demuxer closes it when it does not need more tracks.
	media   []*inboundMedia // The tracks of the catalog. A track that the program does not receive is nil.
}

// open connects to a server, or waits for a client. Then it starts all tracks of the catalog.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, given *avutil.Options) (avformat.Demuxer, error) {
	const usualWait = 1_000_000 // In microseconds.
	o := new(connectionOptions)
	o.read(given)
	a, err := parseAddress(in.Address, o)
	if err != nil {
		return nil, err
	}
	if in.MaxDelay < 0 {
		in.MaxDelay = usualWait
	}
	d := &demuxer{
		receiver: newInbound(time.Duration(in.MaxDelay) * time.Microsecond), in: in, catalog: a.track, anyName: len(a.track.namespace) == 0,
		offers: make(chan offered), places: make(chan trackName), opened: make(chan struct{}),
	}
	if d.session, err = openSession(in.InnerAccess(nil), a, o, d, avformat.EncoderName); err != nil {
		return nil, err
	}
	err = d.start()
	close(d.opened)
	if err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Close implements [io.Closer].
func (d *demuxer) Close() error {
	d.receiver.close()
	d.session.end()
	d.receiver.drop()
	return nil
}

// answer implements [handler].
func (d *demuxer) answer(r *request, m *message) {
	switch {
	case m.kind == publish:
		o := offered{m, make(chan bool, 1)}
		accepted := false
		select {
		case d.offers <- o:
			select {
			case accepted = <-o.accept:
			case <-r.context.Done():
			}
		case <-d.opened:
		case <-r.context.Done():
		}
		if !accepted {
			r.reject(requestUninterested, "the receiver does not use the track")
			return
		}
		r.send(&message{kind: requestOK})
		d.follow(r, m.alias)
	case m.kind == publishNamespace && r.options.listen:
		r.send(&message{kind: requestOK})
		select {
		case d.places <- trackName{m.track.namespace, d.catalog.name}:
		case <-d.opened:
		case <-r.context.Done():
		}
		for { // The request is valid until the other side ends it.
			if _, err := r.next(); err != nil {
				return
			}
		}
	default:
		r.reject(requestNotSupported, "")
	}
}

// follow reads the messages about a track until its end.
//
// Parameters:
//   - r: the request for the track.
//   - alias: the number of the track.
func (d *demuxer) follow(r *request, alias uint64) {
	streams := uint64(unknownCount)
	for {
		m, err := r.next()
		if err != nil {
			break
		}
		if m.kind == publishDone {
			streams = m.count
			break
		}
		if m.kind == requestUpdate {
			r.send(&message{kind: requestOK})
		}
	}
	if r.context.Err() == nil {
		// The other side can close the connection after the end of the request. Thus wait for the media that is still on the way.
		select {
		case <-d.finish(alias, streams):
		case <-time.After(d.limit):
		case <-r.context.Done():
		}
	}
}

// subscribe asks for a track from the start of its current group.
//
// Parameters:
//   - name: the name of the track.
//   - index: the index of the track in the receiver.
//
// The error is of the type [refusal] if the other side rejects the request.
func (d *demuxer) subscribe(name trackName, index int) (properties, error) {
	r, err := d.session.ask(&message{
		kind: subscribe, track: name, parameters: []parameter{{kind: fillParameter, inner: []parameter{fromCurrentGroup}}},
	})
	if err != nil {
		return nil, d.explain(err)
	}
	m, err := r.result()
	if err == nil && m.kind != subscribeOK {
		err = &sessionError{unexpectedMessage, "the answer to a request is not correct"}
	}
	if err == nil {
		// The other side sends the older objects only if there are some.
		err = d.add(m.alias, r.number, index, m.parameter(largestObjectParameter) != nil)
	}
	if err != nil {
		r.cancel()
		return nil, err
	}
	d.session.workers.Go(func() {
		d.follow(r, m.alias)
		r.cancel()
	})
	return m.properties, nil
}

// explain returns the reason for the end of the session, or a different error if the session did not end.
//
// Parameters:
//   - err: the other error.
func (d *demuxer) explain(err error) error {
	if d.session.ended() {
		return d.session.reason()
	}
	return err
}

// start gets the catalog and starts the tracks.
func (d *demuxer) start() error {
	var err error
	if d.session.options.listen {
		err = d.waitForCatalog()
	} else if _, err = d.subscribe(d.catalog, catalogIndex); err != nil {
		if refused, ok := errors.AsType[*refusal](err); ok {
			err = fmt.Errorf("MoQ: the server does not send the catalog %s: %w", &d.catalog, refused)
		}
	}
	if err != nil {
		return err
	}
	found, err := d.readCatalog()
	if err != nil {
		return err
	}
	tracks := slices.DeleteFunc(found.Tracks, func(t *catalogTrack) bool { return !d.canPlay(t) })
	started := make([]*properties, len(tracks)) // The properties of the tracks that the other side sends.
	if d.session.options.listen && !d.anyName {
		err = d.collect(tracks, started)
	} else {
		err = d.ask(tracks, started)
	}
	if err != nil {
		return err
	}
	d.media = make([]*inboundMedia, len(tracks))
	for i, t := range tracks {
		if started[i] == nil {
			continue
		}
		if d.media[i], err = d.addMedia(found, t, *started[i]); err != nil {
			return fmt.Errorf("MoQ: the format of the track %q is not correct: %w", t.Name, err)
		}
	}
	if len(d.in.Streams) == 0 {
		return errors.New("MoQ: the catalog has no track that the program can play")
	}
	return nil
}

// waitForCatalog waits until a client offers a catalog. After this, anyName tells if the program must ask for the tracks.
func (d *demuxer) waitForCatalog() error {
	isCatalog := func(name *trackName) bool { return name.equal(&d.catalog) || d.anyName && name.name == d.catalog.name }
	for {
		select {
		case o := <-d.offers:
			if !isCatalog(&o.track) {
				o.accept <- false // A client must send the catalog first.
				continue
			}
			d.catalog, d.anyName = o.track, false
			err := d.add(o.alias, o.request, catalogIndex, false)
			o.accept <- err == nil
			return err
		case name := <-d.places:
			if !isCatalog(&name) {
				continue
			}
			d.catalog, d.anyName = name, true
			_, err := d.subscribe(name, catalogIndex)
			return err
		case <-d.session.context.Done():
			return d.session.reason()
		}
	}
}

// canPlay tells if the program supports a track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) canPlay(t *catalogTrack) bool {
	_, known := codecOf(t.Codec)
	if t.Packaging != "loc" || !known {
		d.in.Warn(fmt.Sprintf("The track %q has the format %q and the codec %q, which the program does not support.", t.Name, t.Packaging, t.Codec))
		return false
	}
	return true
}

// ask asks the other side for the tracks.
//
// Parameters:
//   - tracks: the tracks.
//   - started: gets the properties of each track. A track that the other side rejects stays nil.
func (d *demuxer) ask(tracks []*catalogTrack, started []*properties) error {
	for i, t := range tracks {
		p, err := d.subscribe(t.fullName(d.catalog.namespace), i)
		if refused, ok := errors.AsType[*refusal](err); ok {
			d.in.Warn(fmt.Sprintf("The track %q is not available: %v", t.Name, refused))
			continue
		}
		if err != nil {
			return err
		}
		started[i] = &p
	}
	return nil
}

// collect waits until the client offers all tracks of the catalog. Some tracks can be absent after a time limit.
//
// Parameters: refer to [demuxer.ask].
func (d *demuxer) collect(tracks []*catalogTrack, started []*properties) error {
	const longestWait = 3 * time.Second
	expired := time.After(longestWait)
	for slices.Contains(started, nil) {
		select {
		case o := <-d.offers:
			i := slices.IndexFunc(tracks, func(t *catalogTrack) bool {
				name := t.fullName(d.catalog.namespace)
				return name.equal(&o.track)
			})
			if i < 0 || started[i] != nil {
				o.accept <- false
				continue
			}
			err := d.add(o.alias, o.request, i, false)
			if o.accept <- err == nil; err != nil {
				return err
			}
			started[i] = &o.properties
		case <-expired:
			return nil
		case <-d.session.context.Done():
			return d.session.reason()
		}
	}
	return nil
}

// readCatalog waits for the first object of the catalog.
func (d *demuxer) readCatalog() (*catalog, error) {
	limit, cancel := context.WithTimeout(d.session.context, d.session.options.timeout)
	defer cancel()
	found, err := d.nextObject(limit)
	if err == nil {
		defer found.release()
		return parseCatalog(found.packet.Data)
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return nil, fmt.Errorf("MoQ: the catalog did not arrive: %w", err)
}

// addMedia adds a stream for a track.
//
// Parameters:
//   - c: the catalog.
//   - t: the track.
//   - p: the properties of the track.
func (d *demuxer) addMedia(c *catalog, t *catalogTrack, p properties) (*inboundMedia, error) {
	id, _ := codecOf(t.Codec)
	header, err := c.headerOf(t, p)
	if err != nil {
		return nil, err
	}
	parameters, err := t.parameters(id, header)
	if err != nil {
		return nil, err
	}
	m := new(inboundMedia)
	if len(header) > 0 && unitFilters[id] != "" {
		if err := m.startCodes.setHeader(&parameters); err != nil {
			return nil, err
		}
	}
	const usualRate, largestRate = 1_000_000, 1<<31 - 1
	if m.rate = usualRate; t.Timescale > 0 {
		m.rate = t.Timescale
	}
	if scale := p.find(timescaleProperty); scale != nil {
		m.rate = int64(min(scale.value, largestRate))
	}
	if m.rate <= 0 || m.rate > largestRate {
		return nil, errors.New("the time unit is not correct")
	}
	m.Stream = d.in.AddStream(parameters, avutil.Rational{Num: 1, Den: int(m.rate)})
	if m.Parsing = avformat.ParseHeaders; m.Type == avcodec.Audio {
		m.Parsing = avformat.ParseNone
	}
	if t.Language != "" {
		m.Metadata.Set("language", t.Language)
	}
	return m, nil
}

// nextObject waits for the next object of a track.
//
// Parameters:
//   - ctx: the context that stops the wait.
func (d *demuxer) nextObject(ctx context.Context) (delivery, error) {
	for flush := false; ; {
		found, again, ended := d.take(flush)
		switch {
		case found.object != nil:
			return found, nil
		case ended:
			return found, io.EOF
		case flush:
			return found, d.explain(context.Cause(ctx))
		}
		var expired <-chan time.Time
		if !again.IsZero() {
			expired = time.After(time.Until(again))
		}
		select {
		case <-d.wake:
		case <-expired:
		case <-ctx.Done():
			flush = true
		}
	}
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	for {
		found, err := d.nextObject(d.session.context)
		if err != nil {
			return err
		}
		if found.track == catalogIndex {
			c, err := parseCatalog(found.packet.Data)
			if found.release(); err == nil && c.Complete && len(c.Tracks) == 0 {
				d.finishAll()
			}
			continue // The program does not add or remove streams.
		}
		m := d.media[found.track]
		*p, found.packet = *found.packet, nil
		p.Stream, p.PTS, p.DTS = m.Index, avutil.NoTimestamp, avutil.NoTimestamp
		// The first object of a group is a key frame. Some programs make a group for each frame. Then the contents tell which frames are key frames.
		p.Key = m.Type != avcodec.Video || found.number == 0
		if stamp := found.properties.find(timestampProperty); stamp != nil {
			p.PTS = int64(stamp.value)
			if scale := found.properties.find(timescaleProperty); scale != nil && scale.value > 0 && int64(scale.value) > 0 {
				p.PTS = avutil.Rescale(p.PTS, m.rate, int64(scale.value), avutil.RoundNearest)
			}
		}
		if unitFilters[m.ID] == "" {
			return nil
		}
		stream, pts, key := p.Stream, p.PTS, p.Key
		if err := m.startCodes.convert(p, m.ID, configOf(found.properties)); err != nil {
			d.in.Warn(fmt.Sprintf("Stream %d: the program ignores a frame: %v", m.Index, err))
			p.Release()
			continue
		}
		p.Stream, p.PTS, p.Key = stream, pts, key && startsSequence(m.ID, p.Data)
		return nil
	}
}
