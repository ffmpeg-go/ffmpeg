// Levels of H.264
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

// Ported to Go from libavcodec/h264_levels.c in FFmpeg 9.1.

package h264

// levelLimits contains the limits of a level.
type levelLimits struct {
	level          int
	blockRate      int   // The number of blocks of 16x16 pixels in a second.
	blocks         int   // The number of blocks in a picture.
	bufferedBlocks int   // The number of blocks in all pictures that the decoder keeps.
	bitRate        int64 // In units that depend on the profile.
}

const (
	level1b   = 9
	level11   = 11
	levelMost = 62
)

// levels contains the limits of all levels, from the lowest one to the highest one.
var levels = [...]levelLimits{
	{10, 1485, 99, 396, 64},
	{level1b, 1485, 99, 396, 128},
	{level11, 3000, 396, 900, 192},
	{12, 6000, 396, 2376, 384},
	{13, 11880, 396, 2376, 768},
	{20, 11880, 396, 2376, 2000},
	{21, 19800, 792, 4752, 4000},
	{22, 20250, 1620, 8100, 4000},
	{30, 40500, 1620, 8100, 10000},
	{31, 108000, 3600, 18000, 14000},
	{32, 216000, 5120, 20480, 20000},
	{40, 245760, 8192, 32768, 20000},
	{41, 245760, 8192, 32768, 50000},
	{42, 522240, 8704, 34816, 50000},
	{50, 589824, 22080, 110400, 135000},
	{51, 983040, 36864, 184320, 240000},
	{52, 2073600, 36864, 184320, 240000},
	{60, 4177920, 139264, 696320, 240000},
	{61, 8355840, 139264, 696320, 480000},
	{levelMost, 16711680, 139264, 696320, 800000},
}

// bitRateUnit returns the unit of the bit rates in [levels] for a profile.
//
// Parameters:
//   - profile: the profile.
func bitRateUnit(profile int) int64 {
	switch profile {
	case profileHigh:
		return 1500
	case profileHigh10:
		return 3600
	case profileHigh422, profileHigh444, profileCAVLC:
		return 4800
	}
	return 1200
}

// guessLevel returns the lowest level for a stream. The result is 0 if no level is sufficient.
//
// Parameters:
//   - profile: the profile.
//   - bitRate: the bit rate, or 0 if it is not known.
//   - frameRate: the frame rate, or 0 if it is not known.
//   - width, height: the size of a picture in blocks.
//   - frames: the number of frames that the decoder keeps.
func guessLevel(profile int, bitRate int64, frameRate int, width, height, frames int) int {
	blocks := width * height
	longest := max(width, height)
	for _, l := range levels {
		if bitRate <= l.bitRate*bitRateUnit(profile) && blocks <= l.blocks && longest*longest <= 8*l.blocks &&
			frames <= min(l.bufferedBlocks/blocks, mostFrames) && frameRate <= l.blockRate/blocks {
			return l.level
		}
	}
	return 0
}
