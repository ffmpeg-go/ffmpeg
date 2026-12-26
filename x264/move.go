// Motion compensation of the x264 encoder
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

// Ported to Go from common/mc.c in x264 core 165, commit b35605ac.

package x264

import "encoding/binary"

// meanBlocks writes the mean of two blocks.
//
// Parameters:
//   - dst, strideD: gets the result, and the distance between its rows.
//   - a, strideA: the first block and the distance between its rows.
//   - b, strideB: the second block and the distance between its rows.
//   - width, height: the size of the blocks.
func meanBlocks[P sample](dst []P, strideD int, a []P, strideA int, b []P, strideB, width, height int) {
	for y := range height {
		d, p, q := dst[y*strideD:][:width], a[y*strideA:][:width], b[y*strideB:][:width]
		for x := range d {
			d[x] = P((uint32(p[x]) + uint32(q[x]) + 1) >> 1)
		}
	}
}

// average writes the weighted mean of two blocks.
//
// Parameters:
//   - dst, strideD, a, strideA, b, strideB: refer to [meanBlocks].
//   - size: the size of the blocks.
//   - weightA: the weight of the first block. The sum of the two weights is 64.
func (k *kernels[P]) average(dst []P, strideD int, a []P, strideA int, b []P, strideB int, size blockSize, weightA int) {
	width, height := blockWidths[size], blockHeights[size]
	if weightA == 32 {
		k.mean(dst, strideD, a, strideA, b, strideB, width, height)
		return
	}
	k.weightedMean(dst, strideD, a, strideA, b, strideB, width, height, weightA)
}

// weightedMean is [meanBlocks] with weights.
//
// Parameters:
//   - dst, strideD, a, strideA, b, strideB, width, height: refer to [meanBlocks].
//   - weightA: the weight of the first block. The sum of the two weights is 64.
func weightedMean[P sample](dst []P, strideD int, a []P, strideA int, b []P, strideB, width, height, weightA int) {
	weightB := 64 - weightA
	for y := range height {
		d, p, q := dst[y*strideD:][:width], a[y*strideA:][:width], b[y*strideB:][:width]
		for x := range d {
			d[x] = clipSample[P]((int(p[x])*weightA + int(q[x])*weightB + 32) >> 6)
		}
	}
}

// weighBlock applies a weight to a block.
//
// Parameters:
//   - dst, strideD: gets the result, and the distance between its rows.
//   - src, strideS: the block and the distance between its rows.
//   - w: the weight.
//   - width, height: the size of the block.
func weighBlock[P sample](dst []P, strideD int, src []P, strideS int, w *weight, width, height int) {
	offset := int(w.offset) << (depthOf[P]() - 8)
	scale, denom, round := int(w.scale), uint(w.denom), 0
	if denom > 0 {
		round = 1 << (denom - 1)
	}
	for y := range height {
		d, s := dst[y*strideD:][:width], src[y*strideS:][:width]
		for x := range d {
			d[x] = clipSample[P]((int(s[x])*scale+round)>>denom + offset)
		}
	}
}

// weighPlane applies a weight to a part of a picture.
//
// Parameters:
//   - dst, src: the output and the input.
//   - stride: the distance between two rows.
//   - width, height: the size of the part.
//   - w: the weight.
func (k *kernels[P]) weighPlane(dst, src []P, stride, width, height int, w *weight) {
	for y := 0; y < height; y += 16 {
		rows := min(height-y, 16)
		for x := 0; x < width; x += 16 {
			columns := 16
			if x >= width-8 {
				columns = 8
			}
			k.weigh(dst[y*stride+x:], stride, src[y*stride+x:], stride, w, columns, rows)
		}
	}
}

// copyBlock copies a block.
//
// Parameters:
//   - dst, strideD: gets the block, and the distance between its rows.
//   - src, strideS: the block and the distance between its rows.
//   - width, height: the size of the block.
func copyBlock[P sample](dst []P, strideD int, src []P, strideS, width, height int) {
	for y := range height {
		copy(dst[y*strideD:][:width], src[y*strideS:][:width])
	}
}

