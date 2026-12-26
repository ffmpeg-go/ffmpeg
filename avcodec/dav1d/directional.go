// dav1d, directional filter
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/cdef_apply_tmpl.c and src/cdef_tmpl.c in dav1d 1.6.0.

package dav1d

// strip is a copy of 8 rows of luma samples, or of the related samples of a plane for chroma. It also has 2 rows above, 2 rows
// below, and 2 columns on each side.
type strip struct {
	stride int
	values []int16
	steps  [2 + 8 + 2][2]int // The positions of the samples for each direction. The first index is the direction plus 2.
}

// noSample is the value of a sample outside the frame. The difference to a sample is so large that the filter ignores it.
const noSample = -0x8000

// reset prepares the memory.
//
// Parameters:
//   - width: the width of the plane in samples.
func (s *strip) reset(width int) {
	s.stride = width + 4 + 12
	s.values = sized(s.values, 12*s.stride)
	for i, list := range directionSteps {
		for k, v := range list {
			// The table is for rows of 12 samples.
			rows := (v+26)/12 - 2
			s.steps[i][k] = rows*s.stride + v - 12*rows
		}
	}
}

// extend copies samples to a list with 16-bit values.
//
// Parameters:
//   - dst: the output.
//   - src: the samples.
func extend[P sample](dst []int16, src []P) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = int16(v)
	}
}

// loadStripRow copies a row to a strip.
//
// Parameters:
//   - to: the strip.
//   - row: the number of the row in the strip. The value is 0 for the first row above.
//   - src: the samples, or nil if the row is outside the frame.
func (s *sampleFilter[P]) loadStripRow(to *strip, row int, src []P) {
	dst := to.values[row*to.stride:][:to.stride]
	if src == nil {
		fill(dst, noSample)
		return
	}
	dst[0], dst[1] = noSample, noSample
	s.kernels.extend(dst[2:], src)
	dst[2+len(src)], dst[3+len(src)] = noSample, noSample
}

// strengths has the properties of the filter for a plane of a block.
type strengths struct {
	primary, secondary int32
	damping            uint
}

// newStrengths returns the properties from a value in the frame header.
//
// Parameters:
//   - v: the value.
//   - damping: the damping for 8 bits.
//   - extra: the number of bits in a sample minus 8.
func newStrengths(v, damping int, extra uint) strengths {
	secondary := v & 3
	secondary += number(secondary == 3)
	return strengths{int32(v>>2) << extra, int32(secondary) << extra, uint(damping) + extra}
}

// adjusted returns the primary strength for a block.
//
// Parameters:
//   - variance: the difference between the cost of the direction and the cost of the perpendicular direction.
func (s strengths) adjusted(variance uint32) int32 {
	if variance == 0 {
		return 0
	}
	i := int32(0)
	if variance >= 64 {
		i = min(int32(log2(int(variance>>6))), 12)
	}
	return (s.primary*(4+i) + 8) >> 4
}

// chromaDirections has the directions for chroma with half of the columns but all rows.
var chromaDirections = [8]int{7, 0, 2, 4, 5, 6, 6, 6}

// filterDirections applies the directional filter to some rows.
//
// Parameters:
//   - y, end: the first row and the row after the end, in units of 4 luma samples. They are even.
func (s *sampleFilter[P]) filterDirections(y, end int) {
	h := &s.header.directional
	extra := uint(s.sequence.depth - 8)
	for ; y < end; y += 2 {
		var used [2]bool // Luma and chroma have a filter in these rows.
		for x := 0; x < s.columns; x += 16 {
			if index := s.directionalIndex(x, y); index >= 0 {
				used[0] = used[0] || h.luma[index] != 0
				used[1] = used[1] || h.chroma[index] != 0
			}
		}
		for plane := range s.picture.planes {
			// The luma samples show the direction for all planes.
			isUsed := used[1] || plane == 0 && used[0]
			s.loadStrip(plane, y, isUsed)
			s.hasStrip[plane] = isUsed
		}
		if !used[0] && !used[1] {
			continue
		}
		for x := 0; x < s.columns; x += 16 {
			index := s.directionalIndex(x, y)
			if index < 0 || h.luma[index]|h.chroma[index] == 0 {
				continue
			}
			coded := s.area(x, y).coded[y&31>>1][x&31>>4]
			luma, chroma := newStrengths(h.luma[index], h.damping, extra), newStrengths(h.chroma[index], h.damping-1, extra)
			for i := 0; i < min(16, s.columns-x); i += 2 {
				if coded>>uint(i)&3 != 0 {
					s.filterDirection(x+i, y, luma, chroma)
				}
			}
		}
	}
}

