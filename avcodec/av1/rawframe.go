// Syntax of the frame header of AV1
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

// Ported to Go from libavcodec/cbs_av1_syntax_template.c in FFmpeg 9.1.

package av1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// uncompressedHeader codes the elements of a frame header.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) uncompressedHeader(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence
	if seq == nil {
		c.Fail("there is no sequence header before the frame header")
	}

	idLen := seq.AdditionalFrameIDLengthMinus1 + seq.DeltaFrameIDLengthMinus2 + 3
	allFrames := 1<<numRefFrames - 1

	if seq.ReducedStillPictureHeader {
		c.Infer("show_existing_frame", &h.ShowExistingFrame, false)
		c.Infer("frame_type", &h.FrameType, frameKey)
		c.Infer("show_frame", &h.ShowFrame, true)
		c.Infer("showable_frame", &h.ShowableFrame, false)
	} else {
		c.Flag("show_existing_frame", &h.ShowExistingFrame)

		if h.ShowExistingFrame {
			c.U(3, "frame_to_show_map_idx", &h.FrameToShowMapIdx)
			ref := &s.references[h.FrameToShowMapIdx]

			if !ref.valid {
				c.Fail("the frame shows the reference frame %d again, which does not exist", h.FrameToShowMapIdx)
			}

			if seq.DecoderModelInfoPresentFlag && !seq.TimingInfo.EqualPictureInterval {
				c.U(seq.DecoderModelInfo.FramePresentationTimeLengthMinus1+1, "frame_presentation_time", &h.FramePresentationTime)
			}

			if seq.FrameIDNumbersPresentFlag {
				c.U(idLen, "display_frame_id", &h.DisplayFrameID)
			}

			c.Infer("frame_type", &h.FrameType, ref.frameType)
			if h.FrameType == frameKey {
				c.Infer("refresh_frame_flags", &h.RefreshFrameFlags, allFrames)

				c.Infer("current_frame_id", &h.CurrentFrameID, ref.frameID)
				s.frame = ref.frame // The decoder also loads the other properties of the frame again.
			} else {
				c.Infer("refresh_frame_flags", &h.RefreshFrameFlags, 0)
			}

			ref.inferSize(c, h)
			s.updateReferences(h)
			return
		}

		c.U(2, "frame_type", &h.FrameType)
		c.Flag("show_frame", &h.ShowFrame)
		if h.ShowFrame && seq.DecoderModelInfoPresentFlag && !seq.TimingInfo.EqualPictureInterval {
			c.U(seq.DecoderModelInfo.FramePresentationTimeLengthMinus1+1, "frame_presentation_time", &h.FramePresentationTime)
		}
		if h.ShowFrame {
			c.Infer("showable_frame", &h.ShowableFrame, h.FrameType != frameKey)
		} else {
			c.Flag("showable_frame", &h.ShowableFrame)
		}

		if h.FrameType == frameSwitch || h.FrameType == frameKey && h.ShowFrame {
			c.Infer("error_resilient_mode", &h.ErrorResilientMode, true)
		} else {
			c.Flag("error_resilient_mode", &h.ErrorResilientMode)
		}
	}

	isIntra := h.FrameType == frameKey || h.FrameType == frameIntraOnly
	if h.FrameType == frameKey && h.ShowFrame {
		for i := range numRefFrames {
			s.references[i].valid = false
			s.references[i].orderHint = 0
		}
	}

	c.Flag("disable_cdf_update", &h.DisableCDFUpdate)

	if seq.SeqForceScreenContentTools == selectScreenContentTools {
		c.Flag("allow_screen_content_tools", &h.AllowScreenContentTools)
	} else {
		c.Infer("allow_screen_content_tools", &h.AllowScreenContentTools, seq.SeqForceScreenContentTools != 0)
	}
	if h.AllowScreenContentTools {
		if seq.SeqForceIntegerMV == selectIntegerMV {
			c.Flag("force_integer_mv", &h.ForceIntegerMV)
		} else {
			c.Infer("force_integer_mv", &h.ForceIntegerMV, seq.SeqForceIntegerMV != 0)
		}
	} else {
		c.Infer("force_integer_mv", &h.ForceIntegerMV, false)
	}

	if seq.FrameIDNumbersPresentFlag {
		c.U(idLen, "current_frame_id", &h.CurrentFrameID)

		diffLen := seq.DeltaFrameIDLengthMinus2 + 2
		for i := range numRefFrames {
			if h.CurrentFrameID > 1<<diffLen {
				if s.references[i].frameID > h.CurrentFrameID || s.references[i].frameID < h.CurrentFrameID-1<<diffLen {
					s.references[i].valid = false
				}
			} else {
				if s.references[i].frameID > h.CurrentFrameID && s.references[i].frameID < 1<<idLen+h.CurrentFrameID-1<<diffLen {
					s.references[i].valid = false
				}
			}
		}
	} else {
		c.Infer("current_frame_id", &h.CurrentFrameID, 0)
	}

	if h.FrameType == frameSwitch {
		c.Infer("frame_size_override_flag", &h.FrameSizeOverrideFlag, true)
	} else if seq.ReducedStillPictureHeader {
		c.Infer("frame_size_override_flag", &h.FrameSizeOverrideFlag, false)
	} else {
		c.Flag("frame_size_override_flag", &h.FrameSizeOverrideFlag)
	}

	orderHintBits := seq.OrderHintBitsMinus1 + 1
	if seq.EnableOrderHint {
		c.U(orderHintBits, "order_hint", &h.OrderHint)
	} else {
		c.Infer("order_hint", &h.OrderHint, 0)
	}
	s.orderHint = h.OrderHint

	if isIntra || h.ErrorResilientMode {
		c.Infer("primary_ref_frame", &h.PrimaryRefFrame, primaryRefNone)
	} else {
		c.U(3, "primary_ref_frame", &h.PrimaryRefFrame)
	}

	if seq.DecoderModelInfoPresentFlag {
		c.Flag("buffer_removal_time_present_flag", &h.BufferRemovalTimePresentFlag)
		if h.BufferRemovalTimePresentFlag {
			for i := range seq.OperatingPointsCntMinus1 + 1 {
				if seq.DecoderModelPresentForThisOp[i] {
					if point := seq.OperatingPointIDC[i]; point == 0 || s.isInPoint(point) {
						c.U(seq.DecoderModelInfo.BufferRemovalTimeLengthMinus1+1, "buffer_removal_time", &h.BufferRemovalTime[i], i)
					}
				}
			}
		}
	}

	if h.FrameType == frameSwitch || h.FrameType == frameKey && h.ShowFrame {
		c.Infer("refresh_frame_flags", &h.RefreshFrameFlags, allFrames)
	} else {
		c.U(8, "refresh_frame_flags", &h.RefreshFrameFlags)
	}

	if !isIntra || h.RefreshFrameFlags != allFrames {
		if seq.EnableOrderHint {
			for i := range numRefFrames {
				if h.ErrorResilientMode {
					c.U(orderHintBits, "ref_order_hint", &h.RefOrderHint[i], i)
				} else {
					c.Infer("ref_order_hint", &h.RefOrderHint[i], s.references[i].orderHint)
				}
				if h.RefOrderHint[i] != s.references[i].orderHint {
					s.references[i].valid = false
				}
			}
		}
	}

	if isIntra {
		s.frameSize(c, h)
		s.renderSize(c, h)

		if h.AllowScreenContentTools && s.upscaledWidth == s.width {
			c.Flag("allow_intrabc", &h.AllowIntrabc)
		} else {
			c.Infer("allow_intrabc", &h.AllowIntrabc, false)
		}
	} else {
		if !seq.EnableOrderHint {
			c.Infer("frame_refs_short_signaling", &h.FrameRefsShortSignaling, false)
		} else {
			c.Flag("frame_refs_short_signaling", &h.FrameRefsShortSignaling)
			if h.FrameRefsShortSignaling {
				c.U(3, "last_frame_idx", &h.LastFrameIdx)
				c.U(3, "golden_frame_idx", &h.GoldenFrameIdx)
				s.setFrameRefs(c, h)
			}
		}

		for i := range refsPerFrame {
			if !h.FrameRefsShortSignaling {
				c.U(3, "ref_frame_idx", &h.RefFrameIdx[i], i)
			}
			if seq.FrameIDNumbersPresentFlag {
				c.U(seq.DeltaFrameIDLengthMinus2+2, "delta_frame_id_minus1", &h.DeltaFrameIDMinus1[i], i)
			}
		}

		if h.FrameSizeOverrideFlag && !h.ErrorResilientMode {
			s.frameSizeWithRefs(c, h)
		} else {
			s.frameSize(c, h)
			s.renderSize(c, h)
		}

		if h.ForceIntegerMV {
			c.Infer("allow_high_precision_mv", &h.AllowHighPrecisionMV, false)
		} else {
			c.Flag("allow_high_precision_mv", &h.AllowHighPrecisionMV)
		}

		s.interpolationFilter(c, h)

		c.Flag("is_motion_mode_switchable", &h.IsMotionModeSwitchable)

		if h.ErrorResilientMode || !seq.EnableRefFrameMVs {
			c.Infer("use_ref_frame_mvs", &h.UseRefFrameMVs, false)
		} else {
			c.Flag("use_ref_frame_mvs", &h.UseRefFrameMVs)
		}

		c.Infer("allow_intrabc", &h.AllowIntrabc, false)
	}

	if seq.ReducedStillPictureHeader || h.DisableCDFUpdate {
		c.Infer("disable_frame_end_update_cdf", &h.DisableFrameEndUpdateCDF, true)
	} else {
		c.Flag("disable_frame_end_update_cdf", &h.DisableFrameEndUpdateCDF)
	}

	s.tileInfo(c, h)
	s.quantizationParams(c, h)
	s.segmentationParams(c, h)
	s.deltaQParams(c, h)
	s.deltaLFParams(c, h)

	s.codedLossless = h.isLossless()
	s.allLossless = s.codedLossless && s.width == s.upscaledWidth
	s.loopFilterParams(c, h)
	s.cdefParams(c, h)
	s.lrParams(c, h)

	s.readTxMode(c, h)

	s.frameReferenceMode(c, h)
	s.skipModeParams(c, h)

	if isIntra || h.ErrorResilientMode || !seq.EnableWarpedMotion {
		c.Infer("allow_warped_motion", &h.AllowWarpedMotion, false)
	} else {
		c.Flag("allow_warped_motion", &h.AllowWarpedMotion)
	}

	c.Flag("reduced_tx_set", &h.ReducedTxSet)
	s.globalMotionParams(c, h)

	s.filmGrainParams(c, &h.FilmGrain, h)

	s.featureEnabled, s.featureValue = h.FeatureEnabled, h.FeatureValue
	s.loopFilterRefDeltas, s.loopFilterModeDeltas = h.LoopFilterRefDeltas, h.LoopFilterModeDeltas
	s.updateReferences(h)
}

