// The configuration of Dolby Vision for a stream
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

// Ported to Go from libavcodec/dovi_rpuenc.c in FFmpeg 9.1.

package dovi

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// profileAV1 is the profile of an AV1 stream.
const profileAV1 = 10

// These are the values of the field MetadataPacking in [avcodec.DolbyVision].
const (
	PackingNone     = 0
	PackingLimited  = 1 // An RPU can use the functions of the picture before it.
	PackingReserved = 2
	PackingExtended = 3 // An RPU can use one of 16 groups of functions.
)

// These are the values of the field Compatibility in [avcodec.DolbyVision]. They tell which other displays can show the base layer.
const (
	compatibleNone  = 0
	compatibleHDR10 = 1
	compatibleSDR   = 2
	compatibleHLG   = 4
)

// levels contains the limits of each level. The first level is 1.
var levels = [...]struct {
	pixels int64 // In each second.
	width  int
}{
	{1280 * 720 * 24, 1280},
	{1280 * 720 * 30, 1280},
	{1920 * 1080 * 24, 1920},
	{1920 * 1080 * 30, 2560},
	{1920 * 1080 * 60, 3840},
	{3840 * 2160 * 24, 3840},
	{3840 * 2160 * 30, 3840},
	{3840 * 2160 * 48, 3840},
	{3840 * 2160 * 60, 3840},
	{3840 * 2160 * 120, 3840},
	{3840 * 2160 * 120, 7680},
	{7680 * 4320 * 60, 7680},
	{7680 * 4320 * 120, 7680},
}

// Configure makes the configuration for a stream that has none.
//
// Parameters:
//   - p: the format of the stream.
//   - packing: refer to [PackingNone].
//   - warn: gets the messages.
func Configure(p *avcodec.Parameters, packing int, warn func(text string)) (config avcodec.DolbyVision, err error) {
	config = avcodec.DolbyVision{Major: 1, HasRPU: 1, HasBase: 1, MetadataPacking: uint8(packing)}
	isUnknown := p.Color.Space == avutil.SpaceUnspecified && p.Color.Transfer == avutil.TransferUnspecified
	switch {
	case p.ID == avcodec.AV1:
		config.Profile = profileAV1
	case p.Color.Space == avutil.SpaceIPTC2 || isUnknown:
		config.Profile = 5 // The base layer has colors that only Dolby Vision uses.
	default:
		config.Profile = 8
	}

	isBT2020 := p.Color.Space == avutil.SpaceBT2020NCL && p.Color.Primaries == avutil.PrimariesBT2020
	isKnown := true
	switch {
	case config.Profile == 5:
		config.Compatibility = compatibleNone
	case isBT2020 && p.Color.Transfer == avutil.TransferSMPTE2084:
		config.Compatibility = compatibleHDR10
	case isBT2020 && p.Color.Transfer == avutil.TransferAribStdB67:
		config.Compatibility = compatibleHLG
	case p.Color.Space == avutil.SpaceBT709 && p.Color.Primaries == avutil.PrimariesBT709 && p.Color.Transfer == avutil.TransferBT709:
		config.Compatibility = compatibleSDR
	default:
		isKnown = false
	}
	if !isKnown || p.PixelFormat.String() != "yuv420p10le" {
		return config, errors.New("Dolby Vision enabled, but could not determine profile and compatibility mode. " +
			"Double-check colorspace and format settings for compatibility?")
	}
	if err := checkPacking(config.Profile, packing); err != nil {
		return config, err
	}
	if packing == PackingExtended {
		return config, errors.New("Dolby Vision extended metadata compression is experimental and not supported by devices")
	}
	if packing != PackingNone && config.Profile == 8 {
		warn("Dolby Vision metadata compression for profile 8 is known to be unsupported by many devices, use with caution.")
	}
	config.Level = findLevel(p, warn)
	return config, nil
}

// checkPacking tells if a profile permits a packing of the metadata.
//
// Parameters:
//   - profile: the profile.
//   - packing: refer to [PackingNone].
func checkPacking(profile uint8, packing int) error {
	const first = 8 // The first profile that permits it.
	if packing != PackingNone && profile < first {
		return fmt.Errorf("Invalid compression level %d for Dolby Vision profile %d.", packing, profile)
	}
	return nil
}

// findLevel returns the first level that is sufficient for a stream.
//
// Parameters:
//   - p: the format of the stream.
//   - warn: gets the messages.
func findLevel(p *avcodec.Parameters, warn func(text string)) uint8 {
	rate := p.FrameRate
	if rate.Num <= 0 || rate.Den <= 0 {
		rate = avutil.Rational{Num: 25, Den: 1}
	}
	pixels := avutil.Rescale(int64(p.Width)*int64(p.Height), int64(rate.Num), int64(rate.Den), avutil.RoundDown)
	for i, l := range levels {
		if pixels <= l.pixels && p.Width <= l.width {
			return uint8(i + 1)
		}
	}
	warn(fmt.Sprintf("Coded PPS (%d) and width (%d) exceed Dolby Vision limitations. Ignoring, resulting file may be non-conforming.",
		pixels, p.Width))
	return uint8(len(levels))
}

// SetPacking changes the packing of the metadata in a configuration.
//
// Parameters:
//   - config: the configuration.
//   - packing: refer to [PackingNone].
func SetPacking(config *avcodec.DolbyVision, packing int) error {
	config.MetadataPacking = uint8(packing)
	return checkPacking(config.Profile, packing)
}
