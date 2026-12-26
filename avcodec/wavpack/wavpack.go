// WavPack lossless audio decoder
// Copyright (c) 2006,2011 Konstantin Shishkov
// Copyright (c) 2020 David Bryant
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

// Ported to Go from libavcodec/wavpack.c in FFmpeg 9.1.

// Package wavpack contains the decoder for WavPack, a lossless and hybrid audio codec.
//
// A packet has one or more blocks with one or two channels each. A block has parts with an identifier and a size. The decoder does
// these steps for a block:
//
//  1. It reads all differences between the samples and the prediction. Refer to the type residualReader.
//  2. It adds the prediction, one step after the other. Refer to the type term.
//  3. It adds the bits that are not a part of the prediction and changes the samples to the output format.
//
// A block with Direct Stream Digital audio has different codes. Refer to the type dsdReader.
package wavpack

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/dsd"
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "wavpack", LongName: "WavPack", ChannelsFromData: true,
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &decoder{Base: audiodec.NewBase(stream, avutil.SampleNone)}, nil
		},
	})
}

const (
	headerSize = 32
	maxSamples = 150000
	maxTerms   = 16
)

// These are the flags in the header of a block.
const (
	flagMono        = 0x00000004
	flagHybrid      = 0x00000008
	flagJoint       = 0x00000010
	flagFloat       = 0x00000080
	flagBitRate     = 0x00000200
	flagSingleBlock = 0x00001800 // The block is the first and the last one of the packet.
	flagFalseStereo = 0x40000000 // Both channels are the same.
	flagDSD         = 0x80000000
)

// These are the identifiers of the parts of a block.
const (
	partTerms       = 0x02
	partWeights     = 0x03
	partHistory     = 0x04
	partEntropy     = 0x05
	partHybrid      = 0x06
	partFloat       = 0x08
	partInteger     = 0x09
	partSamples     = 0x0A
	partExtraBits   = 0x0C
	partChannels    = 0x0D
	partDSD         = 0x0E
	partSampleRate  = 0x27
	partMask        = 0x3F
	partHasOddSize  = 0x40
	partHasLongSize = 0x80
)

// sampleRates gives the sample rate for each code in the header.
var sampleRates = [15]int{6000, 8000, 9600, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000, 192000}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	block       block
	frame       *avutil.Frame // The frame for the present packet, or nil before the first block.
	nextChannel int           // The first channel of the next block.
	memory      [2][]int32    // Memory for the samples of a block that has other samples than int32.

	converters []dsd.Converter
	bits       [][]byte // The DSD bytes of each channel.
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decodePacket))
}

// Flush removes the effect of the packets before the next one.
func (d *decoder) Flush() { d.converters = nil }

// decodePacket decodes all blocks of a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) error {
	const (
		sizeOffset  = 4
		blockOffset = 20 // The header before this position is not important for the decoder.
	)
	if len(data) <= headerSize {
		return audiodec.ErrPacket
	}
	samples := int(int32(binary.LittleEndian.Uint32(data[blockOffset:])))
	if samples <= 0 || samples > maxSamples {
		return fmt.Errorf("%d samples in a WavPack block: %w", samples, avutil.ErrInvalidData)
	}
	d.frame, d.nextChannel = nil, 0
	isDSD := binary.LittleEndian.Uint32(data[blockOffset+4:])&flagDSD != 0
	for len(data) > headerSize {
		size := int(int32(binary.LittleEndian.Uint32(data[sizeOffset:]) - (blockOffset - 8)))
		data = data[blockOffset:]
		if size < 12 || size > len(data) {
			return audiodec.ErrPacket
		}
		if err := d.decodeBlock(data[:size], samples, isDSD); err != nil {
			return err
		}
		data = data[size:]
	}
	if d.nextChannel != d.Channels() {
		return fmt.Errorf("the WavPack packet does not have all channels: %w", avutil.ErrInvalidData)
	}
	if isDSD {
		for ch, dst := range audiodec.Planes[float32](d.frame) {
			d.converters[ch].Convert(dst, d.bits[ch])
		}
	}
	return nil
}

// block contains the format and the data of a block.
type block struct {
	samples int
	flags   uint32
	check   uint32
	format  avutil.SampleFormat

	isStereo, isCodedStereo bool // The numbers of channels are different if both channels have the same samples.

	terms    []term
	residual residualReader

	extraBits    bitio.LittleReader // The bits that are not a part of the prediction.
	hasExtraBits bool
	integer      integerFormat
	float        floatFormat

	dsd  dsdReader
	mode int // The type of the codes of DSD audio.

	hasTerms, hasWeights, hasHistory, hasEntropy, hasSamples, hasFloat, hasHybrid, hasDSD bool

	channels   int // The number of channels in the packet, or zero.
	mask       uint64
	sampleRate int // The sample rate, if it is not one of the usual ones.
	rateFactor int // The sample rate of DSD audio is this number of times larger.
}

