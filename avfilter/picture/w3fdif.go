// The filter w3fdif.
// Copyright (c) 2012 British Broadcasting Corporation, All Rights Reserved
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

// Ported to Go from libavfilter/vf_w3fdif.c in FFmpeg 9.1.

package picture

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// fieldFormats are the pixel formats of the filters w3fdif and estdif.
const fieldFormats = pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + pixels.YUVAlphaFormats16 + pixels.GrayFormats +
	"gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap gbrap10 gbrap12 gbrap16"

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "w3fdif", Description: "Apply Martin Weston three field deinterlace.", Options: []string{"filter", "mode", "parity", "deint"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			filter := weston{near: 16384, high: [3]int32{4096, -2048, 0}}
			if o.NamedInt("filter", 1, 0, 1, map[string]int{"simple": 0, "complex": 1}) == 1 {
				filter = weston{near: 17236, far: -852, high: [3]int32{5570, -3801, 1016}}
			}
			return &deinterlacer{fieldSettings: newFieldSettings(c, o, fieldFormats, readFieldMode(o)), rowFilter: filter}, nil
		},
	})
}

// readFieldMode reads the option mode. The result is true if the filter sends a frame for each field.
//
// Parameters:
//   - o: the options.
func readFieldMode(o *avutil.Options) bool {
	return o.NamedInt("mode", 1, 0, 1, map[string]int{"frame": 0, "field": 1}) == 1
}

// weston adds the low frequencies from the current field and the high frequencies from the two adjacent fields. The factors
// are from the publication PH-2071 of the BBC. They have 15 bits after the binary point.
type weston struct {
	near, far int32    // The factors for the rows of the current field at the distances 1 and 3.
	high      [3]int32 // The factors for the rows of the other fields at the distances 0, 2 and 4.
}

// westonRow calculates one row.
//
// Parameters:
//   - dst: the row.
//   - r: the rows near it.
//   - f: the factors.
type westonRow func(dst []uint16, r *fieldRows, f weston)

// westonRows is the function with vectors, if the computer has them.
var westonRows = kernel.New[westonRow](westonRowPlain)

// checkSize implements rowFilter.
func (weston) checkSize(in *avfilter.Link) error {
	if in.Height < 3 || in.PixelFormat.Descriptor().PlaneHeight(1, in.Height) < 2 {
		return errors.New("the picture must have a minimum of 3 rows, and its color planes a minimum of 2 rows")
	}
	return nil
}

// filterRow implements rowFilter.
func (f weston) filterRow(dst []uint16, r *fieldRows) {
	// The nearest row of the same field replaces a row outside the picture.
	for i := range r.same {
		rows := &r.same[i]
		for j := 1; j >= 0; j-- {
			if rows[j] == nil {
				rows[j] = rows[j+1]
			}
			if rows[4-j] == nil {
				rows[4-j] = rows[3-j]
			}
		}
	}
	if r.y < 3 {
		r.farAbove = r.above[1]
	}
	if r.y+3 >= r.height {
		r.farBelow = r.below[1]
	}
	if r.limit > vectorLimit {
		westonRowPlain(dst, r, f)
	} else {
		westonRows.Best(dst, r, f)
	}
}

// westonRowPlain is the plain version of [westonRows].
//
// Parameters: refer to [westonRow].
func westonRowPlain(dst []uint16, r *fieldRows, f weston) {
	above, below, farAbove, farBelow := r.above[1][:len(dst)], r.below[1][:len(dst)], r.farAbove[:len(dst)], r.farBelow[:len(dst)]
	first, second := &r.same[0], &r.same[1]
	limit := int32(r.limit) << 15
	for x := range dst {
		// The sum can become too large with 16 bits. The result is then negative, as in FFmpeg.
		sum := f.near*(int32(above[x])+int32(below[x])) + f.far*(int32(farAbove[x])+int32(farBelow[x])) +
			f.high[0]*(int32(first[2][x])+int32(second[2][x])) +
			f.high[1]*(int32(first[1][x])+int32(first[3][x])+int32(second[1][x])+int32(second[3][x])) +
			f.high[2]*(int32(first[0][x])+int32(first[4][x])+int32(second[0][x])+int32(second[4][x]))
		dst[x] = uint16(min(max(sum, 0), limit) >> 15)
	}
}
