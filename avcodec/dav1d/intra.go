// dav1d, prediction from adjacent samples
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/ipred_prepare_tmpl.c and src/ipred_tmpl.c in dav1d 1.6.0.

package dav1d

import "math/bits"

// place is a block of a plane for the prediction from adjacent samples.
type place[P sample] struct {
	pix           []P // The samples of the plane.
	stride        int
	start         int // The position of the block in the plane.
	above         []P // The samples above the block. They can be in a different list, because the filters can change the plane.
	aboveStart    int
	x, y          int // The position in units of 4 samples.
	endX, endY    int // The end of the tile in units of 4 samples.
	width, height int // The size in units of 4 samples.
	hasLeft       bool
	hasAbove      bool
	hasTopRight   bool
	hasBottomLeft bool
}

// edge has the samples adjacent to a block. The first element of the two lists is the sample at the corner.
type edge[P sample] struct {
	above, left         [1 + 128 + vectorPadding]P
	wideAbove, wideLeft [1 + 128 + vectorPadding]P // The results of the filters for the adjacent samples.
}

// angles has the prediction angle of the directional modes in degrees. The first element is for modeVertical.
var angles = [8]int{90, 180, 45, 135, 113, 157, 203, 67}

// needs tells which adjacent samples a mode uses.
type needs struct{ above, left, corner, topRight, bottomLeft bool }

// modeNeeds has the necessary samples for each mode.
var modeNeeds = [implementedModes]needs{
	modeMean:             {above: true, left: true},
	modeVertical:         {above: true},
	modeHorizontal:       {left: true},
	modeLeftMean:         {left: true},
	modeAboveMean:        {above: true},
	modeAngle1:           {above: true, topRight: true, corner: true},
	modeAngle2:           {above: true, left: true, corner: true},
	modeAngle3:           {left: true, bottomLeft: true, corner: true},
	modeSmooth:           {above: true, left: true},
	modeSmoothVertical:   {above: true, left: true},
	modeSmoothHorizontal: {above: true, left: true},
	modePaeth:            {above: true, left: true, corner: true},
	modeFilter:           {above: true, left: true, corner: true},
}

// availableMode returns the mode that a block uses with the available samples, and its angle.
//
// Parameters:
//   - mode: the mode in the bitstream.
//   - change: the change of the angle, in steps of 3 degrees.
//   - hasLeft, hasAbove: the available samples.
func availableMode(mode uint8, change int, hasLeft, hasAbove bool) (uint8, int) {
	switch {
	case mode >= modeVertical && mode <= modeVerticalLeft:
		angle := angles[mode-modeVertical] + 3*change
		switch {
		case angle < 90 && hasAbove:
			return modeAngle1, angle
		case angle <= 90:
			return modeVertical, angle
		case angle < 180:
			return modeAngle2, angle
		case angle > 180 && hasLeft:
			return modeAngle3, angle
		}
		return modeHorizontal, angle
	case mode != modeMean && mode != modePaeth || hasLeft && hasAbove:
		return mode, 0
	case !hasLeft && !hasAbove:
		return modeMiddle, 0
	case mode == modeMean && hasLeft:
		return modeLeftMean, 0
	case mode == modeMean:
		return modeAboveMean, 0
	case hasLeft:
		return modeHorizontal, 0
	}
	return modeVertical, 0
}

