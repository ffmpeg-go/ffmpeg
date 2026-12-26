// dav1d, restoration filters and super resolution
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/lr_apply_tmpl.c, src/looprestoration_tmpl.c, src/lf_apply_tmpl.c and src/mc_tmpl.c in dav1d 1.6.0.

package dav1d

// The restoration filters work on stripes of 64 luma rows. The first stripe has 8 rows less. A stripe does not use the filtered
// samples of the adjacent stripes, but the samples before the directional filter.
const (
	stripeRows  = 64
	stripeShift = 8
)

// The largest size of a unit in a stripe.
const (
	unitWidth  = 256 * 3 / 2
	unitStride = unitWidth + 16
)

// widening has the data for the super resolution in a plane.
type widening struct {
	width, step, start int // The width of the source. The unit of the positions is 1/16384 sample.
}

// newWidening calculates the positions.
//
// Parameters:
//   - from, to: the width of the source and of the result.
func newWidening(from, to int) widening {
	step := (from<<14 + to>>1) / to
	wrong := to*step - from<<14
	start := (-((to-from)<<13)+to>>1)/to + 128 - wrong/2
	return widening{step: step, start: start & 0x3fff}
}

// widen makes a row wider.
//
// Parameters:
//   - dst: the result.
//   - src: the samples.
//   - w: the positions.
//   - most: the largest value of a sample.
func widen[P sample](dst, src []P, w *widening, most int32) {
	last := w.width - 1
	at := w.start - 1<<14
	for x := range dst {
		taps := &resizeTaps[at&0x3fff>>8]
		sum := int32(64)
		first := at>>14 - 3
		if first >= 0 && first+7 <= last {
			for i, v := range src[first : first+8] {
				sum -= int32(taps[i]) * int32(v)
			}
		} else {
			for i, tap := range taps {
				sum -= int32(tap) * int32(src[clip(first+i, 0, last)])
			}
		}
		dst[x] = limit[P](sum>>7, most)
		at += w.step
	}
}

// widenRows makes some rows of the picture wider.
//
// Parameters:
//   - y, end: the first row and the row after the end, in luma samples.
func (s *sampleFilter[P]) widenRows(y, end int) {
	for plane := range s.picture.planes {
		smallX, smallY := s.small(plane)
		from, to := s.picture.strides[plane], s.output.strides[plane]
		width, _ := s.output.planeSize(plane)
		for i := y >> smallY; i < (end+int(smallY))>>smallY; i++ {
			widen(s.outputs[plane][i*to:][:width], s.planes[plane][i*from:], &s.widenings[smallX], s.most)
		}
	}
}

// keepBorders keeps the rows near the borders of the stripes before the directional filter changes them.
//
// Parameters:
//   - y, end: the first row and the row after the end, in luma samples.
func (s *sampleFilter[P]) keepBorders(y, end int) {
	for plane := range s.picture.planes {
		if s.header.restoration.types[plane] == restorationNone {
			continue
		}
		_, smallY := s.small(plane)
		width, height := s.output.planeSize(plane)
		from, to := s.picture.strides[plane], s.output.strides[plane]
		for border := (y + stripeShift + stripeRows - 1) / stripeRows; border*stripeRows-stripeShift < end; border++ {
			row := (border*stripeRows - stripeShift) >> smallY
			if border == 0 || row >= height {
				continue
			}
			for i := range 4 {
				src := s.planes[plane][min(row-2+i, height-1)*from:]
				dst := s.borders[plane][((border-1)*4+i)*to:][:width]
				if s.isWide() {
					widen(dst, src, &s.widenings[number(plane > 0)*s.smallX], s.most)
				} else {
					copy(dst, src)
				}
			}
		}
	}
}

// restore applies the restoration filters to some rows of the output.
//
// Parameters:
//   - y, end: the first row and the row after the end, in luma samples. They are at a border of a stripe or of the frame.
//   - from: the position of the row of superblocks in luma samples.
func (s *sampleFilter[P]) restore(y, end, from int) {
	for plane := range s.output.planes {
		units := &s.restored[plane]
		if units.columns == 0 {
			continue
		}
		_, smallY := s.small(plane)
		row := min(from>>smallY>>uint(s.header.restoration.unitLog2[min(plane, 1)]), units.rows-1)
		for start := y; start < end; {
			stop := min((start+stripeShift)/stripeRows*stripeRows+stripeRows-stripeShift, end)
			s.restoreStripe(plane, start>>smallY, (stop+int(smallY))>>smallY, units.units[row*units.columns:][:units.columns])
			start = stop
		}
	}
}

