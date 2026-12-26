// Parts that the headers of VVC sequences, pictures and slices have in common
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

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// Many elements are in the parameter sets, in the header of a picture and in the header of a slice. Their names are different
// only in the prefix. The variables with the names of such elements let one function code them.

// inPrefixes makes the names for the parameter sets, the header of a picture and the header of a slice.
//
// Parameters:
//   - names: makes the names with a prefix.
func inPrefixes[T any](names func(prefix string) T) (sps, pps, picture, slice T) {
	return names("sps_"), names("pps_"), names("ph_"), names("sh_")
}

// ceilLog2 returns the number of bits that are necessary for the numbers below a limit.
//
// Parameters:
//   - limit: the limit. It is larger than 0.
func ceilLog2(limit int) int { return bits.Len(uint(limit - 1)) }

// ceilShift returns v/2^shift, rounded up.
//
// Parameters:
//   - v, shift: the numbers.
func ceilShift(v, shift int) int { return (v + 1<<uint(shift) - 1) >> uint(shift) }

// RawPartition tells how the encoder can divide the blocks of a type of slice.
type RawPartition struct{ MinQT, MaxDepth, MaxBT, MaxTT int }

// partitionNames contains the names of the elements of [RawPartition].
type partitionNames struct{ minQT, maxDepth, maxBT, maxTT string }

// newPartitionNames returns the names for each type of slice.
//
// Parameters:
//   - prefix: the prefix.
func newPartitionNames(prefix string) *partitionSetNames {
	names := func(slice string) partitionNames {
		return partitionNames{
			minQT:    prefix + "log2_diff_min_qt_min_cb_" + slice,
			maxDepth: prefix + "max_mtt_hierarchy_depth_" + slice,
			maxBT:    prefix + "log2_diff_max_bt_min_qt_" + slice,
			maxTT:    prefix + "log2_diff_max_tt_min_qt_" + slice,
		}
	}
	return &partitionSetNames{names("intra_slice_luma"), names("intra_slice_chroma"), names("inter_slice")}
}

// partitionSetNames contains the names for the luma and the chroma of slices with intra prediction, and for the other slices.
type partitionSetNames struct{ intraLuma, intraChroma, inter partitionNames }

var spsPartition, _, picturePartition, _ = inPrefixes(newPartitionNames)

// mostTransform is the logarithm of the size of the largest transform.
const mostTransform = 6

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - sps: the sequence. It has the sizes of the blocks.
//   - mostBT: the logarithm of the largest block that the encoder can divide into two parts.
//   - usual: the elements that apply if there are no divisions into two or three parts. It uses only MaxBT and MaxTT.
func (h *RawPartition) code(c *cbs.Coder, names *partitionNames, sps *RawSPS, mostBT int, usual RawPartition) {
	smallest := sps.minCbLog2()
	most := min(mostTransform, sps.ctbLog2())
	c.UE(names.minQT, &h.MinQT, 0, most-smallest)
	c.UE(names.maxDepth, &h.MaxDepth, 0, 2*(sps.ctbLog2()-smallest))
	if h.MaxDepth != 0 {
		smallest += h.MinQT
		c.UE(names.maxBT, &h.MaxBT, 0, mostBT-smallest)
		c.UE(names.maxTT, &h.MaxTT, 0, most-smallest)
	} else {
		c.Infer(names.maxBT, &h.MaxBT, usual.MaxBT)
		c.Infer(names.maxTT, &h.MaxTT, usual.MaxTT)
	}
}

// RawBoundaries contains lines in the picture that the filters do not cross.
type RawBoundaries struct{ PosXMinus1, PosYMinus1 []int }

// boundaryNames contains the names of the elements of [RawBoundaries].
type boundaryNames struct{ countX, posX, countY, posY string }