// updateReferences keeps the properties of the frame if other frames can use it.
//
// Parameters:
//   - h: the header of the frame.
func (s *syntax) updateReferences(h *RawFrameHeader) {
	for i := range s.references {
		if h.RefreshFrameFlags&(1<<i) != 0 {
			s.references[i] = reference{frame: s.frame, valid: true, frameType: h.FrameType}
			s.references[i].frameID = h.CurrentFrameID
		}
	}
}

// isLossless tells if no segment has a quantizer.
func (h *RawFrameHeader) isLossless() bool {
	if h.DeltaQYDc != 0 || h.DeltaQUAc != 0 || h.DeltaQUDc != 0 || h.DeltaQVAc != 0 || h.DeltaQVDc != 0 {
		return false
	}
	for i, enabled := range h.FeatureEnabled {
		quantizer := h.BaseQIdx
		if enabled[segLvlAltQ] {
			quantizer += h.FeatureValue[i][segLvlAltQ]
		}
		if quantizer > 0 {
			return false
		}
	}
	return true
}

// frameHeaderOBU codes a frame header. A redundant header has the same bits as the header before it.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
//   - redundant: true for a redundant header.
//   - data: the data of the coder, if it reads.
func (s *syntax) frameHeaderOBU(c *cbs.Coder, h *RawFrameHeader, redundant bool, data []byte) {
	if s.hasFrameHeader {
		if !redundant {
			c.Fail("there are two frame headers for one frame")
		}
		c.Heading("Redundant Frame Header")
		header := bitio.NewReader(s.frameHeader)
		for i := 0; i < s.frameHeaderSize; i += 8 {
			size := min(s.frameHeaderSize-i, 8)
			c.Fixed(size, "frame_header_copy", int(header.Bits(size)), i/8)
		}
		return
	}
	switch {
	case !redundant:
		c.Heading("Frame Header")
	case c.Writing():
		c.Fail("there is no frame header before a redundant frame header")
	default:
		c.Heading("Redundant Frame Header (used as Frame Header)")
	}
	start := c.Position()
	s.uncompressedHeader(c, h)
	s.nextTile = 0
	if h.ShowExistingFrame {
		return
	}
	s.hasFrameHeader = true
	s.frameHeader, s.frameHeaderSize = c.Written(start, data), c.Position()-start
}

