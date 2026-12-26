// Bitstream filter lcevc_metadata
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

// Ported to Go from libavcodec/bsf/lcevc_metadata.c in FFmpeg 9.1.

package lcevc

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "lcevc_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.LCEVC},
		Options: []string{
			"overscan_appropriate_flag", "video_format", "video_full_range_flag", "colour_primaries", "transfer_characteristics",
			"matrix_coefficients", "chroma_sample_loc_type", "delete_filler",
		},
	})
}

// newMetadata makes the filter lcevc_metadata. It adds usability information, and removes the blocks without a function.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	display, hasDisplay := newDisplay(options)
	deleteFiller := options.Bool("delete_filler", false)
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, func(units []cbs.Unit, _ *avcodec.Packet) ([]cbs.Unit, error) {
		if hasDisplay {
			addDisplay(units, display)
		}
		if deleteFiller {
			for _, u := range units {
				if h, ok := u.Content.(*RawUnit); ok {
					h.Blocks = slices.DeleteFunc(h.Blocks, func(b RawBlock) bool { return b.Type == Filler })
				}
			}
		}
		return units, nil
	})
}

// newDisplay makes the usability information from the options. The result tells if there is such an option.
//
// Parameters:
//   - options: the options of the filter.
func newDisplay(options *avutil.Options) (h RawDisplay, changed bool) {
	h = RawDisplay{
		VideoFormat: unknownFormat, ColourPrimaries: unknownColor, TransferCharacteristics: unknownColor, MatrixCoefficients: unknownColor,
	}
	// A negative option has no effect.
	number := func(name string, v *int, most int) bool { return h2645.Set(v, options.Int(name, -1, -1, most)) }
	flag := func(name string, v *bool) bool {
		option := options.AutoBool(name)
		*v = option > 0
		return option >= 0
	}
	h.OverscanInfoPresentFlag = flag("overscan_appropriate_flag", &h.OverscanAppropriateFlag)

	hasFormat := number("video_format", &h.VideoFormat, mostVideoFormat)
	hasRange := flag("video_full_range_flag", &h.VideoFullRangeFlag)
	hasPrimaries := number("colour_primaries", &h.ColourPrimaries, 255)
	hasTransfer := number("transfer_characteristics", &h.TransferCharacteristics, 255)
	hasMatrix := number("matrix_coefficients", &h.MatrixCoefficients, 255)
	h.ColourDescriptionPresentFlag = hasPrimaries || hasTransfer || hasMatrix
	h.VideoSignalTypePresentFlag = hasFormat || hasRange || h.ColourDescriptionPresentFlag

	h.ChromaLocInfoPresentFlag = number("chroma_sample_loc_type", &h.ChromaSampleLocTypeTopField, mostChromaSample)
	h.ChromaSampleLocTypeBottomField = h.ChromaSampleLocTypeTopField
	return h, h.OverscanInfoPresentFlag || h.VideoSignalTypePresentFlag || h.ChromaLocInfoPresentFlag
}

// addDisplay adds usability information after the first global configuration of a packet.
//
// Parameters:
//   - units: the units of the packet.
//   - display: the information.
func addDisplay(units []cbs.Unit, display RawDisplay) {
	for _, u := range units {
		h, ok := u.Content.(*RawUnit)
		if !ok {
			continue
		}
		i := slices.IndexFunc(h.Blocks, func(b RawBlock) bool { return b.Type == GlobalConfig })
		if i >= 0 {
			info := &RawAdditionalInfo{Type: InfoDisplay, Display: display}
			h.Blocks = slices.Insert(h.Blocks, i+1, RawBlock{Type: AdditionalInfo, Payload: info})
			return
		}
	}
}
