// The comparison of blocks
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/pixel.c in x264 core 165, commit b35605ac.

package x264

// compareFunc compares two blocks.
//
// Parameters:
//   - a, strideA: the first block and the distance between its rows.
//   - b, strideB: the second block and the distance between its rows.
type compareFunc[P sample] func(a []P, strideA int, b []P, strideB int) int

// newSAD makes a function for the sum of the absolute differences.
//
// Parameters:
//   - width, height: the size of the blocks.
func newSAD[P sample](width, height int) compareFunc[P] {
	return func(a []P, strideA int, b []P, strideB int) int {
		sum := 0
		for y := range height {
			rowA, rowB := a[y*strideA:][:width], b[y*strideB:][:width]
			for x, v := range rowA {
				d := int(v) - int(rowB[x])
				sign := d >> 63
				sum += (d ^ sign) - sign
			}
		}
		return sum
	}
}

// newSSD makes a function for the sum of the squared differences.
//
// Parameters:
//   - width, height: the size of the blocks.
func newSSD[P sample](width, height int) compareFunc[P] {
	return func(a []P, strideA int, b []P, strideB int) int {
		sum := 0
		for y := range height {
			rowA, rowB := a[y*strideA:][:width], b[y*strideB:][:width]
			for x, v := range rowA {
				d := int(v) - int(rowB[x])
				sum += d * d
			}
		}
		return sum
	}
}

// pair has two numbers of 32 bits. The additions and subtractions operate on both at the same time.
type pair uint64

// pairOf makes a pair from two numbers.
//
// Parameters:
//   - low, high: the numbers.
func pairOf(low, high int) pair { return pair(low) + pair(high)<<32 }

// abs returns the pair of the absolute values.
func (p pair) abs() pair {
	s := (p >> 31 & (1<<32 + 1)) * 0xFFFFFFFF
	return (p + s) ^ s
}

// sum returns the sum of the two numbers.
func (p pair) sum() int { return int(uint32(p)) + int(p>>32) }

// hadamard4 is a Hadamard transform for four pairs.
//
// Parameters:
//   - a, b, c, d: the pairs.
func hadamard4(a, b, c, d pair) (pair, pair, pair, pair) {
	t0, t1, t2, t3 := a+b, a-b, c+d, c-d
	return t0 + t2, t1 + t3, t0 - t2, t1 - t3
}

// satd8x4 returns the sum of the absolute differences after a Hadamard transform, for a block with 8 columns and 4 rows.
//
// Parameters: refer to [compareFunc].
func satd8x4[P sample](a []P, strideA int, b []P, strideB int) int {
	var t [4][4]pair
	for i := range t {
		p, q := a[i*strideA:][:8], b[i*strideB:][:8]
		t[i][0], t[i][1], t[i][2], t[i][3] = hadamard4(
			pairOf(int(p[0])-int(q[0]), int(p[4])-int(q[4])), pairOf(int(p[1])-int(q[1]), int(p[5])-int(q[5])),
			pairOf(int(p[2])-int(q[2]), int(p[6])-int(q[6])), pairOf(int(p[3])-int(q[3]), int(p[7])-int(q[7])))
	}
	var sum pair
	for i := range 4 {
		c0, c1, c2, c3 := hadamard4(t[0][i], t[1][i], t[2][i], t[3][i])
		sum += c0.abs() + c1.abs() + c2.abs() + c3.abs()
	}
	return sum.sum() >> 1
}

// satd4x4 is [satd8x4] for a block with 4 columns.
//
// Parameters: refer to [compareFunc].
func satd4x4[P sample](a []P, strideA int, b []P, strideB int) int {
	var t [4][2]pair
	for i := range t {
		p, q := a[i*strideA:][:4], b[i*strideB:][:4]
		d0, d1, d2, d3 := int(p[0])-int(q[0]), int(p[1])-int(q[1]), int(p[2])-int(q[2]), int(p[3])-int(q[3])
		b0, b1 := pairOf(d0+d1, d0-d1), pairOf(d2+d3, d2-d3)
		t[i][0], t[i][1] = b0+b1, b0-b1
	}
	var sum pair
	for i := range 2 {
		c0, c1, c2, c3 := hadamard4(t[0][i], t[1][i], t[2][i], t[3][i])
		sum += c0.abs() + c1.abs() + c2.abs() + c3.abs()
	}
	return sum.sum() >> 1
}

