// Headers of VP9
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

// Ported to Go from libavcodec/cbs_vp9.c, cbs_vp9.h and cbs_vp9_syntax_template.c in FFmpeg 9.1.

package vpx

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	cbs.Register(avcodec.VP9, func() cbs.Codec { return new(vp9Syntax) })
}

const (
	refsPerFrame   = 3
	refFrames      = 8
	refTypes       = 4 // Intra, last, golden and alternate.
	segments       = 8
	leastTileWidth = 4 // The unit is a superblock with a side of 64.
	mostTileWidth  = 64
	colorBT601     = 1
	colorRGB       = 7
	certain        = 0xFF // The probability that the header does not contain.
)

// frameFormat contains the properties of a frame that a subsequent frame can use.
type frameFormat struct{ width, height int }

// vp9Syntax is a [cbs.Codec] for VP9.
type vp9Syntax struct {
	frameFormat // The current frame.
	references  [refFrames]frameFormat
}

// Reset implements [cbs.Codec].
func (s *vp9Syntax) Reset() { s.references = [refFrames]frameFormat{} }

// Split implements [cbs.Codec]. A packet has one frame or a superframe.
func (s *vp9Syntax) Split(data []byte, _ bool) ([]cbs.Unit, error) {
	if len(data) == 0 || data[len(data)-1]&indexMask != indexMarker {
		return oneFrame(data)
	}
	start, frames, width := indexLayout(data)
	if start < 0 {
		return nil, fmt.Errorf("the index of a superframe is too large: %w", avutil.ErrInvalidData)
	}
	units := make([]cbs.Unit, frames)
	rest := data[:start]
	for i, size := range readSizes(data[start+1:], frames, width) {
		if size > len(rest) {
			return nil, fmt.Errorf("the frame %d in a superframe has %d bytes, which is too large: %w", i, size, avutil.ErrInvalidData)
		}
		units[i].Data, rest = rest[:size:size], rest[size:]
	}
	return units, nil
}

// Index implements [cbs.Indexed].
func (s *vp9Syntax) Index(data []byte) []byte {
	if data[len(data)-1]&indexMask != indexMarker {
		return nil
	}
	start, _, _ := indexLayout(data)
	return data[start:]
}

// ReadIndex implements [cbs.Indexed].
func (s *vp9Syntax) ReadIndex(c *cbs.Coder) {
	var marker, width, frames int
	code := func() {
		c.U(3, "superframe_marker", &marker)
		c.U(2, "bytes_per_framesize_minus_1", &width)
		c.U(3, "frames_in_superframe_minus_1", &frames)
	}
	c.Heading("Superframe Index")
	code()
	for i := range frames + 1 {
		start, size := c.Peek(), 0
		for j := range width + 1 {
			size |= int(c.ReadBits(8, "frame_sizes")) << (8 * j) // The low byte is the first.
		}
		c.Trace(start, "frame_sizes", size, i)
	}
	code()
}

// Join implements [cbs.Codec].
func (s *vp9Syntax) Join(units []cbs.Unit) ([]byte, error) {
	if len(units) == 1 {
		return units[0].Data, nil
	}
	if len(units) > mostFrames {
		return nil, fmt.Errorf("a superframe cannot have %d frames: %w", len(units), avutil.ErrInvalidData)
	}
	frames := make([][]byte, len(units))
	for i, u := range units {
		frames[i] = u.Data
	}
	return combine(frames), nil
}

// Read implements [cbs.Codec].
func (s *vp9Syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	h := new(RawVP9Frame)
	u.Content = h
	h.code(c, s)
	if rest := c.Rest(); len(rest) > 0 {
		h.Data = rest
	}
}

// Write implements [cbs.Codec].
func (s *vp9Syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	h, ok := u.Content.(*RawVP9Frame)
	if !ok {
		c.Fail("the unit is not a VP9 frame")
	}
	h.code(c, s)
	c.WriteBytes(h.Data)
	u.Data = c.Take()
}

