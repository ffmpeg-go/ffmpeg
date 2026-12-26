// Inverse transforms of the VP9 decoder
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

package vp9

import "unsafe"

// number32 is the type for calculations. Samples with 8 bits need int32, and samples with more bits need int64.
type number32 interface{ ~int32 | ~int64 }

// The factors of the transforms are cosines: cosineN is cos(N*pi/64), in units of 1/16384.
const (
	cosine1  = 16364
	cosine2  = 16305
	cosine3  = 16207
	cosine4  = 16069
	cosine5  = 15893
	cosine6  = 15679
	cosine7  = 15426
	cosine8  = 15137
	cosine9  = 14811
	cosine10 = 14449
	cosine11 = 14053
	cosine12 = 13623
	cosine13 = 13160
	cosine14 = 12665
	cosine15 = 12140
	cosine16 = 11585
	cosine17 = 11003
	cosine18 = 10394
	cosine19 = 9760
	cosine20 = 9102
	cosine21 = 8423
	cosine22 = 7723
	cosine23 = 7005
	cosine24 = 6270
	cosine25 = 5520
	cosine26 = 4756
	cosine27 = 3981
	cosine28 = 3196
	cosine29 = 2404
	cosine30 = 1606
	cosine31 = 804
)

// round divides a sum of products by the unit of the factors.
//
// Parameters:
//   - v: the sum.
func round[N number32](v N) N { return (v + 1<<13) >> 14 }

// rotate turns the point (a, b) by an angle.
//
// Parameters:
//   - a, b: the coordinates.
//   - cosine, sine: the properties of the angle.
func rotate[N number32](a, b, cosine, sine N) (x, y N) {
	return round(a*cosine - b*sine), round(a*sine + b*cosine)
}

// cosineOf4 is the inverse cosine transform for 4 values. The larger transforms use it for the even inputs.
//
// Parameters:
//   - in: the input.
//   - step: the distance between two values of the input.
//   - out: the output.
func cosineOf4[N number32](in []N, step int, out *[32]N) {
	in = in[:3*step+1]
	a, b := round((in[0]+in[2*step])*cosine16), round((in[0]-in[2*step])*cosine16)
	c, d := rotate(in[step], in[3*step], cosine24, cosine8)
	out[0], out[1], out[2], out[3] = a+d, b+c, b-c, a-d
}

// butterfly combines the results for the even inputs and for the odd inputs.
//
// Parameters:
//   - out: the first half has the results for the even inputs. After the call, it has all results.
//   - odd: the results for the odd inputs.
func butterfly[N number32](out *[32]N, odd []N) {
	last := 2*len(odd) - 1
	for i, v := range odd {
		out[last-i], out[i] = out[i]-v, out[i]+v
	}
}

// cosineOf8 is the inverse cosine transform for 8 values.
//
// Parameters: refer to [cosineOf4].
func cosineOf8[N number32](in []N, step int, out *[32]N) {
	cosineOf4(in, 2*step, out)
	in = in[:7*step+1]
	a, d := rotate(in[step], in[7*step], cosine28, cosine4)
	b, c := rotate(in[5*step], in[3*step], cosine12, cosine20)
	e, f := rotate(d-c, a-b, cosine16, cosine16)
	butterfly(out, []N{d + c, f, e, a + b})
}

// cosineOf16 is the inverse cosine transform for 16 values.
//
// Parameters: refer to [cosineOf4].
func cosineOf16[N number32](in []N, step int, out *[32]N) {
	cosineOf8(in, 2*step, out)
	in = in[:15*step+1]
	a8, a15 := rotate(in[step], in[15*step], cosine30, cosine2)
	a9, a14 := rotate(in[9*step], in[7*step], cosine14, cosine18)
	a10, a13 := rotate(in[5*step], in[11*step], cosine22, cosine10)
	a11, a12 := rotate(in[13*step], in[3*step], cosine6, cosine26)

	b8, b9, b10, b11 := a8+a9, a8-a9, a11-a10, a11+a10
	b12, b13, b14, b15 := a12+a13, a12-a13, a15-a14, a15+a14
	b9, b14 = rotate(b14, b9, cosine24, cosine8)
	b10, b13 = rotate(-b10, b13, cosine24, cosine8)

	a8, a11, a9, a10 = b8+b11, b8-b11, b9+b10, b9-b10
	a15, a12, a14, a13 = b15+b12, b15-b12, b14+b13, b14-b13
	a10, a13 = rotate(a13, a10, cosine16, cosine16)
	a11, a12 = rotate(a12, a11, cosine16, cosine16)
	butterfly(out, []N{a15, a14, a13, a12, a11, a10, a9, a8})
}

