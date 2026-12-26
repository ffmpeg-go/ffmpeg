// MPEG-4 ALS decoder
// Copyright (c) 2009 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/alsdec.c in FFmpeg 9.1.

// Package als contains the decoder for MPEG-4 Audio Lossless Coding (ALS).
package als

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	signature    = 'A'<<24 | 'L'<<16 | 'S'<<8
	leastConfig  = 30 * 8 // The minimum number of bits in the configuration.
	mostOrder    = 1023
	mostChannels = 512
	mostBlocks   = 32
	noSize       = math.MaxUint32 // A size in the configuration that is not known.
	sizeInFrames = 1              // The value of config.sizes if some frames contain the size of a group of frames.
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "als", ID: "mp4als", LongName: "MPEG-4 Audio Lossless Coding (ALS)", Options: []string{"max_order"},
		ChannelsFromData: true, New: newDecoder,
	})
}

// config is the configuration of the stream.
type config struct {
	total          int64 // The number of samples for each channel in the stream, or noSize.
	depth          int   // The number of bits in a sample.
	frameSize      int   // The number of samples for each channel in a frame.
	distance       int   // The number of frames from one frame that does not use old samples to the next, or zero if there are none.
	sizes          int   // Where the sizes of the groups of frames are.
	table          int   // The number of the table for the reflection coefficients.
	order          int   // The maximum order of the predictors.
	blockSwitching int   // Larger numbers permit smaller blocks. Zero means one block in each frame.
	positions      []int // The position in the stream for each output channel, or nil if they are in the usual order.

	isFloat      bool
	isAdaptive   bool // Each block has its own order.
	hasLongTerm  bool // There is a long-term predictor.
	gilbertMoore bool // The residual has Gilbert-Moore codes.
	hasParts     bool // A block can have parts with different codes.
	isJoint      bool // A pair of channels can have the difference between them.
	isLinked     bool // Each channel can depend on all the other channels.
}

// decoder is the decoder for ALS.
type decoder struct {
	audiodec.Base
	config
	frameNumber int64
	size        int     // The number of samples for each channel in this frame.
	blocks      []block // The state of a block of each channel, or of each channel of a pair.
	blockCount  int     // The number of blocks in the last frame.
	hasSamples  bool    // The decoder has samples of a channel of this frame.
	lagBits     int     // The number of bits for the lag of a long-term predictor.

	// samples contains the samples of all channels. For each channel, there are the last samples of the frame before and then
	// the samples of this frame.
	samples  []int32
	previous []int32 // A copy of old samples that a block changed.
	taps     []int32 // The coefficients of the present predictor. The last one is for the previous sample.
	links    [][]link
	isDone   []bool // The channels whose links the decoder already used.
	float    floating
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the option max_order is the maximum order of the predictors.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16)}
	if err := d.readConfig(stream.Extradata, options.Int("max_order", mostOrder, 0, mostOrder)); err != nil {
		return nil, err
	}
	d.Stream.BitsPerRawSample = d.depth
	if d.depth > 16 {
		d.Stream.SampleFormat = avutil.SampleS32
	}
	d.lagBits = 8
	if d.Stream.SampleRate >= 96000 {
		d.lagBits++
	}
	if d.Stream.SampleRate >= 192000 {
		d.lagBits++
	}
	channels := d.Channels()
	d.blocks = make([]block, 2)
	if d.isLinked {
		d.blocks = make([]block, max(channels, 2))
		d.links, d.isDone = make([][]link, channels), make([]bool, channels)
	}
	for i := range d.blocks {
		d.blocks[i].reflections, d.blocks[i].taps = make([]int32, d.order), make([]int32, d.order)
	}
	if d.isFloat {
		d.Stream.SampleFormat, d.Stream.BitsPerRawSample = avutil.SampleFloat, 32
		d.float = newFloating(channels, d.frameSize)
	}
	d.samples = make([]int32, channels*(d.order+d.frameSize))
	d.previous, d.taps = make([]int32, d.order), make([]int32, d.order)
	return d, nil
}

