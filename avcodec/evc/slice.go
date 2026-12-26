// Headers of the slices of EVC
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

// Ported to Go from libavcodec/evc_parse.c and libavcodec/evc_parse.h in FFmpeg 9.1.

package evc

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of slices.
const (
	sliceB = 0
	sliceP = 1
	sliceI = 2
)

// slice contains the elements of the header of a slice that the program uses.
type slice struct {
	sps   *sps
	kind  int
	order int // The low bits of the position of the picture.
}

// readSlice reads the header of a slice.
//
// Parameters:
//   - r: the unit after its header.
//   - isKey: true if the picture is a key frame.
func (s *sets) readSlice(r *bitio.Reader, isKey bool) (h slice, err error) {
	id := r.UE()
	if id >= mostPPS || s.pps[id] == nil || s.sps[s.pps[id].sps] == nil {
		return h, invalid("header of a slice")
	}
	pps := s.pps[id]
	h.sps = s.sps[pps.sps]
	if pps.hasTiles {
		hasOneTile := r.Flag()
		r.Skip(pps.tileIDBits)
		if !hasOneTile && !skipTiles(r, pps) {
			return h, invalid("header of a slice")
		}
	}
	h.kind = int(r.UE())
	if isKey {
		r.Skip(1)
	}
	if h.sps.hasMergeOffsets && (h.kind == sliceB || h.kind == sliceP) {
		r.Skip(1)
	}
	if h.sps.hasLoopFilter {
		skipLoopFilter(r, h.sps.Chroma)
	}
	if !isKey && h.sps.hasOrder {
		h.order = int(r.Bits(h.sps.orderBits))
	}
	return h, nil
}

// skipTiles reads the list of the tiles in a slice. The result is false if it is not correct.
//
// Parameters:
//   - r: the reader.
//   - pps: the set of the picture.
func skipTiles(r *bitio.Reader, pps *pps) bool {
	if !pps.hasArbitrarySlices || !r.Flag() {
		r.Skip(pps.tileIDBits) // The last tile.
		return true
	}
	count := int(r.UE()) + 2
	if count > mostTiles {
		return false
	}
	skipUE(r, count-1)
	return true
}

// skipLoopFilter reads the parameters of the adaptive loop filter.
//
// Parameters:
//   - r: the reader.
//   - chroma: the number of the chroma format.
func skipLoopFilter(r *bitio.Reader, chroma int) {
	const separate = 3 // In the format 4:4:4, each color component has its own filter.
	components := uint32(0)
	isEnabled := r.Flag()
	if isEnabled {
		r.Skip(6)
		if components = r.Bits(2); components > 0 && (chroma == 1 || chroma == 2) {
			r.Skip(5)
		}
	}
	if chroma != separate {
		return
	}
	// FFmpeg reads these elements before it knows the components if the filter is not enabled.
	r.Skip(6 * bits.OnesCount32(components))
	if !isEnabled {
		r.Skip(2)
	}
}

// order calculates the positions of the pictures in the output order.
type order struct {
	position int
	previous int // The position of the last picture of the lowest temporal layer.
	offset   int // The number of the picture in its group.
}

// next calculates the position of a picture. The result is false if the temporal layer is not possible.
//
// Parameters:
//   - h: the header of a slice of the picture.
//   - isKey: true if the picture is a key frame.
//   - layer: the temporal layer.
func (o *order) next(h *slice, isKey bool, layer int) bool {
	if h.sps.hasOrder {
		o.previous = o.position
		if isKey {
			o.position = h.order
		} else {
			o.position = completeOrder(o.position, h.order, h.sps.orderBits)
		}
		return true
	}
	if isKey {
		o.position, o.offset = 0, -1
		return true
	}

	size := 1 << h.sps.groupBits
	switch {
	case layer > bits.Len(uint(size-1)):
		return false
	case layer == 0:
		o.previous += size
		o.position, o.offset = o.previous, 0
		return true
	}
	// The temporal layer of a picture depends on its number in the group.
	if o.offset = (o.offset + 1) % size; o.offset == 0 {
		o.previous += size
	}
	for bits.Len(uint(o.offset)) != layer {
		o.offset = (o.offset + 1) % size
	}
	o.position = o.previous + (size*(2*o.offset+1)-2*size<<layer)/(1<<layer)
	return true
}

// completeOrder adds the high bits to the position of a picture. The result is near the position of the picture before it.
//
// Parameters:
//   - last: the position of the picture before it.
//   - low: the low bits.
//   - lowBits: the number of low bits.
func completeOrder(last, low, lowBits int) int {
	size := 1 << lowBits
	lastLow := last & (size - 1)
	high := last - lastLow
	switch {
	case low < lastLow && lastLow-low >= size/2:
		high += size
	case low > lastLow && low-lastLow > size/2:
		high -= size
	}
	return high + low
}
