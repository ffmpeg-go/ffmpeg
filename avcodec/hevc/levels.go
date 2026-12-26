// Levels of HEVC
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

// Ported to Go from libavcodec/h265_profile_level.c and libavcodec/bsf/h265_metadata.c in FFmpeg 9.1.

package hevc

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// levelLimits contains the limits of a level.
type levelLimits struct {
	name            string
	level           int
	samples         int // The number of luma samples in a picture.
	tileRows        int
	tileColumns     int
	bitRate         int64 // In units that depend on the profile.
	bitRateHighTier int64 // It is 0 if the level has no high tier.
}

// levels contains the limits of all levels, from the lowest one to the highest one.
var levels = [...]levelLimits{
	{"1", 30, 36864, 1, 1, 128, 0},
	{"2", 60, 122880, 1, 1, 1500, 0},
	{"2.1", 63, 245760, 1, 1, 3000, 0},
	{"3", 90, 552960, 2, 2, 6000, 0},
	{"3.1", 93, 983040, 3, 3, 10000, 0},
	{"4", 120, 2228224, 5, 5, 12000, 30000},
	{"4.1", 123, 2228224, 5, 5, 20000, 50000},
	{"5", 150, 8912896, 11, 10, 25000, 100000},
	{"5.1", 153, 8912896, 11, 10, 40000, 160000},
	{"5.2", 156, 8912896, 11, 10, 60000, 240000},
	{"6", 180, 35651584, 22, 20, 60000, 240000},
	{"6.1", 183, 35651584, 22, 20, 120000, 480000},
	{"6.2", 186, 35651584, 22, 20, 240000, 800000},
}

// levelMost is the level without limits.
var levelMost = levelLimits{name: "8.5", level: 255}

// These are the values of the flags of a profile.
const (
	off  flagRule = iota // The stream must have the value 0.
	on                   // The stream must have the value 1.
	free                 // The flag has no effect.
)

// flagRule is the necessary value of a flag.
type flagRule uint8

// profileLimits contains the properties of a profile.
type profileLimits struct {
	profile int
	isFast  bool // The bit rate can be very high.

	// flags contains the necessary flags: 14, 12, 10 and 8 bits, 4:2:2, 4:2:0, gray, only key pictures, only one picture,
	// and a low bit rate.
	flags [10]flagRule

	bitRateFactor int64 // The unit of the bit rate for full units.
	pictures      int   // The number of pictures that the decoder keeps for the largest picture.
}

