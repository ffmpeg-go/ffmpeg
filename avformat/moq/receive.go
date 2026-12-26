// Order of the received objects of Media over QUIC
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
	"io"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
)

// inlet is a stream that brings objects of a track.
type inlet struct {
	from uint64 // The stream can bring only objects with this number or a larger number.
}

// group is a part of a track that starts with a key frame. Several streams can bring its objects.
type group struct {
	objects map[uint64]*arrival
	inlets  map[*inlet]bool // The open streams.
	end     uint64          // The number after the last object, or the largest number if it is not known.
}

// arrival is an object that waits for the objects before it.
type arrival struct {
	*object
	stream uint64 // The number of the stream that brought the object.
	time   time.Time
}

// inboundTrack puts the objects of a track in the correct order. All tracks of a [receiver] use its lock.
type inboundTrack struct {
	index int // The index for the user of the receiver.

	groups   map[uint64]*group
	position uint64 // The group of the next object.
	number   uint64 // The number of the next object in its group.
	started  bool
	filling  bool // A stream with older objects did not end yet.

	streams  uint64 // The number of streams that arrived.
	expected uint64 // The number of streams that the other side sent. It is valid if finished is true.
	finished bool   // The other side sent all objects.
	stopped  time.Time
	arrived  chan struct{} // The receiver closes it when it has all objects.
	ended    bool          // The user has all objects.
}

// trackKey is a number that a stream has instead of the name of its track.
type trackKey struct {
	isRequest bool // The number is the number of the request. If false, the number is the alias of the track.
	number    uint64
}

// delivery is an object for the user.
type delivery struct {
	track int
	*object
}

// receiver gets the objects of several tracks from the streams of a session.
//
// The streams arrive independently, thus an object can arrive too early. The receiver keeps it only if an open stream can still bring an object
// before it. The other side starts the streams in the order of the media. Thus a stream whose header did not arrive yet can bring an object only
// for a group that started later than the older streams. The receiver continues without the missing objects after a time limit.
type receiver struct {
	limit time.Duration // The time limit for missing objects.

	guard    sync.Mutex
	space    sync.Cond            // It wakes the streams when the user took an object.
	wake     chan struct{}        // It gets a value when something changed.
	next     uint64               // The number of the next stream.
	unknown  map[uint64]time.Time // The streams whose header did not arrive yet, and the time when the program knew that they exist.
	tracks   []*inboundTrack
	byNumber map[trackKey]*inboundTrack
	early    map[trackKey][]func() // The streams that arrived before the number of their track was known.
	ready    []delivery
	closed   bool
}

// newInbound makes a receiver.
//
// Parameters:
//   - longestWait: the time limit for missing objects.
func newInbound(longestWait time.Duration) *receiver {
	r := &receiver{
		limit: longestWait, wake: make(chan struct{}, 1), unknown: map[uint64]time.Time{},
		byNumber: map[trackKey]*inboundTrack{}, early: map[trackKey][]func(){},
	}
	r.space.L = &r.guard
	return r
}

// add tells the receiver that the other side will send a track.
//
// Parameters:
//   - alias: the number of the track in the streams.
//   - request: the number of the request.
//   - index: the index for the user.
//   - fills: true if a stream will bring the older objects of the current group.
func (r *receiver) add(alias, request uint64, index int, fills bool) error {
	r.guard.Lock()
	defer r.guard.Unlock()
	keys := []trackKey{{false, alias}, {true, request}}
	if r.byNumber[keys[0]] != nil {
		return &sessionError{duplicateAlias, "two tracks have the same number"}
	}
	t := &inboundTrack{index: index, groups: map[uint64]*group{}, filling: fills, arrived: make(chan struct{})}
	r.tracks = append(r.tracks, t)
	for _, key := range keys {
		r.byNumber[key] = t
		for _, continueStream := range r.early[key] {
			continueStream()
		}
		delete(r.early, key)
	}
	return nil
}