// load copies the necessary samples. It makes the samples that are not available.
//
// Parameters:
//   - b: the block.
//   - mode: the result of availableMode.
//   - depth: the number of bits in a sample.
func (e *edge[P]) load(b *place[P], mode uint8, depth int) {
	n := &modeNeeds[mode]
	middle := P(1) << uint(depth-1)
	if n.left {
		size := 4 * b.height
		left := e.left[1:]
		switch {
		case b.hasLeft:
			visible := min(size, 4*(b.endY-b.y))
			loadColumn(left[:size], b.pix[b.start-1:], b.stride, visible)
		case b.hasAbove:
			fill(left[:size], b.above[b.aboveStart])
		default:
			fill(left[:size], middle+1)
		}
		if n.bottomLeft {
			rest := left[size : 2*size]
			if b.hasLeft && b.hasBottomLeft && b.y+b.height < b.endY {
				loadColumn(rest, b.pix[b.start+size*b.stride-1:], b.stride, min(size, 4*(b.endY-b.y-b.height)))
			} else {
				fill(rest, left[size-1])
			}
		}
	}
	if n.above {
		size := 4 * b.width
		above := e.above[1:]
		switch {
		case b.hasAbove:
			total := size
			if n.topRight && b.hasTopRight && b.x+b.width < b.endX {
				total = 2 * size
			}
			visible := min(total, 4*(b.endX-b.x))
			copy(above[:visible], b.above[b.aboveStart:])
			fill(above[visible:total], above[visible-1])
			size = total
		case b.hasLeft:
			fill(above[:size], b.pix[b.start-1])
		default:
			fill(above[:size], middle-1)
		}
		if n.topRight && size == 4*b.width {
			fill(above[size:2*size], above[size-1])
		}
	}
	if n.corner {
		corner := middle
		switch {
		case b.hasAbove && b.hasLeft:
			corner = b.above[b.aboveStart-1]
		case b.hasAbove:
			corner = b.above[b.aboveStart]
		case b.hasLeft:
			corner = b.pix[b.start-1]
		}
		e.above[0], e.left[0] = corner, corner
	}
}

// loadColumn copies a column of samples to a list. It repeats the last sample to fill the list.
//
// Parameters:
//   - dst: the list.
//   - src: the samples from the start of the column.
//   - stride: the distance between two samples of the column.
//   - visible: the number of samples in the column.
func loadColumn[P sample](dst, src []P, stride, visible int) {
	for i := range dst[:visible] {
		dst[i] = src[i*stride]
	}
	fill(dst[visible:], dst[visible-1])
}

// intraOptions has the properties of a prediction that only some modes use.
type intraOptions struct {
	angle          int
	filtersEdges   bool // The sequence permits a filter for the adjacent samples.
	isSmooth       bool // An adjacent block has a smooth mode.
	set            int  // The set of filters for modeFilter.
	limitX, limitY int  // The size of the part in the frame, in samples.
	most           int32
}

// predictIntra makes the samples of a block.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - e: the adjacent samples.
//   - width, height: the size.
//   - mode: the mode.
//   - o: the other properties.
func (p *samplePainter[P]) predictIntra(dst []P, stride int, e *edge[P], width, height int, mode uint8, o *intraOptions) {
	above, left := e.above[1:], e.left[1:]
	switch mode {
	case modeVertical:
		for y := range height {
			copy(dst[y*stride:][:width], above)
		}
	case modeHorizontal:
		for y := range height {
			fill(dst[y*stride:][:width], left[y])
		}
	case modePaeth:
		p.paeth(dst, stride, e, width, height)
	case modeSmooth, modeSmoothVertical, modeSmoothHorizontal:
		p.smooth(dst, stride, e, width, height, mode)
	case modeFilter:
		p.recursive(dst, stride, e, width, height, o)
	case modeAngle1:
		list, last, step := e.side(&e.above, &e.wideAbove, width+height, width+min(width, height), width+height, 90-o.angle, width+height, o)
		p.project(dst, 1, stride, list[step:], last-step, step, int(angleSteps[o.angle>>1])*step, width, height)
	case modeAngle3:
		list, last, step := e.side(&e.left, &e.wideLeft, width+height, height+min(width, height), width+height, o.angle-180, width+height, o)
		p.project(dst, stride, 1, list[step:], last-step, step, int(angleSteps[(270-o.angle)>>1])*step, height, width)
	case modeAngle2:
		p.projectBoth(dst, stride, e, width, height, o)
	default:
		mean := P(e.mean(width, height, mode, o.most))
		for y := range height {
			fill(dst[y*stride:][:width], mean)
		}
	}
}

