// Reconstruction of macroblocks for the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_mb.c, h264_mb_template.c and h264_mc_template.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// painter makes the samples of the macroblocks. There is one type for each size of a sample.
type painter interface {
	// paint makes the samples of the current macroblock.
	paint(s *slice)
	// deblock filters the edges of a macroblock.
	deblock(p *picture, target target, edges []filterEdge)
}

// newPainter returns the functions for a depth.
//
// Parameters:
//   - depth: the number of bits in a sample.
func newPainter(depth uint8) painter {
	if depth > 8 {
		return &samplePainter[uint16]{depth: uint(depth), most: 1<<depth - 1, kernels: plainKernels[uint16]()}
	}
	return &samplePainter[uint8]{depth: 8, most: 255, kernels: byteKernels.Best}
}

// samplePainter is the implementation of [painter].
type samplePainter[P intra.Sample] struct {
	depth uint
	most  int32 // The largest value of a sample.
	kernels[P]

	outside [21 * 21]P    // A block that is partly outside a reference.
	second  [3][16 * 16]P // The prediction from the second list.
	half    [16 * 16]P
	limits  limits // The thresholds of the current edge.
}

// target is the position of a macroblock in the memory of a picture.
type target struct {
	at      [3]int // The position of the first sample in each plane.
	strides [3]int // The distance between the rows of the macroblock.
	width   int    // The size of the block of chroma.
	height  int
}

// locate finds the position of a macroblock.
//
// Parameters:
//   - x, y: the position in macroblocks.
//   - field: the macroblock is from a field.
func (p *picture) locate(x, y int, field bool) (t target) {
	t.width, t.height = 8, 8
	if p.chroma == 3 {
		t.width = 16
	}
	if p.chroma >= 2 {
		t.height = 16
	}
	for plane, stride := range p.strides {
		width, height := 16, 16
		if plane > 0 {
			width, height = t.width, t.height
		}
		row := y * height
		t.strides[plane] = stride
		if field {
			t.strides[plane] *= 2
			if y&1 == 1 {
				row -= height - 1
			}
		}
		t.at[plane] = row*stride + x*width
	}
	return t
}

// planeCount returns the number of planes that have information.
func (f *pictureFormat) planeCount() int {
	if f.chroma == 0 {
		return 1
	}
	return 3
}

// paint implements [painter].
func (p *samplePainter[P]) paint(s *slice) {
	t := s.motion.types[s.mb]
	place := s.picture.locate(s.x, s.y, s.field)
	planes := samplesOf[P](s.picture)
	if s.raw != nil {
		p.paintRaw(s, planes, &place)
		return
	}
	isSmall := s.hasSmallChroma()
	lumaPlanes := 1
	if s.picture.chroma == 3 {
		lumaPlanes = 3
	}
	switch {
	case !t.has(typeIntra):
		p.move(s, t, planes, &place)
	case isSmall:
		for plane := 1; plane < 3; plane++ {
			intra.PredictChroma(s.chromaMode, planes[plane], place.at[plane], place.strides[plane], place.height, p.most)
		}
	}
	for plane := range lumaPlanes {
		pix, at, stride := planes[plane], place.at[plane], place.strides[plane]
		switch {
		case t.has(typeIntra4x4):
			p.paintBlocks(s, t, plane, pix, at, stride)
		case t.has(typeIntra16x16):
			p.paintWhole(s, plane, pix, at, stride)
		case s.codedParts&15 != 0:
			p.addLuma(s, t, plane, pix, at, stride)
		}
	}
	if isSmall && s.codedParts&0x30 != 0 {
		p.addChroma(s, t, planes, &place)
	}
}

// paintRaw copies the samples from the stream.
//
// Parameters:
//   - s: the slice.
//   - planes: the planes of the picture.
//   - place: the position of the macroblock.
func (p *samplePainter[P]) paintRaw(s *slice, planes *[3][]P, place *target) {
	r := bitio.NewReader(s.raw)
	for plane := range s.picture.planeCount() {
		width, height := 16, 16
		if plane > 0 {
			width, height = place.width, place.height
		}
		for y := range height {
			row := planes[plane][place.at[plane]+y*place.strides[plane]:][:width]
			for x := range row {
				row[x] = P(r.Bits(int(p.depth)))
			}
		}
	}
}

