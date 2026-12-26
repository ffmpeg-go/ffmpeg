// VP9: vector code for the transforms
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9dsp_template.c in FFmpeg 9.1.

//go:build goexperiment.simd

package vp9

import (
	"encoding/binary"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// addTransformAVX2 is [addTransform] with vectors.
//
// Parameters: refer to [transformer].
func addTransformAVX2(dst area[uint8], in []int32, size, kind int, e extent, _ int32) {
	pixels.PrepareSmallVectors()
	// The buffers for the small transforms are small, because the program must clear them before each call.
	if size <= transform8 {
		var middle [8]archsimd.Int32x8
		transformBlockAVX2(dst, in, middle[:], size, kind, e)
	} else {
		var middle [32 * 32 / 8]archsimd.Int32x8
		transformBlockAVX2(dst, in, middle[:], size, kind, e)
	}
	archsimd.ClearAVXUpperBits()
}

// transformLineAVX2 is [transformLine] with vectors. It transforms 8 lines at the same time.
//
// Parameters: refer to transformLine.
func transformLineAVX2(size int, isSine bool, in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	switch {
	case size == transform4 && isSine:
		sineOf4AVX2(in, step, out)
	case size == transform4:
		cosineOf4AVX2(in, step, out)
	case size == transform8 && isSine:
		sineOf8AVX2(in, step, out)
	case size == transform8:
		cosineOf8AVX2(in, step, out)
	case size == transform16 && isSine:
		sineOf16AVX2(in, step, out)
	case size == transform16:
		cosineOf16AVX2(in, step, out)
	default:
		cosineOf32AVX2(in, step, out)
	}
}

// transformBlockAVX2 adds a block of coefficients to samples.
//
// Parameters:
//   - dst, in, size, kind, e: refer to [transformer].
//   - middle: a buffer for the result of the first direction.
func transformBlockAVX2(dst area[uint8], in []int32, middle []archsimd.Int32x8, size, kind int, e extent) {
	length := 4 << uint(size)
	groups := max(length/8, 1) // The number of vectors in a row.
	columns, rows := (int(e.columns)+7)&^7, int(e.rows)
	var line, out [32]archsimd.Int32x8
	for x := 0; x < columns; x += 8 {
		for y := range rows {
			if length == 4 {
				line[y] = archsimd.Int32x8{}.SetLo(archsimd.LoadInt32x4(in[4*y:]))
			} else {
				line[y] = archsimd.LoadInt32x8(in[y*length+x:])
			}
		}
		transformLineAVX2(size, kind&cosineSine != 0, line[:], 1, &out)
		// The vectors have the columns of the result. The second direction needs the rows.
		for i := range groups {
			swapDirections((*[8]archsimd.Int32x8)(out[8*i:]))
			for y := range min(length, 8) {
				middle[(x+y)*groups+i] = narrowAVX2(out[8*i+y])
			}
		}
	}
	clear(in[:rows*length])

	half, shift := archsimd.BroadcastInt32x8(1<<uint(min(3+size, 5))), archsimd.BroadcastUint32x8(uint32(min(4+size, 6)))
	for i := range groups {
		transformLineAVX2(size, kind&sineCosine != 0, middle[i:], groups, &out)
		for y, v := range out[:length] {
			v = narrowAVX2(v).Add(half).ShiftRight(shift)
			row := dst.pix[y*dst.stride+8*i:]
			if length == 4 {
				before := archsimd.Uint32x4{}.SetElem(0, binary.LittleEndian.Uint32(row)).AsUint8x16()
				binary.LittleEndian.PutUint32(row, addToBytes(before, v).AsUint32x4().GetElem(0))
			} else {
				before := archsimd.Uint64x2{}.SetElem(0, binary.LittleEndian.Uint64(row)).AsUint8x16()
				binary.LittleEndian.PutUint64(row, addToBytes(before, v).AsUint64x2().GetElem(0))
			}
		}
	}
}

// firstBytes has the positions of the lower bytes of 32-bit values in each half of a vector.
var firstBytes = [32]int8{
	0, 4, 8, 12, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, 0, 4, 8, 12, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
}

// addToBytes adds values to the first 8 samples of a vector.
//
// Parameters:
//   - samples: the samples.
//   - v: the values.
func addToBytes(samples archsimd.Uint8x16, v archsimd.Int32x8) archsimd.Uint8x16 {
	v = v.Add(samples.ExtendLo8ToUint32().BitsToInt32())
	v = v.Max(archsimd.Int32x8{}).Min(archsimd.BroadcastInt32x8(255))
	bytes := v.AsUint8x32().PermuteOrZeroGrouped(archsimd.LoadInt8x32Array(&firstBytes))
	return bytes.GetLo().AsUint32x4().InterleaveLo(bytes.GetHi().AsUint32x4()).AsUint8x16()
}

// swapDirections changes the rows of 8x8 values to columns.
//
// Parameters:
//   - v: the rows.
func swapDirections(v *[8]archsimd.Int32x8) {
	a0, a1 := v[0].InterleaveLoGrouped(v[1]).AsInt64x4(), v[0].InterleaveHiGrouped(v[1]).AsInt64x4()
	a2, a3 := v[2].InterleaveLoGrouped(v[3]).AsInt64x4(), v[2].InterleaveHiGrouped(v[3]).AsInt64x4()
	a4, a5 := v[4].InterleaveLoGrouped(v[5]).AsInt64x4(), v[4].InterleaveHiGrouped(v[5]).AsInt64x4()
	a6, a7 := v[6].InterleaveLoGrouped(v[7]).AsInt64x4(), v[6].InterleaveHiGrouped(v[7]).AsInt64x4()
	b0, b1 := a0.InterleaveLoGrouped(a2).AsInt32x8(), a0.InterleaveHiGrouped(a2).AsInt32x8()
	b2, b3 := a1.InterleaveLoGrouped(a3).AsInt32x8(), a1.InterleaveHiGrouped(a3).AsInt32x8()
	b4, b5 := a4.InterleaveLoGrouped(a6).AsInt32x8(), a4.InterleaveHiGrouped(a6).AsInt32x8()
	b6, b7 := a5.InterleaveLoGrouped(a7).AsInt32x8(), a5.InterleaveHiGrouped(a7).AsInt32x8()
	v[0], v[4] = b0.ConcatPermute128Scalars(0, 2, b4), b0.ConcatPermute128Scalars(1, 3, b4)
	v[1], v[5] = b1.ConcatPermute128Scalars(0, 2, b5), b1.ConcatPermute128Scalars(1, 3, b5)
	v[2], v[6] = b2.ConcatPermute128Scalars(0, 2, b6), b2.ConcatPermute128Scalars(1, 3, b6)
	v[3], v[7] = b3.ConcatPermute128Scalars(0, 2, b7), b3.ConcatPermute128Scalars(1, 3, b7)
}

// narrowAVX2 is [narrow] with vectors.
//
// Parameters:
//   - v: the values.
func narrowAVX2(v archsimd.Int32x8) archsimd.Int32x8 { return v.ShiftAllLeft(16).ShiftAllRight(16) }

// scale multiplies all values by the same factor.
//
// Parameters:
//   - v: the values.
//   - factor: the factor.
func scale(v archsimd.Int32x8, factor int32) archsimd.Int32x8 {
	return v.Mul(archsimd.BroadcastInt32x8(factor))
}

// roundAVX2 is [round] with vectors.
//
// Parameters:
//   - v: the sums.
func roundAVX2(v archsimd.Int32x8) archsimd.Int32x8 {
	return v.Add(archsimd.BroadcastInt32x8(1 << 13)).ShiftAllRight(14)
}

// rotateAVX2 is [rotate] with vectors.
//
// Parameters: refer to rotate.
func rotateAVX2(a, b archsimd.Int32x8, cosine, sine int32) (x, y archsimd.Int32x8) {
	c, s := archsimd.BroadcastInt32x8(cosine), archsimd.BroadcastInt32x8(sine)
	return roundAVX2(a.Mul(c).Sub(b.Mul(s))), roundAVX2(a.Mul(s).Add(b.Mul(c)))
}

// turnAVX2 is [turn] with vectors.
//
// Parameters: refer to turn.
func turnAVX2(a, b archsimd.Int32x8, cosine, sine int32) (x, y archsimd.Int32x8) {
	c, s := archsimd.BroadcastInt32x8(cosine), archsimd.BroadcastInt32x8(sine)
	return a.Mul(c).Add(b.Mul(s)), a.Mul(s).Sub(b.Mul(c))
}

// joinAVX2 is [join] with vectors.
//
// Parameters: refer to join.
func joinAVX2(a, b archsimd.Int32x8) (sum, difference archsimd.Int32x8) {
	return roundAVX2(a.Add(b)), roundAVX2(a.Sub(b))
}

// cosineOf4AVX2 is [cosineOf4] with vectors.
//
// Parameters:
//   - in: the input.
//   - step: the distance between two values of the input.
//   - out: the output.
func cosineOf4AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	in = in[:3*step+1]
	a, b := roundAVX2(scale(in[0].Add(in[2*step]), cosine16)), roundAVX2(scale(in[0].Sub(in[2*step]), cosine16))
	c, d := rotateAVX2(in[step], in[3*step], cosine24, cosine8)
	out[0], out[1], out[2], out[3] = a.Add(d), b.Add(c), b.Sub(c), a.Sub(d)
}

