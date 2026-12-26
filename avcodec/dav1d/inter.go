// dav1d, prediction from other frames
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/mc_tmpl.c and src/recon_tmpl.c in dav1d 1.6.0.

package dav1d

// middleBits returns the number of additional bits in the values between two filters.
//
// Parameters:
//   - most: the largest value of a sample.
func middleBits(most int32) uint {
	if most > 0x3ff {
		return 2
	}
	return 4
}

// middleBias returns the number that the decoder subtracts from the values before the mix of two predictions. Then a value with a
// depth of more than 8 bits agrees with the type int16.
//
// Parameters:
//   - most: the largest value of a sample.
func middleBias(most int32) int32 {
	if most > 0xff {
		return 8192
	}
	return 0
}

// tapsFor returns the filter for a position between two samples.
//
// Parameters:
//   - kind: the filter of the block.
//   - size: the number of samples in the direction of the filter. Small blocks have filters with 4 taps.
//   - position: the position in units of 1/16 sample. It is not zero.
func tapsFor(kind uint8, size, position int) *[8]int8 {
	switch {
	case kind == tapsLinear:
		kind = 5
	case size <= 4:
		kind = 3 + kind&1
	}
	return &interpolationTaps[kind][position-1]
}

// apply returns the sum of 8 samples multiplied by the filter.
//
// Parameters:
//   - taps: the filter.
//   - src: the samples. The first one is for the first tap.
//   - step: the distance between two samples.
func apply[T ~uint8 | ~uint16 | ~int16](taps *[8]int8, src []T, step int) int32 {
	sum := int32(0)
	for i, w := range taps {
		sum += int32(w) * int32(src[i*step])
	}
	return sum
}

// interpolation describes a block of samples from a reference, and the filters for it. If there is a horizontal filter, the samples
// start 3 columns before the block. If there is a vertical filter, the samples start 3 rows before the block.
type interpolation[P sample] struct {
	src           []P
	stride        int
	width, height int
	across, down  *[8]int8 // The horizontal and the vertical filter, or nil.
	most          int32    // The largest value of a sample.
}

// middle is memory for the values between the horizontal and the vertical filter. A row has 128 values.
type middle [128 * (128 + 7)]int16

// filterRows applies the horizontal filter to the block and to 7 additional rows.
//
// Parameters:
//   - s: the samples and the filters.
//   - rows: receives the values.
func filterRows[P sample](s *interpolation[P], rows *middle) {
	shift := 6 - middleBits(s.most)
	round := int32(1) << shift >> 1
	for y := range s.height + 7 {
		src, dst := s.src[y*s.stride:], rows[y*128:][:s.width]
		for x := range dst {
			dst[x] = int16((apply(s.across, src[x:], 1) + round) >> shift)
		}
	}
}

// interpolate writes the samples of a block.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows of dst.
//   - s: the samples of the reference and the filters.
//   - rows: memory for the function.
func interpolate[P sample](dst []P, stride int, s *interpolation[P], rows *middle) {
	extra := middleBits(s.most)
	if s.across != nil && s.down != nil {
		filterRows(s, rows)
		shift := 6 + extra
		for y := range s.height {
			for x := range s.width {
				dst[y*stride+x] = limit[P]((apply(s.down, rows[y*128+x:], 128)+1<<shift>>1)>>shift, s.most)
			}
		}
		return
	}
	taps, step, round := s.down, s.stride, int32(32)
	if s.across != nil {
		taps, step, round = s.across, 1, 32+1<<(6-extra)>>1
	}
	for y := range s.height {
		src, row := s.src[y*s.stride:], dst[y*stride:][:s.width]
		if taps == nil {
			copy(row, src)
			continue
		}
		for x := range row {
			row[x] = limit[P]((apply(taps, src[x:], step)+round)>>6, s.most)
		}
	}
}

// prepare writes the values of a block for a mix of two predictions. The rows of the result are contiguous.
//
// Parameters:
//   - dst: receives the values.
//   - s: the samples of the reference and the filters.
//   - rows: memory for the function.
func prepare[P sample](dst []int16, s *interpolation[P], rows *middle) {
	extra, bias := middleBits(s.most), middleBias(s.most)
	if s.across != nil && s.down != nil {
		filterRows(s, rows)
		for y := range s.height {
			for x := range s.width {
				dst[y*s.width+x] = int16((apply(s.down, rows[y*128+x:], 128)+32)>>6 - bias)
			}
		}
		return
	}
	taps, step := s.down, s.stride
	if s.across != nil {
		taps, step = s.across, 1
	}
	shift := 6 - extra
	round := int32(1)<<shift>>1 - bias<<shift
	for y := range s.height {
		src, row := s.src[y*s.stride:], dst[y*s.width:][:s.width]
		if taps == nil {
			for x, v := range src[:s.width] {
				row[x] = int16(int32(v)<<extra - bias)
			}
			continue
		}
		for x := range row {
			row[x] = int16((apply(taps, src[x:], step) + round) >> shift)
		}
	}
}

