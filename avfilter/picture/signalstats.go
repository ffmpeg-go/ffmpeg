// filter that measures the values of a picture
// Copyright (c) 2010 Mark Heath mjpeg0 @ silicontrip dot org
// Copyright (c) 2014 Clément Bœsch
// Copyright (c) 2014 Dave Rice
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

// Ported to Go from libavfilter/vf_signalstats.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "signalstats", Description: "Generate statistics from video analysis.",
		Options: []string{"stat", "out", "color"}, Aliases: map[string]string{"c": "color"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &signalMeter{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv440p yuvj422p yuvj444p yuvj420p yuvj411p yuvj440p "+
					pixels.YUVFormats16),
				checks: avutil.Flags(o, "stat", 0, map[string]int{"tout": 1, "vrep": 2, "brng": 4}),
				shown:  o.NamedInt("out", -1, -1, 2, map[string]int{"tout": 0, "vrep": 1, "brng": 2}),
			}
			if s.shown >= 0 {
				s.checks |= 1 << s.shown
			}
			rgba := avutil.Option(o, "color", [4]uint8{255, 255, 0, 255}, avutil.ParseColor)
			r, g, b := int(rgba[0]), int(rgba[1]), int(rgba[2])
			s.color = [3]int{(66*r+129*g+25*b+128)>>8 + 16, (-38*r-74*g+112*b+128)>>8 + 128, (112*r-94*g-18*b+128)>>8 + 128}
			return s, nil
		},
	})
}

// signalMeter puts measurements of each frame in its metadata.
type signalMeter struct {
	pixels.FormatFilter
	checks   int // The checks to do. Each check in signalChecks has one bit.
	shown    int // The index of the check whose pixels get a color, or -1.
	color    [3]int
	previous *avutil.Frame

	counts [3][]int32 // The number of pixels for each value of each plane.
	chroma chromaMeter
}

// signalChecks are the functions that find unusual pixels, and the names of their results.
var signalChecks = [...]struct {
	name         string
	bytes, words signalCheck
}{
	{"TOUT", findOutliers[uint8], findOutliers[uint16]},
	{"VREP", findRepeatedRows[uint8], findRepeatedRows[uint16]},
	{"BRNG", findOutsideRange[uint8], findOutsideRange[uint16]},
}

// signalCheck finds pixels.
//
// Parameters:
//   - frame: the picture.
//   - found: gets the position of each pixel.
type signalCheck func(frame *avutil.Frame, found func(x, y int))

