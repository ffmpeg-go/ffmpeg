// Headers of APV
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

// Ported to Go from libavcodec/cbs_apv.c, cbs_apv.h, cbs_apv_syntax_template.c and apv.h in FFmpeg 9.1.

// Package apv contains the syntax and the parser of Advanced Professional Video (APV), and the filter that changes its headers.
package apv

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	cbs.Register(avcodec.APV, func() cbs.Codec { return new(syntax) })
}

// Signature is at the start of each access unit. It contains the letters "aPv1".
const Signature = 0x61507631

// These are the types of units.
const (
	UnitPrimaryFrame    = 1
	UnitNonPrimaryFrame = 2
	UnitPreviewFrame    = 25
	UnitDepthFrame      = 26
	UnitAlphaFrame      = 27
	UnitInformation     = 65
	UnitMetadata        = 66
	UnitFiller          = 67
)

// IsFrame tells if units of a type contain a frame.
//
// Parameters:
//   - kind: the type.
func IsFrame(kind int) bool {
	return kind == UnitPrimaryFrame || kind == UnitNonPrimaryFrame || kind >= UnitPreviewFrame && kind <= UnitAlphaFrame
}

const (
	signatureBytes = 4
	sizeBytes      = 4 // The number of bytes in the size before each unit.
	leastUnitSize  = 8
	mostComponents = 4
	blockSize      = 8
	macroblockSize = 16
	mostTileCols   = 20
	mostTileRows   = 20
	mostInfoFrames = 8 // FFmpeg has this limit for the frames in the description of an access unit.
	mostPayloads   = 8 // FFmpeg has this limit for the metadata in a unit.
	fillerByte     = 0xFF
	unknownColor   = 2 // The code for primaries, transfer characteristics and matrix coefficients that are not known.
)

// syntax is a [cbs.Codec] for APV. All units are independent.
type syntax struct{}

// Reset implements [cbs.Codec].
func (*syntax) Reset() {}

// Split implements [cbs.Codec]. A global header has no units.
func (*syntax) Split(data []byte, header bool) (units []cbs.Unit, err error) {
	if header || len(data) == 0 {
		return nil, nil
	}
	if len(data) < signatureBytes || binary.BigEndian.Uint32(data) != Signature {
		return nil, fmt.Errorf("the APV access unit has no signature: %w", avutil.ErrInvalidData)
	}
	for data = data[signatureBytes:]; len(data) > 0; {
		if len(data) < leastUnitSize {
			return nil, fmt.Errorf("the APV access unit is too short: %w", avutil.ErrInvalidData)
		}
		size := int64(binary.BigEndian.Uint32(data))
		if data = data[sizeBytes:]; size < leastUnitSize || size > int64(len(data)) {
			return nil, fmt.Errorf("an APV unit has the incorrect size %d: %w", size, avutil.ErrInvalidData)
		}
		unit := data[:size:size]
		data = data[size:]
		var header RawUnitHeader
		if err := cbs.Try(func() { header.code(cbs.NewReader(unit)) }); err != nil {
			return nil, err
		}
		units = append(units, cbs.Unit{Type: header.Type, Data: unit})
	}
	return units, nil
}

// Join implements [cbs.Codec].
func (*syntax) Join(units []cbs.Unit) ([]byte, error) {
	size := signatureBytes
	for _, u := range units {
		size += sizeBytes + len(u.Data)
	}
	data := binary.BigEndian.AppendUint32(make([]byte, 0, size), Signature)
	for _, u := range units {
		data = binary.BigEndian.AppendUint32(data, uint32(len(u.Data)))
		data = append(data, u.Data...)
	}
	return data, nil
}

// content contains the elements of a unit.
type content interface{ code(c *cbs.Coder) }

// Read implements [cbs.Codec].
func (*syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	var h content
	switch {
	case IsFrame(u.Type):
		h = new(RawFrame)
	case u.Type == UnitInformation:
		h = new(RawInformation)
	case u.Type == UnitMetadata:
		h = new(RawMetadata)
	case u.Type == UnitFiller:
		h = new(RawFillerUnit)
	default:
		c.Stop(cbs.ErrSkip)
	}
	u.Content = h
	h.code(c)
}

// Write implements [cbs.Codec].
func (*syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	h, ok := u.Content.(content)
	if !ok {
		c.Fail("the unit is not correct for APV")
	}
	h.code(c)
	data := c.Take()
	if len(data) < leastUnitSize {
		c.Fail("the unit has only %d bytes, but APV permits no unit with fewer than %d", len(data), leastUnitSize)
	}
	u.Data = data
}

// RawUnitHeader is at the start of a unit. The names of the elements are the same as in the specification of APV.
type RawUnitHeader struct{ Type, GroupID int }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawUnitHeader) code(c *cbs.Coder) {
	c.U(8, "pbu_type", &h.Type)
	c.U(16, "group_id", &h.GroupID)
	c.Fixed(8, "reserved_zero_8bits", 0)
}

// RawFiller contains bytes without a function.
type RawFiller struct{ FillerSize int }