// directionalIndex returns the index of the strengths at a position, or -1.
//
// Parameters:
//   - x, y: the position in units of 4 luma samples.
func (p *parsing) directionalIndex(x, y int) int8 { return p.area(x, y).directional[y&16>>3+x&16>>4] }

// loadStrip copies the rows of a plane before the filter changes them.
//
// Parameters:
//   - plane: the plane.
//   - y: the first row in units of 4 luma samples.
//   - used: false if the filter does not change this strip.
func (s *sampleFilter[P]) loadStrip(plane, y int, used bool) {
	if !used {
		return
	}
	smallX, smallY := s.small(plane)
	to, stride := &s.strips[plane], s.picture.strides[plane]
	width, rows := 4*s.columns>>smallX, 8>>smallY
	row := func(i int) []P { return s.planes[plane][(4*y>>smallY+i)*stride:][:width] }
	switch {
	case y == 0:
		s.loadStripRow(to, 0, nil)
		s.loadStripRow(to, 1, nil)
	case s.hasStrip[plane]:
		copy(to.values, to.values[rows*to.stride:][:2*to.stride])
	default:
		s.loadStripRow(to, 0, row(-2))
		s.loadStripRow(to, 1, row(-1))
	}
	for i := range rows + 2 {
		if i >= rows && y+2 >= s.rows {
			s.loadStripRow(to, 2+i, nil)
		} else {
			s.loadStripRow(to, 2+i, row(i))
		}
	}
}

// filterDirection filters a block with 8x8 luma samples.
//
// Parameters:
//   - x, y: the position in units of 4 luma samples.
//   - luma, chroma: the strengths.
func (s *sampleFilter[P]) filterDirection(x, y int, luma, chroma strengths) {
	direction, variance := 0, uint32(0)
	if luma.primary|chroma.primary != 0 {
		direction, variance = s.kernels.findDirection(s.strips[0].values[2*s.strips[0].stride+2+4*x:], s.strips[0].stride, uint(s.sequence.depth-8))
	}
	for plane := range s.picture.planes {
		used, angle := luma, direction
		if plane > 0 {
			used = chroma
			if s.layout == 2 {
				angle = chromaDirections[angle]
			}
		}
		if used.primary == 0 {
			angle = 0
		} else if plane == 0 {
			used.primary = used.adjusted(variance)
		}
		if used.primary|used.secondary == 0 {
			continue
		}
		smallX, smallY := s.small(plane)
		stride, from := s.picture.strides[plane], &s.strips[plane]
		s.block = directionalBlock[P]{
			dst: s.planes[plane][4*y>>smallY*stride+4*x>>smallX:], stride: stride, src: from.values, start: 2*from.stride + 2 + 4*x>>smallX,
			sourceStride: from.stride, steps: from.steps[angle:], width: 8 >> smallX, height: 8 >> smallY, strengths: used,
			depth: uint(s.sequence.depth),
		}
		s.kernels.filterAlong(&s.block)
	}
}

