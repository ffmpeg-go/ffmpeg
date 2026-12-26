// ALAC (Apple Lossless Audio Codec) decoder
// Copyright (c) 2005 David Hammerton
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

// Ported to Go from libavcodec/alac.c, libavcodec/alac_data.c and libavcodec/alacdsp.c in FFmpeg 9.1.

// Package alac contains the decoder for ALAC, the lossless audio codec of Apple.
//
// A packet has one or more elements with one or two channels. The encoder predicts each sample from the samples before it and
// changes the factors of the prediction after each sample. The packet has the differences as Rice codes.
package alac

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "alac", LongName: "ALAC (Apple Lossless Audio Codec)", Options: []string{"extra_bits_bug"}, New: newDecoder,
	})
}

// headerSize is the size of the global header.
const headerSize = 36

// maxChannels is the largest number of channels.
const maxChannels = 8

// These are the types of the elements in a packet that have an effect.
const (
	elementPair = 1
	elementLow  = 3 // One channel for low frequencies.
	elementEnd  = 7
)

// channelOffsets gives the position in the frame for each channel of a packet. The index is the number of channels minus one.
var channelOffsets = [maxChannels][maxChannels]int{
	{0},
	{0, 1},
	{2, 0, 1},
	{2, 0, 1, 3},
	{2, 0, 1, 3, 4},
	{2, 0, 1, 4, 5, 3},
	{2, 0, 1, 4, 5, 6, 3},
	{2, 6, 7, 0, 1, 4, 5, 3},
}

// layouts gives the names of the channel layouts. The index is the number of channels minus one.
var layouts = [maxChannels]string{"mono", "stereo", "3.0", "4.0", "5.0", "5.1", "6.1(back)", "7.1(wide)"}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	reader bitio.Reader

	frameSize      int // The usual number of samples in a frame, which is also the largest one.
	sampleSize     int // The number of bits in a sample.
	historyFactor  uint32
	firstHistory   uint32
	largestRice    int  // The largest parameter of a Rice code.
	hasExtraBitBug bool // The encoder joined the channels after it added the low bits.

	samples   int // The number of samples in the present frame, or zero at the start of the packet.
	residual  [2][]int32
	output    [2][]int32 // Memory for the samples of a 16-bit stream.
	extraBits [2][]int32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	hasBug := options.Bool("extra_bits_bug", false)
	header := stream.Extradata
	if len(header) < headerSize {
		return nil, audiodec.ErrHeader
	}
	header = header[12:] // The size, the name and the version of the box.
	frameSize := binary.BigEndian.Uint32(header)
	if frameSize == 0 || frameSize > 4096*4096 {
		return nil, fmt.Errorf("%d samples in a frame: %w", frameSize, avutil.ErrInvalidData)
	}
	d := &decoder{
		frameSize: int(frameSize), sampleSize: int(header[5]), historyFactor: uint32(header[6]), firstHistory: uint32(header[7]),
		largestRice: int(header[8]), hasExtraBitBug: hasBug,
	}
	format := avutil.SampleS32Planar
	switch d.sampleSize {
	case 16:
		format = avutil.SampleS16Planar
	case 20, 24, 32:
	default:
		return nil, fmt.Errorf("ALAC samples with %d bits: %w", d.sampleSize, avutil.ErrUnsupported)
	}
	channels := int(header[9])
	if channels == 0 {
		channels = stream.Layout.Channels
	}
	if channels < 1 || channels > maxChannels {
		return nil, audiodec.ErrChannels
	}
	d.Base = audiodec.NewBase(stream, format)
	d.Stream.BitsPerRawSample = d.sampleSize
	d.Stream.SampleRate = int(int32(binary.BigEndian.Uint32(header[20:])))
	d.Stream.Layout, _ = avutil.ParseLayout(layouts[channels-1])
	return d, nil
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decodePacket))
}

// decodePacket reads all elements of a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) error {
	d.reader, d.samples = bitio.NewReader(data), 0
	r, channels, first := &d.reader, d.Channels(), 0
	var frame *avutil.Frame
	for {
		if r.Left() < 3 {
			return fmt.Errorf("the ALAC packet has no end: %w", avutil.ErrInvalidData)
		}
		element := r.Bits(3)
		if element == elementEnd {
			break
		}
		if element > elementPair && element != elementLow {
			return fmt.Errorf("ALAC element %d: %w", element, avutil.ErrUnsupported)
		}
		count := 1
		if element == elementPair {
			count = 2
		}
		if first+count > channels || channelOffsets[channels-1][first]+count > channels {
			return audiodec.ErrChannels
		}
		if err := d.decodeElement(&frame, channelOffsets[channels-1][first], count); err != nil && r.Left() != 0 {
			return err
		}
		first += count
	}
	if first != channels {
		d.Discard()
	}
	return nil
}

