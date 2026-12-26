// ATRAC1 compatible decoder
//
// Copyright (c) 2009 Maxim Poliakovski
// Copyright (c) 2009 Benjamin Larsson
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

// Ported to Go from libavcodec/atrac1.c and libavcodec/atrac1data.h in FFmpeg 9.1.

package atrac

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	unitSize    = 212 // The number of bytes for a channel.
	unitSamples = 512
	shortBlock  = 32 // The number of samples in a short transform.
	highDelay   = 39 // The filter for the low bands delays the signal. The highest band must have the same delay.
)

const atrac1ID = avcodec.ID("atrac1")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(atrac1ID), LongName: "ATRAC1 (Adaptive TRansform Acoustic Coding)", New: newAtrac1,
	})
}

// The three frequency bands of ATRAC1 have these positions in the coefficients and in the samples.
var bandStarts = [4]int{0, 128, 256, 512}

// The tables contain the number of groups of coefficients, and values to calculate the size of the data.
var (
	groupCounts = [8]int{20, 28, 32, 36, 40, 44, 48, 52}
	extraSizes1 = [4]int{0, 112, 176, 208}
	extraSizes2 = [8]int{0, 24, 36, 48, 72, 108, 132, 156}
)

// bandGroups contains the first group of coefficients for each band.
var bandGroups = [4]int{0, 20, 36, 52}

// groupSizes contains the number of coefficients in each group.
var groupSizes = [52]int{
	8, 8, 8, 8, 4, 4, 4, 4, 8, 8, 8, 8, 6, 6, 6, 6, 6, 6, 6, 6,
	6, 6, 6, 6, 7, 7, 7, 7, 9, 9, 9, 9, 10, 10, 10, 10,
	12, 12, 12, 12, 12, 12, 12, 12, 20, 20, 20, 20, 20, 20, 20, 20,
}

// groupStarts contains the position of each group. The first table is for a long transform. The second table is for short
// transforms.
var groupStarts = [2][52]int{
	{
		0, 8, 16, 24, 32, 36, 40, 44, 48, 56, 64, 72, 80, 86, 92, 98, 104, 110, 116, 122,
		128, 134, 140, 146, 152, 159, 166, 173, 180, 189, 198, 207, 216, 226, 236, 246,
		256, 268, 280, 292, 304, 316, 328, 340, 352, 372, 392, 412, 432, 452, 472, 492,
	},
	{
		0, 32, 64, 96, 8, 40, 72, 104, 12, 44, 76, 108, 20, 52, 84, 116, 26, 58, 90, 122,
		128, 160, 192, 224, 134, 166, 198, 230, 141, 173, 205, 237, 150, 182, 214, 246,
		256, 288, 320, 352, 384, 416, 448, 480, 268, 300, 332, 364, 396, 428, 460, 492,
	},
}

// atrac1Channel contains the state of a channel.
type atrac1Channel struct {
	isShort [3]bool                    // The band has short transforms.
	last    [3][shortBlock / 2]float32 // The end of the last transform in each band.
	high    [highDelay + unitSamples/2]float32
	low     mirrorFilter // It joins the low band and the middle band.
	all     mirrorFilter // It joins the result with the high band.
}

// atrac1 implements [avcodec.Decoder] for ATRAC1.
type atrac1 struct {
	audiodec.Base
	blockAlign int
	channels   []atrac1Channel
	short      *tx.Transform[float32]
	long       [3]*tx.Transform[float32] // The transform for each band.
	window     [shortBlock]float32

	coefficients [unitSamples]float32
	inverted     [unitSamples]float32
	bands        [unitSamples]float32
	joined       [unitSamples / 2]float32 // The samples of the two low bands.
	joiner       joiner
}

