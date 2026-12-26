// dav1d, samples of the blocks
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/recon_tmpl.c in dav1d 1.6.0.

package dav1d

// painter makes the samples of the blocks in a tile. There is one type for each size of a sample.
type painter interface {
	// paintRow makes the samples of a row of superblocks.
	paintRow(f *frame, row *tileRow, columns, rows span, y int)
}

// target receives the samples of a block, or the values for a mix of two predictions.
type target[P sample] struct {
	pix      []P
	stride   int
	prepared []int16 // If the list is not nil, the block goes here.
}

// from returns the target after some samples.
//
// Parameters:
//   - x, y: the number of samples in each direction.
func (t target[P]) from(x, y int) target[P] {
	t.pix = t.pix[y*t.stride+x:]
	return t
}

// outsideStride is the distance between two rows of a block that is partly outside a reference.
const outsideStride = 320

// samplePainter is the implementation of [painter].
type samplePainter[P sample] struct {
	*frame
	kernels       *kernels[P]
	row           *tileRow
	columns, rows span // The position of the tile in units of 4 samples.
	most          int32
	planes        *[3][]P
	lines         *[3][]P

	// The positions in the lists of row.
	nextResidue, nextPalette, nextIndex, nextAdjacent, nextWarp int

	interpolation interpolation[P]
	mixture       mixture[P]
	edge          edge[P]
	outside       [outsideStride * (2*128 + 16)]P
	mixed         [128 * 128]P
	prepared      [2][128 * 128]int16
	weights       [128 * 128]uint8
	differences   [32 * 32]int16
	middle        middle
	warped        [15 * 8]int16
	scaledRows    []int16
	transforms    transformBuffer
}

// paintRow implements [painter].
func (p *samplePainter[P]) paintRow(f *frame, row *tileRow, columns, rows span, y int) {
	p.kernels = kernelsFor[P]()
	p.frame, p.row, p.columns, p.rows = f, row, columns, rows
	p.most = 1<<uint(f.sequence.depth) - 1
	p.planes, p.lines = samplesOf[P](&f.picture.samples), samplesOf[P](&f.lines)
	p.nextResidue, p.nextPalette, p.nextIndex, p.nextAdjacent, p.nextWarp = 0, 0, 0, 0, 0
	row.coefficients.rewind()
	for i := range row.blocks {
		if b := &row.blocks[i]; b.intra {
			p.paintIntra(b)
		} else {
			p.predictInter(b)
			if !b.skip {
				p.addResidues(b)
			}
		}
	}
	p.keepLine(y)
	p.frame, p.row, p.planes, p.lines = nil, nil, nil, nil
}

// keepLine keeps the last row of samples of a row of superblocks before the filters change it.
//
// Parameters:
//   - y: the position of the row of superblocks in units of 4 samples.
func (p *samplePainter[P]) keepLine(y int) {
	for plane := range p.picture.planes {
		smallX, smallY := p.small(plane)
		stride := p.picture.strides[plane]
		start, end := 4*p.columns.start>>smallX, 4*p.columns.end>>smallX
		last := (4*(y+p.square)>>smallY - 1) * stride
		copy(p.lines[plane][y>>uint(p.squareLog2)*4*p.stride+start:][:end-start], p.planes[plane][last+start:])
	}
}

// small returns the values of smallX and smallY for a plane.
//
// Parameters:
//   - plane: the plane.
func (g *geometry) small(plane int) (x, y uint) {
	if plane == 0 {
		return 0, 0
	}
	return uint(g.smallX), uint(g.smallY)
}

// at returns the position of a block in a plane.
//
// Parameters:
//   - plane: the plane.
//   - x, y: the position in units of 4 samples of the plane.
func (p *samplePainter[P]) at(plane, x, y int) target[P] {
	stride := p.picture.strides[plane]
	return target[P]{pix: p.planes[plane][4*(y*stride+x):], stride: stride}
}

// placeAt describes a block of a plane for the prediction from adjacent samples.
//
// Parameters:
//   - plane: the plane.
//   - x, y: the position in units of 4 samples of the plane.
//   - width, height: the size in units of 4 samples.
func (p *samplePainter[P]) placeAt(plane, x, y, width, height int) place[P] {
	smallX, smallY := p.small(plane)
	stride := p.picture.strides[plane]
	b := place[P]{
		pix: p.planes[plane], stride: stride, start: 4 * (y*stride + x), x: x, y: y, width: width, height: height,
		endX: p.columns.end >> smallX, endY: p.rows.end >> smallY,
		hasLeft: x > p.columns.start>>smallX, hasAbove: y > p.rows.start>>smallY,
	}
	b.above, b.aboveStart = b.pix, b.start-stride
	if y<<smallY&(p.square-1) == 0 {
		b.above, b.aboveStart = p.lines[plane], (y<<smallY>>uint(p.squareLog2)-1)*4*p.stride+4*x
	}
	return b
}

