// Tests for the H.264 headers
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

package h264

import (
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
)

// unit returns the payload of a NAL unit without its header.
//
// Parameters:
//   - text: the unit in hexadecimal digits.
func unit(text string) []byte {
	data, _ := hex.DecodeString(text)
	return nal.Payload(data, 1)[1:]
}

// TestParameterSets reads headers of the conformance streams, and damaged forms of them.
func TestParameterSets(t *testing.T) {
	for _, c := range []struct {
		name, sps, pps string
		width, height  int
		grade          int
		framesOnly     bool
		ticks, clock   uint32
	}{
		{"with timing", "2742e0158d8d6162742000007d20001d4c1c0000030249f00000493e03ef706000003d0900001e8481f7b81f183258", "28ce0815c8",
			176, 144, 512 | 66, true, 1001, 60000},
		{"with fields", "274d601e8c958168f240", "28da8e20", 720, 480, 77, false, 0, 0},
		{"small", "6742a00ad5d228589c80", "68c92388", 176, 144, 66, true, 0, 0},
	} {
		var sets ParameterSets
		sps, pps := unit(c.sps), unit(c.pps)
		if err := sets.AddSPS(sps, false); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if err := sets.AddPPS(pps); err != nil || sets.PPS[0].SPS != sets.SPS[0] {
			t.Errorf("%s: the PPS is not correct: %v", c.name, err)
		}
		s := sets.SPS[0]
		if w, h := s.Size(); w != c.width || h != c.height || s.Grade().Or(0) != c.grade || s.FramesOnly != c.framesOnly {
			t.Errorf("%s: got %dx%d, profile %d, frames only %v; want %+v", c.name, w, h, s.Grade().Or(0), s.FramesOnly, c)
		}
		if s.UnitsInTick != c.ticks || s.TimeScale != c.clock {
			t.Errorf("%s: got the time unit %d/%d, want %d/%d", c.name, s.UnitsInTick, s.TimeScale, c.ticks, c.clock)
		}
		// The functions must not fail with a panic for a part of the data.
		for size := range sps {
			_ = sets.AddSPS(sps[:size], size%2 == 0)
		}
		for size := range pps {
			_ = sets.AddPPS(pps[:size])
		}
	}
}

// TestOrder calculates the positions of pictures for each method of the standard.
func TestOrder(t *testing.T) {
	type picture struct {
		number, low int
		delta       int
		reference   bool
		want        int
	}
	for _, c := range []struct {
		name     string
		sps      SPS
		pictures []picture
	}{
		{"low bits", SPS{OrderBits: 4, FrameNumberBits: 4}, []picture{
			{0, 0, 0, true, 0}, {1, 8, 0, true, 8}, {2, 4, 0, false, 4}, {2, 14, 0, true, 14}, {3, 2, 0, true, 18},
		}},
		{"expected distance", SPS{
			OrderType: 1, FrameNumberBits: 4, OffsetsForReference: []int32{2, 4}, OffsetForNonReference: -1,
		}, []picture{{0, 0, 0, true, 0}, {1, 0, 0, true, 2}, {2, 0, 0, false, 1}, {2, 0, 1, true, 7}, {3, 0, 0, true, 8}}},
		{"frame number", SPS{OrderType: 2, FrameNumberBits: 2}, []picture{
			{0, 0, 0, true, 0}, {1, 0, 0, true, 2}, {2, 0, 0, false, 3}, {2, 0, 0, true, 4}, {3, 0, 0, true, 6}, {0, 0, 0, true, 8},
		}},
	} {
		var o order
		o.start()
		for i, p := range c.pictures {
			o.frameNumber, o.low, o.bottomDelta, o.deltas = p.number, p.low, 0, [2]int{p.delta, 0}
			fields, correct := o.calculate(&c.sps, fullFrame, p.reference)
			if got := min(fields[0], fields[1]); !correct || got != p.want {
				t.Errorf("%s, picture %d: got %d, want %d", c.name, i, got, p.want)
			}
			o.finish(p.reference, false, fields[0])
		}
	}
}
