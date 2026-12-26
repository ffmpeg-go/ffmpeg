// HEVC pictures
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/refs.c in FFmpeg 9.1.

package hevc

import (
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// sample is the type of one value in a picture: uint8 for a depth of 8 bits, and uint16 for the other depths.
type sample interface{ ~uint8 | ~uint16 }

// area is a rectangle of samples in a plane or in a temporary buffer.
type area[P sample] struct {
	pix    []P // The samples, from the first one of the rectangle.
	stride int // The distance between two rows.
}

// limit changes a number to the nearest value that is possible for a sample.
//
// Parameters:
//   - v: the number.
//   - most: the largest value of a sample.
func limit[P sample](v, most int32) P { return P(min(max(v, 0), most)) }

// samples has the values of the planes. Only one of the lists contains data.
type samples struct {
	bytes [3][]uint8
	words [3][]uint16 // For depths of more than 8 bits.
}

// samplesOf returns the planes with a specified type.
//
// Parameters:
//   - s: the samples. Their depth must agree with the type.
func samplesOf[P sample](s *samples) *[3][]P {
	if unsafe.Sizeof(P(0)) == 1 {
		return (*[3][]P)(unsafe.Pointer(&s.bytes))
	}
	return (*[3][]P)(unsafe.Pointer(&s.words))
}

// These are the reasons to keep a picture.
const (
	keepForOutput = 1 << iota // The user does not have the picture yet.
	keepNear                  // It is a short-term reference.
	keepFar                   // It is a long-term reference.
	keepAbsent                // The stream does not have the picture. The decoder made it for the current picture.
	damaged                   // The picture depends on an absent picture. This is not a reason to keep it.
)

// progress lets a goroutine wait for the rows of a picture that a different goroutine decodes.
type progress struct {
	mutex sync.Mutex
	more  sync.Cond
	rows  atomic.Int32 // The number of complete rows of luma.
}

// allRows is the number of rows of a complete picture.
const allRows = 1 << 30

// report tells the other goroutines that rows are complete.
//
// Parameters:
//   - rows: the number of complete rows, from the top.
func (p *progress) report(rows int) {
	p.mutex.Lock()
	p.rows.Store(int32(rows))
	p.mutex.Unlock()
	p.more.Broadcast()
}

// wait waits for rows.
//
// Parameters:
//   - rows: the number of rows, from the top.
func (p *progress) wait(rows int) {
	if p.rows.Load() >= int32(rows) {
		return
	}
	p.mutex.Lock()
	for p.rows.Load() < int32(rows) {
		p.more.Wait()
	}
	p.mutex.Unlock()
}

// picture is a decoded picture with the data that other pictures need for their prediction.
type picture struct {
	samples
	progress
	buffer  *avutil.Buffer
	strides [3]int       // In samples.
	frame   avutil.Frame // The properties for the user.
	discard bool         // The user does not want the picture.

	order int32 // The position in the output sequence.
	keep  uint8 // The reasons to keep the picture.
	jobs  int   // The number of incomplete pictures that use this picture. It includes the picture itself, and the output.

	motion []motion         // For each unit of 4x4 samples.
	lists  []referenceLists // The references of each slice.
	owners []uint16         // The index in lists, for each coding tree block.
}

// newPicture makes a picture without memory for samples.
func newPicture() *picture {
	p := &picture{}
	p.more.L = &p.mutex
	return p
}

// allocate gives the picture the memory for a format. The picture must not have a buffer.
//
// Parameters:
//   - l: the format.
func (p *picture) allocate(l *layout) {
	const alignment = 64
	size := 1
	if l.depth > 8 {
		size = 2
	}
	var lengths [3]int
	total := 0
	p.frame = avutil.Frame{PixelFormat: l.format, Width: l.width, Height: l.height}
	for plane := range l.planes {
		width, height := l.planeSize(plane)
		p.strides[plane] = (width + alignment - 1) &^ (alignment - 1)
		lengths[plane] = p.strides[plane] * height * size
		p.frame.Linesize[plane] = p.strides[plane] * size
		total += lengths[plane] + vectorPadding*size
	}
	p.buffer = avutil.NewBuffer(total)
	p.samples = samples{}
	all := p.buffer.Data
	p.frame.Data = make([][]byte, l.planes)
	for plane, length := range lengths[:l.planes] {
		data := all[:length+vectorPadding*size]
		all = all[len(data):]
		p.frame.Data[plane] = data[:length:length]
		if size == 1 {
			p.bytes[plane] = data
		} else {
			p.words[plane] = unsafe.Slice((*uint16)(unsafe.Pointer(&data[0])), len(data)/2)
		}
	}
	p.motion = cleared(p.motion, l.unitColumns*l.unitRows)
	p.owners = cleared(p.owners, l.columns*l.rows)
	p.lists = p.lists[:0]
	p.rows.Store(0)
}

// release gives the memory of the samples back.
func (p *picture) release() {
	if p.buffer != nil {
		p.buffer.Release()
		p.buffer = nil
	}
}

// fill gives all samples the value in the middle.
//
// Parameters:
//   - depth: the number of bits in a sample.
func (p *picture) fill(depth int) {
	for plane := range p.bytes {
		fillSamples(p.bytes[plane], 1<<uint(depth-1))
		fillSamples(p.words[plane], 1<<uint(depth-1))
	}
}

// fillSamples gives all elements of a list the same value.
//
// Parameters:
//   - list: the list.
//   - value: the value.
func fillSamples[T sample](list []T, value T) {
	for i := range list {
		list[i] = value
	}
}

// cleared returns a list that contains zeros. It uses the memory of a different list if that is large enough.
//
// Parameters:
//   - list: the other list.
//   - size: the number of elements.
func cleared[T any](list []T, size int) []T {
	if cap(list) < size {
		return make([]T, size)
	}
	list = list[:size]
	clear(list)
	return list
}

// reference is an element of a list of references.
type reference struct {
	picture *picture
	order   int32 // The position of the picture in the output sequence.
	far     bool  // The picture is a long-term reference.
}

// referenceLists has the two lists of references of a slice. The list of a subsequent picture can refer to it after its pictures
// have different contents, thus only the current picture uses the field picture.
type referenceLists struct {
	counts [2]int
	lists  [2][mostListed]reference
}