// butterflyAVX2 is [butterfly] with vectors.
//
// Parameters:
//   - out: the first half has the results for the even inputs. After the call, it has all results.
//   - odd: the results for the odd inputs.
func butterflyAVX2(out *[32]archsimd.Int32x8, odd []archsimd.Int32x8) {
	last := 2*len(odd) - 1
	for i, v := range odd {
		out[last-i], out[i] = out[i].Sub(v), out[i].Add(v)
	}
}

// cosineOf8AVX2 is [cosineOf8] with vectors.
//
// Parameters: refer to [cosineOf4].
func cosineOf8AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	cosineOf4AVX2(in, 2*step, out)
	in = in[:7*step+1]
	a, d := rotateAVX2(in[step], in[7*step], cosine28, cosine4)
	b, c := rotateAVX2(in[5*step], in[3*step], cosine12, cosine20)
	e, f := rotateAVX2(d.Sub(c), a.Sub(b), cosine16, cosine16)
	butterflyAVX2(out, []archsimd.Int32x8{d.Add(c), f, e, a.Add(b)})
}

// cosineOf16AVX2 is [cosineOf16] with vectors.
//
// Parameters: refer to [cosineOf4].
func cosineOf16AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	cosineOf8AVX2(in, 2*step, out)
	in = in[:15*step+1]
	a8, a15 := rotateAVX2(in[step], in[15*step], cosine30, cosine2)
	a9, a14 := rotateAVX2(in[9*step], in[7*step], cosine14, cosine18)
	a10, a13 := rotateAVX2(in[5*step], in[11*step], cosine22, cosine10)
	a11, a12 := rotateAVX2(in[13*step], in[3*step], cosine6, cosine26)

	b8, b9, b10, b11 := a8.Add(a9), a8.Sub(a9), a11.Sub(a10), a11.Add(a10)
	b12, b13, b14, b15 := a12.Add(a13), a12.Sub(a13), a15.Sub(a14), a15.Add(a14)
	b9, b14 = rotateAVX2(b14, b9, cosine24, cosine8)
	b10, b13 = rotateAVX2(b10.Neg(), b13, cosine24, cosine8)

	a8, a11, a9, a10 = b8.Add(b11), b8.Sub(b11), b9.Add(b10), b9.Sub(b10)
	a15, a12, a14, a13 = b15.Add(b12), b15.Sub(b12), b14.Add(b13), b14.Sub(b13)
	a10, a13 = rotateAVX2(a13, a10, cosine16, cosine16)
	a11, a12 = rotateAVX2(a12, a11, cosine16, cosine16)
	butterflyAVX2(out, []archsimd.Int32x8{a15, a14, a13, a12, a11, a10, a9, a8})
}

