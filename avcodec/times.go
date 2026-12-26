// Times of decoded frames
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/decode.c in FFmpeg 9.1.

package avcodec

import "github.com/avsuite-go/ffmpeg/avutil"

// TimeGuesser selects the best time for the frames of a video decoder that changes the order of the pictures. Some files
// have incorrect presentation times, and some have incorrect decoding times.
type TimeGuesser struct {
	started              bool
	lastPTS, lastDTS     int64
	faultyPTS, faultyDTS int // The number of times that do not increase.
}

// Guess returns the time of a frame. Call it for each frame in the output order.
//
// Parameters:
//   - pts: the presentation time of the packet that contains the frame, or avutil.NoTimestamp.
//   - dts: the decoding time of the packet after which the decoder returned the frame, or avutil.NoTimestamp.
func (g *TimeGuesser) Guess(pts, dts int64) int64 {
	if !g.started {
		g.started, g.lastPTS, g.lastDTS = true, avutil.NoTimestamp, avutil.NoTimestamp
	}
	hasPTS, hasDTS := pts != avutil.NoTimestamp, dts != avutil.NoTimestamp
	if hasDTS {
		if dts <= g.lastDTS {
			g.faultyDTS++
		}
		g.lastDTS = dts
	} else if hasPTS {
		g.lastDTS = pts
	}
	if hasPTS {
		if pts <= g.lastPTS {
			g.faultyPTS++
		}
		g.lastPTS = pts
	} else if hasDTS {
		g.lastPTS = dts
	}
	if hasPTS && (g.faultyPTS <= g.faultyDTS || !hasDTS) {
		return pts
	}
	return dts
}
