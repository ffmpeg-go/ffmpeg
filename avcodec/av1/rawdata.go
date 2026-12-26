// Syntax of the tiles and the metadata of AV1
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
	"bytes"

	"github.com/ffmpeg-go/ffmpeg/avcodec/cbs"
)

// tileGroupOBU codes the header of a group of tiles.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) tileGroupOBU(c *cbs.Coder, h *RawTileGroup) {
	c.Heading("Tile Group")

	numTiles := s.tileColumns * s.tileRows
	if numTiles > 1 {
		c.Flag("tile_start_and_end_present_flag", &h.TileStartAndEndPresentFlag)
	} else {
		c.Infer("tile_start_and_end_present_flag", &h.TileStartAndEndPresentFlag, false)
	}

	if numTiles == 1 || !h.TileStartAndEndPresentFlag {
		c.Infer("tg_start", &h.TgStart, 0)
		c.Infer("tg_end", &h.TgEnd, numTiles-1)
	} else {
		tileBits := tileLog2(1, s.tileColumns) + tileLog2(1, s.tileRows)
		c.Range(tileBits, "tg_start", &h.TgStart, s.nextTile, numTiles-1)
		c.Range(tileBits, "tg_end", &h.TgEnd, h.TgStart, numTiles-1)
	}

	s.nextTile = h.TgEnd + 1

	s.byteAlignment(c)

	// Reset header for next frame.
	if h.TgEnd == numTiles-1 {
		s.hasFrameHeader = false
	}

	// Tile data follows.
}

// tileListOBU codes the header of a list of tiles.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) tileListOBU(c *cbs.Coder, h *RawTileList) {
	c.U(8, "output_frame_width_in_tiles_minus_1", &h.OutputFrameWidthInTilesMinus1)
	c.U(8, "output_frame_height_in_tiles_minus_1", &h.OutputFrameHeightInTilesMinus1)

	c.U(16, "tile_count_minus_1", &h.TileCountMinus1)

	// Tile data follows.
}

// metadataHDRCLL codes the light level of the content.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataHDRCLL(c *cbs.Coder, h *RawMetadataHDRCLL) {
	c.Heading("HDR CLL Metadata")

	c.U(16, "max_cll", &h.MaxCll)
	c.U(16, "max_fall", &h.MaxFall)
}

// metadataHDRMDCV codes the colors of the display of the author.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataHDRMDCV(c *cbs.Coder, h *RawMetadataHDRMDCV) {
	c.Heading("HDR MDCV Metadata")

	for i := range 3 {
		c.U(16, "primary_chromaticity_x", &h.PrimaryChromaticityX[i], i)
		c.U(16, "primary_chromaticity_y", &h.PrimaryChromaticityY[i], i)
	}

	c.U(16, "white_point_chromaticity_x", &h.WhitePointChromaticityX)
	c.U(16, "white_point_chromaticity_y", &h.WhitePointChromaticityY)

	c.U(32, "luminance_max", &h.LuminanceMax)
	c.U(32, "luminance_min", &h.LuminanceMin)
}

// scalabilityStructure codes a structure of layers that the specification does not define.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) scalabilityStructure(c *cbs.Coder, h *RawMetadataScalability) {
	seq := s.sequence
	if seq == nil {
		c.Fail("there is no sequence header before the scalability metadata")
	}

	c.U(2, "spatial_layers_cnt_minus_1", &h.SpatialLayersCntMinus1)
	c.Flag("spatial_layer_dimensions_present_flag", &h.SpatialLayerDimensionsPresentFlag)
	c.Flag("spatial_layer_description_present_flag", &h.SpatialLayerDescriptionPresentFlag)
	c.Flag("temporal_group_description_present_flag", &h.TemporalGroupDescriptionPresentFlag)
	c.Range(3, "scalability_structure_reserved_3bits", &h.ScalabilityStructureReserved3bits, 0, 0)
	if h.SpatialLayerDimensionsPresentFlag {
		for i := range h.SpatialLayersCntMinus1 + 1 {
			c.Range(16, "spatial_layer_max_width", &h.SpatialLayerMaxWidth[i], 0, seq.MaxFrameWidthMinus1+1, i)
			c.Range(16, "spatial_layer_max_height", &h.SpatialLayerMaxHeight[i], 0, seq.MaxFrameHeightMinus1+1, i)
		}
	}
	if h.SpatialLayerDescriptionPresentFlag {
		for i := range h.SpatialLayersCntMinus1 + 1 {
			c.U(8, "spatial_layer_ref_id", &h.SpatialLayerRefID[i], i)
		}
	}
	if h.TemporalGroupDescriptionPresentFlag {
		c.U(8, "temporal_group_size", &h.TemporalGroupSize)
		for i := range h.TemporalGroupSize {
			c.U(3, "temporal_group_temporal_id", &h.TemporalGroupTemporalID[i], i)
			c.Flag("temporal_group_temporal_switching_up_point_flag", &h.TemporalGroupTemporalSwitchingUpPointFlag[i], i)
			c.Flag("temporal_group_spatial_switching_up_point_flag", &h.TemporalGroupSpatialSwitchingUpPointFlag[i], i)
			c.U(3, "temporal_group_ref_cnt", &h.TemporalGroupRefCnt[i], i)
			for j := range h.TemporalGroupRefCnt[i] {
				c.U(8, "temporal_group_ref_pic_diff", &h.TemporalGroupRefPicDiff[i][j], i, j)
			}
		}
	}
}