// newBoundaryNames returns the names with a prefix.
//
// Parameters:
//   - prefix: the prefix.
func newBoundaryNames(prefix string) *boundaryNames {
	return &boundaryNames{
		countX: prefix + "num_ver_virtual_boundaries", posX: prefix + "virtual_boundary_pos_x_minus1",
		countY: prefix + "num_hor_virtual_boundaries", posY: prefix + "virtual_boundary_pos_y_minus1",
	}
}

var spsBoundaries, _, pictureBoundaries, _ = inPrefixes(newBoundaryNames)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - width, height: the size of the picture.
func (h *RawBoundaries) code(c *cbs.Coder, names *boundaryNames, width, height int) {
	codeBoundaries(c, names.countX, names.posX, &h.PosXMinus1, width)
	codeBoundaries(c, names.countY, names.posY, &h.PosYMinus1, height)
}

// codeBoundaries codes the lines in one direction.
//
// Parameters:
//   - c: the coder.
//   - countName, name: the names of the elements for the number of lines, and for the position of a line.
//   - positions: the positions in units of 8 samples.
//   - size: the size of the picture in the opposite direction.
func codeBoundaries(c *cbs.Coder, countName, name string, positions *[]int, size int) {
	count, most := len(*positions), mostBoundaries
	if size <= 8 {
		most = 0
	}
	c.UE(countName, &count, 0, most)
	for i := range cbs.Sized(c, positions, count) {
		c.UE(name, &(*positions)[i], 0, (size+7)/8-2, i)
	}
}

// RawDeblocking contains the changes of the strength of the filter at the edges of the blocks.
type RawDeblocking struct {
	LumaBetaOffsetDiv2, LumaTcOffsetDiv2 int
	CbBetaOffsetDiv2, CbTcOffsetDiv2     int
	CrBetaOffsetDiv2, CrTcOffsetDiv2     int
}

// deblockingNames contains the names of the elements of [RawDeblocking].
type deblockingNames struct{ lumaBeta, lumaTc, cbBeta, cbTc, crBeta, crTc string }

// newDeblockingNames returns the names with a prefix.
//
// Parameters:
//   - prefix: the prefix.
func newDeblockingNames(prefix string) *deblockingNames {
	return &deblockingNames{
		lumaBeta: prefix + "luma_beta_offset_div2", lumaTc: prefix + "luma_tc_offset_div2",
		cbBeta: prefix + "cb_beta_offset_div2", cbTc: prefix + "cb_tc_offset_div2",
		crBeta: prefix + "cr_beta_offset_div2", crTc: prefix + "cr_tc_offset_div2",
	}
}

var _, ppsDeblocking, pictureDeblocking, sliceDeblocking = inPrefixes(newDeblockingNames)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - hasChroma: true if the chroma has its own values. If not, it has those of the luma.
func (h *RawDeblocking) code(c *cbs.Coder, names *deblockingNames, hasChroma bool) {
	const most = 12
	c.SE(names.lumaBeta, &h.LumaBetaOffsetDiv2, -most, most)
	c.SE(names.lumaTc, &h.LumaTcOffsetDiv2, -most, most)
	if hasChroma {
		c.SE(names.cbBeta, &h.CbBetaOffsetDiv2, -most, most)
		c.SE(names.cbTc, &h.CbTcOffsetDiv2, -most, most)
		c.SE(names.crBeta, &h.CrBetaOffsetDiv2, -most, most)
		c.SE(names.crTc, &h.CrTcOffsetDiv2, -most, most)
	} else {
		c.Infer(names.cbBeta, &h.CbBetaOffsetDiv2, h.LumaBetaOffsetDiv2)
		c.Infer(names.cbTc, &h.CbTcOffsetDiv2, h.LumaTcOffsetDiv2)
		c.Infer(names.crBeta, &h.CrBetaOffsetDiv2, h.LumaBetaOffsetDiv2)
		c.Infer(names.crTc, &h.CrTcOffsetDiv2, h.LumaTcOffsetDiv2)
	}
}