// RawVP9Frame is a frame. The names of the elements are the same as in the specification of VP9.
type RawVP9Frame struct {
	FrameMarker         int
	ProfileLowBit       bool
	ProfileHighBit      bool
	ShowExistingFrame   bool
	FrameToShowMapIdx   int
	IsInter             bool // The element frame_type. If it is false, this is a key frame.
	ShowFrame           bool
	ErrorResilientMode  bool
	IntraOnly           bool
	ResetFrameContext   int
	RawVP9Color         // The colors are only in frames without prediction from other frames.
	RefreshFrameFlags   int
	RefFrameIdx         [refsPerFrame]int
	RefFrameSignBias    [refTypes]bool
	FoundRef            [refsPerFrame]bool // The frame has the size of the reference frame.
	FrameWidthMinus1    int
	FrameHeightMinus1   int
	RenderSizeDifferent bool
	RenderWidthMinus1   int
	RenderHeightMinus1  int

	AllowHighPrecisionMV       bool
	IsFilterSwitchable         bool
	RawInterpolationFilterType int
	RefreshFrameContext        bool
	FrameParallelDecodingMode  bool
	FrameContextIdx            int

	RawVP9LoopFilter
	BaseQIdx                          int
	DeltaQYDC, DeltaQUVDC, DeltaQUVAC int
	RawVP9Segmentation
	TileColsLog2, TileRowsLog2 int
	HeaderSizeInBytes          int

	Data []byte // The compressed header and the tiles.
}

// Profile returns the number of the profile.
func (h *RawVP9Frame) Profile() (profile int) {
	if h.ProfileLowBit {
		profile++
	}
	if h.ProfileHighBit {
		profile += 2
	}
	return profile
}

// code codes the header.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawVP9Frame) code(c *cbs.Coder, s *vp9Syntax) {
	c.Heading("Frame")
	h.codeHeader(c, s)
	for !c.Aligned() {
		c.Fixed(1, "zero_bit", 0)
	}
}

// codeHeader codes the elements of the header.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawVP9Frame) codeHeader(c *cbs.Coder, s *vp9Syntax) {
	c.U(2, "frame_marker", &h.FrameMarker)
	c.Flag("profile_low_bit", &h.ProfileLowBit)
	c.Flag("profile_high_bit", &h.ProfileHighBit)
	if h.Profile() == 3 {
		c.Fixed(1, "reserved_zero", 0)
	}
	c.Flag("show_existing_frame", &h.ShowExistingFrame)
	if h.ShowExistingFrame {
		c.U(3, "frame_to_show_map_idx", &h.FrameToShowMapIdx)
		return
	}
	c.Flag("frame_type", &h.IsInter)
	c.Flag("show_frame", &h.ShowFrame)
	c.Flag("error_resilient_mode", &h.ErrorResilientMode)
	if h.IsInter {
		h.codeInter(c, s)
	} else {
		codeSync(c)
		h.RawVP9Color.code(c, h.Profile())
		h.codeSize(c, s)
		h.codeRenderSize(c)
		c.Assume(&h.RefreshFrameFlags, 1<<refFrames-1)
	}

	if !h.ErrorResilientMode {
		c.Flag("refresh_frame_context", &h.RefreshFrameContext)
		c.Flag("frame_parallel_decoding_mode", &h.FrameParallelDecodingMode)
	} else {
		c.Assume(&h.FrameParallelDecodingMode, true)
	}
	c.U(2, "frame_context_idx", &h.FrameContextIdx)
	h.RawVP9LoopFilter.code(c)
	c.U(8, "base_q_idx", &h.BaseQIdx)
	codeDelta(c, "delta_q_y_dc.delta_coded", "delta_q_y_dc.delta_q", &h.DeltaQYDC)
	codeDelta(c, "delta_q_uv_dc.delta_coded", "delta_q_uv_dc.delta_q", &h.DeltaQUVDC)
	codeDelta(c, "delta_q_uv_ac.delta_coded", "delta_q_uv_ac.delta_q", &h.DeltaQUVAC)
	h.RawVP9Segmentation.code(c)
	h.codeTiles(c, s.width)
	c.U(16, "header_size_in_bytes", &h.HeaderSizeInBytes)

	for i := range s.references {
		if h.RefreshFrameFlags>>uint(i)&1 != 0 {
			s.references[i] = s.frameFormat
		}
	}
}

