// FLAC audio encoder
// Copyright (c) 2006  Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/flacenc.c in FFmpeg 9.1.

package flac

import (
	"crypto/md5"
	"fmt"
	"hash"
	"math"
	"math/bits"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/crc"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
	"github.com/ffmpeg-go/ffmpeg/internal/lpc"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "flac", LongName: longName, ID: ID, Type: avcodec.Audio,
			Options: []string{
				"compression_level", "frame_size", "strict", "lpc_coeff_precision", "lpc_type", "lpc_passes",
				"min_partition_order", "max_partition_order", "prediction_order_method", "ch_mode",
				"exact_rice_parameters", "multi_dim_quant", "min_prediction_order", "max_prediction_order",
			},
		},
		SampleFormats:  []avutil.SampleFormat{avutil.SampleS16, avutil.SampleS32},
		SmallLastFrame: true,
		New:            newEncoder,
	})
}

// These are the limits of the encoder.
const (
	maxFixedOrder     = 4
	maxPartitionOrder = 8
	maxShift          = 15
	automatic         = -1 // The compression level selects the value of an option.
)

// level contains the values of the options for a compression level.
type level struct {
	blockTime         int // In milliseconds.
	kind              lpc.Type
	minOrder          int
	maxOrder          int
	search            lpc.Search
	minPartitionOrder int
	maxPartitionOrder int
}

// levels contains all compression levels.
var levels = [...]level{
	{27, lpc.Fixed, 2, 3, lpc.Estimate, 2, 2},
	{27, lpc.Fixed, 0, 4, lpc.Estimate, 2, 2},
	{27, lpc.Fixed, 0, 4, lpc.Estimate, 0, 3},
	{105, lpc.Levinson, 1, 6, lpc.Estimate, 0, 3},
	{105, lpc.Levinson, 1, 8, lpc.Estimate, 0, 3},
	{105, lpc.Levinson, 1, 8, lpc.Estimate, 0, 8},
	{105, lpc.Levinson, 1, 8, lpc.FourLevel, 0, 8},
	{105, lpc.Levinson, 1, 8, lpc.Logarithmic, 0, 8},
	{105, lpc.Levinson, 1, 12, lpc.FourLevel, 0, 8},
	{105, lpc.Levinson, 1, 12, lpc.Logarithmic, 0, 8},
	{105, lpc.Levinson, 1, 12, lpc.Full, 0, 8},
	{105, lpc.Levinson, 1, 32, lpc.Logarithmic, 0, 8},
	{105, lpc.Levinson, 1, 32, lpc.Full, 0, 8},
}

// settings contains the options of the encoder.
type settings struct {
	level
	passes    int
	precision int        // The number of bits in a coefficient.
	mode      stereoMode // It can be automatic.
	exactRice bool       // Calculate the exact size for each parameter.
	refine    bool       // Try small changes of the coefficients.
}

// complianceNames contains the values of the option "strict".
var complianceNames = map[string]int{"very": 2, "strict": 1, "normal": 0, "unofficial": -1, "experimental": -2}