// blockOffsets has the position of each block with 4x4 samples in a macroblock.
var blockOffsets = func() (offsets [16][2]int) {
	for i := range offsets {
		offsets[i] = [2]int{4 * (i&1 + i>>1&2), 4 * (i>>1&1 + i>>2&2)}
	}
	return offsets
}()

// addsAlong tells if a block without loss uses the previous sample as its prediction.
//
// Parameters:
//   - vertical: the prediction has the vertical direction.
//   - horizontal: the prediction has the horizontal direction.
func (s *slice) addsAlong(vertical, horizontal bool) bool {
	return s.isRaw() && s.sps.Profile == profileHigh444 && (vertical || horizontal)
}

// isRaw tells if the blocks do not use a transform.
func (s *slice) isRaw() bool { return s.qp == 0 && s.sps.TransformBypass }

// edgeOf copies the samples before a block, for [addAlong].
//
// Parameters:
//   - edge: the output.
//   - pix, at, stride: refer to [intra.Fill].
//   - vertical: the samples are above the block. If not, they are at the left side.
func edgeOf[P intra.Sample](edge []P, pix []P, at, stride int, vertical bool) {
	if vertical {
		copy(edge, pix[at-stride:])
		return
	}
	for y := range edge {
		edge[y] = pix[at+y*stride-1]
	}
}

// paintBlocks makes the blocks with 4x4 or 8x8 samples of a macroblock without motion. Each block uses the samples of the
// blocks before it.
//
// Parameters:
//   - s: the slice.
//   - t: the type of the macroblock.
//   - plane: the number of the plane.
//   - pix, at, stride: refer to [intra.Fill].
func (p *samplePainter[P]) paintBlocks(s *slice, t blockType, plane int, pix []P, at, stride int) {
	middle := P((p.most + 1) >> 1)
	step := 1
	if t.has(typeLarge) {
		step = 4
	}
	for i := 0; i < 16; i += step {
		start := at + blockOffsets[i][1]*stride + blockOffsets[i][0]
		mode := int(s.cache.modes[cacheIndex[i]])
		corner, right := s.hasTopLeft<<i&0x8000 != 0, s.hasTopRight<<i&0x8000 != 0
		if step == 4 {
			right = s.hasTopRight<<i&0x4000 != 0
		}
		if vertical := mode == intra.Vertical; s.addsAlong(vertical, mode == intra.Horizontal) {
			var edge [8]P
			if step == 1 {
				edgeOf(edge[:4], pix, start, stride, vertical)
				addAlong(pix, start, stride, 4, s.block(16*plane+i, 16), edge[:4], vertical)
				continue
			}
			if s.x264Build >= 0 && s.x264Build < 151 {
				edgeOf(edge[:], pix, start, stride, vertical)
			} else {
				e := intra.SmoothEdges(mode, pix, start, stride, corner, right)
				for j := range edge {
					if edge[j] = e.Line[7-j]; vertical {
						edge[j] = e.Line[9+j]
					}
				}
			}
			addAlong(pix, start, stride, 8, s.block(16*plane+i, 64), edge[:], vertical)
			continue
		}
		if step == 1 {
			intra.Predict4x4(mode, pix, start, stride, right, middle)
		} else {
			intra.Predict8x8(mode, pix, start, stride, corner, right, middle)
		}
		p.addBlock(s, t, 16*plane+i, pix[start:], stride)
	}
}

