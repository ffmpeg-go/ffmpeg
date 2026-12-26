// The intra predictions of the x264 encoder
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

// Ported to Go from common/predict.c in x264 core 165, commit b35605ac.

package x264

// predictFunc writes the prediction of a block from the samples around it.
//
// Parameters:
//   - p: the samples of the decoded macroblock. The first one is the sample above and to the left of the block. The distance
//     between two rows is outputStride.
type predictFunc[P sample] func(p []P)

// These are the positions of the block and of its neighbors in the parameter of a [predictFunc].
const (
	predictTop   = 1
	predictLeft  = outputStride
	predictBlock = outputStride + 1
)

// fill writes the same value to all samples of a block.
//
// Parameters:
//   - p: the samples. The first one is the first sample of the block.
//   - width, height: the size of the block.
//   - v: the value.
func fill[P sample](p []P, width, height int, v P) {
	for y := range height {
		row := p[y*outputStride:][:width]
		for x := range row {
			row[x] = v
		}
	}
}

// sumTop returns the sum of samples above a block.
//
// Parameters:
//   - p: refer to [predictFunc].
//   - from, count: the first sample and the number of samples.
func sumTop[P sample](p []P, from, count int) (sum int) {
	for _, v := range p[predictTop+from:][:count] {
		sum += int(v)
	}
	return sum
}

// sumLeft returns the sum of samples to the left of a block.
//
// Parameters:
//   - p: refer to [predictFunc].
//   - from, count: the first sample and the number of samples.
func sumLeft[P sample](p []P, from, count int) (sum int) {
	for y := range count {
		sum += int(p[predictLeft+(from+y)*outputStride])
	}
	return sum
}

// newVertical makes the prediction that copies the row above the block.
//
// Parameters:
//   - width, height: the size of the block.
func newVertical[P sample](width, height int) predictFunc[P] {
	return func(p []P) {
		top := p[predictTop:][:width]
		for y := range height {
			copy(p[predictBlock+y*outputStride:], top)
		}
	}
}

// newHorizontal makes the prediction that copies the column to the left of the block.
//
// Parameters:
//   - width, height: the size of the block.
func newHorizontal[P sample](width, height int) predictFunc[P] {
	return func(p []P) {
		for y := range height {
			fill(p[predictBlock+y*outputStride:], width, 1, p[predictLeft+y*outputStride])
		}
	}
}

// newMean makes the prediction with the mean value of the neighbors of a square block.
//
// Parameters:
//   - size: the number of columns and rows, 4 or 16.
//   - left, top: use the neighbors on this side. If both are false, the result is the middle value of a sample.
func newMean[P sample](size int, left, top bool) predictFunc[P] {
	return func(p []P) {
		sum, count := 0, 0
		if left {
			sum, count = sumLeft(p, 0, size), size
		}
		if top {
			sum, count = sum+sumTop(p, 0, size), count+size
		}
		mean := 1 << (depthOf[P]() - 1)
		if count > 0 {
			mean = (sum + count/2) / count
		}
		fill(p[predictBlock:], size, size, P(mean))
	}
}

// newPlane makes the prediction with a slope in the two directions.
//
// Parameters:
//   - width, height: the size of the block.
func newPlane[P sample](width, height int) predictFunc[P] {
	slope := func(size, sum int) int {
		if size == 16 {
			return (5*sum + 32) >> 6
		}
		return (17*sum + 16) >> 5
	}
	return func(p []P) {
		sumX, sumY := 0, 0
		for i := range width / 2 {
			sumX += (i + 1) * (int(p[predictTop+width/2+i]) - int(p[predictTop+width/2-2-i]))
		}
		for i := range height / 2 {
			sumY += (i + 1) * (int(p[predictLeft+(height/2+i)*outputStride]) - int(p[predictLeft+(height/2-2-i)*outputStride]))
		}
		stepX, stepY := slope(width, sumX), slope(height, sumY)
		start := 16*(int(p[predictLeft+(height-1)*outputStride])+int(p[width])) - (width/2-1)*stepX - (height/2-1)*stepY + 16
		for y := range height {
			row, v := p[predictBlock+y*outputStride:][:width], start+y*stepY
			for x := range row {
				row[x] = clipSample[P](v >> 5)
				v += stepX
			}
		}
	}
}