// mean returns the mean of the available adjacent samples.
//
// Parameters:
//   - width, height: the size of the block.
//   - mode: the mode that selects the samples.
//   - most: the largest value of a sample.
func (e *edge[P]) mean(width, height int, mode uint8, most int32) int32 {
	var sum, count uint32
	if mode == modeMean || mode == modeAboveMean {
		for _, v := range e.above[1:][:width] {
			sum += uint32(v)
		}
		count += uint32(width)
	}
	if mode == modeMean || mode == modeLeftMean {
		for _, v := range e.left[1:][:height] {
			sum += uint32(v)
		}
		count += uint32(height)
	}
	if count == 0 {
		return (most + 1) >> 1
	}
	return int32((sum + count>>1) / count)
}

// paethRow makes a row of a block with modePaeth.
//
// Parameters:
//   - dst: the row.
//   - above: the samples above the block.
//   - left: the sample at the left of the row.
//   - corner: the sample at the corner.
func paethRow[P sample](dst, above []P, left, corner P) {
	above = above[:len(dst)]
	fromLeft := int32(left) - int32(corner)
	for x, v := range above {
		toTop := int32(v) - int32(corner)
		toLeft, toAbove, toCorner := abs(toTop), abs(fromLeft), abs(fromLeft+toTop)
		switch {
		case toLeft <= toAbove && toLeft <= toCorner:
			dst[x] = left
		case toAbove <= toCorner:
			dst[x] = v
		default:
			dst[x] = corner
		}
	}
}

// paeth uses for each sample the adjacent sample that is nearest to above + left - corner.
//
// Parameters: refer to predictIntra.
func (p *samplePainter[P]) paeth(dst []P, stride int, e *edge[P], width, height int) {
	for y := range height {
		paethRow(dst[y*stride:][:width], e.above[1:], e.left[1+y], e.left[0])
	}
}

// smooth interpolates between the adjacent samples and the last adjacent samples of the other side.
//
// Parameters: refer to predictIntra.
func (p *samplePainter[P]) smooth(dst []P, stride int, e *edge[P], width, height int, mode uint8) {
	above, left := e.above[1:][:width], e.left[1:][:height]
	right, bottom := uint32(above[width-1]), uint32(left[height-1])
	across, down := smoothWeights[width:][:width], smoothWeights[height:][:height]
	for y := range height {
		row := dst[y*stride:][:width]
		weight, side := uint32(down[y]), uint32(left[y])
		switch mode {
		case modeSmoothVertical:
			rest := (256-weight)*bottom + 128
			for x, v := range above {
				row[x] = P((weight*uint32(v) + rest) >> 8)
			}
		case modeSmoothHorizontal:
			for x, w := range across {
				row[x] = P((uint32(w)*side + (256-uint32(w))*right + 128) >> 8)
			}
		default:
			rest := (256-weight)*bottom + 256
			for x, v := range above {
				w := uint32(across[x])
				row[x] = P((weight*uint32(v) + rest + w*side + (256-w)*right) >> 9)
			}
		}
	}
}

// recursive makes blocks of 4x2 samples. Each block uses the samples of the blocks above and at the left.
//
// Parameters: refer to predictIntra.
func (p *samplePainter[P]) recursive(dst []P, stride int, e *edge[P], width, height int, o *intraOptions) {
	taps := &recursiveTaps[o.set]
	above := e.above[:1+width]
	for y := 0; y < height; y += 2 {
		upper, lower := dst[y*stride:][:width], dst[(y+1)*stride:][:width]
		corner, left0, left1 := int32(e.left[y]), int32(e.left[1+y]), int32(e.left[2+y])
		for x := 0; x < width; x += 4 {
			top := above[len(above)-width+x:][:4]
			v := [7]int32{corner, int32(top[0]), int32(top[1]), int32(top[2]), int32(top[3]), left0, left1}
			for i := range taps {
				sum := int32(8)
				for k, w := range &taps[i] {
					sum += int32(w) * v[k]
				}
				row := upper
				if i >= 4 {
					row = lower
				}
				row[x+i&3] = limit[P](sum>>4, o.most)
			}
			corner, left0, left1 = v[4], int32(upper[x+3]), int32(lower[x+3])
		}
		above = lower
	}
}