// codeSync codes the bytes that let a decoder find a frame.
//
// Parameters:
//   - c: the coder.
func codeSync(c *cbs.Coder) {
	c.Fixed(8, "frame_sync_byte_0", 0x49)
	c.Fixed(8, "frame_sync_byte_1", 0x83)
	c.Fixed(8, "frame_sync_byte_2", 0x42)
}

// codeInter codes the elements that only frames after a key frame have.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawVP9Frame) codeInter(c *cbs.Coder, s *vp9Syntax) {
	if !h.ShowFrame {
		c.Flag("intra_only", &h.IntraOnly)
	} else {
		c.Assume(&h.IntraOnly, false)
	}
	if !h.ErrorResilientMode {
		c.U(2, "reset_frame_context", &h.ResetFrameContext)
	}
	if h.IntraOnly {
		codeSync(c)
		if h.Profile() > 0 {
			h.RawVP9Color.code(c, h.Profile())
		} else {
			c.Assume(&h.RawVP9Color, RawVP9Color{ColorSpace: colorBT601, SubsamplingX: true, SubsamplingY: true})
		}
		c.U(refFrames, "refresh_frame_flags", &h.RefreshFrameFlags)
		h.codeSize(c, s)
		h.codeRenderSize(c)
		return
	}
	c.U(refFrames, "refresh_frame_flags", &h.RefreshFrameFlags)
	for i := range h.RefFrameIdx {
		c.U(3, "ref_frame_idx", &h.RefFrameIdx[i], i)
		c.Flag("ref_frame_sign_bias", &h.RefFrameSignBias[i+1], i+1)
	}
	h.codeSizeOfReference(c, s)
	h.codeRenderSize(c)
	c.Flag("allow_high_precision_mv", &h.AllowHighPrecisionMV)
	c.Flag("is_filter_switchable", &h.IsFilterSwitchable)
	if !h.IsFilterSwitchable {
		c.U(2, "raw_interpolation_filter_type", &h.RawInterpolationFilterType)
	}
}

// codeSizeOfReference codes the reference frame that has the same size, or the size.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawVP9Frame) codeSizeOfReference(c *cbs.Coder, s *vp9Syntax) {
	for i := range h.FoundRef {
		c.Flag("found_ref", &h.FoundRef[i], i)
		if h.FoundRef[i] {
			s.frameFormat = s.references[h.RefFrameIdx[i]]
			return
		}
	}
	h.codeSize(c, s)
}

// codeSize codes the size of the frame.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawVP9Frame) codeSize(c *cbs.Coder, s *vp9Syntax) {
	c.U(16, "frame_width_minus_1", &h.FrameWidthMinus1)
	c.U(16, "frame_height_minus_1", &h.FrameHeightMinus1)
	s.frameFormat = frameFormat{h.FrameWidthMinus1 + 1, h.FrameHeightMinus1 + 1}
}

// codeRenderSize codes the size that a player shows.
//
// Parameters:
//   - c: the coder.
func (h *RawVP9Frame) codeRenderSize(c *cbs.Coder) {
	c.Flag("render_and_frame_size_different", &h.RenderSizeDifferent)
	if h.RenderSizeDifferent {
		c.U(16, "render_width_minus_1", &h.RenderWidthMinus1)
		c.U(16, "render_height_minus_1", &h.RenderHeightMinus1)
	}
}

// codeTiles codes the number of tiles.
//
// Parameters:
//   - c: the coder.
//   - width: the width of the frame.
func (h *RawVP9Frame) codeTiles(c *cbs.Coder, width int) {
	const block = 64
	blocks := (width + block - 1) / block
	least, most := 0, 0
	for mostTileWidth<<least < blocks {
		least++
	}
	for blocks>>(most+1) >= leastTileWidth {
		most++
	}
	codeUnary(c, "tile_cols_log2", &h.TileColsLog2, least, max(least, most))
	codeUnary(c, "tile_rows_log2", &h.TileRowsLog2, 0, 2)
}

