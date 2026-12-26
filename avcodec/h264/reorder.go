// Positions of the pictures for the filter dts2pts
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

// Ported to Go from libavcodec/bsf/dts2pts.c in FFmpeg 9.1.

package h264

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/reorder"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	reorder.Register(avcodec.H264, &reorder.Codec{
		Waiting: 4 * mostFrames, Types: []int{unitSPS, unitPPS, unitKeySlice, unitSlice},
		New: func(codec cbs.Codec, delay int, q *reorder.Queue) reorder.Finder {
			q.Next = -2 * delay
			return &pictureFinder{syntax: codec.(*syntax), last: math.MinInt32, highest: math.MinInt32}
		},
	})
}

// pictureFinder finds the positions of the pictures in a stream. It implements [reorder.Finder].
type pictureFinder struct {
	syntax   *syntax
	order    order
	distance int // The smallest difference between the positions of two pictures, or zero if it is not known.
	last     int // The position of the last picture.
	highest  int // The highest position in the sequence.
}

// Find implements [reorder.Finder].
func (f *pictureFinder) Find(units []cbs.Unit, q *reorder.Queue) error {
	const mostPictures = 2
	pictures, hasSlices := 0, false
	for _, u := range units {
		h, isSlice := u.Content.(*RawSlice)
		if !isSlice {
			continue
		}
		hasSlices = true
		if u.Type == unitKeySlice {
			f.order.start()
		}
		sps := f.syntax.sets.activeSPS
		if sps == nil {
			return fmt.Errorf("no sequence parameter set is active: %w", avutil.ErrInvalidData)
		}
		position, picture, err := f.position(&h.RawSliceHeader, sps)
		if err != nil {
			return err
		}
		if position == f.last {
			continue // This is a different slice of the same picture. FFmpeg also removes a second field that has this position.
		}
		if pictures++; pictures > mostPictures {
			return fmt.Errorf("the packet has more than two pictures: %w", avutil.ErrInvalidData)
		}
		f.measure(position, sps.FrameMBsOnlyFlag, q)
		f.last, f.highest = position, max(f.highest, position)
		f.add(position, picture, sps.FrameMBsOnlyFlag, q)
	}
	if !hasSlices {
		return reorder.ErrNoPicture
	}
	return nil
}

// position returns the position of a picture and the fields that it contains.
//
// Parameters:
//   - h: the header of a slice.
//   - sps: the active set.
func (f *pictureFinder) position(h *RawSliceHeader, sps *RawSPS) (position int, picture structure, err error) {
	set := SPS{
		FrameNumberBits: sps.Log2MaxFrameNumMinus4 + 4, OrderType: uint8(sps.PicOrderCntType), OrderBits: sps.Log2MaxPicOrderCntLsbMinus4 + 4,
		OffsetForNonReference: int32(sps.OffsetForNonRefPic), OffsetForBottom: int32(sps.OffsetForTopToBottomField),
	}
	for _, offset := range sps.OffsetForRefFrame[:sps.NumRefFramesInPicOrderCntCycle] {
		set.OffsetsForReference = append(set.OffsetsForReference, int32(offset))
	}
	picture = fullFrame
	if h.FieldPicFlag && !sps.FrameMBsOnlyFlag {
		picture = topField
		if h.BottomFieldFlag {
			picture = bottomField
		}
	}
	o := &f.order
	o.frameNumber, o.low, o.bottomDelta, o.deltas = h.FrameNum, h.PicOrderCntLsb, h.DeltaPicOrderCntBottom, h.DeltaPicOrderCnt
	isReference := h.NALRefIDC != 0
	fields, correct := o.calculate(&set, picture, isReference)
	if !correct {
		return 0, 0, errors.New("the position of the picture is too large")
	}
	top := 0
	if picture != bottomField {
		top = fields[0]
	}
	o.finish(isReference, h.resetsOrder(), top)
	return min(fields[0], fields[1]), picture, nil
}

// resetsOrder tells if the picture starts the output order again.
func (h *RawSliceHeader) resetsOrder() bool {
	const resetAll = 5
	if h.NALRefIDC == 0 || !h.AdaptiveRefPicMarkingModeFlag {
		return false
	}
	for _, m := range h.Markings {
		if m.MemoryManagementControlOperation == resetAll {
			return true
		}
	}
	return false
}

// measure finds the difference between the positions of two pictures. It is usually 2, but some streams have 1.
//
// Parameters:
//   - position: the position of the new picture.
//   - onlyFrames: true if the sequence has no fields.
//   - q: the queue.
func (f *pictureFinder) measure(position int, onlyFrames bool, q *reorder.Queue) {
	if f.last == math.MinInt32 {
		return
	}
	distance := max(f.last-position, position-f.last)
	if position < 0 && f.last == 0 {
		f.distance = 0
	} else if absolute := max(position, -position); absolute < f.distance {
		distance, f.distance = absolute, 0
	}
	if f.distance != 0 && f.distance <= distance || distance > math.MaxInt32 {
		return
	}
	if f.distance = distance; distance == 1 && onlyFrames {
		q.ShiftAll(1)
		q.Next -= 2
	}
}

// add gives the picture to the queue.
//
// Parameters:
//   - position: the position in the output order.
//   - picture: the fields of the picture.
//   - onlyFrames: true if the sequence has no fields.
//   - q: the queue.
func (f *pictureFinder) add(position int, picture structure, onlyFrames bool, q *reorder.Queue) {
	fields := 1
	if picture == fullFrame {
		fields = 2
	}
	if onlyFrames && f.distance != 0 {
		fields = min(fields, f.distance)
	}
	if position < 0 {
		q.ShiftAll(fields)
		q.Next -= fields
	}
	if q.Next > f.highest {
		// The positions started again, such as at a key frame.
		q.StartSequence()
		f.highest = f.last
	}
	q.Add(position, fields)
}