// edgeStrength returns the strength of the filter for the adjacent samples.
//
// Parameters:
//   - size: the sum of the width and the height of the block.
//   - angle: the difference between the angle and the vertical or horizontal direction.
//   - isSmooth: true if an adjacent block has a smooth mode.
func edgeStrength(size, angle int, isSmooth bool) int {
	// steps has the smallest angle for the strengths 1, 2 and 3. The value 90 is not possible.
	var steps [3]int
	switch {
	case isSmooth && size <= 8:
		steps = [3]int{40, 64, 90}
	case isSmooth && size <= 16:
		steps = [3]int{20, 48, 90}
	case isSmooth && size <= 24:
		steps = [3]int{4, 4, 4}
	case isSmooth || size > 32:
	case size <= 8:
		steps = [3]int{56, 90, 90}
	case size <= 16:
		steps = [3]int{40, 90, 90}
	case size <= 24:
		steps = [3]int{8, 16, 32}
	default:
		steps = [3]int{0, 4, 32}
	}
	strength := 0
	for _, step := range steps {
		strength += number(angle >= step)
	}
	return strength
}

// edgeTaps has the filters for the adjacent samples. The index is the strength minus one.
var edgeTaps = [3][3]int32{{0, 4, 8}, {0, 5, 6}, {2, 4, 4}}

// side filters the adjacent samples of one side for a directional mode. It returns the list to use, the position of the last sample
// in the list, and the number of elements for each sample. The first element is the corner.
//
// Parameters:
//   - in: the samples.
//   - out: memory for the result.
//   - count: the number of samples in the result without the corner.
//   - available: the position of the last sample in the list. The function uses it again for the samples after it.
//   - limited: the function does not filter samples after this position.
//   - angle: the difference between the angle and the direction of the side.
//   - size: the sum of the width and the height of the block.
//   - o: the other properties.
func (e *edge[P]) side(in, out *[1 + 128 + vectorPadding]P, count, available, limited, angle, size int, o *intraOptions) (list []P, last, step int) {
	if !o.filtersEdges {
		return in[:], available, 1
	}
	at := func(i int) int32 { return int32(in[clip(i, 0, available)]) }
	if angle < 40 && size <= 16>>uint(number(o.isSmooth)) {
		for i := range count {
			out[2*i] = P(at(i))
			out[2*i+1] = limit[P]((9*(at(i)+at(i+1))-at(i-1)-at(i+2)+8)>>4, o.most)
		}
		out[2*count] = P(at(count))
		return out[:], 2 * count, 2
	}
	strength := edgeStrength(size, angle, o.isSmooth)
	if strength == 0 {
		return in[:], available, 1
	}
	taps := &edgeTaps[strength-1]
	out[0] = in[0]
	for i := 1; i <= count; i++ {
		v := at(i)
		if i <= limited {
			v = (taps[2]*v + taps[1]*(at(i-1)+at(i+1)) + taps[0]*(at(i-2)+at(i+2)) + 8) >> 4
		}
		out[i] = P(v)
	}
	return out[:], count, 1
}

// project makes the samples for an angle that uses only one side. The samples along the side are a line, and each subsequent line
// has a larger distance to the side.
//
// Parameters:
//   - dst: the samples.
//   - along: the distance between two samples of a line.
//   - across: the distance between two lines.
//   - side: the adjacent samples.
//   - last: the position of the last sample in side.
//   - step: the distance in side for the subsequent sample.
//   - slope: the distance in side for the subsequent line, in units of 1/64 element.
//   - length, lines: the number of samples in a line, and the number of lines.
func (p *samplePainter[P]) project(dst []P, along, across int, side []P, last, step, slope, length, lines int) {
	for y := range lines {
		position := slope * (y + 1)
		weight := uint32(position & 0x3e)
		at := position >> 6
		to := y * across
		for x := range length {
			v := uint32(side[last])
			if at < last {
				v = (uint32(side[at])*(64-weight) + uint32(side[at+1])*weight + 32) >> 6
			}
			dst[to+x*along] = P(v)
			at += step
		}
	}
}

