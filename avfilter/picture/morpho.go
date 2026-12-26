// The filter morpho.
// Copyright (c) 2016 ReneBrals
// Copyright (c) 2021 Paul B Mahol
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

// Ported to Go from libavfilter/vf_morpho.c in FFmpeg 9.1.

package picture

import (
	"cmp"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "morpho", Description: "Apply Morphological filter.", Options: append([]string{"mode", "planes", "structure"}, avfilter.SyncOptionNames...),
		Commands: avfilter.Only("mode", "planes", "structure"),
		Inputs:   []avfilter.Pad{{Name: "default", Type: avutil.MediaVideo}, {Name: "structure", Type: avutil.MediaVideo}},
		Outputs:  avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &shapeFilter{mode: o.NamedInt("mode", shapeErode, 0, shapeBlackHat, map[string]int{
				"erode": shapeErode, "dilate": shapeDilate, "open": shapeOpen, "close": shapeClose,
				"gradient": shapeGradient, "tophat": shapeTopHat, "blackhat": shapeBlackHat,
			})}
			return newPairFilter(c, o, withoutFormats(blurFormats, "yuv440p10"), "structure", m), nil
		},
	})
}

// The modes of the filter morpho. The other modes combine the first two.
const (
	shapeErode    = iota // The smallest value in the area of the shape.
	shapeDilate          // The largest value in the area of the shape.
	shapeOpen            // Erode, then dilate.
	shapeClose           // Dilate, then erode.
	shapeGradient        // The difference between dilate and erode.
	shapeTopHat          // The difference between the picture and the result of shapeOpen.
	shapeBlackHat        // The difference between the result of shapeClose and the picture.
)

// shapeFilter finds the smallest or the largest value in an area around each value. The bright pixels of the second video are the shape
// of the area.
type shapeFilter struct {
	mode   int
	depth  int
	shapes [4]shape
}

// shape is an area. It is a list of horizontal lines.
type shape struct {
	lines      []shapeLine
	lengths    []int // The lengths of the lines, and more lengths so that each one is not more than two times the length before it.
	minX, maxX int   // The range of the positions of the lines.
	minY, maxY int
}

// shapeLine is a horizontal line in a shape.
type shapeLine struct {
	x, y   int // The position of the start from the center of the shape.
	length int
	level  int // The index of the length in the list of lengths.
}

// start implements pairMethod.
func (s *shapeFilter) start(main, _ *avfilter.Link) error {
	s.depth = main.PixelFormat.Descriptor().Component[0].Depth
	return nil
}

// loadSecond implements pairMethod.
func (s *shapeFilter) loadSecond(plane int, src pixels.RowSet) {
	middle, wide := 1<<(s.depth-1), (s.depth+7)/8
	width := src.Width / wide
	centerX, centerY := (width-1)/2, (src.Height-1)/2
	var a shape
	for y := range src.Height {
		row, start := src.Row(y), -1
		for x := range width + 1 {
			bright := false
			if x < width {
				if wide == 2 {
					bright = int(avutil.View[uint16](row)[x]) >= middle
				} else {
					bright = int(row[x]) >= middle
				}
			}
			if bright && start < 0 {
				start = x
			} else if !bright && start >= 0 {
				a.lines = append(a.lines, shapeLine{x: start - centerX, y: y - centerY, length: x - start})
				start = -1
			}
		}
	}
	a.prepare()
	s.shapes[plane] = a
}

// prepare calculates the list of lengths and the ranges.
func (s *shape) prepare() {
	if len(s.lines) == 0 {
		return
	}
	slices.SortFunc(s.lines, func(a, b shapeLine) int { return cmp.Compare(a.length, b.length) })
	s.lengths = []int{1}
	s.minX, s.maxX, s.minY, s.maxY = s.lines[0].x, s.lines[0].x, s.lines[0].y, s.lines[0].y
	for i := range s.lines {
		line := &s.lines[i]
		for last := s.lengths[len(s.lengths)-1]; last < line.length; last = s.lengths[len(s.lengths)-1] {
			s.lengths = append(s.lengths, min(2*last, line.length))
		}
		line.level = len(s.lengths) - 1
		s.minX, s.maxX, s.minY, s.maxY = min(s.minX, line.x), max(s.maxX, line.x), min(s.minY, line.y), max(s.maxY, line.y)
	}
}