// sampleBits returns the number of bits in a sample.
func (b *block) sampleBits() int { return int(b.flags&3+1) * 8 }

// codedChannels returns the number of channels in the data.
func (b *block) codedChannels() int {
	if b.isCodedStereo {
		return 2
	}
	return 1
}

// decodeBlock decodes one or two channels.
//
// Parameters:
//   - data: the block after the start of its header.
//   - samples: the number of samples in the packet.
//   - isDSD: the packet has Direct Stream Digital audio.
func (d *decoder) decodeBlock(data []byte, samples int, isDSD bool) error {
	b := &d.block
	*b = block{terms: b.terms[:0], rateFactor: 1}
	b.samples = int(binary.LittleEndian.Uint32(data))
	b.flags, b.check = binary.LittleEndian.Uint32(data[4:]), binary.LittleEndian.Uint32(data[8:])
	if b.samples != samples {
		return fmt.Errorf("the WavPack blocks have different sizes: %w", avutil.ErrInvalidData)
	}
	switch {
	case b.flags&(flagDSD|flagFloat) != 0:
		b.format = avutil.SampleFloatPlanar
	case b.flags&3 <= 1:
		b.format = avutil.SampleS16Planar
	default:
		b.format = avutil.SampleS32Planar
	}
	if d.nextChannel > 0 && b.format != d.Stream.SampleFormat {
		return fmt.Errorf("the WavPack blocks have different formats: %w", avutil.ErrInvalidData)
	}
	b.isStereo = b.flags&flagMono == 0
	b.isCodedStereo = b.isStereo && b.flags&flagFalseStereo == 0
	b.residual.isStereo = b.isCodedStereo
	b.residual.isHybrid, b.residual.hasBitRate = b.flags&flagHybrid != 0, b.flags&flagBitRate != 0
	if !b.integer.start(b) {
		return audiodec.ErrPacket
	}
	if err := b.readParts(data[12:]); err != nil {
		return err
	}
	if err := b.validate(isDSD); err != nil {
		return err
	}
	if d.nextChannel == 0 {
		if err := d.start(b); err != nil {
			return err
		}
	}
	count := 1
	if b.isStereo {
		count = 2
	}
	first := d.nextChannel
	if first+count > d.Channels() {
		if first == 0 {
			return audiodec.ErrChannels
		}
		return nil // FFmpeg also ignores the channels that are too many.
	}
	d.nextChannel += count
	if isDSD {
		return b.dsd.read(b.mode, b.check, d.bits[first:first+count], b.isCodedStereo)
	}
	return d.decodeSamples(b, first, count)
}

// validate finds missing parts.
//
// Parameters:
//   - isDSD: the packet has Direct Stream Digital audio.
func (b *block) validate(isDSD bool) error {
	if b.hasSamples {
		if !b.hasTerms || !b.hasWeights || !b.hasHistory || !b.hasEntropy || b.residual.isHybrid && !b.hasHybrid ||
			b.format == avutil.SampleFloatPlanar && !b.hasFloat {
			return fmt.Errorf("a part of the WavPack block is missing: %w", avutil.ErrInvalidData)
		}
		if b.hasExtraBits && b.format != avutil.SampleFloatPlanar &&
			b.extraBits.Left() < b.samples*b.integer.extraBits*b.codedChannels() {
			b.hasExtraBits = false
		}
	}
	if !b.hasSamples && !b.hasDSD || b.hasSamples && isDSD || b.hasDSD && !isDSD {
		return fmt.Errorf("the WavPack block has incorrect samples: %w", avutil.ErrInvalidData)
	}
	return nil
}