// finish tells the receiver that the other side sent all objects of a track. The receiver closes the result when it has all these objects. The
// result is nil if the track is not known.
//
// Parameters:
//   - alias: the number of the track.
//   - streams: the number of streams with objects of the track.
func (r *receiver) finish(alias, streams uint64) <-chan struct{} {
	r.guard.Lock()
	defer r.guard.Unlock()
	t := r.byNumber[trackKey{false, alias}]
	if t == nil {
		return nil
	}
	t.stop(streams)
	r.notify()
	return t.arrived
}

// finishAll tells the receiver that the other side will not send more objects, but the number of streams is not known. Thus the receiver waits
// for more streams until the time limit.
func (r *receiver) finishAll() {
	r.guard.Lock()
	defer r.guard.Unlock()
	for _, t := range r.tracks {
		t.stop(unknownCount)
	}
	r.notify()
}

// unknownCount is the number of streams if the other side does not know it.
const unknownCount = math.MaxUint64

// stop stores the number of streams of the track.
//
// Parameters:
//   - streams: the number, or [unknownCount].
func (t *inboundTrack) stop(streams uint64) {
	if !t.finished {
		t.finished, t.stopped, t.expected = true, time.Now(), streams
	}
	t.expected = min(t.expected, streams)
	t.checkArrival()
}

// isOpen tells if a stream of the track is not complete.
func (t *inboundTrack) isOpen() bool {
	for _, g := range t.groups {
		if len(g.inlets) > 0 {
			return true
		}
	}
	return t.filling
}

// checkArrival closes the channel arrived if all streams are complete.
func (t *inboundTrack) checkArrival() {
	if !t.finished || t.streams < t.expected || t.isOpen() {
		return
	}
	select {
	case <-t.arrived:
	default:
		close(t.arrived)
	}
}

// close ends the wait of all streams.
func (r *receiver) close() {
	r.guard.Lock()
	defer r.guard.Unlock()
	r.closed = true
	for _, list := range r.early {
		for _, continueStream := range list {
			continueStream()
		}
	}
	clear(r.early)
	r.space.Broadcast()
	r.notify()
}

// notify wakes the user.
func (r *receiver) notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// expect implements [handler].
func (r *receiver) expect(number uint64) {
	const mostAbsent = 1024
	r.guard.Lock()
	defer r.guard.Unlock()
	// With WebTransport, the streams can arrive in a different order. Thus older streams can be absent.
	if r.next == 0 || number > r.next+mostAbsent {
		r.next = number
	}
	for ; r.next <= number; r.next++ {
		r.unknown[r.next] = time.Now()
	}
	r.unknown[number] = time.Now()
}

// identify implements [handler]. The receiver also uses it if a stream is not useful.
func (r *receiver) identify(number uint64) {
	r.guard.Lock()
	defer r.guard.Unlock()
	delete(r.unknown, number)
	r.notify()
}

// find returns the track for a number. If the track is not known yet, the function waits. The result is nil if the receiver is closed or if the
// track does not become known.
//
// Parameters:
//   - key: the number.
func (r *receiver) find(key trackKey) *inboundTrack {
	const mostEarly = 256
	r.guard.Lock()
	t := r.byNumber[key]
	if t != nil || r.closed || len(r.early[key]) >= mostEarly || len(r.early) >= mostEarly {
		r.guard.Unlock()
		return t
	}
	known := make(chan struct{})
	r.early[key] = append(r.early[key], sync.OnceFunc(func() { close(known) }))
	r.guard.Unlock()
	select {
	case <-known:
	case <-time.After(max(r.limit, 5*time.Second)):
	}
	r.guard.Lock()
	defer r.guard.Unlock()
	return r.byNumber[key]
}

// receive implements [handler].
func (r *receiver) receive(stream receivingStream, kind, number uint64) error {
	switch {
	case kind == fetchHeader:
		request, err := readNumber(stream)
		if err != nil {
			r.identify(number)
			return incomplete(err)
		}
		t := r.find(trackKey{true, request})
		if t == nil {
			r.identify(number)
			return io.EOF
		}
		return r.readObjects(t, &fetchReader{byteReader: stream}, number, 0, false)
	case isSubgroup(kind):
		h, err := readSubgroupHeader(stream, kind)
		if err != nil {
			r.identify(number)
			return err
		}
		t := r.find(trackKey{false, h.alias})
		if t == nil {
			r.identify(number)
			return io.EOF
		}
		return r.readObjects(t, &subgroupReader{byteReader: stream, subgroupHeader: h}, number, h.group, kind&subgroupEndsGroup != 0)
	}
	r.identify(number)
	_, err := io.Copy(io.Discard, stream)
	return err
}