// codeUnary codes a small number. Each bit increases it, and a zero ends it.
//
// Parameters:
//   - c: the coder.
//   - name, v, low, high: refer to [cbs.Coder.Range].
func codeUnary(c *cbs.Coder, name string, v *int, low, high int) {
	if c.Writing() {
		c.Check(name, *v, low, high)
		for range *v - low {
			c.WriteBits(1, 1)
		}
		if *v < high {
			c.WriteBits(1, 0)
		}
		return
	}
	start := c.Peek()
	for *v = low; *v < high && c.ReadBits(1, name) != 0; *v++ {
	}
	c.Trace(start, name, *v)
}

// codeSigned codes a number and then its sign.
//
// Parameters:
//   - c: the coder.
//   - n, name, v, index: refer to [cbs.Coder.U].
func codeSigned(c *cbs.Coder, n int, name string, v *int, index ...int) {
	if c.Writing() {
		size, sign := *v, uint32(0)
		if size < 0 {
			size, sign = -size, 1
		}
		c.Check(name, size, 0, 1<<uint(n)-1)
		c.WriteBits(n, uint32(size))
		c.WriteBits(1, sign)
		return
	}
	start := c.Peek()
	if *v = int(c.ReadBits(n, name)); c.ReadBits(1, name) != 0 {
		*v = -*v
	}
	c.Trace(start, name, *v, index...)
}

// codeDelta codes a difference that is usually zero.
//
// Parameters:
//   - c: the coder.
//   - flagName, name: the names of the elements.
//   - v: the difference.
func codeDelta(c *cbs.Coder, flagName, name string, v *int) {
	isCoded := *v != 0
	if c.Flag(flagName, &isCoded); isCoded {
		codeSigned(c, 4, name, v)
	}
}

