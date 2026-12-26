// queue for closed captions
// Copyright (c) 2023 LTN Global Communications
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

// Ported to Go from libavfilter/ccfifo.c in FFmpeg 9.1.

// Package captions gives each video frame the correct quantity of closed captions after a change of the frame rate.
package captions

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	captionSize = 3   // The number of bytes in a caption.
	queueLimit  = 128 // The largest number of captions in each list of a queue.
	padding     = "\xfa\x00\x00"
)

// share is the number of captions in one frame.
type share struct{ all, analog int }

// shares has the number of captions for each frame rate. Refer to ANSI/CTA-708-E, section 4.3.6.1.
var shares = map[avutil.Rational]share{
	{Num: 15, Den: 1}: {40, 4},
	{Num: 24, Den: 1}: {25, 3}, {Num: 24000, Den: 1001}: {25, 3},
	{Num: 30, Den: 1}: {20, 2}, {Num: 30000, Den: 1001}: {20, 2},
	{Num: 60, Den: 1}: {10, 1}, {Num: 60000, Den: 1001}: {10, 1},
}

// Queue takes the captions from the input frames of a filter and distributes them to the output frames. A nil queue does not change
// the frames.
type Queue struct {
	share
	found           bool     // The filter received captions.
	analog, digital []string // The captions of the standards CTA-608 and CTA-708 that no frame has at this time.
}

// NewQueue returns a queue, or nil if no standard gives the number of captions for the frame rate.
//
// Parameters:
//   - rate: the frame rate of the output.
func NewQueue(rate avutil.Rational) *Queue {
	s, ok := shares[rate]
	if !ok {
		return nil
	}
	return &Queue{share: s}
}

// Take moves the captions of an input frame to the queue.
//
// Parameters:
//   - frame: the frame.
func (q *Queue) Take(frame *avutil.Frame) {
	if q == nil {
		return
	}
	captions, ok := avutil.FindFrameData[avcodec.FrameCaptions](frame.SideData)
	if !ok {
		return
	}
	q.found = true
	frame.SideData = avutil.RemoveFrameData[avcodec.FrameCaptions](frame.SideData)
	for data := captions.Data; len(data) >= captionSize; data = data[captionSize:] {
		valid, digital, list := data[0]&4 != 0, data[0]&2 != 0, &q.analog
		if digital {
			list = &q.digital
		}
		if (valid || !digital) && len(*list) < queueLimit {
			*list = append(*list, data[:captionSize])
		}
	}
}

// Give adds the next captions to an output frame.
//
// Parameters:
//   - frame: the frame.
func (q *Queue) Give(frame *avutil.Frame) {
	if q == nil || !q.found {
		return
	}
	data := make([]byte, 0, q.all*captionSize)
	move := func(list *[]string, count int) {
		count = min(count, len(*list))
		for _, caption := range (*list)[:count] {
			data = append(data, caption...)
		}
		*list = (*list)[count:]
	}
	move(&q.analog, q.share.analog)
	move(&q.digital, q.all-len(data)/captionSize)
	for len(data) < cap(data) {
		data = append(data, padding...)
	}
	frame.SideData = avutil.SetFrameData(frame.SideData, avcodec.FrameCaptions{Data: string(data)})
}