// readObjects reads a stream until its end.
//
// Parameters:
//   - t: the track.
//   - objects: reads the stream.
//   - number: the number of the stream.
//   - place: the group of the stream. A stream with older objects can have several groups.
//   - endsGroup: true if the last object of the stream is the last object of the group.
func (r *receiver) readObjects(t *inboundTrack, objects objectReader, number, place uint64, endsGroup bool) error {
	_, isFill := objects.(*fetchReader)
	in := new(inlet)
	r.guard.Lock()
	delete(r.unknown, number)
	t.streams++
	if !isFill {
		t.group(place).inlets[in] = true
	}
	r.guard.Unlock()
	var err error
	for {
		var o *object
		if o, err = objects.next(); err != nil {
			break
		}
		r.put(t, o, number, in)
	}
	r.guard.Lock()
	defer r.guard.Unlock()
	if isFill {
		t.filling = false
	} else if g := t.groups[place]; g != nil {
		delete(g.inlets, in)
		if endsGroup && err == io.EOF && in.from > 0 {
			g.end = in.from
		}
	}
	t.checkArrival()
	r.notify()
	return err
}

// receivePacket implements [handler].
func (r *receiver) receivePacket(data []byte) error {
	alias, o, isLast, err := parseDatagram(data)
	if err != nil || o == nil {
		return err
	}
	r.guard.Lock()
	t, number := r.byNumber[trackKey{false, alias}], r.next
	r.guard.Unlock()
	if t == nil {
		o.release()
		return nil
	}
	r.put(t, o, number, nil)
	if isLast {
		r.put(t, &object{group: o.group, number: o.number + 1, status: endOfGroup}, number, nil)
	}
	return nil
}

// group returns a group of the track. It makes the group if it does not exist. If the group is too old, the result is not part of the track.
//
// Parameters:
//   - place: the number of the group.
func (t *inboundTrack) group(place uint64) *group {
	g := t.groups[place]
	if g == nil {
		g = &group{objects: map[uint64]*arrival{}, inlets: map[*inlet]bool{}, end: math.MaxUint64}
		if !t.started || place >= t.position {
			t.groups[place] = g
		}
	}
	return g
}

// put stores an object. If the user is too slow, the function waits. Then the other side also waits, because QUIC limits the data on the way.
//
// Parameters:
//   - t: the track.
//   - o: the object.
//   - stream: the number of the stream that brought the object.
//   - in: the stream, or nil.
func (r *receiver) put(t *inboundTrack, o *object, stream uint64, in *inlet) {
	const mostReady = 512
	r.guard.Lock()
	defer r.guard.Unlock()
	for len(r.ready) >= mostReady && !r.closed {
		r.space.Wait()
	}
	if in != nil && o.status == normalObject {
		in.from = o.number + 1
	}
	defer r.notify()
	g := t.group(o.group)
	if o.status != normalObject {
		if g.end = o.number; o.status == endOfTrack {
			t.stop(unknownCount)
		}
		return
	}
	isOld := t.started && (o.group < t.position || o.group == t.position && o.number < t.number)
	if isOld || g.objects[o.number] != nil || r.closed || t.ended {
		o.release() // The user has it already, or the object is too late.
		return
	}
	g.objects[o.number] = &arrival{o, stream, time.Now()}
	r.deliver(t, false)
}