// halfFirst and halfSecond select the two pictures whose mean gives a position between the half pixels. The index has the
// fractions of the row and the column.
var (
	halfFirst  = [16]uint8{0, 1, 1, 1, 0, 1, 1, 1, 2, 3, 3, 3, 0, 1, 1, 1}
	halfSecond = [16]uint8{0, 0, 1, 0, 2, 2, 3, 2, 2, 2, 3, 2, 2, 2, 3, 2}
)

// planes has a reference picture and the three pictures with the half pixels: between two columns, between two rows, and
// between both. The pictures have the same positions.
type planes[P sample] [4][]P

// reference is a position in a reference picture.
type reference[P sample] struct {
	planes *planes[P]
	at     int // The position of the block for the vector zero.
	stride int // The distance between two rows.
}

// find returns the one or two blocks that give a prediction.
//
// Parameters:
//   - x, y: the vector, in quarters of a pixel.
func (r *reference[P]) find(x, y int) (first, second []P) {
	index := y&3<<2 + x&3
	at := r.at + y>>2*r.stride + x>>2
	first = r.planes[halfFirst[index]][at+toInt(y&3 == 3)*r.stride:]
	if index&5 != 0 {
		second = r.planes[halfSecond[index]][at+toInt(x&3 == 3):]
	}
	return first, second
}

// moveLuma writes the prediction of a luma block.
//
// Parameters:
//   - dst, strideD: gets the prediction, and the distance between its rows.
//   - r: the position in the reference picture.
//   - x, y: the vector, in quarters of a pixel.
//   - width, height: the size of the block.
//   - w: the weight.
func (k *kernels[P]) moveLuma(dst []P, strideD int, r *reference[P], x, y, width, height int, w *weight) {
	// The rows of a reference picture always have more samples than the rows of the output.
	if block, stride := k.getLuma(dst, strideD, r, x, y, width, height, w); stride != strideD {
		k.copy(dst, strideD, block, stride, width, height)
	}
}

// getLuma returns the prediction of a luma block. It does not copy the block if the prediction is a part of a picture.
//
// Parameters:
//   - buffer, stride: memory for the prediction, and the distance between its rows.
//   - r, x, y, width, height, w: refer to [kernels.moveLuma].
func (k *kernels[P]) getLuma(
	buffer []P, stride int, r *reference[P], x, y, width, height int, w *weight,
) (block []P, blockStride int) {
	first, second := r.find(x, y)
	if second != nil {
		k.mean(buffer, stride, first, r.stride, second, r.stride, width, height)
		if w.active {
			k.weigh(buffer, stride, buffer, stride, w, width, height)
		}
		return buffer, stride
	}
	if w.active {
		k.weigh(buffer, stride, first, r.stride, w, width, height)
		return buffer, stride
	}
	return first, r.stride
}

// moveChroma writes the prediction of two chroma blocks.
//
// Parameters:
//   - blue, red, strideD: gets the predictions, and the distance between their rows.
//   - src, strideS: the pairs of samples of the reference picture at the vector zero, and the distance between two rows.
//   - at: the position of the block in src.
//   - x, y: the vector, in eighths of a pixel.
//   - width, height: the size of the blocks.
func moveChroma[P sample](blue, red []P, strideD int, src []P, at, strideS, x, y, width, height int) {
	fx, fy := uint32(x&7), uint32(y&7)
	a, b, c, d := (8-fx)*(8-fy), fx*(8-fy), (8-fx)*fy, fx*fy
	at += y>>3*strideS + x>>3*2
	for row := range height {
		s, t := src[at+row*strideS:][:2*width+2], src[at+(row+1)*strideS:][:2*width+2]
		u, v := blue[row*strideD:][:width], red[row*strideD:][:width]
		for i := range u {
			p, q := s[2*i:][:4], t[2*i:][:4]
			u[i] = P((a*uint32(p[0]) + b*uint32(p[2]) + c*uint32(q[0]) + d*uint32(q[2]) + 32) >> 6)
			v[i] = P((a*uint32(p[1]) + b*uint32(p[3]) + c*uint32(q[1]) + d*uint32(q[3]) + 32) >> 6)
		}
	}
}

