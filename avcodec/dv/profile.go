// The variants of the DV format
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

// Ported to Go from libavcodec/dv_profile.c in FFmpeg 9.1.

package dv

import "github.com/avsuite-go/ffmpeg/avutil"

// ProfileSize is the number of bytes at the start of a frame that are necessary to find its profile.
const ProfileSize = 6 * blockSize

// Profile describes one variant of the DV format.
type Profile struct {
	Second        bool            // The value of the flag for 50 fields per second in the header.
	Type          byte            // The type of the video signal in the video source pack.
	FrameSize     int             // The number of bytes of a frame.
	Segments      int             // The number of segments in one channel of the frame.
	Channels      int             // The number of channels of the frame.
	TimeBase      avutil.Rational // The duration of a frame in seconds.
	Divisor       int             // The nominal number of frames per second.
	Width, Height int
	Aspects       [2]avutil.Rational // The shape of a pixel for pictures of 4:3 and of 16:9.
	Format        avutil.PixelFormat
	Blocks        int     // The number of blocks in a macroblock.
	BlockBits     *[8]int // The number of bits that each block of a macroblock has.

	AudioStride   int        // The distance between two samples of a block in the audio of the frame.
	AudioSamples  [3]int     // The smallest number of samples in a frame, for 48 kHz, 44.1 kHz and 32 kHz.
	AudioSequence [5]int     // The number of samples in each of 5 frames.
	AudioShuffle  [][9]uint8 // The position of the first sample of each audio block.
}

// shuffle525 is the order of the audio blocks for 525 lines. The second half is for the second channel.
var shuffle525 = [][9]uint8{
	{0, 30, 60, 20, 50, 80, 10, 40, 70},
	{6, 36, 66, 26, 56, 86, 16, 46, 76},
	{12, 42, 72, 2, 32, 62, 22, 52, 82},
	{18, 48, 78, 8, 38, 68, 28, 58, 88},
	{24, 54, 84, 14, 44, 74, 4, 34, 64},
	{1, 31, 61, 21, 51, 81, 11, 41, 71},
	{7, 37, 67, 27, 57, 87, 17, 47, 77},
	{13, 43, 73, 3, 33, 63, 23, 53, 83},
	{19, 49, 79, 9, 39, 69, 29, 59, 89},
	{25, 55, 85, 15, 45, 75, 5, 35, 65},
}

// shuffle625 is the order of the audio blocks for 625 lines. The second half is for the second channel.
var shuffle625 = [][9]uint8{
	{0, 36, 72, 26, 62, 98, 16, 52, 88},
	{6, 42, 78, 32, 68, 104, 22, 58, 94},
	{12, 48, 84, 2, 38, 74, 28, 64, 100},
	{18, 54, 90, 8, 44, 80, 34, 70, 106},
	{24, 60, 96, 14, 50, 86, 4, 40, 76},
	{30, 66, 102, 20, 56, 92, 10, 46, 82},
	{1, 37, 73, 27, 63, 99, 17, 53, 89},
	{7, 43, 79, 33, 69, 105, 23, 59, 95},
	{13, 49, 85, 3, 39, 75, 29, 65, 101},
	{19, 55, 91, 9, 45, 81, 35, 71, 107},
	{25, 61, 97, 15, 51, 87, 5, 41, 77},
	{31, 67, 103, 21, 57, 93, 11, 47, 83},
}

// These are the sizes of the blocks in a macroblock.
var (
	bits25  = [8]int{112, 112, 112, 112, 80, 80, 0, 0} // For 25 and 50 Mbit/s.
	bits100 = [8]int{80, 80, 80, 80, 80, 80, 64, 64}
)

// The variants of the audio.
var (
	samples525  = [3]int{1580, 1452, 1053}
	samples625  = [3]int{1896, 1742, 1264}
	sequence525 = [5]int{1600, 1602, 1602, 1602, 1602}
	sequence625 = [5]int{1920, 1920, 1920, 1920, 1920}
)

