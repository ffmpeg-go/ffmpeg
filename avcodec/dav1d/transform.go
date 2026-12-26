// dav1d, inverse transforms
// Copyright © 2018-2019, VideoLAN and dav1d authors
// Copyright © 2018-2019, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/itx_1d.c and src/itx_tmpl.c in dav1d 1.6.0.

package dav1d

// transformFunc replaces a list of values by their transform.
//
// Parameters:
//   - v: the values.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
type transformFunc func(v []int32, stride int, low, high int32)

// The types of a transform in one direction.
const (
	cosine = iota
	sine
	flippedSine
	identity
	transformKinds
)

// transformFuncs has the functions for each size and type.
var transformFuncs = [squareSizes][4]transformFunc{
	{
		func(v []int32, stride int, low, high int32) { inverseCosine4(v, stride, low, high, false) },
		func(v []int32, stride int, low, high int32) { inverseSine4(v, stride, low, high, 0, stride) },
		func(v []int32, stride int, low, high int32) { inverseSine4(v, stride, low, high, 3*stride, -stride) },
		scaleValues4,
	},
	{
		func(v []int32, stride int, low, high int32) { inverseCosine8(v, stride, low, high, false) },
		func(v []int32, stride int, low, high int32) { inverseSine8(v, stride, low, high, 0, stride) },
		func(v []int32, stride int, low, high int32) { inverseSine8(v, stride, low, high, 7*stride, -stride) },
		scaleValues8,
	},
	{
		func(v []int32, stride int, low, high int32) { inverseCosine16(v, stride, low, high, false) },
		func(v []int32, stride int, low, high int32) { inverseSine16(v, stride, low, high, 0, stride) },
		func(v []int32, stride int, low, high int32) { inverseSine16(v, stride, low, high, 15*stride, -stride) },
		scaleValues16,
	},
	{
		cosine:   func(v []int32, stride int, low, high int32) { inverseCosine32(v, stride, low, high, false) },
		identity: scaleValues32,
	},
	{cosine: inverseCosine64},
}

// transformPairs gives the types of the horizontal and the vertical transform.
var transformPairs = [transformTypes][2]uint8{
	cosineCosine:     {cosine, cosine},
	sineCosine:       {cosine, sine},
	cosineSine:       {sine, cosine},
	sineSine:         {sine, sine},
	flipCosine:       {cosine, flippedSine},
	cosineFlip:       {flippedSine, cosine},
	flipFlip:         {flippedSine, flippedSine},
	sineFlip:         {flippedSine, sine},
	flipSine:         {sine, flippedSine},
	identityIdentity: {identity, identity},
	cosineIdentity:   {identity, cosine},
	identityCosine:   {cosine, identity},
	sineIdentity:     {identity, sine},
	identitySine:     {sine, identity},
	flipIdentity:     {identity, flippedSine},
	identityFlip:     {flippedSine, identity},
}

// transformShifts gives the number of bits that the first transform removes.
var transformShifts = [transformSizes]uint8{
	size4x4: 0, size4x8: 0, size4x16: 1, size8x4: 0, size8x8: 1, size8x16: 1, size8x32: 2, size16x4: 1, size16x8: 1, size16x16: 2,
	size16x32: 1, size16x64: 2, size32x8: 2, size32x16: 1, size32x32: 2, size32x64: 1, size64x16: 2, size64x32: 1, size64x64: 2,
}

// transformBuffer contains the values between the two transforms.
type transformBuffer [64 * 64]int32

// addTransform adds the inverse transform of some coefficients to the samples. It then sets the coefficients to zero.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows of samples.
//   - coefficients: the coefficients. The columns are contiguous. A block has a maximum of 32 rows and 32 columns.
//   - last: the index of the last coefficient that is not zero, in the order of the bitstream.
//   - size: the size of the transform.
//   - kind: the type of the transform.
//   - most: the largest value of a sample.
//   - buffer: memory for the function.
func addTransform[P sample](dst []P, stride int, coefficients []int32, last, size, kind int, most int32, buffer *transformBuffer) {
	if kind == walshWalsh {
		addWalsh(dst, stride, coefficients, most)
		return
	}
	d := &transformDimensions[size]
	width, height := 4*int(d.width), 4*int(d.height)
	shift := transformShifts[size]
	round := int32(1) << shift >> 1
	isHalf := width == 2*height || height == 2*width
	if last == 0 && kind == cosineCosine {
		addMean(dst, stride, width, height, takeMean(coefficients, size), most)
		return
	}

	rows, columns := min(height, 32), min(width, 32)
	lowRow, lowColumn := int32(-0x8000), int32(-0x8000)
	if most > 255 {
		lowRow, lowColumn = ^most<<7, ^most<<5
	}
	pair := transformPairs[kind]
	used := usedRows(size, kind, last)
	horizontal, vertical := transformFuncs[d.log2Width][pair[0]], transformFuncs[d.log2Height][pair[1]]
	for y := range used {
		row := buffer[y*width:][:width]
		if isHalf {
			for x := range columns {
				row[x] = (coefficients[y+x*rows]*181 + 128) >> 8
			}
		} else {
			for x := range columns {
				row[x] = coefficients[y+x*rows]
			}
		}
		horizontal(row, 1, lowRow, ^lowRow)
		for x, v := range row {
			row[x] = clip((v+round)>>shift, lowColumn, ^lowColumn)
		}
	}
	clear(buffer[used*width : rows*width])
	clear(coefficients[:rows*columns])
	for x := range width {
		vertical(buffer[x:], width, lowColumn, ^lowColumn)
	}
	for y := range height {
		row, change := dst[y*stride:][:width], buffer[y*width:][:width]
		for x, v := range change {
			row[x] = P(clip(int32(row[x])+(v+8)>>4, 0, most))
		}
	}
}

// takeMean returns the value to add to all samples if only the first coefficient is not zero. It then sets this coefficient to zero.
//
// Parameters:
//   - coefficients: the coefficients.
//   - size: the size of the transform.
func takeMean(coefficients []int32, size int) int32 {
	d := &transformDimensions[size]
	mean, shift := coefficients[0], transformShifts[size]
	coefficients[0] = 0
	if d.width == 2*d.height || d.height == 2*d.width {
		mean = (mean*181 + 128) >> 8
	}
	mean = (mean*181 + 128) >> 8
	mean = (mean + int32(1)<<shift>>1) >> shift
	return (mean*181 + 128 + 2048) >> 12
}

// usedRows returns the number of rows that can have coefficients that are not zero.
//
// Parameters:
//   - size: the size of the transform.
//   - kind: the type of the transform.
//   - last: the index of the last coefficient that is not zero.
func usedRows(size, kind, last int) int {
	d := &transformDimensions[size]
	switch transformClasses[kind] {
	case classHorizontal:
		return min(4*int(d.height), last+1)
	case classVertical:
		return last>>(d.log2Width+2) + 1
	}
	return int(lastRows[size][last]) + 1
}

