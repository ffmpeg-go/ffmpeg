// dav1d, samples of the blocks with motion
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/recon_tmpl.c in dav1d 1.6.0.

package dav1d

// area is a part of a plane of a reference.
type area struct {
	left, right, bottom int // The first column, and the columns and rows after the end.
}

// source returns a block of a reference. If a part of the block is outside the area, the function repeats the samples at the edge.
//
// Parameters:
//   - reference: the reference. The function waits until the necessary rows are complete.
//   - plane: the plane.
//   - x, y: the position of the block in samples.
//   - width, height: the size of the block in samples.
//   - a: the available part of the plane.
func (p *samplePainter[P]) source(reference *picture, plane, x, y, width, height int, a area) (pix []P, stride int) {
	pix, stride = samplesOf[P](&reference.samples)[plane], reference.strides[plane]
	if reference != p.picture {
		_, smallY := p.small(plane)
		reference.rows.Wait(min(clip(y+height, 1, a.bottom)<<smallY, reference.height))
	}
	if x >= a.left && y >= 0 && x+width <= a.right && y+height <= a.bottom {
		return pix[y*stride+x:], stride
	}
	before := clip(a.left-x, 0, width-1)
	after := clip(x+width-a.right, 0, width-1)
	for i := range height {
		from := clip(y+i, 0, a.bottom-1)*stride + clip(x, a.left, a.right-1)
		row := p.outside[i*outsideStride:][:width]
		visible := row[before : width-after]
		copy(visible, pix[from:])
		fill(row[:before], visible[0])
		fill(row[width-after:], visible[len(visible)-1])
	}
	return p.outside[:], outsideStride
}

// predictBlock makes the prediction of a block from one reference.
//
// Parameters:
//   - plane: the plane.
//   - x, y: the position in units of 4 luma samples.
//   - width, height: the size in samples of the plane.
//   - v: the vector.
//   - reference: the index of the reference, or -1 for the current frame.
//   - filter: the pair of filters.
//   - to: receives the samples.
func (p *samplePainter[P]) predictBlock(plane, x, y, width, height int, v vector, reference int8, filter uint8, to target[P]) {
	smallX, smallY := p.small(plane)
	x, y = 4*x>>smallX, 4*y>>smallY
	kinds := &filterParts[filter]
	picture, a := p.picture, area{4 * p.columns.start >> smallX, 4 * p.columns.end >> smallX, 4 * p.rows.end >> smallY}
	if reference >= 0 {
		picture = p.references[reference]
		a.left = 0
		a.right, a.bottom = picture.planeSize(plane)
		if scales := &p.scales[reference]; *scales != [2]scaling{} {
			p.predictScaled(plane, x<<4+int(v.x)<<(1-smallX), y<<4+int(v.y)<<(1-smallY), width, height, reference, kinds, a, to)
			return
		}
	}
	s := &p.interpolation // The memory for a local variable would be slow, because the compiler does not know the called function.
	*s = interpolation[P]{width: width, height: height, most: p.most}
	x, y = x+int(v.x)>>(3+smallX), y+int(v.y)>>(3+smallY)
	if position := int(v.x) << (1 - smallX) & 15; position != 0 {
		s.across = tapsFor(kinds[1], width, position)
		x, width = x-3, width+7
	}
	if position := int(v.y) << (1 - smallY) & 15; position != 0 {
		s.down = tapsFor(kinds[0], height, position)
		y, height = y-3, height+7
	}
	s.src, s.stride = p.source(picture, plane, x, y, width, height, a)
	if to.prepared != nil {
		p.kernels.prepare(to.prepared, s, &p.middle)
	} else {
		p.kernels.interpolate(to.pix, to.stride, s, &p.middle)
	}
}

