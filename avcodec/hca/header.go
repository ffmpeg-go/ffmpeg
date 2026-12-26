// CRI HCA decoder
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

// Ported to Go from libavcodec/hcadec.c in FFmpeg 9.1.

package hca

import (
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	minHeader   = 36         // The minimum size of the header.
	maxTracks   = 16         // The maximum number of channels.
	textMask    = 0x7f7f7f7f // A file with a cipher has a one in the highest bit of each letter of a chunk name.
	noCurve     = 0          // The file has no curve for the noise level.
	normalCurve = 1
)

// The names of the chunks in the header.
const (
	chunkFormat      = 'f'<<24 | 'm'<<16 | 't'<<8
	chunkCompression = 'c'<<24 | 'o'<<16 | 'm'<<8 | 'p'
	chunkDecoder     = 'd'<<24 | 'e'<<16 | 'c'<<8
	chunkBitRate     = 'v'<<24 | 'b'<<16 | 'r'<<8
	chunkCurve       = 'a'<<24 | 't'<<16 | 'h'<<8
	chunkVolume      = 'r'<<24 | 'v'<<16 | 'a'<<8
	chunkComment     = 'c'<<24 | 'o'<<16 | 'm'<<8 | 'm'
	chunkCipher      = 'c'<<24 | 'i'<<16 | 'p'<<8 | 'h'
	chunkLoop        = 'l'<<24 | 'o'<<16 | 'o'<<8 | 'p'
)

// header contains the parameters of a file.
type header struct {
	tracks        int // The number of groups of channels.
	configuration int // The meaning of the channels of a track.
	bands         int // The number of bands in the output.
	baseBands     int // The number of bands that each channel has.
	stereoBands   int // The number of bands that only the first channel of a pair has.
	groupBands    int // The number of bands in a group whose data comes from the lower bands.
	groups        int // The number of these groups.
	curve         int
	cipher        int
	key           uint64
	subkey        uint16
}

// readHeader reads the header of a file.
//
// Parameters:
//   - data: the header.
func readHeader(data []byte) (h header, err error) {
	if len(data) < minHeader {
		return h, audiodec.ErrHeader
	}
	b := bitio.NewBytes(data)
	b.Skip(4)
	if b.Big16() < 0x200 {
		h.curve = normalCurve
	}
	b.Skip(2)
	if b.Big32()&textMask != chunkFormat {
		return h, audiodec.ErrHeader
	}
	b.Skip(12)
	switch b.Big32() & textMask {
	case chunkCompression:
		b.Skip(4)
		h.tracks, h.configuration = int(b.Byte()), int(b.Byte())
		h.bands, h.baseBands, h.stereoBands, h.groupBands = int(b.Byte()), int(b.Byte()), int(b.Byte()), int(b.Byte())
		b.Skip(2)
	case chunkDecoder:
		b.Skip(4)
		h.bands, h.baseBands = int(b.Byte())+1, int(b.Byte())+1
		channels := int(b.Byte())
		h.tracks, h.configuration = channels>>4, channels&0xF
		if b.Byte() == 0 {
			h.baseBands = h.bands
		}
		h.stereoBands = int(uint8(h.bands - h.baseBands))
	default:
		return h, audiodec.ErrHeader
	}
	h.tracks = max(h.tracks, 1)
	h.readChunks(&b)
	if b.Left() >= 10 { // The demuxer writes the key after the header.
		b.Skip(b.Left() - 10)
		h.key, h.subkey = b.Big64(), b.Big16()
	}
	return h, h.check()
}

// readChunks reads the chunks that are not in each file.
//
// Parameters:
//   - b: the header.
func (h *header) readChunks(b *bitio.Bytes) {
	for b.Left() >= 4 {
		switch b.Big32() & textMask {
		case chunkBitRate, chunkVolume:
			b.Skip(4)
		case chunkCurve:
			h.curve = int(b.Big16())
		case chunkComment:
			b.Skip(8 * int(b.Byte()))
		case chunkCipher:
			h.cipher = int(b.Big16())
		case chunkLoop:
			b.Skip(12)
		default:
			return
		}
	}
}

// check calculates the number of groups. It returns an error if the numbers of bands are not correct.
func (h *header) check() error {
	if h.curve > normalCurve || h.bands > bandCount || h.bands < h.baseBands {
		return audiodec.ErrHeader
	}
	if h.groupBands > 0 {
		rest := h.bands - h.baseBands - h.stereoBands
		if rest < 0 {
			return audiodec.ErrHeader
		}
		h.groups = (rest + h.groupBands - 1) / h.groupBands
	}
	if h.baseBands+h.stereoBands+h.groups > bandCount {
		return audiodec.ErrHeader
	}
	return nil
}

// role tells how a channel uses intensity stereo.
type role uint8

const (
	independent role = iota
	leader           // The channel has the data for two channels.
	follower         // The channel before this one has the data of the high bands.
)

// pairs contains the first channels of the pairs, for each number of channels of a track.
var pairs = [9][]int{2: {0}, 3: {0}, 4: {0, 2}, 5: {0, 3}, 6: {0, 4}, 7: {0, 4}, 8: {0, 4, 6}}

// roles returns the role of each channel.
//
// Parameters:
//   - channels: the number of channels.
func (h *header) roles(channels int) (out [maxTracks]role) {
	size := channels / h.tracks
	if h.stereoBands == 0 || size >= len(pairs) {
		return out
	}
	list := pairs[size]
	if size == 4 && h.configuration != 0 || size == 5 && h.configuration > 2 {
		list = list[:1]
	}
	for track := range h.tracks {
		for _, first := range list {
			out[track*size+first], out[track*size+first+1] = leader, follower
		}
	}
	return out
}

// hearingLevels returns the noise level that a person cannot hear for each band.
//
// Parameters:
//   - sampleRate: the sample rate.
func (h *header) hearingLevels(sampleRate int) (levels [bandCount]int) {
	if h.curve == noCurve {
		return levels
	}
	for i := range levels {
		levels[i] = 0xFF
		if position := (i + 1) * sampleRate >> 13; position < len(hearingCurve)-2 {
			levels[i] = int(hearingCurve[position])
		}
	}
	return levels
}