// addResidue adds the coefficients of the next transform to the prediction.
//
// Parameters:
//   - to: the samples.
//   - size: the size of the transform.
func (p *samplePainter[P]) addResidue(to target[P], size uint8) {
	r := p.row.residues[p.nextResidue]
	p.nextResidue++
	if r.last < 0 {
		return
	}
	d := &transformDimensions[size]
	coefficients := p.row.coefficients.next(16 << (min(d.log2Width, size32x32) + min(d.log2Height, size32x32)))
	p.kernels.addTransform(to.pix, to.stride, coefficients, int(r.last), int(size), int(r.kind), p.most, &p.transforms)
}

// paintIntra makes the samples of a block without motion.
//
// Parameters:
//   - b: the block.
func (p *samplePainter[P]) paintIntra(b *block) {
	x, y := int(b.x), int(b.y)
	extent := &blockExtents[b.size]
	width, height := int(extent.width), int(extent.height)
	visibleX, visibleY := min(width, p.frame.columns-x), min(height, p.frame.parsing.geometry.rows-y)
	if b.paletteSizes[0] > 0 {
		p.paintColors(p.at(0, x, y), width, height, 1)
	}
	// A block with more than 64x64 samples has more than one part.
	for partY := 0; partY < visibleY; partY += 16 {
		for partX := 0; partX < visibleX; partX += 16 {
			part := intraPart{
				x: x + partX, y: y + partY, width: min(visibleX-partX, 16), height: min(visibleY-partY, 16),
				hasTopRight:   partX+16 < visibleX || partY == 0 && b.edges&topRight444 != 0,
				hasBottomLeft: partX == 0 && (partY+16 < visibleY || b.edges&bottomLeft444 != 0),
			}
			p.paintPart(b, 0, &part)
			if !b.hasChroma {
				continue
			}
			if b.chromaMode == modeFromLuma {
				p.paintFromLuma(b, visibleX, visibleY)
			} else if b.paletteSizes[1] > 0 {
				p.paintColors(p.at(1, x>>uint(p.smallX), y>>uint(p.smallY)), (width+p.smallX)>>uint(p.smallX),
					(height+p.smallY)>>uint(p.smallY), 2)
			}
			part.x, part.y = part.x>>uint(p.smallX), part.y>>uint(p.smallY)
			part.width, part.height = (part.width+p.smallX)>>uint(p.smallX), (part.height+p.smallY)>>uint(p.smallY)
			topRight, bottomLeft := topRight420, bottomLeft420
			if p.smallY == 0 {
				topRight, bottomLeft = topRight422, bottomLeft422
				if p.smallX == 0 {
					topRight, bottomLeft = topRight444, bottomLeft444
				}
			}
			part.hasTopRight = partX+16 < visibleX || partY == 0 && b.edges&topRight != 0
			part.hasBottomLeft = partX == 0 && (partY+16 < visibleY || b.edges&bottomLeft != 0)
			p.paintPart(b, 1, &part)
			p.paintPart(b, 2, &part)
		}
	}
}

// intraPart is a part of a block with a maximum of 64x64 luma samples. The unit is 4 samples of the plane.
type intraPart struct {
	x, y, width, height        int
	hasTopRight, hasBottomLeft bool
}

// paintPart makes the samples of a part of a block in one plane.
//
// Parameters:
//   - b: the block.
//   - plane: the plane.
//   - part: the part.
func (p *samplePainter[P]) paintPart(b *block, plane int, part *intraPart) {
	mode, change, size := b.mode, int(b.angle), b.transform
	chroma := number(plane > 0)
	isPainted := b.paletteSizes[chroma] > 0
	if plane > 0 {
		mode, change, size = b.chromaMode, int(b.chromaAngle), b.chromaTransform
		if mode == modeFromLuma {
			mode = modeMean
			isPainted = b.chromaFactors[plane-1] != 0
		}
	}
	options := intraOptions{filtersEdges: p.sequence.filterEdges, isSmooth: b.smooth[chroma], most: p.most}
	if mode == modeFilter {
		options.set, change = change, 0
	}
	d := &transformDimensions[size]
	width, height := int(d.width), int(d.height)
	smallX, smallY := p.small(plane)
	frameX, frameY := p.frame.columns>>smallX, p.frame.parsing.geometry.rows>>smallY
	for y := 0; y < part.height; y += height {
		for x := 0; x < part.width; x += width {
			atX, atY := part.x+x, part.y+y
			to := p.at(plane, atX, atY)
			if !isPainted {
				at := p.placeAt(plane, atX, atY, width, height)
				at.hasTopRight = x+width < part.width || y == 0 && part.hasTopRight
				at.hasBottomLeft = x == 0 && (y+height < part.height || part.hasBottomLeft)
				used, angle := availableMode(mode, change, at.hasLeft, at.hasAbove)
				p.edge.load(&at, used, p.sequence.depth)
				options.angle, options.limitX, options.limitY = angle, 4*(frameX-atX), 4*(frameY-atY)
				p.predictIntra(to.pix, to.stride, &p.edge, 4*width, 4*height, used, &options)
			}
			if !b.skip {
				p.addResidue(to, size)
			}
		}
	}
}