// newSATD makes a function for the sum of the absolute differences after a Hadamard transform of 4x4 blocks.
//
// Parameters:
//   - width, height: the size of the blocks.
func newSATD[P sample](width, height int) compareFunc[P] {
	part, columns := satd8x4[P], 8
	if width == 4 {
		part, columns = satd4x4[P], 4
	}
	return func(a []P, strideA int, b []P, strideB int) int {
		sum := 0
		for y := 0; y < height; y += 4 {
			for x := 0; x < width; x += columns {
				sum += part(a[y*strideA+x:], strideA, b[y*strideB+x:], strideB)
			}
		}
		return sum
	}
}

// hadamard8x8 returns the sum of the absolute differences after a Hadamard transform of an 8x8 block, without a scale.
//
// Parameters: refer to [compareFunc].
func hadamard8x8[P sample](a []P, strideA int, b []P, strideB int) int {
	var t [8][4]pair
	for i := range t {
		p, q := a[i*strideA:][:8], b[i*strideB:][:8]
		var v [4]pair
		for j := range v {
			d0, d1 := int(p[2*j])-int(q[2*j]), int(p[2*j+1])-int(q[2*j+1])
			v[j] = pairOf(d0+d1, d0-d1)
		}
		t[i][0], t[i][1], t[i][2], t[i][3] = hadamard4(v[0], v[1], v[2], v[3])
	}
	var sum pair
	for i := range 4 {
		c0, c1, c2, c3 := hadamard4(t[0][i], t[1][i], t[2][i], t[3][i])
		c4, c5, c6, c7 := hadamard4(t[4][i], t[5][i], t[6][i], t[7][i])
		sum += (c0 + c4).abs() + (c0 - c4).abs() + (c1 + c5).abs() + (c1 - c5).abs()
		sum += (c2 + c6).abs() + (c2 - c6).abs() + (c3 + c7).abs() + (c3 - c7).abs()
	}
	return sum.sum()
}

// newSA8D makes a function for the sum of the absolute differences after a Hadamard transform of 8x8 blocks.
//
// Parameters:
//   - size: the number of columns and rows, 8 or 16.
func newSA8D[P sample](size int) compareFunc[P] {
	return func(a []P, strideA int, b []P, strideB int) int {
		sum := 0
		for y := 0; y < size; y += 8 {
			for x := 0; x < size; x += 8 {
				sum += hadamard8x8(a[y*strideA+x:], strideA, b[y*strideB+x:], strideB)
			}
		}
		return (sum + 2) >> 2
	}
}

// texture has the sums of the absolute coefficients of a block, without the mean value.
type texture struct {
	sum4 uint32 // The sum for the transform of 4x4 blocks.
	sum8 uint32 // The sum for the transform of 8x8 blocks.
}

// texture8x8 measures an 8x8 block. The sums have no scale.
//
// Parameters:
//   - pix: the block.
//   - stride: the distance between two rows.
func texture8x8[P sample](pix []P, stride int) (t texture) {
	var v [32]pair
	for i := range 8 {
		p := pix[i*stride:][:8]
		at := i&3 + i&4*4
		p0, p1, p2, p3 := int(p[0]), int(p[1]), int(p[2]), int(p[3])
		p4, p5, p6, p7 := int(p[4]), int(p[5]), int(p[6]), int(p[7])
		a, b := pairOf(p0+p1, p0-p1), pairOf(p2+p3, p2-p3)
		v[at], v[at+4] = a+b, a-b
		a, b = pairOf(p4+p5, p4-p5), pairOf(p6+p7, p6-p7)
		v[at+8], v[at+12] = a+b, a-b
	}
	var sum4, sum8 pair
	for i := range 8 {
		row := v[4*i:][:4]
		row[0], row[1], row[2], row[3] = hadamard4(row[0], row[1], row[2], row[3])
		sum4 += row[0].abs() + row[1].abs() + row[2].abs() + row[3].abs()
	}
	for i := range 8 {
		a, b, c, d := hadamard4(v[i], v[8+i], v[16+i], v[24+i])
		sum8 += a.abs() + b.abs() + c.abs() + d.abs()
	}
	mean := int(uint32(v[0] + v[8] + v[16] + v[24]))
	return texture{uint32(sum4.sum() - mean), uint32(sum8.sum() - mean)}
}