// findDirection finds the direction of the patterns in a block of 8x8 samples.
//
// Parameters:
//   - src: the samples.
//   - stride: the distance between two rows.
//   - extra: the number of bits in a sample minus 8.
func findDirection(src []int16, stride int, extra uint) (direction int, variance uint32) {
	var straight [2][8]int32
	var diagonal [2][15]int32
	var steep [4][11]int32
	for y := range 8 {
		for x, v := range src[y*stride:][:8] {
			v := int32(v)>>extra - 128
			diagonal[0][y+x] += v
			steep[0][y+x>>1] += v
			straight[0][y] += v
			steep[1][3+y-x>>1] += v
			diagonal[1][7+y-x] += v
			steep[2][3-y>>1+x] += v
			straight[1][x] += v
			steep[3][y>>1+x] += v
		}
	}
	var costs [8]uint32
	// The weights are 840 divided by the number of samples in a line.
	weights := [8]int32{840, 420, 280, 210, 168, 140, 120, 105}
	for i := range 2 {
		sum, line := int32(0), &straight[i]
		for _, v := range line {
			sum += v * v
		}
		costs[2+4*i] = uint32(sum * 105)
		sum = diagonal[i][7] * diagonal[i][7] * 105
		for n, w := range weights[:7] {
			a, b := diagonal[i][n], diagonal[i][14-n]
			sum += (a*a + b*b) * w
		}
		costs[4*i] = uint32(sum)
	}
	for i := range steep {
		sum, line := int32(0), &steep[i]
		for _, v := range line[3:8] {
			sum += v * v
		}
		sum *= 105
		for n := range 3 {
			a, b := line[n], line[10-n]
			sum += (a*a + b*b) * weights[2*n+1]
		}
		costs[2*i+1] = uint32(sum)
	}
	return largestCost(&costs)
}

// largestCost returns the direction with the largest cost, and the difference to the cost of the perpendicular direction.
//
// Parameters:
//   - costs: the cost of each direction.
func largestCost(costs *[8]uint32) (direction int, variance uint32) {
	for i, cost := range costs {
		if cost > costs[direction] {
			direction = i
		}
	}
	return direction, (costs[direction] - costs[direction^4]) >> 10
}

// directionalBlock describes a block for the directional filter.
type directionalBlock[P sample] struct {
	dst           []P
	stride        int
	src           []int16
	start         int // The position of the block in src.
	sourceStride  int
	steps         [][2]int // The positions for the direction minus 2, for the direction, and for the direction plus 2.
	width, height int
	strengths
	depth uint
}

// constrain limits a difference. The result is zero for a large difference.
//
// Parameters:
//   - d: the difference.
//   - strength: the strength of the filter.
//   - shift: a larger value permits larger differences.
func constrain(d, strength int32, shift uint) int32 {
	a := abs(d)
	return withSign(min(a, max(0, strength-a>>shift)), d)
}

// tapsAlong returns the weights for the two distances along the direction.
func (b *directionalBlock[P]) tapsAlong() [2]int32 {
	if b.primary>>(b.depth-8)&1 != 0 {
		return [2]int32{3, 3}
	}
	return [2]int32{4, 2}
}

// shiftFor returns the shift of the function constrain.
//
// Parameters:
//   - strength: the strength of the filter.
func (b *directionalBlock[P]) shiftFor(strength int32) uint {
	if strength == 0 {
		return 0
	}
	return uint(max(0, int(b.damping)-log2(int(strength))))
}

// filterAlong filters a block along a direction and across it.
//
// Parameters:
//   - b: the block.
func filterAlong[P sample](b *directionalBlock[P]) {
	primaryTaps := b.tapsAlong()
	primaryShift, secondaryShift := b.shiftFor(b.primary), b.shiftFor(b.secondary)
	for y := range b.height {
		row := b.dst[y*b.stride:][:b.width]
		for x := range row {
			at := b.start + y*b.sourceStride + x
			v := int32(b.src[at])
			sum, low, high := int32(0), v, v
			// add uses the two samples at a distance.
			add := func(step int, weight, strength int32, shift uint) {
				for _, i := range [2]int{at + step, at - step} {
					sample := b.src[i]
					sum += weight * constrain(int32(sample)-v, strength, shift)
					low, high = min(low, int32(uint16(sample))), max(high, int32(sample))
				}
			}
			for k := range 2 {
				if b.primary != 0 {
					add(b.steps[2][k], primaryTaps[k], b.primary, primaryShift)
				}
				if b.secondary != 0 {
					add(b.steps[4][k], int32(2-k), b.secondary, secondaryShift)
					add(b.steps[0][k], int32(2-k), b.secondary, secondaryShift)
				}
			}
			sum = (sum - int32(number(sum < 0)) + 8) >> 4
			row[x] = P(clip(v+sum, low, high))
		}
	}
}
