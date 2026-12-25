// FLAC (Free Lossless Audio Codec) decoder
// Copyright (c) 2003 Alex Beregszaszi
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

// Ported to Go from libavcodec/flacdec.c in FFmpeg 9.1.

package flac

import (
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "flac", LongName: longName, ID: ID, Type: avcodec.Audio, Options: []string{"use_buggy_lpc"},
		},
		New: newDecoder,
	})
}

// decoder converts packets to frames.
type decoder struct {
	parameters avcodec.Parameters
	info       StreamInfo
	known      bool // The decoder got a STREAMINFO block or a frame.
	oldFilter  bool // Decode files of an old encoder that had a bug.
	frame      avutil.Frame

	// These fields are for one frame of the stream.
	reader    bitio.Reader
	mode      stereoMode
	blockSize int
	channels  [][]int32
	side      []int64 // The samples of a channel with 33 bits.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream. The extradata can be empty.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{parameters: *stream, oldFilter: options.Bool("use_buggy_lpc", false)}
	d.parameters.SampleFormat = avutil.SampleS16
	if len(stream.Extradata) == 0 {
		return d, nil
	}
	return d, d.setInfo(FindStreamInfo(stream.Extradata))
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// setInfo reads a STREAMINFO block.
//
// Parameters:
//   - block: the contents of the block.
func (d *decoder) setInfo(block []byte) error {
	info, err := ParseStreamInfo(block)
	if err != nil {
		return err
	}
	d.info, d.known = info, true
	d.parameters.SampleRate = info.SampleRate
	d.setFormat()
	return nil
}

// setFormat sets the format of the frames.
func (d *decoder) setFormat() {
	d.parameters.BitsPerRawSample = d.info.BitsPerRaw
	d.parameters.SampleFormat = avutil.SampleS16
	if d.info.BitsPerRaw > 16 {
		d.parameters.SampleFormat = avutil.SampleS32
	}
	if d.info.Channels > 0 {
		setLayout(&d.parameters, d.info.Channels)
	}
}

// Decode makes a frame from one packet. It ignores the headers of a file.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) < minFrameSize {
		return nil
	}
	data := packet.Data
	switch {
	case string(data[:5]) == "\x7fFLAC", BlockType(data[0]&0x7F) == BlockVorbisComment:
		return nil // The headers of an Ogg file.
	case string(data[:4]) == Marker:
		return d.readHeaders(data)
	}
	d.reader = bitio.NewReader(data)
	if err := d.decodeFrame(data); err != nil {
		return err
	}
	if extra := -d.reader.Left() / 8; extra > 0 {
		return fmt.Errorf("frame needs %d more bytes: %w", extra, avutil.ErrInvalidData)
	}

	f := &d.frame
	defer f.Release()
	f.SampleFormat, f.SampleRate, f.Layout = d.parameters.SampleFormat, d.parameters.SampleRate, d.parameters.Layout
	f.Samples, f.PTS, f.Duration, f.Key, f.RawBits = d.blockSize, packet.PTS, packet.Duration, true, d.info.BitsPerRaw
	f.AllocateAudio()
	mode := d.mode
	if d.info.BitsPerRaw == 32 && mode != independent {
		addSide(d.channels, d.side, mode)
		mode = independent
	}
	if f.SampleFormat == avutil.SampleS16 {
		interleave(avutil.View[int16](f.Data[0]), d.channels, mode, 16-d.info.BitsPerRaw)
	} else {
		interleave(avutil.View[int32](f.Data[0]), d.channels, mode, 32-d.info.BitsPerRaw)
	}
	return emit(f)
}

// readHeaders reads a packet that contains the start of a file.
//
// Parameters:
//   - data: the data of the packet.
func (d *decoder) readHeaders(data []byte) error {
	if d.known || len(data) < StreamInfoSize+8 {
		return nil
	}
	if kind, size, _ := ParseBlockHeader(data[4:]); kind != BlockStreamInfo || size != StreamInfoSize {
		return fmt.Errorf("no STREAMINFO block: %w", avutil.ErrInvalidData)
	}
	return d.setInfo(data[8:])
}