// deliver gives the objects of a track to the user that are in the correct order. The result is the time when the function must be called again,
// or zero if only a new event can change the state.
//
// Parameters:
//   - t: the track.
//   - flush: true to stop the wait for missing objects.
func (r *receiver) deliver(t *inboundTrack, flush bool) (again time.Time) {
	for {
		g := t.groups[t.position]
		if t.started && g != nil {
			if a := g.objects[t.number]; a != nil {
				delete(g.objects, t.number)
				t.number++
				r.ready = append(r.ready, delivery{t.index, a.object})
				continue
			}
		}
		candidate := t.candidate()
		if candidate == nil {
			return again
		}
		if !flush && r.canStillCome(t, candidate) {
			if limit := candidate.time.Add(r.limit); time.Now().Before(limit) {
				return limit
			}
		}
		// The objects before the candidate do not exist.
		t.started, t.position, t.number = true, candidate.group, candidate.number
		maps.DeleteFunc(t.groups, func(place uint64, _ *group) bool { return place < t.position })
	}
}

// candidate returns the first object that waits, or nil.
func (t *inboundTrack) candidate() *arrival {
	var best *arrival
	for _, place := range slices.Sorted(maps.Keys(t.groups)) {
		for _, a := range t.groups[place].objects {
			if best == nil || a.number < best.number {
				best = a
			}
		}
		if best != nil {
			break
		}
	}
	return best
}

// canStillCome tells if an open stream can bring an object between the last object of the user and an object that waits.
//
// Parameters:
//   - t: the track.
//   - waiting: the object that waits.
func (r *receiver) canStillCome(t *inboundTrack, waiting *arrival) bool {
	if t.filling {
		return true
	}
	present := t.groups[t.position]
	isComplete := t.started && present != nil && t.number >= present.end
	if waiting.number == 0 && isComplete && waiting.group == t.position+1 {
		return false // The object is the next one.
	}
	for place, g := range t.groups {
		if place > waiting.group || isComplete && place == t.position {
			continue
		}
		for in := range g.inlets {
			if place < waiting.group || in.from < waiting.number {
				return true
			}
		}
	}
	return r.unknownBefore(waiting.stream)
}

// unknownBefore tells if a stream without a header is older than a different stream. After the time limit, the function ignores such a stream.
//
// Parameters:
//   - number: the number of the other stream.
func (r *receiver) unknownBefore(number uint64) bool {
	for other, start := range r.unknown {
		if other < number && time.Since(start) < r.limit {
			return true
		}
	}
	return false
}

// complete tells if the user has all objects of a track. If a stream did not arrive, the second result is the end of the time limit.
//
// Parameters:
//   - t: the track.
func (r *receiver) complete(t *inboundTrack) (bool, time.Time) {
	if !t.finished {
		return false, time.Time{}
	}
	for _, g := range t.groups {
		if len(g.objects) > 0 {
			return false, time.Time{}
		}
	}
	if limit := t.stopped.Add(r.limit); (t.streams < t.expected || t.isOpen()) && time.Now().Before(limit) {
		return false, limit
	}
	return true, time.Time{}
}

// take returns the next object for the user. If there is no object, it returns a time after which the user must call the function again. The time
// is zero if there is no limit. The last result is true if all tracks ended. A track with a negative index is only
// necessary if there are no other tracks.
//
// Parameters:
//   - flush: true to stop the wait for missing objects.
func (r *receiver) take(flush bool) (d delivery, again time.Time, ended bool) {
	r.guard.Lock()
	defer r.guard.Unlock()
	ended = true
	earlier := func(limit time.Time) {
		if !limit.IsZero() && (again.IsZero() || limit.Before(again)) {
			again = limit
		}
	}
	for _, t := range r.tracks {
		earlier(r.deliver(t, flush))
		if !t.ended {
			var limit time.Time
			t.ended, limit = r.complete(t)
			earlier(limit)
		}
		ended = ended && (t.ended || t.index < 0 && len(r.tracks) > 1)
	}
	if len(r.ready) == 0 {
		return d, again, ended
	}
	d = r.ready[0]
	r.ready[0] = delivery{}
	r.ready = r.ready[1:]
	r.space.Broadcast()
	return d, time.Time{}, false
}

// drop releases all objects.
func (r *receiver) drop() {
	r.close()
	r.guard.Lock()
	defer r.guard.Unlock()
	for _, d := range r.ready {
		d.release()
	}
	for _, t := range r.tracks {
		for _, g := range t.groups {
			for _, a := range g.objects {
				a.release()
			}
		}
	}
	r.ready = nil
}