// profiles lists the profiles. Different entries can have the same type. Then the first one has priority.
var profiles = []Profile{
	{ // IEC 61834 and SMPTE 314M: 525 lines, 25 Mbit/s.
		Second: false, Type: 0x0, FrameSize: 120000, Segments: 10, Channels: 1,
		TimeBase: avutil.Rational{Num: 1001, Den: 30000}, Divisor: 30, Width: 720, Height: 480,
		Aspects: [2]avutil.Rational{{Num: 8, Den: 9}, {Num: 32, Den: 27}}, Format: avutil.PixelFormatYUV411P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 90, AudioSamples: samples525, AudioSequence: sequence525, AudioShuffle: shuffle525,
	},
	{ // IEC 61834: 625 lines, 25 Mbit/s.
		Second: true, Type: 0x0, FrameSize: 144000, Segments: 12, Channels: 1,
		TimeBase: avutil.Rational{Num: 1, Den: 25}, Divisor: 25, Width: 720, Height: 576,
		Aspects: [2]avutil.Rational{{Num: 16, Den: 15}, {Num: 64, Den: 45}}, Format: avutil.PixelFormatYUV420P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 108, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
	{ // SMPTE 314M: 625 lines, 25 Mbit/s.
		Second: true, Type: 0x0, FrameSize: 144000, Segments: 12, Channels: 1,
		TimeBase: avutil.Rational{Num: 1, Den: 25}, Divisor: 25, Width: 720, Height: 576,
		Aspects: [2]avutil.Rational{{Num: 16, Den: 15}, {Num: 64, Den: 45}}, Format: avutil.PixelFormatYUV411P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 108, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
	{ // SMPTE 314M: 525 lines, 50 Mbit/s (DVCPRO50).
		Second: false, Type: 0x4, FrameSize: 240000, Segments: 10, Channels: 2,
		TimeBase: avutil.Rational{Num: 1001, Den: 30000}, Divisor: 30, Width: 720, Height: 480,
		Aspects: [2]avutil.Rational{{Num: 8, Den: 9}, {Num: 32, Den: 27}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 90, AudioSamples: samples525, AudioSequence: sequence525, AudioShuffle: shuffle525,
	},
	{ // SMPTE 314M: 625 lines, 50 Mbit/s (DVCPRO50).
		Second: true, Type: 0x4, FrameSize: 288000, Segments: 12, Channels: 2,
		TimeBase: avutil.Rational{Num: 1, Den: 25}, Divisor: 25, Width: 720, Height: 576,
		Aspects: [2]avutil.Rational{{Num: 16, Den: 15}, {Num: 64, Den: 45}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 108, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
	{ // SMPTE 370M: 1080i60, 100 Mbit/s (DVCPRO HD).
		Second: false, Type: 0x14, FrameSize: 480000, Segments: 10, Channels: 4,
		TimeBase: avutil.Rational{Num: 1001, Den: 30000}, Divisor: 30, Width: 1280, Height: 1080,
		Aspects: [2]avutil.Rational{{Num: 1, Den: 1}, {Num: 3, Den: 2}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 8, BlockBits: &bits100,
		AudioStride: 90, AudioSamples: samples525, AudioSequence: sequence525, AudioShuffle: shuffle525,
	},
	{ // SMPTE 370M: 1080i50, 100 Mbit/s (DVCPRO HD).
		Second: true, Type: 0x14, FrameSize: 576000, Segments: 12, Channels: 4,
		TimeBase: avutil.Rational{Num: 1, Den: 25}, Divisor: 25, Width: 1440, Height: 1080,
		Aspects: [2]avutil.Rational{{Num: 1, Den: 1}, {Num: 4, Den: 3}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 8, BlockBits: &bits100,
		AudioStride: 108, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
	{ // SMPTE 370M: 720p60, 100 Mbit/s (DVCPRO HD).
		Second: false, Type: 0x18, FrameSize: 240000, Segments: 10, Channels: 2,
		TimeBase: avutil.Rational{Num: 1001, Den: 60000}, Divisor: 60, Width: 960, Height: 720,
		Aspects: [2]avutil.Rational{{Num: 1, Den: 1}, {Num: 4, Den: 3}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 8, BlockBits: &bits100,
		AudioStride: 90, AudioSamples: samples525, AudioSequence: sequence525, AudioShuffle: shuffle525,
	},
	{ // SMPTE 370M: 720p50, 100 Mbit/s (DVCPRO HD).
		Second: true, Type: 0x18, FrameSize: 288000, Segments: 12, Channels: 2,
		TimeBase: avutil.Rational{Num: 1, Den: 50}, Divisor: 50, Width: 960, Height: 720,
		Aspects: [2]avutil.Rational{{Num: 1, Den: 1}, {Num: 4, Den: 3}}, Format: avutil.PixelFormatYUV422P,
		Blocks: 8, BlockBits: &bits100,
		AudioStride: 90, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
	{ // IEC 61883-5: 625 lines, 25 Mbit/s.
		Second: true, Type: 0x1, FrameSize: 144000, Segments: 12, Channels: 1,
		TimeBase: avutil.Rational{Num: 1, Den: 25}, Divisor: 25, Width: 720, Height: 576,
		Aspects: [2]avutil.Rational{{Num: 16, Den: 15}, {Num: 64, Den: 45}}, Format: avutil.PixelFormatYUV420P,
		Blocks: 6, BlockBits: &bits25,
		AudioStride: 108, AudioSamples: samples625, AudioSequence: sequence625, AudioShuffle: shuffle625,
	},
}

// These are the positions in a frame that show its profile.
const (
	flagsPosition = 3
	typePosition  = 5*blockSize + 48 + 3
)

// FrameProfile finds the profile of a frame. The result is nil if the data is not a DV frame.
//
// Parameters:
//   - previous: the profile of the frame before this one, or nil. The function uses it if the frame is damaged.
//   - frame: the data.
func FrameProfile(previous *Profile, frame []byte) *Profile {
	if len(frame) < ProfileSize {
		return nil
	}
	const usual525, usual625, chroma411 = 0, 1, 2 // Positions in the table.
	second, kind := frame[flagsPosition]&0x80 != 0, frame[typePosition]&0x1F
	if second && kind == 0 && frame[4]&7 != 0 {
		return &profiles[chroma411]
	}
	// Some files with 625 lines do not have the flag for 50 fields. A different flag and the size show the correct profile.
	if !second && frame[typePosition]&0x20 != 0 && kind == 0 && len(frame) == profiles[usual625].FrameSize {
		return &profiles[usual625]
	}
	for i := range profiles {
		if p := &profiles[i]; p.Second == second && p.Type == kind {
			return p
		}
	}
	if previous != nil && len(frame) == previous.FrameSize {
		return previous
	}
	// QuickTime 3 made such files.
	if frame[flagsPosition]&0x7F == 0x3F && frame[typePosition] == 0xFF {
		if second {
			return &profiles[usual625]
		}
		return &profiles[usual525]
	}
	return nil
}

// FindProfile finds the profile for a video format. The result is nil if there is no such profile.
//
// Parameters:
//   - width, height: the size of the pictures.
//   - format: the pixel format.
//   - rate: the frame rate. It selects one of several profiles. It can be zero.
func FindProfile(width, height int, format avutil.PixelFormat, rate avutil.Rational) *Profile {
	var first *Profile
	for i := range profiles {
		p := &profiles[i]
		if p.Width != width || p.Height != height || p.Format != format {
			continue
		}
		if rate.Num == 0 || rate.Den == 0 || p.TimeBase.Mul(rate.Inverse()).Num == 1 {
			return p
		}
		if first == nil {
			first = p
		}
	}
	return first
}