// decodeFrame decodes the channels of a frame.
//
// Parameters:
//   - data: the data of the packet.
func (d *decoder) decodeFrame(data []byte) error {
	h, err := parseFrameHeader(&d.reader, data)
	if err != nil {
		return err
	}
	info := &d.info
	info.Channels, d.mode = h.channels, h.mode
	setLayout(&d.parameters, h.channels)
	switch {
	case info.BitsPerRaw == 0 && h.bitsPerRaw == 0:
		return fmt.Errorf("the number of bits in each sample is not known: %w", avutil.ErrInvalidData)
	case info.BitsPerRaw == 0:
		info.BitsPerRaw = h.bitsPerRaw
		d.setFormat()
	case h.bitsPerRaw != 0 && h.bitsPerRaw != info.BitsPerRaw:
		return fmt.Errorf("change from %d to %d bits in each sample: %w", info.BitsPerRaw, h.bitsPerRaw, avutil.ErrInvalidData)
	}
	if info.MaxBlockSize == 0 {
		info.MaxBlockSize = maxBlockSize
	}
	if h.blockSize > info.MaxBlockSize {
		return fmt.Errorf("block of %d samples is larger than %d: %w", h.blockSize, info.MaxBlockSize, avutil.ErrInvalidData)
	}
	if h.sampleRate != 0 {
		info.SampleRate = h.sampleRate
	}
	if info.SampleRate == 0 {
		return fmt.Errorf("the sample rate is not known: %w", avutil.ErrInvalidData)
	}
	d.parameters.SampleRate, d.blockSize, d.known = info.SampleRate, h.blockSize, true

	if len(d.channels) != h.channels {
		d.channels = make([][]int32, h.channels)
	}
	for c := range d.channels {
		d.channels[c] = slices.Grow(d.channels[c][:0], h.blockSize)[:h.blockSize]
		if err := d.decodeChannel(c); err != nil {
			return err
		}
	}
	d.reader.Align()
	d.reader.Skip(16) // The checksum.
	return nil
}

// decodeChannel decodes the samples of one channel.
//
// Parameters:
//   - channel: the index of the channel.
func (d *decoder) decodeChannel(channel int) error {
	r, samples := &d.reader, d.channels[channel]
	size := d.info.BitsPerRaw
	if channel == 0 && d.mode == rightSide || channel == 1 && (d.mode == leftSide || d.mode == midSide) {
		size++ // A difference needs one more bit.
	}
	if r.Flag() {
		return fmt.Errorf("padding in a channel is not zero: %w", avutil.ErrInvalidData)
	}
	kind := int(r.Bits(6))
	zeros := 0
	if r.Flag() {
		// The last bits of all samples are zero, and the stream does not have them.
		zeros = 1 + r.Zeros(size)
		if zeros >= size {
			return fmt.Errorf("%d bits of a sample with %d bits are zero: %w", zeros, size, avutil.ErrInvalidData)
		}
		size -= zeros
	}
	if size == 33 {
		d.side = slices.Grow(d.side[:0], d.blockSize)[:d.blockSize]
	}
	switch {
	case kind == 0:
		if size == 33 {
			fill(d.side, readSample64(r))
		} else {
			fill(samples, r.Signed(size))
		}
	case kind == 1:
		if size == 33 {
			for i := range d.side {
				d.side[i] = readSample64(r)
			}
		} else {
			readSamples(r, samples, size)
		}
	case kind >= 8 && kind <= 12:
		if err := d.decodeFixed(samples, kind-8, size); err != nil {
			return err
		}
	case kind >= 32:
		if err := d.decodeFiltered(samples, kind-32+1, size); err != nil {
			return err
		}
	default:
		return fmt.Errorf("coding type %d: %w", kind, avutil.ErrInvalidData)
	}
	if zeros == 0 {
		return nil
	}
	if size+zeros == 33 {
		d.side = slices.Grow(d.side[:0], d.blockSize)[:d.blockSize]
		for i, v := range samples {
			d.side[i] = int64(v) << zeros
		}
		return nil
	}
	for i := range samples {
		samples[i] <<= zeros
	}
	return nil
}

// fill gives all samples the same value.
//
// Parameters:
//   - samples: the samples.
//   - v: the value.
func fill[T any](samples []T, v T) {
	for i := range samples {
		samples[i] = v
	}
}

// readSample64 reads a sample with 33 bits.
//
// Parameters:
//   - r: the reader.
func readSample64(r *bitio.Reader) int64 { return int64(r.Bits64(33)) << 31 >> 31 }

// readSamples reads samples that have no compression.
//
// Parameters:
//   - r: the reader.
//   - samples: the function fills it.
//   - size: the number of bits, from 0 to 32.
func readSamples(r *bitio.Reader, samples []int32, size int) {
	for i := range samples {
		samples[i] = r.Signed(size)
	}
}

// decodeResidual reads the differences between the samples and their prediction.
//
// Parameters:
//   - dst: the samples of the channel. The function does not change the first ones.
//   - order: the number of samples that have no prediction.
func (d *decoder) decodeResidual(dst []int32, order int) error {
	r := &d.reader
	method, partitions := int(r.Bits(2)), 1<<r.Bits(4)
	if method > 1 {
		return fmt.Errorf("residual coding method %d: %w", method, avutil.ErrInvalidData)
	}
	count := len(dst) / partitions
	if count*partitions != len(dst) || order > count {
		return fmt.Errorf("%d partitions for %d samples with order %d: %w", partitions, len(dst), order, avutil.ErrInvalidData)
	}
	for start := order; len(dst) > 0; start = 0 {
		part := dst[start:count]
		dst = dst[count:]
		k := int(r.Bits(4 + method))
		if k == 1<<(4+method)-1 {
			readSamples(r, part, int(r.Bits(5)))
			continue
		}
		limit := math.MaxInt32
		if k > 1 {
			limit = math.MaxInt32>>(k-1) + 2
		}
		if !r.SignedGolombs(part, k, limit, 1) {
			return fmt.Errorf("invalid residual: %w", avutil.ErrInvalidData)
		}
	}
	return nil
}

