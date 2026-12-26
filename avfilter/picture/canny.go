// filters that find the edges in a picture
// Copyright (c) 2012-2014 Clément Bœsch <u pkh me>
// Copyright (c) 2021 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavfilter/vf_edgedetect.c, libavfilter/vf_blurdetect.c and libavfilter/edge_common.c in FFmpeg 9.1.

package picture

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "edgedetect", Description: "Detect and draw edge.", Options: []string{"high", "low", "mode", "planes"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			e := &edgePainter{
				finder: newEdgeFinder(o.Float("low", 20/255.0, 0, 1), o.Float("high", 50/255.0, 0, 1)),
				mode:   avutil.Choice(o, "mode", edgeWires, map[string]edgeMode{"wires": edgeWires, "colormix": edgeMix, "canny": edgePlanes}),
			}
			e.planeFilter = planeFilter{
				pixels.NewFormatFilter(c, map[edgeMode]string{edgeWires: "gray", edgeMix: "gbrp gray", edgePlanes: "yuv420p yuv422p yuv444p gbrp gray"}[e.mode]),
				avutil.Flags(o, "planes", 7, map[string]int{"y": 1, "u": 2, "v": 4, "g": 1, "b": 2, "r": 4}),
			}
			return e, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "blurdetect", Description: "Blurdetect filter.",
		Options: []string{"high", "low", "radius", "block_pct", "block_width", "block_height", "planes"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &blurDetector{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, "gray gbrp gbrap yuvj411p "+pixels.YUVFormats8), o.Int("planes", 1, 0, 15)},
				finder:      newEdgeFinder(float64(float32(o.Float("low", 15/255.0, 0, 1))), float64(float32(o.Float("high", 30/255.0, 0, 1)))),
				radius:      o.Int("radius", 50, 1, 100), part: float32(float64(o.Int("block_pct", 80, 1, 100)) / 100),
				blockWidth: o.Int("block_width", -1, -1, math.MaxInt32), blockHeight: o.Int("block_height", -1, -1, math.MaxInt32),
			}, nil
		},
	})
}

// edgeMode selects the output of the filter edgedetect.
type edgeMode int

const (
	edgeWires  edgeMode = iota // White lines on a black picture.
	edgeMix                    // The mean value of the lines and the picture.
	edgePlanes                 // White lines in each plane.
)

// edgeDirection is the direction in which the values change at an edge.
type edgeDirection uint8

const (
	edgeVertical   edgeDirection = iota
	edgeHorizontal               // The values change along the row.
	edgeUp                       // The values change from the bottom left to the top right.
	edgeDown                     // The values change from the top left to the bottom right.
)

// directionOf returns the direction of a change.
//
// Parameters:
//   - x, y: the change along the row and along the column. The absolute values must not be larger than 1020.
func directionOf(x, y int) edgeDirection {
	if x < 0 {
		x, y = -x, -y
	}
	// These are the tangents of 22.5 and 67.5 degrees.
	small, large := 27146*x, 158218*x
	y <<= 16
	switch {
	case x == 0:
		return edgeVertical
	case y > -small && y < small:
		return edgeHorizontal
	case y > -large && y < -small:
		return edgeUp
	case y > small && y < large:
		return edgeDown
	}
	return edgeVertical
}

// edgeFinder finds the edges of a plane with the algorithm of Canny.
type edgeFinder struct {
	low, high     uint8 // An edge starts at a change larger than high. It continues while the change is larger than low.
	width, height int
	smooth        []uint8  // The plane without noise.
	changes       []uint16 // The size of the change at each position.
	across, down  []int16  // The two parts of each change.
	peaks         []uint8  // The changes that are larger than the changes on the two sides of the edge.
}

// newEdgeFinder makes an edgeFinder.
//
// Parameters:
//   - low, high: the thresholds. The range is 0 to 1.
func newEdgeFinder(low, high float64) edgeFinder {
	return edgeFinder{low: uint8(float64(low*255) + 0.5), high: uint8(float64(high*255) + 0.5)}
}

