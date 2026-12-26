// Tiles and slices of a VVC picture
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

// Ported to Go from libavcodec/cbs_h266.h and libavcodec/cbs_h266_syntax_template.c in FFmpeg 9.1.

package vvc

import "github.com/avsuite-go/ffmpeg/avcodec/cbs"

// RawTiles tells how the encoder divides the picture into tiles and slices. The unit of all sizes is a block of the largest
// size, or a tile.
type RawTiles struct {
	Log2CTUSizeMinus5                 int
	TileColumnWidthMinus1             []int // The last size applies to all other columns.
	TileRowHeightMinus1               []int
	LoopFilterAcrossTilesEnabledFlag  bool
	RectSliceFlag                     bool
	SingleSlicePerSubpicFlag          bool
	TileIdxDeltaPresentFlag           bool
	Slices                            []RawRectSlice // It is empty if each subpicture is one slice, or if slices are lists of tiles.
	LoopFilterAcrossSlicesEnabledFlag bool

	columnWidths, rowHeights []int // The sizes of all columns and rows.
	subpicSlices             []int // The number of slices in each subpicture.
}

// RawRectSlice is a slice with the shape of a rectangle.
type RawRectSlice struct {
	WidthInTilesMinus1, HeightInTilesMinus1 int
	NumExpSlicesInTile                      int // The number of slices in the tile that have a height in the data.
	ExpHeightInCTUsMinus1                   int
	TileIdxDelta                            int

	x, y, height int
}

// tiles returns the number of tiles in the picture.
func (h *RawTiles) tiles() int { return len(h.columnWidths) * len(h.rowHeights) }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
//   - width, height: the size of the picture.
func (h *RawTiles) code(c *cbs.Coder, sps *RawSPS, width, height int) {
	c.Range(2, "pps_log2_ctu_size_minus5", &h.Log2CTUSizeMinus5, sps.Log2CTUSizeMinus5, sps.Log2CTUSizeMinus5)
	lastColumn, lastRow := len(h.TileColumnWidthMinus1)-1, len(h.TileRowHeightMinus1)-1
	c.UE("pps_num_exp_tile_columns_minus1", &lastColumn, 0, min(width, mostTileCols)-1)
	c.UE("pps_num_exp_tile_rows_minus1", &lastRow, 0, min(height, mostTiles)-1)
	h.columnWidths = codeTileSizes(c, "pps_tile_column_width_minus1", cbs.Sized(c, &h.TileColumnWidthMinus1, lastColumn+1), width, mostTileCols)
	h.rowHeights = codeTileSizes(c, "pps_tile_row_height_minus1", cbs.Sized(c, &h.TileRowHeightMinus1, lastRow+1), height, mostTiles)
	if h.tiles() > mostTiles {
		c.Fail("the picture has %d tiles, but the limit is %d", h.tiles(), mostTiles)
	}

	c.FlagIf(h.tiles() > 1, "pps_loop_filter_across_tiles_enabled_flag", &h.LoopFilterAcrossTilesEnabledFlag, false)
	c.FlagIf(h.tiles() > 1, "pps_rect_slice_flag", &h.RectSliceFlag, true)
	c.FlagIf(h.RectSliceFlag, "pps_single_slice_per_subpic_flag", &h.SingleSlicePerSubpicFlag, true)
	h.subpicSlices = make([]int, len(sps.Subpics))
	if h.SingleSlicePerSubpicFlag {
		for i := range h.subpicSlices {
			h.subpicSlices[i] = 1
		}
	} else {
		h.codeSlices(c)
		h.countSlices(c, sps)
	}
	c.FlagIf(h.SingleSlicePerSubpicFlag || len(h.Slices) > 1, "pps_loop_filter_across_slices_enabled_flag",
		&h.LoopFilterAcrossSlicesEnabledFlag, false)
}

// codeTileSizes codes the sizes of the tiles in one direction, and returns the sizes of all tiles.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - sizes: the elements. The last one applies to all other tiles.
//   - full: the size of the picture.
//   - most: the largest number of tiles.
func codeTileSizes(c *cbs.Coder, name string, sizes []int, full, most int) (all []int) {
	left := full
	for i := range sizes {
		c.UE(name, &sizes[i], 0, left-1, i)
		all = append(all, sizes[i]+1)
		left -= sizes[i] + 1
	}
	for left > 0 {
		if len(all) == most {
			c.Fail("the picture has too many tiles")
		}
		size := min(left, all[len(all)-1])
		all = append(all, size)
		left -= size
	}
	return all
}