// newTexture makes a function that measures a block.
//
// Parameters:
//   - width, height: the size of the block.
func newTexture[P sample](width, height int) func(pix []P, stride int) texture {
	return func(pix []P, stride int) (t texture) {
		for y := 0; y < height; y += 8 {
			for x := 0; x < width; x += 8 {
				part := texture8x8(pix[y*stride+x:], stride)
				t.sum4 += part.sum4
				t.sum8 += part.sum8
			}
		}
		return texture{t.sum4 >> 1, t.sum8 >> 2}
	}
}

// newSums makes a function for the sum and the sum of the squares of a block.
//
// Parameters:
//   - width, height: the size of the block.
func newSums[P sample](width, height int) func(pix []P, stride int) (sum, squares uint32) {
	return func(pix []P, stride int) (sum, squares uint32) {
		for y := range height {
			for _, v := range pix[y*stride:][:width] {
				sum += uint32(v)
				squares += uint32(v) * uint32(v)
			}
		}
		return sum, squares
	}
}

// chromaVariance returns the variance of the difference between two pairs of chroma blocks. The blocks have the positions of the
// copies of the macroblock.
//
// Parameters:
//   - source, output: the blocks. The second chroma plane is a half row after the first one.
//   - height: the number of rows, 8 or 16.
//   - squares: gets the sum of the squares for each plane.
func chromaVariance[P sample](source, output []P, height int, squares *[2]int) int {
	result := 0
	shift := pick(height == 16, 7, 6)
	for plane := range 2 {
		sum, square := 0, 0
		for y := range height {
			s, o := source[y*sourceStride+plane*sourceStride/2:][:8], output[y*outputStride+plane*outputStride/2:][:8]
			for x, v := range s {
				d := int(v) - int(o[x])
				sum += d
				square += d * d
			}
		}
		squares[plane] = square
		result += square - sum*sum>>shift
	}
	return result
}

// ssdPlane returns the sum of the squared differences of two pictures.
//
// Parameters:
//   - a, strideA, b, strideB: refer to [compareFunc].
//   - width, height: the size of the pictures.
func (k *kernels[P]) ssdPlane(a []P, strideA int, b []P, strideB, width, height int) (sum uint64) {
	y := 0
	for ; y < height-15; y += 16 {
		for x := 0; x < width-7; x += 8 {
			sum += uint64(k.ssd[size8x16](a[y*strideA+x:], strideA, b[y*strideB+x:], strideB))
		}
	}
	rest := func(fromX, fromY, toX, toY int) {
		for y := fromY; y < toY; y++ {
			for x := fromX; x < toX; x++ {
				d := int(a[y*strideA+x]) - int(b[y*strideB+x])
				sum += uint64(d * d)
			}
		}
	}
	rest(width&^7, 0, width, y)
	rest(0, y, width, height)
	return sum
}

// ssdChroma returns the sums of the squared differences of two pictures with pairs of chroma samples.
//
// Parameters:
//   - a, strideA, b, strideB: refer to [compareFunc].
//   - width, height: the number of pairs in a row, and the number of rows.
func ssdChroma[P sample](a []P, strideA int, b []P, strideB, width, height int) (blue, red uint64) {
	for y := range height {
		rowA, rowB := a[y*strideA:][:2*width], b[y*strideB:][:2*width]
		for x := 0; x < len(rowA)-1; x += 2 {
			u, v := int(rowA[x])-int(rowB[x]), int(rowA[x+1])-int(rowB[x+1])
			blue += uint64(u * u)
			red += uint64(v * v)
		}
	}
	return blue, red
}

// similaritySums has the sums for the structural similarity of two 4x4 blocks.
type similaritySums struct{ a, b, squares, products int32 }

// add adds the sums of a different block.
//
// Parameters:
//   - other: the sums.
func (s *similaritySums) add(other *similaritySums) {
	s.a += other.a
	s.b += other.b
	s.squares += other.squares
	s.products += other.products
}

// similarityBlock calculates the sums for a 4x4 block.
//
// Parameters:
//   - a, strideA, b, strideB: refer to [compareFunc].
func similarityBlock[P sample](a []P, strideA int, b []P, strideB int) (s similaritySums) {
	for y := range 4 {
		rowA, rowB := a[y*strideA:][:4], b[y*strideB:][:4]
		for x, v := range rowA {
			p, q := int32(v), int32(rowB[x])
			s.a += p
			s.b += q
			s.squares += p*p + q*q
			s.products += p * q
		}
	}
	return s
}