// paintColors makes the samples of a block from its palettes.
//
// Parameters:
//   - to: the position of the block.
//   - width, height: the size in units of 4 samples.
//   - planes: 1 for luma or 2 for chroma.
func (p *samplePainter[P]) paintColors(to target[P], width, height, planes int) {
	indexes := p.row.indexes[p.nextIndex:][:16*width*height]
	p.nextIndex += len(indexes)
	paintPalette(to.pix, to.stride, &p.row.palettes[p.nextPalette], indexes, 4*width)
	if planes > 1 {
		second := p.planes[2][len(p.planes[1])-len(to.pix):]
		paintPalette(second, to.stride, &p.row.palettes[p.nextPalette+1], indexes, 4*width)
	}
	p.nextPalette += planes
}

// paintFromLuma predicts the samples for chroma from the samples for luma.
//
// Parameters:
//   - b: the block.
//   - visibleX, visibleY: the size of the part in the frame, in units of 4 samples.
func (p *samplePainter[P]) paintFromLuma(b *block, visibleX, visibleY int) {
	smallX, smallY := p.small(1)
	x, y := int(b.x)>>smallX, int(b.y)>>smallY
	chroma, luma := &transformDimensions[b.chromaTransform], &transformDimensions[b.transform]
	width, height := int(chroma.width), int(chroma.height)
	// The luma samples of the last transform are available, although they are outside the frame.
	endX := ((visibleX+p.smallX)>>smallX<<smallX + int(luma.width) - 1) &^ (int(luma.width) - 1)
	endY := ((visibleY+p.smallY)>>smallY<<smallY + int(luma.height) - 1) &^ (int(luma.height) - 1)
	source := p.at(0, x<<smallX, y<<smallY)
	p.lumaDifferences(p.differences[:], source.pix, source.stride, 4*width, 4*height, min(4*width, 4*endX>>smallX),
		min(4*height, 4*endY>>smallY), p.smallX, p.smallY)
	for i, factor := range b.chromaFactors {
		if factor == 0 {
			continue
		}
		at := p.placeAt(1+i, x, y, width, height)
		mode, _ := availableMode(modeMean, 0, at.hasLeft, at.hasAbove)
		p.edge.load(&at, mode, p.sequence.depth)
		to := p.at(1+i, x, y)
		p.predictFromLuma(to.pix, to.stride, p.differences[:], 4*width, 4*height, p.edge.mean(4*width, 4*height, mode, p.most),
			int32(factor), p.most)
	}
}

// addResidues adds the coefficients of a block with motion to the prediction.
//
// Parameters:
//   - b: the block.
func (p *samplePainter[P]) addResidues(b *block) {
	x, y := int(b.x), int(b.y)
	extent := &blockExtents[b.size]
	visibleX, visibleY := min(int(extent.width), p.frame.columns-x), min(int(extent.height), p.frame.parsing.geometry.rows-y)
	luma, chroma := &transformDimensions[b.transform], &transformDimensions[b.chromaTransform]
	stepX, stepY := int(luma.width), int(luma.height)
	smallX, smallY := p.small(1)
	for partY := 0; partY < visibleY; partY += 16 {
		for partX := 0; partX < visibleX; partX += 16 {
			endX, endY := min(visibleX, partX+16), min(visibleY, partY+16)
			for j := partY; j < endY; j += stepY {
				for i := partX; i < endX; i += stepX {
					p.addTree(b, b.transform, 0, x+i, y+j, (i-partX)/stepX+number(partX > 0), (j-partY)/stepY+number(partY > 0))
				}
			}
			if !b.hasChroma {
				continue
			}
			endX, endY = (endX+p.smallX)>>smallX, (endY+p.smallY)>>smallY
			for plane := 1; plane < 3; plane++ {
				for j := partY >> smallY; j < endY; j += int(chroma.height) {
					for i := partX >> smallX; i < endX; i += int(chroma.width) {
						p.addResidue(p.at(plane, x>>smallX+i, y>>smallY+j), b.chromaTransform)
					}
				}
			}
		}
	}
}

// addTree adds the coefficients for a part of the luma samples of a block with motion.
//
// Parameters:
//   - b: the block.
//   - size: the size of the part.
//   - depth: the number of divisions.
//   - x, y: the position in the frame, in units of 4 samples.
//   - column, row: the position in the block, in units of the size of the part.
func (p *samplePainter[P]) addTree(b *block, size uint8, depth, x, y, column, row int) {
	if depth == 2 || b.splits[depth]>>uint(row*4+column)&1 == 0 {
		p.addResidue(p.at(0, x, y), size)
		return
	}
	d := &transformDimensions[size]
	half := &transformDimensions[d.part]
	right, bottom := x+int(half.width), y+int(half.height)
	isRight := d.width >= d.height && right < p.frame.columns
	p.addTree(b, d.part, depth+1, x, y, column*2, row*2)
	if isRight {
		p.addTree(b, d.part, depth+1, right, y, column*2+1, row*2)
	}
	if d.height >= d.width && bottom < p.frame.parsing.geometry.rows {
		p.addTree(b, d.part, depth+1, x, bottom, column*2, row*2+1)
		if isRight {
			p.addTree(b, d.part, depth+1, right, bottom, column*2+1, row*2+1)
		}
	}
}