// readConfig reads the configuration.
//
// Parameters:
//   - data: the configuration for MPEG-4 audio, which contains the configuration for ALS.
//   - mostOrder: the maximum order that the user permits.
func (d *decoder) readConfig(data []byte, mostOrder int) error {
	common, err := mpeg4audio.Parse(data, true)
	if err != nil {
		return err
	}
	r := bitio.NewReader(data)
	if r.Skip(common.Size); r.Left() < leastConfig {
		return audiodec.ErrHeader
	}
	id := r.Bits(32)
	r.Skip(32)
	d.total = int64(r.Bits(32))
	d.Stream.SampleRate = common.SampleRate
	if d.Channels() != common.Channels {
		d.Stream.Layout = avutil.ChannelLayout{Channels: common.Channels}
	}
	r.Skip(16 + 3)
	depth := int(r.Bits(3))
	d.isFloat = r.Flag()
	r.Skip(1) // The order of the bytes for the checksum.
	d.frameSize = int(r.Bits(16)) + 1
	d.distance = int(r.Bits(8))
	d.sizes = int(r.Bits(2))
	d.isAdaptive = r.Flag()
	d.table = int(r.Bits(2))
	d.hasLongTerm = r.Flag()
	d.order = int(r.Bits(10))
	d.blockSwitching = int(r.Bits(2))
	d.gilbertMoore, d.hasParts, d.isJoint, d.isLinked = r.Flag(), r.Flag(), r.Flag(), r.Flag()
	hasLayout, hasPositions, hasChecksum, isRecursive := r.Flag(), r.Flag(), r.Flag(), r.Flag()
	r.Skip(5 + 1)
	if d.order > mostOrder || id != signature || d.Channels() == 0 {
		return audiodec.ErrHeader
	}
	if d.Channels() > mostChannels {
		return audiodec.ErrChannels
	}
	if hasLayout {
		r.Skip(16)
	}
	if hasPositions && d.Channels() > 1 {
		if err := d.readPositions(&r); err != nil {
			return err
		}
	}
	if err := skipFile(&r, hasChecksum); err != nil {
		return err
	}
	if isRecursive {
		return fmt.Errorf("%w: the RLS-LMS predictor of ALS", avutil.ErrUnsupported)
	}
	if d.depth = (depth + 1) * 8; d.depth > 32 && !d.isFloat {
		return audiodec.ErrHeader
	}
	return nil
}

// readPositions reads the positions of the channels.
//
// Parameters:
//   - r: the configuration.
func (d *decoder) readPositions(r *bitio.Reader) error {
	channels := d.Channels()
	size := bits.Len(uint(channels - 1))
	if r.Left() < channels*size+7 {
		return audiodec.ErrHeader
	}
	defer r.Align()
	positions, isUsed := make([]int, channels), make([]bool, channels)
	for i := range channels {
		position := int(r.Bits(size))
		if position >= channels || isUsed[position] {
			return nil // The usual order is the best guess.
		}
		positions[position], isUsed[position] = i, true
	}
	d.positions = positions
	return nil
}

// skipFile skips the bytes of the original file that are not samples, and the checksum.
//
// Parameters:
//   - r: the configuration.
//   - hasChecksum: the configuration has a checksum.
func skipFile(r *bitio.Reader, hasChecksum bool) error {
	if r.Left() < 64 {
		return audiodec.ErrHeader
	}
	size := 0
	for range 2 {
		if n := r.Bits(32); n != noSize {
			size += int(n) * 8
		}
	}
	if hasChecksum {
		size += 32
	}
	if r.Left() < size {
		return audiodec.ErrHeader
	}
	return nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.frameNumber = 0 }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame decodes a frame. If only a part of the data is correct, the frame has the correct channels.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) (used int, err error) {
	d.size, d.hasSamples = d.frameSize, false
	if rest := d.total - d.frameNumber*int64(d.frameSize); d.total != noSize && rest >= 0 {
		d.size = int(min(rest, int64(d.frameSize)))
	}
	r, isIndependent := bitio.NewReader(data), d.distance > 0 && d.frameNumber%int64(d.distance) == 0
	err = d.readFrame(&r, isIndependent)
	if !d.hasSamples {
		return 0, audiodec.ErrPacket
	}
	d.frameNumber++
	d.write(d.NewFrame(d.size))
	if err != nil {
		return len(data), nil
	}
	return (r.Position() + 7) / 8, nil
}

// write writes the samples to a frame.
//
// Parameters:
//   - f: the frame.
func (d *decoder) write(f *avutil.Frame) {
	channels, shift := d.Channels(), f.SampleFormat.Size()*8-d.Stream.BitsPerRawSample
	for c := range channels {
		source := c
		if d.positions != nil {
			source = d.positions[c]
		}
		samples := d.samples[d.start(source):][:d.size]
		if f.SampleFormat == avutil.SampleS16 {
			dst := avutil.View[int16](f.Data[0])
			for i, v := range samples {
				dst[i*channels+c] = int16(v << shift)
			}
			continue
		}
		dst := avutil.View[int32](f.Data[0])
		for i, v := range samples {
			dst[i*channels+c] = v << shift
		}
	}
}

// start returns the position of the first sample of a channel in this frame.
//
// Parameters:
//   - channel: the number of the channel.
func (d *decoder) start(channel int) int { return channel*(d.order+d.frameSize) + d.order }

