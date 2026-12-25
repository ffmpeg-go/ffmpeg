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

package swresample

import "slices"

// planes holds the samples of all channels. Each channel has its own slice.
type planes[T any] [][]T

// reset makes all channels empty and keeps their memory.
func (p planes[T]) reset() {
	for c := range p {
		p[c] = p[c][:0]
	}
}

// resize gives all channels a length. The contents are not defined.
//
// Parameters:
//   - count: the number of samples.
func (p planes[T]) resize(count int) planes[T] {
	for c := range p {
		p[c] = grow(p[c][:0], count)
	}
	return p
}

// grow makes a slice longer. The contents of the new part are not defined.
//
// Parameters:
//   - s: the slice.
//   - count: the number of elements to add.
func grow[T any](s []T, count int) []T { return slices.Grow(s, count)[:len(s)+count] }

// queue holds the samples that wait for the next calculation.
type queue[T any] struct {
	data  planes[T]
	first int // The index of the first sample that is still necessary.
}

// newQueue makes an empty queue.
//
// Parameters:
//   - channels: the number of channels.
func newQueue[T any](channels int) *queue[T] { return &queue[T]{data: make(planes[T], channels)} }

// count returns the number of samples in each channel.
func (q *queue[T]) count() int { return len(q.data[0]) - q.first }

// channel returns the samples of a channel.
//
// Parameters:
//   - c: the index of the channel.
func (q *queue[T]) channel(c int) []T { return q.data[c][q.first:] }

// discard removes samples from the start.
//
// Parameters:
//   - count: the number of samples.
func (q *queue[T]) discard(count int) { q.first += count }

// extend adds samples to the end and returns their memory, which is not initialized.
//
// Parameters:
//   - count: the number of samples.
func (q *queue[T]) extend(count int) planes[T] {
	added := make(planes[T], len(q.data))
	for c := range q.data {
		// Move the samples to the start of the memory. Only a few samples are there, because each
		// calculation uses as many as possible.
		kept := copy(q.data[c], q.data[c][q.first:])
		q.data[c] = grow(q.data[c][:kept], count)
		added[c] = q.data[c][kept:]
	}
	q.first = 0
	return added
}

// mirrorStart puts a mirror image of the first samples before them. The first sample itself is the axis.
//
// Parameters:
//   - count: the number of samples to add.
func (q *queue[T]) mirrorStart(count int) {
	for c := range q.data {
		image := slices.Clone(q.channel(c)[1 : count+1])
		slices.Reverse(image)
		q.data[c] = append(image, q.channel(c)...)
	}
	q.first = 0
}

// mirrorEnd puts a mirror image of the last samples after them.
//
// Parameters:
//   - count: the number of samples to add.
func (q *queue[T]) mirrorEnd(count int) {
	old := q.count()
	q.extend(count)
	for _, plane := range q.data {
		for i := range count {
			plane[old+i] = plane[old-1-i]
		}
	}
}