// sum returns the sum of the sizes of some tiles.
//
// Parameters:
//   - sizes: the sizes.
//   - first: the first tile.
//   - count: the number of tiles.
func sum(sizes []int, first, count int) (total int) {
	for _, size := range sizes[first:min(first+count, len(sizes))] {
		total += size
	}
	return total
}

// codeSlices codes the slices that are rectangles.
//
// Parameters:
//   - c: the coder.
func (h *RawTiles) codeSlices(c *cbs.Coder) {
	last := len(h.Slices) - 1
	c.UE("pps_num_slices_in_pic_minus1", &last, 0, mostSlices-1)
	c.FlagIf(last > 1, "pps_tile_idx_delta_present_flag", &h.TileIdxDeltaPresentFlag, false)
	slices := cbs.Sized(c, &h.Slices, last+1)
	tile := 0
	for i := 0; i <= last; i++ {
		s := &slices[i]
		column, row := tile%len(h.columnWidths), tile/len(h.columnWidths)
		if row >= len(h.rowHeights) {
			c.Fail("the slice %d is not in the picture", i)
		}
		s.x, s.y = sum(h.columnWidths, 0, column), sum(h.rowHeights, 0, row)
		if i == last {
			// The last slice goes to the end of the picture.
			s.WidthInTilesMinus1 = len(h.columnWidths) - column - 1
			s.HeightInTilesMinus1 = len(h.rowHeights) - row - 1
			s.height = sum(h.rowHeights, row, s.HeightInTilesMinus1+1)
			c.Infer("pps_num_exp_slices_in_tile", &s.NumExpSlicesInTile, 0)
			return
		}

		h.codeShape(c, i, column, row)
		if s.WidthInTilesMinus1 == 0 && s.HeightInTilesMinus1 == 0 && h.rowHeights[row] > 1 {
			i += codeTileSlices(c, slices, i, h.rowHeights[row]) - 1
			if i >= last {
				return
			}
		} else {
			c.Infer("pps_num_exp_slices_in_tile", &s.NumExpSlicesInTile, 0)
			s.height = sum(h.rowHeights, row, s.HeightInTilesMinus1+1)
		}

		// A tile can have more than one slice. The next elements are those of its last slice.
		s = &slices[i]
		if h.TileIdxDeltaPresentFlag {
			c.SE("pps_tile_idx_delta_val", &s.TileIdxDelta, -tile, h.tiles()-1-tile, i)
			tile += s.TileIdxDelta
			continue
		}
		c.Infer("pps_tile_idx_delta_val", &s.TileIdxDelta, 0)
		if tile += s.WidthInTilesMinus1 + 1; tile%len(h.columnWidths) == 0 {
			tile += s.HeightInTilesMinus1 * len(h.columnWidths)
		}
	}
}

// codeShape codes the size of a slice as a number of tiles.
//
// Parameters:
//   - c: the coder.
//   - i: the number of the slice.
//   - column, row: the position of its first tile.
func (h *RawTiles) codeShape(c *cbs.Coder, i, column, row int) {
	s := &h.Slices[i]
	if mostWidth := len(h.columnWidths) - 1 - column; mostWidth > 0 {
		c.UE("pps_slice_width_in_tiles_minus1", &s.WidthInTilesMinus1, 0, mostWidth, i)
	} else {
		c.Infer("pps_slice_width_in_tiles_minus1", &s.WidthInTilesMinus1, 0)
	}
	mostHeight := len(h.rowHeights) - 1 - row
	switch {
	case mostHeight == 0:
		c.Infer("pps_slice_height_in_tiles_minus1", &s.HeightInTilesMinus1, 0)
	case h.TileIdxDeltaPresentFlag || column == 0:
		c.UE("pps_slice_height_in_tiles_minus1", &s.HeightInTilesMinus1, 0, mostHeight, i)
	default: // All slices in a row have the same height.
		c.Infer("pps_slice_height_in_tiles_minus1", &s.HeightInTilesMinus1, h.Slices[i-1].HeightInTilesMinus1)
	}
}

