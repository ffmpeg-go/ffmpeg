// Pictures and references of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_picture.c and h264_refs.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"math"
	"slices"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// waiting shows that a picture is not a reference, but that the decoder must still show it.
const waiting structure = 4

// recovery tells why a picture is correct although the decoder did not start at a key picture.
type recovery uint8

const (
	recoveredKey     recovery = 1 << iota // After a picture that starts a new sequence.
	recoveredMessage                      // A message gives the first correct picture.
	recoveredGuess                        // The references of the pictures show it.
)

// pictureFormat is the size and the type of the samples in a picture.
type pictureFormat struct {
	pixels        avutil.PixelFormat
	width, height int // In macroblocks.
	chroma        uint8
	depth         uint8
}

// picture is a frame or two fields.
type picture struct {
	pictureFormat
	buffer  *avutil.Buffer
	id      int32 // Pictures with the same samples have the same number.
	planes  [3][]byte
	strides [3]int // In samples.
	bytes   [3][]uint8
	words   [3][]uint16 // The same samples as planes, for depths of more than 8 bits.
	motion  *motion

	used         structure // The fields that are references, or waiting.
	fieldPicture bool
	adaptive     bool // The macroblocks can be from fields.
	frameNumber  int
	order        int32 // The position in the output order.
	fieldOrders  [2]int32
	long         bool // A reference for a long time.
	reset        bool // The output order starts again.
	recovered    recovery
	gray         bool // The decoder has no samples for the picture or for one of its references.
	gap          bool // The picture replaces a picture that is not in the stream.
	recoveryTime int  // The number of frames until the pictures are correct, or -1.

	// referenceKeys has the references of the last slice in each field, for each list.
	referenceKeys [2][2][]int

	frame   avutil.Frame // The properties for the user.
	discard bool         // The packet tells that the user must not get the picture.
}

// samplesOf returns the planes of a picture.
//
// Parameters:
//   - p: the picture. Its depth must agree with the type.
func samplesOf[P intra.Sample](p *picture) *[3][]P {
	if unsafe.Sizeof(P(0)) == 1 {
		return (*[3][]P)(unsafe.Pointer(&p.bytes))
	}
	return (*[3][]P)(unsafe.Pointer(&p.words))
}

// planeSize returns the size of a plane in samples.
//
// Parameters:
//   - plane: the plane.
func (f *pictureFormat) planeSize(plane int) (width, height int) {
	width, height = 16*f.width, 16*f.height
	if plane > 0 && f.chroma < 3 {
		width /= 2
		if f.chroma < 2 {
			height /= 2
		}
	}
	return width, height
}

// planePadding is the number of bytes after each plane. The vector code can read them.
const planePadding = 64

// allocate gets the memory for the samples.
//
// Parameters:
//   - id: a number that no other picture has.
func (p *picture) allocate(id int32) {
	p.id = id
	sampleSize := 1
	if p.depth > 8 {
		sampleSize = 2
	}
	var sizes [3]int
	total := 0
	for plane := range sizes {
		width, height := p.planeSize(plane)
		p.strides[plane] = (width*sampleSize + 63) &^ 63 / sampleSize
		sizes[plane] = p.strides[plane] * sampleSize * height
		total += sizes[plane] + planePadding
	}
	p.buffer = avutil.NewBuffer(total)
	data := p.buffer.Data
	for plane, size := range sizes {
		p.planes[plane] = data[:size:size]
		padded := data[: size+planePadding : size+planePadding]
		data = data[size+planePadding:]
		if sampleSize == 1 {
			p.bytes[plane] = padded
		} else {
			p.words[plane] = unsafe.Slice((*uint16)(unsafe.Pointer(&padded[0])), len(padded)/2)
		}
	}
	if p.chroma == 0 {
		p.fillGray(1)
	}
}

// fillGray writes the middle value to the planes.
//
// Parameters:
//   - first: the first plane.
func (p *picture) fillGray(first int) {
	for plane := first; plane < 3; plane++ {
		if p.depth == 8 {
			intra.Fill(p.bytes[plane], 0, 0, len(p.bytes[plane]), 1, 128)
			continue
		}
		intra.Fill(p.words[plane], 0, 0, len(p.words[plane]), 1, 1<<(p.depth-1))
	}
}