// restoreStripe applies the restoration filters to a stripe.
//
// Parameters:
//   - plane: the plane.
//   - y, end: the first row and the row after the end.
//   - units: the parameters for each unit in the stripe.
func (s *sampleFilter[P]) restoreStripe(plane, y, end int, units []restorationUnit) {
	isUsed := false
	for i := range units {
		isUsed = isUsed || units[i].kind != restorationNone
	}
	if !isUsed || y >= end {
		return
	}
	width, height := s.output.planeSize(plane)
	stride := width + 6
	s.stripe = sized(s.stripe, stride*(end-y+6)+vectorPadding)
	s.loadStripe(plane, y, end, width, height)

	log2 := uint(s.header.restoration.unitLog2[min(plane, 1)])
	for i := range units {
		x := i << log2
		next := x + 1<<log2
		if i == len(units)-1 {
			next = width
		}
		b := restorationBlock[P]{
			dst: s.outputs[plane][y*s.output.strides[plane]+x:], stride: s.output.strides[plane],
			src: s.stripe[x:], sourceStride: stride, width: next - x, height: end - y, unit: &units[i], depth: uint(s.sequence.depth), most: s.most,
		}
		switch units[i].kind {
		case restorationWiener:
			s.kernels.wiener(&s.restorer, &b)
		case restorationGuided:
			s.kernels.guided(&s.restorer, &b)
		}
	}
}

// loadStripe copies a stripe and the adjacent samples. The copy has 3 more samples on each side.
//
// Parameters:
//   - plane: the plane.
//   - y, end: the first row and the row after the end.
//   - width, height: the size of the plane.
func (s *sampleFilter[P]) loadStripe(plane, y, end, width, height int) {
	from := s.output.strides[plane]
	_, smallY := s.small(plane)
	for i := y - 3; i < end+3; i++ {
		src := s.outputs[plane][clip(i, y, end-1)*from:]
		if i < y && y > 0 {
			border := (y<<smallY + stripeShift) / stripeRows
			src = s.borders[plane][((border-1)*4+max(i-y+2, 0))*from:]
		} else if i >= end && end < height {
			border := (end<<smallY + stripeShift) / stripeRows
			src = s.borders[plane][((border-1)*4+min(2+i-end, 3))*from:]
		}
		dst := s.stripe[(i-y+3)*(width+6):][:width+6]
		for x, v := range src[:width] {
			dst[3+x] = int16(v)
		}
		fill(dst[:3], dst[3])
		fill(dst[3+width:], dst[2+width])
	}
}

// restorationBlock describes a unit in a stripe. The source starts 3 rows and 3 columns before the block.
type restorationBlock[P sample] struct {
	dst           []P
	stride        int
	src           []int16
	sourceStride  int
	width, height int
	unit          *restorationUnit
	depth         uint
	most          int32
}

// restorer has the memory for the restoration filters.
type restorer struct {
	line  [unitStride]int16
	rows  [(stripeRows + 6) * unitStride]int16
	boxes [2]boxes // For a radius of 1 and for a radius of 2.
	sums  [stripeRows + 6][2][unitStride]int32
}

// boxes has two factors for each sample. The filter multiplies the sample by the first factor and adds the second factor.
type boxes [stripeRows + 2][2][unitStride]int32

// wiener applies a horizontal and a vertical filter with 7 taps.
//
// Parameters:
//   - r: the memory.
//   - b: the unit.
func wiener[P sample](r *restorer, b *restorationBlock[P]) {
	first, second := uint(3), uint(11)
	if b.depth == 12 {
		first, second = 5, 9
	}
	// taps returns a symmetric filter.
	taps := func(v *[3]int8) [7]int32 {
		a, b, c := int32(v[0]), int32(v[1]), int32(v[2])
		return [7]int32{a, b, c, 128 - 2*(a+b+c), c, b, a}
	}
	across, down := taps(&b.unit.horizontal), taps(&b.unit.vertical)
	last := int32(1)<<(b.depth+8-first) - 1
	for y := range b.height + 6 {
		src, row := b.src[y*b.sourceStride:], r.rows[y*unitStride:][:b.width]
		for x := range row {
			sum := int32(1)<<(b.depth+6) + 1<<first>>1
			for i, w := range across {
				sum += w * int32(src[x+i])
			}
			row[x] = int16(clip(sum>>first, 0, last))
		}
	}
	offset := 1<<second>>1 - int32(1)<<(b.depth+second-1)
	for y := range b.height {
		src, row := r.rows[y*unitStride:], b.dst[y*b.stride:][:b.width]
		for x := range row {
			sum := offset
			for i, w := range down {
				sum += w * int32(src[i*unitStride+x])
			}
			row[x] = limit[P](sum>>second, b.most)
		}
	}
}

