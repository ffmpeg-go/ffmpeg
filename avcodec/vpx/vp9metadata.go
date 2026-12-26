// Bitstream filter vp9_metadata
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

// Ported to Go from libavcodec/bsf/vp9_metadata.c in FFmpeg 9.1.

package vpx

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "vp9_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.VP9}, Options: []string{"color_space", "color_range"},
	})
}

// metadata changes the colors of a VP9 stream. A negative number keeps the value of the stream.
type metadata struct {
	space, limits int
	warn          func(text string)
	told          map[string]bool // The warnings that the filter already gave.
}

// newMetadata makes the filter vp9_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	m := &metadata{
		space: options.NamedInt("color_space", -1, -1, colorRGB, map[string]int{
			"unknown": 0, "bt601": colorBT601, "bt709": 2, "smpte170": 3, "smpte240": 4, "bt2020": 5, "rgb": colorRGB,
		}),
		limits: options.NamedInt("color_range", -1, -1, 1, map[string]int{"tv": 0, "pc": 1}),
		warn:   format.Warn,
		told:   map[string]bool{},
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, m.update)
}

// warnOnce gives a warning, but only one time.
//
// Parameters:
//   - text: the warning.
func (m *metadata) warnOnce(text string) {
	if !m.told[text] && m.warn != nil {
		m.told[text] = true
		m.warn(text)
	}
}

// update is a [cbs.Update].
func (m *metadata) update(units []cbs.Unit, _ *avcodec.Packet) ([]cbs.Unit, error) {
	for _, u := range units {
		h, ok := u.Content.(*RawVP9Frame)
		if !ok {
			continue
		}
		profile := h.Profile()
		switch {
		case !h.IsInter || h.IntraOnly && profile > 0:
			m.updateColor(&h.RawVP9Color, profile)
		case h.IntraOnly && m.space >= 0 && m.space != colorBT601:
			m.warnOnce("Frames with only intra prediction always have the color space BT.601 in the profile 0.")
		}
	}
	return units, nil
}

// updateColor changes the colors of a frame.
//
// Parameters:
//   - h: the colors.
//   - profile: the profile of the stream.
func (m *metadata) updateColor(h *RawVP9Color, profile int) {
	switch {
	case m.space == colorRGB && profile&1 == 0:
		m.warnOnce("The profiles 0 and 2 cannot have the color space RGB.")
	case m.space >= 0:
		h.ColorSpace = m.space
	}
	if m.limits >= 0 {
		h.ColorRange = m.limits > 0
	}
	if h.ColorSpace == colorRGB {
		if !h.ColorRange {
			m.warnOnce("The color space RGB always has the full range.")
		}
		h.ColorRange = true
	}
}
