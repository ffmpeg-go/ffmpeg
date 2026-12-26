// Syntax of the messages that all codecs have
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

// Ported to Go from libavcodec/cbs_sei.h and libavcodec/cbs_sei_syntax_template.c in FFmpeg 9.1.

package h2645

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// commonPayloads contains the messages that all codecs have.
var commonPayloads Payloads

func init() {
	// The map is not an initial value, because [Payloads.find] uses it.
	commonPayloads = Payloads{
		MessageFiller:               PayloadOf(filler),
		MessageUserDataRegistered:   PayloadOf(userDataRegistered),
		MessageUserDataUnregistered: PayloadOf(userDataUnregistered),
		MessageFramePacking:         PayloadOf(framePackingArrangement),
		MessagePictureHash:          PayloadOf(decodedPictureHash),
		MessageMasteringDisplay:     PayloadOf(masteringDisplayColourVolume),
		MessageLightLevel:           PayloadOf(contentLightLevelInfo),
		MessageAlternativeTransfer:  PayloadOf(alternativeTransferCharacteristics),
		MessageAmbientViewing:       PayloadOf(ambientViewingEnvironment),
	}
}

// VVCPayloads contains the messages of VVC. The recommendation ITU-T H.274 defines them.
var VVCPayloads = Payloads{
	MessageFilmGrain:          PayloadOf(filmGrain),
	MessageDisplayOrientation: PayloadOf(displayOrientation),
	MessageFrameField:         PayloadOf(frameFieldInformation),
}

// RawFiller contains a message that only makes the stream longer.
type RawFiller struct{ Size int }

// filler codes a [RawFiller].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func filler(c *cbs.Coder, h *RawFiller) {
	c.Heading("Filler Payload")
	if c.Reading() {
		h.Size = c.Left() / 8
	}
	for range h.Size {
		c.Fixed(8, "ff_byte", 0xff)
	}
}

// RawUserDataRegistered contains data with a format from the recommendation ITU-T T.35.
type RawUserDataRegistered struct {
	CountryCode, CountryCodeExtension int
	Data                              []byte // The bytes after the codes.
}

// userDataRegistered codes a [RawUserDataRegistered].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func userDataRegistered(c *cbs.Coder, h *RawUserDataRegistered) {
	const hasExtension = 0xff
	c.Heading("User Data Registered ITU-T T.35")
	start := c.Position()
	c.U(8, "itu_t_t35_country_code", &h.CountryCode)
	if h.CountryCode == hasExtension {
		c.U(8, "itu_t_t35_country_code_extension_byte", &h.CountryCodeExtension)
	}
	if c.Reading() {
		h.Data = make([]byte, c.Left()/8)
	}
	c.Bytes("itu_t_t35_payload_byte", h.Data, (c.Position()-start)/8)
}

// RawUserDataUnregistered contains data with a format that the UUID identifies.
type RawUserDataUnregistered struct {
	UUID [16]byte
	Data []byte
}

// userDataUnregistered codes a [RawUserDataUnregistered].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func userDataUnregistered(c *cbs.Coder, h *RawUserDataUnregistered) {
	c.Heading("User Data Unregistered")
	if c.Reading() && c.Left() < 8*len(h.UUID) {
		c.Fail("the user data have no UUID")
	}
	c.Bytes("uuid_iso_iec_11578", h.UUID[:], 0)
	if c.Reading() {
		h.Data = make([]byte, c.Left()/8)
	}
	c.Bytes("user_data_payload_byte", h.Data, 0)
}

// RawFramePackingArrangement contains a stream that has two views in each picture.
type RawFramePackingArrangement struct {
	ID                        int
	CancelFlag                bool
	Type                      int
	QuincunxSamplingFlag      bool
	ContentInterpretationType int
	SpatialFlippingFlag       bool
	Frame0FlippedFlag         bool
	FieldViewsFlag            bool
	CurrentFrameIsFrame0Flag  bool
	Frame0SelfContainedFlag   bool
	Frame1SelfContainedFlag   bool
	Frame0GridPositionX       int
	Frame0GridPositionY       int
	Frame1GridPositionX       int
	Frame1GridPositionY       int
	PersistenceFlag           bool
	UpsampledAspectRatioFlag  bool
}