// addBlock adds the coefficients of a block of luma to its prediction, if there are any.
//
// Parameters:
//   - s: the slice.
//   - t: the type of the macroblock.
//   - index: the number of the block.
//   - pix: the plane, from the first sample of the block.
//   - stride: the distance between two rows.
func (p *samplePainter[P]) addBlock(s *slice, t blockType, index int, pix []P, stride int) {
	count := s.cache.counts[cacheIndex[index]]
	if count == 0 {
		return
	}
	size, length := 4, 16
	if t.has(typeLarge) {
		size, length = 8, 64
	}
	block := s.block(index, length)
	switch {
	case s.isRaw():
		addDifferences(pix, stride, size, block)
	case count == 1 && block[0] != 0:
		p.addMean(pix, stride, size, &block[0], p.most)
	case size == 8:
		p.addTransform8(pix, stride, (*[64]int32)(block), p.most)
	default:
		p.addTransform4(pix, stride, (*[16]int32)(block), p.most)
	}
}

// addLuma adds the coefficients to a plane of a macroblock with motion.
//
// Parameters:
//   - s: the slice.
//   - t: the type of the macroblock.
//   - plane: the number of the plane.
//   - pix, at, stride: refer to [intra.Fill].
func (p *samplePainter[P]) addLuma(s *slice, t blockType, plane int, pix []P, at, stride int) {
	step := 1
	if t.has(typeLarge) {
		step = 4
	}
	for i := 0; i < 16; i += step {
		p.addBlock(s, t, 16*plane+i, pix[at+blockOffsets[i][1]*stride+blockOffsets[i][0]:], stride)
	}
}

// addFirst adds a block whose first coefficient comes from a different transform.
//
// Parameters:
//   - s: the slice.
//   - index: the number of the block.
//   - count: the number of the other coefficients.
//   - pix: the plane, from the first sample of the block.
//   - stride: the distance between two rows.
func (p *samplePainter[P]) addFirst(s *slice, index int, count uint8, pix []P, stride int) {
	block := (*[16]int32)(s.residue[16*index:])
	switch {
	case count == 0 && block[0] == 0:
	case s.isRaw():
		addDifferences(pix, stride, 4, block[:])
	case count == 0:
		p.addMean(pix, stride, 4, &block[0], p.most)
	default:
		p.addTransform4(pix, stride, block, p.most)
	}
}

// alongWhole adds a block without loss to a prediction with a vertical or a horizontal direction.
//
// Parameters:
//   - s: the slice.
//   - first: the number of the first block.
//   - count: the number of the blocks.
//   - pix, at, stride: refer to [intra.Fill].
//   - vertical: the prediction has the vertical direction.
func alongWhole[P intra.Sample](s *slice, first, count int, pix []P, at, stride int, vertical bool) {
	for i := range count {
		start := at + blockOffsets[i][1]*stride + blockOffsets[i][0]
		var edge [4]P
		edgeOf(edge[:], pix, start, stride, vertical)
		addAlong(pix, start, stride, 4, s.block(first+i, 16), edge[:], vertical)
	}
}

// paintWhole makes a plane of a macroblock with one prediction for all samples.
//
// Parameters:
//   - s: the slice.
//   - plane: the number of the plane.
//   - pix, at, stride: refer to [intra.Fill].
func (p *samplePainter[P]) paintWhole(s *slice, plane int, pix []P, at, stride int) {
	intra.Predict16x16(s.lumaMode, pix, at, stride, p.most)
	blocks := (*[256]int32)(s.residue[256*plane:])
	if s.cache.counts[cacheIndex[lumaMeans+plane]] != 0 {
		if s.isRaw() {
			for i, mean := range s.means[plane] {
				blocks[16*(i&1+i>>1&2+i&2<<1+i&8)&0xFF] = mean
			}
		} else {
			qp := s.qp
			if plane > 0 {
				qp = s.chromaQP[plane-1]
			}
			spreadLumaMeans[P](blocks, &s.means[plane], s.quantizers.small[plane][qp][0])
		}
	}
	if vertical := s.lumaMode == intra.WholeVertical; s.addsAlong(vertical, s.lumaMode == intra.WholeHorizontal) {
		alongWhole(s, 16*plane, 16, pix, at, stride, vertical)
		return
	}
	for i := range 16 {
		index := 16*plane + i
		start := at + blockOffsets[i][1]*stride + blockOffsets[i][0]
		p.addFirst(s, index, s.cache.counts[cacheIndex[index]], pix[start:], stride)
	}
}