// addMean adds a constant value to a block of samples.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - width, height: the size of the block.
//   - mean: the value.
//   - most: the largest value of a sample.
func addMean[P sample](dst []P, stride, width, height int, mean, most int32) {
	for y := range height {
		row := dst[y*stride:][:width]
		for x, v := range row {
			row[x] = P(clip(int32(v)+mean, 0, most))
		}
	}
}

// addWalsh adds the inverse Walsh-Hadamard transform of 4x4 coefficients to the samples. It then sets the coefficients to zero.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - coefficients: the coefficients. The columns are contiguous.
//   - most: the largest value of a sample.
func addWalsh[P sample](dst []P, stride int, coefficients []int32, most int32) {
	var values [16]int32
	for y := range 4 {
		for x := range 4 {
			values[4*y+x] = coefficients[y+4*x] >> 2
		}
		inverseWalsh(values[4*y:], 1)
	}
	clear(coefficients[:16])
	for x := range 4 {
		inverseWalsh(values[x:], 4)
	}
	for y := range 4 {
		row := dst[y*stride:][:4]
		for x, v := range row {
			row[x] = P(clip(int32(v)+values[4*y+x], 0, most))
		}
	}
}

// inverseWalsh is a Walsh-Hadamard transform with 4 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
func inverseWalsh(v []int32, stride int) {
	in1, in3 := v[stride], v[3*stride]
	t0 := v[0] + in1
	t2 := v[2*stride] - in3
	t4 := (t0 - t2) >> 1
	t3 := t4 - in3
	t1 := t4 - in1
	v[0] = t0 - t3
	v[stride] = t3
	v[2*stride] = t1
	v[3*stride] = t2 + t1
}

// scaleValues4 is the identity transform with 4 points.
//
// Parameters: refer to [transformFunc].
func scaleValues4(v []int32, stride int, _, _ int32) {
	for i := range 4 {
		in := v[i*stride]
		v[i*stride] = in + (in*1697+2048)>>12
	}
}

// scaleValues8 is the identity transform with 8 points.
//
// Parameters: refer to [transformFunc].
func scaleValues8(v []int32, stride int, _, _ int32) {
	for i := range 8 {
		v[i*stride] *= 2
	}
}

// scaleValues16 is the identity transform with 16 points.
//
// Parameters: refer to [transformFunc].
func scaleValues16(v []int32, stride int, _, _ int32) {
	for i := range 16 {
		in := v[i*stride]
		v[i*stride] = 2*in + (in*1697+1024)>>11
	}
}

// scaleValues32 is the identity transform with 32 points.
//
// Parameters: refer to [transformFunc].
func scaleValues32(v []int32, stride int, _, _ int32) {
	for i := range 32 {
		v[i*stride] *= 4
	}
}

// inverseCosine4 is a cosine transform with 4 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - half: true if the second half of the coefficients is zero.
func inverseCosine4(v []int32, stride int, low, high int32, half bool) {
	in0 := v[0]
	in1 := v[stride]
	var t0, t1, t2, t3 int32
	if half {
		t1 = (in0*181 + 128) >> 8
		t0 = t1
		t2 = (in1*1567 + 2048) >> 12
		t3 = (in1*3784 + 2048) >> 12
	} else {
		in2 := v[2*stride]
		in3 := v[3*stride]
		t0 = ((in0+in2)*181 + 128) >> 8
		t1 = ((in0-in2)*181 + 128) >> 8
		t2 = ((in1*1567 - in3*(3784-4096) + 2048) >> 12) - in3
		t3 = ((in1*(3784-4096) + in3*1567 + 2048) >> 12) + in1
	}
	v[0] = clip(t0+t3, low, high)
	v[stride] = clip(t1+t2, low, high)
	v[2*stride] = clip(t1-t2, low, high)
	v[3*stride] = clip(t0-t3, low, high)
}

// inverseCosine8 is a cosine transform with 8 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - half: true if the second half of the coefficients is zero.
func inverseCosine8(v []int32, stride int, low, high int32, half bool) {
	inverseCosine4(v, 2*stride, low, high, half)
	in1 := v[stride]
	in3 := v[3*stride]
	var t4a, t5a, t6a, t7a int32
	if half {
		t4a = (in1*799 + 2048) >> 12
		t5a = (in3*-2276 + 2048) >> 12
		t6a = (in3*3406 + 2048) >> 12
		t7a = (in1*4017 + 2048) >> 12
	} else {
		in5 := v[5*stride]
		in7 := v[7*stride]
		t4a = ((in1*799 - in7*(4017-4096) + 2048) >> 12) - in7
		t5a = (in5*1703 - in3*1138 + 1024) >> 11
		t6a = (in5*1138 + in3*1703 + 1024) >> 11
		t7a = ((in1*(4017-4096) + in7*799 + 2048) >> 12) + in1
	}
	t4 := clip(t4a+t5a, low, high)
	t5a = clip(t4a-t5a, low, high)
	t7 := clip(t7a+t6a, low, high)
	t6a = clip(t7a-t6a, low, high)
	t5 := ((t6a-t5a)*181 + 128) >> 8
	t6 := ((t6a+t5a)*181 + 128) >> 8
	t0 := v[0]
	t1 := v[2*stride]
	t2 := v[4*stride]
	t3 := v[6*stride]
	v[0] = clip(t0+t7, low, high)
	v[stride] = clip(t1+t6, low, high)
	v[2*stride] = clip(t2+t5, low, high)
	v[3*stride] = clip(t3+t4, low, high)
	v[4*stride] = clip(t3-t4, low, high)
	v[5*stride] = clip(t2-t5, low, high)
	v[6*stride] = clip(t1-t6, low, high)
	v[7*stride] = clip(t0-t7, low, high)
}