// cosineOf32AVX2 is [cosineOf32] with vectors.
//
// Parameters: refer to [cosineOf4].
func cosineOf32AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	cosineOf16AVX2(in, 2*step, out)
	in = in[:31*step+1]
	a16, a31 := rotateAVX2(in[step], in[31*step], cosine31, cosine1)
	a17, a30 := rotateAVX2(in[17*step], in[15*step], cosine15, cosine17)
	a18, a29 := rotateAVX2(in[9*step], in[23*step], cosine23, cosine9)
	a19, a28 := rotateAVX2(in[25*step], in[7*step], cosine7, cosine25)
	a20, a27 := rotateAVX2(in[5*step], in[27*step], cosine27, cosine5)
	a21, a26 := rotateAVX2(in[21*step], in[11*step], cosine11, cosine21)
	a22, a25 := rotateAVX2(in[13*step], in[19*step], cosine19, cosine13)
	a23, a24 := rotateAVX2(in[29*step], in[3*step], cosine3, cosine29)

	b16, b17, b18, b19 := a16.Add(a17), a16.Sub(a17), a19.Sub(a18), a19.Add(a18)
	b20, b21, b22, b23 := a20.Add(a21), a20.Sub(a21), a23.Sub(a22), a23.Add(a22)
	b24, b25, b26, b27 := a24.Add(a25), a24.Sub(a25), a27.Sub(a26), a27.Add(a26)
	b28, b29, b30, b31 := a28.Add(a29), a28.Sub(a29), a31.Sub(a30), a31.Add(a30)
	b17, b30 = rotateAVX2(b30, b17, cosine28, cosine4)
	b18, b29 = rotateAVX2(b18.Neg(), b29, cosine28, cosine4)
	b21, b26 = rotateAVX2(b26, b21, cosine12, cosine20)
	b22, b25 = rotateAVX2(b22.Neg(), b25, cosine12, cosine20)

	a16, a17, a18, a19 = b16.Add(b19), b17.Add(b18), b17.Sub(b18), b16.Sub(b19)
	a20, a21, a22, a23 = b23.Sub(b20), b22.Sub(b21), b22.Add(b21), b23.Add(b20)
	a24, a25, a26, a27 = b24.Add(b27), b25.Add(b26), b25.Sub(b26), b24.Sub(b27)
	a28, a29, a30, a31 = b31.Sub(b28), b30.Sub(b29), b30.Add(b29), b31.Add(b28)
	a18, a29 = rotateAVX2(a29, a18, cosine24, cosine8)
	a19, a28 = rotateAVX2(a28, a19, cosine24, cosine8)
	a20, a27 = rotateAVX2(a20.Neg(), a27, cosine24, cosine8)
	a21, a26 = rotateAVX2(a21.Neg(), a26, cosine24, cosine8)

	b16, b17, b18, b19 = a16.Add(a23), a17.Add(a22), a18.Add(a21), a19.Add(a20)
	b20, b21, b22, b23 = a19.Sub(a20), a18.Sub(a21), a17.Sub(a22), a16.Sub(a23)
	b24, b25, b26, b27 = a31.Sub(a24), a30.Sub(a25), a29.Sub(a26), a28.Sub(a27)
	b28, b29, b30, b31 = a28.Add(a27), a29.Add(a26), a30.Add(a25), a31.Add(a24)
	b20, b27 = rotateAVX2(b27, b20, cosine16, cosine16)
	b21, b26 = rotateAVX2(b26, b21, cosine16, cosine16)
	b22, b25 = rotateAVX2(b25, b22, cosine16, cosine16)
	b23, b24 = rotateAVX2(b24, b23, cosine16, cosine16)
	butterflyAVX2(out, []archsimd.Int32x8{b31, b30, b29, b28, b27, b26, b25, b24, b23, b22, b21, b20, b19, b18, b17, b16})
}

