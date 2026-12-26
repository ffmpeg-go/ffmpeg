// Bitstream filter apv_metadata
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

// Ported to Go from libavcodec/bsf/apv_metadata.c in FFmpeg 9.1.

package apv

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "apv_metadata", New: newFilter, Codecs: []avcodec.ID{avcodec.APV},
		Options: []string{"color_primaries", "transfer_characteristics", "matrix_coefficients", "full_range_flag", "delete_filler"},
	})
}

// filter changes the colors of the primary frames, and removes bytes without a function. A negative number keeps the value of
// the stream.
type filter struct {
	primaries, transfer, matrix, fullRange int
	deleteFiller                           bool
}

// newFilter makes the filter apv_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newFilter(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	f := &filter{
		primaries:    options.Int("color_primaries", -1, -1, 255),
		transfer:     options.Int("transfer_characteristics", -1, -1, 255),
		matrix:       options.Int("matrix_coefficients", -1, -1, 255),
		fullRange:    options.NamedInt("full_range_flag", -1, -1, 1, map[string]int{"tv": 0, "pc": 1}),
		deleteFiller: options.Int("delete_filler", 0, 0, 1) != 0,
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, f.update)
}

// update is a [cbs.Update].
func (f *filter) update(units []cbs.Unit, _ *avcodec.Packet) ([]cbs.Unit, error) {
	for _, u := range units {
		if h, ok := u.Content.(*RawFrame); ok && u.Type == UnitPrimaryFrame {
			f.updateColor(&h.RawFrameHeader)
		}
	}
	if f.deleteFiller {
		units = slices.DeleteFunc(units, deleteFiller)
	}
	return units, nil
}

// updateColor changes the colors of a frame.
//
// Parameters:
//   - h: the header of the frame.
func (f *filter) updateColor(h *RawFrameHeader) {
	changed := h2645.Set(&h.ColorPrimaries, f.primaries)
	changed = h2645.Set(&h.TransferCharacteristics, f.transfer) || changed
	changed = h2645.Set(&h.MatrixCoefficients, f.matrix) || changed
	if f.fullRange >= 0 {
		h.FullRangeFlag, changed = f.fullRange > 0, true
	}
	h.ColorDescriptionPresentFlag = h.ColorDescriptionPresentFlag || changed
}

// deleteFiller removes the bytes without a function from a unit. The result is true if the unit has no other contents.
//
// Parameters:
//   - u: the unit.
func deleteFiller(u cbs.Unit) (empty bool) {
	switch h := u.Content.(type) {
	case *RawFillerUnit:
		return true
	case *RawInformation:
		h.FillerSize = 0
	case *RawFrame:
		h.FillerSize = 0
		for i := range h.Tiles {
			h.Tiles[i].Dummy = nil
		}
	case *RawMetadata:
		h.FillerSize = 0
		h.Payloads = slices.DeleteFunc(h.Payloads, func(p RawPayload) bool { return p.Type == MetadataFiller })
		return len(h.Payloads) == 0
	}
	return false
}
