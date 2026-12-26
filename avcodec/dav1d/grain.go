// dav1d, film grain
// Copyright © 2018, Niklas Haas
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/fg_apply_tmpl.c and src/filmgrain_tmpl.c in dav1d 1.6.0.

package dav1d

// The film grain is noise that the decoder adds to the pictures for the user. The decoder makes a pattern of noise from the
// parameters. Then it adds a different part of the pattern to each block of 32x32 luma samples.
const (
	grainWidth  = 82
	grainHeight = 73
	grainBlock  = 32
	grainMargin = 3 // The noise of a sample depends on 3 samples on each side.
)

// grainPattern is the noise for one plane.
type grainPattern [grainHeight][grainWidth]int16

// grainRandom makes random numbers.
type grainRandom uint32

// bits returns a random number.
//
// Parameters:
//   - n: the number of bits.
func (r *grainRandom) bits(n uint) int {
	v := *r
	bit := (v ^ v>>1 ^ v>>3 ^ v>>12) & 1
	*r = v>>1 | bit<<15
	return int(*r>>(16-n)) & (1<<n - 1)
}

// isOn tells if the grain changes a picture.
func (g *grainData) isOn() bool {
	return len(g.lumaPoints)+len(g.chromaPoints[0])+len(g.chromaPoints[1]) > 0 || g.limited && g.fromLuma
}

// rounded divides a number by a power of two and returns the nearest integer.
//
// Parameters:
//   - v: the number.
//   - shift: the logarithm of the divisor.
func rounded(v int32, shift uint) int32 { return (v + 1<<shift>>1) >> shift }

// grainMaker adds the film grain to a picture.
type grainMaker struct {
	*grainData
	depth          uint
	low, high      int32 // The limits of the noise.
	smallX, smallY uint
	patterns       [3]grainPattern
	strengths      [3][]uint8 // The strength of the noise for each value of a sample.
}

// newGrainMaker makes the noise for a picture.
//
// Parameters:
//   - g: the parameters.
//   - s: the sequence header.
func newGrainMaker(g *grainData, s *sequenceHeader) *grainMaker {
	middle := int32(1) << uint(s.depth-1)
	m := &grainMaker{
		grainData: g, depth: uint(s.depth), low: -middle, high: middle - 1, smallX: uint(number(s.smallX)), smallY: uint(number(s.smallY)),
	}
	m.makePattern(0)
	m.strengths[0] = m.strengthsOf(g.lumaPoints)
	if s.monochrome {
		return m
	}
	for i, points := range g.chromaPoints {
		if len(points) > 0 || g.fromLuma {
			m.makePattern(1 + i)
		}
		if m.strengths[1+i] = m.strengths[0]; !g.fromLuma {
			m.strengths[1+i] = m.strengthsOf(points)
		}
	}
	return m
}

// makePattern makes the noise for a plane.
//
// Parameters:
//   - plane: the plane.
func (m *grainMaker) makePattern(plane int) {
	seeds := [3]grainRandom{0, 0xb524, 0x49d8}
	random := grainRandom(m.seed) ^ seeds[plane]
	width, height, factors := grainWidth, grainHeight, m.lumaFactors[:]
	if plane > 0 {
		factors = m.chromaFactors[plane-1][:]
		width, height = grainWidth-38*int(m.smallX), grainHeight-35*int(m.smallY)
	}
	pattern := &m.patterns[plane]
	shift := 12 - m.depth + uint(m.grainShift)
	for y := range height {
		for x := range width {
			pattern[y][x] = int16(rounded(int32(gaussianValues[random.bits(11)]), shift))
		}
	}
	for y := grainMargin; y < height; y++ {
		for x := grainMargin; x < width-grainMargin; x++ {
			sum, next := int32(0), 0
			for i := y - m.lag; i <= y; i++ {
				end := x + m.lag + 1
				if i == y {
					end = x
				}
				for _, v := range pattern[i][x-m.lag : end] {
					sum += int32(factors[next]) * int32(v)
					next++
				}
			}
			if plane > 0 && len(m.lumaPoints) > 0 {
				sum += int32(factors[next]) * m.lumaNoise(x, y)
			}
			pattern[y][x] = int16(clip(int32(pattern[y][x])+rounded(sum, m.factorShift), m.low, m.high))
		}
	}
}

// lumaNoise returns the mean of the luma noise for a sample of chroma.
//
// Parameters:
//   - x, y: the position in the pattern for chroma.
func (m *grainMaker) lumaNoise(x, y int) int32 {
	x, y = (x-grainMargin)<<m.smallX+grainMargin, (y-grainMargin)<<m.smallY+grainMargin
	sum := int32(0)
	for i := range 1 << m.smallY {
		for k := range 1 << m.smallX {
			sum += int32(m.patterns[0][y+i][x+k])
		}
	}
	return rounded(sum, m.smallX+m.smallY)
}