// find finds the edges of a plane.
//
// Parameters:
//   - frame: the picture. Its values have 8 bits.
//   - plane: the index of the plane.
//   - store: receives the row y with the size of the change at each edge. The other values are zero. The function must not keep the row.
func (e *edgeFinder) find(frame *avutil.Frame, plane int, store func(y int, edges []uint8)) {
	e.width, e.height = pixels.PlaneSize(frame, plane)
	if size := e.width * e.height; len(e.smooth) < size {
		e.smooth, e.peaks, e.changes = make([]uint8, size), make([]uint8, size), make([]uint16, size)
		e.across, e.down = make([]int16, size), make([]int16, size)
	}
	rows := make([][]uint8, e.height)
	for y := range rows {
		rows[y] = pixels.PlaneRow[uint8](frame, plane, y, e.width)
	}
	for y := range rows {
		dst := e.smooth[y*e.width:][:e.width]
		copy(dst, rows[y])
		if y >= 2 && y < e.height-2 {
			smoothRow.Best(dst, rows[y-2:][:5])
		}
	}
	// There are no edges in the first and the last rows and columns.
	clear(e.changes)
	clear(e.peaks)
	for y := 1; y < e.height-1; y++ {
		start := y * e.width
		sumChanges.Best(e.changes[start:][:e.width], e.across[start:][:e.width], e.down[start:][:e.width],
			e.smooth[start-e.width:][:e.width], e.smooth[start:][:e.width], e.smooth[start+e.width:][:e.width])
	}
	for y := 1; y < e.height-1; y++ {
		e.findPeaks(y)
	}
	edges := make([]uint8, e.width)
	for y := range e.height {
		e.connect(edges, y)
		store(y, edges)
	}
}

// These are the slow parts of the algorithm.
var (
	smoothRow  = kernel.New(smoothRowPlain)
	sumChanges = kernel.New(sumChangesPlain)
)

// smoothRowPlain calculates the values of a row without noise. It does not change the first two values and the last two values.
//
// Parameters:
//   - dst: receives the row.
//   - rows: the five rows around the row.
func smoothRowPlain(dst []uint8, rows [][]uint8) {
	width := len(dst)
	a, b, c, d, e := rows[0][:width], rows[1][:width], rows[2][:width], rows[3][:width], rows[4][:width]
	// The three sums in each column are: the outer rows, the inner rows, and the row at the center.
	outer := func(x int) uint32 { return uint32(a[x]) + uint32(e[x]) }
	inner := func(x int) uint32 { return uint32(b[x]) + uint32(d[x]) }
	for x := 2; x < width-2; x++ {
		sum := 2*(outer(x-2)+outer(x+2)) + 4*(outer(x-1)+outer(x+1)) + 5*outer(x) +
			4*(inner(x-2)+inner(x+2)) + 9*(inner(x-1)+inner(x+1)) + 12*inner(x) +
			5*(uint32(c[x-2])+uint32(c[x+2])) + 12*(uint32(c[x-1])+uint32(c[x+1])) + 15*uint32(c[x])
		dst[x] = uint8(sum / 159)
	}
}

// sumChangesPlain calculates the changes in a row, but not in its first and its last column.
//
// Parameters:
//   - sums: receives the sizes of the changes.
//   - across, down: receive the parts of the changes.
//   - above, row, below: the three rows.
func sumChangesPlain(sums []uint16, across, down []int16, above, row, below []uint8) {
	width := len(sums)
	across, down, above, row, below = across[:width], down[:width], above[:width], row[:width], below[:width]
	for x := 1; x < width-1; x++ {
		corners, others := int(below[x+1])-int(above[x-1]), int(below[x-1])-int(above[x+1])
		dx := corners - others + 2*(int(row[x+1])-int(row[x-1]))
		dy := corners + others + 2*(int(below[x])-int(above[x]))
		sums[x], across[x], down[x] = uint16(max(dx, -dx)+max(dy, -dy)), int16(dx), int16(dy)
	}
}

// findPeaks finds the changes in a row that are larger than the two nearest changes in the same direction. It ignores the changes that
// are not important for the thresholds.
//
// Parameters:
//   - y: the index of the row.
func (e *edgeFinder) findPeaks(y int) {
	start, threshold := y*e.width, uint16(min(e.low, e.high))
	steps := [4]int{edgeVertical: e.width, edgeHorizontal: 1, edgeUp: e.width - 1, edgeDown: e.width + 1}
	for x := 1; x < e.width-1; x++ {
		at := start + x
		v := e.changes[at]
		if v <= threshold {
			continue
		}
		if step := steps[e.direction(at)]; v > e.changes[at-step] && v > e.changes[at+step] {
			e.peaks[at] = uint8(min(v, math.MaxUint8))
		}
	}
}

// direction returns the direction of the change at a position.
//
// Parameters:
//   - at: the position.
func (e *edgeFinder) direction(at int) edgeDirection {
	return directionOf(int(e.across[at]), int(e.down[at]))
}

// connect keeps the large changes and the smaller changes next to them.
//
// Parameters:
//   - dst: receives the row.
//   - y: the index of the row.
func (e *edgeFinder) connect(dst []uint8, y int) {
	start := y * e.width
	near := func(at int) bool {
		row := e.peaks[at-1:][:3]
		return max(row[0], row[1], row[2]) > e.high
	}
	for x, v := range e.peaks[start:][:e.width] {
		if v > 0 && v <= e.high {
			// A change that is not zero is not in the first or the last row or column.
			at := start + x
			if v <= e.low || !near(at-e.width) && !near(at) && !near(at+e.width) {
				v = 0
			}
		}
		dst[x] = v
	}
}