// similarity returns the structural similarity for the sums of an 8x8 block.
//
// Parameters:
//   - s: the sums.
func similarity[P sample](s *similaritySums) float32 {
	most := float64(mostOf[P]())
	if depthOf[P]() == 8 {
		// The numbers of this case have no fraction, so the calculation uses integers.
		const c1, c2 = 416, 235963
		variance := s.squares*64 - s.a*s.a - s.b*s.b
		covariance := s.products*64 - s.a*s.b
		return float32(2*s.a*s.b+c1) * float32(2*covariance+c2) /
			(float32(s.a*s.a+s.b*s.b+c1) * float32(variance+c2))
	}
	c1, c2 := float32(.01*.01*most*most*64), float32(.03*.03*most*most*64*63)
	a, b, squares, products := float32(s.a), float32(s.b), float32(s.squares), float32(s.products)
	aa, bb, ab := float32(a*a), float32(b*b), float32(a*b)
	variance := float32(squares*64) - aa - bb
	covariance := float32(products*64) - ab
	return float32(float32(2*ab)+c1) * float32(float32(2*covariance)+c2) /
		float32(float32(aa+bb+c1)*float32(variance+c2))
}

// similarityRows returns the sum of the structural similarity for some rows of a picture, and the number of blocks in the sum.
//
// Parameters:
//   - a, strideA, b, strideB: refer to [compareFunc].
//   - width, height: the size of the picture.
func (k *kernels[P]) similarityRows(a []P, strideA int, b []P, strideB, width, height int) (total float32, count int) {
	width >>= 2
	height >>= 2
	rows := [2][]similaritySums{make([]similaritySums, width+3), make([]similaritySums, width+3)}
	read := func(y int) {
		rows[0], rows[1] = rows[1], rows[0]
		for x := range width {
			rows[0][x] = k.similarityBlock(a[4*(x+y*strideA):], strideA, b[4*(x+y*strideB):], strideB)
		}
	}
	if height > 0 {
		read(0)
	}
	for y := 1; y < height; y++ {
		read(y)
		// Four blocks have their own sum, because the order of the additions changes the last bits.
		for x := 0; x < width-1; x += 4 {
			var part float32
			for i := x; i < min(x+4, width-1); i++ {
				s := rows[0][i]
				s.add(&rows[0][i+1])
				s.add(&rows[1][i])
				s.add(&rows[1][i+1])
				part += similarity[P](&s)
			}
			total += part
		}
	}
	return total, (height - 1) * (width - 1)
}

// verticalSAD returns the sum of the absolute differences between the rows of a block with 16 columns.
//
// Parameters:
//   - src, stride: the block and the distance between its rows.
//   - height: the number of rows.
func verticalSAD[P sample](src []P, stride, height int) (sum int) {
	for y := range height - 1 {
		row, next := src[y*stride:][:16], src[(y+1)*stride:][:16]
		for x, v := range row {
			sum += abs(int(v) - int(next[x]))
		}
	}
	return sum
}

// sumDifference returns the absolute value of the difference between the sums of two blocks with 8 columns.
//
// Parameters:
//   - a, strideA, b, strideB: refer to [compareFunc].
//   - height: the number of rows.
func sumDifference[P sample](a []P, strideA int, b []P, strideB, height int) int {
	sum := 0
	for y := range height {
		rowA, rowB := a[y*strideA:][:8], b[y*strideB:][:8]
		for x, v := range rowA {
			sum += int(v) - int(rowB[x])
		}
	}
	return abs(sum)
}

// eliminate finds the positions where the difference of the sums is less than a limit. Only these positions can have a small
// sum of the absolute differences.
//
// Parameters:
//   - source: the sums of the parts of the block. There are 1, 2 or 4 parts.
//   - sums: the sums of the reference picture at the first position.
//   - at: the offset of each part in sums.
//   - costs: the cost of each position.
//   - found: gets the positions.
//   - width: the number of positions.
//   - limit: the limit.
func eliminate(source []int, sums []uint16, at *[4]int, costs []uint16, found []int16, width, limit int) (count int) {
	for i := range width {
		cost := int(costs[i])
		for part, sum := range source {
			cost += abs(sum - int(sums[at[part]+i]))
		}
		if cost < limit {
			found[count] = int16(i)
			count++
		}
	}
	return count
}