// addChroma adds the coefficients to the small planes of chroma.
//
// Parameters:
//   - s: the slice.
//   - t: the type of the macroblock.
//   - planes: the planes of the picture.
//   - place: the position of the macroblock.
func (p *samplePainter[P]) addChroma(s *slice, t blockType, planes *[3][]P, place *target) {
	list := 0
	if !t.has(typeIntra) {
		list = 3
	}
	for plane := 1; plane < 3; plane++ {
		pix, at, stride := planes[plane], place.at[plane], place.strides[plane]
		if !s.isRaw() && s.cache.counts[cacheIndex[chromaMeans+plane-1]] != 0 {
			blocks := (*[256]int32)(s.residue[256*plane:])
			scales, qp := &s.quantizers.small[list+plane], s.chromaQP[plane-1]
			if place.height == 16 {
				spreadTallChromaMeans[P](blocks, scales[qp+3][0]) // The transform is larger, thus the scale is different.
			} else {
				spreadChromaMeans[P](blocks, scales[qp][0])
			}
		}
		if vertical := s.chromaMode == intra.WholeVertical; t.has(typeIntra) &&
			s.addsAlong(vertical, s.chromaMode == intra.WholeHorizontal) {
			for y := 0; y < place.height; y += 8 {
				alongWhole(s, 16*plane+y/2, 4, pix, at+y*stride, stride, vertical)
			}
			continue
		}
		for i := range place.height / 2 {
			count := s.cache.counts[cacheIndex[16*plane+i&3+i>>2*8]]
			p.addFirst(s, 16*plane+i, count, pix[at+i>>1*4*stride+i&1*4:], stride)
		}
	}
}

// part is a rectangle of a macroblock that has the same motion.
type part struct {
	at            int // The position in the caches.
	x, y          int // The position in the macroblock, in samples of luma.
	width, height int
	lists         [2]bool // The lists that the part uses.
}

// move makes the prediction from other pictures.
//
// Parameters:
//   - s: the slice.
//   - t: the type of the macroblock.
//   - planes: the planes of the picture.
//   - place: the position of the macroblock.
func (p *samplePainter[P]) move(s *slice, t blockType, planes *[3][]P, place *target) {
	lists := func(t blockType, i int) [2]bool { return [2]bool{t.partUses(i, 0), t.partUses(i, 1)} }
	switch {
	case t.has(type16x16):
		p.movePart(s, part{cacheFirst, 0, 0, 16, 16, lists(t, 0)}, planes, place)
	case t.has(type16x8):
		p.movePart(s, part{cacheFirst, 0, 0, 16, 8, lists(t, 0)}, planes, place)
		p.movePart(s, part{cacheFirst + 2*cacheWidth, 0, 8, 16, 8, lists(t, 1)}, planes, place)
	case t.has(type8x16):
		p.movePart(s, part{cacheFirst, 0, 0, 8, 16, lists(t, 0)}, planes, place)
		p.movePart(s, part{cacheFirst + 2, 8, 0, 8, 16, lists(t, 1)}, planes, place)
	default:
		for i, quarter := range s.quarters {
			width, height := 8, 8
			if quarter.has(type8x16 | type8x8) {
				width = 4
			}
			if quarter.has(type16x8 | type8x8) {
				height = 4
			}
			uses := lists(quarter, 0)
			for y := 0; y < 8; y += height {
				for x := 0; x < 8; x += width {
					px, py := i&1*8+x, i>>1*8+y
					p.movePart(s, part{cacheFirst + px/4 + py/4*cacheWidth, px, py, width, height, uses}, planes, place)
				}
			}
		}
	}
}