// strengthsOf returns the strength of the noise for each value of a sample.
//
// Parameters:
//   - points: the points of the function. The function is linear between them.
func (m *grainMaker) strengthsOf(points [][2]uint8) []uint8 {
	list := make([]uint8, 1<<m.depth)
	if len(points) == 0 {
		return list
	}
	extra := m.depth - 8
	last := points[len(points)-1]
	fill(list[:int(points[0][0])<<extra], points[0][1])
	fill(list[int(last[0])<<extra:], last[1])
	for i, from := range points[:len(points)-1] {
		to := points[i+1]
		length := int(to[0]) - int(from[0])
		delta := (int(to[1]) - int(from[1])) * ((0x10000 + length>>1) / length)
		for x := range length {
			list[(int(from[0])+x)<<extra] = uint8(int(from[1]) + (0x8000+x*delta)>>16)
		}
	}
	// Interpolate the values that have more than 8 bits.
	for v := int(points[0][0]) << extra; v < int(last[0])<<extra; v += 1 << extra {
		change := int(list[v+1<<extra]) - int(list[v])
		for i := 1; i < 1<<extra; i++ {
			list[v+i] = uint8(int(list[v]) + (1<<extra>>1+i*change)>>extra)
		}
	}
	return list
}

// addGrain returns a new picture with film grain.
//
// Parameters:
//   - p: the picture.
//   - parallel: true if the function can use more than one goroutine.
func (p *picture) addGrain(parallel bool) *picture {
	q := newPicture(p.sequence, p.header, p.width)
	m := newGrainMaker(&p.header.grain.grainData, p.sequence)
	row := func(row int) {
		if p.sequence.depth == 8 {
			addGrainRow[uint8](m, p, q, row)
		} else {
			addGrainRow[uint16](m, p, q, row)
		}
	}
	rows := (p.height + grainBlock - 1) / grainBlock
	if parallel {
		inParallel(rows, row)
	} else {
		for i := range rows {
			row(i)
		}
	}
	return q
}

// grainOffset is the position of a block in the pattern.
type grainOffset struct{ x, y int }

// offset returns a random position in the pattern.
//
// Parameters:
//   - r: the random numbers.
//   - smallX, smallY: 1 if the plane has half of the samples in this direction.
func (r *grainRandom) offset(smallX, smallY uint) grainOffset {
	v := r.bits(8)
	return grainOffset{grainMargin + 2>>smallX*(3+v>>4), grainMargin + 2>>smallY*(3+v&15)}
}

// The weights of the noise of the last block and of this block, where the blocks overlap. The first index is 1 if the plane has half of
// the samples.
var grainWeights = [2][2][2]int32{{{27, 17}, {17, 27}}, {{23, 22}}}

// addGrainRow makes 32 rows of luma samples and the related samples for chroma.
//
// Parameters:
//   - m: the noise.
//   - p, q: the source and the result.
//   - row: the number of the row of blocks.
func addGrainRow[P sample](m *grainMaker, p, q *picture, row int) {
	from, to := samplesOf[P](&p.samples), samplesOf[P](&q.samples)
	for plane := range p.planes {
		smallX, smallY := uint(0), uint(0)
		hasGrain := len(m.lumaPoints) > 0
		if plane > 0 {
			smallX, smallY, hasGrain = m.smallX, m.smallY, len(m.chromaPoints[plane-1]) > 0 || m.fromLuma
		}
		width, height := p.planeSize(plane)
		stride := p.strides[plane]
		start := row * grainBlock >> smallY
		rows := min(grainBlock>>smallY, height-start)
		if !hasGrain {
			for y := start; y < start+rows; y++ {
				copy(to[plane][y*stride:][:width], from[plane][y*stride:])
			}
			continue
		}
		// The noise of a block overlaps the noise of the block above.
		var randoms [2]grainRandom
		for i := range randoms {
			n := row - i
			randoms[i] = grainRandom(m.seed) ^ grainRandom((n*37+178)&0xff<<8) ^ grainRandom((n*173+105)&0xff)
		}
		var offsets [2][2]grainOffset // The first index is 1 for the block at the left, and the second index is 1 for the block above.
		b := grainBlockOf[P]{grainMaker: m, plane: plane, smallX: smallX, smallY: smallY, lumaWidth: p.width, kernels: kernelsFor[P]()}
		b.setLimits(p.sequence)
		for x := 0; x < width; x += grainBlock >> smallX {
			offsets[1] = offsets[0]
			for i := range randoms {
				offsets[0][i] = randoms[i].offset(smallX, smallY)
			}
			b.makeNoise(&offsets, m.overlap && x > 0, m.overlap && row > 0)
			b.x, b.width = x, min(grainBlock>>smallX, width-x)
			for y := range rows {
				at := (start+y)*stride + x
				var luma []P
				if plane > 0 {
					luma = from[0][(start+y)<<smallY*p.strides[0]:]
				}
				b.addRow(to[plane][at:], from[plane][at:], luma, &b.noise[y])
			}
		}
	}
}