// Close implements [avfilter.Closer].
func (s *signalMeter) Close() {
	if s.previous != nil {
		s.previous.Release()
		s.previous = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *signalMeter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if s.previous == nil {
		s.previous = frame.Share()
	}
	out, depth := frame, frame.PixelFormat.Descriptor().Component[0].Depth
	s.measure(frame, depth)
	if s.shown >= 0 {
		var err error
		if out, err = frame.Copy(); err != nil {
			return err
		}
		out.Metadata = frame.Metadata
	}
	for i, check := range signalChecks {
		if s.checks>>i&1 == 0 {
			continue
		}
		count, find := 0, check.bytes
		if depth > 8 {
			find = check.words
		}
		find(frame, func(x, y int) {
			count++
			if i == s.shown {
				s.paint(out, x, y, depth)
			}
		})
		setSignal(out, check.name, float64(count)/float64(frame.Width*frame.Height))
	}
	s.previous.Release()
	s.previous = frame.Share()
	if out != frame {
		frame.Release()
	}
	return s.Context.Outputs[0].Push(out)
}

// setSignal puts a measurement in the metadata.
//
// Parameters:
//   - frame: the frame.
//   - name: the name of the measurement.
//   - value: an integer, or a number with a fraction.
func setSignal(frame *avutil.Frame, name string, value any) {
	format := "%d"
	if _, ok := value.(float64); ok {
		format = "%.6g"
	}
	frame.Metadata.Set("lavfi.signalstats."+name, fmt.Sprintf(format, value))
}

// measure finds the ranges, the mean values and the changes of a picture.
//
// Parameters:
//   - frame: the picture. It receives the results.
//   - depth: the number of bits in a value.
func (s *signalMeter) measure(frame *avutil.Frame, depth int) {
	var changes, sizes [3]float64
	var usedBits [3]int
	current, previous := pixels.PlaneRows(frame), pixels.PlaneRows(s.previous)
	for plane, name := range []string{"Y", "U", "V"} {
		if s.counts[plane] == nil {
			s.counts[plane] = make([]int32, 1<<depth)
		}
		counts := s.counts[plane]
		clear(counts)
		change := uint64(0)
		for y := range current[plane].Height {
			row := current[plane].Row(y)
			change += pixels.SumDifferences(row, previous[plane].Row(y), depth)
			if depth > 8 {
				countValues(counts, avutil.View[uint16](row))
			} else {
				countValues(counts, row)
			}
		}
		width, height := pixels.PlaneSize(frame, plane)
		sizes[plane] = float64(width * height)
		changes[plane] = float64(change) / sizes[plane]
		used := 0
		for v, n := range counts {
			if n > 0 {
				used |= v
			}
		}
		usedBits[plane] = bits.OnesCount(uint(used))
		setRange(frame, name, counts, width*height)
	}
	s.chroma.measure(frame, depth)
	setRange(frame, "SAT", s.chroma.saturations, int(sizes[1]))
	hue, median := s.chroma.hue(int(sizes[1]))
	setSignal(frame, "HUEMED", median)
	setSignal(frame, "HUEAVG", hue)
	for plane, name := range []string{"Y", "U", "V"} {
		setSignal(frame, name+"DIF", changes[plane])
	}
	for plane, name := range []string{"Y", "U", "V"} {
		setSignal(frame, name+"BITDEPTH", usedBits[plane])
	}
}

// countValues counts the values in a row. The last counter also counts the values that have too many bits.
//
// Parameters:
//   - counts: has a counter for each value.
//   - row: the row.
func countValues[T uint8 | uint16](counts []int32, row []T) {
	for _, v := range row {
		counts[min(int(v), len(counts)-1)]++
	}
}

// setRange puts the smallest value, the largest value and the mean value in the metadata. It also calculates two values that 10% of the
// values are not larger than, and that 90% of the values are not larger than.
//
// Parameters:
//   - frame: receives the results.
//   - name: the start of the names of the results.
//   - counts: the number of pixels for each value.
//   - size: the number of pixels.
func setRange(frame *avutil.Frame, name string, counts []int32, size int) {
	lowRank, highRank := int(math.RoundToEven(float64(size*10)/100)), int(math.RoundToEven(float64(size*90)/100))
	smallest, low, high, largest, count, sum := -1, -1, -1, -1, 0, 0
	for v, n := range counts {
		if count += int(n); n > 0 {
			if smallest < 0 {
				smallest = v
			}
			largest = v
			sum += int(n) * v
		}
		if low < 0 && count >= lowRank {
			low = v
		}
		if high < 0 && count >= highRank {
			high = v
		}
	}
	setSignal(frame, name+"MIN", smallest)
	setSignal(frame, name+"LOW", low)
	setSignal(frame, name+"AVG", float64(sum)/float64(size))
	setSignal(frame, name+"HIGH", high)
	setSignal(frame, name+"MAX", largest)
}

// chromaMeter counts the pixels with each saturation and with each hue in degrees.
type chromaMeter struct {
	saturations []int32
	hues        [360]int32
	table       []polarColor // For 8 bits, the result for each pair of values.
}

// polarColor is a color as an angle and a distance from gray.
type polarColor struct{ saturation, hue uint16 }

// newPolarColor converts a color.
//
// Parameters:
//   - u, v: the chroma values. Gray has the value zero.
func newPolarColor(u, v int) polarColor {
	angle := libm.Atan232(float32(u), float32(v))
	degrees := math.Floor(float64(float32(float64(float64(180/math.Pi)*float64(angle)) + 180)))
	return polarColor{
		saturation: uint16(float32(math.Sqrt(float64(u*u + v*v)))),
		hue:        uint16(math.Mod(degrees, 360)),
	}
}

// measure counts the pixels of a picture.
//
// Parameters:
//   - frame: the picture.
//   - depth: the number of bits in a value.
func (c *chromaMeter) measure(frame *avutil.Frame, depth int) {
	middle := 1 << (depth - 1)
	if c.saturations == nil {
		c.saturations = make([]int32, 1<<depth)
		if depth <= 8 {
			c.table = make([]polarColor, 1<<16)
			for i := range c.table {
				c.table[i] = newPolarColor(i>>8-middle, i&255-middle)
			}
		}
	}
	clear(c.saturations)
	clear(c.hues[:])
	width, height := pixels.PlaneSize(frame, 1)
	for y := range height {
		if depth <= 8 {
			us, vs := pixels.PlaneRow[uint8](frame, 1, y, width), pixels.PlaneRow[uint8](frame, 2, y, width)
			for x, u := range us {
				color := c.table[int(u)<<8|int(vs[x])]
				c.saturations[color.saturation]++
				c.hues[color.hue]++
			}
			continue
		}
		us, vs := pixels.PlaneRow[uint16](frame, 1, y, width), pixels.PlaneRow[uint16](frame, 2, y, width)
		for x, u := range us {
			color := newPolarColor(int(u)-middle, int(vs[x])-middle)
			c.saturations[color.saturation]++
			c.hues[color.hue]++
		}
	}
}

// hue returns the mean hue and the median hue.
//
// Parameters:
//   - size: the number of pixels.
func (c *chromaMeter) hue(size int) (mean float64, median int) {
	sum, count := 0, 0
	median = -1
	for v, n := range c.hues {
		sum += int(n) * v
		if count += int(n); median < 0 && count > size/2 {
			median = v
		}
	}
	return float64(sum) / float64(size), median
}

// paint gives a pixel the selected color.
//
// Parameters:
//   - frame: the picture.
//   - x, y: the position.
//   - depth: the number of bits in a value.
func (s *signalMeter) paint(frame *avutil.Frame, x, y, depth int) {
	d := frame.PixelFormat.Descriptor()
	for plane, v := range s.color {
		if plane == 1 {
			x, y = x>>d.ChromaShiftX, y>>d.ChromaShiftY
		}
		if depth > 8 {
			pixels.PlaneRow[uint16](frame, plane, y, x+1)[x] = uint16(v << (depth - 8))
		} else {
			pixels.PlaneRow[uint8](frame, plane, y, x+1)[x] = uint8(v)
		}
	}
}

// findOutliers finds pixels whose luma is different from the rows above and below, although these rows are similar. The pixels on the two
// sides must have the same property.
//
// Parameters: refer to [signalCheck].
func findOutliers[T uint8 | uint16](frame *avutil.Frame, found func(x, y int)) {
	const threshold = 4
	width, height := frame.Width, frame.Height
	outlier := make([]bool, width)
	for y := 1; y < height-1; y++ {
		row := pixels.PlaneRow[T](frame, 0, y, width)
		for x := range outlier {
			outlier[x] = true
		}
		for distance := 1; distance <= 2; distance++ {
			if y < distance || y+distance >= height || distance == 2 && height < 5 {
				break
			}
			above, below := pixels.PlaneRow[T](frame, 0, y-distance, width), pixels.PlaneRow[T](frame, 0, y+distance, width)
			for x, v := range row {
				// As in FFmpeg, the check uses only the 8 least significant bits.
				a, b, c := int(uint8(above[x])), int(uint8(v)), int(uint8(below[x]))
				outlier[x] = outlier[x] && (max(a-b, b-a)+max(c-b, b-c))/2-max(c-a, a-c) > threshold
			}
		}
		for x := 1; x < width-1; x++ {
			if outlier[x-1] && outlier[x] && outlier[x+1] {
				found(x, y)
			}
		}
	}
}

// findRepeatedRows finds the rows that are almost equal to a row above them.
//
// Parameters: refer to [signalCheck].
func findRepeatedRows[T uint8 | uint16](frame *avutil.Frame, found func(x, y int)) {
	const distance = 4
	rows, depth := pixels.PlaneRows(frame)[0], frame.PixelFormat.Descriptor().Component[0].Depth
	for y := distance; y < frame.Height; y++ {
		if pixels.SumDifferences(rows.Row(y-distance), rows.Row(y), depth) >= uint64(frame.Width) {
			continue
		}
		for x := range frame.Width {
			found(x, y)
		}
	}
}

// findOutsideRange finds the pixels that are not in the range of television signals.
//
// Parameters: refer to [signalCheck].
func findOutsideRange[T uint8 | uint16](frame *avutil.Frame, found func(x, y int)) {
	d := frame.PixelFormat.Descriptor()
	scale := T(1) << (d.Component[0].Depth - 8)
	low, highLuma, highChroma := 16*scale, 235*scale, 240*scale
	width, _ := pixels.PlaneSize(frame, 1)
	for y := range frame.Height {
		us := pixels.PlaneRow[T](frame, 1, y>>d.ChromaShiftY, width)
		vs := pixels.PlaneRow[T](frame, 2, y>>d.ChromaShiftY, width)
		for x, luma := range pixels.PlaneRow[T](frame, 0, y, frame.Width) {
			u, v := us[x>>d.ChromaShiftX], vs[x>>d.ChromaShiftX]
			if luma < low || luma > highLuma || min(u, v) < low || max(u, v) > highChroma {
				found(x, y)
			}
		}
	}
}
