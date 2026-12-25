// A queue that keeps streams together
// Copyright (c) 2022 Anton Khirnov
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

// Ported to Go from fftools/sync_queue.c in FFmpeg 9.1.

package main

import (
	"errors"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// errWait shows that the queue needs more data before it can return an element.
var errWait = errors.New("more data is necessary")

// queueElement is a frame or a packet.
type queueElement interface{ Release() }

// queued is an element together with the time of its end.
type queued[T queueElement] struct {
	element T
	end     instant
}

// queueStream is a stream of a [syncQueue].
type queueStream[T queueElement] struct {
	elements []queued[T]
	head     instant // The end of the last element that came to the queue.
	limiting bool    // The end of this stream is the end of the other streams.
	finished bool
	sent     int64
	longest  int64 // The largest number of elements.
}

// syncQueue keeps the elements of several streams until it is sure that they are not after the end of the shortest
// stream. The options -shortest and -frames use it.
type syncQueue[T queueElement] struct {
	streams      []queueStream[T]
	longest      int64 // The largest difference of the times in microseconds.
	limiting     bool  // At least one stream can limit the others.
	head         int   // The limiting stream that has the earliest head, or -1.
	headFinished int   // The finished stream that has the earliest head, or -1.
	finished     bool
}

// newSyncQueue makes a queue.
//
// Parameters:
//   - longest: the largest difference between the times of two streams in microseconds.
func newSyncQueue[T queueElement](longest int64) *syncQueue[T] {
	return &syncQueue[T]{longest: longest, head: -1, headFinished: -1}
}

// add adds a stream and returns its number.
//
// Parameters:
//   - limiting: true if the end of the stream is the end of the other streams.
//   - longest: the largest number of elements of the stream.
func (q *syncQueue[T]) add(limiting bool, longest int64) int {
	index := len(q.streams)
	q.streams = append(q.streams, queueStream[T]{head: noInstant, limiting: limiting, longest: longest})
	q.limiting = q.limiting || limiting
	return index
}

// limit completes the streams that need no elements. Call it after all streams are in the queue.
func (q *syncQueue[T]) limit() {
	for i := range q.streams {
		if q.streams[i].longest <= 0 {
			q.finish(i)
		}
	}
}

// send puts an element in the queue.
//
// Parameters:
//   - index: the number of the stream.
//   - element: the element. It belongs to the queue.
//   - end: the time of the end of the element.
//
// The error is errFinished if the stream is complete.
func (q *syncQueue[T]) send(index int, element T, end instant) error {
	s := &q.streams[index]
	if s.finished {
		element.Release()
		return errFinished
	}
	s.elements = append(s.elements, queued[T]{element, end})
	q.update(index, end)
	if s.sent++; s.sent >= s.longest {
		q.finish(index)
	}
	return nil
}

// finish shows that there are no more elements for a stream.
//
// Parameters:
//   - index: the number of the stream.
func (q *syncQueue[T]) finish(index int) {
	s := &q.streams[index]
	s.finished = true
	if s.limiting && s.head.known() {
		if q.headFinished < 0 || s.head.before(q.streams[q.headFinished].head) {
			q.headFinished = index
		}
		first := q.streams[q.headFinished].head
		for i := range q.streams {
			other := &q.streams[i]
			if i != q.headFinished && other.head.known() && !other.head.before(first) {
				other.finished = true
			}
		}
	}
	q.finished = !slices.ContainsFunc(q.streams, func(s queueStream[T]) bool { return !s.finished })
}

// update sets the head of a stream.
//
// Parameters:
//   - index: the number of the stream.
//   - time: the new time. The function ignores it if it is not after the present head.
func (q *syncQueue[T]) update(index int, time instant) {
	s := &q.streams[index]
	if !time.known() || s.head.known() && !s.head.before(time) {
		return
	}
	s.head = time
	if q.headFinished >= 0 && !time.before(q.streams[q.headFinished].head) {
		q.finish(index)
	}
	if s.limiting && (q.head < 0 || q.head == index) {
		q.updateHead()
	}
}

// updateHead finds the limiting stream that has the earliest head.
func (q *syncQueue[T]) updateHead() {
	head := q.head
	for i := range q.streams {
		s := &q.streams[i]
		if !s.limiting {
			continue
		}
		if !s.head.known() {
			if q.head < 0 {
				return // Each limiting stream must have a time first.
			}
			continue
		}
		if head < 0 || s.head.before(q.streams[head].head) {
			head = i
		}
	}
	q.head = head
}

// receive returns the next element that is ready, and the number of its stream. The caller must release it.
//
// The error is errWait if the queue needs more data, or errFinished if there are no more elements.
func (q *syncQueue[T]) receive() (T, int, error) {
	element, index, err := q.take()
	if err == errWait && q.overflow() {
		return q.take()
	}
	return element, index, err
}

// take does the operation of receive without an examination of the largest difference.
func (q *syncQueue[T]) take() (element T, index int, err error) {
	ended := 0
	for i := range q.streams {
		s := &q.streams[i]
		if len(s.elements) > 0 {
			first := s.elements[0]
			if !q.limiting || !first.end.known() || q.head >= 0 && !q.streams[q.head].head.before(first.end) {
				s.elements = slices.Delete(s.elements, 0, 1)
				return first.element, i, nil
			}
		}
		if q.finished || s.finished && len(s.elements) == 0 {
			ended++
		}
	}
	if ended == len(q.streams) {
		return element, -1, errFinished
	}
	return element, -1, errWait
}

// overflow moves the heads of the slow streams if the queue has too much data of a different stream. The result is
// true if a head changed.
func (q *syncQueue[T]) overflow() bool {
	last := -1
	for i := range q.streams {
		if s := &q.streams[i]; s.head.known() && (last < 0 || q.streams[last].head.before(s.head)) {
			last = i
		}
	}
	if last < 0 {
		return false
	}
	s := &q.streams[last]
	at := slices.IndexFunc(s.elements, func(e queued[T]) bool { return e.end.known() })
	if at < 0 {
		return false
	}
	tail := s.elements[at].end
	if !tail.before(s.head) || s.head.in(avutil.Microseconds)-tail.in(avutil.Microseconds) < q.longest {
		return false
	}
	tail.time++
	for i := range q.streams {
		other := &q.streams[i]
		if i == last || other.finished || other.head.known() && !other.head.before(tail) {
			continue
		}
		time := instant{tail.in(other.head.base), other.head.base}
		if other.head.known() {
			time.time = max(time.time, other.head.time+1)
		}
		q.update(i, time)
	}
	return true
}

// release releases the elements that are still in the queue.
func (q *syncQueue[T]) release() {
	for i := range q.streams {
		for _, e := range q.streams[i].elements {
			e.element.Release()
		}
		q.streams[i].elements = nil
	}
}