// inverseCosine16 is a cosine transform with 16 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - half: true if the second half of the coefficients is zero.
func inverseCosine16(v []int32, stride int, low, high int32, half bool) {
	inverseCosine8(v, 2*stride, low, high, half)
	in1 := v[stride]
	in3 := v[3*stride]
	in5 := v[5*stride]
	in7 := v[7*stride]
	var t8a, t9a, t10a, t11a, t12a, t13a, t14a, t15a int32
	if half {
		t8a = (in1*401 + 2048) >> 12
		t9a = (in7*-2598 + 2048) >> 12
		t10a = (in5*1931 + 2048) >> 12
		t11a = (in3*-1189 + 2048) >> 12
		t12a = (in3*3920 + 2048) >> 12
		t13a = (in5*3612 + 2048) >> 12
		t14a = (in7*3166 + 2048) >> 12
		t15a = (in1*4076 + 2048) >> 12
	} else {
		in9 := v[9*stride]
		in11 := v[11*stride]
		in13 := v[13*stride]
		in15 := v[15*stride]
		t8a = ((in1*401 - in15*(4076-4096) + 2048) >> 12) - in15
		t9a = (in9*1583 - in7*1299 + 1024) >> 11
		t10a = ((in5*1931 - in11*(3612-4096) + 2048) >> 12) - in11
		t11a = ((in13*(3920-4096) - in3*1189 + 2048) >> 12) + in13
		t12a = ((in13*1189 + in3*(3920-4096) + 2048) >> 12) + in3
		t13a = ((in5*(3612-4096) + in11*1931 + 2048) >> 12) + in5
		t14a = (in9*1299 + in7*1583 + 1024) >> 11
		t15a = ((in1*(4076-4096) + in15*401 + 2048) >> 12) + in1
	}
	t8 := clip(t8a+t9a, low, high)
	t9 := clip(t8a-t9a, low, high)
	t10 := clip(t11a-t10a, low, high)
	t11 := clip(t11a+t10a, low, high)
	t12 := clip(t12a+t13a, low, high)
	t13 := clip(t12a-t13a, low, high)
	t14 := clip(t15a-t14a, low, high)
	t15 := clip(t15a+t14a, low, high)
	t9a = ((t14*1567 - t9*(3784-4096) + 2048) >> 12) - t9
	t14a = ((t14*(3784-4096) + t9*1567 + 2048) >> 12) + t14
	t10a = ((-(t13*(3784-4096) + t10*1567) + 2048) >> 12) - t13
	t13a = ((t13*1567 - t10*(3784-4096) + 2048) >> 12) - t10
	t8a = clip(t8+t11, low, high)
	t9 = clip(t9a+t10a, low, high)
	t10 = clip(t9a-t10a, low, high)
	t11a = clip(t8-t11, low, high)
	t12a = clip(t15-t12, low, high)
	t13 = clip(t14a-t13a, low, high)
	t14 = clip(t14a+t13a, low, high)
	t15a = clip(t15+t12, low, high)
	t10a = ((t13-t10)*181 + 128) >> 8
	t13a = ((t13+t10)*181 + 128) >> 8
	t11 = ((t12a-t11a)*181 + 128) >> 8
	t12 = ((t12a+t11a)*181 + 128) >> 8
	t0 := v[0]
	t1 := v[2*stride]
	t2 := v[4*stride]
	t3 := v[6*stride]
	t4 := v[8*stride]
	t5 := v[10*stride]
	t6 := v[12*stride]
	t7 := v[14*stride]
	v[0] = clip(t0+t15a, low, high)
	v[stride] = clip(t1+t14, low, high)
	v[2*stride] = clip(t2+t13a, low, high)
	v[3*stride] = clip(t3+t12, low, high)
	v[4*stride] = clip(t4+t11, low, high)
	v[5*stride] = clip(t5+t10a, low, high)
	v[6*stride] = clip(t6+t9, low, high)
	v[7*stride] = clip(t7+t8a, low, high)
	v[8*stride] = clip(t7-t8a, low, high)
	v[9*stride] = clip(t6-t9, low, high)
	v[10*stride] = clip(t5-t10a, low, high)
	v[11*stride] = clip(t4-t11, low, high)
	v[12*stride] = clip(t3-t12, low, high)
	v[13*stride] = clip(t2-t13a, low, high)
	v[14*stride] = clip(t1-t14, low, high)
	v[15*stride] = clip(t0-t15a, low, high)
}

