// Siren audio decoder
//
// Copyright (c) 2012 Youness Alaoui <kakaroto@kakaroto.homelinux.net>
// Copyright (c) 2018 Paul B Mahol
// Copyright (c) 2019 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/siren.c in FFmpeg 9.1.

// Package siren contains the decoders for Siren and for MSN Siren, which are codecs for conferences and for messengers.
//
// A frame has 320 samples. The codec is a transform codec: an envelope tells the power of 14 regions, and the power selects one of
// eight categories for the resolution of the coefficients in each region.
package siren

import (
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/tx"
	"github.com/ffmpeg-go/ffmpeg/internal/audiodec"
	"github.com/ffmpeg-go/ffmpeg/internal/audiodsp"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

const (
	frameSize  = 320
	regionSize = 20
	regions    = 14
	balances   = 16 // The number of different sizes that a frame can have.
	noiseOnly  = 7  // The category of a region without coefficients.
	leastPower = -24
	mostPower  = 39
)

const microsoftID = avcodec.ID("msnsiren")

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "siren", LongName: "Siren", New: newDecoder},
		audiodec.Codec{Name: string(microsoftID), LongName: "MSN Siren", New: newDecoder},
	)
}

// category describes how a region contains its coefficients.
type category struct {
	tree      []uint16 // The tree gives a vector with some coefficients.
	levelBits int      // The number of bits for each coefficient in a vector.
	size      int      // The number of coefficients in a vector.
}

var categories = [noiseOnly]category{
	{tree0[:], 4, 2}, {tree1[:], 4, 2}, {tree2[:], 3, 2}, {tree3[:], 3, 4}, {tree4[:], 2, 4}, {tree5[:], 2, 5}, {tree6[:], 1, 5},
}

// powers contains the size of a coefficient for each power, from leastPower to mostPower.
var powers = makePowers()

// makePowers calculates the table.
func makePowers() (table [mostPower - leastPower + 1]float32) {
	for i := range table {
		power := libm.Pow32(10, float32(float64(i+leastPower)*0.3010299957))
		table[i] = float32(math.Sqrt(float64(power)))
	}
	return table
}

// window is the first half of a sine window.
var window = makeWindow()

// makeWindow calculates the window.
func makeWindow() (window [frameSize]float32) {
	for i := range window {
		window[i] = libm.Sin32(float32(float64(float64(float32(i)+0.5)*(math.Pi/2)) / frameSize))
	}
	return window
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	isMicrosoft    bool
	powerOffset    int     // The difference between the code for the first power and the power.
	scale          float32 // The factor for the coefficients.
	rateBits       int     // The number of bits before the frame.
	checksumBits   int     // The number of bits after the frame.
	random         [4]uint32
	coefficients   [frameSize]float32
	correct        [regions * regionSize]float32 // The last coefficients without an error, or zeros after an error.
	transform      *tx.Transform[float32]
	last, inverted [frameSize]float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		Base: audiodec.NewBase(stream, avutil.SampleFloat), powerOffset: 7, scale: 22, random: [4]uint32{1, 1, 1, 1},
	}
	d.Stream.Layout = avutil.Mono
	if stream.ID == microsoftID {
		d.isMicrosoft, d.powerOffset, d.scale, d.rateBits, d.checksumBits = true, -2, 1, 2, 4
	}
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, frameSize, true, float64(float32(1)/float32(22*32768)), 0)
	return d, err
}