// readSettings reads the options of the encoder.
//
// Parameters:
//   - o: the options.
func readSettings(o *avutil.Options) (settings, error) {
	number := o.Int("compression_level", 5, math.MinInt32, math.MaxInt32)
	if number < 0 {
		number = 5
	}
	s := settings{
		precision: o.Int("lpc_coeff_precision", 15, 0, 15),
		passes:    o.Int("lpc_passes", 2, 1, math.MaxInt32),
		exactRice: o.Bool("exact_rice_parameters", false),
		refine:    o.Bool("multi_dim_quant", false),
		mode: avutil.Choice(o, "ch_mode", automatic, map[string]stereoMode{
			"auto": automatic, "indep": independent, "left_side": leftSide, "right_side": rightSide, "mid_side": midSide,
		}),
	}
	s.level = level{
		kind: avutil.Choice(o, "lpc_type", lpc.Default, map[string]lpc.Type{
			"none": lpc.None, "fixed": lpc.Fixed, "levinson": lpc.Levinson, "cholesky": lpc.Cholesky,
		}),
		search: avutil.Choice(o, "prediction_order_method", automatic, map[string]lpc.Search{
			"estimation": lpc.Estimate, "2level": lpc.TwoLevel, "4level": lpc.FourLevel, "8level": lpc.EightLevel,
			"search": lpc.Full, "log": lpc.Logarithmic,
		}),
		minOrder:          o.Int("min_prediction_order", automatic, automatic, lpc.MaxOrder),
		maxOrder:          o.Int("max_prediction_order", automatic, automatic, lpc.MaxOrder),
		minPartitionOrder: o.Int("min_partition_order", automatic, automatic, maxPartitionOrder),
		maxPartitionOrder: o.Int("max_partition_order", automatic, automatic, maxPartitionOrder),
	}
	if number >= len(levels) {
		return s, fmt.Errorf("invalid compression level: %d", number)
	}
	if s.minPartitionOrder > s.maxPartitionOrder {
		return s, fmt.Errorf("invalid partition orders: min=%d max=%d", s.minPartitionOrder, s.maxPartitionOrder)
	}
	usual := &levels[number]
	s.blockTime = usual.blockTime
	useDefault(&s.kind, usual.kind)
	useDefault(&s.minOrder, usual.minOrder)
	useDefault(&s.maxOrder, usual.maxOrder)
	useDefault(&s.search, usual.search)
	useDefault(&s.minPartitionOrder, usual.minPartitionOrder)
	useDefault(&s.maxPartitionOrder, usual.maxPartitionOrder)
	switch s.kind {
	case lpc.None:
		s.minOrder, s.maxOrder = 0, 0
	case lpc.Fixed:
		s.minOrder, s.maxOrder = min(s.minOrder, maxFixedOrder), min(s.maxOrder, maxFixedOrder)
	default:
		s.minOrder = max(s.minOrder, lpc.MinOrder)
	}
	if s.maxOrder < s.minOrder {
		return s, fmt.Errorf("invalid prediction orders: min=%d max=%d", s.minOrder, s.maxOrder)
	}
	return s, nil
}

// useDefault replaces the value automatic.
//
// Parameters:
//   - v: the value.
//   - usual: the value for the compression level.
func useDefault[T ~int](v *T, usual T) {
	if *v < 0 {
		*v = usual
	}
}