// movePart makes the prediction for one part.
//
// Parameters:
//   - s: the slice.
//   - part: the part.
//   - planes: the planes of the picture.
//   - place: the position of the macroblock.
func (p *samplePainter[P]) movePart(s *slice, part part, planes *[3][]P, place *target) {
	var numbers [2]int
	for list := range numbers {
		if numbers[list] = int(s.cache.references[list][part.at]); s.adaptive && s.field {
			numbers[list] = (16 + numbers[list]) ^ s.y&1
		}
		// A damaged stream can use a list that the slice does not have.
		numbers[list] = max(numbers[list], 0)
	}
	w := &s.weights
	both := part.lists[0] && part.lists[1]
	mode := w.mode
	implicit := int32(0)
	if mode == weightImplicit {
		if implicit = int32(w.implicit[numbers[0]][numbers[1]][s.y&1]); !both || implicit == 32 {
			mode = weightNone
		}
	}
	shiftX, shiftY := 1, 1
	if place.width == 16 {
		shiftX = 0
	}
	if place.height == 16 {
		shiftY = 0
	}
	for plane := range s.picture.planeCount() {
		x, y, width, height := part.x, part.y, part.width, part.height
		if plane > 0 {
			x, y, width, height = x>>shiftX, y>>shiftY, width>>shiftX, height>>shiftY
		}
		dst := block[P]{planes[plane][place.at[plane]+y*place.strides[plane]+x:], place.strides[plane]}
		if !both {
			list := boolInt(!part.lists[0])
			p.fetch(s, &part, plane, list, numbers[list], dst, width, height)
			if mode == weightExplicit && (plane == 0 || w.chroma) {
				one := w.explicit[numbers[list]][list][plane]
				offset := int32(one.offset) << (p.depth - 8)
				p.weigh(dst, dst, width, height, scaleOne(w.shifts[min(plane, 1)], int32(one.scale), offset), p.most)
			}
			continue
		}
		second := block[P]{p.second[plane][:], 16}
		p.fetch(s, &part, plane, 0, numbers[0], dst, width, height)
		p.fetch(s, &part, plane, 1, numbers[1], second, width, height)
		switch mode {
		case weightNone:
			p.mean(dst, second, width, height)
		case weightImplicit:
			p.weigh(dst, second, width, height, scaleTwo(5, [2]int32{implicit, 64 - implicit}, 0), p.most)
		default:
			a, b := w.explicit[numbers[0]][0][plane], w.explicit[numbers[1]][1][plane]
			offset := (int32(a.offset) + int32(b.offset)) << (p.depth - 8)
			p.weigh(dst, second, width, height, scaleTwo(w.shifts[min(plane, 1)], [2]int32{int32(a.scale), int32(b.scale)}, offset), p.most)
		}
	}
}

// fetch gets the samples of one plane from a reference.
//
// Parameters:
//   - s: the slice.
//   - part: the part of the macroblock.
//   - plane: the number of the plane.
//   - list, number: the reference.
//   - dst: the output.
//   - width, height: the size of the output.
func (p *samplePainter[P]) fetch(s *slice, part *part, plane, list, number int, dst block[P], width, height int) {
	r := &s.references[list][number]
	if r.picture == nil {
		intra.Fill(dst.pix, 0, dst.stride, width, height, P((p.most+1)>>1))
		return
	}
	src := block[P]{samplesOf[P](r.picture)[plane], r.picture.strides[plane]}
	planeWidth, planeHeight := s.picture.planeSize(plane)
	row := s.y
	if s.field {
		if r.structure&fullFrame == bottomField {
			src.pix = src.pix[src.stride:]
		}
		src.stride *= 2
		planeHeight /= 2
		row >>= 1
	}
	v := s.cache.vectors[list][part.at]
	x, y := int(v.x)+4*(16*s.x+part.x), int(v.y)+4*(16*row+part.y)
	if plane == 0 || s.picture.chroma == 3 {
		p.fetchLuma(dst, src, x, y, width, height, planeWidth, planeHeight)
		return
	}
	// The vector has units of an eighth in the small planes.
	if s.picture.chroma == 2 {
		y *= 2
	} else if s.field {
		// The fields have different positions.
		y += 2 * (s.y&1 - (int(r.structure&fullFrame) - 1))
	}
	src = p.inside(src, x>>3, y>>3, width+1, height+1, planeWidth, planeHeight)
	p.moveChroma(dst, src, width, height, x&7, y&7)
}