// Flush removes the samples from before a jump.
func (d *decoder) Flush() {
	clear(d.correct[:])
	clear(d.last[:])
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frameReader reads the bits of a frame.
type frameReader struct {
	bitio.Reader
	end int // The number of bits before the checksum.
}

// rest returns the number of bits before the checksum.
func (r *frameReader) rest() int { return r.end - r.Position() }

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (int, error) {
	size := 8 * len(data)
	if d.isMicrosoft {
		if size = d.Stream.SampleRate / 50; len(data) < size/8 {
			return 0, audiodec.ErrPacket
		}
	}
	r := &frameReader{bitio.NewReader(data), size - d.checksumBits}
	r.Skip(d.rateBits)
	var power [regions]int
	if !d.readPowers(r, &power) {
		return 0, audiodec.ErrPacket
	}
	control := int(r.Bits(4))
	list, balance, ok := categorize(&power, r.rest())
	if !ok {
		return 0, audiodec.ErrPacket
	}
	for _, region := range balance[:control] {
		list[region]++
	}
	if !d.readCoefficients(r, &power, &list) && !d.isMicrosoft {
		return 0, audiodec.ErrPacket
	}

	// All bits that the frame does not use must be ones.
	isCorrect := r.rest() >= 0 || control == balances-1
	for r.rest() > 0 {
		isCorrect = r.Flag() && isCorrect
	}
	for _, v := range power {
		isCorrect = isCorrect && v <= 33
	}
	if isCorrect {
		copy(d.correct[:], d.coefficients[:])
	} else {
		copy(d.coefficients[:], d.correct[:])
		clear(d.correct[:])
	}

	for i := 0; i < frameSize; i += 2 {
		d.coefficients[i] = -d.coefficients[i]
	}
	d.transform.Real(d.inverted[:], d.coefficients[:], 1)
	dst := audiodec.Planes[float32](d.NewFrame(frameSize))[0]
	audiodsp.Overlap.Best(dst, d.last[frameSize/2:], d.inverted[:frameSize/2], window[:])
	d.last = d.inverted
	if d.isMicrosoft {
		return size / 8, nil
	}
	return len(data), nil
}

// readPowers reads the power of each region. The result is false if there is not sufficient data.
//
// Parameters:
//   - r: the frame.
//   - power: the powers.
func (d *decoder) readPowers(r *frameReader, power *[regions]int) bool {
	power[0] = min(max(int(r.Bits(5))-d.powerOffset, leastPower), mostPower)
	for i := 1; i < regions; i++ {
		index := 0
		for {
			if r.rest() < 4+regions-i {
				return false
			}
			if index = int(powerTrees[i-1][index][r.Bit()]); index <= 0 {
				break
			}
		}
		power[i] = min(max(power[i-1]-index-12, leastPower), mostPower)
	}
	return true
}

// categorize selects the category of each region. It also returns a list with regions. The frame tells for how many regions from the
// start of the list the category increases by 1. The result is false if the number of bits is not possible.
//
// Parameters:
//   - power: the power of each region.
//   - size: the number of bits for the coefficients.
func categorize(power *[regions]int, size int) (list [regions]int, balance [balances - 1]int, ok bool) {
	offset, bits := -32, 0
	choose := func(offset int) {
		bits = 0
		for i, v := range power {
			list[i] = min(max((offset-v)>>1, 0), noiseOnly)
			bits += expectedBits[list[i]]
		}
	}
	for delta := 32; delta > 0; delta /= 2 {
		if choose(offset + delta); bits >= size-32 {
			offset += delta
		}
	}
	choose(offset)

	// Find the frames with the smallest and with the largest number of bits.
	small, large := list, list
	smallBits, largeBits := bits, bits
	var changes [2 * balances]int
	first, last := balances, balances
	for range balances - 1 {
		best := -1
		if smallBits+largeBits > 2*size {
			most := -99
			for i := regions - 1; i >= 0; i-- {
				if v := offset - power[i] - 2*small[i]; small[i] < noiseOnly && v > most {
					best, most = i, v
				}
			}
			if best < 0 {
				return list, balance, false
			}
			changes[last] = best
			last++
			smallBits += expectedBits[small[best]+1] - expectedBits[small[best]]
			small[best]++
		} else {
			least := 99
			for i, v := range large {
				if v := offset - power[i] - 2*v; large[i] > 0 && v < least {
					best, least = i, v
				}
			}
			if best < 0 {
				return list, balance, false
			}
			first--
			changes[first] = best
			largeBits += expectedBits[large[best]-1] - expectedBits[large[best]]
			large[best]--
		}
	}
	copy(balance[:], changes[first:])
	return large, balance, true
}

// nextRandom returns the next random number. Only its lowest bits are used.
func (d *decoder) nextRandom() uint32 {
	v := d.random[0] + d.random[3]
	if v&0x8000 != 0 {
		v++
	}
	copy(d.random[:], d.random[1:])
	d.random[3] = v
	return v
}

// readCoefficients reads the coefficients of all regions. The result is false if there is an error. The regions after an error
// contain noise.
//
// Parameters:
//   - r: the frame.
//   - power: the power of each region.
//   - list: the category of each region.
func (d *decoder) readCoefficients(r *frameReader, power, list *[regions]int) bool {
	ok := true
	for i, number := range list {
		region := d.coefficients[i*regionSize:][:regionSize]
		size := powers[power[i]-leastPower]
		if !ok || number > noiseOnly {
			number = noiseOnly
		}
		if number < noiseOnly && !categories[number].read(region, r, &levels[number], size, d.scale) {
			ok = false
			number = noiseOnly
		}
		noise, isPossible := d.noise(region, number, size)
		if !isPossible {
			return false
		}
		if noise != 0 {
			d.addNoise(region, noise, number == noiseOnly)
		}
	}
	return ok
}

// read reads the coefficients of a region. The result is false if there is not sufficient data.
//
// Parameters:
//   - region: the coefficients.
//   - r: the frame.
//   - levels: the size of a coefficient for each code.
//   - size: the factor for the region.
//   - scale: the factor for all coefficients.
func (c *category) read(region []float32, r *frameReader, levels *[14]float32, size, scale float32) bool {
	for ; len(region) > 0; region = region[c.size:] {
		index := 0
		for {
			if r.rest() <= 0 {
				return false
			}
			index += int(r.Bit())
			if index >= len(c.tree) {
				return false
			}
			if index = int(c.tree[index]); index&1 != 0 {
				break
			}
		}
		index >>= 1
		for i := range region[:c.size] {
			v := levels[index&(1<<c.levelBits-1)]
			index >>= c.levelBits
			if v != 0 {
				if r.rest() <= 0 {
					return false
				}
				if r.Flag() {
					v *= size
				} else {
					v *= -size
				}
			}
			region[i] = v * scale
		}
	}
	return true
}

// noise returns the size of the noise for a region. The result is not ok if there are too many coefficients.
//
// Parameters:
//   - region: the coefficients.
//   - number: the category.
//   - size: the factor for the region.
func (d *decoder) noise(region []float32, number int, size float32) (noise float32, ok bool) {
	if number == noiseOnly {
		return size * 0.70711, true
	}
	if number < noiseOnly-2 {
		return 0, true
	}
	count := 0
	for _, v := range region {
		if v == 0 {
			continue
		}
		count++
		if d.isMicrosoft && number == noiseOnly-2 && math.Abs(float64(v)) > 2*float64(size) {
			count += 3
		}
	}
	if number == noiseOnly-1 {
		return size * noise6[count], true
	}
	if count >= len(noise5) {
		return 0, false
	}
	return size * noise5[count], true
}

// addNoise replaces the coefficients that are zero with noise.
//
// Parameters:
//   - region: the coefficients.
//   - noise: the size of the noise.
//   - all: true to replace all coefficients.
func (d *decoder) addNoise(region []float32, noise float32, all bool) {
	signs := [2]uint32{d.nextRandom(), d.nextRandom()}
	for i, v := range region {
		if all || v == 0 {
			if signs[i&1]>>(i/2)&1 != 0 {
				region[i] = noise
			} else {
				region[i] = -noise
			}
		}
	}
}