// sineOf4AVX2 is [sineOf4] with vectors.
//
// Parameters: refer to [cosineOf4].
func sineOf4AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	in = in[:3*step+1]
	i0, i1, i2, i3 := in[0], in[step], in[2*step], in[3*step]
	a := scale(i0, 5283).Add(scale(i2, 15212)).Add(scale(i3, 9929))
	b := scale(i0, 9929).Sub(scale(i2, 5283)).Sub(scale(i3, 15212))
	c, d := scale(i0.Sub(i2).Add(i3), 13377), scale(i1, 13377)
	out[0], out[1], out[2], out[3] = roundAVX2(a.Add(d)), roundAVX2(b.Add(d)), roundAVX2(c), roundAVX2(a.Add(b).Sub(d))
}

// sineOf8AVX2 is [sineOf8] with vectors.
//
// Parameters: refer to [cosineOf4].
func sineOf8AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	in = in[:7*step+1]
	a0, a1 := turnAVX2(in[7*step], in[0], cosine2, cosine30)
	a2, a3 := turnAVX2(in[5*step], in[2*step], cosine10, cosine22)
	a4, a5 := turnAVX2(in[3*step], in[4*step], cosine18, cosine14)
	a6, a7 := turnAVX2(in[step], in[6*step], cosine26, cosine6)
	b0, b4 := joinAVX2(a0, a4)
	b1, b5 := joinAVX2(a1, a5)
	b2, b6 := joinAVX2(a2, a6)
	b3, b7 := joinAVX2(a3, a7)

	a4, a5 = turnAVX2(b4, b5, cosine8, cosine24)
	a7, a6 = turnAVX2(b7, b6, cosine24, cosine8)
	out[0], out[7] = b0.Add(b2), b1.Add(b3).Neg()
	b2, b3 = b0.Sub(b2), b1.Sub(b3)
	out[1], b6 = joinAVX2(a4, a6)
	out[6], b7 = joinAVX2(a5, a7)
	out[1] = out[1].Neg()

	out[3], out[4] = joinAVX2(scale(b2, cosine16), scale(b3, cosine16))
	out[2], out[5] = joinAVX2(scale(b6, cosine16), scale(b7, cosine16))
	out[3], out[5] = out[3].Neg(), out[5].Neg()
}