// profiles contains the profiles. If a stream agrees with more than one profile, the first one applies.
var profiles = [...]profileLimits{
	{4, false, [...]flagRule{free, on, on, on, on, on, on, off, off, on}, 733, 6},                  // Monochrome
	{4, false, [...]flagRule{free, on, on, off, on, on, on, off, off, on}, 917, 6},                 // Monochrome 10
	{4, false, [...]flagRule{free, on, off, off, on, on, on, off, off, on}, 1100, 6},               // Monochrome 12
	{4, false, [...]flagRule{free, off, off, off, on, on, on, off, off, on}, 1467, 6},              // Monochrome 16
	{1, false, [...]flagRule{free, free, free, free, free, free, free, free, free, free}, 1100, 6}, // Main
	{9, false, [...]flagRule{on, on, on, on, on, on, off, off, off, on}, 1100, 7},                  // Screen-Extended Main
	{2, false, [...]flagRule{free, free, free, free, free, free, free, free, off, free}, 1100, 6},  // Main 10
	{9, false, [...]flagRule{on, on, on, off, on, on, off, off, off, on}, 1100, 7},                 // Screen-Extended Main 10
	{4, false, [...]flagRule{free, on, off, off, on, on, off, off, off, on}, 1650, 6},              // Main 12
	{3, false, [...]flagRule{free, free, free, free, free, free, free, free, free, free}, 1100, 6}, // Main Still Picture
	{2, false, [...]flagRule{free, free, free, free, free, free, free, free, on, free}, 1100, 6},   // Main 10 Still Picture
	{4, false, [...]flagRule{free, on, on, off, on, off, off, off, off, on}, 1833, 6},              // Main 4:2:2 10
	{4, false, [...]flagRule{free, on, off, off, on, off, off, off, off, on}, 2200, 6},             // Main 4:2:2 12
	{4, false, [...]flagRule{free, on, on, on, off, off, off, off, off, on}, 2200, 6},              // Main 4:4:4
	{5, true, [...]flagRule{on, on, on, on, off, off, off, off, off, on}, 2200, 6},                 // High Throughput 4:4:4
	{9, false, [...]flagRule{on, on, on, on, off, off, off, off, off, on}, 2200, 7},                // Screen-Extended Main 4:4:4
	{9, true, [...]flagRule{on, on, on, on, off, off, off, off, off, on}, 2200, 7},                 // Screen-Extended High Throughput 4:4:4
	{4, false, [...]flagRule{free, on, on, off, off, off, off, off, off, on}, 2750, 6},             // Main 4:4:4 10
	{5, true, [...]flagRule{on, on, on, off, off, off, off, off, off, on}, 2750, 6},                // High Throughput 4:4:4 10
	{9, false, [...]flagRule{on, on, on, off, off, off, off, off, off, on}, 2750, 7},               // Screen-Extended Main 4:4:4 10
	{9, true, [...]flagRule{on, on, on, off, off, off, off, off, off, on}, 2750, 7},                // Screen-Extended High Throughput 4:4:4 10
	{4, false, [...]flagRule{free, on, off, off, off, off, off, off, off, on}, 3300, 6},            // Main 4:4:4 12
	{5, true, [...]flagRule{on, off, off, off, off, off, off, off, off, on}, 3850, 6},              // High Throughput 4:4:4 14
	{9, true, [...]flagRule{on, off, off, off, off, off, off, off, off, on}, 3850, 7},              // Screen-Extended High Throughput 4:4:4 14
	{4, false, [...]flagRule{free, on, on, on, on, on, off, on, off, free}, 1100, 6},               // Main Intra
	{4, false, [...]flagRule{free, on, on, off, on, on, off, on, off, free}, 1100, 6},              // Main 10 Intra
	{4, false, [...]flagRule{free, on, off, off, on, on, off, on, off, free}, 1650, 6},             // Main 12 Intra
	{4, false, [...]flagRule{free, on, on, off, on, off, off, on, off, free}, 1833, 6},             // Main 4:2:2 10 Intra
	{4, false, [...]flagRule{free, on, off, off, on, off, off, on, off, free}, 2200, 6},            // Main 4:2:2 12 Intra
	{4, false, [...]flagRule{free, on, on, on, off, off, off, on, off, free}, 2200, 6},             // Main 4:4:4 Intra
	{4, false, [...]flagRule{free, on, on, off, off, off, off, on, off, free}, 2750, 6},            // Main 4:4:4 10 Intra
	{4, false, [...]flagRule{free, on, off, off, off, off, off, on, off, free}, 3300, 6},           // Main 4:4:4 12 Intra
	{4, false, [...]flagRule{free, off, off, off, off, off, off, on, off, free}, 4400, 6},          // Main 4:4:4 16 Intra
	{4, false, [...]flagRule{free, on, on, on, off, off, off, on, on, free}, 2200, 6},              // Main 4:4:4 Still Picture
	{4, false, [...]flagRule{free, off, off, off, off, off, off, on, on, free}, 4400, 6},           // Main 4:4:4 16 Still Picture
	{5, true, [...]flagRule{off, off, off, off, off, off, off, on, off, free}, 4400, 6},            // High Throughput 4:4:4 16 Intra
}

// mainProfile is the index of the profile for an unknown stream.
const mainProfile = 4