// decodeElement reads one or two channels.
//
// Parameters:
//   - frame: the frame. The first element of a packet makes it.
//   - first: the first channel in the frame.
//   - channels: the number of channels.
func (d *decoder) decodeElement(frame **avutil.Frame, first, channels int) error {
	r := &d.reader
	r.Skip(4 + 12) // The number of the element, and bits without a function.
	hasSize := r.Flag()
	extra := int(r.Bits(2)) << 3
	size := d.sampleSize - extra + channels - 1
	if size > 32 || size < 1 {
		return fmt.Errorf("ALAC samples with %d bits: %w", size, avutil.ErrInvalidData)
	}
	isRaw := r.Flag()
	count := d.frameSize
	if hasSize {
		count = int(r.Bits(32))
	}
	if count == 0 || count > d.frameSize || d.samples != 0 && count != d.samples {
		return fmt.Errorf("%d samples in an ALAC element: %w", count, avutil.ErrInvalidData)
	}
	if d.samples == 0 {
		*frame = d.NewFrame(count)
		d.samples = count
	}
	if d.sampleSize > 16 {
		planes := audiodec.Planes[int32](*frame)
		copy(d.output[:], planes[first:first+channels])
	}
	for ch := range channels {
		d.residual[ch], d.extraBits[ch] = resize(d.residual[ch], count), resize(d.extraBits[ch], count)
		if d.sampleSize == 16 {
			d.output[ch] = resize(d.output[ch], count)
		}
	}

	if isRaw {
		if r.Left() < count*channels*d.sampleSize {
			return audiodec.ErrPacket
		}
		for i := range count {
			for ch := range channels {
				d.output[ch][i] = r.Signed(d.sampleSize)
			}
		}
	} else if err := d.decodeCompressed(channels, count, size, extra); err != nil {
		return err
	}
	d.store(*frame, first, channels)
	return nil
}

// resize returns a slice with a different length. The contents are not important.
//
// Parameters:
//   - s: the old slice, whose memory the function uses if it is sufficient.
//   - size: the length.
func resize(s []int32, size int) []int32 {
	if cap(s) < size {
		return make([]int32, size)
	}
	return s[:size]
}

// predictor describes the prediction of one channel.
type predictor struct {
	mode    uint32
	shift   int
	factor  uint32 // The speed of the change of the Rice parameter.
	weights []int32
	memory  [31]int32
}

// decodeCompressed reads the channels of an element that has a prediction.
//
// Parameters:
//   - channels: the number of channels.
//   - count: the number of samples.
//   - size: the number of bits in a sample without the low bits.
//   - extra: the number of low bits that are not a part of the prediction.
func (d *decoder) decodeCompressed(channels, count, size, extra int) error {
	r := &d.reader
	if d.largestRice == 0 {
		return fmt.Errorf("ALAC with the Rice limit zero: %w", avutil.ErrUnsupported)
	}
	mixShift, mixWeight := r.Bits(8), int32(r.Bits(8))
	if channels == 2 && mixWeight != 0 && mixShift > 31 {
		return audiodec.ErrPacket
	}
	var predictors [2]predictor
	for ch := range channels {
		p := &predictors[ch]
		p.mode, p.shift, p.factor = r.Bits(4), int(r.Bits(4)), r.Bits(3)
		p.weights = p.memory[:r.Bits(5)]
		if len(p.weights) >= d.frameSize || p.shift == 0 {
			return audiodec.ErrPacket
		}
		for i := len(p.weights) - 1; i >= 0; i-- {
			p.weights[i] = r.Signed(16)
		}
	}
	if extra > 0 {
		if r.Left() < count*channels*extra {
			return audiodec.ErrPacket
		}
		for i := range count {
			for ch := range channels {
				d.extraBits[ch][i] = int32(r.Bits(extra))
			}
		}
	}
	for ch := range channels {
		p, residual := &predictors[ch], d.residual[ch]
		if err := d.readResidual(residual, size, p.factor*d.historyFactor/4); err != nil {
			return err
		}
		if p.mode == 15 {
			integrate(residual, residual, size)
		}
		p.predict(residual, d.output[ch], size)
	}

	addBits := func() {
		if extra > 0 {
			for ch := range channels {
				low := d.extraBits[ch]
				for i, v := range d.output[ch] {
					d.output[ch][i] = v<<extra | low[i]
				}
			}
		}
	}
	if channels == 1 || mixWeight == 0 {
		addBits()
		return nil
	}
	if d.hasExtraBitBug {
		addBits()
	}
	left, right := d.output[0], d.output[1]
	for i, b := range right {
		a := left[i] - b*mixWeight>>mixShift
		left[i], right[i] = b+a, a
	}
	if !d.hasExtraBitBug {
		addBits()
	}
	return nil
}

