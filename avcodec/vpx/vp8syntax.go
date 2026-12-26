// Headers of VP8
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

// Ported to Go from libavcodec/cbs_vp8.c, cbs_vp8.h, cbs_vp8_syntax_template.c and vp8data.c in FFmpeg 9.1.

package vpx

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	cbs.Register(avcodec.VP8, func() cbs.Codec { return vp8Syntax{} })
}

// vp8Syntax is a [cbs.Codec] for VP8. It can only read, as in FFmpeg.
type vp8Syntax struct{}

// Reset implements [cbs.Codec].
func (vp8Syntax) Reset() {}

// Split implements [cbs.Codec]. A packet has one frame.
func (vp8Syntax) Split(data []byte, _ bool) ([]cbs.Unit, error) { return oneFrame(data) }

// oneFrame returns the unit of a packet that has only one frame.
//
// Parameters:
//   - data: the packet.
func oneFrame(data []byte) ([]cbs.Unit, error) {
	if len(data) == 0 {
		return nil, avutil.ErrInvalidData
	}
	return []cbs.Unit{{Data: data}}, nil
}

// Read implements [cbs.Codec].
func (vp8Syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	h := new(RawVP8Frame)
	u.Content = h
	c.Heading("Frame")
	h.readTag(c, u.Data)
	h.readHeader(&boolReader{Coder: c, size: 0xFF})
	h.Data = u.Data[(c.Position()+7)/8:]
}

// Write implements [cbs.Codec].
func (vp8Syntax) Write(c *cbs.Coder, _ *cbs.Unit) { c.Stop(avutil.ErrUnsupported) }

// Join implements [cbs.Codec].
func (vp8Syntax) Join([]cbs.Unit) ([]byte, error) { return nil, avutil.ErrUnsupported }

// boolReader reads the values that VP8 encodes with an arithmetic coder.
type boolReader struct {
	*cbs.Coder
	value, size uint32 // The position in the current interval, and the size of the interval.
	count       int    // The number of bits in value.
}

// bit reads one bit.
//
// Parameters:
//   - name: the name of the element.
//   - probability: the probability of a zero. The value 256 is the certainty.
func (b *boolReader) bit(name string, probability uint8) (v uint32) {
	const bits = 8
	b.value |= b.ReadBits(bits-b.count, name)
	b.count = bits
	split := 1 + (b.size-1)*uint32(probability)>>bits
	if b.value >= split {
		v = 1
		b.size -= split
		b.value -= split
	} else {
		b.size = split
	}
	for b.size < 0x80 {
		b.size <<= 1
		b.value <<= 1
		b.count--
	}
	return v
}

const evenProbability = 0x80 // The two values of a bit have the same probability.

// bits reads the bits of a number.
//
// Parameters:
//   - n: the number of bits.
//   - name: the name of the element.
func (b *boolReader) bits(n int, name string) (v int) {
	for range n {
		v = v<<1 | int(b.bit(name, evenProbability))
	}
	return v
}

// U reads an unsigned number.
//
// Parameters:
//   - n, name, v, index: refer to [cbs.Coder.U].
func (b *boolReader) U(n int, name string, v *int, index ...int) {
	start := b.Peek()
	*v = b.bits(n, name)
	b.Trace(start, name, *v, index...)
}

// Flag reads one bit.
//
// Parameters:
//   - name, v: refer to [cbs.Coder.Flag].
func (b *boolReader) Flag(name string, v *bool) {
	number := 0
	b.U(1, name, &number)
	*v = number != 0
}

// S reads a number and then its sign.
//
// Parameters:
//   - n, name, v, index: refer to [cbs.Coder.U].
func (b *boolReader) S(n int, name string, v *int, index ...int) {
	start := b.Peek()
	if *v = b.bits(n, name); b.bits(1, name) != 0 {
		*v = -*v
	}
	b.Trace(start, name, *v, index...)
}

