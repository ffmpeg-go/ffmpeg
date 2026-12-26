// The prediction without loss of information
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

// Ported to Go from encoder/macroblock.c in x264 core 165, commit b35605ac.

package x264

// predictShifted writes the prediction of a block without loss of information. Each sample is the sample of the source above it
// or to the left of it. The first row or column comes from the neighbors.
//
// Parameters:
//   - plane: the plane.
//   - source, output: the positions of the block in the copies of the macroblock.
//   - width, height: the size of the block.
//   - edge: the neighbors.
//   - vertical: use the samples above.
func (m *macroblock[P]) predictShifted(plane, source, output, width, height int, edge []P, vertical bool) {
	src, dst := m.source(plane, source), m.output(plane, output)
	for y := range height {
		row := dst[y*outputStride:][:width]
		switch {
		case !vertical:
			row[0] = edge[y]
			copy(row[1:], src[y*sourceStride:])
		case y == 0:
			copy(row, edge)
		default:
			copy(row, src[(y-1)*sourceStride:])
		}
	}
}

// neighborsOf returns the decoded samples above a block, or to the left of it.
//
// Parameters:
//   - plane: the plane.
//   - offset: the position of the block in the output.
//   - count: the number of samples.
//   - vertical: get the samples above.
func (m *macroblock[P]) neighborsOf(plane, offset, count int, vertical bool) (edge [16]P) {
	p := m.around(plane, offset)
	if vertical {
		copy(edge[:count], p[1:])
		return edge
	}
	for y := range edge[:count] {
		edge[y] = p[(y+1)*outputStride]
	}
	return edge
}

// predictLossless4 writes the prediction of a block of 4x4 pixels without loss of information.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 15.
//   - mode: the mode.
func (h *coder[P]) predictLossless4(plane, index, mode int) {
	if mode != predictV && mode != predictH {
		h.predict4[mode](h.mb.around(plane, outputOffset[index]))
		return
	}
	edge := h.mb.neighborsOf(plane, outputOffset[index], 4, mode == predictV)
	h.mb.predictShifted(plane, sourceOffset[index], outputOffset[index], 4, 4, edge[:], mode == predictV)
}

// predictLossless8 writes the prediction of a block of 8x8 pixels without loss of information.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
//   - mode: the mode.
//   - edges: the filtered neighbors.
func (h *coder[P]) predictLossless8(plane, index, mode int, edges *edges8[P]) {
	source, output := sourceOffset[4*index], outputOffset[4*index]
	switch mode {
	case predictV:
		h.mb.predictShifted(plane, source, output, 8, 8, edges[16:], true)
	case predictH:
		var left [8]P
		for i := range left {
			left[i] = edges[14-i]
		}
		h.mb.predictShifted(plane, source, output, 8, 8, left[:], false)
	default:
		predict8x8(h.mb.output(plane, output), edges, mode)
	}
}

// predictLossless16 writes the prediction of a block of 16x16 pixels without loss of information.
//
// Parameters:
//   - plane: the plane.
//   - mode: the mode.
func (h *coder[P]) predictLossless16(plane, mode int) {
	if mode != predict16V && mode != predict16H {
		h.predict16[mode](h.mb.around(plane, 0))
		return
	}
	edge := h.mb.neighborsOf(plane, 0, 16, mode == predict16V)
	h.mb.predictShifted(plane, 0, 0, 16, 16, edge[:], mode == predict16V)
}

// predictLosslessChroma writes the prediction of a plane of the chroma without loss of information.
//
// Parameters:
//   - plane: the plane.
//   - mode: the mode.
func (h *coder[P]) predictLosslessChroma(plane, mode int) {
	if mode != predictChromaV && mode != predictChromaH {
		h.predictChroma[mode](h.mb.around(plane, 0))
		return
	}
	height := 16 >> h.chromaShiftY
	count := height
	if mode == predictChromaV {
		count = 8
	}
	edge := h.mb.neighborsOf(plane, 0, count, mode == predictChromaV)
	h.mb.predictShifted(plane, 0, 0, 8, height, edge[:], mode == predictChromaV)
}