// store writes the samples of an element to the frame.
//
// Parameters:
//   - frame: the frame.
//   - first: the first channel in the frame.
//   - channels: the number of channels.
func (d *decoder) store(frame *avutil.Frame, first, channels int) {
	for ch, samples := range d.output[:channels] {
		if d.sampleSize == 16 {
			dst := avutil.View[int16](frame.Data[first+ch])[:len(samples)]
			for i, v := range samples {
				dst[i] = int16(v)
			}
		} else if shift := 32 - d.sampleSize; shift > 0 {
			for i := range samples { // The samples are already in the frame.
				samples[i] <<= shift
			}
		}
	}
}

// readNumber reads one Rice code.
//
// Parameters:
//   - k: the parameter of the code.
//   - size: the number of bits in a number that has no Rice code.
func (d *decoder) readNumber(k, size int) uint32 {
	const longest = 9 // This number of ones shows that the number has no Rice code.
	r := &d.reader
	x := uint32(min(bits.LeadingZeros32(^r.Peek(longest+1)<<(31-longest)|1<<(31-longest)), longest))
	if x == longest {
		r.Skip(longest)
		return r.Bits(size)
	}
	r.Skip(int(x) + 1)
	if k != 1 {
		low := r.Peek(k)
		x = x<<k - x
		if low > 1 {
			x += low - 1
			r.Skip(k)
		} else {
			r.Skip(k - 1)
		}
	}
	return x
}

// log2 returns the position of the highest bit. The result for zero is zero.
//
// Parameters:
//   - v: the number.
func log2(v uint32) int { return bits.Len32(v|1) - 1 }

// readResidual reads the differences to the prediction.
//
// Parameters:
//   - dst: the function fills it.
//   - size: the number of bits in a sample.
//   - factor: the speed of the change of the Rice parameter.
func (d *decoder) readResidual(dst []int32, size int, factor uint32) error {
	history, correction := d.firstHistory, uint32(0)
	for i := 0; i < len(dst); i++ {
		if d.reader.Left() <= 0 {
			return audiodec.ErrPacket
		}
		x := d.readNumber(min(log2(history>>9+3), d.largestRice), size) + correction
		correction = 0
		dst[i] = bitio.Unzigzag(x)
		if x > math.MaxUint16 {
			history = math.MaxUint16
		} else {
			history += x*factor - history*factor>>9
		}
		if history >= 128 || i+1 == len(dst) {
			continue
		}
		// The samples are small, thus a group of zeros follows.
		k := 7 - log2(history) + int(history+16)>>6
		zeros := int(int32(d.readNumber(min(k, d.largestRice), 16)))
		if zeros <= math.MaxUint16 {
			correction = 1
		}
		if zeros > 0 {
			zeros = min(zeros, len(dst)-i-1)
			clear(dst[i+1:][:zeros])
			i += zeros
		}
		history = 0
	}
	return nil
}

// signExtend returns the lowest bits of a number as a signed number.
//
// Parameters:
//   - v: the number.
//   - size: the number of bits.
func signExtend(v int32, size int) int32 { return v << (32 - size) >> (32 - size) }

// integrate calculates samples from the differences between them.
//
// Parameters:
//   - residual: the differences.
//   - dst: the function fills it. It can be the same memory.
//   - size: the number of bits in a sample.
func integrate(residual, dst []int32, size int) {
	last := residual[0]
	dst[0] = last
	for i, v := range residual[1:] {
		last = signExtend(last+v, size)
		dst[i+1] = last
	}
}

// sign returns -1, 0 or 1.
//
// Parameters:
//   - v: the number.
func sign(v int32) int32 { return v>>31 | int32(uint32(-v)>>31) }

// predict calculates the samples from the residual. It changes the weights after each sample.
//
// Parameters:
//   - residual: the residual.
//   - dst: the function fills it.
//   - size: the number of bits in a sample.
func (p *predictor) predict(residual, dst []int32, size int) {
	order := len(p.weights)
	switch {
	case order == 0:
		copy(dst, residual)
		return
	case order == 31 || order+1 >= len(dst):
		integrate(residual, dst, size)
		return
	}
	integrate(residual[:order+1], dst, size)
	half := int64(1) << (p.shift - 1)
	for i := order + 1; i < len(dst); i++ {
		history := dst[i-order-1 : i]
		base := history[0]
		history = history[1:][:len(p.weights)]
		sum := int32(0)
		for j, w := range p.weights {
			sum += (history[j] - base) * w
		}
		left := residual[i]
		dst[i] = signExtend(int32((int64(sum)+half)>>p.shift)+base+left, size)

		direction := sign(left)
		if direction == 0 {
			continue
		}
		for j := range p.weights {
			if left*direction <= 0 {
				break
			}
			v := base - history[j]
			s := sign(v) * direction
			p.weights[j] = int32(int16(p.weights[j] - s))
			left -= v * s >> p.shift * int32(j+1)
		}
	}
}