// share uses the samples of a different picture.
//
// Parameters:
//   - other: the other picture.
func (p *picture) share(other *picture) {
	p.release()
	p.buffer, p.id = other.buffer.Retain(), other.id
	p.planes, p.strides, p.bytes, p.words = other.planes, other.strides, other.bytes, other.words
}

// release gives back the memory for the samples.
func (p *picture) release() {
	if p.buffer != nil {
		p.buffer.Release()
		p.buffer = nil
	}
}

// fieldOrder returns the position of a picture or of one of its fields in the output order.
//
// Parameters:
//   - fields: the fields.
func (p *picture) fieldOrder(fields structure) int32 {
	switch fields {
	case topField:
		return p.fieldOrders[0]
	case bottomField:
		return p.fieldOrders[1]
	}
	return p.order
}

// reference is an entry in a list of references: a picture or one of its fields.
type reference struct {
	picture   *picture
	structure structure
	order     int32
	number    int // The number that a change in the order of the references uses.
}

// exists tells if the entry can be used for a picture.
//
// Parameters:
//   - fields: the fields of the current picture.
func (r *reference) exists(fields structure) bool {
	return r.picture != nil && (fields != fullFrame || r.structure&fullFrame == fullFrame)
}

// referenceBuffer has the pictures that other pictures can use.
type referenceBuffer struct {
	short     []*picture // The last picture is the first one.
	long      [mostFrames]*picture
	longCount int
	delayed   []*picture // The pictures that the decoder must still show, in the order of decoding.
}

// remove changes a picture so that some fields are not references. It tells if the picture is not a reference any more.
//
// Parameters:
//   - p: the picture.
//   - keep: the fields that stay.
func (b *referenceBuffer) remove(p *picture, keep structure) bool {
	if p.used &= keep; p.used != 0 {
		return false
	}
	if slices.Contains(b.delayed, p) {
		p.used = waiting
	}
	return true
}

// findShort returns the index of a picture in the list of short references, or -1.
//
// Parameters:
//   - number: the number of the frame.
func (b *referenceBuffer) findShort(number int) int {
	return slices.IndexFunc(b.short, func(p *picture) bool { return p.frameNumber == number })
}

// removeShort removes fields of a short reference. It tells if the picture exists.
//
// Parameters:
//   - number: the number of the frame.
//   - keep: the fields that stay.
func (b *referenceBuffer) removeShort(number int, keep structure) bool {
	i := b.findShort(number)
	if i < 0 {
		return false
	}
	if b.remove(b.short[i], keep) {
		b.short = slices.Delete(b.short, i, i+1)
	}
	return true
}

// removeLong removes fields of a long reference.
//
// Parameters:
//   - i: the index of the picture.
//   - keep: the fields that stay.
func (b *referenceBuffer) removeLong(i int, keep structure) {
	if p := b.long[i]; p != nil && b.remove(p, keep) {
		p.long = false
		b.long[i] = nil
		b.longCount--
	}
}

// setLong stores a long reference.
//
// Parameters:
//   - i: the index of the picture.
//   - p: the picture.
func (b *referenceBuffer) setLong(i int, p *picture) {
	b.long[i] = p
	p.long = true
	b.longCount++
}

// clear removes all references.
func (b *referenceBuffer) clear() {
	for i := range b.long {
		b.removeLong(i, 0)
	}
	for _, p := range b.short {
		b.remove(p, 0)
	}
	clear(b.short)
	b.short = b.short[:0]
}

// splitNumber changes the number of a picture to the number of a frame and to the fields.
//
// Parameters:
//   - number: the number. For a field, an even number selects the opposite field.
//   - current: the fields of the current picture.
func splitNumber(number int, current structure) (int, structure) {
	if current == fullFrame {
		return number, current
	}
	if number&1 == 0 {
		current ^= fullFrame
	}
	return number >> 1, current
}

