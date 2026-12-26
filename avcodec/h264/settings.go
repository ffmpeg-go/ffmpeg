// Settings of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264dec.c in FFmpeg 9.1.

package h264

import (
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// settings has the options of the decoder.
type settings struct {
	sized       bool // The stream has the size of each unit before it, and sizeBytes is the number of bytes in the size.
	sizeBytes   int
	x264Build   int  // The version of the encoder x264 if the stream does not have it, or -1.
	skipGray    bool // The user does not want pictures that depend on absent references.
	avoidGray   bool // Use a different reference if the correct one is absent.
	skip        avcodec.Discard
	skipPixels  bool // The user needs only the information about the pictures.
	showDamaged bool // Also show the pictures before the first correct one.
	crop        bool // Remove the invisible parts of the pictures. If not, the frames tell their size.
	unaligned   bool // Remove all invisible columns, although this moves the rows to addresses that are slow.
	repair      bool // Repair damaged pictures.
	detectBugs  bool // Find out which rules of the standard the encoder did not obey.
	zeroCounts  bool // Refer to slice.countsAreZero.
}

// These are the bits of the options with flags.
const (
	flagUnaligned   = 1 << 0
	flagShowDamaged = 1 << 3

	bugAuto       = 1 << 0
	bugZeroCounts = 1 << 16
)

// readSettings reads the options.
//
// Parameters:
//   - o: the options.
func readSettings(o *avutil.Options) settings {
	flags := avutil.Flags(o, "flags", 0, map[string]int{"unaligned": flagUnaligned, "output_corrupt": flagShowDamaged})
	bugs := avutil.Flags(o, "bug", bugAuto, map[string]int{"autodetect": bugAuto, "h264_dp_nnz": bugZeroCounts})
	levels := map[string]int{
		"none": int(avcodec.DiscardNone), "default": int(avcodec.DiscardDefault),
		"noref": int(avcodec.DiscardUnreferenced), "bidir": int(avcodec.DiscardBidirectional),
		"nointra": int(avcodec.DiscardNonIntra), "nokey": int(avcodec.DiscardNonKey), "all": int(avcodec.DiscardAll),
	}
	level := func(name string) avcodec.Discard {
		return avcodec.Discard(o.NamedInt(name, 0, math.MinInt32, math.MaxInt32, levels))
	}
	noPrediction, noTransform := level("skip_pred") >= avcodec.DiscardAll, level("skip_idct") >= avcodec.DiscardAll
	return settings{
		sized:       o.Bool("is_avc", false),
		sizeBytes:   o.Int("nal_length_size", 0, 0, 4),
		x264Build:   o.Int("x264_build", -1, -1, math.MaxInt32),
		skipGray:    o.Bool("skip_gray", false),
		avoidGray:   o.Bool("noref_gray", true),
		skip:        level("skip_frame"),
		skipPixels:  noPrediction && noTransform,
		showDamaged: flags&flagShowDamaged != 0,
		crop:        o.Bool("apply_cropping", true),
		unaligned:   flags&flagUnaligned != 0,
		repair:      o.Bool("enable_er", true),
		detectBugs:  bugs&bugAuto != 0,
		zeroCounts:  bugs&bugZeroCounts != 0,
	}
}

// skips tells if the user does not want a picture.
//
// Parameters:
//   - h: the header of the first slice.
//   - recovery: the number of frames until the picture is correct, or -1.
func (s *settings) skips(h *header, recovery int) bool {
	return s.skip >= avcodec.DiscardUnreferenced && !h.isReference ||
		s.skip >= avcodec.DiscardBidirectional && h.kind == bidirectionalSlice ||
		s.skip >= avcodec.DiscardNonIntra && h.kind != intraSlice ||
		s.skip >= avcodec.DiscardNonKey && !h.key && recovery < 0 ||
		s.skip >= avcodec.DiscardAll
}
