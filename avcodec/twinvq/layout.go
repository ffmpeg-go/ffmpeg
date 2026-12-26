// TwinVQ decoder
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavcodec/twinvq.c and libavcodec/twinvqdec.c in FFmpeg 9.1.

package twinvq

import "github.com/avsuite-go/ffmpeg/internal/audiodec"

// newLayout divides coefficients into vectors.
//
// Parameters:
//   - k: the kind of the frame.
//   - bits: the number of bits for all vectors.
//   - blocks: the number of transforms of all channels.
//   - size: the number of coefficients in a transform.
func newLayout(k kind, bits, blocks, size int) (l layout) {
	n := (bits + pairBits - 1) / pairBits
	// divide returns the rounded results of a division by n, and how many of the n parts have the larger size.
	divide := func(v int) (up, down, count int) {
		up, down = (v+n-1)/n, v/n
		return up, down, n - (up*n - v)
	}
	l.count = n
	up, down, count := divide(bits)
	l.bits = [2][2]int{{(up + 1) / 2, up / 2}, {(down + 1) / 2, down / 2}}
	l.changeBits = count
	up, down, count = divide(blocks * size)
	l.sizes, l.changeSize = [2]int{up, down}, int(uint8(count)) // FFmpeg keeps only 8 bits of this number.

	// The coefficients of a vector have large distances. Thus an error in a vector is not in one place of the spectrum.
	l.positions = make([]int16, 0, blocks*size)
	for i := range n {
		length := l.sizes[0]
		if i >= l.changeSize {
			length = l.sizes[1]
		}
		for row := range length {
			shift := 0
			switch {
			case blocks == 1 || row == l.sizes[1]:
			case k == long && n%blocks == 0:
				shift = row
			case k != long && n&1 == 0:
				shift = row * row
			}
			p := row*n + (i+shift)%n
			l.positions = append(l.positions, int16(size*(p%blocks)+p/blocks))
		}
	}
	return l
}

// newLayouts calculates how the coefficients of all kinds of frames are divided into vectors.
//
// Parameters:
//   - extraBits: refer to [variant].
func (d *decoder) newLayouts(extraBits int) {
	m, channels := d.mode, d.Channels()
	total := int(d.Stream.BitRate) * m.size / d.Stream.SampleRate
	common := channels*(m.pairBits[0]+m.pairBits[1]+m.pairParts*m.pairBits[2]+volumeBits) + windowBits
	for i := range m.frames {
		f := &m.frames[i]
		used := common + f.parts*channels*(f.envelopeParts*f.envelopeBits+1)
		if kind(i) == long {
			used += channels * (m.gainBits + m.shapeBits + m.periodBits)
		} else {
			used += f.parts * channels * partGainBits
		}
		if kind(i) != short {
			used += extraBits
		}
		d.layouts[i] = newLayout(kind(i), total-used, channels*f.parts, m.size/f.parts)
	}
	d.layouts[peaks] = newLayout(peaks, channels*m.shapeBits, channels, m.shapeSize)
}

// readCodes reads the indexes of the vectors.
//
// Parameters:
//   - r: the bits.
//   - dst: the function writes the indexes here.
func (l *layout) readCodes(r source, dst []uint8) {
	for i := range l.count {
		bits := &l.bits[0]
		if i >= l.changeBits {
			bits = &l.bits[1]
		}
		dst[2*i], dst[2*i+1] = uint8(r.Bits(bits[0])), uint8(r.Bits(bits[1]))
	}
}

// readFrame reads the parameters of a frame.
//
// Parameters:
//   - r: the bits.
//   - f: the function writes the parameters here.
func (d *decoder) readFrame(r source, f *frame) error {
	f.window = int(r.Bits(windowBits))
	if f.window >= windows {
		return audiodec.ErrPacket
	}
	f.kind = windowFrames[f.window]
	if f.kind != short {
		r.Skip(d.codec.extraBits(d.mode))
	}
	m, channels := d.mode, d.Channels()
	mode := &m.frames[f.kind]
	d.layouts[f.kind].readCodes(r, f.vectors[:])
	for c := range channels {
		for i := range mode.parts {
			for j := range mode.envelopeParts {
				f.envelopes[c][i][j] = uint8(r.Bits(mode.envelopeBits))
			}
		}
	}
	for c := range channels {
		for i := range mode.parts {
			f.hasLast[c][i] = r.Flag()
		}
	}
	for c := range channels {
		f.volumes[c] = uint8(r.Bits(volumeBits))
		if f.kind != long {
			for i := range mode.parts {
				f.gains[c][i] = uint8(r.Bits(partGainBits))
			}
		}
	}
	for c := range channels {
		f.pairWeights[c], f.pairs[c] = int(r.Bits(m.pairBits[0])), int(r.Bits(m.pairBits[1]))
		for i := range m.pairParts {
			f.pairChanges[c][i] = int(r.Bits(m.pairBits[2]))
		}
	}
	if f.kind == long {
		d.layouts[peaks].readCodes(r, f.peakVectors[:])
		for c := range channels {
			f.periods[c], f.peakVolumes[c] = int(r.Bits(m.periodBits)), int(r.Bits(m.gainBits))
		}
	}
	return nil
}
