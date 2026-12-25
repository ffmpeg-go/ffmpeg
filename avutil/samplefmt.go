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

// Ported to Go from libavutil/samplefmt.c in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"slices"
)

// SampleFormat is the type of an audio sample and the arrangement of the channels.
//
// In a packed format, one plane contains the samples of all channels in turn. In a planar format, each
// channel has its own plane.
type SampleFormat int

const (
	SampleNone SampleFormat = iota
	SampleU8                // 8-bit unsigned integers. The value for silence is 128.
	SampleS16
	SampleS32
	SampleFloat
	SampleDouble
	SampleS64

	planar // The first value of the planar formats.
	SampleU8Planar
	SampleS16Planar
	SampleS32Planar
	SampleFloatPlanar
	SampleDoublePlanar
	SampleS64Planar
)

// sampleFormats describes each format.
var sampleFormats = [...]struct {
	name string
	size int
}{
	SampleU8: {"u8", 1}, SampleS16: {"s16", 2}, SampleS32: {"s32", 4},
	SampleFloat: {"flt", 4}, SampleDouble: {"dbl", 8}, SampleS64: {"s64", 8},
	SampleU8Planar: {"u8p", 1}, SampleS16Planar: {"s16p", 2}, SampleS32Planar: {"s32p", 4},
	SampleFloatPlanar: {"fltp", 4}, SampleDoublePlanar: {"dblp", 8}, SampleS64Planar: {"s64p", 8},
}

// ParseSampleFormat returns the format with an FFmpeg name, such as "s16" or "fltp".
func ParseSampleFormat(name string) (SampleFormat, error) {
	for f, info := range sampleFormats {
		if info.name == name && name != "" {
			return SampleFormat(f), nil
		}
	}
	return SampleNone, fmt.Errorf("unknown sample format %q", name)
}

// String returns the FFmpeg name of the format.
func (f SampleFormat) String() string {
	if f <= SampleNone || int(f) >= len(sampleFormats) || f == planar {
		return "none"
	}
	return sampleFormats[f].name
}

// Size returns the number of bytes in one sample of one channel.
func (f SampleFormat) Size() int { return sampleFormats[f].size }

// Planar tells if each channel has its own plane.
func (f SampleFormat) Planar() bool { return f > planar }

// Packed returns the packed format with the same sample type.
func (f SampleFormat) Packed() SampleFormat {
	if f.Planar() {
		return f - planar
	}
	return f
}

// Planes returns the number of planes and the number of samples of each channel step in a plane.
//
// Parameters:
//   - channels: the number of channels.
func (f SampleFormat) Planes(channels int) (planes, step int) {
	if f.Planar() {
		return channels, 1
	}
	return 1, channels
}

// AllocateAudio gives a frame new memory for its samples. Set the format, the layout and the number of
// samples first. The old memory of the frame is released.
func (f *Frame) AllocateAudio() {
	planes, step := f.SampleFormat.Planes(f.Layout.Channels)
	size := f.Samples * step * f.SampleFormat.Size()
	stride := (size + 63) &^ 63 // Start each plane at a multiple of 64 bytes.
	f.setBuffer(NewBuffer(stride * planes))
	f.Data = slices.Grow(f.Data[:0], planes)
	for p := range planes {
		f.Data = append(f.Data, f.buffer.Data[p*stride:][:size:size])
	}
}

// SampleFormats returns all sample formats in the order of FFmpeg. The order has an effect on the selection of a
// format.
func SampleFormats() []SampleFormat {
	return []SampleFormat{
		SampleU8, SampleS16, SampleS32, SampleFloat, SampleDouble,
		SampleU8Planar, SampleS16Planar, SampleS32Planar, SampleFloatPlanar, SampleDoublePlanar,
		SampleS64, SampleS64Planar,
	}
}

// Silence fills memory with samples that have no sound.
//
// Parameters:
//   - samples: the memory.
func (f SampleFormat) Silence(samples []byte) {
	if f.Packed() != SampleU8 {
		clear(samples)
		return
	}
	for i := range samples {
		samples[i] = 0x80
	}
}
