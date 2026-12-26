// The filters for a row of macroblocks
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

// Ported to Go from encoder/encoder.c and common/mc.c in x264 core 165, commit b35605ac.

package x264

// rowFilter tells which steps are necessary for a row of macroblocks.
type rowFilter struct {
	deblock, halfPixels, copyFields, border, measure bool
}

// selectFilters returns the steps for a row.
//
// Parameters:
//   - pass: refer to [coder.filterRow].
//   - inner: the row is not at the start of a slice below a different slice.
func (h *coder[P]) selectFilters(pass int, inner bool) rowFilter {
	f := rowFilter{
		deblock: h.filtersPicture(), halfPixels: h.output.kept, copyFields: h.param.Interlaced, border: h.output.kept, measure: true,
	}
	if !h.param.SlicedThreads {
		return f
	}
	full := h.param.FullReconstruction
	switch pass {
	case 0:
		f.deblock = f.deblock && full
		f.halfPixels, f.copyFields, f.border = false, false, false
	case 1:
		f.deblock = f.deblock && !full
		f.halfPixels = f.halfPixels && inner
		f.measure = false
	case 2:
		f.deblock, f.copyFields, f.border, f.measure = false, false, false, false
	}
	return f
}

// filterRow completes a row of macroblocks of the decoded picture. It operates on the row above the given row.
//
// Parameters:
//   - y: the next row to encode.
//   - pass: 0 during the encoding. For slices in different threads, 1 after the encoding of the slice, and 2 for the rows
//     between two slices.
func (h *coder[P]) filterRow(y, pass int) {
	f, pair := h.output, toInt(h.header.mbaff)
	row := y - 1<<pair
	if y&pair != 0 || row < h.sliceStart {
		return
	}
	start, end := row == h.sliceStart, y == h.sliceEnd
	steps := h.selectFilters(pass, !(start && row > 0))
	// The deblocking filter of the next row changes the last four rows of pixels.
	first, last := 16*row-4*toInt(!start), 16*y-4*toInt(!end)
	if steps.deblock {
		for i := row; i < y; i += 1 << pair {
			h.deblockRow(i)
		}
	}
	if steps.copyFields {
		for i := range f.planeCount {
			_, shift := h.planeShape(i)
			for line := first >> shift; line < last>>shift; line++ {
				at := f.at[i] + line*f.stride
				copy(f.fieldPlanes[i][at:at+f.width], f.planes[i][at:])
			}
		}
	}
	if steps.border {
		h.expandBorder(f, row)
	}
	if steps.halfPixels && h.param.Analysis.Subpixel != 0 {
		complete := y == h.mb.height
		h.interpolate(f, row, complete)
		h.expandFiltered(f, row, complete)
	}
	if pair != 0 && pass == 0 {
		h.borders[0], h.borders[3] = h.borders[3], h.borders[0]
		h.borders[1], h.borders[4] = h.borders[4], h.borders[1]
	}
	if h.frameThreads > 1 && f.kept {
		f.progress.broadcast(16*y + pick(end, 10000, -(threadHeight<<pair)))
	}
	if steps.measure {
		h.measureRows(first, min(last, h.param.Height), start)
	}
}

// interpolate calculates the pictures with half pixels, and the sums for the exhaustive search.
//
// Parameters:
//   - f: the decoded picture.
//   - row: the row of macroblocks.
//   - end: this is the last row.
func (h *coder[P]) interpolate(f *frame[P], row int, end bool) {
	interlaced := toInt(h.param.Interlaced)
	if row&interlaced != 0 {
		return
	}
	// The deblocking filter and the interpolation need 7 rows of the next macroblock.
	start := 16*row - 8
	height := pick(end, f.lines[0]+16*interlaced, 16*(row+interlaced)) + 8
	for i := range pick(h.sps.chroma == chroma444, 3, 1) {
		at := f.at[i] - 8
		if interlaced == 0 || h.mb.adaptiveFields {
			h.k.halfPlanes(&f.filtered[i], at+start*f.stride, f.stride, f.width+16, height-start, h.scratch.half)
		}
		if interlaced != 0 {
			startField, endField := 8*row-8, pick(end, f.lines[i], 16*row)>>1+8
			for field := range 2 {
				h.k.halfPlanes(
					&f.fieldFiltered[i], at+(2*startField+field)*f.stride, 2*f.stride, f.width+16, endField-startField, h.scratch.half,
				)
			}
		}
	}
	if f.integral != nil {
		h.sumBlocks(f, start, height, end)
	}
}

// sumBlocks calculates the sums of the blocks for the exhaustive search.
//
// Parameters:
//   - f: the decoded picture.
//   - start, height: the first row of pixels, and the row after the last one.
//   - end: this is the last part of the picture.
func (h *coder[P]) sumBlocks(f *frame[P], start, height int, end bool) {
	stride, first := f.stride, f.at[0]-padColumns
	if start < 0 {
		start = -padRows
		clear(f.integral[first+start*stride:][:stride])
	}
	if end {
		height += padRows - 9
	}
	size := pick(h.frames.haveSmallExhaustive, 4, 8)
	for y := start; y < height; y++ {
		at := first + y*stride
		sumRow(f.integral[at:], f.planes[0][at:], stride, size)
		if y < 8-padRows {
			continue
		}
		at -= 7 * stride
		if size == 4 {
			sumColumns4(f.integral[at:], f.integral[at+len(f.planes[0]):], stride)
		} else {
			sumColumns8(f.integral[at:], stride)
		}
	}
}

// measureRows compares some rows of the decoded picture with the source picture.
//
// Parameters:
//   - first, last: the first row of pixels, and the row after the last one.
//   - start: this is the first part of a slice.
func (h *coder[P]) measureRows(first, last int, start bool) {
	a, b, width, errors := h.output, h.source, h.param.Width, &h.stat.squaredErrors
	if h.param.Analysis.PSNR {
		for i := range pick(h.sps.chroma == chroma444, 3, 1) {
			at, other := a.at[i]+first*a.stride, b.at[i]+first*b.stride
			errors[i] += int64(h.k.ssdPlane(a.planes[i][at:], a.stride, b.planes[i][other:], b.stride, width, last-first))
		}
		if pairs, shift := h.planeShape(1); pairs {
			at, other := a.at[1]+first>>shift*a.stride, b.at[1]+first>>shift*b.stride
			blue, red := ssdChroma(a.planes[1][at:], a.stride, b.planes[1][other:], b.stride, width>>1, (last-first)>>shift)
			errors[1] += int64(blue)
			errors[2] += int64(red)
		}
	}
	if h.param.Analysis.SSIM {
		// The offset of two pixels puts the edges of the transform blocks inside the compared blocks.
		first += pick(start, 2, -6)
		at, other := a.at[0]+first*a.stride+2, b.at[0]+first*b.stride+2
		sum, count := h.k.similarityRows(a.planes[0][at:], a.stride, b.planes[0][other:], b.stride, width-2, last-first)
		h.stat.ssim += float64(sum)
		h.stat.ssimCount += count
	}
}