// grainBlockOf has the noise for a block.
type grainBlockOf[P sample] struct {
	*grainMaker
	plane          int
	smallX, smallY uint
	lumaWidth      int
	x, width       int
	least, most    int32
	noise          [grainBlock][grainBlock]int16
	indexes        [grainBlock]int32 // The positions in the list of strengths for a row.
	scales         [grainBlock]int16 // The strengths for a row.
	kernels        *kernels[P]
}

// setLimits finds the limits for the samples of the result.
//
// Parameters:
//   - s: the sequence header.
func (b *grainBlockOf[P]) setLimits(s *sequenceHeader) {
	extra := b.depth - 8
	b.least, b.most = 0, 1<<b.depth-1
	if b.limited {
		b.least, b.most = 16<<extra, 235<<extra
		if b.plane > 0 && s.matrix != matrixRGB {
			b.most = 240 << extra
		}
	}
}

// makeNoise copies the noise for a block from the pattern, and mixes it with the noise of the adjacent blocks.
//
// Parameters:
//   - offsets: the positions of the blocks. Refer to addGrainRow.
//   - overlapsLeft, overlapsAbove: true if the noise of the adjacent block has an effect.
func (b *grainBlockOf[P]) makeNoise(offsets *[2][2]grainOffset, overlapsLeft, overlapsAbove bool) {
	pattern := &b.patterns[b.plane]
	sizeX, sizeY := grainBlock>>b.smallX, grainBlock>>b.smallY
	// at returns the noise from the block with the specified indexes in offsets.
	at := func(left, above, x, y int) int32 {
		o := &offsets[left][above]
		return int32(pattern[o.y+y+sizeY*above][o.x+x+sizeX*left])
	}
	mix := func(old, v int32, weights *[2]int32) int32 {
		return clip(rounded(old*weights[0]+v*weights[1], 5), b.low, b.high)
	}
	// row returns the noise of a row of blocks.
	row := func(above, x, y int) int32 {
		v := at(0, above, x, y)
		if overlapsLeft && x < 2>>b.smallX {
			v = mix(at(1, above, x, y), v, &grainWeights[b.smallX][x])
		}
		return v
	}
	for y := range sizeY {
		o := &offsets[0][0]
		copy(b.noise[y][:sizeX], pattern[o.y+y][o.x:])
		for x := range sizeX {
			isAbove := overlapsAbove && y < 2>>b.smallY
			if !isAbove && x >= 2 {
				break
			}
			v := row(0, x, y)
			if isAbove {
				v = mix(row(1, x, y), v, &grainWeights[b.smallY][y])
			}
			b.noise[y][x] = int16(v)
		}
	}
}

// addRow adds the noise to a row of a block.
//
// Parameters:
//   - dst: the result.
//   - src: the samples.
//   - luma: the row of luma samples, for a plane with chroma.
//   - noise: the noise.
func (b *grainBlockOf[P]) addRow(dst, src, luma []P, noise *[grainBlock]int16) {
	strengths := b.strengths[b.plane]
	if b.plane == 0 {
		for x, v := range src[:b.width] {
			b.scales[x] = int16(strengths[v])
		}
	} else {
		b.kernels.findIndexes(b, src, luma)
		for x, index := range b.indexes[:b.width] {
			b.scales[x] = int16(strengths[index])
		}
	}
	b.kernels.addNoise(b, dst, src, noise)
}

// findIndexes calculates the positions in the list of strengths for a row of samples of chroma.
//
// Parameters:
//   - b: the block. It receives the positions.
//   - src: the samples.
//   - luma: the row of luma samples.
func findIndexes[P sample](b *grainBlockOf[P], src, luma []P) {
	most, i := int32(1)<<b.depth-1, b.plane-1
	for x, v := range src[:b.width] {
		at := (b.x + x) << b.smallX
		index := int32(luma[at])
		if b.smallX != 0 {
			index = (index + int32(luma[min(at+1, b.lumaWidth-1)]) + 1) >> 1
		}
		if !b.fromLuma {
			index = clip((index*int32(b.chromaLumaGain[i])+int32(v)*int32(b.chromaGain[i]))>>6+int32(b.chromaOffset[i])<<(b.depth-8), 0, most)
		}
		b.indexes[x] = index
	}
}

// addNoise adds the noise to a row of samples.
//
// Parameters:
//   - b: the block. It has the strength of the noise for each sample.
//   - dst: the result.
//   - src: the samples.
//   - noise: the noise.
func addNoise[P sample](b *grainBlockOf[P], dst, src []P, noise *[grainBlock]int16) {
	for x, v := range src[:b.width] {
		dst[x] = P(clip(int32(v)+rounded(int32(b.scales[x])*int32(noise[x]), uint(b.scaleShift)), b.least, b.most))
	}
}