// has reads a bit that tells if an element is in the data. The filter trace_headers does not show it.
//
// Parameters:
//   - name: the name of the element.
func (b *boolReader) has(name string) bool { return b.bits(1, name) != 0 }

// Change is a new value for a number. The value is not important if Update is false.
type Change struct {
	Update bool
	Value  int
}

// change reads the new values for some numbers.
//
// Parameters:
//   - name: the name of the elements.
//   - list: the numbers.
//   - read: reads the value.
//   - n: the number of bits.
func (b *boolReader) change(name string, list []Change, read func(n int, name string, v *int, index ...int), n int) {
	for i := range list {
		if list[i].Update = b.has(name); list[i].Update {
			read(n, name, &list[i].Value, i)
		}
	}
}

// RawVP8Frame is a frame. The names of the elements are the same as in RFC 6386.
type RawVP8Frame struct {
	IsInter                   bool // The element frame_type. If it is false, this is a key frame.
	Profile                   int
	ShowFrame                 bool
	FirstPartitionLength      int
	Width, HorizontalScale    int
	Height, VerticalScale     int
	ColorSpace, ClampingType  bool
	SegmentationEnable        bool
	UpdateSegmentMap          bool
	UpdateSegmentFeatureData  bool
	SegmentFeatureMode        bool
	SegmentQP                 [4]Change
	SegmentLoopFilterLevel    [4]Change
	SegmentProbs              [3]Change
	LoopFilterType            bool
	LoopFilterLevel           int
	LoopFilterSharpness       int
	ModeRefLFDeltaEnable      bool
	ModeRefLFDeltaUpdate      bool
	RefLFDeltas, ModeLFDeltas [4]Change
	Log2TokenPartitions       int
	BaseQIndex                int
	DeltaQ                    [5]Change // The changes for Y1 DC, Y2 DC, Y2 AC, UV DC and UV AC.
	RefreshGoldenFrame        bool
	RefreshAlternateFrame     bool
	CopyBufferToGolden        int
	CopyBufferToAlternate     int
	RefFrameSignBiasGolden    bool
	RefFrameSignBiasAlternate bool
	RefreshEntropyProbs       bool
	RefreshLastFrame          bool
	CoeffProb                 [4][8][3][11]Change
	MBNoSkipCoeff             bool
	ProbSkipFalse             int
	ProbIntra                 int
	ProbLast, ProbGolden      int
	Intra16x16ProbUpdate      bool
	Intra16x16Prob            [4]int
	IntraChromaProbUpdate     bool
	IntraChromaProb           [3]int
	MVProb                    [2][19]Change

	Data []byte // The bytes that the reader of the header did not use.
}

// readTag reads the first bytes, which do not use the arithmetic coder. The low bits of a number come first.
//
// Parameters:
//   - c: the coder.
//   - data: the frame.
func (h *RawVP8Frame) readTag(c *cbs.Coder, data []byte) {
	number := func(n int, name string, v *int) {
		start, position := c.Peek(), c.Position()
		c.ReadBits(n, name)
		var bytes [4]byte
		copy(bytes[:], data[position/8:])
		*v = int(binary.LittleEndian.Uint32(bytes[:]) >> uint(position%8) & (1<<uint(n) - 1))
		c.Trace(start, name, *v)
	}
	flag := func(name string, v *bool) {
		bit := 0
		number(1, name, &bit)
		*v = bit != 0
	}
	flag("frame_type", &h.IsInter)
	number(3, "profile", &h.Profile)
	flag("show_frame", &h.ShowFrame)
	number(19, "first_partition_length_in_bytes", &h.FirstPartitionLength)
	if h.IsInter {
		return
	}
	c.Fixed(8, "start_code_0", 0x9D)
	c.Fixed(8, "start_code_1", 0x01)
	c.Fixed(8, "start_code_2", 0x2A)
	number(14, "width", &h.Width)
	number(2, "horizontal_scale", &h.HorizontalScale)
	number(14, "height", &h.Height)
	number(2, "vertical_scale", &h.VerticalScale)
}