// framePackingArrangement codes a [RawFramePackingArrangement].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func framePackingArrangement(c *cbs.Coder, h *RawFramePackingArrangement) {
	c.Heading("Frame Packing Arrangement")

	c.UE("fp_arrangement_id", &h.ID, 0, 1<<31-1)
	c.Flag("fp_arrangement_cancel_flag", &h.CancelFlag)
	if !h.CancelFlag {
		c.Range(7, "fp_arrangement_type", &h.Type, 3, 5)
		c.Flag("fp_quincunx_sampling_flag", &h.QuincunxSamplingFlag)
		c.Range(6, "fp_content_interpretation_type", &h.ContentInterpretationType, 0, 2)
		c.Flag("fp_spatial_flipping_flag", &h.SpatialFlippingFlag)
		c.Flag("fp_frame0_flipped_flag", &h.Frame0FlippedFlag)
		c.Flag("fp_field_views_flag", &h.FieldViewsFlag)
		c.Flag("fp_current_frame_is_frame0_flag", &h.CurrentFrameIsFrame0Flag)
		c.Flag("fp_frame0_self_contained_flag", &h.Frame0SelfContainedFlag)
		c.Flag("fp_frame1_self_contained_flag", &h.Frame1SelfContainedFlag)
		if !h.QuincunxSamplingFlag && h.Type != 5 {
			c.U(4, "fp_frame0_grid_position_x", &h.Frame0GridPositionX)
			c.U(4, "fp_frame0_grid_position_y", &h.Frame0GridPositionY)
			c.U(4, "fp_frame1_grid_position_x", &h.Frame1GridPositionX)
			c.U(4, "fp_frame1_grid_position_y", &h.Frame1GridPositionY)
		}
		c.Fixed(8, "fp_arrangement_reserved_byte", 0)
		c.Flag("fp_arrangement_persistence_flag", &h.PersistenceFlag)
	}
	c.Flag("fp_upsampled_aspect_ratio_flag", &h.UpsampledAspectRatioFlag)
}

// RawDecodedPictureHash contains the hash of the decoded picture.
type RawDecodedPictureHash struct {
	HashType            int
	SingleComponentFlag bool
	PictureMD5          [3][16]int
	PictureCRC          [3]int
	PictureChecksum     [3]int

	ReservedZero7bits int
}

// decodedPictureHash codes a [RawDecodedPictureHash].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func decodedPictureHash(c *cbs.Coder, h *RawDecodedPictureHash) {
	c.Heading("Decoded Picture Hash")

	c.Range(8, "dph_sei_hash_type", &h.HashType, 0, 2)
	c.Flag("dph_sei_single_component_flag", &h.SingleComponentFlag)
	c.U(7, "dph_sei_reserved_zero_7bits", &h.ReservedZero7bits)

	components := 3
	if h.SingleComponentFlag {
		components = 1
	}
	for component := range components {
		if h.HashType == 0 {
			for i := range 16 {
				c.Range(8, "dph_sei_picture_md5", &h.PictureMD5[component][i], 0x00, 0xff, component, i)
			}
		} else if h.HashType == 1 {
			c.Range(16, "dph_sei_picture_crc", &h.PictureCRC[component], 0x0000, 0xffff, component)
		} else if h.HashType == 2 {
			c.Range(32, "dph_sei_picture_checksum", &h.PictureChecksum[component], 0x00000000, 0xffffffff, component)
		}
	}
}

// RawMasteringDisplayColourVolume contains the colors of the display of the author.
type RawMasteringDisplayColourVolume struct {
	DisplayPrimariesX            [3]int
	DisplayPrimariesY            [3]int
	WhitePointX                  int
	WhitePointY                  int
	MaxDisplayMasteringLuminance int
	MinDisplayMasteringLuminance int
}

// masteringDisplayColourVolume codes a [RawMasteringDisplayColourVolume].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func masteringDisplayColourVolume(c *cbs.Coder, h *RawMasteringDisplayColourVolume) {
	c.Heading("Mastering Display Colour Volume")

	for i := range 3 {
		c.U(16, "display_primaries_x", &h.DisplayPrimariesX[i], i)
		c.U(16, "display_primaries_y", &h.DisplayPrimariesY[i], i)
	}

	c.U(16, "white_point_x", &h.WhitePointX)
	c.U(16, "white_point_y", &h.WhitePointY)

	c.U(32, "max_display_mastering_luminance", &h.MaxDisplayMasteringLuminance)
	c.U(32, "min_display_mastering_luminance", &h.MinDisplayMasteringLuminance)
}