// code codes the bytes.
//
// Parameters:
//   - c: the coder.
func (h *RawFiller) code(c *cbs.Coder) {
	hasMore := func(i int) bool {
		if c.Writing() {
			return i < h.FillerSize
		}
		r := c.Peek()
		return r.Left() >= 8 && r.Peek(8) == fillerByte
	}
	size := 0
	for ; hasMore(size); size++ {
		c.Fixed(8, "ff_byte", fillerByte)
	}
	h.FillerSize = size
}

// RawFillerUnit is a unit without a function.
type RawFillerUnit struct {
	RawUnitHeader
	RawFiller
}

// code implements content.
func (h *RawFillerUnit) code(c *cbs.Coder) {
	c.Heading("Filler")
	h.RawUnitHeader.code(c)
	h.RawFiller.code(c)
}

// RawFrameInfo contains the format of a frame.
type RawFrameInfo struct {
	ProfileIDC          int
	LevelIDC            int
	BandIDC             int
	FrameWidth          int
	FrameHeight         int
	ChromaFormatIDC     int
	BitDepthMinus8      int
	CaptureTimeDistance int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawFrameInfo) code(c *cbs.Coder) {
	const mostSize = 1<<24 - 1
	c.U(8, "profile_idc", &h.ProfileIDC)
	c.U(8, "level_idc", &h.LevelIDC)
	c.U(3, "band_idc", &h.BandIDC)
	c.Fixed(5, "reserved_zero_5bits", 0)
	c.Range(24, "frame_width", &h.FrameWidth, 1, mostSize)
	c.Range(24, "frame_height", &h.FrameHeight, 1, mostSize)
	c.Range(4, "chroma_format_idc", &h.ChromaFormatIDC, 0, chromaAlpha)
	if h.ChromaFormatIDC == chroma420 {
		c.Fail("APV does not permit the format 4:2:0")
	}
	c.Range(4, "bit_depth_minus8", &h.BitDepthMinus8, 2, 8)
	c.U(8, "capture_time_distance", &h.CaptureTimeDistance)
	c.Fixed(8, "reserved_zero_8bits", 0)
}

// These are the values of RawFrameInfo.ChromaFormatIDC. APV does not permit 4:2:0.
const (
	chromaGray  = 0
	chroma420   = 1
	chroma422   = 2
	chroma444   = 3
	chromaAlpha = 4 // The format 4:4:4 with transparency.
)

// components returns the number of color components.
func (h *RawFrameInfo) components() int {
	switch h.ChromaFormatIDC {
	case chromaGray:
		return 1
	case chromaAlpha:
		return 4
	}
	return 3
}