// limits returns the properties of the profile of a stream.
func (h *RawProfile) limits() *profileLimits {
	flags := [...]bool{
		h.Max14bitConstraintFlag, h.Max12bitConstraintFlag, h.Max10bitConstraintFlag, h.Max8bitConstraintFlag,
		h.Max422chromaConstraintFlag, h.Max420chromaConstraintFlag, h.MaxMonochromeConstraintFlag, h.IntraConstraintFlag,
		h.OnePictureOnlyConstraintFlag, h.LowerBitRateConstraintFlag,
	}
	i := slices.IndexFunc(profiles[:], func(p profileLimits) bool {
		if h.ProfileIDC != 0 && h.ProfileIDC != p.profile || !h.ProfileCompatibilityFlag[p.profile] {
			return false
		}
		for i, rule := range p.flags {
			if rule != free && (rule == on) != flags[i] {
				return false
			}
		}
		return true
	})
	if i < 0 {
		i = mainProfile
	}
	return &profiles[i]
}

// rateFactor returns the number that increases the limits of the bit rate for a stream.
//
// Parameters:
//   - profile: the profile of the stream.
func (h *RawProfile) rateFactor(profile *profileLimits) int64 {
	low := int64(0)
	if h.LowerBitRateConstraintFlag {
		low = 1
	}
	switch {
	case profile.profile <= 2:
		return 1
	case !profile.isFast:
		return 2 - low
	case profile.flags[7] != off:
		return 24 - 12*low
	}
	return 6
}

// guessLevel returns the lowest level that is sufficient for the stream of a packet. The result is 0 if there is no such
// level.
//
// Parameters:
//   - units: the units of the packet.
func guessLevel(units []cbs.Unit) int {
	profile := new(RawProfile)
	hrd := new(RawHRD)
	width, height, rows, columns, buffered := 0, 0, 0, 0, 0
	for _, u := range units {
		switch h := u.Content.(type) {
		case *RawVPS:
			profile, buffered = &h.ProfileTierLevel.RawProfile, h.Ordering.SubLayers[0].MaxDecPicBufferingMinus1+1
			if h.NumHRDParameters > 0 {
				hrd = &h.HRDParameters[0].RawHRD
			}
		case *RawSPS:
			profile, buffered = &h.ProfileTierLevel.RawProfile, h.Ordering.SubLayers[0].MaxDecPicBufferingMinus1+1
			width, height = h.PicWidthInLumaSamples, h.PicHeightInLumaSamples
			if h.VUI.HRDParametersPresentFlag {
				hrd = &h.VUI.HRDParameters
			}
		case *RawPPS:
			if h.TilesEnabledFlag {
				columns, rows = h.Tiles.NumColumnsMinus1+1, h.Tiles.NumRowsMinus1+1
			}
		}
	}
	var bitRate int64
	switch layer := &hrd.SubLayers[0]; {
	case hrd.NALHRDParametersPresentFlag:
		bitRate = int64(layer.NAL[0].BitRateValueMinus1+1) << uint(hrd.BitRateScale+6)
	case hrd.VCLHRDParametersPresentFlag:
		// The limits are for full units, but this rate is for the pictures only.
		bitRate = int64(layer.VCL[0].BitRateValueMinus1+1) << uint(hrd.BitRateScale+6) * 11 / 10
	}

	limits := profile.limits()
	size, longest := width*height, max(width, height)
	for i := range levels {
		l := &levels[i]
		most := l.bitRate
		if profile.TierFlag {
			most = l.bitRateHighTier
		}
		if most > 0 && size <= l.samples && longest*longest <= 8*l.samples && rows <= l.tileRows && columns <= l.tileColumns &&
			bitRate <= most*limits.bitRateFactor*profile.rateFactor(limits) && buffered <= l.pictures(size, limits.pictures) {
			return l.level
		}
	}
	return 0
}

// pictures returns the number of pictures that a decoder keeps.
//
// Parameters:
//   - size: the number of samples in a picture.
//   - largest: the number for the largest picture of the level.
func (l *levelLimits) pictures(size, largest int) int {
	switch {
	case size <= l.samples/4:
		return min(4*largest, mostPictures)
	case size <= l.samples/2:
		return min(2*largest, mostPictures)
	case size <= 3*l.samples/4:
		return min(4*largest/3, mostPictures)
	}
	return largest
}