// interleave writes pairs of samples from two planes.
//
// Parameters:
//   - dst, strideD: gets the pairs, and the distance between its rows.
//   - a, strideA, b, strideB: the planes and the distances between their rows.
//   - width, height: the size of the planes.
func interleave[P sample](dst []P, strideD int, a []P, strideA int, b []P, strideB, width, height int) {
	for y := range height {
		d, p, q := dst[y*strideD:][:2*width], a[y*strideA:][:width], b[y*strideB:][:width]
		for x, v := range p {
			d[2*x], d[2*x+1] = v, q[x]
		}
	}
}

// separate writes two planes from pairs of samples.
//
// Parameters:
//   - a, strideA, b, strideB: gets the planes, and the distances between their rows.
//   - src, strideS: the pairs and the distance between the rows.
//   - width, height: the size of the planes.
func separate[P sample](a []P, strideA int, b []P, strideB int, src []P, strideS, width, height int) {
	for y := range height {
		p, q, s := a[y*strideA:][:width], b[y*strideB:][:width], src[y*strideS:][:2*width]
		for x := range p {
			p[x], q[x] = s[2*x], s[2*x+1]
		}
	}
}

// tap6 is the filter for the positions between two samples.
//
// Parameters:
//   - a, b, c, d, e, f: the samples in order.
func tap6(a, b, c, d, e, f int32) int32 { return a + f - 5*(b+e) + 20*(c+d) }

// halfPlanes calculates the pictures with the half pixels.
//
// Parameters:
//   - p: the pictures. The first one is the input.
//   - at: the position of the first sample.
//   - stride: the distance between two rows.
//   - width, height: the size of the part to calculate.
//   - buffer: memory for one row. It has at least width+5 elements.
func halfPlanes[P sample](p *planes[P], at, stride, width, height int, buffer []int32) {
	buffer = buffer[:width+5]
	for y := range height {
		start := at + y*stride
		var rows [6][]P
		for i := range rows {
			rows[i] = p[0][start+(i-2)*stride-2:][:width+5]
		}
		between := p[2][start-2:][:width+5]
		for x := range buffer {
			v := tap6(int32(rows[0][x]), int32(rows[1][x]), int32(rows[2][x]), int32(rows[3][x]), int32(rows[4][x]), int32(rows[5][x]))
			between[x] = clipSample[P](int((v + 16) >> 5))
			buffer[x] = v
		}
		center, beside, src := p[3][start:][:width], p[1][start:][:width], rows[2]
		for x := range center {
			b := buffer[x:][:6]
			center[x] = clipSample[P](int((tap6(b[0], b[1], b[2], b[3], b[4], b[5]) + 512) >> 10))
			s := src[x:][:6]
			beside[x] = clipSample[P](int((tap6(int32(s[0]), int32(s[1]), int32(s[2]), int32(s[3]), int32(s[4]), int32(s[5])) + 16) >> 5))
		}
	}
}

// shrink makes four pictures of half the size. The pictures are at different positions between the pixels.
//
// Parameters:
//   - dst, at, strideD: gets the pictures, the position of the first sample, and the distance between two rows.
//   - src, strideS: the picture and the distance between its rows.
//   - width, height: the size of the output.
func shrink[P sample](dst *planes[P], at, strideD int, src []P, strideS, width, height int) {
	mean := func(a, b, c, d P) P {
		return P(((uint32(a)+uint32(b)+1)>>1 + (uint32(c)+uint32(d)+1)>>1 + 1) >> 1)
	}
	for y := range height {
		s0, s1, s2 := src[2*y*strideS:][:2*width+1], src[(2*y+1)*strideS:][:2*width+1], src[(2*y+2)*strideS:][:2*width+1]
		start := at + y*strideD
		d0, d1, d2, d3 := dst[0][start:][:width], dst[1][start:][:width], dst[2][start:][:width], dst[3][start:][:width]
		for x := range d0 {
			a, b, c := s0[2*x:][:3], s1[2*x:][:3], s2[2*x:][:3]
			d0[x] = mean(a[0], b[0], a[1], b[1])
			d1[x] = mean(a[1], b[1], a[2], b[2])
			d2[x] = mean(b[0], c[0], b[1], c[1])
			d3[x] = mean(b[1], c[1], b[2], c[2])
		}
	}
}

