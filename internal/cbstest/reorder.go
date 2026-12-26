// Random streams with an output order that is different from the decoding order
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

package cbstest

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h264"
	"github.com/avsuite-go/ffmpeg/avcodec/hevc"
)

// Reorder changes a stream of H.264 or HEVC. Each packet then has only one slice, and most pictures have positions as in a usual stream:
// three pictures between two other pictures come after them in the file.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - id: the codec.
//   - packets: the units of the stream.
func Reorder(tb testing.TB, id avcodec.ID, packets [][]cbs.Unit) (file []byte) {
	tb.Helper()
	number := 0              // The number of the picture.
	sizes := map[int]int{}   // The number of bits for a position with each sequence parameter set.
	usedSPS := map[int]int{} // The sequence parameter set for each picture parameter set.
	mask := func(pps int) int { return 1<<sizes[usedSPS[pps]] - 1 }
	filter, err := cbs.NewFilter(&avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: id}},
		func(units []cbs.Unit, _ *avcodec.Packet) (list []cbs.Unit, err error) {
			offsets := [...]int{0, 4, 2, 1, 3} // The positions of the pictures in a group. The first group also has the key frame.
			position := offsets[0]
			if number > 0 {
				position = (number-1)/4*4 + offsets[1+(number-1)%4]
			}
			number++
			hasSlice := false
			for _, u := range units {
				isSlice := false
				switch h := u.Content.(type) {
				case *h264.RawSPS:
					sizes[h.SeqParameterSetID] = h.Log2MaxPicOrderCntLsbMinus4 + 4
					// Without these elements, FFmpeg decodes the pictures to find the delay.
					h.VUIParametersPresentFlag, h.VUI.BitstreamRestrictionFlag = true, true
					h.VUI.MaxNumReorderFrames, h.VUI.MaxDecFrameBuffering = 2, 16
				case *h264.RawPPS:
					usedSPS[h.PicParameterSetID] = h.SeqParameterSetID
				case *h264.RawSlice:
					h.PicOrderCntLsb, isSlice = 2*position&mask(h.PicParameterSetID), true
				case *hevc.RawSPS:
					sizes[h.SeqParameterSetID] = h.Log2MaxPicOrderCntLsbMinus4 + 4
				case *hevc.RawPPS:
					usedSPS[h.PicParameterSetID] = h.SeqParameterSetID
				case *hevc.RawSlice:
					h.PicOrderCntLsb, isSlice = position&mask(h.PicParameterSetID), true
				}
				if !isSlice || !hasSlice {
					list = append(list, u)
				}
				hasSlice = hasSlice || isSlice
			}
			return list, nil
		})
	if err != nil {
		tb.Fatal(err)
	}
	for _, units := range packets {
		p := avcodec.Packet{Data: Join(tb, id, [][]cbs.Unit{units})}
		if err := filter.Filter(&p, func(p *avcodec.Packet) error { file = append(file, p.Data...); return nil }); err != nil {
			tb.Fatal(err)
		}
	}
	return file
}
