// Generate a synthetic stereo sound.
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from tests/audiogen.c in FFmpeg 9.1.

// Package testmedia makes sounds and images for tests. Thus the repository does not contain media files.
package testmedia

import (
	"encoding/binary"
	"math/rand/v2"
)

// fractionBits is the number of bits after the binary point in an angle. The number 1 is a full turn.
const fractionBits = 16

// cosines contains the values for one quarter of a turn. The number 0x8000 is 1.
var cosines = [...]int{
	0x8000, 0x7ffe, 0x7ff6, 0x7fea, 0x7fd9, 0x7fc2, 0x7fa7, 0x7f87,
	0x7f62, 0x7f38, 0x7f0a, 0x7ed6, 0x7e9d, 0x7e60, 0x7e1e, 0x7dd6,
	0x7d8a, 0x7d3a, 0x7ce4, 0x7c89, 0x7c2a, 0x7bc6, 0x7b5d, 0x7aef,
	0x7a7d, 0x7a06, 0x798a, 0x790a, 0x7885, 0x77fb, 0x776c, 0x76d9,
	0x7642, 0x75a6, 0x7505, 0x7460, 0x73b6, 0x7308, 0x7255, 0x719e,
	0x70e3, 0x7023, 0x6f5f, 0x6e97, 0x6dca, 0x6cf9, 0x6c24, 0x6b4b,
	0x6a6e, 0x698c, 0x68a7, 0x67bd, 0x66d0, 0x65de, 0x64e9, 0x63ef,
	0x62f2, 0x61f1, 0x60ec, 0x5fe4, 0x5ed7, 0x5dc8, 0x5cb4, 0x5b9d,
	0x5a82, 0x5964, 0x5843, 0x571e, 0x55f6, 0x54ca, 0x539b, 0x5269,
	0x5134, 0x4ffb, 0x4ec0, 0x4d81, 0x4c40, 0x4afb, 0x49b4, 0x486a,
	0x471d, 0x45cd, 0x447b, 0x4326, 0x41ce, 0x4074, 0x3f17, 0x3db8,
	0x3c57, 0x3af3, 0x398d, 0x3825, 0x36ba, 0x354e, 0x33df, 0x326e,
	0x30fc, 0x2f87, 0x2e11, 0x2c99, 0x2b1f, 0x29a4, 0x2827, 0x26a8,
	0x2528, 0x23a7, 0x2224, 0x209f, 0x1f1a, 0x1d93, 0x1c0c, 0x1a83,
	0x18f9, 0x176e, 0x15e2, 0x1455, 0x12c8, 0x113a, 0x0fab, 0x0e1c,
	0x0c8c, 0x0afb, 0x096b, 0x07d9, 0x0648, 0x04b6, 0x0324, 0x0192,
	0x0000, 0x0000,
}

// cosine returns the cosine of an angle. It uses only integers, so the result is the same on all machines.
//
// Parameters:
//   - angle: the angle in 1/65536 of a turn.
func cosine(angle int) int {
	const one = 1 << fractionBits
	const shift = fractionBits - 9
	angle &= one - 1
	if angle >= one/2 {
		angle = one - angle
	}
	sign := 1
	if angle > one/4 {
		sign = -1
		angle = one/2 - angle
	}
	p := cosines[angle>>shift:]
	part := angle & (1<<shift - 1)
	return 2 * sign * (p[0] + ((p[1]-p[0])*part+1<<(shift-1))>>shift)
}

// Audio returns 6 seconds of 16-bit little-endian samples. They contain tones, noise and ramps. The result is
// the same as from the audiogen program, which makes the input for the FATE tests.
//
// Parameters:
//   - rate: the number of samples in one second.
//   - channels: the number of channels.
func Audio(rate, channels int) []byte {
	const one = 1 << fractionBits
	out := make([]byte, 0, 12*rate*channels)
	// put adds one sample. A larger number becomes smaller, as in C.
	put := func(v int) { out = binary.LittleEndian.AppendUint16(out, uint16(v)) }
	// putAll adds the same sample to all channels.
	putAll := func(v int) {
		for range channels {
			put(v)
		}
	}
	seed := uint32(1)
	random := func(n uint32) int {
		seed = seed*314159 + 1
		return int(seed % n)
	}

	// A tone of 1000 Hz.
	angle := 0
	for range rate {
		putAll(cosine(angle) * 10000 >> fractionBits)
		angle += 1000 * one / rate
	}
	// A tone from 100 Hz to 10000 Hz.
	angle = 0
	for i := range rate {
		putAll(cosine(angle) * 10000 >> fractionBits)
		frequency := 100 + (10000-100)*i/rate
		angle += frequency * one / rate
	}
	// Quiet noise, and then loud noise.
	for range rate / 2 {
		putAll(random(20000) - 10000)
	}
	for range rate / 2 {
		putAll(random(65535) - 32768)
	}
	// A different tone for each channel.
	first, last, angles := make([]int, channels), make([]int, channels), make([]int, channels)
	for ch := range channels {
		first[ch] = 100 + random(5000)
		last[ch] = 100 + random(5000)
	}
	for i := range rate {
		for ch := range channels {
			put(cosine(angles[ch]) * 10000 >> fractionBits)
			frequency := first[ch] + (last[ch]-first[ch])*i/rate
			angles[ch] += frequency * one / rate
		}
	}
	// A tone of 500 Hz with a volume that changes.
	angle, volumeAngle := 0, 0
	for range 2 * rate {
		for ch := range channels {
			volume := (one + cosine(volumeAngle)) * 5000 >> fractionBits
			if ch%2 != 0 {
				volume = 10000 - volume
			}
			put(cosine(angle) * volume >> fractionBits)
			angle += 500 * one / rate
			volumeAngle += 2 * one / rate
		}
	}
	return out
}

// Chunk returns a RIFF chunk. The result has an even size.
//
// Parameters:
//   - tag: the identifier, which has 4 characters.
//   - data: the contents.
func Chunk(tag string, data []byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte(tag), uint32(len(data)))
	out = append(out, data...)
	if len(data)%2 != 0 {
		out = append(out, 0)
	}
	return out
}

// WAVE returns a WAVE file with 16-bit samples.
//
// Parameters:
//   - rate: the number of samples in one second.
//   - channels: the number of channels.
//   - samples: the contents of the "data" chunk.
//   - chunks: more chunks. They go before the samples.
func WAVE(rate, channels int, samples []byte, chunks ...[]byte) []byte {
	order := binary.LittleEndian
	format := order.AppendUint16(nil, 1)
	format = order.AppendUint16(format, uint16(channels))
	format = order.AppendUint32(format, uint32(rate))
	format = order.AppendUint32(format, uint32(2*channels*rate))
	format = order.AppendUint16(format, uint16(2*channels))
	format = order.AppendUint16(format, 16)

	body := append([]byte("WAVE"), Chunk("fmt ", format)...)
	for _, c := range chunks {
		body = append(body, c...)
	}
	body = append(body, Chunk("data", samples)...)
	return Chunk("RIFF", body)
}

// Noise returns random bytes. They are always the same for the same size.
//
// Parameters:
//   - size: the number of bytes.
func Noise(size int) []byte {
	b := make([]byte, size)
	rand.NewChaCha8([32]byte{}).Read(b)
	return b
}