// change implements pairMethod.
func (s *shapeFilter) change(plane int, dst, src pixels.RowSet) {
	area := &s.shapes[plane]
	if len(area.lines) == 0 {
		return
	}
	temporary := pixels.RowSet{Stride: dst.Width, Width: dst.Width, Height: dst.Height}
	if s.mode > shapeDilate {
		temporary.Data = make([]byte, dst.Width*dst.Height)
	}
	erode := func(dst, src pixels.RowSet) { applyShape(area, dst, src, lowerBytes, 0xFF) }
	dilate := func(dst, src pixels.RowSet) { applyShape(area, dst, src, higherBytes, 0) }
	if s.depth > 8 {
		erode = func(dst, src pixels.RowSet) { applyShape(area, dst, src, lowerWords, 0xFFFF) }
		dilate = func(dst, src pixels.RowSet) { applyShape(area, dst, src, higherWords, 0) }
	}
	switch s.mode {
	case shapeErode:
		erode(dst, src)
	case shapeDilate:
		dilate(dst, src)
	case shapeOpen:
		erode(temporary, src)
		dilate(dst, temporary)
	case shapeClose:
		dilate(temporary, src)
		erode(dst, temporary)
	case shapeGradient:
		dilate(dst, src)
		erode(temporary, src)
		subtractPlane(dst, dst, temporary, s.depth)
	case shapeTopHat:
		erode(temporary, src)
		dilate(dst, temporary)
		subtractPlane(dst, src, dst, s.depth)
	case shapeBlackHat:
		dilate(temporary, src)
		erode(dst, temporary)
		subtractPlane(dst, dst, src, s.depth)
	}
}

// applyShape finds the smallest or the largest value of each area. For each row of the input and for each length, it calculates a list with
// the result for the line that starts at each position. Then it combines the lists for the lines of the shape. The time does not depend on
// the lengths of the lines. This is the algorithm of Urbach and Wilkinson.
//
// Parameters:
//   - s: the shape of the area.
//   - dst: receives the results.
//   - src: the plane.
//   - choose: selects the smaller or the larger value.
//   - outside: replaces the values outside the plane. It has no effect on the result.
func applyShape[T uint8 | uint16](s *shape, dst, src pixels.RowSet, choose *kernel.Table[chooseFunction[T]], outside T) {
	width := len(avutil.View[T](src.Row(0)))
	left, count := max(0, -s.minX), s.maxY-s.minY+1
	size := left + width + max(0, s.maxX)

	// The lists of a row stay in memory until the last output row that needs them is complete.
	lists := make([][][]T, count)
	for i := range lists {
		lists[i] = make([][]T, len(s.lengths))
		for level := range lists[i] {
			lists[i][level] = make([]T, size)
		}
	}
	load := func(y int) {
		levels := lists[(y-s.minY)%count]
		for i := range levels[0] {
			levels[0][i] = outside
		}
		if y >= 0 && y < src.Height {
			copy(levels[0][left:], avutil.View[T](src.Row(y)))
		}
		for i := 1; i < len(levels); i++ {
			step := s.lengths[i] - s.lengths[i-1]
			before, row := levels[i-1], levels[i]
			known := max(size-step, 0) // After this position, the added part of the line is outside the plane.
			choose.Best(row[:known], before[:known], before[min(step, size):])
			copy(row[known:], before[known:])
		}
	}
	for y := s.minY; y < s.maxY; y++ {
		load(y)
	}
	for y := range dst.Height {
		load(y + s.maxY)
		result := avutil.View[T](dst.Row(y))
		for i, line := range s.lines {
			row := lists[(y+line.y-s.minY)%count][line.level][left+line.x:][:width]
			if i == 0 {
				copy(result, row)
			} else {
				choose.Best(result, result, row)
			}
		}
	}
}

// chooseFunction selects one of two values for each position.
//
// Parameters:
//   - dst: receives the values. It can be one of the other rows.
//   - a, b: the rows. They have the length of dst.
type chooseFunction[T uint8 | uint16] = func(dst, a, b []T)

// These functions have versions with vectors.
var (
	lowerBytes  = kernel.New(chooseLower[uint8])
	lowerWords  = kernel.New(chooseLower[uint16])
	higherBytes = kernel.New(chooseHigher[uint8])
	higherWords = kernel.New(chooseHigher[uint16])
)

// chooseLower selects the smaller value. Refer to [chooseFunction].
func chooseLower[T uint8 | uint16](dst, a, b []T) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = min(a[x], b[x])
	}
}

// chooseHigher selects the larger value. Refer to [chooseFunction].
func chooseHigher[T uint8 | uint16](dst, a, b []T) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = max(a[x], b[x])
	}
}

// subtractPlane calculates the differences between two planes. A negative difference becomes zero.
//
// Parameters:
//   - dst: receives the differences. It can be one of the other planes.
//   - a, b: the planes.
//   - depth: the number of bits in a value.
func subtractPlane(dst, a, b pixels.RowSet, depth int) {
	for y := range dst.Height {
		if depth > 8 {
			subtractRow(avutil.View[uint16](dst.Row(y)), avutil.View[uint16](a.Row(y)), avutil.View[uint16](b.Row(y)))
		} else {
			subtractRow(dst.Row(y), a.Row(y), b.Row(y))
		}
	}
}

// subtractRow is [subtractPlane] for one row.
//
// Parameters: refer to subtractPlane.
func subtractRow[T uint8 | uint16](dst, a, b []T) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = a[x] - min(a[x], b[x])
	}
}