// edgePainter shows the edges.
type edgePainter struct {
	planeFilter
	finder edgeFinder
	mode   edgeMode
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *edgePainter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(e.Context, frame, func(frame *avutil.Frame) {
		e.each(frame, func(plane int) {
			e.finder.find(frame, plane, func(y int, edges []uint8) {
				row := pixels.PlaneRow[uint8](frame, plane, y, len(edges))
				if e.mode != edgeMix {
					copy(row, edges)
					return
				}
				for x, v := range edges {
					row[x] = uint8((int(row[x]) + int(v)) >> 1)
				}
			})
		})
	})
}

// blurDetector measures the widths of the edges. Refer to "A no-reference perceptual blur metric" by Marziliano and others.
type blurDetector struct {
	planeFilter
	finder                  edgeFinder
	radius                  int     // The largest width on each side of an edge.
	part                    float32 // The part of the blocks with the smallest widths that the result includes.
	blockWidth, blockHeight int
	sum                     float64
	frames                  int
	edges                   []uint8
}

// Close implements [avfilter.Closer]. It shows the mean result of all frames.
func (b *blurDetector) Close() {
	if b.frames > 0 {
		b.Context.Log("%s", avutil.Format("blur mean: %.7f", b.sum/float64(b.frames)))
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *blurDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	blur, planes := float32(0), 0
	b.each(frame, func(plane int) {
		planes++
		blur += b.measure(frame, plane)
	})
	if planes > 0 {
		blur /= float32(planes)
	}
	b.sum += float64(blur)
	b.frames++
	note(frame, "blur", float64(blur))
	return b.Context.Outputs[0].Push(frame)
}

// measure returns the mean width of the edges in a plane.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
func (b *blurDetector) measure(frame *avutil.Frame, plane int) float32 {
	b.edges = b.edges[:0]
	b.finder.find(frame, plane, func(_ int, edges []uint8) { b.edges = append(b.edges, edges...) })
	width, height := b.finder.width, b.finder.height
	blockWidth, blockHeight := b.blockWidth, b.blockHeight
	if blockWidth < 1 || blockHeight < 1 {
		blockWidth, blockHeight = frame.Width, frame.Height
	}
	if d := frame.PixelFormat.Descriptor(); plane == 1 || plane == 2 {
		blockWidth, blockHeight = (blockWidth+1<<d.ChromaShiftX-1)>>d.ChromaShiftX, (blockHeight+1<<d.ChromaShiftY-1)>>d.ChromaShiftY
	}
	var blocks []float32
	for top := 0; top+blockHeight <= height; top += blockHeight {
		for left := 0; left+blockWidth <= width; left += blockWidth {
			sum, count := 0.0, 0
			for y := top; y < top+blockHeight; y++ {
				for i, v := range b.edges[y*width+left:][:blockWidth] {
					if v == 0 {
						continue
					}
					if size := b.edgeWidth(left+i, y); size > 0 {
						sum += float64(size)
						count++
					}
				}
			}
			// A block with few edges is an area without details.
			if sum >= 2 {
				blocks = append(blocks, float32(sum/float64(count)))
			}
		}
	}
	slices.Sort(blocks)
	count := int(math.Ceil(float64(float32(len(blocks)) * b.part)))
	total := float32(0)
	for _, v := range blocks[:count] {
		total += v
	}
	return total / float32(count)
}

// edgeWidth returns the distance between the smallest and the largest value at an edge. It is zero if the edge continues to the end of
// the picture.
//
// Parameters:
//   - x, y: the position of the edge.
func (b *blurDetector) edgeWidth(x, y int) float32 {
	f := &b.finder
	direction := f.direction(y*f.width + x)
	stepX, stepY := 1, 1
	switch direction {
	case edgeHorizontal:
		stepY = 0
	case edgeVertical:
		stepX = 0
	case edgeUp:
		stepY = -1
	}
	at, step := y*f.width+x, stepY*f.width+stepX
	increases := f.smooth[at] > f.smooth[at-step]
	total := 0
	for _, side := range [2]int{-1, 1} {
		count := 0
		for ; count < b.radius; count++ {
			nextX, nextY := x+side*(count+1)*stepX, y+side*(count+1)*stepY
			if nextX < 0 || nextX >= f.width || nextY < 0 || nextY >= f.height {
				return 0
			}
			v, next := f.smooth[at+side*count*step], f.smooth[at+side*(count+1)*step]
			// The value must become smaller on one side and larger on the other side.
			if v == next || (v > next) != (increases == (side < 0)) {
				break
			}
		}
		total += count
	}
	if stepX != 0 && stepY != 0 {
		return float32(float64(total) * 0.7) // An approximation of the unit of a diagonal.
	}
	return float32(total)
}