// RawFrameHeader is at the start of a frame.
type RawFrameHeader struct {
	RawFrameInfo

	ColorDescriptionPresentFlag bool
	ColorPrimaries              int
	TransferCharacteristics     int
	MatrixCoefficients          int
	FullRangeFlag               bool

	UseQMatrix bool
	QMatrix    [mostComponents][blockSize][blockSize]int // It has a meaning only if UseQMatrix is true.

	TileWidthInMbs          int
	TileHeightInMbs         int
	TileSizePresentInFHFlag bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - tiles: the tiles of the frame. If the coder reads, the function makes them.
func (h *RawFrameHeader) code(c *cbs.Coder, tiles *[]RawTile) {
	h.RawFrameInfo.code(c)
	c.Fixed(8, "reserved_zero_8bits", 0)

	c.Flag("color_description_present_flag", &h.ColorDescriptionPresentFlag)
	if h.ColorDescriptionPresentFlag {
		c.U(8, "color_primaries", &h.ColorPrimaries)
		c.U(8, "transfer_characteristics", &h.TransferCharacteristics)
		c.U(8, "matrix_coefficients", &h.MatrixCoefficients)
		c.Flag("full_range_flag", &h.FullRangeFlag)
	} else {
		c.Infer("color_primaries", &h.ColorPrimaries, unknownColor)
		c.Infer("transfer_characteristics", &h.TransferCharacteristics, unknownColor)
		c.Infer("matrix_coefficients", &h.MatrixCoefficients, unknownColor)
		c.Infer("full_range_flag", &h.FullRangeFlag, false)
	}

	c.Flag("use_q_matrix", &h.UseQMatrix)
	if h.UseQMatrix {
		for i := range h.components() {
			for y := range blockSize {
				for x := range blockSize {
					c.Range(8, "q_matrix", &h.QMatrix[i][x][y], 1, 255, i, x, y)
				}
			}
		}
	}

	h.codeTileInfo(c, tiles)
	c.Fixed(8, "reserved_zero_8bits_2", 0)
	for !c.Aligned() {
		c.Fixed(1, "alignment_bit_equal_to_zero", 0)
	}
}

// codeTileInfo codes the size of the tiles.
//
// Parameters:
//   - c, tiles: refer to [RawFrameHeader.code].
func (h *RawFrameHeader) codeTileInfo(c *cbs.Coder, tiles *[]RawTile) {
	const mostSize = 1<<20 - 1
	cols, rows := divideUp(h.FrameWidth, macroblockSize), divideUp(h.FrameHeight, macroblockSize)
	// The specification does not permit tiles that are smaller than 16 x 8 macroblocks, but some streams have them.
	c.Range(20, "tile_width_in_mbs", &h.TileWidthInMbs, divideUp(cols, mostTileCols), mostSize)
	c.Range(20, "tile_height_in_mbs", &h.TileHeightInMbs, divideUp(rows, mostTileRows), mostSize)
	c.Flag("tile_size_present_in_fh_flag", &h.TileSizePresentInFHFlag)
	count := divideUp(cols, h.TileWidthInMbs) * divideUp(rows, h.TileHeightInMbs)
	if c.Reading() {
		*tiles = make([]RawTile, count)
	} else if len(*tiles) != count {
		c.Fail("the frame has %d tiles, but its header has %d", len(*tiles), count)
	}
	if h.TileSizePresentInFHFlag {
		for i := range *tiles {
			// The frame has each size again before the tile. That size is important.
			size := (*tiles)[i].size()
			c.Range(32, "tile_size_in_fh", &size, leastTileSize, 1<<32-1, i)
		}
	}
}

// divideUp returns the quotient of two positive numbers. It rounds up.
//
// Parameters:
//   - a, b: the numbers.
func divideUp(a, b int) int { return (a + b - 1) / b }

const leastTileSize = 10

// RawTile is a part of a frame.
type RawTile struct {
	QP    [mostComponents]int
	Data  [mostComponents][]byte
	Dummy []byte // Bytes without a function after the data.

	headerSize int
}

// size returns the number of bytes in the tile.
func (h *RawTile) size() int {
	size := h.headerSize + len(h.Dummy)
	for _, data := range h.Data {
		size += len(data)
	}
	return size
}

// code codes a tile.
//
// Parameters:
//   - c: the coder.
//   - info: the format of the frame.
//   - index: the number of the tile.
func (h *RawTile) code(c *cbs.Coder, info *RawFrameInfo, index int) {
	components := info.components()
	headerSize := tileHeaderSize(components)
	h.headerSize = headerSize
	left := h.size()
	c.Range(32, "tile_size", &left, leastTileSize, 1<<31-1, index)

	c.Fixed(16, "tile_header_size", headerSize)
	c.Fixed(16, "tile_index", index)
	if left -= headerSize; left < 0 {
		c.Fail("the tile %d is smaller than its header", index)
	}
	var sizes [mostComponents]int
	for i := range components {
		sizes[i] = len(h.Data[i])
		c.Range(32, "tile_data_size", &sizes[i], 1, left, i)
		left -= sizes[i]
	}
	mostQP := 3 + 6*(info.BitDepthMinus8+8)
	for i := range components {
		c.Range(8, "tile_qp", &h.QP[i], 0, mostQP, i)
	}
	c.Fixed(8, "reserved_zero_8bits", 0)
	for i := range components {
		c.Raw("tile_data", &h.Data[i], sizes[i])
	}
	if left > 0 {
		c.Raw("tile_dummy_byte", &h.Dummy, left)
	}
}

// tileHeaderSize returns the number of bytes in the header of a tile.
//
// Parameters:
//   - components: the number of color components.
func tileHeaderSize(components int) int { return 4 + components*(4+1) + 1 }

// RawFrame is a frame.
type RawFrame struct {
	RawUnitHeader
	RawFrameHeader
	Tiles []RawTile
	RawFiller
}

// code implements content.
func (h *RawFrame) code(c *cbs.Coder) {
	c.Heading("Frame")
	h.RawUnitHeader.code(c)
	// The header can have the size of each tile. Thus the tiles must know the size of their headers.
	for i := range h.Tiles {
		h.Tiles[i].headerSize = tileHeaderSize(h.components())
	}
	h.RawFrameHeader.code(c, &h.Tiles)
	for i := range h.Tiles {
		h.Tiles[i].code(c, &h.RawFrameInfo, i)
	}
	h.RawFiller.code(c)
}

// RawInformation describes the frames of an access unit.
type RawInformation struct {
	RawUnitHeader
	Frames []RawListedFrame
	RawFiller
}

// RawListedFrame describes one frame.
type RawListedFrame struct {
	Type, GroupID int
	RawFrameInfo
}

// code implements content.
func (h *RawInformation) code(c *cbs.Coder) {
	c.Heading("Access Unit Information")
	h.RawUnitHeader.code(c)
	count := len(h.Frames)
	c.Range(16, "num_frames", &count, 1, mostInfoFrames)
	for i := range cbs.Sized(c, &h.Frames, count) {
		f := &h.Frames[i]
		c.U(8, "pbu_type", &f.Type, i)
		c.U(8, "group_id", &f.GroupID, i)
		c.Fixed(8, "reserved_zero_8bits", 0, i)
		f.RawFrameInfo.code(c)
	}
	c.Fixed(8, "reserved_zero_8bits_2", 0)
	h.RawFiller.code(c)
}