// sumRow adds the sums of groups of samples in a row to the sums of the row above.
//
// Parameters:
//   - sums: the sums. The function writes the row at index stride and reads the row at index 0.
//   - pix: the row of samples.
//   - stride: the distance between two rows.
//   - size: the number of samples in a group.
func sumRow[P sample](sums []uint16, pix []P, stride, size int) {
	var v uint16
	for _, p := range pix[:size] {
		v += uint16(p)
	}
	for x := range stride - size {
		sums[stride+x] = v + sums[x]
		v += uint16(pix[x+size]) - uint16(pix[x])
	}
}

// sumColumns8 converts the sums of [sumRow] to the sums of 8x8 blocks.
//
// Parameters:
//   - sums: the sums. The first row is the output.
//   - stride: the distance between two rows.
func sumColumns8(sums []uint16, stride int) {
	for x := range stride - 8 {
		sums[x] = sums[x+8*stride] - sums[x]
	}
}

// sumColumns4 converts the sums of [sumRow] to the sums of 8x8 and 4x4 blocks.
//
// Parameters:
//   - sums8: the sums of rows with groups of four samples. The first row is the output for 8x8 blocks.
//   - sums4: gets the sums of 4x4 blocks.
//   - stride: the distance between two rows.
func sumColumns4(sums8, sums4 []uint16, stride int) {
	for x := range stride - 8 {
		sums4[x] = sums8[x+4*stride] - sums8[x]
	}
	for x := range stride - 8 {
		sums8[x] = sums8[x+8*stride] + sums8[x+8*stride+4] - sums8[x] - sums8[x+4]
	}
}

// These are the parts of a cost in the lookahead: the cost, and the lists that the block uses.
const (
	costShift = 14
	costMask  = 1<<costShift - 1
)

// propagateCosts estimates how much of the information in each macroblock comes from its references.
//
// Parameters:
//   - dst: gets the amounts.
//   - incoming: the amounts that later pictures get from the macroblocks.
//   - intra, inter: the costs of the macroblocks.
//   - scales: the inverse of the scale of the quantizer for each macroblock.
//   - factor: the factor for the duration of the picture.
func propagateCosts(dst []int16, incoming, intra, inter, scales []uint16, factor float32) {
	incoming, intra, inter, scales = incoming[:len(dst)], intra[:len(dst)], inter[:len(dst)], scales[:len(dst)]
	for i := range dst {
		intraCost := int32(intra[i])
		interCost := min(intraCost, int32(inter[i]&costMask))
		own := float32(intraCost * int32(scales[i]))
		amount := float32(incoming[i]) + float32(own*factor)
		part := float32(amount * float32(intraCost-interCost))
		if intraCost == 0 {
			// The division gives no number. The C version converts it to the smallest integer.
			dst[i] = 0
			continue
		}
		dst[i] = int16(min(int32(float32(part/float32(intraCost))+0.5), 32767))
	}
}

// packOffsets converts numbers to a format with 8 bits for the fraction.
//
// Parameters:
//   - dst: gets two bytes for each number.
//   - src: the numbers.
func packOffsets(dst []byte, src []float32) {
	for i, v := range src {
		binary.BigEndian.PutUint16(dst[2*i:], uint16(int16(int32(v*256))))
	}
}

// unpackOffsets is the inverse of [packOffsets].
//
// Parameters:
//   - dst: gets the numbers.
//   - src: the bytes.
func unpackOffsets(dst []float32, src []byte) {
	for i := range dst {
		dst[i] = float32(int16(binary.BigEndian.Uint16(src[2*i:]))) * (1.0 / 256)
	}
}