// inverseCosine32 is a cosine transform with 32 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - half: true if the second half of the coefficients is zero.
func inverseCosine32(v []int32, stride int, low, high int32, half bool) {
	inverseCosine16(v, 2*stride, low, high, half)
	in1 := v[stride]
	in3 := v[3*stride]
	in5 := v[5*stride]
	in7 := v[7*stride]
	in9 := v[9*stride]
	in11 := v[11*stride]
	in13 := v[13*stride]
	in15 := v[15*stride]
	var t16a, t17a, t18a, t19a, t20a, t21a, t22a, t23a int32
	var t24a, t25a, t26a, t27a, t28a, t29a, t30a, t31a int32
	if half {
		t16a = (in1*201 + 2048) >> 12
		t17a = (in15*-2751 + 2048) >> 12
		t18a = (in9*1751 + 2048) >> 12
		t19a = (in7*-1380 + 2048) >> 12
		t20a = (in5*995 + 2048) >> 12
		t21a = (in11*-2106 + 2048) >> 12
		t22a = (in13*2440 + 2048) >> 12
		t23a = (in3*-601 + 2048) >> 12
		t24a = (in3*4052 + 2048) >> 12
		t25a = (in13*3290 + 2048) >> 12
		t26a = (in11*3513 + 2048) >> 12
		t27a = (in5*3973 + 2048) >> 12
		t28a = (in7*3857 + 2048) >> 12
		t29a = (in9*3703 + 2048) >> 12
		t30a = (in15*3035 + 2048) >> 12
		t31a = (in1*4091 + 2048) >> 12
	} else {
		in17 := v[17*stride]
		in19 := v[19*stride]
		in21 := v[21*stride]
		in23 := v[23*stride]
		in25 := v[25*stride]
		in27 := v[27*stride]
		in29 := v[29*stride]
		in31 := v[31*stride]
		t16a = ((in1*201 - in31*(4091-4096) + 2048) >> 12) - in31
		t17a = ((in17*(3035-4096) - in15*2751 + 2048) >> 12) + in17
		t18a = ((in9*1751 - in23*(3703-4096) + 2048) >> 12) - in23
		t19a = ((in25*(3857-4096) - in7*1380 + 2048) >> 12) + in25
		t20a = ((in5*995 - in27*(3973-4096) + 2048) >> 12) - in27
		t21a = ((in21*(3513-4096) - in11*2106 + 2048) >> 12) + in21
		t22a = (in13*1220 - in19*1645 + 1024) >> 11
		t23a = ((in29*(4052-4096) - in3*601 + 2048) >> 12) + in29
		t24a = ((in29*601 + in3*(4052-4096) + 2048) >> 12) + in3
		t25a = (in13*1645 + in19*1220 + 1024) >> 11
		t26a = ((in21*2106 + in11*(3513-4096) + 2048) >> 12) + in11
		t27a = ((in5*(3973-4096) + in27*995 + 2048) >> 12) + in5
		t28a = ((in25*1380 + in7*(3857-4096) + 2048) >> 12) + in7
		t29a = ((in9*(3703-4096) + in23*1751 + 2048) >> 12) + in9
		t30a = ((in17*2751 + in15*(3035-4096) + 2048) >> 12) + in15
		t31a = ((in1*(4091-4096) + in31*201 + 2048) >> 12) + in1
	}
	t16 := clip(t16a+t17a, low, high)
	t17 := clip(t16a-t17a, low, high)
	t18 := clip(t19a-t18a, low, high)
	t19 := clip(t19a+t18a, low, high)
	t20 := clip(t20a+t21a, low, high)
	t21 := clip(t20a-t21a, low, high)
	t22 := clip(t23a-t22a, low, high)
	t23 := clip(t23a+t22a, low, high)
	t24 := clip(t24a+t25a, low, high)
	t25 := clip(t24a-t25a, low, high)
	t26 := clip(t27a-t26a, low, high)
	t27 := clip(t27a+t26a, low, high)
	t28 := clip(t28a+t29a, low, high)
	t29 := clip(t28a-t29a, low, high)
	t30 := clip(t31a-t30a, low, high)
	t31 := clip(t31a+t30a, low, high)
	t17a = ((t30*799 - t17*(4017-4096) + 2048) >> 12) - t17
	t30a = ((t30*(4017-4096) + t17*799 + 2048) >> 12) + t30
	t18a = ((-(t29*(4017-4096) + t18*799) + 2048) >> 12) - t29
	t29a = ((t29*799 - t18*(4017-4096) + 2048) >> 12) - t18
	t21a = (t26*1703 - t21*1138 + 1024) >> 11
	t26a = (t26*1138 + t21*1703 + 1024) >> 11
	t22a = (-(t25*1138 + t22*1703) + 1024) >> 11
	t25a = (t25*1703 - t22*1138 + 1024) >> 11
	t16a = clip(t16+t19, low, high)
	t17 = clip(t17a+t18a, low, high)
	t18 = clip(t17a-t18a, low, high)
	t19a = clip(t16-t19, low, high)
	t20a = clip(t23-t20, low, high)
	t21 = clip(t22a-t21a, low, high)
	t22 = clip(t22a+t21a, low, high)
	t23a = clip(t23+t20, low, high)
	t24a = clip(t24+t27, low, high)
	t25 = clip(t25a+t26a, low, high)
	t26 = clip(t25a-t26a, low, high)
	t27a = clip(t24-t27, low, high)
	t28a = clip(t31-t28, low, high)
	t29 = clip(t30a-t29a, low, high)
	t30 = clip(t30a+t29a, low, high)
	t31a = clip(t31+t28, low, high)
	t18a = ((t29*1567 - t18*(3784-4096) + 2048) >> 12) - t18
	t29a = ((t29*(3784-4096) + t18*1567 + 2048) >> 12) + t29
	t19 = ((t28a*1567 - t19a*(3784-4096) + 2048) >> 12) - t19a
	t28 = ((t28a*(3784-4096) + t19a*1567 + 2048) >> 12) + t28a
	t20 = ((-(t27a*(3784-4096) + t20a*1567) + 2048) >> 12) - t27a
	t27 = ((t27a*1567 - t20a*(3784-4096) + 2048) >> 12) - t20a
	t21a = ((-(t26*(3784-4096) + t21*1567) + 2048) >> 12) - t26
	t26a = ((t26*1567 - t21*(3784-4096) + 2048) >> 12) - t21
	t16 = clip(t16a+t23a, low, high)
	t17a = clip(t17+t22, low, high)
	t18 = clip(t18a+t21a, low, high)
	t19a = clip(t19+t20, low, high)
	t20a = clip(t19-t20, low, high)
	t21 = clip(t18a-t21a, low, high)
	t22a = clip(t17-t22, low, high)
	t23 = clip(t16a-t23a, low, high)
	t24 = clip(t31a-t24a, low, high)
	t25a = clip(t30-t25, low, high)
	t26 = clip(t29a-t26a, low, high)
	t27a = clip(t28-t27, low, high)
	t28a = clip(t28+t27, low, high)
	t29 = clip(t29a+t26a, low, high)
	t30a = clip(t30+t25, low, high)
	t31 = clip(t31a+t24a, low, high)
	t20 = ((t27a-t20a)*181 + 128) >> 8
	t27 = ((t27a+t20a)*181 + 128) >> 8
	t21a = ((t26-t21)*181 + 128) >> 8
	t26a = ((t26+t21)*181 + 128) >> 8
	t22 = ((t25a-t22a)*181 + 128) >> 8
	t25 = ((t25a+t22a)*181 + 128) >> 8
	t23a = ((t24-t23)*181 + 128) >> 8
	t24a = ((t24+t23)*181 + 128) >> 8
	t0 := v[0]
	t1 := v[2*stride]
	t2 := v[4*stride]
	t3 := v[6*stride]
	t4 := v[8*stride]
	t5 := v[10*stride]
	t6 := v[12*stride]
	t7 := v[14*stride]
	t8 := v[16*stride]
	t9 := v[18*stride]
	t10 := v[20*stride]
	t11 := v[22*stride]
	t12 := v[24*stride]
	t13 := v[26*stride]
	t14 := v[28*stride]
	t15 := v[30*stride]
	v[0] = clip(t0+t31, low, high)
	v[stride] = clip(t1+t30a, low, high)
	v[2*stride] = clip(t2+t29, low, high)
	v[3*stride] = clip(t3+t28a, low, high)
	v[4*stride] = clip(t4+t27, low, high)
	v[5*stride] = clip(t5+t26a, low, high)
	v[6*stride] = clip(t6+t25, low, high)
	v[7*stride] = clip(t7+t24a, low, high)
	v[8*stride] = clip(t8+t23a, low, high)
	v[9*stride] = clip(t9+t22, low, high)
	v[10*stride] = clip(t10+t21a, low, high)
	v[11*stride] = clip(t11+t20, low, high)
	v[12*stride] = clip(t12+t19a, low, high)
	v[13*stride] = clip(t13+t18, low, high)
	v[14*stride] = clip(t14+t17a, low, high)
	v[15*stride] = clip(t15+t16, low, high)
	v[16*stride] = clip(t15-t16, low, high)
	v[17*stride] = clip(t14-t17a, low, high)
	v[18*stride] = clip(t13-t18, low, high)
	v[19*stride] = clip(t12-t19a, low, high)
	v[20*stride] = clip(t11-t20, low, high)
	v[21*stride] = clip(t10-t21a, low, high)
	v[22*stride] = clip(t9-t22, low, high)
	v[23*stride] = clip(t8-t23a, low, high)
	v[24*stride] = clip(t7-t24a, low, high)
	v[25*stride] = clip(t6-t25, low, high)
	v[26*stride] = clip(t5-t26a, low, high)
	v[27*stride] = clip(t4-t27, low, high)
	v[28*stride] = clip(t3-t28a, low, high)
	v[29*stride] = clip(t2-t29, low, high)
	v[30*stride] = clip(t1-t30a, low, high)
	v[31*stride] = clip(t0-t31, low, high)
}