// RawALF tells which adaptation parameter sets (APS) the adaptive filter uses.
type RawALF struct {
	EnabledFlag                      bool
	NumAPSIDsLuma                    int
	APSIDLuma                        [7]int
	CbEnabledFlag, CrEnabledFlag     bool
	APSIDChroma                      int
	CCCbEnabledFlag, CCCrEnabledFlag bool
	CCCbAPSID, CCCrAPSID             int
}

// alfNames contains the names of the elements of [RawALF].
type alfNames struct {
	enabled, count, luma, cbEnabled, crEnabled, chroma, ccCbEnabled, ccCb, ccCrEnabled, ccCr string
}

// newALFNames returns the names with a prefix.
//
// Parameters:
//   - prefix: the prefix.
func newALFNames(prefix string) *alfNames {
	return &alfNames{
		enabled: prefix + "alf_enabled_flag", count: prefix + "num_alf_aps_ids_luma", luma: prefix + "alf_aps_id_luma",
		cbEnabled: prefix + "alf_cb_enabled_flag", crEnabled: prefix + "alf_cr_enabled_flag",
		chroma:      prefix + "alf_aps_id_chroma",
		ccCbEnabled: prefix + "alf_cc_cb_enabled_flag", ccCb: prefix + "alf_cc_cb_aps_id",
		ccCrEnabled: prefix + "alf_cc_cr_enabled_flag", ccCr: prefix + "alf_cc_cr_aps_id",
	}
}

var _, _, pictureALF, sliceALF = inPrefixes(newALFNames)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - sps: the sequence.
func (h *RawALF) code(c *cbs.Coder, names *alfNames, sps *RawSPS) {
	c.Flag(names.enabled, &h.EnabledFlag)
	if !h.EnabledFlag {
		return
	}
	c.U(3, names.count, &h.NumAPSIDsLuma)
	for i := range h.NumAPSIDsLuma {
		c.U(3, names.luma, &h.APSIDLuma[i], i)
	}
	c.FlagIf(sps.hasChroma(), names.cbEnabled, &h.CbEnabledFlag, false)
	c.FlagIf(sps.hasChroma(), names.crEnabled, &h.CrEnabledFlag, false)
	if h.CbEnabledFlag || h.CrEnabledFlag {
		c.U(3, names.chroma, &h.APSIDChroma)
	}
	if !sps.CCALFEnabledFlag {
		return
	}
	c.Flag(names.ccCbEnabled, &h.CCCbEnabledFlag)
	if h.CCCbEnabledFlag {
		c.U(3, names.ccCb, &h.CCCbAPSID)
	}
	c.Flag(names.ccCrEnabled, &h.CCCrEnabledFlag)
	if h.CCCrEnabledFlag {
		c.U(3, names.ccCr, &h.CCCrAPSID)
	}
}

// RawRefPicList is a list of reference pictures (ref_pic_list_struct).
type RawRefPicList struct {
	LTRPInHeaderFlag bool // The positions of the long-term pictures are in the header of the picture or of the slice.
	Entries          []RawRefPic
}

// RawRefPic is a reference picture.
type RawRefPic struct {
	InterLayerFlag bool // The picture is in a different layer. Then the element ILRPIdx selects the layer.
	ILRPIdx        int

	STFlag            bool // The picture is near to the current one.
	AbsDeltaPOC       int
	STRPEntrySignFlag bool
	POCLsb            int // The position of a long-term picture.
}