// sineOf16AVX2 is [sineOf16] with vectors.
//
// Parameters: refer to [cosineOf4].
func sineOf16AVX2(in []archsimd.Int32x8, step int, out *[32]archsimd.Int32x8) {
	in = in[:15*step+1]
	a0, a1 := turnAVX2(in[15*step], in[0], cosine1, cosine31)
	a2, a3 := turnAVX2(in[13*step], in[2*step], cosine5, cosine27)
	a4, a5 := turnAVX2(in[11*step], in[4*step], cosine9, cosine23)
	a6, a7 := turnAVX2(in[9*step], in[6*step], cosine13, cosine19)
	a8, a9 := turnAVX2(in[7*step], in[8*step], cosine17, cosine15)
	a10, a11 := turnAVX2(in[5*step], in[10*step], cosine21, cosine11)
	a12, a13 := turnAVX2(in[3*step], in[12*step], cosine25, cosine7)
	a14, a15 := turnAVX2(in[step], in[14*step], cosine29, cosine3)
	b0, b8 := joinAVX2(a0, a8)
	b1, b9 := joinAVX2(a1, a9)
	b2, b10 := joinAVX2(a2, a10)
	b3, b11 := joinAVX2(a3, a11)
	b4, b12 := joinAVX2(a4, a12)
	b5, b13 := joinAVX2(a5, a13)
	b6, b14 := joinAVX2(a6, a14)
	b7, b15 := joinAVX2(a7, a15)

	a8, a9 = turnAVX2(b8, b9, cosine4, cosine28)
	a10, a11 = turnAVX2(b10, b11, cosine20, cosine12)
	a13, a12 = turnAVX2(b13, b12, cosine28, cosine4)
	a15, a14 = turnAVX2(b15, b14, cosine12, cosine20)
	a0, a1, a2, a3 = b0.Add(b4), b1.Add(b5), b2.Add(b6), b3.Add(b7)
	a4, a5, a6, a7 = b0.Sub(b4), b1.Sub(b5), b2.Sub(b6), b3.Sub(b7)
	b8, b12 = joinAVX2(a8, a12)
	b9, b13 = joinAVX2(a9, a13)
	b10, b14 = joinAVX2(a10, a14)
	b11, b15 = joinAVX2(a11, a15)

	a4, a5 = turnAVX2(a4, a5, cosine8, cosine24)
	a7, a6 = turnAVX2(a7, a6, cosine24, cosine8)
	a12, a13 = turnAVX2(b12, b13, cosine8, cosine24)
	a15, a14 = turnAVX2(b15, b14, cosine24, cosine8)
	out[0], out[15] = a0.Add(a2), a1.Add(a3).Neg()
	out[1], out[14] = b8.Add(b10).Neg(), b9.Add(b11)
	out[3], b6 = joinAVX2(a4, a6)
	out[12], b7 = joinAVX2(a5, a7)
	out[2], b14 = joinAVX2(a12, a14)
	out[13], b15 = joinAVX2(a13, a15)
	out[3], out[13] = out[3].Neg(), out[13].Neg()

	b2, b3, b10, b11 = a0.Sub(a2), a1.Sub(a3), b8.Sub(b10), b9.Sub(b11)
	out[7], out[8] = roundAVX2(scale(b2.Add(b3).Neg(), cosine16)), roundAVX2(scale(b2.Sub(b3), cosine16))
	out[4], out[11] = joinAVX2(scale(b7, cosine16), scale(b6, cosine16))
	out[6], out[9] = joinAVX2(scale(b11, cosine16), scale(b10, cosine16))
	out[5], out[10] = roundAVX2(scale(b14.Add(b15).Neg(), cosine16)), roundAVX2(scale(b14.Sub(b15), cosine16))
}