// newAtrac1 makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newAtrac1(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	channels := stream.Layout.Channels
	if channels < 1 || channels > 8 {
		return nil, audiodec.ErrChannels
	}
	if stream.BlockAlign <= 0 {
		return nil, fmt.Errorf("ATRAC1 with a block size of %d: %w", stream.BlockAlign, avutil.ErrUnsupported)
	}
	d := &atrac1{
		Base:       audiodec.NewBase(stream, avutil.SampleFloatPlanar),
		blockAlign: stream.BlockAlign, channels: make([]atrac1Channel, channels),
	}
	audiodsp.SineWindow(d.window[:])
	var transforms [3]*tx.Transform[float32]
	for i, size := range []int{shortBlock, 128, 256} {
		var err error
		if transforms[i], err = tx.New[float32](tx.MDCT, size, true, -1.0/32768, 0); err != nil {
			return nil, err
		}
	}
	d.short, d.long = transforms[0], [3]*tx.Transform[float32]{transforms[1], transforms[1], transforms[2]}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *atrac1) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *atrac1) packet(data []byte) (int, error) {
	if len(data) < unitSize*len(d.channels) {
		return 0, audiodec.ErrPacket
	}
	planes := audiodec.Planes[float32](d.NewFrame(unitSamples))
	for i := range d.channels {
		c := &d.channels[i]
		r := bitio.NewReader(data[i*unitSize:][:unitSize])
		if !c.readSizes(&r) || !d.readCoefficients(&r, &c.isShort) {
			d.Discard()
			return 0, audiodec.ErrPacket
		}
		d.transform(c)
		d.join(c, planes[i])
	}
	return min(d.blockAlign, len(data)), nil
}

// readSizes reads the size of the transforms in each band. The result is false if a value is not possible.
//
// Parameters:
//   - r: the data.
func (c *atrac1Channel) readSizes(r *bitio.Reader) bool {
	for i, long := range [3]uint32{2, 2, 3} {
		v := r.Bits(2)
		if v != 0 && v != long {
			return false
		}
		c.isShort[i] = v == 0
	}
	r.Skip(2)
	return true
}

// readCoefficients reads the coefficients. The result is false if there are too many.
//
// Parameters:
//   - r: the data.
//   - isShort: refer to [atrac1Channel].
func (d *atrac1) readCoefficients(r *bitio.Reader, isShort *[3]bool) bool {
	const headerBits = 32
	var sizes, scales [len(groupSizes)]int
	count := groupCounts[r.Bits(3)]
	used := headerBits + 10*count + extraSizes1[r.Bits(2)] + 2*extraSizes2[r.Bits(3)]
	for i := range count {
		sizes[i] = int(r.Bits(4))
	}
	for i := range count {
		scales[i] = int(r.Bits(6))
	}
	for band, short := range isShort {
		starts := &groupStarts[0]
		if short {
			starts = &groupStarts[1]
		}
		for i := bandGroups[band]; i < bandGroups[band+1]; i++ {
			dst, size := d.coefficients[starts[i]:][:groupSizes[i]], sizes[i]
			if size == 0 {
				clear(dst)
				continue
			}
			size++
			if used += size * len(dst); used > 8*unitSize {
				return false
			}
			scale, step := scaleFactors[scales[i]], float32(1/float64(int(1)<<(size-1)-1))
			for k := range dst {
				dst[k] = float32(r.Signed(size)) * scale * step
			}
		}
	}
	return true
}

// transform calculates the samples of each band.
//
// Parameters:
//   - c: the channel.
func (d *atrac1) transform(c *atrac1Channel) {
	const half = shortBlock / 2
	for band := range c.isShort {
		start, end := bandStarts[band], bandStarts[band+1]
		size, transform := end-start, d.long[band]
		if c.isShort[band] {
			size, transform = shortBlock, d.short
		}
		last := c.last[band][:]
		for ; start < end; start += size {
			coefficients, samples := d.coefficients[start:][:size], d.inverted[start:][:size]
			if band > 0 { // The filters reverse the frequencies in the higher bands.
				slices.Reverse(coefficients)
			}
			transform.Real(samples, coefficients, 1)
			dst := d.bands[start:][:size]
			audiodsp.Overlap.Best(dst[:shortBlock], last, samples[:half], d.window[:])
			copy(dst[shortBlock:], samples[half:])
			last = samples[size-half:]
		}
		copy(c.last[band][:], last)
	}
}

// join joins the bands.
//
// Parameters:
//   - c: the channel.
//   - dst: the samples.
func (d *atrac1) join(c *atrac1Channel, dst []float32) {
	joined := d.joined[:]
	c.low.join(&d.joiner, joined, d.bands[:bandStarts[1]], d.bands[bandStarts[1]:bandStarts[2]])
	copy(c.high[:], c.high[unitSamples/2:])
	copy(c.high[highDelay:], d.bands[bandStarts[2]:])
	c.all.join(&d.joiner, dst, joined, c.high[:unitSamples/2])
}
