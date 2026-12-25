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

// Ported to Go from libavcodec/utils.c in FFmpeg 9.1.

package avcodec

import "strings"

// ID identifies a codec. It is the name of the codec in FFmpeg, such as "pcm_s16le".
type ID string

// These identifiers occur in several packages.
const (
	None     ID = "none"
	RawVideo ID = "rawvideo"
	// WrappedFrame is for packets that contain a frame of the program. A file cannot contain it.
	WrappedFrame ID = "wrapped_avframe"

	PCMS16LE ID = "pcm_s16le"
	PCMS24LE ID = "pcm_s24le"
	PCMS32LE ID = "pcm_s32le"
	PCMS64LE ID = "pcm_s64le"
	PCMU8    ID = "pcm_u8"
	PCMF16LE ID = "pcm_f16le"
	PCMF24LE ID = "pcm_f24le"
	PCMF32LE ID = "pcm_f32le"
	PCMF64LE ID = "pcm_f64le"
	PCMAlaw  ID = "pcm_alaw"
	PCMMulaw ID = "pcm_mulaw"
)

// sampleBits gives the size of a sample in the codecs that have a constant size.
// The planar variants have the same size as the packed codecs.
var sampleBits = map[ID]int{
	PCMU8: 8, "pcm_s8": 8, PCMAlaw: 8, PCMMulaw: 8, "pcm_vidc": 8, "pcm_sga": 8,
	PCMS16LE: 16, "pcm_s16be": 16, "pcm_u16le": 16, "pcm_u16be": 16,
	PCMS24LE: 24, "pcm_s24be": 24, "pcm_u24le": 24, "pcm_u24be": 24, "pcm_s24daud": 24,
	PCMS32LE: 32, "pcm_s32be": 32, "pcm_u32le": 32, "pcm_u32be": 32,
	PCMF16LE: 32, PCMF24LE: 32, PCMF32LE: 32, "pcm_f32be": 32,
	PCMF64LE: 64, "pcm_f64be": 64, PCMS64LE: 64, "pcm_s64be": 64,
}

// BitsPerSample returns the size of a sample of one channel in the encoded data. The result is zero if the
// size is not constant or if the port does not have the codec yet.
func (id ID) BitsPerSample() int { return sampleBits[ID(strings.TrimSuffix(string(id), "_planar"))] }

// SamplesIn returns the number of samples of each channel in a packet. The result is zero if it is not known.
//
// Parameters:
//   - size: the number of bytes in the packet.
func (p *Parameters) SamplesIn(size int) int64 {
	if bits := p.ID.BitsPerSample() * p.Layout.Channels; bits > 0 {
		return int64(size) * 8 / int64(bits)
	}
	return 0
}