// setFrameRefs calculates the indexes of the reference frames if the header has only two of them.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) setFrameRefs(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence
	var indexes [refsPerFrame]int // An index is -1 if it is not known yet.
	for i := range indexes {
		indexes[i] = -1
	}
	indexes[0], indexes[refFrameGolden-refFrameLast] = h.LastFrameIdx, h.GoldenFrameIdx
	var used [numRefFrames]bool
	used[h.LastFrameIdx], used[h.GoldenFrameIdx] = true, true

	// The hints are relative to the present frame.
	var hints [numRefFrames]int
	for i := range hints {
		hints[i] = seq.distance(s.references[i].orderHint, s.orderHint)
	}
	latest, earliest := hints[h.LastFrameIdx], hints[h.GoldenFrameIdx]

	// find gives a reference the best frame that is free. The function better compares the hint of a frame with that of the
	// best frame until now.
	find := func(reference int, forward bool, limit *int, better func(hint int) bool) {
		best := -1
		for i, hint := range hints {
			if !used[i] && (hint < 0) == forward && (best < 0 || better(hint)) {
				best, *limit = i, hint
			}
		}
		if best >= 0 {
			indexes[reference-refFrameLast], used[best] = best, true
		}
	}
	isLatest, isEarliest := func(hint int) bool { return hint >= latest }, func(hint int) bool { return hint < earliest }
	find(refFrameAltref, false, &latest, isLatest)
	find(refFrameBwdref, false, &earliest, isEarliest)
	find(refFrameAltref2, false, &earliest, isEarliest)
	for _, reference := range []int{refFrameLast2, refFrameLast3, refFrameBwdref, refFrameAltref2, refFrameAltref} {
		if indexes[reference-refFrameLast] < 0 {
			find(reference, true, &latest, isLatest)
		}
	}

	// The other references use the earliest frame.
	first := 0
	for i, hint := range hints {
		if i == 0 || hint < earliest {
			first, earliest = i, hint
		}
	}
	for i, index := range indexes {
		if index < 0 {
			index = first
		}
		c.Infer("ref_frame_idx", &h.RefFrameIdx[i], index)
	}
}

// superresParams codes the horizontal scale of the encoded frame.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) superresParams(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence
	denominator := superresNum

	if seq.EnableSuperres {
		c.Flag("use_superres", &h.UseSuperres)
	} else {
		c.Infer("use_superres", &h.UseSuperres, false)
	}

	if h.UseSuperres {
		c.U(3, "coded_denom", &h.CodedDenom)
		denominator = h.CodedDenom + superresDenomMin
	}

	s.upscaledWidth = s.width
	s.width = (s.upscaledWidth*superresNum + denominator/2) / denominator
}