// predictScaled makes the prediction of a block from a reference with a different size.
//
// Parameters:
//   - plane: the plane.
//   - x, y: the position in units of 1/16 sample. It includes the vector.
//   - width, height: the size in samples.
//   - reference: the index of the reference.
//   - kinds: the vertical and the horizontal filter.
//   - a: the available part of the reference.
//   - to: receives the samples.
func (p *samplePainter[P]) predictScaled(plane, x, y, width, height int, reference int8, kinds *[2]uint8, a area, to target[P]) {
	scales := &p.scales[reference]
	x, y = scales[0].position(x), scales[1].position(y)
	s := scaledBlock[P]{
		width: width, height: height, x: x & 0x3ff, y: y & 0x3ff, stepX: scales[0].step, stepY: scales[1].step,
		across: kinds[1], down: kinds[0], most: p.most,
	}
	left, top := x>>10, y>>10
	right, bottom := (x+(width-1)*s.stepX)>>10+1, (y+(height-1)*s.stepY)>>10+1
	s.src, s.stride = p.source(p.references[reference], plane, left-3, top-3, right-left+7, bottom-top+7, a)
	p.scale(&s, to)
}

// predictWarp makes the prediction of a block with a warped motion.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
//   - w: the motion.
//   - reference: the index of the reference.
//   - to: receives the samples.
func (p *samplePainter[P]) predictWarp(b *block, plane int, w *warp, reference int8, to target[P]) {
	smallX, smallY := p.small(plane)
	extent := &blockExtents[b.size]
	width, height := 4*int(extent.width)>>smallX, 4*int(extent.height)>>smallY
	picture := p.references[reference]
	var a area
	a.right, a.bottom = picture.planeSize(plane)
	m := &w.matrix
	prepared := to.prepared
	if prepared != nil {
		to.stride = width
	}
	for y := 0; y < height; y += 8 {
		middleY := int64(4*int(b.y) + (y+4)<<smallY)
		for x := 0; x < width; x += 8 {
			middleX := int64(4*int(b.x) + (x+4)<<smallX)
			atX := (int64(m[2])*middleX + int64(m[3])*middleY + int64(m[0])) >> smallX
			atY := (int64(m[4])*middleX + int64(m[5])*middleY + int64(m[1])) >> smallY
			s := warpBlock[P]{
				shear: &w.shear, most: p.most,
				x: (int32(atX&0xffff) - 4*int32(w.shear[0]) - 7*int32(w.shear[1])) &^ 0x3f,
				y: (int32(atY&0xffff) - 4*int32(w.shear[2]) - 4*int32(w.shear[3])) &^ 0x3f,
			}
			s.src, s.stride = p.source(picture, plane, int(atX>>16)-7, int(atY>>16)-7, 15, 15, a)
			block := to
			if prepared != nil {
				block.prepared = prepared[y*width+x:]
			} else {
				block.pix = to.pix[y*to.stride+x:]
			}
			p.warp8(&s, block)
		}
	}
}

// predictInter makes the prediction of a block with motion.
//
// Parameters:
//   - b: the block.
func (p *samplePainter[P]) predictInter(b *block) {
	planes := 1
	if b.hasChroma {
		planes = 3
	}
	switch {
	case p.header.isIntra():
		for plane := range planes {
			p.predictPlane(b, plane, nil, -1, filterLinear)
		}
	case b.mix != mixNone:
		p.predictPair(b, planes)
	default:
		p.predictSingle(b, planes)
	}
}

// chromaBlock describes the part of a plane that belongs to a block.
type chromaBlock struct {
	x, y          int // The position in units of 4 luma samples.
	width, height int // The size in samples of the plane.
}

// partOf returns the part of a plane that belongs to a block. Small blocks share a part of the planes for chroma.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
func (p *samplePainter[P]) partOf(b *block, plane int) chromaBlock {
	smallX, smallY := p.small(plane)
	extent := &blockExtents[b.size]
	c := chromaBlock{x: int(b.x), y: int(b.y), width: max(4*int(extent.width)>>smallX, 4), height: max(4*int(extent.height)>>smallY, 4)}
	c.x, c.y = c.x>>smallX<<smallX, c.y>>smallY<<smallY
	return c
}

// to returns the position of a part.
//
// Parameters:
//   - plane: the plane.
//   - c: the part.
func (p *samplePainter[P]) to(plane int, c *chromaBlock) target[P] {
	smallX, smallY := p.small(plane)
	return p.at(plane, c.x>>smallX, c.y>>smallY)
}