// newChromaMean makes the prediction with a mean value for each 4x4 block of the chroma.
//
// Parameters:
//   - height: the number of rows, 8 or 16.
//   - left, top: use the neighbors on this side.
func newChromaMean[P sample](height int, left, top bool) predictFunc[P] {
	return func(p []P) {
		var tops [2]int
		if top {
			tops = [2]int{sumTop(p, 0, 4), sumTop(p, 4, 4)}
		}
		for y := 0; y < height; y += 4 {
			side := 0
			if left {
				side = sumLeft(p, y, 4)
			}
			for x := range 2 {
				var v int
				switch {
				case !left && !top:
					v = 1 << (depthOf[P]() - 1)
				case !left, top && x == 1 && y == 0:
					v = (tops[x] + 2) >> 2
				case !top, x == 0 && y > 0:
					v = (side + 2) >> 2
				default:
					v = (tops[x] + side + 4) >> 3
				}
				fill(p[predictBlock+y*outputStride+4*x:], 4, 4, P(v))
			}
		}
	}
}

// mean2 returns the mean of two samples.
//
// Parameters:
//   - a, b: the samples.
func mean2[P sample](a, b P) P { return P((uint32(a) + uint32(b) + 1) >> 1) }

// mean3 returns the weighted mean of three samples.
//
// Parameters:
//   - a, b, c: the samples. The second one has two times the weight.
func mean3[P sample](a, b, c P) P { return P((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }

// The predictions with a direction use the neighbors of a block as one line. The line starts at the bottom of the left column,
// continues to the corner, and ends at the last sample of the row above the block.

// predictDirection writes the prediction of a 4x4 or 8x8 block along a direction.
//
// Parameters:
//   - dst: gets the block. The distance between two rows is outputStride.
//   - line: the neighbors.
//   - corner: the index of the corner in the line.
//   - size: the number of columns and rows.
//   - mode: the direction.
func predictDirection[P sample](dst, line []P, corner, size, mode int) {
	switch mode {
	case predictDDL:
		top := line[corner+1:][:2*size]
		for y := range size {
			for x := range size {
				i := x + y
				dst[y*outputStride+x] = mean3(top[i], top[i+1], top[min(i+2, 2*size-1)])
			}
		}
	case predictDDR:
		for y := range size {
			for x := range size {
				i := corner + x - y
				dst[y*outputStride+x] = mean3(line[i-1], line[i], line[i+1])
			}
		}
	case predictVR:
		for y := range size {
			for x := range size {
				i := corner + x - y>>1
				switch d := 2*x - y; {
				case d < 0:
					i = corner + 1 + d
					dst[y*outputStride+x] = mean3(line[i-1], line[i], line[i+1])
				case d&1 == 0:
					dst[y*outputStride+x] = mean2(line[i], line[i+1])
				default:
					dst[y*outputStride+x] = mean3(line[i-1], line[i], line[i+1])
				}
			}
		}
	case predictHD:
		for y := range size {
			for x := range size {
				i := corner - y + x>>1
				switch d := 2*y - x; {
				case d < 0:
					i = corner - 1 - d
					dst[y*outputStride+x] = mean3(line[i-1], line[i], line[i+1])
				case d&1 == 0:
					dst[y*outputStride+x] = mean2(line[i-1], line[i])
				default:
					dst[y*outputStride+x] = mean3(line[i-1], line[i], line[i+1])
				}
			}
		}
	case predictVL:
		for y := range size {
			for x := range size {
				i := corner + 1 + x + y>>1
				if y&1 == 0 {
					dst[y*outputStride+x] = mean2(line[i], line[i+1])
				} else {
					dst[y*outputStride+x] = mean3(line[i], line[i+1], line[i+2])
				}
			}
		}
	case predictHU:
		for y := range size {
			for x := range size {
				// The last sample of the column has no sample below it.
				i := corner - 1 - y - x>>1
				last := corner - size
				if x&1 == 0 {
					dst[y*outputStride+x] = mean2(line[max(i, last)], line[max(i-1, last)])
				} else {
					dst[y*outputStride+x] = mean3(line[max(i, last)], line[max(i-1, last)], line[max(i-2, last)])
				}
			}
		}
	}
}

// newDirection4 makes the prediction of a 4x4 block along a direction.
//
// Parameters:
//   - mode: the direction.
func newDirection4[P sample](mode int) predictFunc[P] {
	return func(p []P) {
		var line [4 + 1 + 8]P
		for y := range 4 {
			line[3-y] = p[predictLeft+y*outputStride]
		}
		copy(line[4:], p[:9])
		predictDirection(p[predictBlock:], line[:], 4, 4, mode)
	}
}

// edges8 has the filtered neighbors of an 8x8 block. The left column is at the indexes 14 to 7, the corner is at index 15, and
// the row above the block starts at index 16.
type edges8[P sample] [36]P

// filterEdges filters the neighbors of an 8x8 block.
//
// Parameters:
//   - p: refer to [predictFunc].
//   - edges: gets the filtered samples.
//   - neighbors: the neighbors that are available.
//   - filters: the neighbors that the function calculates.
func filterEdges[P sample](p []P, edges *edges8[P], neighbors, filters uint) {
	top := p[predictTop:]
	left := func(y int) P { return p[predictLeft+y*outputStride] }
	if filters&hasLeft != 0 {
		edges[15] = mean3(top[0], p[0], left(0))
		edges[14] = mean3(pick(neighbors&hasTopLeft != 0, p[0], left(0)), left(0), left(1))
		for y := 1; y < 7; y++ {
			edges[14-y] = mean3(left(y-1), left(y), left(y+1))
		}
		edges[7] = mean3(left(6), left(7), left(7))
		edges[6] = edges[7]
	}
	if filters&hasTop != 0 {
		edges[16] = mean3(pick(neighbors&hasTopLeft != 0, p[0], top[0]), top[0], top[1])
		for x := 1; x < 7; x++ {
			edges[16+x] = mean3(top[x-1], top[x], top[x+1])
		}
		hasMore := neighbors&hasTopRight != 0
		edges[23] = mean3(top[6], top[7], pick(hasMore, top[8], top[7]))
		if filters&hasTopRight == 0 {
			return
		}
		if !hasMore {
			for x := 24; x <= 32; x++ {
				edges[x] = top[7]
			}
			return
		}
		for x := 8; x < 15; x++ {
			edges[16+x] = mean3(top[x-1], top[x], top[x+1])
		}
		edges[31] = mean3(top[14], top[15], top[15])
		edges[32] = edges[31]
	}
}

// predict8x8 writes the prediction of an 8x8 block.
//
// Parameters:
//   - dst: gets the block. The distance between two rows is outputStride.
//   - edges: the filtered neighbors.
//   - mode: the mode.
func predict8x8[P sample](dst []P, edges *edges8[P], mode int) {
	sum := func(part []P) (sum int) {
		for _, v := range part {
			sum += int(v)
		}
		return sum
	}
	switch mode {
	case predictV:
		for y := range 8 {
			copy(dst[y*outputStride:], edges[16:24])
		}
	case predictH:
		for y := range 8 {
			fill(dst[y*outputStride:], 8, 1, edges[14-y])
		}
	case predictDC:
		fill(dst, 8, 8, P((sum(edges[7:15])+sum(edges[16:24])+8)>>4))
	case predictDCLeft:
		fill(dst, 8, 8, P((sum(edges[7:15])+4)>>3))
	case predictDCTop:
		fill(dst, 8, 8, P((sum(edges[16:24])+4)>>3))
	case predictDC128:
		fill(dst, 8, 8, P(1<<(depthOf[P]()-1)))
	default:
		predictDirection(dst, edges[:32], 15, 8, mode)
	}
}

// newPredictions16 returns the predictions of a 16x16 block.
func newPredictions16[P sample]() [7]predictFunc[P] {
	return [7]predictFunc[P]{
		predict16V: newVertical[P](16, 16), predict16H: newHorizontal[P](16, 16),
		predict16DC: newMean[P](16, true, true), predict16Plane: newPlane[P](16, 16),
		predict16DCLeft: newMean[P](16, true, false), predict16DCTop: newMean[P](16, false, true),
		predict16DC128: newMean[P](16, false, false),
	}
}

// newPredictionsChroma returns the predictions of a chroma block with 8 columns.
//
// Parameters:
//   - height: the number of rows.
func newPredictionsChroma[P sample](height int) [7]predictFunc[P] {
	return [7]predictFunc[P]{
		predictChromaV: newVertical[P](8, height), predictChromaH: newHorizontal[P](8, height),
		predictChromaDC: newChromaMean[P](height, true, true), predictChromaPlane: newPlane[P](8, height),
		predictChromaDCLeft: newChromaMean[P](height, true, false), predictChromaDCTop: newChromaMean[P](height, false, true),
		predictChromaDC128: newChromaMean[P](height, false, false),
	}
}

// newPredictions4 returns the predictions of a 4x4 block.
func newPredictions4[P sample]() (list [12]predictFunc[P]) {
	list = [12]predictFunc[P]{
		predictV: newVertical[P](4, 4), predictH: newHorizontal[P](4, 4), predictDC: newMean[P](4, true, true),
		predictDCLeft: newMean[P](4, true, false), predictDCTop: newMean[P](4, false, true),
		predictDC128: newMean[P](4, false, false),
	}
	for mode := predictDDL; mode <= predictHU; mode++ {
		list[mode] = newDirection4[P](mode)
	}
	return list
}