// guided applies one or two filters that use the mean and the variance of the samples in small squares.
//
// Parameters:
//   - r: the memory.
//   - b: the unit.
func (k *kernels[P]) guided(r *restorer, b *restorationBlock[P]) {
	strengths := &guidedStrengths[b.unit.set]
	first, second := int32(b.unit.weights[0]), 128-int32(b.unit.weights[0])-int32(b.unit.weights[1])
	if strengths[0] != 0 {
		k.findBoxes(r, b, &r.boxes[1], 2, uint32(strengths[0]))
	} else {
		first = 0
	}
	if strengths[1] != 0 {
		k.findBoxes(r, b, &r.boxes[0], 1, uint32(strengths[1]))
	} else {
		second = 0
	}
	k.addBoxes(r, b, first, second)
}

// addBoxes calculates the samples from the factors.
//
// Parameters:
//   - r: the memory with the factors.
//   - b: the unit.
//   - first: the weight of the filter with the large squares, or 0 if the factors are not available.
//   - second: the weight of the filter with the small squares, or 0 if the factors are not available.
func addBoxes[P sample](r *restorer, b *restorationBlock[P], first, second int32) {
	for y := range b.height {
		src, dst := b.src[(y+3)*b.sourceStride+3:][:b.width], b.dst[y*b.stride:][:b.width]
		large, small := r.boxes[1][:], r.boxes[0][:]
		for x := range dst {
			v := int32(src[x])
			sum := int32(1 << 10)
			if first != 0 {
				var factor, constant int32
				shift := uint(9)
				if y&1 == 0 {
					factor = six(&large[y][0], &large[y+2][0], x)
					constant = six(&large[y][1], &large[y+2][1], x)
				} else {
					shift = 8
					factor = three(&large[y+1][0], x)
					constant = three(&large[y+1][1], x)
				}
				sum += first * ((constant - factor*v + 1<<shift>>1) >> shift)
			}
			if second != 0 {
				factor := eight(small[y:], 0, x)
				constant := eight(small[y:], 1, x)
				sum += second * ((constant - factor*v + 1<<8) >> 9)
			}
			dst[x] = limit[P](v+sum>>11, b.most)
		}
	}
}

// three returns the weighted sum of three elements in a row.
//
// Parameters:
//   - row: the row.
//   - x: the index of the first element.
func three(row *[unitStride]int32, x int) int32 { return row[x+1]*6 + (row[x]+row[x+2])*5 }

// six returns the weighted sum of three elements in two rows.
//
// Parameters:
//   - upper, lower: the rows.
//   - x: the index of the first element.
func six(upper, lower *[unitStride]int32, x int) int32 { return three(upper, x) + three(lower, x) }

// eight returns the weighted sum of three elements in three rows.
//
// Parameters:
//   - rows: the rows.
//   - kind: the index of the factor.
//   - x: the index of the first element.
func eight(rows [][2][unitStride]int32, kind, x int) int32 {
	a, b, c := rows[0][kind][x:x+3], rows[1][kind][x:x+3], rows[2][kind][x:x+3]
	return (a[1]+b[0]+b[1]+b[2]+c[1])*4 + (a[0]+a[2]+c[0]+c[2])*3
}

// findBoxes calculates the factors from the sums of the samples and of their squares.
//
// Parameters:
//   - r: the memory.
//   - b: the unit.
//   - to: receives the factors. The first row and the first column are outside the unit.
//   - radius: the distance from the middle of a square to its sides.
//   - strength: the strength of the filter.
func findBoxes[P sample](r *restorer, b *restorationBlock[P], to *boxes, radius int, strength uint32) {
	width := b.width + 2
	for y := 2 - radius; y < b.height+4+radius; y++ {
		src, sums := b.src[y*b.sourceStride:], &r.sums[y]
		for x := range width {
			sum, squares := int32(0), int32(0)
			for _, v := range src[x+2-radius : x+3+radius] {
				sum += int32(v)
				squares += int32(v) * int32(v)
			}
			sums[0][x], sums[1][x] = sum, squares
		}
	}
	count, inverse := uint32(9), uint32(455)
	if radius == 2 {
		count, inverse = 25, 164
	}
	extra := b.depth - 8
	// The large squares are only necessary for each second row.
	for y := 0; y < b.height+2; y += radius {
		rows := r.sums[y+2-radius:][:2*radius+1]
		for x := range width {
			var sum, squares uint32
			for i := range rows {
				sum += uint32(rows[i][0][x])
				squares += uint32(rows[i][1][x])
			}
			mean, square := (sum+1<<extra>>1)>>extra, (squares+1<<(2*extra)>>1)>>(2*extra)
			variance := uint32(max(int32(square*count-mean*mean), 0))
			weight := uint32(guidedWeights[min((variance*strength+1<<19)>>20, 255)])
			to[y][0][x], to[y][1][x] = int32(weight), int32((weight*sum*inverse+1<<11)>>12)
		}
	}
}
