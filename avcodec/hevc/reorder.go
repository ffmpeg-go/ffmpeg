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

package hevc

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/reorder"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	reorder.Register(avcodec.HEVC, &reorder.Codec{
		Waiting: 2 * mostPictures,
		New: func(codec cbs.Codec, delay int, q *reorder.Queue) reorder.Finder {
			q.Next = -delay
			return &pictureFinder{syntax: codec.(*syntax), sequence: -1, highest: math.MinInt32}
		},
	})
}

// pictureFinder finds the positions of the pictures in a stream. It implements [reorder.Finder].
type pictureFinder struct {
	syntax    *syntax
	sequence  int // The sequence of the last picture. It is -1 before the first picture.
	reference int // The position of the last picture that sets the high bits.
	highest   int // The highest position in the sequence.
}

// Find implements [reorder.Finder].
func (f *pictureFinder) Find(units []cbs.Unit, q *reorder.Queue) error {
	for _, u := range units {
		h, isSlice := u.Content.(*RawSlice)
		if !isSlice || !h.FirstSliceSegmentInPicFlag {
			continue
		}
		sps := f.syntax.sets.activeSPS
		if sps == nil {
			return fmt.Errorf("no sequence parameter set is active: %w", avutil.ErrInvalidData)
		}
		position := 0
		if u.Type == unitInstantRefresh || u.Type == unitInstantLast {
			f.sequence = q.NextSequence(f.sequence)
		} else {
			position = pictureOrder(f.reference, h.PicOrderCntLsb, sps.Log2MaxPicOrderCntLsbMinus4+4, byte(u.Type))
		}
		if isOrderReference(h.NuhTemporalIDPlus1-1, byte(u.Type)) {
			f.reference = position
		}
		return f.add(position, q)
	}
	return reorder.ErrNoPicture
}

// add gives a picture to the queue.
//
// Parameters:
//   - position: the position in the output order.
//   - q: the queue.
func (f *pictureFinder) add(position int, q *reorder.Queue) error {
	if f.sequence == -1 {
		vps := f.syntax.sets.activeVPS
		if vps == nil {
			return fmt.Errorf("no video parameter set is active: %w", avutil.ErrInvalidData)
		}
		// The first times belong to the pictures that the decoder gives before this picture.
		first := vps.Ordering.SubLayers[0]
		latency := first.MaxNumReorderPics
		if first.MaxLatencyIncreasePlus1 != 0 {
			latency += first.MaxLatencyIncreasePlus1 - 1
		}
		q.Next, f.sequence = position-latency, q.Sequence()
	}
	f.highest = max(f.highest, position)
	if q.Next > f.highest {
		q.StartSequence()
		f.highest = position
	}
	if position < q.Next && f.sequence == q.Sequence() {
		q.ShiftSequence(q.Next - position)
		q.Next = position
	}
	q.Add(position, 1)
	return nil
}
