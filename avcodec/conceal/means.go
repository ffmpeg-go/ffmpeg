// Samples of damaged macroblocks without motion
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/error_resilience.c in FFmpeg 9.1.

package conceal

// guessMeans fills the damaged macroblocks without motion. Each block gets one value, from the nearest correct blocks in
// the four directions.
//
// Parameters:
//   - plane: the number of the plane.
func (r *repairer[P]) guessMeans(plane int) {
	p := &r.picture.Planes[plane]
	width, height := r.width*p.Columns, r.height*p.Rows
	at := func(x, y int) int { return x/p.Columns + y/p.Rows*r.width }
	isLost := make([]bool, width*height)
	// The mean values have three more bits than the samples.
	means := make([]int32, width*height)
	codec, isPartCodec := r.codec.(PartCodec)
	needsPaint := false
	for y := range height {
		for x := range width {
			mb := at(x, y)
			i, isIntra := y*width+x, r.codec.IsIntra(mb)
			if isPartCodec && r.Partitioned && isIntra {
				means[i] = codec.Mean(plane, i)
			} else {
				means[i] = p.mean(x, y)
			}
			isLost[i] = isIntra && r.isDamaged(mb, Means)
			needsPaint = needsPaint || isIntra && r.isDamaged(mb, Texture)
		}
	}
	if !needsPaint {
		return
	}

	middle := int32(r.picture.Most+1) / 2 * blockSize
	sums, weights := make([]int64, len(means)), make([]int64, len(means))
	add := func(first, step, count int) { addNearest(sums, weights, means, isLost, middle, first, step, count) }
	for y := range height {
		add(y*width, 1, width)
		add((y+1)*width-1, -1, width)
	}
	for x := range width {
		add(x, width, height)
		add((height-1)*width+x, -width, height)
	}
	for i := range means {
		if isLost[i] {
			means[i] = int32((sums[i] + weights[i]/2) / weights[i])
		}
	}
	if plane == 0 {
		for y := 1; y < height-1; y++ {
			sharpen(means, y*width, 1, width)
		}
		for x := 1; x < width-1; x++ {
			sharpen(means, x, width, height)
		}
	}
	for y := range height {
		for x := range width {
			if i, mb := y*width+x, at(x, y); r.codec.IsIntra(mb) && r.isDamaged(mb, Texture) {
				p.fill(x, y, P(min(max(int(means[i]), 0), r.picture.Most*blockSize)/blockSize))
			}
		}
	}
}

// mean returns the mean value of a block, with three more bits.
//
// Parameters:
//   - x, y: the position of the block.
func (p *Plane[P]) mean(x, y int) int32 {
	sum := int32(0)
	for row := range blockSize {
		for _, v := range p.Pix[p.start(x, y)+row*p.Stride:][:blockSize] {
			sum += int32(v)
		}
	}
	return (sum + 4) >> 3
}

// fill writes one value to a block.
//
// Parameters:
//   - x, y: the position of the block.
//   - value: the value.
func (p *Plane[P]) fill(x, y int, value P) {
	for row := range blockSize {
		pix := p.Pix[p.start(x, y)+row*p.Stride:][:blockSize]
		for i := range pix {
			pix[i] = value
		}
	}
}

// farAway is the distance to a correct block if there is none.
const farAway = 9999

// addNearest goes along a line of blocks. It adds the last correct value to the sum of each block. The weight of the value
// is smaller for a larger distance.
//
// Parameters:
//   - sums, weights: the sums for each block. The function changes them.
//   - means: the value of each block.
//   - isLost: shows the blocks that have no correct value.
//   - value: the value at the start of the line.
//   - first, step, count: the positions of the blocks.
func addNearest(sums, weights []int64, means []int32, isLost []bool, value int32, first, step, count int) {
	distance, found := farAway, false
	for i := first; count > 0; i, count = i+step, count-1 {
		if !isLost[i] {
			value, distance, found = means[i], 0, true
			continue
		}
		if found {
			distance++
		}
		weight := int64(1<<28) / int64(distance)
		sums[i] += weight * int64(value)
		weights[i] += weight
	}
}

// sharpen makes the differences between the blocks of a line larger. This compensates for the calculation of the means.
//
// Parameters:
//   - means: the value of each block.
//   - first, step, count: the positions of the blocks. The first and the last one do not change.
func sharpen(means []int32, first, step, count int) {
	previous := means[first]
	for range count - 2 {
		first += step
		old := means[first]
		// The factor is 1/6 in units of 1/65536.
		means[first] = int32((int64(8*old-previous-means[first+step])*10923 + 32768) >> 16)
		previous = old
	}
}

// smooth decreases the differences at the edges between the blocks.
//
// Parameters:
//   - p: the plane.
//   - below: use the edge between a block and the one below it. If not, use the edge at the right side of a block.
func (r *repairer[P]) smooth(p *Plane[P], below bool) {
	columns, rows := r.width*p.Columns, r.height*p.Rows
	right, down := 1, 0
	across, along := 1, p.Stride
	if below {
		right, down, across, along = 0, 1, p.Stride, 1
	}
	// describe returns the state and the vector of the macroblock that contains a block.
	describe := func(x, y int) (isDamaged, intra bool, v Vector) {
		mb := x/p.Columns + y/p.Rows*r.width
		v, _ = r.codec.Motion(mb, x%p.Columns+y%p.Rows*2)
		return r.isDamaged(mb, Everything), r.codec.IsIntra(mb), v
	}
	for y := range rows - down {
		for x := range columns - right {
			damagedA, intraA, a := describe(x, y)
			damagedB, intraB, b := describe(x+right, y+down)
			if !damagedA && !damagedB {
				continue
			}
			// FFmpeg has the sum of the vertical vectors here, not the difference.
			if !intraA && !intraB && absolute(a.X-b.X)+absolute(a.Y+b.Y) < 2 {
				continue
			}
			at := p.start(x+right, y+down)
			for i := range blockSize {
				r.smoothLine(p.Pix, at+i*along, across, damagedA, damagedB)
			}
		}
	}
}

// smoothLine changes the four samples at each side of an edge.
//
// Parameters:
//   - pix: the plane.
//   - at: the position of the first sample after the edge.
//   - step: the distance between two samples of the line.
//   - before, after: tell if the function can change the samples before and after the edge.
func (r *repairer[P]) smoothLine(pix []P, at, step int, before, after bool) {
	value := func(i int) int { return int(pix[at+i*step]) }
	change := value(0) - value(-1)
	size := absolute(change) - (absolute(value(-1)-value(-2))+absolute(value(1)-value(0))+1)>>1
	if size <= 0 {
		return
	}
	if change < 0 {
		size = -size
	}
	if !before || !after {
		size = size * 16 / 9
	}
	for i := range 4 {
		part := size * (7 - 2*i) >> 4
		if before {
			pix[at-(i+1)*step] = P(min(max(value(-i-1)+part, 0), r.picture.Most))
		}
		if after {
			pix[at+i*step] = P(min(max(value(i)-part, 0), r.picture.Most))
		}
	}
}