// encoder converts frames to packets.
type encoder struct {
	settings
	parameters avcodec.Parameters
	sampleBits int // The number of bits in each sample.
	rateCode   int // The code of the sample rate in a frame header, and the number after the header.
	rateValue  uint32
	info       struct{ minFrame, maxFrame, largestFrame int }
	frames     uint32
	samples    int64
	sum        hash.Hash
	finished   bool
	nextPTS    int64

	// These fields are for one frame.
	blockSize int
	coding    stereoMode
	verbatim  bool // Do not use a prediction.
	channels  []channel
	side      []int64 // The samples of a channel with 33 bits.
	analyzer  lpc.Analyzer
	filters   lpc.Coefficients
	writer    []byte // The memory of the packets.
	bytes     []byte // The memory for the checksum.
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	compliance := avutil.Choice(options, "strict", 0, complianceNames)
	size := options.Int("frame_size", frames.FrameSize, 0, math.MaxInt32)
	s, err := readSettings(options)
	if err != nil {
		return nil, err
	}
	e := &encoder{settings: s, parameters: *frames, sum: md5.New()}
	switch {
	case frames.SampleFormat == avutil.SampleS16:
		e.sampleBits = 16
	case frames.BitsPerRawSample <= 24 || compliance > -2:
		// More than 24 bits are experimental.
		e.sampleBits = 24
	default:
		e.sampleBits = 32
	}
	channels, rate := frames.Layout.Channels, frames.SampleRate
	if channels < 1 || channels > maxChannels {
		return nil, fmt.Errorf("%d channels not supported (max %d)", channels, maxChannels)
	}
	if err := e.setRate(rate); err != nil {
		return nil, err
	}
	if size == 0 {
		size = selectBlockSize(rate, s.blockTime)
	} else if size < minBlockSize || size > maxBlockSize {
		return nil, fmt.Errorf("invalid block size: %d", size)
	}
	e.channels = make([]channel, channels)
	e.info.maxFrame = maxFrameSize(size, channels, e.sampleBits)
	p := &e.parameters
	p.ID, p.Tag, p.FrameSize, p.BitsPerRawSample = ID, 0, size, e.sampleBits
	p.Extradata = e.streamInfo(make([]byte, md5.Size))
	e.info.minFrame = e.info.maxFrame
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// setRate finds the code for the sample rate.
//
// Parameters:
//   - rate: the sample rate.
func (e *encoder) setRate(rate int) error {
	if i := slices.Index(sampleRates[1:12], rate); i >= 0 {
		e.rateCode = i + 1
		return nil
	}
	switch {
	case rate < 1 || rate >= 1<<20:
		return fmt.Errorf("%d Hz not supported", rate)
	case rate%1000 == 0 && rate < 255000:
		e.rateCode, e.rateValue = 12, uint32(rate/1000)
	case rate%10 == 0 && rate < 655350:
		e.rateCode, e.rateValue = 14, uint32(rate/10)
	case rate < 65535:
		e.rateCode, e.rateValue = 13, uint32(rate)
	}
	return nil // The rate is only in the STREAMINFO block.
}

// selectBlockSize returns the largest usual size of a block that is not longer than a time.
//
// Parameters:
//   - rate: the sample rate.
//   - milliseconds: the time.
func selectBlockSize(rate, milliseconds int) int {
	target, best := rate*milliseconds/1000, blockSizes[1]
	for _, size := range blockSizes {
		if size <= target {
			best = max(best, size)
		}
	}
	return best
}

// maxFrameSize returns the size of a frame without compression, in bytes.
//
// Parameters:
//   - samples: the number of samples in the frame.
//   - channels: the number of channels.
//   - size: the number of bits in a sample.
func maxFrameSize(samples, channels, size int) int {
	bits := channels * size
	if channels == 2 {
		bits++ // The difference of two channels needs one more bit.
	}
	const header, footer = 16, 2
	return header + channels*((7+size+7)/8) + (bits*samples+7)/8 + footer
}

// streamInfo makes the contents of a STREAMINFO block.
//
// Parameters:
//   - sum: the MD5 sum of the samples.
func (e *encoder) streamInfo(sum []byte) []byte {
	w := bitio.NewWriter(make([]byte, 0, StreamInfoSize))
	w.Bits(16, uint32(e.parameters.FrameSize))
	w.Bits(16, uint32(e.parameters.FrameSize))
	w.Bits(24, uint32(e.info.minFrame))
	w.Bits(24, uint32(e.info.maxFrame))
	w.Bits(20, uint32(e.parameters.SampleRate))
	w.Bits(3, uint32(len(e.channels)-1))
	w.Bits(5, uint32(e.sampleBits-1))
	w.Bits64(36, uint64(e.samples))
	w.Append(sum)
	return w.Bytes()
}

// Encode makes a packet from one frame. The last packet has no data, but a new STREAMINFO block.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	var packet avcodec.Packet
	if frame == nil {
		if e.finished {
			return nil
		}
		e.finished = true
		e.info.maxFrame = e.info.largestFrame
		e.parameters.Extradata = e.streamInfo(e.sum.Sum(nil))
		packet.SideData.Set(avcodec.SideNewExtradata, e.parameters.Extradata)
		packet.PTS, packet.DTS, packet.Key = e.nextPTS, e.nextPTS, true
		return emit(&packet)
	}
	if frame.Samples < e.blockSize {
		e.info.maxFrame = maxFrameSize(frame.Samples, len(e.channels), e.sampleBits)
	}
	e.start(frame)
	e.joinChannels()
	e.removeZeros()
	size := e.encodeChannels()
	if size > e.info.maxFrame {
		// The prediction makes the frame larger. Thus store the samples.
		e.verbatim = true
		size = e.encodeChannels()
	}

	w := bitio.NewWriter(slices.Grow(e.writer[:0], size+8))
	e.writeHeader(&w)
	for c := range e.channels {
		e.writeChannel(&w, &e.channels[c])
	}
	data := w.Bytes()
	check := crc.ANSI16.Update(0, data)
	data = append(data, byte(check>>8), byte(check))
	e.writer = data

	e.frames++
	e.samples += int64(frame.Samples)
	e.addSum(frame.Data[0])
	e.info.largestFrame = max(e.info.largestFrame, len(data))
	e.info.minFrame = min(e.info.minFrame, len(data))
	defer packet.Release()
	packet.Allocate(len(data))
	copy(packet.Data, data)
	packet.SetTimes(frame)
	e.nextPTS = frame.PTS + int64(frame.Samples)
	return emit(&packet)
}

