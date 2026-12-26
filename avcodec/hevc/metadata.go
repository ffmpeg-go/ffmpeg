// Filter that changes the headers of HEVC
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

// Ported to Go from libavcodec/bsf/h265_metadata.c in FFmpeg 9.1.

package hevc

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "hevc_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.HEVC},
		Options: slices.Concat([]string{"aud"}, h2645.ChangeOptions, []string{
			"num_ticks_poc_diff_one", "width", "height", "level",
		}),
	})
}

// These are special values of the option for the level.
const (
	levelKeep = -2
	levelAuto = -1
)

// metadata changes the headers of a stream. A negative number keeps the value of the stream.
type metadata struct {
	delimiter     cbs.Element
	change        h2645.Change
	ticks         int // The number of ticks between two pictures. The value 0 removes it from the headers.
	width, height int // The size of the visible part of the picture.
	level         int
	likelyLevel   int  // The level that the filter calculated, or 0.
	warned        bool // The filter told that no level is sufficient.
	warn          func(text string)
}

// newMetadata makes the filter hevc_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	names := map[string]int{"auto": levelAuto, levelMost.name: levelMost.level}
	for _, l := range levels {
		names[l.name] = l.level
	}
	m := &metadata{
		delimiter: cbs.ElementOption(options, "aud"),
		change:    h2645.NewChange(options, mostSide),
		ticks:     options.Int("num_ticks_poc_diff_one", -1, -1, math.MaxInt32),
		width:     options.Int("width", -1, -1, mostSide),
		height:    options.Int("height", -1, -1, mostSide),
		level:     options.NamedInt("level", levelKeep, levelKeep, 0xFF, names),
		warn:      format.Warn,
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, m.update)
}

// update is a [cbs.Update].
func (m *metadata) update(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
	hasDelimiter := len(units) > 0 && units[0].Type == unitDelimiter
	switch {
	case hasDelimiter && m.delimiter == cbs.Remove:
		units = units[1:]
	case !hasDelimiter && p != nil && m.delimiter == cbs.Insert:
		units = slices.Insert(units, 0, newDelimiter(units))
	}
	if m.level == levelAuto && m.likelyLevel == 0 {
		m.likelyLevel = guessLevel(units)
	}
	for _, u := range units {
		switch h := u.Content.(type) {
		case *RawVPS:
			m.updateTiming(&h.Timing)
			m.updateLevel(&h.ProfileTierLevel)
		case *RawSPS:
			if err := m.updateSPS(h); err != nil {
				return nil, err
			}
		}
	}
	return units, nil
}

// header returns the header of a unit. All types of units have it.
func (h *RawNALUnitHeader) header() *RawNALUnitHeader { return h }

// newDelimiter makes the delimiter for a picture.
//
// Parameters:
//   - units: the units of the picture.
func newDelimiter(units []cbs.Unit) cbs.Unit {
	// picTypes contains the value of pic_type that permits a type of slice. A larger value permits more types.
	picTypes := [...]int{sliceB: 2, sliceP: 1, sliceI: 0}
	d := &RawAUD{RawNALUnitHeader: RawNALUnitHeader{NALUnitType: unitDelimiter, NuhTemporalIDPlus1: 9}}
	for _, u := range units {
		content, ok := u.Content.(interface{ header() *RawNALUnitHeader })
		if !ok {
			continue
		}
		d.NuhTemporalIDPlus1 = min(d.NuhTemporalIDPlus1, content.header().NuhTemporalIDPlus1)
		if slice, ok := u.Content.(*RawSlice); ok {
			d.NuhLayerID = slice.NuhLayerID
			d.PicType = max(d.PicType, picTypes[slice.SliceType])
		}
	}
	return cbs.Unit{Type: unitDelimiter, Content: d}
}

// updateTiming changes the unit of time. The result tells if there was a change.
//
// Parameters:
//   - h: the unit of time.
func (m *metadata) updateTiming(h *RawTiming) (changed bool) {
	if !m.change.Ticks(&h.InfoPresentFlag, &h.TimeScale, &h.NumUnitsInTick) {
		return false
	}
	if m.ticks >= 0 {
		h.POCProportionalToTimingFlag = m.ticks > 0
	}
	if m.ticks > 0 {
		h.NumTicksPOCDiffOneMinus1 = m.ticks - 1
	}
	return true
}

// updateLevel changes the level.
//
// Parameters:
//   - h: the profile and the level.
func (m *metadata) updateLevel(h *RawProfileTierLevel) {
	switch {
	case m.level == levelKeep:
	case m.level != levelAuto:
		h.LevelIDC = m.level
	case m.likelyLevel != 0:
		h.LevelIDC = m.likelyLevel
	default:
		if !m.warned {
			m.warn("Warning: Unable to determine level of stream: using level 8.5.")
			m.warned = true
		}
		h.LevelIDC = levelMost.level
	}
}

// updateSPS changes a sequence parameter set.
//
// Parameters:
//   - sps: the set.
func (m *metadata) updateSPS(sps *RawSPS) (err error) {
	changed := m.change.Display(&sps.VUI.RawDisplay)
	changed = m.updateTiming(&sps.VUI.Timing) || changed
	sps.VUIParametersPresentFlag = sps.VUIParametersPresentFlag || changed

	change := m.change // The size of the picture can change in the stream. Thus do not keep the result.
	if change.Left, change.Right, err = crop(m.width, sps.PicWidthInLumaSamples, change.Left, change.Right); err != nil {
		return fmt.Errorf("the options for the width: %w", err)
	}
	if change.Top, change.Bottom, err = crop(m.height, sps.PicHeightInLumaSamples, change.Top, change.Bottom); err != nil {
		return fmt.Errorf("the options for the height: %w", err)
	}
	unitX, unitY := 1, 1
	if sps.hasChroma() {
		if sps.ChromaFormatIDC < 3 {
			unitX = 2
		}
		if sps.ChromaFormatIDC < 2 {
			unitY = 2
		}
	}
	if err := change.Window(&sps.ConformanceWindow, unitX, unitY); err != nil {
		return err
	}
	m.updateLevel(&sps.ProfileTierLevel)
	return nil
}

// crop calculates the numbers of samples to remove from the two sides of a picture.
//
// Parameters:
//   - size: the necessary size of the picture. If it is not positive, the function returns the present numbers.
//   - full: the size of the picture in the stream.
//   - first, last: the numbers from the options. The function calculates a negative number.
func crop(size, full, first, last int) (int, int, error) {
	if size <= 0 {
		return first, last, nil
	}
	if first < 0 {
		first = 0
		if last > 0 {
			first = full - size - last
		}
	}
	if last < 0 {
		last = full - size - first
	}
	if first < 0 || last < 0 || first+size+last != full {
		return 0, 0, fmt.Errorf("the size %d and the parts %d and %d do not agree with the size %d of the picture", size, first, last, full)
	}
	return first, last, nil
}