// frameSize codes the size of the frame.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) frameSize(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence

	if h.FrameSizeOverrideFlag {
		c.U(seq.FrameWidthBitsMinus1+1, "frame_width_minus_1", &h.FrameWidthMinus1)
		c.U(seq.FrameHeightBitsMinus1+1, "frame_height_minus_1", &h.FrameHeightMinus1)
	} else {
		c.Infer("frame_width_minus_1", &h.FrameWidthMinus1, seq.MaxFrameWidthMinus1)
		c.Infer("frame_height_minus_1", &h.FrameHeightMinus1, seq.MaxFrameHeightMinus1)
	}

	s.width = h.FrameWidthMinus1 + 1
	s.height = h.FrameHeightMinus1 + 1
	s.superresParams(c, h)
}

// renderSize codes the size to show.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) renderSize(c *cbs.Coder, h *RawFrameHeader) {
	c.Flag("render_and_frame_size_different", &h.RenderAndFrameSizeDifferent)

	if h.RenderAndFrameSizeDifferent {
		c.U(16, "render_width_minus_1", &h.RenderWidthMinus1)
		c.U(16, "render_height_minus_1", &h.RenderHeightMinus1)
	} else {
		c.Infer("render_width_minus_1", &h.RenderWidthMinus1, h.FrameWidthMinus1)
		c.Infer("render_height_minus_1", &h.RenderHeightMinus1, h.FrameHeightMinus1)
	}

	s.renderWidth = h.RenderWidthMinus1 + 1
	s.renderHeight = h.RenderHeightMinus1 + 1
}

// frameSizeWithRefs codes the size of a frame, which can be the size of a reference frame.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) frameSizeWithRefs(c *cbs.Coder, h *RawFrameHeader) {
	for i := range refsPerFrame {
		c.Flag("found_ref", &h.FoundRef[i], i)
		if !h.FoundRef[i] {
			continue
		}
		ref := &s.references[h.RefFrameIdx[i]]
		if !ref.valid {
			c.Fail("the size of the frame is in the reference frame %d, which does not exist", h.RefFrameIdx[i])
		}
		ref.inferSize(c, h)
		s.upscaledWidth, s.width, s.height = ref.upscaledWidth, ref.upscaledWidth, ref.height
		s.renderWidth, s.renderHeight = ref.renderWidth, ref.renderHeight
		s.superresParams(c, h)
		return
	}
	s.frameSize(c, h)
	s.renderSize(c, h)
}

// interpolationFilter codes the filter for positions between samples.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) interpolationFilter(c *cbs.Coder, h *RawFrameHeader) {
	c.Flag("is_filter_switchable", &h.IsFilterSwitchable)
	if h.IsFilterSwitchable {
		c.Infer("interpolation_filter", &h.InterpolationFilter, interpolationFilterSwitchable)
	} else {
		c.U(2, "interpolation_filter", &h.InterpolationFilter)
	}
}

// tileInfo codes the sizes of the tiles. The unit of the sizes is a superblock.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) tileInfo(c *cbs.Coder, h *RawFrameHeader) {
	sizeLog2 := 6
	if s.sequence.Use128x128Superblock {
		sizeLog2 = 7
	}
	inBlocks := func(size int) int { return ((size+7)&^7 + 1<<sizeLog2 - 1) >> sizeLog2 }
	columns, rows := inBlocks(s.width), inBlocks(s.height)
	widest, largest := maxTileWidth>>sizeLog2, maxTileArea>>(2*sizeLog2)
	fewestColumns := tileLog2(widest, columns)
	fewestTiles := max(fewestColumns, tileLog2(largest, rows*columns))

	c.Flag("uniform_tile_spacing_flag", &h.UniformTileSpacingFlag)
	if h.UniformTileSpacingFlag {
		increment(c, "tile_cols_log2", &h.TileColsLog2, fewestColumns, tileLog2(1, min(columns, maxTileCols)))
		h.TileCols = divide(c, columns, h.TileColsLog2, "width_in_sbs_minus_1", h.TileStartColSb[:], h.WidthInSbsMinus1[:])
		fewestRows := max(fewestTiles-h.TileColsLog2, 0)
		increment(c, "tile_rows_log2", &h.TileRowsLog2, fewestRows, tileLog2(1, min(rows, maxTileRows)))
		h.TileRows = divide(c, rows, h.TileRowsLog2, "height_in_sbs_minus_1", h.TileStartRowSb[:], h.HeightInSbsMinus1[:])
	} else {
		width := 1 // The width of the widest tile.
		h.TileCols = codeSizes(c, columns, widest, "width_in_sbs_minus_1", h.TileStartColSb[:], h.WidthInSbsMinus1[:])
		for _, size := range h.WidthInSbsMinus1[:h.TileCols] {
			width = max(width, size+1)
		}
		h.TileColsLog2 = tileLog2(1, h.TileCols)

		area := rows * columns
		if fewestTiles > 0 {
			area >>= fewestTiles + 1
		}
		highest := max(area/width, 1)
		h.TileRows = codeSizes(c, rows, highest, "height_in_sbs_minus_1", h.TileStartRowSb[:], h.HeightInSbsMinus1[:])
		h.TileRowsLog2 = tileLog2(1, h.TileRows)
	}

	if h.TileColsLog2 > 0 || h.TileRowsLog2 > 0 {
		c.U(h.TileColsLog2+h.TileRowsLog2, "context_update_tile_id", &h.ContextUpdateTileID)
		c.U(2, "tile_size_bytes_minus1", &h.TileSizeBytesMinus1)
	} else {
		c.Infer("context_update_tile_id", &h.ContextUpdateTileID, 0)
	}
	s.tileColumns, s.tileRows = h.TileCols, h.TileRows
}

