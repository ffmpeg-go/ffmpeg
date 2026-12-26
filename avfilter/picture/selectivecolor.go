// correction of a range of colors with the amounts of ink
// Copyright (c) 2015-2016 Clément Bœsch <u pkh me>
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

// Ported to Go from libavfilter/vf_selectivecolor.c in FFmpeg 9.1.

package picture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// inkRanges are the names of the options for the ranges of colors.
var inkRanges = [9]string{"reds", "yellows", "greens", "cyans", "blues", "magentas", "whites", "neutrals", "blacks"}

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "selectivecolor", Description: "Apply CMYK adjustments to specific color ranges.",
		Options: append(append([]string{"correction_method"}, inkRanges[:]...), "psfile"),
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &selectiveColor{
				FormatFilter: pixels.NewFormatFilter(c, "rgb24 bgr24 rgba bgra argb abgr 0rgb 0bgr rgb0 bgr0 rgb48 bgr48 rgba64 bgra64"),
				relative:     o.NamedInt("correction_method", 0, 0, 1, map[string]int{"absolute": 0, "relative": 1}) == 1,
			}
			texts := [len(inkRanges)]string{}
			for i, name := range inkRanges {
				texts[i] = o.String(name, "")
			}
			if name := o.String("psfile", ""); name != "" {
				return s, s.load(name)
			}
			for i, text := range texts {
				var inks [4]float32
				_, _ = fmt.Sscan(text, &inks[0], &inks[1], &inks[2], &inks[3]) // The usual value of an ink is 0.
				if err := s.add(i, inks); err != nil {
					return nil, err
				}
			}
			return s, nil
		},
	})
}

// inkChange is the change of the inks for a range of colors.
type inkChange struct {
	colors int        // The index in [inkRanges].
	inks   [4]float32 // Cyan, magenta, yellow and black. The range is from -1 to 1.
}

// selectiveColor changes the inks of some ranges of colors.
type selectiveColor struct {
	pixels.FormatFilter
	relative bool // The changes are parts of the quantity of ink that is in the picture.
	changes  []inkChange
}

// add adds the change of a range of colors, if it is not zero.
//
// Parameters:
//   - colors, inks: refer to [inkChange].
func (s *selectiveColor) add(colors int, inks [4]float32) error {
	if inks == [4]float32{} {
		return nil
	}
	for _, v := range inks {
		if !(v >= -1 && v <= 1) {
			return fmt.Errorf("the change %v for the %s is not between -1 and 1", v, inkRanges[colors])
		}
	}
	s.changes = append(s.changes, inkChange{colors, inks})
	return nil
}

// load reads the changes from a file of Photoshop.
//
// Parameters:
//   - name: the name of the file.
func (s *selectiveColor) load(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	// The file has the version, the method, four numbers without a function, and four percentages for each range.
	const header = 6
	if len(data) < 2*(header+4*len(inkRanges)) {
		return errors.New("the file with the color changes is too short")
	}
	number := func(i int) int16 { return int16(binary.BigEndian.Uint16(data[2*i:])) }
	method := uint16(number(1))
	if method > 1 {
		return fmt.Errorf("the correction method %d in the file is not known", method)
	}
	s.relative = method == 1
	for i := range inkRanges {
		var inks [4]float32
		for ink := range inks {
			inks[ink] = float32(number(header+4*i+ink)) / 100
		}
		if err := s.add(i, inks); err != nil {
			return err
		}
	}
	return nil
}

// strength returns how much a color belongs to a range of colors. If the color is not in the range, the result is not positive.
//
// Parameters:
//   - colors: the index in [inkRanges].
//   - rgb: the color.
//   - limit: the largest value of a component.
func strength(colors int, rgb [3]int32, limit int32) int32 {
	low, high := min(rgb[0], rgb[1], rgb[2]), max(rgb[0], rgb[1], rgb[2])
	middle := rgb[0] + rgb[1] + rgb[2] - low - high
	switch colors {
	case 0, 2, 4: // Red, green and blue
		if rgb[colors/2] == high {
			return high - middle
		}
	case 1, 3, 5: // Yellow, cyan and magenta have a small quantity of blue, red and green.
		if rgb[(colors/2+2)%3] == low {
			return middle - low
		}
	case 6:
		if low > limit/2+1 {
			return 2*low - limit
		}
	case 7:
		if high > 0 && low < limit {
			first, second := 2*high-limit, 2*low-limit
			return (2*limit - max(first, -first) - max(second, -second) + 1) >> 1
		}
	default:
		if high < limit/2+1 {
			return limit - 2*high
		}
	}
	return 0
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *selectiveColor) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(s.Context, frame, func(frame *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			changeInks[uint16](s, frame)
		} else {
			changeInks[uint8](s, frame)
		}
	})
}

// changeInks changes a picture.
//
// Parameters:
//   - s: the filter.
//   - frame: the picture.
func changeInks[T uint8 | uint16](s *selectiveColor, frame *avutil.Frame) {
	limit := int32(1)<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
	scale := 1 / float32(limit)
	eachRGBRow(frame, func(row rgbRow[T]) {
		for x := 0; x < len(row.r); x += row.step {
			rgb := [3]int32{int32(row.r[x]), int32(row.g[x]), int32(row.b[x])}
			var total [3]int32
			for i := range s.changes {
				change := &s.changes[i]
				size := strength(change.colors, rgb, limit)
				if size <= 0 {
					continue
				}
				for j, v := range rgb {
					total[j] += s.change(float32(float32(v)*scale), change.inks[j], change.inks[3], float32(size))
				}
			}
			row.r[x] = T(min(max(rgb[0]+total[0], 0), limit))
			row.g[x] = T(min(max(rgb[1]+total[1], 0), limit))
			row.b[x] = T(min(max(rgb[2]+total[2], 0), limit))
		}
	})
}

// change returns the change of a component.
//
// Parameters:
//   - v: the component, from 0 to 1.
//   - ink: the change of the ink that decreases the component.
//   - black: the change of the black ink.
//   - size: the factor for the result.
func (s *selectiveColor) change(v, ink, black, size float32) int32 {
	result := float32((-1-ink)*black) - ink
	if s.relative {
		result *= 1 - v
	}
	return int32(math.RoundToEven(float64(min(max(result, -v), 1-v) * size)))
}
