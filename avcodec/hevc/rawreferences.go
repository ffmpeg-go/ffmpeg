// Syntax of the sets of reference pictures of HEVC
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

// Ported to Go from libavcodec/cbs_h265.h and libavcodec/cbs_h265_syntax_template.c in FFmpeg 9.1.

package hevc

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// RawRefPicSet contains the reference pictures of a picture that are near to it (st_ref_pic_set).
type RawRefPicSet struct {
	InterRefPicSetPredictionFlag bool // The set is a change of a previous set.
	DeltaIdxMinus1               int
	DeltaRPSSign                 bool
	AbsDeltaRPSMinus1            int
	UsedByCurrPicFlag            [mostPictures]bool
	UseDeltaFlag                 [mostPictures]bool

	// The pictures before and after the current one. The nearest picture is the first one. If the set is a change of a
	// previous set, the program calculates them.
	Negative, Positive []RawRefPic
}

// RawRefPic is a reference picture.
type RawRefPic struct {
	DeltaPOCMinus1    int  // The distance from the previous picture in the list.
	UsedByCurrPicFlag bool // If it is false, only a subsequent picture uses the reference picture.
}

// count returns the number of pictures.
func (h *RawRefPicSet) count() int { return len(h.Negative) + len(h.Positive) }

// used returns the number of pictures that the current picture uses.
func (h *RawRefPicSet) used() (count int) {
	for _, list := range [2][]RawRefPic{h.Negative, h.Positive} {
		for _, picture := range list {
			if picture.UsedByCurrPicFlag {
				count++
			}
		}
	}
	return count
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - previous: the sets before this one.
//   - inSlice: true if the set is in the header of a slice.
func (h *RawRefPicSet) code(c *cbs.Coder, previous []RawRefPicSet, inSlice bool) {
	c.FlagIf(len(previous) > 0, "inter_ref_pic_set_prediction_flag", &h.InterRefPicSetPredictionFlag, false)
	if h.InterRefPicSetPredictionFlag {
		if inSlice {
			c.UE("delta_idx_minus1", &h.DeltaIdxMinus1, 0, len(previous)-1)
		} else {
			c.Infer("delta_idx_minus1", &h.DeltaIdxMinus1, 0)
		}
		h.codeChange(c, &previous[len(previous)-1-h.DeltaIdxMinus1])
		return
	}

	negative, positive := len(h.Negative), len(h.Positive)
	c.UE("num_negative_pics", &negative, 0, mostPictures-1)
	c.UE("num_positive_pics", &positive, 0, mostPictures-1-negative)
	for i := range cbs.Sized(c, &h.Negative, negative) {
		c.UE("delta_poc_s0_minus1", &h.Negative[i].DeltaPOCMinus1, 0, mostStep, i)
		c.Flag("used_by_curr_pic_s0_flag", &h.Negative[i].UsedByCurrPicFlag, i)
	}
	for i := range cbs.Sized(c, &h.Positive, positive) {
		c.UE("delta_poc_s1_minus1", &h.Positive[i].DeltaPOCMinus1, 0, mostStep, i)
		c.Flag("used_by_curr_pic_s1_flag", &h.Positive[i].UsedByCurrPicFlag, i)
	}
}

// codeChange codes the difference from a previous set, and calculates the pictures of this set.
//
// Parameters:
//   - c: the coder.
//   - reference: the previous set.
func (h *RawRefPicSet) codeChange(c *cbs.Coder, reference *RawRefPicSet) {
	c.Flag("delta_rps_sign", &h.DeltaRPSSign)
	c.UE("abs_delta_rps_minus1", &h.AbsDeltaRPSMinus1, 0, mostStep)
	last := reference.count() // The last flags are for the picture of the previous set.
	kept := 0
	for i := range last + 1 {
		c.Flag("used_by_curr_pic_flag", &h.UsedByCurrPicFlag[i], i)
		if h.UsedByCurrPicFlag[i] {
			c.Infer("use_delta_flag", &h.UseDeltaFlag[i], true)
		} else {
			c.Flag("use_delta_flag", &h.UseDeltaFlag[i], i)
		}
		if h.UseDeltaFlag[i] {
			kept++
		}
	}
	if kept >= mostPictures {
		c.Fail("the set of reference pictures has too many pictures")
	}
	negative, positive := h.change(reference)
	if c.Reading() {
		h.Negative, h.Positive = negative, positive
	} else if !slices.Equal(h.Negative, negative) || !slices.Equal(h.Positive, positive) {
		c.Fail("the set of reference pictures does not agree with its change of the previous set")
	}
}

// change calculates the pictures of the set from those of a previous set. Refer to 7.4.8 in the specification.
//
// Parameters:
//   - reference: the previous set.
func (h *RawRefPicSet) change(reference *RawRefPicSet) (negative, positive []RawRefPic) {
	delta := h.AbsDeltaRPSMinus1 + 1
	if h.DeltaRPSSign {
		delta = -delta
	}

	// Find the distance of each picture in the previous set from the current picture. The flags have the same sequence.
	last := reference.count()
	var distances [mostPictures]int
	distance := delta
	for i, picture := range reference.Negative {
		distance -= picture.DeltaPOCMinus1 + 1
		distances[i] = distance
	}
	distance = delta
	for i, picture := range reference.Positive {
		distance += picture.DeltaPOCMinus1 + 1
		distances[len(reference.Negative)+i] = distance
	}
	distances[last] = delta

	// Each list starts at the picture that is nearest to the current one. Thus the pictures that change from one list to the
	// other are the first ones, in the opposite sequence. The picture of the previous set is after them.
	var nearest [2]int // The distance of the last picture in each list.
	add := func(i int) {
		distance := distances[i]
		if !h.UseDeltaFlag[i] {
			return
		}
		if distance < 0 {
			negative = append(negative, RawRefPic{nearest[0] - distance - 1, h.UsedByCurrPicFlag[i]})
			nearest[0] = distance
		} else if distance > 0 {
			positive = append(positive, RawRefPic{distance - nearest[1] - 1, h.UsedByCurrPicFlag[i]})
			nearest[1] = distance
		}
	}
	changesList := func(i int) bool { return (i < len(reference.Negative)) == (distances[i] > 0) }
	for i := last - 1; i >= 0; i-- {
		if changesList(i) {
			add(i)
		}
	}
	add(last)
	for i := range last {
		if !changesList(i) {
			add(i)
		}
	}
	return negative, positive
}