// scaling is the relation between the size of a reference and the size of the frame in one direction.
type scaling struct {
	factor int // In units of 1/16384. The value 0 is for a reference with the same size as the frame.
	step   int // The distance between two samples in the reference, in units of 1/1024 sample.
}

// newScaling finds the relation of two sizes.
//
// Parameters:
//   - reference: the size of the reference.
//   - size: the size of the frame.
func newScaling(reference, size int) scaling {
	factor := (reference<<14 + size>>1) / size
	return scaling{factor: factor, step: (factor + 8) >> 4}
}

// position returns the position in the reference in units of 1/1024 sample.
//
// Parameters:
//   - v: the position in the frame in units of 1/16 sample.
func (s scaling) position(v int) int {
	p := v*s.factor + (s.factor-0x4000)*8
	return withSign((abs(p)+128)>>8, p) + 32
}

// scaledBlock describes a block from a reference with a different size. The samples start 3 rows and 3 columns before the block.
type scaledBlock[P sample] struct {
	src           []P
	stride        int
	width, height int
	x, y          int // The position of the first sample in units of 1/1024 sample. It is less than one sample.
	stepX, stepY  int
	across, down  uint8 // The filters.
	most          int32
}

// wholeTaps is the filter for a position on a sample.
var wholeTaps = [8]int8{3: 64}

// scale makes the samples of a block from a reference with a different size.
//
// Parameters:
//   - s: the block.
//   - to: receives the samples.
func (p *samplePainter[P]) scale(s *scaledBlock[P], to target[P]) {
	extra, bias := middleBits(s.most), middleBias(s.most)
	taps := func(kind uint8, size, position int) *[8]int8 {
		if position = position & 0x3ff >> 6; position != 0 {
			return tapsFor(kind, size, position)
		}
		return &wholeTaps
	}
	// The horizontal filter makes all necessary rows.
	rows := (s.y+(s.height-1)*s.stepY)>>10 + 8
	values := sized(p.scaledRows, rows*s.width)
	p.scaledRows = values
	shift := 6 - extra
	for x := range s.width {
		position := s.x + x*s.stepX
		across := taps(s.across, s.width, position)
		for y := range rows {
			values[y*s.width+x] = int16((apply(across, s.src[y*s.stride+position>>10:], 1) + 1<<shift>>1) >> shift)
		}
	}
	for y := range s.height {
		position := s.y + y*s.stepY
		down := taps(s.down, s.height, position)
		from := position >> 10 * s.width
		for x := range s.width {
			sum := apply(down, values[from+x:], s.width)
			if to.prepared != nil {
				to.prepared[y*s.width+x] = int16((sum+32)>>6 - bias)
			} else {
				to.pix[y*to.stride+x] = limit[P]((sum+1<<(5+extra))>>(6+extra), s.most)
			}
		}
	}
}

// warpBlock describes a block of 8x8 samples from a reference with a warped motion. The samples start 3 rows and 3 columns before the
// block.
type warpBlock[P sample] struct {
	src    []P
	stride int
	shear  *[4]int16
	x, y   int32 // The position of the first sample in units of 1/65536 sample.
	most   int32
}

// warpRows applies the horizontal filters of a block with a warped motion.
//
// Parameters:
//   - b: the block.
//   - rows: receives 15 rows.
func warpRows[P sample](b *warpBlock[P], rows *[15 * 8]int16) {
	shift := 7 - middleBits(b.most)
	for y := range 15 {
		position := b.x + int32(y)*int32(b.shear[1])
		src := b.src[y*b.stride:]
		for x := range 8 {
			taps := &warpTaps[64+(position+512)>>10]
			rows[y*8+x] = int16((apply(taps, src[x:], 1) + 1<<shift>>1) >> shift)
			position += int32(b.shear[0])
		}
	}
}