// inverseCosine64 is a cosine transform with 64 points. The last 32 coefficients are zero.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
func inverseCosine64(v []int32, stride int, low, high int32) {
	inverseCosine32(v, 2*stride, low, high, true)
	in1 := v[stride]
	in3 := v[3*stride]
	in5 := v[5*stride]
	in7 := v[7*stride]
	in9 := v[9*stride]
	in11 := v[11*stride]
	in13 := v[13*stride]
	in15 := v[15*stride]
	in17 := v[17*stride]
	in19 := v[19*stride]
	in21 := v[21*stride]
	in23 := v[23*stride]
	in25 := v[25*stride]
	in27 := v[27*stride]
	in29 := v[29*stride]
	in31 := v[31*stride]
	t32a := (in1*101 + 2048) >> 12
	t33a := (in31*-2824 + 2048) >> 12
	t34a := (in17*1660 + 2048) >> 12
	t35a := (in15*-1474 + 2048) >> 12
	t36a := (in9*897 + 2048) >> 12
	t37a := (in23*-2191 + 2048) >> 12
	t38a := (in25*2359 + 2048) >> 12
	t39a := (in7*-700 + 2048) >> 12
	t40a := (in5*501 + 2048) >> 12
	t41a := (in27*-2520 + 2048) >> 12
	t42a := (in21*2019 + 2048) >> 12
	t43a := (in11*-1092 + 2048) >> 12
	t44a := (in13*1285 + 2048) >> 12
	t45a := (in19*-1842 + 2048) >> 12
	t46a := (in29*2675 + 2048) >> 12
	t47a := (in3*-301 + 2048) >> 12
	t48a := (in3*4085 + 2048) >> 12
	t49a := (in29*3102 + 2048) >> 12
	t50a := (in19*3659 + 2048) >> 12
	t51a := (in13*3889 + 2048) >> 12
	t52a := (in11*3948 + 2048) >> 12
	t53a := (in21*3564 + 2048) >> 12
	t54a := (in27*3229 + 2048) >> 12
	t55a := (in5*4065 + 2048) >> 12
	t56a := (in7*4036 + 2048) >> 12
	t57a := (in25*3349 + 2048) >> 12
	t58a := (in23*3461 + 2048) >> 12
	t59a := (in9*3996 + 2048) >> 12
	t60a := (in15*3822 + 2048) >> 12
	t61a := (in17*3745 + 2048) >> 12
	t62a := (in31*2967 + 2048) >> 12
	t63a := (in1*4095 + 2048) >> 12
	t32 := clip(t32a+t33a, low, high)
	t33 := clip(t32a-t33a, low, high)
	t34 := clip(t35a-t34a, low, high)
	t35 := clip(t35a+t34a, low, high)
	t36 := clip(t36a+t37a, low, high)
	t37 := clip(t36a-t37a, low, high)
	t38 := clip(t39a-t38a, low, high)
	t39 := clip(t39a+t38a, low, high)
	t40 := clip(t40a+t41a, low, high)
	t41 := clip(t40a-t41a, low, high)
	t42 := clip(t43a-t42a, low, high)
	t43 := clip(t43a+t42a, low, high)
	t44 := clip(t44a+t45a, low, high)
	t45 := clip(t44a-t45a, low, high)
	t46 := clip(t47a-t46a, low, high)
	t47 := clip(t47a+t46a, low, high)
	t48 := clip(t48a+t49a, low, high)
	t49 := clip(t48a-t49a, low, high)
	t50 := clip(t51a-t50a, low, high)
	t51 := clip(t51a+t50a, low, high)
	t52 := clip(t52a+t53a, low, high)
	t53 := clip(t52a-t53a, low, high)
	t54 := clip(t55a-t54a, low, high)
	t55 := clip(t55a+t54a, low, high)
	t56 := clip(t56a+t57a, low, high)
	t57 := clip(t56a-t57a, low, high)
	t58 := clip(t59a-t58a, low, high)
	t59 := clip(t59a+t58a, low, high)
	t60 := clip(t60a+t61a, low, high)
	t61 := clip(t60a-t61a, low, high)
	t62 := clip(t63a-t62a, low, high)
	t63 := clip(t63a+t62a, low, high)
	t33a = ((t33*(4096-4076) + t62*401 + 2048) >> 12) - t33
	t34a = ((t34*-401 + t61*(4096-4076) + 2048) >> 12) - t61
	t37a = (t37*-1299 + t58*1583 + 1024) >> 11
	t38a = (t38*-1583 + t57*-1299 + 1024) >> 11
	t41a = ((t41*(4096-3612) + t54*1931 + 2048) >> 12) - t41
	t42a = ((t42*-1931 + t53*(4096-3612) + 2048) >> 12) - t53
	t45a = ((t45*-1189 + t50*(3920-4096) + 2048) >> 12) + t50
	t46a = ((t46*(4096-3920) + t49*-1189 + 2048) >> 12) - t46
	t49a = ((t46*-1189 + t49*(3920-4096) + 2048) >> 12) + t49
	t50a = ((t45*(3920-4096) + t50*1189 + 2048) >> 12) + t45
	t53a = ((t42*(4096-3612) + t53*1931 + 2048) >> 12) - t42
	t54a = ((t41*1931 + t54*(3612-4096) + 2048) >> 12) + t54
	t57a = (t38*-1299 + t57*1583 + 1024) >> 11
	t58a = (t37*1583 + t58*1299 + 1024) >> 11
	t61a = ((t34*(4096-4076) + t61*401 + 2048) >> 12) - t34
	t62a = ((t33*401 + t62*(4076-4096) + 2048) >> 12) + t62
	t32a = clip(t32+t35, low, high)
	t33 = clip(t33a+t34a, low, high)
	t34 = clip(t33a-t34a, low, high)
	t35a = clip(t32-t35, low, high)
	t36a = clip(t39-t36, low, high)
	t37 = clip(t38a-t37a, low, high)
	t38 = clip(t38a+t37a, low, high)
	t39a = clip(t39+t36, low, high)
	t40a = clip(t40+t43, low, high)
	t41 = clip(t41a+t42a, low, high)
	t42 = clip(t41a-t42a, low, high)
	t43a = clip(t40-t43, low, high)
	t44a = clip(t47-t44, low, high)
	t45 = clip(t46a-t45a, low, high)
	t46 = clip(t46a+t45a, low, high)
	t47a = clip(t47+t44, low, high)
	t48a = clip(t48+t51, low, high)
	t49 = clip(t49a+t50a, low, high)
	t50 = clip(t49a-t50a, low, high)
	t51a = clip(t48-t51, low, high)
	t52a = clip(t55-t52, low, high)
	t53 = clip(t54a-t53a, low, high)
	t54 = clip(t54a+t53a, low, high)
	t55a = clip(t55+t52, low, high)
	t56a = clip(t56+t59, low, high)
	t57 = clip(t57a+t58a, low, high)
	t58 = clip(t57a-t58a, low, high)
	t59a = clip(t56-t59, low, high)
	t60a = clip(t63-t60, low, high)
	t61 = clip(t62a-t61a, low, high)
	t62 = clip(t62a+t61a, low, high)
	t63a = clip(t63+t60, low, high)
	t34a = ((t34*(4096-4017) + t61*799 + 2048) >> 12) - t34
	t35 = ((t35a*(4096-4017) + t60a*799 + 2048) >> 12) - t35a
	t36 = ((t36a*-799 + t59a*(4096-4017) + 2048) >> 12) - t59a
	t37a = ((t37*-799 + t58*(4096-4017) + 2048) >> 12) - t58
	t42a = (t42*-1138 + t53*1703 + 1024) >> 11
	t43 = (t43a*-1138 + t52a*1703 + 1024) >> 11
	t44 = (t44a*-1703 + t51a*-1138 + 1024) >> 11
	t45a = (t45*-1703 + t50*-1138 + 1024) >> 11
	t50a = (t45*-1138 + t50*1703 + 1024) >> 11
	t51 = (t44a*-1138 + t51a*1703 + 1024) >> 11
	t52 = (t43a*1703 + t52a*1138 + 1024) >> 11
	t53a = (t42*1703 + t53*1138 + 1024) >> 11
	t58a = ((t37*(4096-4017) + t58*799 + 2048) >> 12) - t37
	t59 = ((t36a*(4096-4017) + t59a*799 + 2048) >> 12) - t36a
	t60 = ((t35a*799 + t60a*(4017-4096) + 2048) >> 12) + t60a
	t61a = ((t34*799 + t61*(4017-4096) + 2048) >> 12) + t61
	t32 = clip(t32a+t39a, low, high)
	t33a = clip(t33+t38, low, high)
	t34 = clip(t34a+t37a, low, high)
	t35a = clip(t35+t36, low, high)
	t36a = clip(t35-t36, low, high)
	t37 = clip(t34a-t37a, low, high)
	t38a = clip(t33-t38, low, high)
	t39 = clip(t32a-t39a, low, high)
	t40 = clip(t47a-t40a, low, high)
	t41a = clip(t46-t41, low, high)
	t42 = clip(t45a-t42a, low, high)
	t43a = clip(t44-t43, low, high)
	t44a = clip(t44+t43, low, high)
	t45 = clip(t45a+t42a, low, high)
	t46a = clip(t46+t41, low, high)
	t47 = clip(t47a+t40a, low, high)
	t48 = clip(t48a+t55a, low, high)
	t49a = clip(t49+t54, low, high)
	t50 = clip(t50a+t53a, low, high)
	t51a = clip(t51+t52, low, high)
	t52a = clip(t51-t52, low, high)
	t53 = clip(t50a-t53a, low, high)
	t54a = clip(t49-t54, low, high)
	t55 = clip(t48a-t55a, low, high)
	t56 = clip(t63a-t56a, low, high)
	t57a = clip(t62-t57, low, high)
	t58 = clip(t61a-t58a, low, high)
	t59a = clip(t60-t59, low, high)
	t60a = clip(t60+t59, low, high)
	t61 = clip(t61a+t58a, low, high)
	t62a = clip(t62+t57, low, high)
	t63 = clip(t63a+t56a, low, high)
	t36 = ((t36a*(4096-3784) + t59a*1567 + 2048) >> 12) - t36a
	t37a = ((t37*(4096-3784) + t58*1567 + 2048) >> 12) - t37
	t38 = ((t38a*(4096-3784) + t57a*1567 + 2048) >> 12) - t38a
	t39a = ((t39*(4096-3784) + t56*1567 + 2048) >> 12) - t39
	t40a = ((t40*-1567 + t55*(4096-3784) + 2048) >> 12) - t55
	t41 = ((t41a*-1567 + t54a*(4096-3784) + 2048) >> 12) - t54a
	t42a = ((t42*-1567 + t53*(4096-3784) + 2048) >> 12) - t53
	t43 = ((t43a*-1567 + t52a*(4096-3784) + 2048) >> 12) - t52a
	t52 = ((t43a*(4096-3784) + t52a*1567 + 2048) >> 12) - t43a
	t53a = ((t42*(4096-3784) + t53*1567 + 2048) >> 12) - t42
	t54 = ((t41a*(4096-3784) + t54a*1567 + 2048) >> 12) - t41a
	t55a = ((t40*(4096-3784) + t55*1567 + 2048) >> 12) - t40
	t56a = ((t39*1567 + t56*(3784-4096) + 2048) >> 12) + t56
	t57 = ((t38a*1567 + t57a*(3784-4096) + 2048) >> 12) + t57a
	t58a = ((t37*1567 + t58*(3784-4096) + 2048) >> 12) + t58
	t59 = ((t36a*1567 + t59a*(3784-4096) + 2048) >> 12) + t59a
	t32a = clip(t32+t47, low, high)
	t33 = clip(t33a+t46a, low, high)
	t34a = clip(t34+t45, low, high)
	t35 = clip(t35a+t44a, low, high)
	t36a = clip(t36+t43, low, high)
	t37 = clip(t37a+t42a, low, high)
	t38a = clip(t38+t41, low, high)
	t39 = clip(t39a+t40a, low, high)
	t40 = clip(t39a-t40a, low, high)
	t41a = clip(t38-t41, low, high)
	t42 = clip(t37a-t42a, low, high)
	t43a = clip(t36-t43, low, high)
	t44 = clip(t35a-t44a, low, high)
	t45a = clip(t34-t45, low, high)
	t46 = clip(t33a-t46a, low, high)
	t47a = clip(t32-t47, low, high)
	t48a = clip(t63-t48, low, high)
	t49 = clip(t62a-t49a, low, high)
	t50a = clip(t61-t50, low, high)
	t51 = clip(t60a-t51a, low, high)
	t52a = clip(t59-t52, low, high)
	t53 = clip(t58a-t53a, low, high)
	t54a = clip(t57-t54, low, high)
	t55 = clip(t56a-t55a, low, high)
	t56 = clip(t56a+t55a, low, high)
	t57a = clip(t57+t54, low, high)
	t58 = clip(t58a+t53a, low, high)
	t59a = clip(t59+t52, low, high)
	t60 = clip(t60a+t51a, low, high)
	t61a = clip(t61+t50, low, high)
	t62 = clip(t62a+t49a, low, high)
	t63a = clip(t63+t48, low, high)
	t40a = ((t55-t40)*181 + 128) >> 8
	t41 = ((t54a-t41a)*181 + 128) >> 8
	t42a = ((t53-t42)*181 + 128) >> 8
	t43 = ((t52a-t43a)*181 + 128) >> 8
	t44a = ((t51-t44)*181 + 128) >> 8
	t45 = ((t50a-t45a)*181 + 128) >> 8
	t46a = ((t49-t46)*181 + 128) >> 8
	t47 = ((t48a-t47a)*181 + 128) >> 8
	t48 = ((t47a+t48a)*181 + 128) >> 8
	t49a = ((t46+t49)*181 + 128) >> 8
	t50 = ((t45a+t50a)*181 + 128) >> 8
	t51a = ((t44+t51)*181 + 128) >> 8
	t52 = ((t43a+t52a)*181 + 128) >> 8
	t53a = ((t42+t53)*181 + 128) >> 8
	t54 = ((t41a+t54a)*181 + 128) >> 8
	t55a = ((t40+t55)*181 + 128) >> 8
	t0 := v[0]
	t1 := v[2*stride]
	t2 := v[4*stride]
	t3 := v[6*stride]
	t4 := v[8*stride]
	t5 := v[10*stride]
	t6 := v[12*stride]
	t7 := v[14*stride]
	t8 := v[16*stride]
	t9 := v[18*stride]
	t10 := v[20*stride]
	t11 := v[22*stride]
	t12 := v[24*stride]
	t13 := v[26*stride]
	t14 := v[28*stride]
	t15 := v[30*stride]
	t16 := v[32*stride]
	t17 := v[34*stride]
	t18 := v[36*stride]
	t19 := v[38*stride]
	t20 := v[40*stride]
	t21 := v[42*stride]
	t22 := v[44*stride]
	t23 := v[46*stride]
	t24 := v[48*stride]
	t25 := v[50*stride]
	t26 := v[52*stride]
	t27 := v[54*stride]
	t28 := v[56*stride]
	t29 := v[58*stride]
	t30 := v[60*stride]
	t31 := v[62*stride]
	v[0] = clip(t0+t63a, low, high)
	v[stride] = clip(t1+t62, low, high)
	v[2*stride] = clip(t2+t61a, low, high)
	v[3*stride] = clip(t3+t60, low, high)
	v[4*stride] = clip(t4+t59a, low, high)
	v[5*stride] = clip(t5+t58, low, high)
	v[6*stride] = clip(t6+t57a, low, high)
	v[7*stride] = clip(t7+t56, low, high)
	v[8*stride] = clip(t8+t55a, low, high)
	v[9*stride] = clip(t9+t54, low, high)
	v[10*stride] = clip(t10+t53a, low, high)
	v[11*stride] = clip(t11+t52, low, high)
	v[12*stride] = clip(t12+t51a, low, high)
	v[13*stride] = clip(t13+t50, low, high)
	v[14*stride] = clip(t14+t49a, low, high)
	v[15*stride] = clip(t15+t48, low, high)
	v[16*stride] = clip(t16+t47, low, high)
	v[17*stride] = clip(t17+t46a, low, high)
	v[18*stride] = clip(t18+t45, low, high)
	v[19*stride] = clip(t19+t44a, low, high)
	v[20*stride] = clip(t20+t43, low, high)
	v[21*stride] = clip(t21+t42a, low, high)
	v[22*stride] = clip(t22+t41, low, high)
	v[23*stride] = clip(t23+t40a, low, high)
	v[24*stride] = clip(t24+t39, low, high)
	v[25*stride] = clip(t25+t38a, low, high)
	v[26*stride] = clip(t26+t37, low, high)
	v[27*stride] = clip(t27+t36a, low, high)
	v[28*stride] = clip(t28+t35, low, high)
	v[29*stride] = clip(t29+t34a, low, high)
	v[30*stride] = clip(t30+t33, low, high)
	v[31*stride] = clip(t31+t32a, low, high)
	v[32*stride] = clip(t31-t32a, low, high)
	v[33*stride] = clip(t30-t33, low, high)
	v[34*stride] = clip(t29-t34a, low, high)
	v[35*stride] = clip(t28-t35, low, high)
	v[36*stride] = clip(t27-t36a, low, high)
	v[37*stride] = clip(t26-t37, low, high)
	v[38*stride] = clip(t25-t38a, low, high)
	v[39*stride] = clip(t24-t39, low, high)
	v[40*stride] = clip(t23-t40a, low, high)
	v[41*stride] = clip(t22-t41, low, high)
	v[42*stride] = clip(t21-t42a, low, high)
	v[43*stride] = clip(t20-t43, low, high)
	v[44*stride] = clip(t19-t44a, low, high)
	v[45*stride] = clip(t18-t45, low, high)
	v[46*stride] = clip(t17-t46a, low, high)
	v[47*stride] = clip(t16-t47, low, high)
	v[48*stride] = clip(t15-t48, low, high)
	v[49*stride] = clip(t14-t49a, low, high)
	v[50*stride] = clip(t13-t50, low, high)
	v[51*stride] = clip(t12-t51a, low, high)
	v[52*stride] = clip(t11-t52, low, high)
	v[53*stride] = clip(t10-t53a, low, high)
	v[54*stride] = clip(t9-t54, low, high)
	v[55*stride] = clip(t8-t55a, low, high)
	v[56*stride] = clip(t7-t56, low, high)
	v[57*stride] = clip(t6-t57a, low, high)
	v[58*stride] = clip(t5-t58, low, high)
	v[59*stride] = clip(t4-t59a, low, high)
	v[60*stride] = clip(t3-t60, low, high)
	v[61*stride] = clip(t2-t61a, low, high)
	v[62*stride] = clip(t1-t62, low, high)
	v[63*stride] = clip(t0-t63a, low, high)
}

