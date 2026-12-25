// Packets of Opus
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/tab.c and libavcodec/opus/parse.c in FFmpeg 9.1.

// Package opus reads Opus streams.
package opus

// SampleRate is the sample rate of the output of each decoder. The times of Opus use it.
const SampleRate = 48000

// PacketDuration returns the number of samples in a packet. The second result is false if the packet is damaged.
//
// Parameters:
//   - packet: the packet.
func PacketDuration(packet []byte) (samples int64, correct bool) {
	if len(packet) == 0 {
		return 0, false
	}
	mode, frames := packet[0]>>3, int64(1)
	switch {
	case mode < 12:
		samples = max(480, 960*int64(mode&3))
	case mode < 16:
		samples = 480 << (mode & 1)
	default:
		samples = 120 << (mode & 3)
	}
	switch packet[0] & 3 {
	case 1, 2:
		frames = 2
	case 3:
		if len(packet) < 2 {
			return 0, false
		}
		frames = int64(packet[1] & 0x3F)
	}
	return samples * frames, true
}