// cosineOf32 is the inverse cosine transform for 32 values.
//
// Parameters: refer to [cosineOf4].
func cosineOf32[N number32](in []N, step int, out *[32]N) {
	cosineOf16(in, 2*step, out)
	in = in[:31*step+1]
	a16, a31 := rotate(in[step], in[31*step], cosine31, cosine1)
	a17, a30 := rotate(in[17*step], in[15*step], cosine15, cosine17)
	a18, a29 := rotate(in[9*step], in[23*step], cosine23, cosine9)
	a19, a28 := rotate(in[25*step], in[7*step], cosine7, cosine25)
	a20, a27 := rotate(in[5*step], in[27*step], cosine27, cosine5)
	a21, a26 := rotate(in[21*step], in[11*step], cosine11, cosine21)
	a22, a25 := rotate(in[13*step], in[19*step], cosine19, cosine13)
	a23, a24 := rotate(in[29*step], in[3*step], cosine3, cosine29)

	b16, b17, b18, b19 := a16+a17, a16-a17, a19-a18, a19+a18
	b20, b21, b22, b23 := a20+a21, a20-a21, a23-a22, a23+a22
	b24, b25, b26, b27 := a24+a25, a24-a25, a27-a26, a27+a26
	b28, b29, b30, b31 := a28+a29, a28-a29, a31-a30, a31+a30
	b17, b30 = rotate(b30, b17, cosine28, cosine4)
	b18, b29 = rotate(-b18, b29, cosine28, cosine4)
	b21, b26 = rotate(b26, b21, cosine12, cosine20)
	b22, b25 = rotate(-b22, b25, cosine12, cosine20)

	a16, a17, a18, a19 = b16+b19, b17+b18, b17-b18, b16-b19
	a20, a21, a22, a23 = b23-b20, b22-b21, b22+b21, b23+b20
	a24, a25, a26, a27 = b24+b27, b25+b26, b25-b26, b24-b27
	a28, a29, a30, a31 = b31-b28, b30-b29, b30+b29, b31+b28
	a18, a29 = rotate(a29, a18, cosine24, cosine8)
	a19, a28 = rotate(a28, a19, cosine24, cosine8)
	a20, a27 = rotate(-a20, a27, cosine24, cosine8)
	a21, a26 = rotate(-a21, a26, cosine24, cosine8)

	b16, b17, b18, b19 = a16+a23, a17+a22, a18+a21, a19+a20
	b20, b21, b22, b23 = a19-a20, a18-a21, a17-a22, a16-a23
	b24, b25, b26, b27 = a31-a24, a30-a25, a29-a26, a28-a27
	b28, b29, b30, b31 = a28+a27, a29+a26, a30+a25, a31+a24
	b20, b27 = rotate(b27, b20, cosine16, cosine16)
	b21, b26 = rotate(b26, b21, cosine16, cosine16)
	b22, b25 = rotate(b25, b22, cosine16, cosine16)
	b23, b24 = rotate(b24, b23, cosine16, cosine16)
	butterfly(out, []N{b31, b30, b29, b28, b27, b26, b25, b24, b23, b22, b21, b20, b19, b18, b17, b16})
}

// sineOf4 is the inverse sine transform for 4 values.
//
// Parameters: refer to [cosineOf4].
func sineOf4[N number32](in []N, step int, out *[32]N) {
	in = in[:3*step+1]
	i0, i1, i2, i3 := in[0], in[step], in[2*step], in[3*step]
	a, b := 5283*i0+15212*i2+9929*i3, 9929*i0-5283*i2-15212*i3
	c, d := 13377*(i0-i2+i3), 13377*i1
	out[0], out[1], out[2], out[3] = round(a+d), round(b+d), round(c), round(a+b-d)
}

// turn is [rotate] without the division.
//
// Parameters: refer to rotate. The results are for the opposite direction, in the opposite order.
func turn[N number32](a, b, cosine, sine N) (x, y N) { return a*cosine + b*sine, a*sine - b*cosine }

// join calculates the sum and the difference of two products.
//
// Parameters:
//   - a, b: the products.
func join[N number32](a, b N) (sum, difference N) { return round(a + b), round(a - b) }