// start copies the samples of a frame to the channels.
//
// Parameters:
//   - frame: the frame.
func (e *encoder) start(frame *avutil.Frame) {
	e.blockSize, e.verbatim = frame.Samples, false
	for i := range e.channels {
		e.channels[i].reset(frame.Samples, e.sampleBits)
	}
	if frame.SampleFormat == avutil.SampleS16 {
		separate(e.channels, avutil.View[int16](frame.Data[0]), 0)
	} else {
		separate(e.channels, avutil.View[int32](frame.Data[0]), 32-e.sampleBits)
	}
}

// separate copies packed samples to the channels.
//
// Parameters:
//   - channels: the channels.
//   - src: the samples.
//   - shift: the number of bits to remove.
func separate[T int16 | int32](channels []channel, src []T, shift int) {
	for c := range channels {
		at := c
		samples := channels[c].samples
		for i := range samples {
			samples[i] = int32(src[at] >> shift)
			at += len(channels)
		}
	}
}

// addSum adds the samples to the MD5 sum of the stream.
//
// Parameters:
//   - data: the samples of a frame.
func (e *encoder) addSum(data []byte) {
	if e.sampleBits != 24 {
		// The port supports only machines with the byte order of the sum.
		e.sum.Write(data)
		return
	}
	e.bytes = slices.Grow(e.bytes[:0], len(data)/4*3)
	for i := 0; i+4 <= len(data); i += 4 {
		e.bytes = append(e.bytes, data[i+1], data[i+2], data[i+3])
	}
	e.sum.Write(e.bytes)
}

// joinChannels replaces a channel of stereo audio by the difference of the channels, if this makes the frame smaller.
func (e *encoder) joinChannels() {
	e.coding = independent
	if len(e.channels) != 2 {
		return
	}
	first, second := &e.channels[0], &e.channels[1]
	left, right := first.samples, second.samples[:len(first.samples)]
	if e.coding = e.mode; e.mode < 0 {
		e.coding = bestMode(left, right, first.maxRice(), e.sampleBits)
	}
	if e.coding == independent {
		return
	}
	changed := second
	if e.coding == rightSide {
		changed = first
	}
	if changed.size++; changed.size > 32 {
		e.side = slices.Grow(e.side[:0], len(left))[:len(left)]
		for i, l := range left {
			e.side[i] = int64(l) - int64(right[i])
			if e.coding == midSide {
				left[i] = int32((int64(l) + int64(right[i])) >> 1)
			}
		}
		return
	}
	for i, l := range left {
		r := right[i]
		if e.coding == midSide {
			left[i] = (l + r) >> 1
		}
		changed.samples[i] = l - r
	}
}

// bestMode estimates which relation between the channels gives the smallest frame.
//
// Parameters:
//   - left, right: the samples.
//   - maxRice: the largest parameter of the code for the residual.
//   - size: the number of bits in a sample.
func bestMode(left, right []int32, maxRice, size int) stereoMode {
	var sums [4]uint64 // Left, right, mean and difference.
	if size < 30 {
		sums = sumDifferences.Best(left, right)
	} else {
		for i := 2; i < len(left); i++ {
			l := int64(left[i]) - 2*int64(left[i-1]) + int64(left[i-2])
			r := int64(right[i]) - 2*int64(right[i-1]) + int64(right[i-2])
			sums[0] += absolute(l)
			sums[1] += absolute(r)
			sums[2] += absolute((l + r) >> 1)
			sums[3] += absolute(l - r)
		}
	}
	for i, sum := range sums {
		sums[i] = riceSize(2*sum, len(left), bestRice(2*sum, len(left), maxRice))
	}
	scores := [...]uint64{
		independent: sums[0] + sums[1], leftSide: sums[0] + sums[3], rightSide: sums[1] + sums[3], midSide: sums[2] + sums[3],
	}
	best := independent
	for mode, score := range scores {
		if score < scores[best] {
			best = stereoMode(mode)
		}
	}
	return best
}

// absolute returns the absolute value of a number.
func absolute(v int64) uint64 { return uint64(max(v, -v)) }

// removeZeros finds channels in which the last bits of all samples are zero, and removes these bits.
func (e *encoder) removeZeros() {
	for i := range e.channels {
		c := &e.channels[i]
		var all int64
		if c.size > 32 {
			all = usedBits(e.side)
		} else {
			all = usedBits(c.samples)
		}
		if all == 0 || all&1 != 0 {
			return // The C version does not examine the other channels.
		}
		c.zeros = bits.TrailingZeros64(uint64(all))
		if c.size > 32 {
			for i, v := range e.side {
				c.samples[i] = int32(v >> c.zeros)
			}
		} else {
			for i := range c.samples {
				c.samples[i] >>= c.zeros
			}
		}
		if c.size -= c.zeros; c.size <= 17 {
			c.longRice = false
		}
	}
}