// inside returns a block of a plane. If the block is partly outside the plane, the function makes a copy with the nearest
// samples.
//
// Parameters:
//   - plane: the plane.
//   - x, y, width, height: the position and the size of the block.
//   - planeWidth, planeHeight: the size of the plane.
func (p *samplePainter[P]) inside(plane block[P], x, y, width, height, planeWidth, planeHeight int) block[P] {
	if x >= 0 && y >= 0 && x+width <= planeWidth && y+height <= planeHeight {
		return plane.next(x, y)
	}
	copied := block[P]{p.outside[:], 21}
	extend(copied, plane, x, y, width, height, planeWidth, planeHeight)
	return copied
}

// fetchLuma gets samples at a position with a resolution of a quarter of a sample.
//
// Parameters:
//   - dst: the output.
//   - plane: the plane.
//   - x, y: the position in quarters.
//   - width, height: the size of the output.
//   - planeWidth, planeHeight: the size of the plane.
func (p *samplePainter[P]) fetchLuma(dst, plane block[P], x, y, width, height, planeWidth, planeHeight int) {
	fx, fy := x&3, y&3
	x, y = x>>2, y>>2
	if fx|fy == 0 {
		p.copy(dst, p.inside(plane, x, y, width, height, planeWidth, planeHeight), width, height)
		return
	}
	// The filters use two samples before the block and three samples after it.
	src := p.inside(plane, x-2, y-2, width+5, height+5, planeWidth, planeHeight)
	half := block[P]{p.half[:], 16}
	// The quarter positions are the mean of the two nearest samples. nextX and nextY are one if the second one is after the
	// block.
	nextX, nextY := fx>>1, fy>>1
	switch {
	case fy == 0:
		p.halfHorizontal(dst, src.next(0, 2), width, height, p.most)
		if fx != 2 {
			p.mean(dst, src.next(2+nextX, 2), width, height)
		}
	case fx == 0:
		p.halfVertical(dst, src.next(2, 0), width, height, p.most)
		if fy != 2 {
			p.mean(dst, src.next(2, 2+nextY), width, height)
		}
	case fx == 2:
		p.halfBoth(dst, src, width, height, p.most)
		if fy != 2 {
			p.halfHorizontal(half, src.next(0, 2+nextY), width, height, p.most)
			p.mean(dst, half, width, height)
		}
	case fy == 2:
		p.halfBoth(dst, src, width, height, p.most)
		p.halfVertical(half, src.next(2+nextX, 0), width, height, p.most)
		p.mean(dst, half, width, height)
	default:
		p.halfHorizontal(dst, src.next(0, 2+nextY), width, height, p.most)
		p.halfVertical(half, src.next(2+nextX, 0), width, height, p.most)
		p.mean(dst, half, width, height)
	}
}

// addAlong makes a block without loss: each sample is the sample before it, in the direction of the prediction, plus a
// difference from the stream.
//
// Parameters:
//   - pix, at, stride: refer to [intra.Fill].
//   - n: the size of the block: 4 or 8.
//   - block: the differences. The function sets them to zero.
//   - edge: the samples before the block.
//   - vertical: true for the vertical direction, and false for the horizontal one.
func addAlong[P intra.Sample](pix []P, at, stride, n int, block []int32, edge []P, vertical bool) {
	block = block[:n*n]
	for y := range n {
		row := pix[at+y*stride : at+y*stride+n]
		for x := range row {
			if vertical {
				edge[x] += P(block[y*n+x])
				row[x] = edge[x]
			} else {
				edge[y] += P(block[y*n+x])
				row[x] = edge[y]
			}
		}
	}
	clear(block)
}