// sineOf8 is the inverse sine transform for 8 values.
//
// Parameters: refer to [cosineOf4].
func sineOf8[N number32](in []N, step int, out *[32]N) {
	in = in[:7*step+1]
	a0, a1 := turn(in[7*step], in[0], cosine2, cosine30)
	a2, a3 := turn(in[5*step], in[2*step], cosine10, cosine22)
	a4, a5 := turn(in[3*step], in[4*step], cosine18, cosine14)
	a6, a7 := turn(in[step], in[6*step], cosine26, cosine6)
	b0, b4 := join(a0, a4)
	b1, b5 := join(a1, a5)
	b2, b6 := join(a2, a6)
	b3, b7 := join(a3, a7)

	a4, a5 = turn(b4, b5, cosine8, cosine24)
	a7, a6 = turn(b7, b6, cosine24, cosine8)
	out[0], out[7] = b0+b2, -(b1 + b3)
	b2, b3 = b0-b2, b1-b3
	out[1], b6 = join(a4, a6)
	out[6], b7 = join(a5, a7)
	out[1] = -out[1]

	out[3], out[4] = join(b2*cosine16, b3*cosine16)
	out[2], out[5] = join(b6*cosine16, b7*cosine16)
	out[3], out[5] = -out[3], -out[5]
}

// sineOf16 is the inverse sine transform for 16 values.
//
// Parameters: refer to [cosineOf4].
func sineOf16[N number32](in []N, step int, out *[32]N) {
	in = in[:15*step+1]
	a0, a1 := turn(in[15*step], in[0], cosine1, cosine31)
	a2, a3 := turn(in[13*step], in[2*step], cosine5, cosine27)
	a4, a5 := turn(in[11*step], in[4*step], cosine9, cosine23)
	a6, a7 := turn(in[9*step], in[6*step], cosine13, cosine19)
	a8, a9 := turn(in[7*step], in[8*step], cosine17, cosine15)
	a10, a11 := turn(in[5*step], in[10*step], cosine21, cosine11)
	a12, a13 := turn(in[3*step], in[12*step], cosine25, cosine7)
	a14, a15 := turn(in[step], in[14*step], cosine29, cosine3)
	b0, b8 := join(a0, a8)
	b1, b9 := join(a1, a9)
	b2, b10 := join(a2, a10)
	b3, b11 := join(a3, a11)
	b4, b12 := join(a4, a12)
	b5, b13 := join(a5, a13)
	b6, b14 := join(a6, a14)
	b7, b15 := join(a7, a15)

	a8, a9 = turn(b8, b9, cosine4, cosine28)
	a10, a11 = turn(b10, b11, cosine20, cosine12)
	a13, a12 = turn(b13, b12, cosine28, cosine4)
	a15, a14 = turn(b15, b14, cosine12, cosine20)
	a0, a1, a2, a3 = b0+b4, b1+b5, b2+b6, b3+b7
	a4, a5, a6, a7 = b0-b4, b1-b5, b2-b6, b3-b7
	b8, b12 = join(a8, a12)
	b9, b13 = join(a9, a13)
	b10, b14 = join(a10, a14)
	b11, b15 = join(a11, a15)

	a4, a5 = turn(a4, a5, cosine8, cosine24)
	a7, a6 = turn(a7, a6, cosine24, cosine8)
	a12, a13 = turn(b12, b13, cosine8, cosine24)
	a15, a14 = turn(b15, b14, cosine24, cosine8)
	out[0], out[15] = a0+a2, -(a1 + a3)
	out[1], out[14] = -(b8 + b10), b9+b11
	out[3], b6 = join(a4, a6)
	out[12], b7 = join(a5, a7)
	out[2], b14 = join(a12, a14)
	out[13], b15 = join(a13, a15)
	out[3], out[13] = -out[3], -out[13]

	b2, b3, b10, b11 = a0-a2, a1-a3, b8-b10, b9-b11
	out[7], out[8] = round(-(b2+b3)*cosine16), round((b2-b3)*cosine16)
	out[4], out[11] = join(b7*cosine16, b6*cosine16)
	out[6], out[9] = join(b11*cosine16, b10*cosine16)
	out[5], out[10] = round(-(b14+b15)*cosine16), round((b14-b15)*cosine16)
}

// narrow keeps the lower half of the bits of a value and the sign. FFmpeg stores the output of the transforms with this number
// of bits. This has an effect only if the coefficients are too large for the format.
//
// Parameters:
//   - v: the value.
func narrow[N number32](v N) N {
	half := unsafe.Sizeof(v) * 4
	return v << half >> half
}