// predictPlane makes the prediction of one plane of a block with one reference.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
//   - w: the warped motion, or nil.
//   - reference: the index of the reference, or -1 for the current frame.
//   - filter: the pair of filters.
func (p *samplePainter[P]) predictPlane(b *block, plane int, w *warp, reference int8, filter uint8) {
	c := p.partOf(b, plane)
	to := p.to(plane, &c)
	if w != nil && min(c.width, c.height) > 4 {
		p.predictWarp(b, plane, w, reference, to)
	} else {
		p.predictBlock(plane, c.x, c.y, c.width, c.height, b.vectors[0], reference, filter, to)
	}
}

// predictSingle makes the prediction of a block with one reference.
//
// Parameters:
//   - b: the block.
//   - planes: the number of planes.
func (p *samplePainter[P]) predictSingle(b *block, planes int) {
	reference := b.references[0]
	var w *warp
	if b.motion == motionWarped {
		w = &p.row.warps[p.nextWarp]
		p.nextWarp++
		if w.kind <= warpTranslation {
			w = nil
		}
	} else if b.interMode == vectorGlobal && p.warps[reference] {
		w = &p.header.global[reference]
	}
	adjacent := p.row.adjacent[p.nextAdjacent:][:b.above+b.left+b.borrows]
	p.nextAdjacent += len(adjacent)
	for plane := range planes {
		if plane > 0 && b.borrows > 0 {
			p.predictShared(b, plane, adjacent)
			continue
		}
		p.predictPlane(b, plane, w, reference, b.filter)
		if b.motion == motionOverlapped && w == nil {
			p.overlap(b, plane, adjacent)
		}
		if b.interIntra != interIntraNone {
			p.mixIntra(b, plane)
		}
	}
}

// predictShared makes the prediction of a block for chroma that has more than one vector. Each small block uses its own vector.
//
// Parameters:
//   - b: the last of the small blocks.
//   - plane: the plane.
//   - others: the motion of the other blocks.
func (p *samplePainter[P]) predictShared(b *block, plane int, others []adjacentMotion) {
	smallX, smallY := p.small(plane)
	extent := &blockExtents[b.size]
	c := p.partOf(b, plane)
	to := p.to(plane, &c)
	width, height := 4*int(extent.width)>>smallX, 4*int(extent.height)>>smallY
	isNarrow, isLow := width < 4, height < 4
	offsetX, offsetY := 2*number(isNarrow), 2*number(isLow)
	// add predicts one block. The parameters columns and rows are the distance to the last block.
	add := func(m *adjacentMotion, columns, rows int) {
		p.predictBlock(plane, int(b.x)-columns, int(b.y)-rows, width, height, m.vector, m.reference, m.filter,
			to.from(offsetX-2*columns, offsetY-2*rows))
	}
	if isNarrow && isLow {
		add(&others[0], 1, 1)
		others = others[1:]
	}
	if isNarrow {
		add(&others[0], 1, 0)
		others = others[1:]
	}
	if isLow {
		add(&others[0], 0, 1)
	}
	add(&adjacentMotion{reference: b.references[0], filter: b.filter, vector: b.vectors[0]}, 0, 0)
}

// overlap mixes the prediction near the edges of a block with the prediction from the vectors of the adjacent blocks.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
//   - adjacent: the motion of the adjacent blocks.
func (p *samplePainter[P]) overlap(b *block, plane int, adjacent []adjacentMotion) {
	smallX, smallY := p.small(plane)
	extent := &blockExtents[b.size]
	x, y := int(b.x), int(b.y)
	to := p.at(plane, x>>smallX, y>>smallY)
	above, left := adjacent[:b.above], adjacent[b.above:]
	if plane > 0 && 4*int(extent.width)>>smallX+4*int(extent.height)>>smallY < 16 {
		above = nil
	}
	mixed := target[P]{pix: p.mixed[:], stride: 128}
	for i := range above {
		m := &above[i]
		width, size := 4*int(m.length)>>smallX, 4*(int(min(extent.height, 16))>>1)>>smallY
		// The last quarter of the rows has no weight.
		rows := (size*3 + 3) >> 2
		if size < 4 {
			rows = size
		}
		p.predictBlock(plane, x+int(m.offset), y, width, rows, m.vector, m.reference, m.filter, mixed)
		p.kernels.blend(to.pix[4*int(m.offset)>>smallX:], to.stride, p.mixed[:], overlapWeights[size:], width, size*3>>2, 128, 0, 1)
	}
	for i := range left {
		m := &left[i]
		size, height := 4*(int(min(extent.width, 16))>>1)>>smallX, 4*int(m.length)>>smallY
		p.predictBlock(plane, x, y+int(m.offset), size, height, m.vector, m.reference, m.filter, mixed)
		p.kernels.blend(to.pix[4*int(m.offset)>>smallY*to.stride:], to.stride, p.mixed[:], overlapWeights[size:], size*3>>2, height, 128, 1, 0)
	}
}