// deltaNames contains the names of the elements of RawVP8Frame.DeltaQ.
var deltaNames = [...]string{"y1dc_delta_q", "y2dc_delta_q", "y2ac_delta_q", "uvdc_delta_q", "uvac_delta_q"}

// readHeader reads the elements that use the arithmetic coder.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readHeader(b *boolReader) {
	if !h.IsInter {
		b.Flag("color_space", &h.ColorSpace)
		b.Flag("clamping_type", &h.ClampingType)
	}
	b.Flag("segmentation_enable", &h.SegmentationEnable)
	if h.SegmentationEnable {
		h.readSegmentation(b)
	}
	h.readLoopFilter(b)
	b.U(2, "log2_token_partitions", &h.Log2TokenPartitions)
	b.U(7, "base_qindex", &h.BaseQIndex)
	for i, name := range deltaNames {
		if h.DeltaQ[i].Update = b.has(name); h.DeltaQ[i].Update {
			b.S(4, name, &h.DeltaQ[i].Value)
		}
	}
	if h.IsInter {
		h.readReferences(b)
	}
	b.Flag("refresh_entropy_probs", &h.RefreshEntropyProbs)
	if h.IsInter {
		b.Flag("refresh_last_frame", &h.RefreshLastFrame)
	}
	h.readCoefficients(b)
	b.Flag("mb_no_skip_coeff", &h.MBNoSkipCoeff)
	if h.MBNoSkipCoeff {
		b.U(8, "prob_skip_false", &h.ProbSkipFalse)
	}
	if h.IsInter {
		h.readPrediction(b)
	}
}

// readSegmentation reads the elements for the segments of the frame.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readSegmentation(b *boolReader) {
	b.Flag("update_segment_map", &h.UpdateSegmentMap)
	b.Flag("update_segment_feature_data", &h.UpdateSegmentFeatureData)
	if h.UpdateSegmentFeatureData {
		b.Flag("segment_feature_mode", &h.SegmentFeatureMode)
		b.change("segment_qp", h.SegmentQP[:], b.S, 7)
		b.change("segment_loop_filter_level", h.SegmentLoopFilterLevel[:], b.S, 6)
	}
	if h.UpdateSegmentMap {
		b.change("segment_probs", h.SegmentProbs[:], b.U, 8)
	}
}

// readLoopFilter reads the elements for the filter at the edges of the blocks.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readLoopFilter(b *boolReader) {
	b.Flag("loop_filter_type", &h.LoopFilterType)
	b.U(6, "loop_filter_level", &h.LoopFilterLevel)
	b.U(3, "loop_filter_sharpness", &h.LoopFilterSharpness)
	b.Flag("mode_ref_lf_delta_enable", &h.ModeRefLFDeltaEnable)
	if !h.ModeRefLFDeltaEnable {
		return
	}
	if h.ModeRefLFDeltaUpdate = b.has("mode_ref_lf_delta_update"); h.ModeRefLFDeltaUpdate {
		b.change("ref_lf_deltas", h.RefLFDeltas[:], b.S, 6)
		b.change("mode_lf_deltas", h.ModeLFDeltas[:], b.S, 6)
	}
}

// readReferences reads which reference frames change.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readReferences(b *boolReader) {
	b.Flag("refresh_golden_frame", &h.RefreshGoldenFrame)
	b.Flag("refresh_alternate_frame", &h.RefreshAlternateFrame)
	if !h.RefreshGoldenFrame {
		b.U(2, "copy_buffer_to_golden", &h.CopyBufferToGolden)
	}
	if !h.RefreshAlternateFrame {
		b.U(2, "copy_buffer_to_alternate", &h.CopyBufferToAlternate)
	}
	b.Flag("ref_frame_sign_bias_golden", &h.RefFrameSignBiasGolden)
	b.Flag("ref_frame_sign_bias_alternate", &h.RefFrameSignBiasAlternate)
}