// RawContentLightLevelInfo contains the light level of the content.
type RawContentLightLevelInfo struct {
	MaxContentLightLevel    int
	MaxPicAverageLightLevel int
}

// contentLightLevelInfo codes a [RawContentLightLevelInfo].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func contentLightLevelInfo(c *cbs.Coder, h *RawContentLightLevelInfo) {
	c.Heading("Content Light Level Information")

	c.U(16, "max_content_light_level", &h.MaxContentLightLevel)
	c.U(16, "max_pic_average_light_level", &h.MaxPicAverageLightLevel)
}

// RawAlternativeTransferCharacteristics contains a different transfer function for new decoders.
type RawAlternativeTransferCharacteristics struct {
	PreferredTransferCharacteristics int
}

// alternativeTransferCharacteristics codes a [RawAlternativeTransferCharacteristics].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func alternativeTransferCharacteristics(c *cbs.Coder, h *RawAlternativeTransferCharacteristics) {
	c.Heading("Alternative Transfer Characteristics")

	c.U(8, "preferred_transfer_characteristics", &h.PreferredTransferCharacteristics)
}

// RawAmbientViewingEnvironment contains the light around the display of the author.
type RawAmbientViewingEnvironment struct {
	AmbientIlluminance int
	AmbientLightX      int
	AmbientLightY      int
}

// ambientViewingEnvironment codes a [RawAmbientViewingEnvironment].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func ambientViewingEnvironment(c *cbs.Coder, h *RawAmbientViewingEnvironment) {
	const mostLight = 50000

	c.Heading("Ambient Viewing Environment")

	c.Range(32, "ambient_illuminance", &h.AmbientIlluminance, 1, 1<<32-1)
	c.Range(16, "ambient_light_x", &h.AmbientLightX, 0, mostLight)
	c.Range(16, "ambient_light_y", &h.AmbientLightY, 0, mostLight)
}

// RawDisplayOrientation contains the rotation of the picture (VVC).
type RawDisplayOrientation struct {
	CancelFlag        bool
	PersistenceFlag   bool
	TransformType     int
	ReservedZero3bits int
}

// displayOrientation codes a [RawDisplayOrientation].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func displayOrientation(c *cbs.Coder, h *RawDisplayOrientation) {
	c.Heading("Display Orientation")

	c.Flag("display_orientation_cancel_flag", &h.CancelFlag)
	if !h.CancelFlag {
		c.Flag("display_orientation_persistence_flag", &h.PersistenceFlag)
		c.Range(3, "display_orientation_transform_type", &h.TransformType, 0, 7)
		c.U(3, "display_orientation_reserved_zero_3bits", &h.ReservedZero3bits)
	}
}

// RawFrameFieldInformation contains the fields of the picture (VVC).
type RawFrameFieldInformation struct {
	FieldPicFlag                  bool
	BottomFieldFlag               bool
	PairingIndicatedFlag          bool
	PairedWithNextFieldFlag       bool
	DisplayFieldsFromFrameFlag    bool
	TopFieldFirstFlag             bool
	DisplayElementalPeriodsMinus1 int
	SourceScanType                int
	DuplicateFlag                 bool
}

// frameFieldInformation codes a [RawFrameFieldInformation].
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func frameFieldInformation(c *cbs.Coder, h *RawFrameFieldInformation) {
	c.Heading("Frame-field information")

	c.Flag("ffi_field_pic_flag", &h.FieldPicFlag)
	if h.FieldPicFlag {
		c.Flag("ffi_bottom_field_flag", &h.BottomFieldFlag)
		c.Flag("ffi_pairing_indicated_flag", &h.PairingIndicatedFlag)
		if h.PairingIndicatedFlag {
			c.Flag("ffi_paired_with_next_field_flag", &h.PairedWithNextFieldFlag)
		}
	} else {
		c.Flag("ffi_display_fields_from_frame_flag", &h.DisplayFieldsFromFrameFlag)
		if h.DisplayFieldsFromFrameFlag {
			c.Flag("ffi_top_field_first_flag", &h.TopFieldFirstFlag)
		}
		c.Range(8, "ffi_display_elemental_periods_minus1", &h.DisplayElementalPeriodsMinus1, 0, 0xff)
	}
	c.Range(2, "ffi_source_scan_type", &h.SourceScanType, 0, 3)
	c.Flag("ffi_duplicate_flag", &h.DuplicateFlag)
}