// RawVP9Color contains the format of the samples.
type RawVP9Color struct {
	TenOrTwelveBit             bool // If this is true, the samples have 12 bits. Only the profiles 2 and 3 have the element.
	ColorSpace                 int
	ColorRange                 bool
	SubsamplingX, SubsamplingY bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - profile: the profile of the stream.
func (h *RawVP9Color) code(c *cbs.Coder, profile int) {
	if profile >= 2 {
		c.Flag("ten_or_twelve_bit", &h.TenOrTwelveBit)
	}
	c.U(3, "color_space", &h.ColorSpace)
	hasFormat := profile&1 != 0
	if h.ColorSpace == colorRGB {
		c.Assume(&h.ColorRange, true)
	} else {
		c.Flag("color_range", &h.ColorRange)
		if hasFormat {
			c.Flag("subsampling_x", &h.SubsamplingX)
			c.Flag("subsampling_y", &h.SubsamplingY)
		} else {
			c.Assume(&h.SubsamplingX, true)
			c.Assume(&h.SubsamplingY, true)
		}
	}
	if hasFormat {
		c.Fixed(1, "reserved_zero", 0)
	}
}

// RawVP9LoopFilter contains the elements for the filter at the edges of the blocks.
type RawVP9LoopFilter struct {
	LoopFilterLevel, LoopFilterSharpness int
	LoopFilterDeltaEnabled               bool
	LoopFilterDeltaUpdate                bool
	RefDeltas                            [refTypes]Change
	ModeDeltas                           [2]Change
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawVP9LoopFilter) code(c *cbs.Coder) {
	c.U(6, "loop_filter_level", &h.LoopFilterLevel)
	c.U(3, "loop_filter_sharpness", &h.LoopFilterSharpness)
	c.Flag("loop_filter_delta_enabled", &h.LoopFilterDeltaEnabled)
	if !h.LoopFilterDeltaEnabled {
		return
	}
	c.Flag("loop_filter_delta_update", &h.LoopFilterDeltaUpdate)
	if h.LoopFilterDeltaUpdate {
		codeChanges(c, "update_ref_delta", "loop_filter_ref_deltas", h.RefDeltas[:])
		codeChanges(c, "update_mode_delta", "loop_filter_mode_deltas", h.ModeDeltas[:])
	}
}

// codeChanges codes the new values for some numbers.
//
// Parameters:
//   - c: the coder.
//   - flagName, name: the names of the elements.
//   - list: the numbers.
func codeChanges(c *cbs.Coder, flagName, name string, list []Change) {
	for i := range list {
		c.Flag(flagName, &list[i].Update, i)
		if list[i].Update {
			codeSigned(c, 6, name, &list[i].Value, i)
		}
	}
}

// RawVP9Segmentation contains the elements for the segments of the frame.
type RawVP9Segmentation struct {
	SegmentationEnabled          bool
	SegmentationUpdateMap        bool
	SegmentationTreeProbs        [7]int
	SegmentationTemporalUpdate   bool
	SegmentationPredProb         [3]int
	SegmentationUpdateData       bool
	SegmentationAbsOrDeltaUpdate bool
	Features                     [segments][len(featureFormats)]RawVP9Feature
}

// RawVP9Feature is a property of a segment.
type RawVP9Feature struct {
	Enabled bool
	Value   int
	Sign    bool
}

// featureFormats contains the number of bits of each feature: the quantizer, the level of the loop filter, the reference frame
// and a flag for blocks without coefficients.
var featureFormats = [...]struct {
	bits     int
	isSigned bool
}{{8, true}, {6, true}, {2, false}, {0, false}}

// probabilityNames contains the names of the elements for a probability: a flag and the value.
type probabilityNames struct{ coded, value string }

// newProbabilityNames makes the names for a list of probabilities.
//
// Parameters:
//   - name: the name of the list.
//   - count: the number of probabilities.
func newProbabilityNames(name string, count int) (names []probabilityNames) {
	for i := range count {
		item := fmt.Sprintf("%s[%d]", name, i)
		names = append(names, probabilityNames{item + ".prob_coded", item + ".prob"})
	}
	return names
}

var (
	treeNames       = newProbabilityNames("segmentation_tree_probs", 7)
	predictionNames = newProbabilityNames("segmentation_pred_prob", 3)
)

// codeProbability codes a probability.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - v: the probability.
func codeProbability(c *cbs.Coder, names *probabilityNames, v *int) {
	isCoded := *v != certain
	if c.Flag(names.coded, &isCoded); isCoded {
		c.U(8, names.value, v)
	} else {
		*v = certain
	}
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawVP9Segmentation) code(c *cbs.Coder) {
	c.Flag("segmentation_enabled", &h.SegmentationEnabled)
	if !h.SegmentationEnabled {
		return
	}
	c.Flag("segmentation_update_map", &h.SegmentationUpdateMap)
	if h.SegmentationUpdateMap {
		for i := range h.SegmentationTreeProbs {
			codeProbability(c, &treeNames[i], &h.SegmentationTreeProbs[i])
		}
		c.Flag("segmentation_temporal_update", &h.SegmentationTemporalUpdate)
		for i := range h.SegmentationPredProb {
			if h.SegmentationTemporalUpdate {
				codeProbability(c, &predictionNames[i], &h.SegmentationPredProb[i])
			} else {
				c.Assume(&h.SegmentationPredProb[i], certain)
			}
		}
	}
	c.Flag("segmentation_update_data", &h.SegmentationUpdateData)
	if !h.SegmentationUpdateData {
		return
	}
	c.Flag("segmentation_abs_or_delta_update", &h.SegmentationAbsOrDeltaUpdate)
	for i := range h.Features {
		for j, format := range featureFormats {
			f := &h.Features[i][j]
			c.Flag("feature_enabled", &f.Enabled, i, j)
			if !f.Enabled || format.bits == 0 {
				continue
			}
			c.U(format.bits, "feature_value", &f.Value, i, j)
			if format.isSigned {
				c.Flag("feature_sign", &f.Sign, i, j)
			}
		}
	}
}
