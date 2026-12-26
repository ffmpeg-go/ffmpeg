// dav1d, inverse transforms with vectors
// Copyright © 2018-2019, VideoLAN and dav1d authors
// Copyright © 2018-2019, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/itx_1d.c and src/itx_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd && (amd64 || arm64)

package dav1d

import (
	"math/bits"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

// transformPass is one direction of a transform.
type transformPass struct {
	*network
	kind  int   // The type of the transform.
	level int   // The logarithm of the size less 2.
	last  uint8 // Exclusive or with the number of an output gives the position of the output. It is zero or size-1.
}

// transformPasses has the transforms. The indexes are the logarithm of the size less 2, the type, and the network level.
var transformPasses = func() (passes [squareSizes][transformKinds][networkLevels]transformPass) {
	for level := range passes {
		for kind := range passes[level] {
			for shorter := range passes[level][kind] {
				p := &passes[level][kind][shorter]
				*p = transformPass{kind: kind, level: level}
				if kind == flippedSine {
					p.kind, p.last = sine, uint8(4<<level-1)
				}
				p.network = networks[level][min(p.kind, sine)][shorter]
				if p.kind == identity || p.kind == sine && level == 0 {
					p.network = &straight
				}
			}
		}
	}
	return passes
}()

// transformPassFor returns a transform.
//
// Parameters:
//   - level: the logarithm of the size less 2.
//   - kind: the type of the transform.
//   - values: the number of inputs that can have values.
func transformPassFor(level, kind, values int) *transformPass {
	shorter := level + 2 - bits.Len(uint(values-1))
	return &transformPasses[level][kind][min(shorter, networkLevels-1)]
}

// output returns the slot that has the output with a position.
//
// Parameters:
//   - i: the position.
func (p *transformPass) output(i int) uint8 { return p.outputs[uint8(i)&63^p.last] & 63 }

// straight has the slots of the transforms that have no network.
var straight = func() (n network) {
	for i := range n.inputs {
		n.inputs[i], n.outputs[i] = uint8(i), uint8(i)
	}
	return n
}()

// multiplier is the identity transform: (v*factor + half) >> shift.
type multiplier struct{ factor, half, shift int32 }

// multipliers has the identity transforms for the logarithm of the size less 2.
var multipliers = [squareSizes]multiplier{{5793, 2048, 12}, {2, 0, 0}, {5793, 1024, 11}, {4, 0, 0}}

// wordSlots has the slots of a transform with 16-bit values. A slot has one value for each of 16 columns.
type wordSlots [64][16]int16

// wordMemory is the memory for a transform with 16-bit values. It is smaller than [transformBuffer].
type wordMemory struct {
	slots  wordSlots
	middle [64 * 64]int16 // The values between the two transforms.
}

// rotate does rotations.
//
// Parameters:
//   - list: the rotations.
func (s *wordSlots) rotate(list []rotation) {
	half := vec.BroadcastInt32x8(2048)
	for i := range list {
		r := &list[i]
		x, y := &s[r.x&63], &s[r.y&63]
		a, b := vec.LoadInt16x16Array(x), vec.LoadInt16x16Array(y)
		low, high := a.InterleaveLoGrouped(b), a.InterleaveHiGrouped(b)
		f, g := vec.BroadcastInt32x8(r.factors[0]).AsInt16x16(), vec.BroadcastInt32x8(r.factors[1]).AsInt16x16()
		low0, high0 := low.DotProductPairs(f).Add(half).ShiftAllRight(12), high.DotProductPairs(f).Add(half).ShiftAllRight(12)
		low1, high1 := low.DotProductPairs(g).Add(half).ShiftAllRight(12), high.DotProductPairs(g).Add(half).ShiftAllRight(12)
		low0.SaturateToInt16ConcatGrouped(high0).StoreArray(x)
		low1.SaturateToInt16ConcatGrouped(high1).StoreArray(y)
	}
}

// addAndSubtract does butterflies.
//
// Parameters:
//   - list: the butterflies.
func (s *wordSlots) addAndSubtract(list []butterfly) {
	for _, b := range list {
		x, y := &s[b.x&63], &s[b.y&63]
		v, w := vec.LoadInt16x16Array(x), vec.LoadInt16x16Array(y)
		v.AddSaturated(w).StoreArray(x)
		v.SubSaturated(w).StoreArray(y)
	}
}

// sineFactors has the factors of the sine transform with 4 points. The second index is the input.
var sineFactors = [4][4]int16{{1321, 3344, 3803, 2482}, {2482, 3344, -1321, -3803}, {3344, 0, -3344, 3344}, {3803, -3344, 2482, -1321}}

// sineFour does the sine transform with 4 points.
func (s *wordSlots) sineFour() {
	a, b, c, d := vec.LoadInt16x16Array(&s[0]), vec.LoadInt16x16Array(&s[1]), vec.LoadInt16x16Array(&s[2]), vec.LoadInt16x16Array(&s[3])
	low0, high0, low1, high1 := a.InterleaveLoGrouped(b), a.InterleaveHiGrouped(b), c.InterleaveLoGrouped(d), c.InterleaveHiGrouped(d)
	half := vec.BroadcastInt32x8(2048)
	for i := range sineFactors {
		f := &sineFactors[i]
		first := vec.BroadcastInt32x8(pixels.JoinFactors(f[0], f[1])).AsInt16x16()
		second := vec.BroadcastInt32x8(pixels.JoinFactors(f[2], f[3])).AsInt16x16()
		low := low0.DotProductPairs(first).Add(low1.DotProductPairs(second)).Add(half).ShiftAllRight(12)
		high := high0.DotProductPairs(first).Add(high1.DotProductPairs(second)).Add(half).ShiftAllRight(12)
		low.SaturateToInt16ConcatGrouped(high).StoreArray(&s[i])
	}
}

// scale does the identity transform.
//
// Parameters:
//   - f: the transform.
//   - count: the number of slots.
func (s *wordSlots) scale(f multiplier, count int) {
	if f.shift == 0 { // The factor is 2 or 4.
		for i := range s[:count] {
			v := vec.LoadInt16x16Array(&s[i])
			v = v.AddSaturated(v)
			if f.factor == 4 {
				v = v.AddSaturated(v)
			}
			v.StoreArray(&s[i])
		}
		return
	}
	factors, shift := vec.BroadcastInt32x8(pixels.JoinFactors(int16(f.factor), int16(f.half))).AsInt16x16(), vec.BroadcastUint32x8(uint32(f.shift))
	one := vec.BroadcastInt16x16(1)
	for i := range s[:count] {
		v := vec.LoadInt16x16Array(&s[i])
		low := v.InterleaveLoGrouped(one).DotProductPairs(factors).ShiftRight(shift)
		high := v.InterleaveHiGrouped(one).DotProductPairs(factors).ShiftRight(shift)
		low.SaturateToInt16ConcatGrouped(high).StoreArray(&s[i])
	}
}

// transform does one direction of a transform for 16 columns.
//
// Parameters:
//   - p: the transform.
//   - values: the number of inputs in the slots.
func (s *wordSlots) transform(p *transformPass, values int) {
	if p.kind == identity {
		s.scale(multipliers[p.level], values)
		return
	}
	if p.size == 0 {
		s.sineFour()
		return
	}
	for i := range p.stages {
		s.rotate(p.stages[i].rotations)
		s.addAndSubtract(p.stages[i].butterflies)
	}
	for _, i := range p.negated {
		slot := &s[i&63]
		vec.Int16x16{}.SubSaturated(vec.LoadInt16x16Array(slot)).StoreArray(slot)
	}
}

// clearFrom sets the slots of the inputs without values to zero.
//
// Parameters:
//   - p: the transform.
//   - values: the number of inputs with values.
//   - size: the number of inputs.
func (s *wordSlots) clearFrom(p *transformPass, values, size int) {
	for i := values; i < size; i++ {
		vec.Int16x16{}.StoreArray(&s[p.inputs[i&63]&63])
	}
}

// rowReader changes the coefficients of a transform to the values for the horizontal transform.
type rowReader struct {
	steps [3]multiplier
	count int // The number of steps.
}

// add adds a calculation.
//
// Parameters:
//   - f: the calculation.
func (r *rowReader) add(f multiplier) { r.steps[r.count], r.count = f, r.count+1 }

// newRowReader makes a reader. The reader does the full identity transform, because its values can have more than 16 bits.
//
// Parameters:
//   - size: the size of the transform.
//   - p: the horizontal transform.
func newRowReader(size int, p *transformPass) (r rowReader) {
	if d := &transformDimensions[size]; max(d.log2Width, d.log2Height) == min(d.log2Width, d.log2Height)+1 {
		r.add(multiplier{181, 128, 8})
	}
	if p.kind == identity {
		r.add(multipliers[p.level])
		if shift := int32(transformShifts[size]); shift > 0 {
			r.add(multiplier{1, 1 << (shift - 1), shift})
		}
	}
	return r
}

// calculate changes eight coefficients.
//
// Parameters:
//   - v: the coefficients.
func (r *rowReader) calculate(v vec.Int32x8) vec.Int32x8 {
	for i := range r.steps[:r.count] {
		f := &r.steps[i]
		v = v.Mul(vec.BroadcastInt32x8(f.factor)).Add(vec.BroadcastInt32x8(f.half)).ShiftRight(vec.BroadcastUint32x8(uint32(f.shift)))
	}
	return v
}

// read reads one column of coefficients. The order of the values in the slot is [wordOrder].
//
// Parameters:
//   - slot: the output.
//   - src: the coefficients.
//   - rows: the number of coefficients in a column of the block. The function reads a maximum of 16.
func (r *rowReader) read(slot *[16]int16, src []int32, rows int) {
	var a, b vec.Int32x8
	if rows == 4 {
		a = a.SetLo(vec.LoadInt32x4(src))
	} else {
		a = vec.LoadInt32x8(src)
	}
	if rows > 8 {
		b = r.calculate(vec.LoadInt32x8(src[8:]))
	}
	r.calculate(a).SaturateToInt16ConcatGrouped(b).StoreArray(slot)
}

// wordOrder gives the rows that a vector contains after the instruction that joins two vectors with 32-bit values.
var wordOrder = [16]uint8{0, 1, 2, 3, 8, 9, 10, 11, 4, 5, 6, 7, 12, 13, 14, 15}

// flip makes the slots the rows of the block between the two transforms.
//
// Parameters:
//   - p: the horizontal transform.
//   - start: the position of the first row in the field middle.
//   - step: the distance between two rows.
//   - width: the number of columns.
//   - shift: the number of low bits to remove.
func (m *wordMemory) flip(p *transformPass, start, step, width int, shift uint8) {
	one := vec.BroadcastInt16x16(1)
	for x := 0; x < width; x += 8 {
		row := func(i int) vec.Int16x16 {
			v := vec.LoadInt16x16Array(&m.slots[p.output(x+i)])
			switch shift { // The result is (v + 1<<shift>>1) >> shift. A usual sum can have more than 16 bits.
			case 1:
				return v.ShiftAllRight(1).Add(v.And(one))
			case 2:
				return v.ShiftAllRight(1).Add(one).ShiftAllRight(1)
			}
			return v
		}
		r0, r1, r2, r3, r4, r5, r6, r7 := row(0), row(1), row(2), row(3), row(4), row(5), row(6), row(7)
		r0, r4 = r0.InterleaveLoGrouped(r4), r0.InterleaveHiGrouped(r4)
		r1, r5 = r1.InterleaveLoGrouped(r5), r1.InterleaveHiGrouped(r5)
		r2, r6 = r2.InterleaveLoGrouped(r6), r2.InterleaveHiGrouped(r6)
		r3, r7 = r3.InterleaveLoGrouped(r7), r3.InterleaveHiGrouped(r7)
		r0, r2 = r0.InterleaveLoGrouped(r2), r0.InterleaveHiGrouped(r2)
		r1, r3 = r1.InterleaveLoGrouped(r3), r1.InterleaveHiGrouped(r3)
		r4, r6 = r4.InterleaveLoGrouped(r6), r4.InterleaveHiGrouped(r6)
		r5, r7 = r5.InterleaveLoGrouped(r7), r5.InterleaveHiGrouped(r7)
		// store writes the rows i and i+1 of the two halves.
		store := func(i int, a, b vec.Int16x16) {
			first, second := a.InterleaveLoGrouped(b), a.InterleaveHiGrouped(b)
			first.GetLo().Store(m.middle[start+int(wordOrder[i])*step+x:])
			second.GetLo().Store(m.middle[start+int(wordOrder[i+1])*step+x:])
			first.GetHi().Store(m.middle[start+int(wordOrder[i+8])*step+x:])
			second.GetHi().Store(m.middle[start+int(wordOrder[i+9])*step+x:])
		}
		store(0, r0, r1)
		store(2, r2, r3)
		store(4, r4, r5)
		store(6, r6, r7)
	}
}

// addSlots adds the output of the vertical transform to the samples.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - s: the output of the transform.
//   - p: the vertical transform.
//   - width: the number of columns, 4, 8 or 16.
//   - height: the number of rows.
//   - most: the largest value of a sample.
func addSlots[P sample](dst []P, stride int, s *wordSlots, p *transformPass, width, height int, most int32) {
	one, largest := vec.BroadcastInt16x16(1), vec.BroadcastInt16x16(int16(most))
	for y := range height {
		row := dst[y*stride:][:width]
		change := vec.LoadInt16x16Array(&s[p.output(y)]).ShiftAllRight(3).Add(one).ShiftAllRight(1)
		storeSamples(row, loadFewSamples(row, width).Add(change), largest, width)
	}
}

// loadFewSamples reads 4, 8 or 16 samples.
//
// Parameters:
//   - src: the samples.
//   - width: the number of samples.
func loadFewSamples[P sample](src []P, width int) vec.Int16x16 {
	if isByte[P]() {
		return pixels.LoadFewBytes(sameMemory[uint8](src), width).ExtendToUint16().BitsToInt16()
	}
	words := sameMemory[uint16](src)
	switch {
	case width >= 16:
		return vec.LoadInt16x16(pixels.Signed(words))
	case width == 8:
		return vec.Int16x16{}.SetLo(vec.LoadInt16x8(pixels.Signed(words)))
	}
	first := vec.Uint64x2{}.SetElem(0, *(*uint64)(unsafe.Pointer(&words[:4][0])))
	return vec.Int16x16{}.SetLo(first.AsUint16x8().BitsToInt16())
}

// largestRow is the largest sum of the absolute values of the coefficients in a row where no value in a horizontal transform has more
// than 16 bits.
const largestRow = 1 << 14

// hasSmallRows tells if the sum of the absolute values in each row of coefficients is less than [largestRow].
//
// Parameters:
//   - coefficients: the coefficients. The columns are contiguous.
//   - rows: the number of coefficients in a column.
//   - used, usedColumns: the numbers of rows and columns that can have coefficients that are not zero.
func hasSmallRows(coefficients []int32, rows, used, usedColumns int) bool {
	all := vec.BroadcastUint32x8(0)
	for y := 0; y < used; y += 8 {
		sum := vec.BroadcastUint32x8(0)
		for x := range usedColumns {
			column := coefficients[x*rows+y:]
			if rows == 4 {
				sum = sum.Add(vec.Int32x8{}.SetLo(vec.LoadInt32x4(column)).Abs().ToBits())
			} else {
				sum = sum.Add(vec.LoadInt32x8(column).Abs().ToBits())
			}
		}
		all = all.Or(sum) // The limit is a power of two.
	}
	return all.ShiftAllRight(14).AsInt16x16().IsZero()
}

// addTransformWords is [addTransform] with 16-bit values, as in the assembly code of dav1d for 8 bits. For samples with 10 bits, the
// rows of coefficients must be small. The function does not support samples with 12 bits.
//
// Parameters: refer to addTransform.
func addTransformWords[P sample](dst []P, stride int, coefficients []int32, last, size, kind int, most int32, buffer *transformBuffer) {
	d := &transformDimensions[size]
	width, height := 4*int(d.width), 4*int(d.height)
	rows := min(height, 32)
	used, usedColumns := usedRows(size, kind, last), usedColumns(size, kind, last)
	horizontal := transformPassFor(int(d.log2Width), int(transformPairs[kind][0]), usedColumns)
	vertical := transformPassFor(int(d.log2Height), int(transformPairs[kind][1]), used)
	if !isByte[P]() && transformPairs[kind][0] != identity && !hasSmallRows(coefficients, rows, used, usedColumns) {
		addTransform(dst, stride, coefficients, last, size, kind, most, buffer)
		return
	}
	m := (*wordMemory)(unsafe.Pointer(buffer))
	step := max(width, 16)
	reader := newRowReader(size, horizontal)
	for y := 0; y < used; y += 16 {
		for x := range usedColumns {
			reader.read(&m.slots[horizontal.inputs[x&63]&63], coefficients[x*rows+y:], rows)
		}
		m.slots.clearFrom(horizontal, usedColumns, width)
		shift := transformShifts[size]
		if horizontal.kind == identity {
			shift = 0
		} else {
			m.slots.transform(horizontal, usedColumns)
		}
		m.flip(horizontal, y*step, step, width, shift)
	}
	clear(coefficients[:rows*usedColumns])
	for x := 0; x < width; x += 16 {
		for y := range used {
			vec.LoadInt16x16(m.middle[y*step+x:]).StoreArray(&m.slots[vertical.inputs[y&63]&63])
		}
		m.slots.clearFrom(vertical, used, height)
		m.slots.transform(vertical, used)
		addSlots(dst[x:], stride, &m.slots, vertical, min(width-x, 16), height, most)
	}
	vec.ClearUpperHalves()
}

// usedColumns returns the number of columns that can have coefficients that are not zero.
//
// Parameters: refer to [usedRows].
func usedColumns(size, kind, last int) int {
	d := &transformDimensions[size]
	switch transformClasses[kind] {
	case classHorizontal:
		return last>>(d.log2Height+2) + 1
	case classVertical:
		return min(4*int(d.width), last+1)
	}
	return int(lastColumns[size][last]) + 1
}

// lastColumns gives the last column with a coefficient that is not zero. The indexes are the same as in [lastRows].
var lastColumns = func() (columns [transformSizes][]uint8) {
	for size, order := range scanOrders {
		height := uint16(min(4*int(transformDimensions[size].height), 32))
		last := uint8(0)
		for _, position := range order {
			last = max(last, uint8(position/height))
			columns[size] = append(columns[size], last)
		}
	}
	return columns
}()

// addTransformAVX2 is [addTransform] with vectors.
//
// Parameters: refer to addTransform.
func addTransformAVX2[P sample](dst []P, stride int, coefficients []int32, last, size, kind int, most int32, buffer *transformBuffer) {
	if last == 0 && kind == cosineCosine {
		d := &transformDimensions[size]
		addMeanAVX2(dst, stride, 4*int(d.width), 4*int(d.height), takeMean(coefficients, size), most)
		return
	}
	if size == size4x4 || most > 1023 { // Vectors are not faster for the smallest size.
		addTransform(dst, stride, coefficients, last, size, kind, most, buffer)
		return
	}
	addTransformWords(dst, stride, coefficients, last, size, kind, most, buffer)
}

// addMeanAVX2 is [addMean] with vectors.
//
// Parameters: refer to addMean.
func addMeanAVX2[P sample](dst []P, stride, width, height int, mean, most int32) {
	if width < 16 && !isByte[P]() {
		addMean(dst, stride, width, height, mean, most)
		return
	}
	change, largest := vec.BroadcastInt16x16(int16(mean)), vec.BroadcastInt16x16(int16(most))
	for y := range height {
		row := dst[y*stride:][:width]
		if width < 16 {
			bytes := sameMemory[uint8](row)
			old := pixels.LoadFewBytes(bytes, width).ExtendToUint16().BitsToInt16()
			pixels.StoreFewBytes(bytes, pixels.LimitToBytes(old.Add(change)), width)
			continue
		}
		for x := 0; x < width; x += 16 {
			storeSamples(row[x:], loadSamples(row[x:]).Add(change), largest, 16)
		}
	}
	vec.ClearUpperHalves()
}