// warp8 makes a block of 8x8 samples with a warped motion.
//
// Parameters:
//   - b: the block.
//   - to: receives the samples. The rows of prepared values have the distance stride.
func (p *samplePainter[P]) warp8(b *warpBlock[P], to target[P]) {
	warpRows(b, &p.warped)
	extra, bias := middleBits(b.most), middleBias(b.most)
	for y := range 8 {
		position := b.y + int32(y)*int32(b.shear[3])
		for x := range 8 {
			sum := apply(&warpTaps[64+(position+512)>>10], p.warped[y*8+x:], 8)
			if to.prepared != nil {
				to.prepared[y*to.stride+x] = int16((sum+64)>>7 - bias)
			} else {
				to.pix[y*to.stride+x] = limit[P]((sum+1<<(6+extra))>>(7+extra), b.most)
			}
			position += int32(b.shear[2])
		}
	}
}

// mixture describes a mix of two prepared predictions. The rows of the lists are contiguous.
type mixture[P sample] struct {
	dst           []P
	stride        int
	first, second []int16
	width, height int
	most          int32
}

// average writes the weighted mean of two predictions.
//
// Parameters:
//   - m: the predictions.
//   - weight: the weight of the first prediction in units of 1/16.
func average[P sample](m *mixture[P], weight int32) {
	extra := middleBits(m.most)
	round := (8<<extra + middleBias(m.most)*16)
	for y := range m.height {
		row := m.dst[y*m.stride:][:m.width]
		first, second := m.first[y*m.width:][:m.width], m.second[y*m.width:][:m.width]
		for x := range row {
			row[x] = limit[P]((int32(first[x])*weight+int32(second[x])*(16-weight)+round)>>(extra+4), m.most)
		}
	}
}

// combine writes the mean of two predictions with a weight for each sample.
//
// Parameters:
//   - m: the predictions.
//   - mask: the weights of the first prediction in units of 1/64.
func combine[P sample](m *mixture[P], mask []uint8) {
	extra := middleBits(m.most)
	round := 32<<extra + middleBias(m.most)*64
	for y := range m.height {
		row, weights := m.dst[y*m.stride:][:m.width], mask[y*m.width:][:m.width]
		first, second := m.first[y*m.width:][:m.width], m.second[y*m.width:][:m.width]
		for x := range row {
			w := int32(weights[x])
			row[x] = limit[P]((int32(first[x])*w+int32(second[x])*(64-w)+round)>>(extra+6), m.most)
		}
	}
}

// findWeights calculates the weights from the difference of two predictions.
//
// Parameters:
//   - m: the predictions.
//   - weights: receives the weights for luma.
func findWeights[P sample](m *mixture[P], weights []uint8) {
	depth := uint(log2(int(m.most) + 1))
	shift := depth + middleBits(m.most) - 4
	round := int32(1) << (shift - 5)
	for i := range weights[:m.width*m.height] {
		weights[i] = uint8(min(38+(abs(int32(m.first[i])-int32(m.second[i]))+round)>>shift, 64))
	}
}

// shrinkWeights calculates the weights for chroma from the weights for luma.
//
// Parameters:
//   - weights: the weights for luma. The function replaces them.
//   - width, height: the size of the block for luma.
//   - sign: 1 if the order of the predictions is different from the bitstream.
//   - smallX, smallY: 1 if chroma has half of the samples in this direction.
func shrinkWeights(weights []uint8, width, height, sign, smallX, smallY int) {
	if smallX == 0 {
		return
	}
	next := 0
	for y := 0; y < height; y += 1 + smallY {
		row := weights[y*width:][:width<<uint(smallY)]
		for x := 0; x < width; x += 2 {
			sum := int(row[x]) + int(row[x+1])
			if smallY != 0 {
				sum = (sum + int(row[width+x]) + int(row[width+x+1]) + 2 - sign) >> 2
			} else {
				sum = (sum + 1 - sign) >> 1
			}
			weights[next] = uint8(sum)
			next++
		}
	}
}

// blend mixes the samples of a block with other samples.
//
// Parameters:
//   - dst: the samples of the block.
//   - stride: the distance between two rows of dst.
//   - src: the other samples.
//   - weights: the weights of the other samples in units of 1/64.
//   - width, height: the size.
//   - sourceStride: the distance between two rows of src.
//   - stepX, stepY: the distance between two weights in each direction.
func blend[P sample](dst []P, stride int, src []P, weights []uint8, width, height, sourceStride, stepX, stepY int) {
	for y := range height {
		row, other := dst[y*stride:][:width], src[y*sourceStride:][:width]
		for x, v := range other {
			w := uint32(weights[y*stepY+x*stepX])
			row[x] = P((uint32(row[x])*(64-w) + uint32(v)*w + 32) >> 6)
		}
	}
}