// usedBits returns a number that has a one for each bit that is one in a sample. It stops when the last bit is a one.
//
// Parameters:
//   - samples: the samples.
func usedBits[T int32 | int64](samples []T) int64 {
	var all T
	for _, v := range samples {
		if all |= v; all&1 != 0 {
			break
		}
	}
	return int64(all)
}

// encodeChannels selects the coding of each channel. The result is the size of the frame in bytes.
func (e *encoder) encodeChannels() int {
	const sync, checks = 32, 8 + 16
	count := uint64(sync + checks + 8*utf8Size(e.frames))
	if code, _ := blockCode(e.blockSize); code == 6 {
		count += 8
	} else if code == 7 {
		count += 16
	}
	if e.rateCode == 12 {
		count += 8
	} else if e.rateCode > 12 {
		count += 16
	}
	for i := range e.channels {
		e.encodeChannel(&e.channels[i])
		count += e.countBits(&e.channels[i])
	}
	return int((count + 7) / 8)
}

// utf8Size returns the number of bytes that [writeUTF8] writes.
//
// Parameters:
//   - v: the number.
func utf8Size(v uint32) int {
	if v < 0x80 {
		return 1
	}
	return (bits.Len32(v) + 3) / 5
}

// blockCode returns the code for the size of a block in a frame header, and the number after the header.
//
// Parameters:
//   - size: the number of samples.
func blockCode(size int) (code int, value uint32) {
	if i := slices.Index(blockSizes[:], size); i >= 0 {
		return i, 0
	}
	if size <= 256 {
		return 6, uint32(size - 1)
	}
	return 7, uint32(size - 1)
}

// writeHeader writes the header of a frame.
//
// Parameters:
//   - w: the writer. It must be empty.
func (e *encoder) writeHeader(w *bitio.Writer) {
	code, size := blockCode(e.blockSize)
	w.Bits(16, 0xFFF8)
	w.Bits(4, uint32(code))
	w.Bits(4, uint32(e.rateCode))
	if e.coding == independent {
		w.Bits(4, uint32(len(e.channels)-1))
	} else {
		w.Bits(4, uint32(e.coding)+maxChannels-1)
	}
	w.Bits(3, uint32(slices.Index(sampleSizes[:], e.sampleBits)))
	w.Bits(1, 0)
	writeUTF8(w, e.frames)
	if code == 6 {
		w.Bits(8, size)
	} else if code == 7 {
		w.Bits(16, size)
	}
	if e.rateCode == 12 {
		w.Bits(8, e.rateValue)
	} else if e.rateCode > 12 {
		w.Bits(16, e.rateValue)
	}
	w.Bits(8, crc.ATM8.Update(0, w.Bytes()))
}

// writeChannel writes the samples of a channel.
//
// Parameters:
//   - w: the writer.
//   - c: the channel.
func (e *encoder) writeChannel(w *bitio.Writer, c *channel) {
	w.Bits(1, 0)
	w.Bits(6, uint32(c.code()))
	w.Flag(c.zeros > 0)
	if c.zeros > 0 {
		w.Golomb(uint32(c.zeros-1), 0)
	}
	plain := c.order // The number of samples that have no compression.
	switch c.kind {
	case constant:
		plain = 1
	case verbatim:
		plain = e.blockSize
	}
	if c.size == 33 {
		for _, v := range e.side[:plain] {
			w.Bits64(33, uint64(v))
		}
	} else {
		for _, v := range c.samples[:plain] {
			w.Bits(c.size, uint32(v))
		}
	}
	if c.kind == constant || c.kind == verbatim {
		return
	}
	if c.kind == filtered {
		w.Bits(4, uint32(e.precision-1))
		w.Bits(5, uint32(c.shift))
		for _, v := range c.filter[:c.order] {
			w.Bits(e.precision, uint32(v))
		}
	}
	w.Bits(2, uint32(c.riceBits()-4))
	w.Bits(4, uint32(c.rice.order))
	for k, part := range c.partitions(e.blockSize) {
		w.Bits(c.riceBits(), uint32(k))
		for _, v := range part {
			w.Golomb(bitio.Zigzag(v), k)
		}
	}
}
