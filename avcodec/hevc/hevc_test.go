// Tests for the HEVC headers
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

package hevc

import (
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the headers of the conformance streams HRD_A_Fujitsu_3 and NUT_A_ericsson_5, and of a stream with 10 bits.
var streams = []struct {
	units         [3]string
	width, height int
	profile       int
	reorder       int
	format        avutil.PixelFormat
	rate          avutil.Rational
}{
	{[3]string{
		"40010c01ffff0160000003000003000003000003003f970240",
		"4201010160000003000003000003000003003fa00d080f1fe5979246d871792493f9e7f3cbffffff3f9fcfcfe778001f80041eb000cdfe603d88f6" +
			"2333ca5e0092402be014d0049300492015f00a68024990",
		"4401c19097c089",
	}, 416, 240, 1, 0, avutil.PixelFormatYUV420P, avutil.Rational{Num: 50, Den: 1}},
	{[3]string{
		"40010c04ffff01600000030080000003000003005a0000092c09",
		"42010401600000030080000003000003005a0000a00d080f165092e4b48b9007f08041",
		"4401c008c6036480",
	}, 416, 240, 1, 4, avutil.PixelFormatYUV420P, avutil.Rational{}},
	{[3]string{
		"40010c01ffff022000000300b0000003000003007815c090",
		"420101022000000300b00000030000030078a003c0801107cad8815ee45954d4244824022200",
		"4401c02864b86414c9",
	}, 1920, 1080, 2, 2, avutil.PixelFormatYUV420P10LE, avutil.Rational{}},
}

// TestParameterSets reads correct headers, and damaged forms of them.
func TestParameterSets(t *testing.T) {
	for i, c := range streams {
		var sets ParameterSets
		for _, text := range c.units {
			unit, _ := hex.DecodeString(text)
			if err := sets.Add(unit); err != nil && i != 2 {
				t.Errorf("stream %d, unit %s: %v", i, text[:4], err)
			}
			for size := 2; size < len(unit); size++ {
				damaged := sets
				_ = damaged.Add(unit[:size]) // The function must not fail with a panic.
			}
		}
		s := sets.first()
		if s == nil {
			t.Errorf("stream %d has no SPS", i)
			continue
		}
		w, h := s.Size(false)
		if w != c.width || h != c.height || s.Profile != c.profile || s.ReorderFrames != c.reorder || s.Format != c.format {
			t.Errorf("stream %d: got %dx%d, profile %d, delay %d, format %v", i, w, h, s.Profile, s.ReorderFrames, s.Format)
		}
		if rate := s.FrameRate(); c.rate.Num != 0 && rate != c.rate {
			t.Errorf("stream %d: got the rate %v, want %v", i, rate, c.rate)
		}
	}
}

// TestProperties reads the extradata of a usual stream and the message about a stream with two views.
func TestProperties(t *testing.T) {
	var extradata []byte
	for _, text := range streams[0].units {
		unit, _ := hex.DecodeString(text)
		extradata = append(append(extradata, 0, 0, 0, 1), unit...)
	}
	p := ReadProperties(extradata)
	if p.CodedWidth != 416 || p.CodedHeight != 240 || len(p.Views) != 0 {
		t.Errorf("got %+v", p)
	}
	h := &parser{}
	// The message has the precision 0 and the views 1 for the left eye and 0 for the right eye.
	h.readMessages([]byte{messageDisplays, 1, 0xAB, 0x80})
	if !h.hasViews || h.views != [2]uint32{1, 0} {
		t.Errorf("got the views %v", h.views)
	}
}