// inverseSine4 is an asymmetric sine transform with 4 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - first, step: the position of the first result, and the distance between two results.
func inverseSine4(v []int32, stride int, _, _ int32, first, step int) {
	in0 := v[0]
	in1 := v[stride]
	in2 := v[2*stride]
	in3 := v[3*stride]
	v[first] = ((1321*in0 + (3803-4096)*in2 + (2482-4096)*in3 + (3344-4096)*in1 + 2048) >> 12) + in2 + in3 + in1
	v[first+step] = (((2482-4096)*in0 - 1321*in2 - (3803-4096)*in3 + (3344-4096)*in1 + 2048) >> 12) + in0 - in3 + in1
	v[first+2*step] = (209*(in0-in2+in3) + 128) >> 8
	v[first+3*step] = (((3803-4096)*in0 + (2482-4096)*in2 - 1321*in3 - (3344-4096)*in1 + 2048) >> 12) + in0 + in2 - in1
}

// inverseSine8 is an asymmetric sine transform with 8 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - first, step: the position of the first result, and the distance between two results.
func inverseSine8(v []int32, stride int, low, high int32, first, step int) {
	in0 := v[0]
	in1 := v[stride]
	in2 := v[2*stride]
	in3 := v[3*stride]
	in4 := v[4*stride]
	in5 := v[5*stride]
	in6 := v[6*stride]
	in7 := v[7*stride]
	t0a := (((4076-4096)*in7 + 401*in0 + 2048) >> 12) + in7
	t1a := ((401*in7 - (4076-4096)*in0 + 2048) >> 12) - in0
	t2a := (((3612-4096)*in5 + 1931*in2 + 2048) >> 12) + in5
	t3a := ((1931*in5 - (3612-4096)*in2 + 2048) >> 12) - in2
	t4a := (1299*in3 + 1583*in4 + 1024) >> 11
	t5a := (1583*in3 - 1299*in4 + 1024) >> 11
	t6a := ((1189*in1 + (3920-4096)*in6 + 2048) >> 12) + in6
	t7a := (((3920-4096)*in1 - 1189*in6 + 2048) >> 12) + in1
	t0 := clip(t0a+t4a, low, high)
	t1 := clip(t1a+t5a, low, high)
	t2 := clip(t2a+t6a, low, high)
	t3 := clip(t3a+t7a, low, high)
	t4 := clip(t0a-t4a, low, high)
	t5 := clip(t1a-t5a, low, high)
	t6 := clip(t2a-t6a, low, high)
	t7 := clip(t3a-t7a, low, high)
	t4a = (((3784-4096)*t4 + 1567*t5 + 2048) >> 12) + t4
	t5a = ((1567*t4 - (3784-4096)*t5 + 2048) >> 12) - t5
	t6a = (((3784-4096)*t7 - 1567*t6 + 2048) >> 12) + t7
	t7a = ((1567*t7 + (3784-4096)*t6 + 2048) >> 12) + t6
	v[first] = clip(t0+t2, low, high)
	v[first+7*step] = -clip(t1+t3, low, high)
	t2 = clip(t0-t2, low, high)
	t3 = clip(t1-t3, low, high)
	v[first+step] = -clip(t4a+t6a, low, high)
	v[first+6*step] = clip(t5a+t7a, low, high)
	t6 = clip(t4a-t6a, low, high)
	t7 = clip(t5a-t7a, low, high)
	v[first+3*step] = -(((t2+t3)*181 + 128) >> 8)
	v[first+4*step] = ((t2-t3)*181 + 128) >> 8
	v[first+2*step] = ((t6+t7)*181 + 128) >> 8
	v[first+5*step] = -(((t6-t7)*181 + 128) >> 8)
}