// divide divides a side of the frame into tiles of equal sizes. It returns the number of tiles.
//
// Parameters:
//   - c: the coder.
//   - total: the size of the side.
//   - countLog2: the logarithm of the number of tiles.
//   - name: the name of the elements with the sizes.
//   - starts, sizes: get the position of each tile, and its size minus one.
func divide(c *cbs.Coder, total, countLog2 int, name string, starts, sizes []int) (count int) {
	size := (total + 1<<countLog2 - 1) >> countLog2
	for start := 0; start < total; start += size {
		starts[count] = start
		c.Infer(name, &sizes[count], min(size, total-start)-1)
		count++
	}
	return count
}

// codeSizes codes the sizes of the tiles on a side of the frame. It returns the number of tiles.
//
// Parameters:
//   - c: the coder.
//   - total: the size of the side.
//   - largest: the largest size of a tile.
//   - name: the name of the elements with the sizes.
//   - starts, sizes: contain the position of each tile, and its size minus one.
func codeSizes(c *cbs.Coder, total, largest int, name string, starts, sizes []int) (count int) {
	for start := 0; start < total && count < len(sizes); count++ {
		starts[count] = start
		nonSymmetric(c, name, &sizes[count], min(total-start, largest), count)
		start += sizes[count] + 1
	}
	return count
}

// quantizationParams codes the quantizers.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) quantizationParams(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence

	c.U(8, "base_q_idx", &h.BaseQIdx)

	deltaQ(c, "delta_q_y_dc", &h.DeltaQYDc)

	if s.planes > 1 {
		if seq.ColorConfig.SeparateUVDeltaQ {
			c.Flag("diff_uv_delta", &h.DiffUVDelta)
		} else {
			c.Infer("diff_uv_delta", &h.DiffUVDelta, false)
		}

		deltaQ(c, "delta_q_u_dc", &h.DeltaQUDc)
		deltaQ(c, "delta_q_u_ac", &h.DeltaQUAc)

		if h.DiffUVDelta {
			deltaQ(c, "delta_q_v_dc", &h.DeltaQVDc)
			deltaQ(c, "delta_q_v_ac", &h.DeltaQVAc)
		} else {
			c.Infer("delta_q_v_dc", &h.DeltaQVDc, h.DeltaQUDc)
			c.Infer("delta_q_v_ac", &h.DeltaQVAc, h.DeltaQUAc)
		}
	} else {
		c.Infer("delta_q_u_dc", &h.DeltaQUDc, 0)
		c.Infer("delta_q_u_ac", &h.DeltaQUAc, 0)
		c.Infer("delta_q_v_dc", &h.DeltaQVDc, 0)
		c.Infer("delta_q_v_ac", &h.DeltaQVAc, 0)
	}

	c.Flag("using_qmatrix", &h.UsingQmatrix)
	if h.UsingQmatrix {
		c.U(4, "qm_y", &h.QmY)
		c.U(4, "qm_u", &h.QmU)
		if seq.ColorConfig.SeparateUVDeltaQ {
			c.U(4, "qm_v", &h.QmV)
		} else {
			c.Infer("qm_v", &h.QmV, h.QmU)
		}
	}
}

// segmentationParams codes the segments, which have their own quantizers and filters.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) segmentationParams(c *cbs.Coder, h *RawFrameHeader) {
	bits := [segLvlMax]int{8, 6, 6, 6, 6, 3, 0, 0}
	const signedFeatures = 5 // The first features have a signed value.

	defaults := s.defaults(h)

	c.Flag("segmentation_enabled", &h.SegmentationEnabled)

	if h.SegmentationEnabled {
		if h.PrimaryRefFrame == primaryRefNone {
			c.Infer("segmentation_update_map", &h.SegmentationUpdateMap, true)
			c.Infer("segmentation_temporal_update", &h.SegmentationTemporalUpdate, false)
			c.Infer("segmentation_update_data", &h.SegmentationUpdateData, true)
		} else {
			c.Flag("segmentation_update_map", &h.SegmentationUpdateMap)
			if h.SegmentationUpdateMap {
				c.Flag("segmentation_temporal_update", &h.SegmentationTemporalUpdate)
			} else {
				c.Infer("segmentation_temporal_update", &h.SegmentationTemporalUpdate, false)
			}
			c.Flag("segmentation_update_data", &h.SegmentationUpdateData)
		}

		for i := range maxSegments {
			for j := range segLvlMax {
				if h.SegmentationUpdateData {
					c.Flag("feature_enabled", &h.FeatureEnabled[i][j], i, j)

					if h.FeatureEnabled[i][j] && bits[j] > 0 {
						if j < signedFeatures {
							c.S(1+bits[j], "feature_value", &h.FeatureValue[i][j], i, j)
						} else {
							c.U(bits[j], "feature_value", &h.FeatureValue[i][j], i, j)
						}
					} else {
						c.Infer("feature_value", &h.FeatureValue[i][j], 0)
					}
				} else {
					c.Infer("feature_enabled", &h.FeatureEnabled[i][j], defaults.featureEnabled[i][j])
					c.Infer("feature_value", &h.FeatureValue[i][j], defaults.featureValue[i][j])
				}
			}
		}
	} else {
		for i := range maxSegments {
			for j := range segLvlMax {
				c.Infer("feature_enabled", &h.FeatureEnabled[i][j], false)
				c.Infer("feature_value", &h.FeatureValue[i][j], 0)
			}
		}
	}
}