// metadataScalability codes the structure of the layers.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataScalability(c *cbs.Coder, h *RawMetadataScalability) {
	c.Heading("Scalability Metadata")

	c.U(8, "scalability_mode_idc", &h.ScalabilityModeIDC)

	if h.ScalabilityModeIDC == scalabilitySS {
		s.scalabilityStructure(c, h)
	}
}

// metadataITUTT35 codes the metadata with a format from the recommendation ITU-T T.35.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataITUTT35(c *cbs.Coder, h *RawMetadataITUTT35) {
	c.Heading("ITU-T T.35 Metadata")

	c.U(8, "itu_t_t35_country_code", &h.CountryCode)
	if h.CountryCode == 0xff {
		c.U(8, "itu_t_t35_country_code_extension_byte", &h.CountryCodeExtension)
	}
	codePayload(c, "itu_t_t35_payload_bytes", &h.Payload)
}

// metadataTimecode codes a timecode.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataTimecode(c *cbs.Coder, h *RawMetadataTimecode) {
	c.Heading("Timecode Metadata")

	c.U(5, "counting_type", &h.CountingType)
	c.Flag("full_timestamp_flag", &h.FullTimestampFlag)
	c.Flag("discontinuity_flag", &h.DiscontinuityFlag)
	c.Flag("cnt_dropped_flag", &h.CntDroppedFlag)
	c.U(9, "n_frames", &h.NFrames)

	if h.FullTimestampFlag {
		c.Range(6, "seconds_value", &h.SecondsValue, 0, 59)
		c.Range(6, "minutes_value", &h.MinutesValue, 0, 59)
		c.Range(5, "hours_value", &h.HoursValue, 0, 23)
	} else {
		c.Flag("seconds_flag", &h.SecondsFlag)
		if h.SecondsFlag {
			c.Range(6, "seconds_value", &h.SecondsValue, 0, 59)
			c.Flag("minutes_flag", &h.MinutesFlag)
			if h.MinutesFlag {
				c.Range(6, "minutes_value", &h.MinutesValue, 0, 59)
				c.Flag("hours_flag", &h.HoursFlag)
				if h.HoursFlag {
					c.Range(5, "hours_value", &h.HoursValue, 0, 23)
				}
			}
		}
	}

	c.U(5, "time_offset_length", &h.TimeOffsetLength)
	if h.TimeOffsetLength > 0 {
		c.U(h.TimeOffsetLength, "time_offset_value", &h.TimeOffsetValue)
	} else {
		c.Infer("time_offset_length", &h.TimeOffsetLength, 0)
	}
}

// metadataOBU codes a unit with metadata.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) metadataOBU(c *cbs.Coder, h *RawMetadata) {
	leb128(c, "metadata_type", &h.Type)
	switch h.Type {
	case metadataTypeHDRCLL:
		s.metadataHDRCLL(c, allocate(&h.HDRCLL))
	case metadataTypeHDRMDCV:
		s.metadataHDRMDCV(c, allocate(&h.HDRMDCV))
	case metadataTypeScalability:
		s.metadataScalability(c, allocate(&h.Scalability))
	case metadataTypeITUTT35:
		s.metadataITUTT35(c, allocate(&h.ITUTT35))
	case metadataTypeTimecode:
		s.metadataTimecode(c, allocate(&h.Timecode))
	default:
		c.Heading("Unknown Metadata")
		codePayload(c, "payload", &h.Unknown)
	}
}

// allocate makes a structure if it does not exist, and returns it.
//
// Parameters:
//   - p: the pointer to the structure.
func allocate[T any](p **T) *T {
	if *p == nil {
		*p = new(T)
	}
	return *p
}

// codePayload codes the bytes until the end of a unit. When the coder reads, the last byte that is not zero is the end of the
// unit.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - payload: the bytes.
func codePayload(c *cbs.Coder, name string, payload *[]byte) {
	if c.Reading() {
		*payload = make([]byte, max(len(bytes.TrimRight(c.Rest(), "\x00"))-1, 0))
	}
	for i, b := range *payload {
		value := int(b)
		c.U(8, name, &value, i)
		(*payload)[i] = byte(value)
	}
}