// projectBoth makes the samples for an angle that uses the two sides.
//
// Parameters: refer to predictIntra.
func (p *samplePainter[P]) projectBoth(dst []P, stride int, e *edge[P], width, height int, o *intraOptions) {
	if o.filtersEdges && width+height >= 24 {
		corner := P((5*(int32(e.above[1])+int32(e.left[1])) + 6*int32(e.above[0]) + 8) >> 4)
		e.above[0], e.left[0] = corner, corner
	}
	above, _, stepX := e.side(&e.above, &e.wideAbove, width, width, o.limitX, o.angle-90, width+height, o)
	left, _, stepY := e.side(&e.left, &e.wideLeft, height, height, o.limitY, 180-o.angle, width+height, o)
	slopeX, slopeY := int(angleSteps[(180-o.angle)>>1])*stepX, int(angleSteps[(o.angle-90)>>1])*stepY
	for y := range height {
		position := stepX<<6 - slopeX*(y+1)
		at, weight := position>>6, uint32(position&0x3e)
		row := dst[y*stride:][:width]
		for x := range row {
			list, i, w := above, at+x*stepX, weight
			if i < 0 {
				down := y*stepY<<6 - slopeY*(x+1)
				list, i, w = left, down>>6+stepY, uint32(down&0x3e)
			}
			row[x] = P((uint32(list[i])*(64-w) + uint32(list[i+1])*w + 32) >> 6)
		}
	}
}

// lumaDifferences finds the differences of the luma samples from their mean, with the resolution of a plane for chroma.
//
// Parameters:
//   - dst: receives the differences. The rows are contiguous.
//   - src: the luma samples.
//   - stride: the distance between two rows of src.
//   - width, height: the size of the block for chroma.
//   - visibleX, visibleY: the size of the part with luma samples. The function repeats the last column and the last row.
//   - smallX, smallY: 1 if chroma has half of the samples in this direction.
func (p *samplePainter[P]) lumaDifferences(dst []int16, src []P, stride, width, height, visibleX, visibleY, smallX, smallY int) {
	shift := uint(3 - smallX - smallY)
	sum := int32(0)
	for y := range height {
		row := dst[y*width:][:width]
		if y >= visibleY {
			copy(row, dst[(y-1)*width:])
		} else {
			upper := src[y<<uint(smallY)*stride:]
			lower := upper[smallY*stride:]
			for x := range visibleX {
				i := x << uint(smallX)
				v := int32(upper[i])
				if smallX != 0 {
					v += int32(upper[i+1])
				}
				if smallY != 0 {
					v += int32(lower[i]) + int32(lower[i+1])
				}
				row[x] = int16(v << shift)
			}
			fill(row[visibleX:], row[visibleX-1])
		}
		for _, v := range row {
			sum += int32(v)
		}
	}
	log2 := uint(bits.TrailingZeros(uint(width * height)))
	mean := int16((sum + 1<<log2>>1) >> log2)
	for i := range dst[:width*height] {
		dst[i] -= mean
	}
}

// predictFromLuma makes the samples of a block for chroma from the differences of the luma samples.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - differences: the result of lumaDifferences.
//   - width, height: the size.
//   - mean: the mean of the samples.
//   - factor: the factor for the differences.
//   - most: the largest value of a sample.
func (p *samplePainter[P]) predictFromLuma(dst []P, stride int, differences []int16, width, height int, mean, factor, most int32) {
	for y := range height {
		row := dst[y*stride:][:width]
		for x, d := range differences[y*width:][:width] {
			v := int32(d) * factor
			row[x] = limit[P](mean+withSign((abs(v)+32)>>6, v), most)
		}
	}
}

// paintPalette makes the samples of a block from the colors of a palette.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - palette: the colors.
//   - indexes: the index of the color for each sample.
//   - width: the width.
func paintPalette[P sample](dst []P, stride int, palette *[8]uint16, indexes []uint8, width int) {
	for y := range len(indexes) / width {
		row := dst[y*stride:][:width]
		for x, i := range indexes[y*width:][:width] {
			row[x] = P(palette[i&7])
		}
	}
}