// walsh is the inverse Walsh-Hadamard transform for 4 values. Frames without loss use it.
//
// Parameters:
//   - v: the values.
func walsh[N number32](v *[4]N) {
	a, b, c, d := v[0], v[3], v[1], v[2]
	a += c
	d -= b
	e := (a - d) >> 1
	b, c = e-b, e-c
	v[0], v[1], v[2], v[3] = narrow(a-b), narrow(b), narrow(c), narrow(d+c)
}

// addWalsh adds a block of 4x4 coefficients to the samples of a frame without loss.
//
// Parameters: refer to [transformer].
func addWalsh[P sample, N number32](dst area[P], in []int32, _, _ int, _ extent, most int32) {
	var t [4][4]N
	in = in[:16]
	for i := range t {
		t[i] = [4]N{N(in[i] >> 2), N(in[4+i] >> 2), N(in[8+i] >> 2), N(in[12+i] >> 2)}
		walsh(&t[i])
	}
	clear(in)
	for x := range 4 {
		v := [4]N{t[0][x], t[1][x], t[2][x], t[3][x]}
		walsh(&v)
		for y, d := range v {
			p := &dst.pix[y*dst.stride+x]
			*p = limit[P](int32(*p)+int32(d), most)
		}
	}
}

// transformer adds a block of coefficients to samples, and changes the coefficients to zero.
//
// Parameters:
//   - dst: the samples.
//   - in: the coefficients. The rows are for the horizontal frequencies.
//   - size, kind: the size and the kind of the transform.
//   - e: the part with coefficients that are not zero.
//   - most: the largest value of a sample.
type transformer[P sample] func(dst area[P], in []int32, size, kind int, e extent, most int32)

// transformLine transforms the values of one row or one column. The functions for each size are direct calls, because the
// buffers of a caller would use the heap with function values.
//
// Parameters:
//   - size: the size of the transform.
//   - isSine: true for a sine transform.
//   - in, step, out: refer to [cosineOf4].
func transformLine[N number32](size int, isSine bool, in []N, step int, out *[32]N) {
	switch {
	case size == transform4 && isSine:
		sineOf4(in, step, out)
	case size == transform4:
		cosineOf4(in, step, out)
	case size == transform8 && isSine:
		sineOf8(in, step, out)
	case size == transform8:
		cosineOf8(in, step, out)
	case size == transform16 && isSine:
		sineOf16(in, step, out)
	case size == transform16:
		cosineOf16(in, step, out)
	default:
		cosineOf32(in, step, out)
	}
}

// addTransform is the plain [transformer].
//
// Parameters: refer to transformer. N is the type for the calculations.
func addTransform[P sample, N number32](dst area[P], in []int32, size, kind int, e extent, most int32) {
	length := 4 << uint(size)
	shift := uint(min(4+size, 6))
	var middle [32 * 32]N
	var line [32]N
	var out [32]N
	for i := range int(e.columns) {
		for j := range int(e.rows) {
			line[j] = N(in[j*length+i])
		}
		transformLine(size, kind&cosineSine != 0, line[:], 1, &out)
		for j, v := range out[:length] {
			middle[i*length+j] = narrow(v)
		}
	}
	clear(in[:int(e.rows)*length])
	for x := range length {
		transformLine(size, kind&sineCosine != 0, middle[x:], length, &out)
		for y, v := range out[:length] {
			p := &dst.pix[y*dst.stride+x]
			*p = P(min(max(N(*p)+(narrow(v)+1<<(shift-1))>>shift, 0), N(most)))
		}
	}
}

// addMean adds a block that has only the first coefficient.
//
// Parameters:
//   - dst: the samples.
//   - in: the coefficients.
//   - size: the size of the transform.
//   - most: the largest value of a sample.
func (k *kernels[P]) addMean(dst area[P], in []int32, size int, most int32) {
	v := int64(in[0])
	in[0] = 0
	v = round(round(v*cosine16) * cosine16)
	shift := uint(min(4+size, 6))
	k.addValue(dst, 4<<uint(size), int32((v+1<<(shift-1))>>shift), most)
}

// addValue adds a value to all samples of a square.
//
// Parameters:
//   - dst: the samples.
//   - length: the size of the square.
//   - value: the value.
//   - most: the largest value of a sample.
func addValue[P sample](dst area[P], length int, value, most int32) {
	for y := range length {
		row := dst.pix[y*dst.stride:][:length]
		for x, p := range row {
			row[x] = limit[P](int32(p)+value, most)
		}
	}
}