// newReference makes an entry for a picture or for one of its fields.
//
// Parameters:
//   - p: the picture.
//   - fields: the fields.
//   - number: the number of the entry.
func newReference(p *picture, fields structure, number int) reference {
	if fields == fullFrame {
		return reference{p, p.used, p.order, number}
	}
	return reference{p, fields, p.fieldOrder(fields), number}
}

// appendDefault adds the usual order of some pictures to a list. Fields with the same parity as the current picture and
// fields with the opposite parity alternate.
//
// Parameters:
//   - list: the list.
//   - pictures: the pictures. An element can be nil.
//   - isLong: the number of a picture is its index.
//   - fields: the fields of the current picture.
func appendDefault(list []reference, pictures []*picture, isLong bool, fields structure) []reference {
	next := [2]int{}
	wanted := [2]structure{fields, fields ^ fullFrame}
	for next[0] < len(pictures) || next[1] < len(pictures) {
		for side, want := range wanted {
			i := next[side]
			for i < len(pictures) && (pictures[i] == nil || pictures[i].used&want == 0) {
				i++
			}
			next[side] = i
			if i == len(pictures) {
				continue
			}
			number := pictures[i].frameNumber
			if isLong {
				number = i
			}
			if fields != fullFrame {
				number = 2*number + 1 - side
			}
			list = append(list, newReference(pictures[i], want, number))
			next[side]++
		}
	}
	return list
}

// appendSorted adds pictures in the order of their positions, away from a limit.
//
// Parameters:
//   - sorted: the list.
//   - pictures: the pictures.
//   - limit: the position of the current picture.
//   - before: the function adds the pictures before the limit. If not, it adds the pictures after the limit.
func appendSorted(sorted, pictures []*picture, limit int32, before bool) []*picture {
	for {
		var best *picture
		for _, p := range pictures {
			if before {
				if p.order <= limit && p.order != math.MinInt32 && (best == nil || p.order > best.order) {
					best = p
				}
			} else if p.order > limit && p.order != math.MaxInt32 && (best == nil || p.order < best.order) {
				best = p
			}
		}
		if best == nil {
			return sorted
		}
		sorted = append(sorted, best)
		limit = best.order
		if before {
			if limit == math.MinInt32 {
				return sorted
			}
			limit--
		}
	}
}

// defaultLists makes the usual lists of references for a slice.
//
// Parameters:
//   - h: the header of the slice.
//   - current: the current picture.
func (b *referenceBuffer) defaultLists(h *header, current *picture) (lists [2][]reference) {
	if h.kind != bidirectionalSlice {
		lists[0] = appendDefault(nil, b.short, false, h.structure)
		lists[0] = appendDefault(lists[0], b.long[:], true, h.structure)
	} else {
		position := current.fieldOrder(h.structure)
		for list := range lists {
			sorted := appendSorted(nil, b.short, position, list == 0)
			sorted = appendSorted(sorted, b.short, position, list == 1)
			lists[list] = appendDefault(nil, sorted, false, h.structure)
			lists[list] = appendDefault(lists[list], b.long[:], true, h.structure)
		}
		same := func(a, b reference) bool { return a.picture.buffer == b.picture.buffer }
		if len(lists[1]) > 1 && slices.EqualFunc(lists[0], lists[1], same) {
			lists[1][0], lists[1][1] = lists[1][1], lists[1][0]
		}
	}
	return lists
}