// deltaQParams codes the precision of the quantizers of blocks.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) deltaQParams(c *cbs.Coder, h *RawFrameHeader) {
	if h.BaseQIdx > 0 {
		c.Flag("delta_q_present", &h.DeltaQPresent)
	} else {
		c.Infer("delta_q_present", &h.DeltaQPresent, false)
	}

	if h.DeltaQPresent {
		c.U(2, "delta_q_res", &h.DeltaQRes)
	}
}

// deltaLFParams codes the precision of the loop filters of blocks.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) deltaLFParams(c *cbs.Coder, h *RawFrameHeader) {
	if h.DeltaQPresent {
		if !h.AllowIntrabc {
			c.Flag("delta_lf_present", &h.DeltaLFPresent)
		} else {
			c.Infer("delta_lf_present", &h.DeltaLFPresent, false)
		}
		if h.DeltaLFPresent {
			c.U(2, "delta_lf_res", &h.DeltaLFRes)
			c.Flag("delta_lf_multi", &h.DeltaLFMulti)
		} else {
			c.Infer("delta_lf_res", &h.DeltaLFRes, 0)
			c.Infer("delta_lf_multi", &h.DeltaLFMulti, false)
		}
	} else {
		c.Infer("delta_lf_present", &h.DeltaLFPresent, false)
		c.Infer("delta_lf_res", &h.DeltaLFRes, 0)
		c.Infer("delta_lf_multi", &h.DeltaLFMulti, false)
	}
}

// loopFilterParams codes the loop filter.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) loopFilterParams(c *cbs.Coder, h *RawFrameHeader) {
	if s.codedLossless || h.AllowIntrabc {
		c.Infer("loop_filter_level[0]", &h.LoopFilterLevel[0], 0)
		c.Infer("loop_filter_level[1]", &h.LoopFilterLevel[1], 0)
		c.Infer("loop_filter_ref_deltas", &h.LoopFilterRefDeltas, usualDeltas.loopFilterRefDeltas)
		c.Infer("loop_filter_mode_deltas", &h.LoopFilterModeDeltas, usualDeltas.loopFilterModeDeltas)
		return
	}

	c.U(6, "loop_filter_level[0]", &h.LoopFilterLevel[0])
	c.U(6, "loop_filter_level[1]", &h.LoopFilterLevel[1])

	if s.planes > 1 {
		if h.LoopFilterLevel[0] != 0 || h.LoopFilterLevel[1] != 0 {
			c.U(6, "loop_filter_level[2]", &h.LoopFilterLevel[2])
			c.U(6, "loop_filter_level[3]", &h.LoopFilterLevel[3])
		}
	}

	c.U(3, "loop_filter_sharpness", &h.LoopFilterSharpness)

	c.Flag("loop_filter_delta_enabled", &h.LoopFilterDeltaEnabled)
	if h.LoopFilterDeltaEnabled {
		defaults := s.defaults(h)
		c.Flag("loop_filter_delta_update", &h.LoopFilterDeltaUpdate)
		for i := range totalRefsPerFrame {
			if h.LoopFilterDeltaUpdate {
				c.Flag("update_ref_delta", &h.UpdateRefDelta[i], i)
			} else {
				c.Infer("update_ref_delta", &h.UpdateRefDelta[i], false)
			}
			if h.UpdateRefDelta[i] {
				c.S(1+6, "loop_filter_ref_deltas", &h.LoopFilterRefDeltas[i], i)
			} else {
				c.Infer("loop_filter_ref_deltas", &h.LoopFilterRefDeltas[i], defaults.loopFilterRefDeltas[i])
			}
		}
		for i := range 2 {
			if h.LoopFilterDeltaUpdate {
				c.Flag("update_mode_delta", &h.UpdateModeDelta[i], i)
			} else {
				c.Infer("update_mode_delta", &h.UpdateModeDelta[i], false)
			}
			if h.UpdateModeDelta[i] {
				c.S(1+6, "loop_filter_mode_deltas", &h.LoopFilterModeDeltas[i], i)
			} else {
				c.Infer("loop_filter_mode_deltas", &h.LoopFilterModeDeltas[i], defaults.loopFilterModeDeltas[i])
			}
		}
	} else {
		c.Infer("loop_filter_ref_deltas", &h.LoopFilterRefDeltas, usualDeltas.loopFilterRefDeltas)
		c.Infer("loop_filter_mode_deltas", &h.LoopFilterModeDeltas, usualDeltas.loopFilterModeDeltas)
	}
}