// codeTileSlices codes the heights of the slices in one tile. The result is the number of slices.
//
// Parameters:
//   - c: the coder.
//   - slices: the slices of the picture.
//   - i: the number of the first slice of the tile.
//   - left: the height of the tile.
func codeTileSlices(c *cbs.Coder, slices []RawRectSlice, i, left int) int {
	first := slices[i]
	c.UE("pps_num_exp_slices_in_tile", &first.NumExpSlicesInTile, 0, left-1, i)
	slices[i].NumExpSlicesInTile = first.NumExpSlicesInTile
	if first.NumExpSlicesInTile == 0 {
		slices[i].height = left
		return 1
	}
	y, count := first.y, 0
	add := func(height int) {
		s := &slices[i+count]
		s.x, s.y, s.height = first.x, y, height
		y, left = y+height, left-height
		count++
	}
	if i+first.NumExpSlicesInTile > len(slices) {
		c.Fail("the tile has more slices than the picture")
	}
	height := 0
	for j := range first.NumExpSlicesInTile {
		v := &slices[i+j].ExpHeightInCTUsMinus1
		c.UE("pps_exp_slice_height_in_ctus_minus1", v, 0, left-(first.NumExpSlicesInTile-j), i, j)
		height = *v + 1
		add(height)
	}
	// The other slices of the tile have the last height.
	if more := (left + height - 1) / height; i+count+more > len(slices) {
		c.Fail("the tile has more slices than the picture")
	}
	for left > 0 {
		add(min(left, height))
	}
	return count
}

// countSlices finds the number of slices in each subpicture.
//
// Parameters:
//   - c: the coder. It stops if a slice is not in a subpicture, or if a subpicture has no slice.
//   - sps: the sequence.
func (h *RawTiles) countSlices(c *cbs.Coder, sps *RawSPS) {
	total := 0
	for i, p := range sps.Subpics {
		for _, s := range h.Slices {
			if s.x >= p.CTUTopLeftX && s.x <= p.CTUTopLeftX+p.WidthMinus1 && s.y >= p.CTUTopLeftY && s.y <= p.CTUTopLeftY+p.HeightMinus1 {
				h.subpicSlices[i]++
			}
		}
		if h.subpicSlices[i] == 0 {
			c.Fail("the subpicture %d has no slice", i)
		}
		total += h.subpicSlices[i]
	}
	if total != len(h.Slices) {
		c.Fail("the subpictures have %d slices, but the picture has %d", total, len(h.Slices))
	}
}

// tilesInSlice returns the number of columns of tiles in a rectangular slice, and the number of its parts in each column. A
// part is a row of blocks or a tile.
//
// Parameters:
//   - sps: the sequence.
//   - slice: the number of the slice in the picture.
//   - byRow: true if each row of blocks is a part.
func (h *RawTiles) tilesInSlice(sps *RawSPS, slice int, byRow bool) (columns, parts int) {
	if !h.SingleSlicePerSubpicFlag {
		s := &h.Slices[slice]
		if byRow {
			return s.WidthInTilesMinus1 + 1, s.height
		}
		return s.WidthInTilesMinus1 + 1, s.HeightInTilesMinus1 + 1
	}
	p := RawSubpicture{WidthMinus1: sum(h.columnWidths, 0, len(h.columnWidths)) - 1, HeightMinus1: sum(h.rowHeights, 0, len(h.rowHeights)) - 1}
	if sps.SubpicInfoPresentFlag {
		p = sps.Subpics[slice]
	}
	columns = countTiles(h.columnWidths, p.CTUTopLeftX, p.WidthMinus1+1)
	if byRow {
		return columns, p.HeightMinus1 + 1
	}
	return columns, countTiles(h.rowHeights, p.CTUTopLeftY, p.HeightMinus1+1)
}

// countTiles returns the number of tiles in a part of the picture.
//
// Parameters:
//   - sizes: the sizes of all tiles in this direction.
//   - start, size: the part.
func countTiles(sizes []int, start, size int) (count int) {
	position := 0
	for _, tile := range sizes {
		if position >= start && position < start+size {
			count++
		}
		position += tile
	}
	return count
}