// longTerms returns the number of long-term pictures.
func (h *RawRefPicList) longTerms() (count int) {
	for _, picture := range h.Entries {
		if !picture.InterLayerFlag && !picture.STFlag {
			count++
		}
	}
	return count
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
//   - sps: the sequence.
//   - inSPS: true if the list is a part of the sequence parameter set.
func (h *RawRefPicList) code(c *cbs.Coder, sets *rawSets, sps *RawSPS, inSPS bool) {
	references := sps.directReferences(c, sets)
	count := len(h.Entries)
	c.UE("num_ref_entries", &count, 0, mostRefs)
	if sps.LongTermRefPicsFlag && (!inSPS || count > 0) {
		c.FlagIf(inSPS, "ltrp_in_header_flag", &h.LTRPInHeaderFlag, true)
	}
	longTerms := 0
	for i := range cbs.Sized(c, &h.Entries, count) {
		p := &h.Entries[i]
		c.FlagIf(sps.InterLayerPredictionEnabledFlag, "inter_layer_ref_pic_flag", &p.InterLayerFlag, false, i)
		if p.InterLayerFlag {
			if references == 0 {
				c.Fail("the layer has no reference layer")
			}
			c.UE("ilrp_idx", &p.ILRPIdx, 0, references-1, i)
			continue
		}
		c.FlagIf(sps.LongTermRefPicsFlag, "st_ref_pic_flag", &p.STFlag, true, i)
		if p.STFlag {
			c.UE("abs_delta_poc_st", &p.AbsDeltaPOC, 0, 1<<15-1, i)
			// Only a stream with weighted prediction can have the same picture two times.
			canRepeat := (sps.WeightedPredFlag || sps.WeightedBipredFlag) && i != 0
			if !canRepeat || p.AbsDeltaPOC > 0 {
				c.Flag("strp_entry_sign_flag", &p.STRPEntrySignFlag, i)
			}
		} else if !h.LTRPInHeaderFlag {
			c.U(sps.pocBits(), "rpls_poc_lsb_lt", &p.POCLsb, longTerms)
			longTerms++
		}
	}
}

// RawRefPicLists contains the two lists of reference pictures of a picture or of a slice.
type RawRefPicLists [2]struct {
	SPSFlag  bool // The list is the one in the sequence parameter set with the number Idx.
	Idx      int
	List     RawRefPicList
	LongTerm []RawLongTermPic
}

// RawLongTermPic contains the position of a long-term reference picture.
type RawLongTermPic struct {
	POCLsb                      int
	DeltaPOCMsbCyclePresentFlag bool
	DeltaPOCMsbCycle            int
}

// count returns the number of pictures in a list.
//
// Parameters:
//   - i: the number of the list.
func (h *RawRefPicLists) count(i int) int { return len(h[i].List.Entries) }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
//   - pps, sps: the parameter sets of the picture.
func (h *RawRefPicLists) code(c *cbs.Coder, sets *rawSets, pps *RawPPS, sps *RawSPS) {
	for i := range h {
		l := &h[i]
		lists := sps.RefPicLists[i]
		hasIndex := i == 0 || pps.RPL1IdxPresentFlag // If not, the elements are the same as those of the first list.
		switch {
		case len(lists) == 0:
			c.Infer("rpl_sps_flag", &l.SPSFlag, false)
		case hasIndex:
			c.Flag("rpl_sps_flag", &l.SPSFlag, i)
		default:
			c.Infer("rpl_sps_flag", &l.SPSFlag, h[0].SPSFlag)
		}
		if !l.SPSFlag {
			l.List.code(c, sets, sps, false)
		} else {
			switch {
			case len(lists) == 1:
				c.Infer("rpl_idx", &l.Idx, 0)
			case hasIndex:
				c.Range(ceilLog2(len(lists)), "rpl_idx", &l.Idx, 0, len(lists)-1, i)
			default:
				c.Infer("rpl_idx", &l.Idx, h[0].Idx)
			}
			l.List = RawRefPicList{}
			if l.Idx < len(lists) {
				l.List = lists[l.Idx]
			}
		}

		for j := range cbs.Sized(c, &l.LongTerm, l.List.longTerms()) {
			p := &l.LongTerm[j]
			if l.List.LTRPInHeaderFlag {
				c.U(sps.pocBits(), "poc_lsb_lt", &p.POCLsb, i, j)
			}
			c.Flag("delta_poc_msb_cycle_present_flag", &p.DeltaPOCMsbCyclePresentFlag, i, j)
			if p.DeltaPOCMsbCyclePresentFlag {
				c.UE("delta_poc_msb_cycle_lt", &p.DeltaPOCMsbCycle, 0, 1<<uint(32-sps.pocBits()), i, j)
			}
		}
	}
}

// RawPredWeightTable contains the weights of the reference pictures.
type RawPredWeightTable struct {
	LumaLog2WeightDenom        int
	DeltaChromaLog2WeightDenom int
	Lists                      [2][]RawWeight
}

// RawWeight contains the weights of a reference picture.
type RawWeight struct {
	LumaFlag, ChromaFlag                 bool
	DeltaLumaWeight, LumaOffset          int
	DeltaChromaWeight, DeltaChromaOffset [2]int
}

// weightNames contains the names of the elements of [RawWeight] for each list.
type weightNames struct {
	count, lumaFlag, chromaFlag, luma, lumaOffset, chroma, chromaOffset string
}

var weights = [2]weightNames{
	{
		"num_l0_weights", "luma_weight_l0_flag", "chroma_weight_l0_flag", "delta_luma_weight_l0", "luma_offset_l0",
		"delta_chroma_weight_l0", "delta_chroma_offset_l0",
	},
	{
		"num_l1_weights", "luma_weight_l1_flag", "chroma_weight_l1_flag", "delta_luma_weight_l1", "luma_offset_l1",
		"delta_chroma_weight_l1", "delta_chroma_offset_l1",
	},
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
//   - lists: the reference pictures.
//   - active: the numbers of reference pictures that the slice uses. It is nil if the table is in the header of the picture.
//     Then the table contains the numbers.
func (h *RawPredWeightTable) code(c *cbs.Coder, pps *RawPPS, sps *RawSPS, lists *RawRefPicLists, active *[2]int) {
	c.UE("luma_log2_weight_denom", &h.LumaLog2WeightDenom, 0, 7)
	if sps.hasChroma() {
		c.SE("delta_chroma_log2_weight_denom", &h.DeltaChromaLog2WeightDenom, -h.LumaLog2WeightDenom, 7-h.LumaLog2WeightDenom)
	} else {
		c.Infer("delta_chroma_log2_weight_denom", &h.DeltaChromaLog2WeightDenom, 0)
	}
	for i := range h.Lists {
		names := &weights[i]
		count := len(h.Lists[i])
		switch {
		case i == 1 && (!pps.WeightedBipredFlag || lists.count(i) == 0):
			count = 0
		case active == nil:
			c.UE(names.count, &count, 0, min(15, lists.count(i)))
		default:
			count = active[i]
		}
		codeWeights(c, names, cbs.Sized(c, &h.Lists[i], count), sps.hasChroma())
	}
}

// codeWeights codes the weights for one list of pictures.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - list: the weights.
//   - hasChroma: true if the pictures have chroma samples.
func codeWeights(c *cbs.Coder, names *weightNames, list []RawWeight, hasChroma bool) {
	const low, high = -128, 127
	for i := range list {
		c.Flag(names.lumaFlag, &list[i].LumaFlag, i)
	}
	if hasChroma {
		for i := range list {
			c.Flag(names.chromaFlag, &list[i].ChromaFlag, i)
		}
	}
	for i := range list {
		w := &list[i]
		if w.LumaFlag {
			c.SE(names.luma, &w.DeltaLumaWeight, low, high, i)
			c.SE(names.lumaOffset, &w.LumaOffset, low, high, i)
		} else {
			c.Infer(names.luma, &w.DeltaLumaWeight, 0)
			c.Infer(names.lumaOffset, &w.LumaOffset, 0)
		}
		if w.ChromaFlag {
			for j := range w.DeltaChromaWeight {
				c.SE(names.chroma, &w.DeltaChromaWeight[j], low, high, i, j)
				c.SE(names.chromaOffset, &w.DeltaChromaOffset[j], 4*low, 4*high, i, j)
			}
		}
	}
}