// cdefParams codes the directional filter.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) cdefParams(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence

	if s.codedLossless || h.AllowIntrabc || !seq.EnableCDEF {
		c.Infer("cdef_damping_minus_3", &h.CDEFDampingMinus3, 0)
		c.Infer("cdef_bits", &h.CDEFBits, 0)
		c.Infer("cdef_y_pri_strength[0]", &h.CDEFYPriStrength[0], 0)
		c.Infer("cdef_y_sec_strength[0]", &h.CDEFYSecStrength[0], 0)
		c.Infer("cdef_uv_pri_strength[0]", &h.CDEFUVPriStrength[0], 0)
		c.Infer("cdef_uv_sec_strength[0]", &h.CDEFUVSecStrength[0], 0)

		return
	}

	c.U(2, "cdef_damping_minus_3", &h.CDEFDampingMinus3)
	c.U(2, "cdef_bits", &h.CDEFBits)

	for i := range 1 << h.CDEFBits {
		c.U(4, "cdef_y_pri_strength", &h.CDEFYPriStrength[i], i)
		c.U(2, "cdef_y_sec_strength", &h.CDEFYSecStrength[i], i)

		if s.planes > 1 {
			c.U(4, "cdef_uv_pri_strength", &h.CDEFUVPriStrength[i], i)
			c.U(2, "cdef_uv_sec_strength", &h.CDEFUVSecStrength[i], i)
		}
	}
}

// lrParams codes the restoration filter.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) lrParams(c *cbs.Coder, h *RawFrameHeader) {
	seq := s.sequence

	if s.allLossless || h.AllowIntrabc || !seq.EnableRestoration {
		return
	}

	usesLR, usesChromaLR := false, false
	for i := range s.planes {
		c.U(2, "lr_type", &h.LRType[i], i)

		if h.LRType[i] != restoreNone {
			usesLR = true
			if i > 0 {
				usesChromaLR = true
			}
		}
	}

	if usesLR {
		if seq.Use128x128Superblock {
			increment(c, "lr_unit_shift", &h.LRUnitShift, 1, 2)
		} else {
			increment(c, "lr_unit_shift", &h.LRUnitShift, 0, 2)
		}

		if seq.ColorConfig.SubsamplingX && seq.ColorConfig.SubsamplingY && usesChromaLR {
			c.U(1, "lr_uv_shift", &h.LRUVShift)
		} else {
			c.Infer("lr_uv_shift", &h.LRUVShift, 0)
		}
	}
}

// readTxMode codes the sizes of the transforms.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) readTxMode(c *cbs.Coder, h *RawFrameHeader) {
	if s.codedLossless {
		c.Infer("tx_mode", &h.TxMode, only4x4)
	} else {
		increment(c, "tx_mode", &h.TxMode, txModeLargest, txModeSelect)
	}
}

// frameReferenceMode codes the flag for blocks with two references.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) frameReferenceMode(c *cbs.Coder, h *RawFrameHeader) {
	if h.FrameType == frameIntraOnly || h.FrameType == frameKey {
		c.Infer("reference_select", &h.ReferenceSelect, false)
	} else {
		c.Flag("reference_select", &h.ReferenceSelect)
	}
}

// skipModeParams codes the flag for blocks that use two usual references and have no residual.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) skipModeParams(c *cbs.Coder, h *RawFrameHeader) {
	if h.ReferenceSelect && s.sequence.EnableOrderHint && s.hasSkipFrames(h) {
		c.Flag("skip_mode_present", &h.SkipModePresent)
	} else {
		c.Infer("skip_mode_present", &h.SkipModePresent, false)
	}
}

// hasSkipFrames tells if the frame has the two references that are necessary for the skip mode. These are the nearest frame
// before the present frame and the nearest frame after it. If there is no frame after it, the second one is the next frame
// before the first one.
//
// Parameters:
//   - h: the header of the frame.
func (s *syntax) hasSkipFrames(h *RawFrameHeader) bool {
	seq := s.sequence
	hasForward, hasBackward, nearest := false, false, 0
	for _, index := range h.RefFrameIdx {
		hint := s.references[index].orderHint
		switch distance := seq.distance(hint, s.orderHint); {
		case distance > 0:
			hasBackward = true
		case distance < 0 && (!hasForward || seq.distance(hint, nearest) > 0):
			hasForward, nearest = true, hint
		}
	}
	if !hasForward || hasBackward {
		return hasForward
	}
	for _, index := range h.RefFrameIdx {
		if seq.distance(s.references[index].orderHint, nearest) < 0 {
			return true
		}
	}
	return false
}