// decodeFixed decodes a channel that uses one of the constant filters.
//
// Parameters:
//   - samples: the function fills it, or d.side if a sample has 33 bits.
//   - order: the number of coefficients, from 0 to 4.
//   - size: the number of bits in a sample.
func (d *decoder) decodeFixed(samples []int32, order, size int) error {
	if size == 33 {
		for i := range min(order, len(d.side)) {
			d.side[i] = readSample64(&d.reader)
		}
		if err := d.decodeResidual(samples, order); err != nil {
			return err
		}
		integrate(d.side, samples, order)
		return nil
	}
	readSamples(&d.reader, samples[:min(order, len(samples))], size)
	if err := d.decodeResidual(samples, order); err != nil {
		return err
	}
	integrate(samples, samples, order)
	return nil
}

// integrate adds the prediction of a constant filter to the residual.
//
// Parameters:
//   - samples: the first samples are complete. The function calculates the others.
//   - residual: the residual. It can be the same slice as samples.
//   - order: the number of coefficients, from 0 to 4.
func integrate[T int32 | int64](samples []T, residual []int32, order int) {
	// The sums keep the last difference of each order.
	var a, b, c, d T
	if order > 0 {
		a = samples[order-1]
	}
	if order > 1 {
		b = a - samples[order-2]
	}
	if order > 2 {
		c = b - samples[order-2] + samples[order-3]
	}
	if order > 3 {
		d = c - samples[order-2] + 2*samples[order-3] - samples[order-4]
	}
	samples, residual = samples[order:], residual[order:len(samples)]
	switch order {
	case 0:
		for i, v := range residual {
			samples[i] = T(v)
		}
	case 1:
		for i, v := range residual {
			a += T(v)
			samples[i] = a
		}
	case 2:
		for i, v := range residual {
			b += T(v)
			a += b
			samples[i] = a
		}
	case 3:
		for i, v := range residual {
			c += T(v)
			b += c
			a += b
			samples[i] = a
		}
	case 4:
		for i, v := range residual {
			d += T(v)
			c += d
			b += c
			a += b
			samples[i] = a
		}
	}
}

// decodeFiltered decodes a channel that has its own filter.
//
// Parameters:
//   - samples: the function fills it, or d.side if a sample has 33 bits.
//   - order: the number of coefficients, from 1 to 32.
//   - size: the number of bits in a sample.
func (d *decoder) decodeFiltered(samples []int32, order, size int) error {
	r := &d.reader
	if order > len(samples) {
		return fmt.Errorf("%d coefficients for %d samples: %w", order, len(samples), avutil.ErrInvalidData)
	}
	if size == 33 {
		for i := range order {
			d.side[i] = readSample64(r)
		}
	} else {
		readSamples(r, samples[:order], size)
	}
	precision := int(r.Bits(4)) + 1
	shift := int(r.Signed(5))
	if precision == 16 || shift < 0 {
		return fmt.Errorf("coefficients with %d bits and shift %d: %w", precision, shift, avutil.ErrInvalidData)
	}
	var filter [32]int32
	coefficients := filter[:order]
	for i := range coefficients {
		coefficients[order-1-i] = r.Signed(precision)
	}
	if err := d.decodeResidual(samples, order); err != nil {
		return err
	}
	switch {
	case size == 33:
		predict32(d.side, samples, coefficients, shift)
	case d.oldFilter && d.info.BitsPerRaw <= 16,
		!d.oldFilter && size <= 16 && size+precision+bits.Len(uint(order))-1 <= 32:
		predict16(samples, coefficients, shift)
	default:
		predict32(samples, samples, coefficients, shift)
		if d.info.BitsPerRaw <= 16 {
			correctOverflow(samples, coefficients, shift, size)
		}
	}
	return nil
}

// correctOverflow finds samples that are too large, which is the effect of a bug in an old encoder. The encoder used sums
// of 32 bits. The function then calculates the residual and uses the filter again in the same way.
//
// Parameters:
//   - samples: the samples.
//   - coefficients, shift: the filter.
//   - size: the number of bits in a sample.
func correctOverflow(samples, coefficients []int32, shift, size int) {
	order, half := len(coefficients), uint32(1)<<(size-1)
	all := uint32(0)
	for _, v := range samples[order:] {
		all |= uint32(v) + half
	}
	if all < 2*half {
		return
	}
	for i := len(samples) - 1; i >= order; i-- {
		sum := int64(0)
		for j, c := range coefficients {
			sum += int64(c) * int64(samples[i-order+j])
		}
		samples[i] -= int32(sum >> shift)
	}
	predict16(samples, coefficients, shift)
}
