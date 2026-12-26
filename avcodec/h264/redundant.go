// Bitstream filter h264_redundant_pps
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

// Ported to Go from libavcodec/bsf/h264_redundant_pps.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "h264_redundant_pps", New: newEqualSets, Codecs: []avcodec.ID{avcodec.H264},
	})
}

// newEqualSets makes the filter h264_redundant_pps. It moves the quantizer from the picture parameter sets to the slices. Then
// the sets are equal, and a program needs only the first one.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newEqualSets(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	var quantizers [mostPPS]int // The values in the original sets.
	return cbs.NewFilter(format, func(units []cbs.Unit, _ *avcodec.Packet) ([]cbs.Unit, error) {
		for i := range units {
			if h, ok := units[i].Content.(*RawPPS); ok {
				quantizers[h.PicParameterSetID] = h.PicInitQPMinus26
				changed := *h // The reader needs the original set for the next slices.
				changed.PicInitQPMinus26 = 0
				changed.WeightedPredFlag = true // Some sets have this flag, thus all sets must have it.
				units[i].Content = &changed
			}
		}
		for _, u := range units {
			if h, ok := u.Content.(*RawSlice); ok && (u.Type == unitSlice || u.Type == unitKeySlice) {
				h.SliceQPDelta += quantizers[h.PicParameterSetID]
			}
		}
		return units, nil
	})
}