// globalMotionParams codes the motion of the full picture relative to each reference frame.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) globalMotionParams(c *cbs.Coder, h *RawFrameHeader) {
	if h.FrameType == frameKey || h.FrameType == frameIntraOnly {
		return
	}
	for ref := refFrameLast; ref <= refFrameAltref; ref++ {
		// The parameters 0 and 1 are the translation. The parameters 2 to 5 are the matrix.
		param := func(index, size int) {
			subExponential(c, "gm_params", &h.GmParams[ref][index], 2<<size+1, ref, index)
		}
		c.Flag("is_global", &h.IsGlobal[ref], ref)
		if !h.IsGlobal[ref] {
			continue
		}
		c.Flag("is_rot_zoom", &h.IsRotZoom[ref], ref)
		translationBits := gmAbsTransBits
		if !h.IsRotZoom[ref] {
			c.Flag("is_translation", &h.IsTranslation[ref], ref)
		}
		if h.IsTranslation[ref] {
			if translationBits = gmAbsTransOnlyBits; !h.AllowHighPrecisionMV {
				translationBits--
			}
		} else {
			param(2, gmAbsAlphaBits)
			param(3, gmAbsAlphaBits)
			if !h.IsRotZoom[ref] {
				param(4, gmAbsAlphaBits)
				param(5, gmAbsAlphaBits)
			}
		}
		param(0, translationBits)
		param(1, translationBits)
	}
}

// filmGrainParams codes the film grain.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
//   - frameHeader: the header that contains the film grain.
func (s *syntax) filmGrainParams(c *cbs.Coder, h *RawFilmGrainParams, frameHeader *RawFrameHeader) {
	seq := s.sequence

	if !seq.FilmGrainParamsPresent || !frameHeader.ShowFrame && !frameHeader.ShowableFrame {
		return
	}

	c.Flag("apply_grain", &h.ApplyGrain)

	if !h.ApplyGrain {
		return
	}

	c.U(16, "grain_seed", &h.GrainSeed)

	if frameHeader.FrameType == frameInter {
		c.Flag("update_grain", &h.UpdateGrain)
	} else {
		c.Infer("update_grain", &h.UpdateGrain, true)
	}

	if !h.UpdateGrain {
		c.U(3, "film_grain_params_ref_idx", &h.FilmGrainParamsRefIdx)
		return
	}

	c.Range(4, "num_y_points", &h.NumYPoints, 0, 14)
	codePoints(c, "point_y", h.NumYPoints, h.PointYValue[:], h.PointYScaling[:])

	if seq.ColorConfig.MonoChrome {
		c.Infer("chroma_scaling_from_luma", &h.ChromaScalingFromLuma, false)
	} else {
		c.Flag("chroma_scaling_from_luma", &h.ChromaScalingFromLuma)
	}

	if seq.ColorConfig.MonoChrome || h.ChromaScalingFromLuma ||
		seq.ColorConfig.SubsamplingX && seq.ColorConfig.SubsamplingY && h.NumYPoints == 0 {
		c.Infer("num_cb_points", &h.NumCbPoints, 0)
		c.Infer("num_cr_points", &h.NumCrPoints, 0)
	} else {
		c.Range(4, "num_cb_points", &h.NumCbPoints, 0, 10)
		codePoints(c, "point_cb", h.NumCbPoints, h.PointCbValue[:], h.PointCbScaling[:])
		c.Range(4, "num_cr_points", &h.NumCrPoints, 0, 10)
		codePoints(c, "point_cr", h.NumCrPoints, h.PointCrValue[:], h.PointCrScaling[:])
	}

	c.U(2, "grain_scaling_minus_8", &h.GrainScalingMinus8)
	c.U(2, "ar_coeff_lag", &h.ArCoeffLag)
	numPosLuma := 2 * h.ArCoeffLag * (h.ArCoeffLag + 1)
	numPosChroma := numPosLuma
	if h.NumYPoints != 0 {
		numPosChroma++
		for i := range numPosLuma {
			c.U(8, "ar_coeffs_y_plus_128", &h.ArCoeffsYPlus128[i], i)
		}
	}
	if h.ChromaScalingFromLuma || h.NumCbPoints != 0 {
		for i := range numPosChroma {
			c.U(8, "ar_coeffs_cb_plus_128", &h.ArCoeffsCbPlus128[i], i)
		}
	}
	if h.ChromaScalingFromLuma || h.NumCrPoints != 0 {
		for i := range numPosChroma {
			c.U(8, "ar_coeffs_cr_plus_128", &h.ArCoeffsCrPlus128[i], i)
		}
	}
	c.U(2, "ar_coeff_shift_minus_6", &h.ArCoeffShiftMinus6)
	c.U(2, "grain_scale_shift", &h.GrainScaleShift)
	if h.NumCbPoints != 0 {
		c.U(8, "cb_mult", &h.CbMult)
		c.U(8, "cb_luma_mult", &h.CbLumaMult)
		c.U(9, "cb_offset", &h.CbOffset)
	}
	if h.NumCrPoints != 0 {
		c.U(8, "cr_mult", &h.CrMult)
		c.U(8, "cr_luma_mult", &h.CrLumaMult)
		c.U(9, "cr_offset", &h.CrOffset)
	}

	c.Flag("overlap_flag", &h.OverlapFlag)
	c.Flag("clip_to_restricted_range", &h.ClipToRestrictedRange)
}

// codePoints codes the points of a function that gives the strength of the film grain. The points are in the order of their
// values.
//
// Parameters:
//   - c: the coder.
//   - name: the start of the names of the elements.
//   - count: the number of points.
//   - values, scalings: the points.
func codePoints(c *cbs.Coder, name string, count int, values, scalings []int) {
	lowest := 0
	for i := range count {
		c.Range(8, name+"_value", &values[i], lowest, 256-count+i, i)
		c.U(8, name+"_scaling", &scalings[i], i)
		lowest = values[i] + 1
	}
}