// readFrame decodes the samples of a frame.
//
// Parameters:
//   - r: the packet.
//   - isIndependent: the frame does not use samples of the frame before.
func (d *decoder) readFrame(r *bitio.Reader, isIndependent bool) error {
	if d.sizes == sizeInFrames && isIndependent {
		r.Skip(32)
	}
	isLinked := d.isLinked
	if isLinked && d.isJoint {
		isLinked = !r.Flag()
		r.Align()
	}
	read := d.readPairs
	if isLinked {
		read = d.readLinked
	}
	if err := read(r, isIndependent); err != nil {
		return err
	}
	if d.isFloat {
		if err := d.readFloat(r, isIndependent); err != nil {
			return err
		}
	}
	if r.Left() < 0 {
		return audiodec.ErrPacket
	}
	return nil
}

// readPairs decodes channels that are independent, or pairs of channels.
//
// Parameters:
//   - r: the packet.
//   - isIndependent: refer to readFrame.
func (d *decoder) readPairs(r *bitio.Reader, isIndependent bool) error {
	channels := d.Channels()
	if left := r.Left(); left >= 0 && left < 7*channels*d.blockCount {
		return audiodec.ErrPacket
	}
	single := 0 // The number of channels before the next pair.
	if !d.isJoint {
		single = 1
	}
	for c := 0; c < channels; {
		sizes, areSeparate := d.readSizes(r)
		if d.isJoint && areSeparate {
			single = 2
		}
		if c == channels-1 || c&1 != 0 {
			single = 1
		}
		count := 2
		if single > 0 {
			count = 1
			single--
		}
		if err := d.readChannels(r, c, count, sizes, isIndependent); err != nil {
			return err
		}
		c += count
	}
	return nil
}

// readChannels decodes one channel or a pair of channels.
//
// Parameters:
//   - r: the packet.
//   - channel, count: the first channel and the number of channels.
//   - sizes: the sizes of the blocks.
//   - isIndependent: refer to readFrame.
func (d *decoder) readChannels(r *bitio.Reader, channel, count int, sizes []int, isIndependent bool) error {
	blocks, position := d.blocks[:count], 0
	for i, size := range sizes {
		for j := range blocks {
			blocks[j].start, blocks[j].size = d.start(channel+j)+position, size
			blocks[j].isIndependent = isIndependent && i == 0
			blocks[j].other = -1
		}
		if count == 2 {
			blocks[0].other, blocks[1].other = blocks[1].start, blocks[0].start
		}
		for j := range blocks {
			err := d.readBlock(r, &blocks[j])
			if r.Align(); err == nil {
				d.predict(&blocks[j])
				continue
			}
			rest := 0
			for _, size := range sizes[i:] {
				rest += size
			}
			for j := range blocks {
				clear(d.samples[blocks[j].start:][:rest])
			}
			return err
		}
		if count == 2 {
			first, second := d.samples[blocks[0].start:][:size], d.samples[blocks[1].start:][:size]
			switch {
			case blocks[0].isDifference:
				for k, v := range second {
					first[k] = v - first[k]
				}
			case blocks[1].isDifference:
				for k, v := range first {
					second[k] += v
				}
			}
		}
		position += size
	}
	for j := range count {
		d.keep(channel + j)
	}
	d.hasSamples = true
	return nil
}

// keep copies the last samples of a channel for the next frame.
//
// Parameters:
//   - channel: the number of the channel.
func (d *decoder) keep(channel int) {
	start := d.start(channel) - d.order
	copy(d.samples[start:start+d.order], d.samples[start+d.frameSize:])
}

// readSizes reads the sizes of the blocks of a channel. The channels of a pair can be separate.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readSizes(r *bitio.Reader) (sizes []int, areSeparate bool) {
	tree := uint32(0)
	if d.blockSwitching > 0 {
		size := 4 << d.blockSwitching
		tree = r.Bits(size) << (32 - size)
	}
	sizes = appendSizes(make([]int, 0, mostBlocks), tree, 0, d.frameSize)
	d.blockCount = len(sizes)
	if rest := d.size; rest != d.frameSize {
		// The last frame can have fewer samples than the blocks.
		for i, size := range sizes {
			if rest <= size {
				sizes[i] = rest
				sizes = sizes[:i+1]
				d.blockCount = i + 1
				break
			}
			rest -= size
		}
	}
	return sizes, tree>>31 != 0
}

// appendSizes finds the sizes of the blocks from a binary tree. A one divides a part of the frame into two parts.
//
// Parameters:
//   - sizes: the function adds the sizes to it.
//   - tree: the bits of the tree. The most significant bit is not a part of the tree.
//   - n: the number of the node.
//   - size: the number of samples in the part.
func appendSizes(sizes []int, tree uint32, n, size int) []int {
	if n >= 31 || tree<<n&(1<<30) == 0 {
		return append(sizes, size)
	}
	sizes = appendSizes(sizes, tree, 2*n+1, size/2)
	return appendSizes(sizes, tree, 2*n+2, size/2)
}