// setReferences makes the lists of references for a slice. An error shows that a reference is absent and that no other
// picture can replace it.
//
// Parameters:
//   - b: the pictures.
//   - avoidGray: replace pictures without samples, if there is a different picture.
//
// The result missing is true if a different picture replaces an absent one.
func (s *slice) setReferences(b *referenceBuffer, avoidGray bool) (missing bool, err error) {
	defaults := b.defaultLists(&s.header, s.picture)
	var first [2]reference
	for list := range s.listCount {
		references := &s.references[list]
		*references = [48]reference{}
		copy(references[:32], defaults[list])
		for i := range s.referenceCounts[list] {
			if p := references[i].picture; p != nil && p.pictureFormat != s.picture.pictureFormat {
				references[i] = reference{}
			}
		}
		first[list] = references[0]
	}
	for list := range s.listCount {
		if err := s.changeOrder(b, list); err != nil {
			return false, err
		}
	}
	for list := range s.listCount {
		for i := range s.referenceCounts[list] {
			r := &s.references[list][i]
			if !r.exists(s.structure) {
				missing = true
				if !first[list].exists(s.structure) {
					return missing, invalid("reference")
				}
				*r = first[list]
			}
			if !avoidGray || !r.picture.gray {
				continue
			}
			for j := range s.listCount {
				if other := &first[(list+j)&1]; other.exists(s.structure) && !other.picture.gray {
					*r = *other
					break
				}
			}
		}
		if s.adaptive {
			for i := range s.referenceCounts[list] {
				p := s.references[list][i].picture
				s.references[list][16+2*i] = newReference(p, topField, 0)
				s.references[list][17+2*i] = newReference(p, bottomField, 0)
			}
		}
	}
	return missing, nil
}

// changeOrder changes the order of the references with the data from the header.
//
// Parameters:
//   - b: the references.
//   - list: the list.
func (s *slice) changeOrder(b *referenceBuffer, list int) error {
	references, count := &s.references[list], s.referenceCounts[list]
	number, limit := s.currentNumber()
	for index, change := range s.changes[list] {
		var found *picture
		var fields structure
		id := int(change.value)
		if change.operation < 2 {
			if id >= limit {
				return invalid("difference between the numbers of references")
			}
			if change.operation == 0 {
				number -= id + 1
			} else {
				number += id + 1
			}
			number &= limit - 1
			id = number
			var frame int
			frame, fields = splitNumber(number, s.structure)
			for _, p := range slices.Backward(b.short) {
				if p.frameNumber == frame && p.used&fields != 0 {
					found = p
					break
				}
			}
		} else {
			var i int
			i, fields = splitNumber(id, s.structure)
			if i > 31 {
				return invalid("index of a reference")
			}
			if i < len(b.long) && b.long[i] != nil && b.long[i].used&fields != 0 {
				found = b.long[i]
			}
		}
		if found == nil || found.pictureFormat != s.picture.pictureFormat {
			references[index] = reference{}
			continue
		}
		// Move the entry to its new position.
		at := index
		for ; at+1 < count; at++ {
			if r := &references[at]; r.picture != nil && r.picture.long == found.long && r.number == id {
				break
			}
		}
		copy(references[index+1:at+1], references[index:at])
		references[index] = newReference(found, fields, id)
	}
	return nil
}

// setImplicitWeights calculates the weights from the distances between the pictures.
//
// Parameters:
//   - field: the field for macroblocks from fields in a frame, or -1.
func (s *slice) setImplicitWeights(field int) {
	w := &s.weights
	position := s.picture.fieldOrder(s.structure)
	first, last := 0, s.referenceCounts
	fields := [2]int{0, 1}
	if field >= 0 {
		position = s.picture.fieldOrders[field]
		first, last = 16, [2]int{16 + 2*last[0], 16 + 2*last[1]}
		fields[0], fields[1] = field, field
	} else if s.referenceCounts == [2]int{1, 1} && !s.adaptive &&
		int64(s.references[0][0].order)+int64(s.references[1][0].order) == 2*int64(position) {
		return // All weights are equal.
	}
	w.mode, w.chroma, w.shifts = weightImplicit, true, [2]uint{5, 5}
	for i := first; i < last[0]; i++ {
		a := &s.references[0][i]
		for j := first; j < last[1]; j++ {
			b := &s.references[1][j]
			value := 32
			if !a.picture.long && !b.picture.long && distance8(b.order, a.order) != 0 {
				size := distance8(b.order, a.order)
				factor := (distance8(position, a.order)*((16384+max(size, -size)>>1)/size) + 32) >> 8
				if factor >= -64 && factor <= 128 {
					value = 64 - factor
				}
			}
			for _, field := range fields {
				w.implicit[i][j][field] = int16(value)
			}
		}
	}
}