// inverseSine16 is an asymmetric sine transform with 16 points.
//
// Parameters:
//   - v: the values. The function replaces them.
//   - stride: the distance between two values.
//   - low, high: the limits of the intermediate values.
//   - first, step: the position of the first result, and the distance between two results.
func inverseSine16(v []int32, stride int, low, high int32, first, step int) {
	in0 := v[0]
	in1 := v[stride]
	in2 := v[2*stride]
	in3 := v[3*stride]
	in4 := v[4*stride]
	in5 := v[5*stride]
	in6 := v[6*stride]
	in7 := v[7*stride]
	in8 := v[8*stride]
	in9 := v[9*stride]
	in10 := v[10*stride]
	in11 := v[11*stride]
	in12 := v[12*stride]
	in13 := v[13*stride]
	in14 := v[14*stride]
	in15 := v[15*stride]
	t0 := ((in15*(4091-4096) + in0*201 + 2048) >> 12) + in15
	t1 := ((in15*201 - in0*(4091-4096) + 2048) >> 12) - in0
	t2 := ((in13*(3973-4096) + in2*995 + 2048) >> 12) + in13
	t3 := ((in13*995 - in2*(3973-4096) + 2048) >> 12) - in2
	t4 := ((in11*(3703-4096) + in4*1751 + 2048) >> 12) + in11
	t5 := ((in11*1751 - in4*(3703-4096) + 2048) >> 12) - in4
	t6 := (in9*1645 + in6*1220 + 1024) >> 11
	t7 := (in9*1220 - in6*1645 + 1024) >> 11
	t8 := ((in7*2751 + in8*(3035-4096) + 2048) >> 12) + in8
	t9 := ((in7*(3035-4096) - in8*2751 + 2048) >> 12) + in7
	t10 := ((in5*2106 + in10*(3513-4096) + 2048) >> 12) + in10
	t11 := ((in5*(3513-4096) - in10*2106 + 2048) >> 12) + in5
	t12 := ((in3*1380 + in12*(3857-4096) + 2048) >> 12) + in12
	t13 := ((in3*(3857-4096) - in12*1380 + 2048) >> 12) + in3
	t14 := ((in1*601 + in14*(4052-4096) + 2048) >> 12) + in14
	t15 := ((in1*(4052-4096) - in14*601 + 2048) >> 12) + in1
	t0a := clip(t0+t8, low, high)
	t1a := clip(t1+t9, low, high)
	t2a := clip(t2+t10, low, high)
	t3a := clip(t3+t11, low, high)
	t4a := clip(t4+t12, low, high)
	t5a := clip(t5+t13, low, high)
	t6a := clip(t6+t14, low, high)
	t7a := clip(t7+t15, low, high)
	t8a := clip(t0-t8, low, high)
	t9a := clip(t1-t9, low, high)
	t10a := clip(t2-t10, low, high)
	t11a := clip(t3-t11, low, high)
	t12a := clip(t4-t12, low, high)
	t13a := clip(t5-t13, low, high)
	t14a := clip(t6-t14, low, high)
	t15a := clip(t7-t15, low, high)
	t8 = ((t8a*(4017-4096) + t9a*799 + 2048) >> 12) + t8a
	t9 = ((t8a*799 - t9a*(4017-4096) + 2048) >> 12) - t9a
	t10 = ((t10a*2276 + t11a*(3406-4096) + 2048) >> 12) + t11a
	t11 = ((t10a*(3406-4096) - t11a*2276 + 2048) >> 12) + t10a
	t12 = ((t13a*(4017-4096) - t12a*799 + 2048) >> 12) + t13a
	t13 = ((t13a*799 + t12a*(4017-4096) + 2048) >> 12) + t12a
	t14 = ((t15a*2276 - t14a*(3406-4096) + 2048) >> 12) - t14a
	t15 = ((t15a*(3406-4096) + t14a*2276 + 2048) >> 12) + t15a
	t0 = clip(t0a+t4a, low, high)
	t1 = clip(t1a+t5a, low, high)
	t2 = clip(t2a+t6a, low, high)
	t3 = clip(t3a+t7a, low, high)
	t4 = clip(t0a-t4a, low, high)
	t5 = clip(t1a-t5a, low, high)
	t6 = clip(t2a-t6a, low, high)
	t7 = clip(t3a-t7a, low, high)
	t8a = clip(t8+t12, low, high)
	t9a = clip(t9+t13, low, high)
	t10a = clip(t10+t14, low, high)
	t11a = clip(t11+t15, low, high)
	t12a = clip(t8-t12, low, high)
	t13a = clip(t9-t13, low, high)
	t14a = clip(t10-t14, low, high)
	t15a = clip(t11-t15, low, high)
	t4a = ((t4*(3784-4096) + t5*1567 + 2048) >> 12) + t4
	t5a = ((t4*1567 - t5*(3784-4096) + 2048) >> 12) - t5
	t6a = ((t7*(3784-4096) - t6*1567 + 2048) >> 12) + t7
	t7a = ((t7*1567 + t6*(3784-4096) + 2048) >> 12) + t6
	t12 = ((t12a*(3784-4096) + t13a*1567 + 2048) >> 12) + t12a
	t13 = ((t12a*1567 - t13a*(3784-4096) + 2048) >> 12) - t13a
	t14 = ((t15a*(3784-4096) - t14a*1567 + 2048) >> 12) + t15a
	t15 = ((t15a*1567 + t14a*(3784-4096) + 2048) >> 12) + t14a
	v[first] = clip(t0+t2, low, high)
	v[first+15*step] = -clip(t1+t3, low, high)
	t2a = clip(t0-t2, low, high)
	t3a = clip(t1-t3, low, high)
	v[first+3*step] = -clip(t4a+t6a, low, high)
	v[first+12*step] = clip(t5a+t7a, low, high)
	t6 = clip(t4a-t6a, low, high)
	t7 = clip(t5a-t7a, low, high)
	v[first+step] = -clip(t8a+t10a, low, high)
	v[first+14*step] = clip(t9a+t11a, low, high)
	t10 = clip(t8a-t10a, low, high)
	t11 = clip(t9a-t11a, low, high)
	v[first+2*step] = clip(t12+t14, low, high)
	v[first+13*step] = -clip(t13+t15, low, high)
	t14a = clip(t12-t14, low, high)
	t15a = clip(t13-t15, low, high)
	v[first+7*step] = -(((t2a+t3a)*181 + 128) >> 8)
	v[first+8*step] = ((t2a-t3a)*181 + 128) >> 8
	v[first+4*step] = ((t6+t7)*181 + 128) >> 8
	v[first+11*step] = -(((t6-t7)*181 + 128) >> 8)
	v[first+6*step] = ((t10+t11)*181 + 128) >> 8
	v[first+9*step] = -(((t10-t11)*181 + 128) >> 8)
	v[first+5*step] = -(((t14a+t15a)*181 + 128) >> 8)
	v[first+10*step] = ((t14a-t15a)*181 + 128) >> 8
}
