// Bitstream filter vvc_metadata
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

// Ported to Go from libavcodec/bsf/h266_metadata.c in FFmpeg 9.1.

package vvc

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "vvc_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.VVC}, Options: []string{"aud"},
	})
}

// newMetadata returns the filter that adds or removes the access unit delimiters.
//
// Parameters:
//   - format: the format of the stream.
//   - options: the options of the filter.
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	delimiter := cbs.ElementOption(options, "aud")
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, func(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
		hasDelimiter := len(units) > 0 && units[0].Type == unitDelimiter
		switch {
		case hasDelimiter && delimiter == cbs.Remove:
			units = units[1:]
		case !hasDelimiter && p != nil && delimiter == cbs.Insert:
			u, err := newDelimiter(units)
			if err != nil {
				return nil, err
			}
			units = slices.Insert(units, 0, u)
		}
		return units, nil
	})
}

// newDelimiter makes an access unit delimiter.
//
// Parameters:
//   - units: the units of the packet.
func newDelimiter(units []cbs.Unit) (cbs.Unit, error) {
	// picTypes contains the value of aud_pic_type that permits a type of slice. A larger value permits more types.
	picTypes := [...]int{sliceB: 2, sliceP: 1, sliceI: 0}
	d := &RawAUD{RawNALUnitHeader: RawNALUnitHeader{NALUnitType: unitDelimiter, NuhTemporalIDPlus1: 9}}
	var picture *RawPictureHeader
	isFirst := true // The packet can have the pictures of more than one layer. The first slice is important.
	for _, u := range units {
		content, ok := u.Content.(interface{ header() *RawNALUnitHeader })
		if !ok {
			continue
		}
		d.NuhTemporalIDPlus1 = min(d.NuhTemporalIDPlus1, content.header().NuhTemporalIDPlus1)
		switch h := u.Content.(type) {
		case *RawPH:
			picture = &h.RawPictureHeader
		case *RawSlice:
			d.NuhLayerID = h.NuhLayerID
			d.PicType = max(d.PicType, picTypes[h.SliceType])
			if isFirst && h.PictureHeaderInSliceHeaderFlag {
				picture = &h.PictureHeader
			}
			isFirst = false
		}
	}
	if picture == nil {
		return cbs.Unit{}, fmt.Errorf("the packet has no header of a picture: %w", avutil.ErrInvalidData)
	}
	d.IRAPOrGDRFlag = picture.GDROrIRAPPicFlag
	return cbs.Unit{Type: unitDelimiter, Content: d}, nil
}