// interIntraModes gives the mode of the prediction from adjacent samples.
var interIntraModes = [4]uint8{mixMean: modeMean, mixVertical: modeVertical, mixHorizontal: modeHorizontal, mixSmooth: modeSmooth}

// mixIntra mixes the prediction of a block with a prediction from adjacent samples.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
func (p *samplePainter[P]) mixIntra(b *block, plane int) {
	smallX, smallY := p.small(plane)
	c := p.partOf(b, plane)
	at := p.placeAt(plane, c.x>>smallX, c.y>>smallY, c.width/4, c.height/4)
	mode, _ := availableMode(interIntraModes[b.interIntraMode], 0, at.hasLeft, at.hasAbove)
	p.edge.load(&at, mode, p.sequence.depth)
	p.predictIntra(p.mixed[:], 128, &p.edge, c.width, c.height, mode, &intraOptions{most: p.most})
	m := &masks()[b.size]
	weights := m.interIntra[smallX+smallY][b.interIntraMode]
	if b.interIntra == interIntraWedge {
		weights = m.wedges[smallX+smallY][0][b.wedge]
	}
	to := p.to(plane, &c)
	p.kernels.blend(to.pix, to.stride, p.mixed[:], weights, c.width, c.height, 128, 1, c.width)
}

// predictPair makes the prediction of a block with two references.
//
// Parameters:
//   - b: the block.
//   - planes: the number of planes.
func (p *samplePainter[P]) predictPair(b *block, planes int) {
	sign := number(b.maskSign)
	var weights []uint8
	for plane := range planes {
		smallX, smallY := p.small(plane)
		c := p.partOf(b, plane)
		for i, reference := range b.references {
			to := target[P]{prepared: p.prepared[i][:]}
			if b.interMode == pairGlobalGlobal && p.warps[reference] && min(c.width, c.height) > 4 {
				p.predictWarp(b, plane, &p.header.global[reference], reference, to)
			} else {
				p.predictBlock(plane, c.x, c.y, c.width, c.height, b.vectors[i], reference, b.filter, to)
			}
		}
		to := p.to(plane, &c)
		m := &p.mixture
		*m = mixture[P]{
			dst: to.pix, stride: to.stride, first: p.prepared[0][:], second: p.prepared[1][:], width: c.width, height: c.height, most: p.most,
		}
		if b.mix == mixAverage || b.mix == mixWeighted {
			weight := int32(8)
			if b.mix == mixWeighted {
				weight = int32(p.pairWeights[b.references[0]][b.references[1]])
			}
			p.kernels.average(m, weight)
			continue
		}

		m.first, m.second = p.prepared[sign][:], p.prepared[1-sign][:]
		switch {
		case b.mix == mixWedge:
			wedgeSign := sign
			if plane == 0 {
				wedgeSign = 0
			}
			weights = masks()[b.size].wedges[smallX+smallY][wedgeSign][b.wedge]
		case plane == 0:
			weights = p.weights[:]
			p.kernels.findWeights(m, weights)
		case plane == 1:
			shrinkWeights(weights, c.width<<smallX, c.height<<smallY, sign, p.smallX, p.smallY)
		}
		p.kernels.combine(m, weights)
	}
}