// start sets the format of the stream and makes a frame. The first block of a packet has the format.
//
// Parameters:
//   - b: the first block.
func (d *decoder) start(b *block) error {
	rate := b.sampleRate
	if code := int(b.flags >> 23 & 0xF); code < len(sampleRates) {
		rate = sampleRates[code]
	}
	if rate == 0 || rate > math.MaxInt32/b.rateFactor {
		return fmt.Errorf("incorrect sample rate: %w", avutil.ErrInvalidData)
	}
	rate *= b.rateFactor
	var layout avutil.ChannelLayout
	switch {
	case b.flags&flagSingleBlock != flagSingleBlock:
		layout = avutil.DefaultLayout(b.channels)
		if b.mask != 0 {
			layout = avutil.LayoutFromMask(b.mask)
			if b.channels != 0 && b.channels != layout.Channels {
				return audiodec.ErrChannels
			}
		}
	case b.isStereo:
		layout = avutil.DefaultLayout(2)
	default:
		layout = avutil.DefaultLayout(1)
	}
	if layout.Channels == 0 {
		return audiodec.ErrChannels
	}
	if !b.hasDSD {
		d.converters = nil
	} else if len(d.converters) != layout.Channels || layout != d.Stream.Layout || rate != d.Stream.SampleRate {
		d.converters = make([]dsd.Converter, layout.Channels)
		d.bits = make([][]byte, layout.Channels)
	}
	d.Stream.Layout, d.Stream.SampleRate = layout, rate
	d.Stream.SampleFormat, d.Stream.BitsPerRawSample = b.format, b.sampleBits()
	d.frame = d.NewFrame(b.samples)
	if b.hasDSD {
		for ch := range d.bits {
			if cap(d.bits[ch]) < b.samples {
				d.bits[ch] = make([]byte, b.samples)
			}
			d.bits[ch] = d.bits[ch][:b.samples]
		}
	}
	return nil
}

// decodeSamples decodes the samples of a block.
//
// Parameters:
//   - b: the block.
//   - first: the first channel in the frame.
//   - count: the number of channels in the frame.
func (d *decoder) decodeSamples(b *block, first, count int) error {
	const largestSum = 1 << 19 // The largest sum of two samples with 16 bits.
	var channels [2][]int32
	coded := channels[:b.codedChannels()]
	for ch := range coded {
		if b.format == avutil.SampleS32Planar {
			coded[ch] = avutil.View[int32](d.frame.Data[first+ch])[:b.samples]
			continue
		}
		if cap(d.memory[ch]) < b.samples {
			d.memory[ch] = make([]int32, b.samples)
		}
		coded[ch] = d.memory[ch][:b.samples]
	}
	complete := b.residual.read(channels)
	for ch, s := range coded {
		clear(s[complete:])
		coded[ch] = s[:complete]
	}
	for i := range b.terms {
		if b.format == avutil.SampleS16Planar {
			predict[int32](&b.terms[i], coded)
		} else {
			predict[int64](&b.terms[i], coded)
		}
	}
	if b.isCodedStereo {
		left, right := channels[0], channels[1]
		if b.format == avutil.SampleS16Planar {
			for i, v := range left {
				if absolute(v)+absolute(right[i]) > largestSum {
					return fmt.Errorf("the WavPack samples are too large: %w", avutil.ErrInvalidData)
				}
			}
		}
		if b.flags&flagJoint != 0 {
			for i, v := range left {
				right[i] -= v >> 1
				left[i] += right[i]
			}
		}
	}
	d.store(b, coded, first, count)
	return nil
}

// absolute returns a number without its sign.
//
// Parameters:
//   - v: the number.
func absolute(v int32) int64 { return max(int64(v), -int64(v)) }

// store converts the samples of a block to the output format. All samples after the end of the data are zero.
//
// Parameters:
//   - b: the block.
//   - coded: the samples of each channel in the data.
//   - first: the first channel in the frame.
//   - count: the number of channels in the frame. It can be larger than the number of channels in the data.
func (d *decoder) store(b *block, coded [][]int32, first, count int) {
	extraBits := &b.extraBits
	if !b.hasExtraBits {
		extraBits = nil
	}
	switch b.format {
	case avutil.SampleFloatPlanar:
		var dst [2][]float32
		for ch := range coded {
			dst[ch] = avutil.View[float32](d.frame.Data[first+ch])[:b.samples]
			clear(dst[ch][len(coded[ch]):])
		}
		for i := range coded[0] {
			for ch := range coded {
				dst[ch][i] = b.float.convert(coded[ch][i], extraBits)
			}
		}
	default:
		b.integer.convert(coded, extraBits)
		if b.format == avutil.SampleS32Planar {
			break // The samples are already in the frame.
		}
		for ch, src := range coded {
			dst := avutil.View[int16](d.frame.Data[first+ch])[:b.samples]
			for i, v := range src {
				dst[i] = int16(v)
			}
			clear(dst[len(src):])
		}
	}
	if count > len(coded) {
		copy(d.frame.Data[first+1], d.frame.Data[first])
	}
}