// readCoefficients reads the new probabilities for the coefficients.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readCoefficients(b *boolReader) {
	const name = "coeff_prob"
	for i := range h.CoeffProb {
		for j := range h.CoeffProb[i] {
			for k := range h.CoeffProb[i][j] {
				for l := range h.CoeffProb[i][j][k] {
					v := &h.CoeffProb[i][j][k][l]
					if b.bit(name, coeffUpdateProbs[i][j][k][l]) != 0 {
						v.Update = true
						b.U(8, name, &v.Value, i, j, k, l)
					}
				}
			}
		}
	}
}

// readPrediction reads the new probabilities for the types of prediction and for the motion.
//
// Parameters:
//   - b: the coder.
func (h *RawVP8Frame) readPrediction(b *boolReader) {
	b.U(8, "prob_intra", &h.ProbIntra)
	b.U(8, "prob_last", &h.ProbLast)
	b.U(8, "prob_golden", &h.ProbGolden)
	if h.Intra16x16ProbUpdate = b.has("intra_16x16_prob"); h.Intra16x16ProbUpdate {
		for i := range h.Intra16x16Prob {
			b.U(8, "intra_16x16_prob", &h.Intra16x16Prob[i], i)
		}
	}
	if h.IntraChromaProbUpdate = b.has("intra_chrome_prob"); h.IntraChromaProbUpdate {
		for i := range h.IntraChromaProb {
			b.U(8, "intra_chrome_prob", &h.IntraChromaProb[i], i)
		}
	}
	for i := range h.MVProb {
		for j := range h.MVProb[i] {
			if v := &h.MVProb[i][j]; b.has("mv_prob") {
				v.Update = true
				b.U(7, "mv_prob", &v.Value, i, j)
			}
		}
	}
}

// coeffUpdateProbs contains the probability that the header does not change the probability of a coefficient.
var coeffUpdateProbs = [4][8][3][11]uint8{
	{
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{176, 246, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{223, 241, 252, 255, 255, 255, 255, 255, 255, 255, 255},
			{249, 253, 253, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 244, 252, 255, 255, 255, 255, 255, 255, 255, 255},
			{234, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{253, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 246, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{239, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 254, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 248, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{251, 255, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{251, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 254, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 253, 255, 254, 255, 255, 255, 255, 255, 255},
			{250, 255, 254, 255, 254, 255, 255, 255, 255, 255, 255},
			{254, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
	},
	{
		{
			{217, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{225, 252, 241, 253, 255, 255, 254, 255, 255, 255, 255},
			{234, 250, 241, 250, 253, 255, 253, 254, 255, 255, 255},
		},
		{
			{255, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{223, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{238, 253, 254, 254, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 248, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{249, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 253, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{247, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{252, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{253, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{250, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
	},
	{
		{
			{186, 251, 250, 255, 255, 255, 255, 255, 255, 255, 255},
			{234, 251, 244, 254, 255, 255, 255, 255, 255, 255, 255},
			{251, 251, 243, 253, 254, 255, 254, 255, 255, 255, 255},
		},
		{
			{255, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{236, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{251, 253, 253, 254, 254, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 254, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
	},
	{
		{
			{248, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{250, 254, 252, 254, 255, 255, 255, 255, 255, 255, 255},
			{248, 254, 249, 253, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 253, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{246, 253, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{252, 254, 251, 254, 254, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 254, 252, 255, 255, 255, 255, 255, 255, 255, 255},
			{248, 254, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{253, 255, 254, 254, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 251, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{245, 251, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{253, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 251, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{252, 253, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 254, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 252, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{249, 255, 254, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 254, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 253, 255, 255, 255, 255, 255, 255, 255, 255},
			{250, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
		{
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{254, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
			{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255},
		},
	},
}
