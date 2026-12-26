// ATRAC9 decoder
//
// Copyright (c) 2018 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/atrac9dec.c in FFmpeg 9.1.

// Package atrac9 contains the decoder for ATRAC9, an audio codec for games.
//
// A packet has one frame or four frames. A frame has a block for each pair of channels or for each single channel. The scale
// factors give the size of the coefficients and also the number of their bits. The decoder can calculate the highest frequencies
// from the lower ones.
package atrac9

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	mostSamples = 256
	mostGroups  = 30
	fastRates   = 8 // The first index of the sample rates that use simpler data.
	coarseBits  = 15
)

const id = avcodec.ID("atrac9")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(id), LongName: "ATRAC9 (Adaptive TRansform Acoustic Coding 9)", ChannelsFromData: true, New: newDecoder,
	})
}

// vectorKind describes the codes for a type of coefficients.
type vectorKind struct {
	codes  int
	values int // The number of coefficients in a code.
	bits   int // The number of bits for each coefficient in the symbol.
}

// books contains all codes.
type books struct {
	scales       [7]*bitio.VLC // The index is the number of bits.
	signedScales [6]*bitio.VLC
	coefficients [2][8][4]*bitio.VLC // Refer to vectorKinds.
}

// getBooks returns the codes. The first call makes the tables, because most programs do not need them.
var getBooks = sync.OnceValue(func() (b *books) {
	b = new(books)
	codes := scaleCodes[:]
	for size := 1; size < len(b.scales); size++ {
		b.scales[size] = nextBook(&codes, 1<<size, 0)
	}
	codes = signedScaleCodes[:]
	for i, count := range [...]int{3, 7, 15, 32} {
		b.signedScales[2+i] = nextBook(&codes, count, -16)
	}
	codes = coefficientCodes[:]
	for i := range vectorKinds {
		for k := range vectorKinds[i] {
			for n, kind := range vectorKinds[i][k] {
				if kind.codes > 0 {
					b.coefficients[i][k][n] = nextBook(&codes, kind.codes, 0)
				}
			}
		}
	}
	return b
})

// nextBook makes the table for some codes in ascending order.
//
// Parameters:
//   - codes: the symbols and the lengths. The function removes the codes that it uses.
//   - count: the number of codes.
//   - offset: the number to add to each symbol.
func nextBook(codes *[][2]uint8, count int, offset int32) *bitio.VLC {
	lengths, symbols := make([]int8, count), make([]uint8, count)
	for i, c := range (*codes)[:count] {
		symbols[i], lengths[i] = c[0], int8(c[1])
	}
	*codes = (*codes)[count:]
	list := bitio.CodesFromLengths(lengths, symbols)
	for i := range list {
		list[i].Symbol += offset
	}
	return bitio.MustVLC(9, list)
}

// layout describes the channels of a stream.
type layout struct {
	mask   uint64
	blocks []int // The number of channels in each block, or lowBlock.
}

// lowBlock is a block with one channel for the lowest frequencies.
const lowBlock = 0

var layouts = [6]layout{
	{0x4, []int{1}},
	{0x3, []int{1, 1}},
	{0x3, []int{2}},
	{0x60f, []int{2, 1, lowBlock, 2}},
	{0x63f, []int{2, 1, lowBlock, 2, 2}},
	{0x33, []int{2, 2}},
}

// channel contains the state of a channel.
type channel struct {
	extension     int    // The mode of the extension.
	extensionData [4]int // The values for the extension.
	groups        int    // The number of groups that have coefficients.
	scales        [mostGroups + 1]int
	lastScales    [mostGroups + 1]int
	coarse, fine  [mostGroups]int // The number of bits of the coefficients. There is a sign bit in addition.
	otherSet      [mostGroups]int // It is 1 if the group uses the second set of codes.
	coefficients  [mostSamples]float32
	last          [mostSamples / 2]float32 // The end of the last transform.
}

// block decodes one channel or two channels.
type block struct {
	isLow    bool
	channels []channel

	isValid       bool // There was a header.
	bands         int
	groups        int // The number of groups that have coefficients.
	scaleGroups   int // The number of groups that have scale factors.
	lastGroups    int // The value of scaleGroups for the last frame.
	stereoGroup   int // The first group in which both channels share the coefficients.
	hasExtension  bool
	extensionUsed bool // The data has values for the extension.

	slopeMode   int
	moreBits    int // The number of groups that have one more bit.
	slope       [mostGroups + 1]int
	baseChannel int // The channel that has the coefficients for both channels.
	signs       [mostGroups]float32
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	blockAlign int
	rate       int // The index of the sample rate.
	frameSize  int // The number of bytes in a frame.
	frames     int // The number of frames in a packet.
	samples    int // The number of samples in a frame.
	blocks     []block
	books      *books
	random     lfg.Generator
	transform  *tx.Transform[float32]
	window     []float32
	inverted   [mostSamples]float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const headerSize, newestVersion, start = 12, 2, 0xfe
	if stream.BlockAlign <= 0 || len(stream.Extradata) != headerSize {
		return nil, fmt.Errorf("ATRAC9 with a header of %d bytes: %w", len(stream.Extradata), avutil.ErrInvalidData)
	}
	if version := int32(binary.LittleEndian.Uint32(stream.Extradata)); version > newestVersion {
		return nil, fmt.Errorf("ATRAC9 version %d: %w", version, avutil.ErrInvalidData)
	}
	r := bitio.NewReader(stream.Extradata[4:])
	mark, rate, number, isWrong := r.Bits(8), int(r.Bits(4)), int(r.Bits(3)), r.Flag()
	size, frames := int(r.Bits(11))+1, r.Bits(2)
	if mark != start || number >= len(layouts) || isWrong || frames&1 != 0 {
		return nil, fmt.Errorf("ATRAC9 with the header %x: %w", stream.Extradata, avutil.ErrInvalidData)
	}
	d := &decoder{
		Base:       audiodec.NewBase(stream, avutil.SampleFloatPlanar),
		blockAlign: stream.BlockAlign, rate: rate, frameSize: size, frames: 1 << frames, samples: 1 << frameSizes[rate],
		books: getBooks(), random: lfg.New(0xfbadf00d),
	}
	d.Stream.Layout, d.Stream.SampleRate = avutil.LayoutFromMask(layouts[number].mask), sampleRates[rate]
	for _, channels := range layouts[number].blocks {
		d.blocks = append(d.blocks, block{isLow: channels == lowBlock, channels: make([]channel, max(channels, 1))})
	}
	d.window = make([]float32, d.samples)
	for i := range d.window {
		rising, falling := windowSlope(float32(i)+0.5, d.samples), windowSlope(float32(d.samples-i)-0.5, d.samples)
		d.window[i] = rising / (float32(rising*rising) + float32(falling*falling))
	}
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, d.samples, true, 1.0/32768, 0)
	return d, err
}

// windowSlope calculates a value of a Hann window.
//
// Parameters:
//   - position: the position in the slope.
//   - size: the number of samples in the slope.
func windowSlope(position float32, size int) float32 {
	angle := float32(float64(float64(float32(position/float32(size)))*math.Pi) - math.Pi/2)
	return float32(libm.Sin32(angle)*0.5) + 0.5
}

// Flush removes the state after a change of the position in the stream.
func (d *decoder) Flush() {
	for i := range d.blocks {
		for k := range d.blocks[i].channels {
			clear(d.blocks[i].channels[k].last[:])
		}
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *decoder) packet(data []byte) (int, error) {
	frames := min(len(data)/d.frameSize, d.frames)
	if frames == 0 {
		return 0, audiodec.ErrPacket
	}
	planes := audiodec.Planes[float32](d.NewFrame(frames * d.samples))
	r := bitio.NewReader(data)
	for i := range frames {
		first := 0
		for k := range d.blocks {
			b := &d.blocks[k]
			if !d.readBlock(b, &r) {
				d.Discard()
				return 0, audiodec.ErrPacket
			}
			for n := range b.channels {
				d.synthesize(planes[first+n][i*d.samples:][:d.samples], &b.channels[n])
			}
			first += len(b.channels)
			r.Align()
		}
	}
	if frames < d.frames {
		return min(r.Position()/8, len(data)), nil
	}
	return min(d.blockAlign, len(data)), nil
}

// synthesize calculates the samples of a channel.
//
// Parameters:
//   - dst: the samples.
//   - c: the channel.
func (d *decoder) synthesize(dst []float32, c *channel) {
	half := d.samples / 2
	d.transform.Real(d.inverted[:d.samples], c.coefficients[:d.samples], 1)
	audiodsp.Overlap.Best(dst, c.last[:half], d.inverted[:half], d.window)
	copy(c.last[:half], d.inverted[half:])
}

// readBlock calculates the coefficients of a block. The result is false if the data is not correct.
//
// Parameters:
//   - b: the block.
//   - r: the data.
func (d *decoder) readBlock(b *block, r *bitio.Reader) bool {
	isFirst, hasHeader := !r.Flag(), !r.Flag()
	if b.isLow {
		d.readLowBlock(b, r, hasHeader)
		return true
	}
	if isFirst && !hasHeader || hasHeader && !d.readHeader(b, r) || !b.isValid || !b.readSlope(r) {
		return false
	}
	b.baseChannel = 0
	isStereo := len(b.channels) == 2
	if isStereo {
		b.readStereo(r)
	}
	if !b.readExtension(r) {
		return false
	}
	for i := range b.channels {
		c := &b.channels[i]
		if c.groups = b.stereoGroup; i == b.baseChannel {
			c.groups = b.groups
		}
		if !d.readScales(b, i, r, isFirst) {
			return false
		}
		b.calculateSizes(c)
		if d.rate < fastRates {
			c.chooseBooks()
		}
		d.readCoefficients(c, r)
	}
	b.lastGroups = b.scaleGroups

	if isStereo {
		src, dst := &b.channels[b.baseChannel].coefficients, &b.channels[1-b.baseChannel].coefficients
		for i := b.stereoGroup; i < b.groups; i++ {
			for k := groupStarts[i]; k < groupStarts[i+1]; k++ {
				dst[k] = b.signs[i] * src[k]
			}
		}
	}
	for i := range b.channels {
		c := &b.channels[i]
		c.applyScales(b.groups)
		if b.hasExtension && b.extensionUsed {
			d.extend(c, b.groups)
		}
	}
	return true
}

// readLowBlock reads the coefficients of the lowest frequencies.
//
// Parameters:
//   - b: the block.
//   - r: the data.
//   - isShort: the coefficients have a small number of bits.
func (d *decoder) readLowBlock(b *block, r *bitio.Reader, isShort bool) {
	const groups = 2
	c, size := &b.channels[0], 8
	if isShort {
		size = 4
	}
	for i := range groups {
		c.scales[i] = int(r.Bits(5))
	}
	for i := range c.coefficients[:groupStarts[groups]] {
		// FFmpeg adds the more accurate part, which is always zero here.
		c.coefficients[i] = float32(r.Bits(size+1)) * coarseSteps[size]
	}
	c.applyScales(groups)
}

// readHeader reads the values that some blocks can share. The result is false if a value is not possible.
//
// Parameters:
//   - b: the block.
//   - r: the data.
func (d *decoder) readHeader(b *block, r *bitio.Reader) bool {
	least := 3
	if d.rate >= fastRates {
		least = 1
	}
	b.isValid = false
	b.bands = int(r.Bits(4)) + least
	if b.bands > int(mostBands[d.rate]) {
		return false
	}
	b.groups = int(bandGroups[b.bands])
	b.scaleGroups, b.stereoGroup = b.groups, b.groups
	if len(b.channels) == 2 {
		band := int(r.Bits(4)) + least
		if band > b.bands {
			return false
		}
		b.stereoGroup = int(bandGroups[band])
	}
	if b.hasExtension = r.Flag(); b.hasExtension {
		band := int(r.Bits(4)) + least
		if band < b.bands {
			return false
		}
		b.scaleGroups = int(bandGroups[band])
	}
	b.isValid = true
	return true
}

// readSlope reads how the number of bits decreases from the lowest group to the highest one. The result is false if a value is not
// possible.
//
// Parameters:
//   - r: the data.
func (b *block) readSlope(r *bitio.Reader) bool {
	start, end, first, last := 0, mostGroups+1, 0, 31
	if b.slopeMode = int(r.Bits(2)); b.slopeMode != 0 {
		start, first = int(r.Bits(5)), int(r.Bits(5))
	} else {
		start, end = int(r.Bits(6)), int(r.Bits(6))+1
		first, last = int(r.Bits(5)), int(r.Bits(5))
	}
	b.moreBits = int(r.Bits(4))
	if start >= end || end > mostGroups+1 || b.moreBits > b.groups {
		return false
	}
	for i := range b.groups + 1 {
		if b.slope[i] = first; i >= start {
			b.slope[i] = last
		}
	}
	difference, sign := last-first, 1
	if difference < 0 {
		difference, sign = -difference, -1
	}
	scale, size := float32(difference-1)/31, end-start
	for i := range size {
		step := int(scale * float32(slopeShape[i*len(slopeShape)/size]))
		b.slope[start+i] = first + sign + sign*step
	}
	return true
}

// readStereo reads the sign of the shared coefficients in the second channel.
//
// Parameters:
//   - r: the data.
func (b *block) readStereo(r *bitio.Reader) {
	b.baseChannel = int(r.Bit())
	if !r.Flag() {
		for i := range b.signs {
			b.signs[i] = 1
		}
		return
	}
	for i := b.stereoGroup; i < b.groups; i++ {
		if b.signs[i] = 1; r.Flag() {
			b.signs[i] = -1
		}
	}
}

// extensionStart is the least number of groups with coefficients in a block with an extension.
const extensionStart = 13

// readExtension reads the values for the highest frequencies. The result is false if there can be no extension.
//
// Parameters:
//   - r: the data.
func (b *block) readExtension(r *bitio.Reader) bool {
	const standardMode = 4
	kind := 0
	// readMode reads the mode of a channel.
	readMode := func(c *channel) {
		if c.extension = int(r.Bits(2)); kind <= 2 {
			c.extension = standardMode
		}
	}
	if b.hasExtension {
		if b.groups < extensionStart || b.groups > 20 {
			return false
		}
		kind = int(extensionGroups[b.groups-extensionStart][2])
		if len(b.channels) == 2 {
			readMode(&b.channels[1])
		} else {
			r.Skip(1)
		}
	}
	b.extensionUsed = r.Flag()
	if !b.extensionUsed {
		return true
	}
	if !b.hasExtension {
		r.Skip(2)
		r.Skip(int(r.Bits(5)))
		return true
	}
	readMode(&b.channels[0])
	isNew := r.Bits(5) != 0
	for i := range b.channels {
		c := &b.channels[i]
		sizes := extensionSizes[c.extension][kind][:extensionCounts[c.extension][kind]]
		for k, size := range sizes {
			if isNew {
				c.extensionData[k] = int(r.Bits(int(size)))
			} else { // The last values can be too large for the present mode.
				c.extensionData[k] = min(c.extensionData[k], 1<<size-1)
			}
		}
	}
	return true
}

// readScales reads the scale factors of a channel. The result is false if a value is not possible.
//
// Parameters:
//   - b: the block.
//   - number: the number of the channel.
//   - r: the data.
//   - isFirst: this is the first block in a packet.
func (d *decoder) readScales(b *block, number int, r *bitio.Reader, isFirst bool) bool {
	const (
		curve        = iota // The difference to a usual curve.
		fixed               // Each scale factor has the same number of bits.
		relative            // The difference to the last frame, or to the first channel.
		relativeRise        // The same as relative, but the difference also has a slope.
		relativeLast        // The difference to the last frame.
	)
	c := &b.channels[number]
	mode := int(r.Bits(2))
	base, baseCount := &c.lastScales, b.lastGroups
	if number > 0 {
		mode = [4]int{curve, relative, relativeRise, relativeLast}[mode]
		if mode != relativeLast {
			base, baseCount = &b.channels[0].scales, b.scaleGroups
		}
	}
	if isFirst && (mode == relativeLast || mode == relativeRise && number == 0) {
		return false
	}
	c.scales = [mostGroups + 1]int{}
	scales, shared := c.scales[:b.scaleGroups], min(b.scaleGroups, baseCount)
	switch mode {
	case curve:
		weights, offset, size := &scaleWeights[r.Bits(3)], int(r.Bits(5)), int(r.Bits(2))+3
		d.readDifferences(scales, size, r)
		for i := range scales {
			scales[i] += offset - int(weights[i])
		}
	case fixed:
		size, offset := int(r.Bits(2))+2, 0
		if size < 5 {
			offset = int(r.Bits(5))
		}
		for i := range scales {
			scales[i] = offset + int(r.Bits(size))
		}
	case relativeRise:
		offset, size := int(r.Bits(5))-16, int(r.Bits(2))+1
		// The first value is there also if there are no shared groups.
		d.readDifferences(c.scales[:max(shared, 1)], size, r)
		for i := range scales[:shared] {
			scales[i] += offset + base[i]
		}
		readRest(scales[shared:], r)
	default:
		book := d.books.signedScales[int(r.Bits(2))+2]
		for i := range scales[:shared] {
			scales[i] = base[i] + int(r.VLC(book))
		}
		readRest(scales[shared:], r)
	}
	for _, v := range scales {
		if v < 0 || v > 31 {
			return false
		}
	}
	c.lastScales = c.scales
	return true
}

// readRest reads scale factors that do not have a difference to other ones.
//
// Parameters:
//   - scales: the scale factors.
//   - r: the data.
func readRest(scales []int, r *bitio.Reader) {
	for i := range scales {
		scales[i] = int(r.Bits(5))
	}
}

// readDifferences reads numbers that have a difference to the last number.
//
// Parameters:
//   - dst: the numbers. There is one or more.
//   - size: the number of bits of a number.
//   - r: the data.
func (d *decoder) readDifferences(dst []int, size int, r *bitio.Reader) {
	book, mask := d.books.scales[size], 1<<size-1
	dst[0] = int(r.Bits(size))
	for i := 1; i < len(dst); i++ {
		dst[i] = (dst[i-1] + int(r.VLC(book))) & mask
	}
}

// calculateSizes calculates the number of bits of the coefficients in each group.
//
// Parameters:
//   - c: the channel.
func (b *block) calculateSizes(c *channel) {
	const mostMask, mostFine = 5, 15
	// A large difference between two groups gives more bits to the group with the larger scale factor.
	var more [mostGroups]int
	for i := 1; i < b.groups; i++ {
		difference := c.scales[i] - c.scales[i-1]
		if difference > 1 {
			more[i] += min(difference-1, mostMask)
		} else if difference < -1 {
			more[i-1] += min(-difference-1, mostMask)
		}
	}
	for i := range b.groups {
		size := c.scales[i] - b.slope[i]
		if b.slopeMode != 0 {
			size += more[i]
		}
		if size > 0 {
			switch b.slopeMode {
			case 1:
				size >>= 1
			case 2:
				size = 3 * size >> 3
			case 3:
				size >>= 2
			}
		}
		size = max(size, 1)
		if i < b.moreBits {
			size++
		}
		c.coarse[i], c.fine[i] = min(size, coarseBits), min(max(size-coarseBits, 0), mostFine)
	}
}

// chooseBooks finds the groups that have a larger scale factor than the groups near them. They use the second set of codes.
func (c *channel) chooseBooks() {
	const firstGroup, wideGroup = 8, 12
	c.otherSet = [mostGroups]int{}
	if c.groups <= 1 {
		return
	}
	scales := c.scales
	scales[c.groups] = scales[c.groups-1]
	average := 0
	if c.groups > wideGroup {
		for _, v := range scales[:wideGroup] {
			average += v
		}
		average = (average + wideGroup/2) / wideGroup
	}
	for i := firstGroup; i < c.groups; i++ {
		last, now, next := scales[i-1], scales[i], scales[i+1]
		rise := now - min(last, next)
		least := average
		if groupStarts[i+1]-groupStarts[i] == 16 {
			least--
		}
		if rise >= 3 || 2*now-last-next >= 3 || i >= wideGroup && rise >= 2 && now >= least {
			c.otherSet[i] = 1
		}
	}
}

// readCoefficients reads the coefficients of a channel.
//
// Parameters:
//   - c: the channel.
//   - r: the data.
func (d *decoder) readCoefficients(c *channel, r *bitio.Reader) {
	largestCode := 7
	if d.rate >= fastRates {
		largestCode = 1
	}
	for i := range c.groups {
		dst := c.coefficients[groupStarts[i]:groupStarts[i+1]]
		size, step := c.coarse[i]+1, coarseSteps[c.coarse[i]]
		if size > largestCode {
			for k := range dst {
				dst[k] = float32(r.Signed(size)) * step
			}
			continue
		}
		set, number := c.otherSet[i], groupBooks[i]
		kind, book := &vectorKinds[set][size][number], d.books.coefficients[set][size][number]
		shift := 32 - kind.bits
		for ; len(dst) > 0; dst = dst[kind.values:] {
			symbol := r.VLC(book)
			for k := range dst[:kind.values] {
				dst[k] = float32(symbol<<shift>>shift) * step
				symbol >>= kind.bits
			}
		}
	}
	for i, size := range c.fine[:c.groups] {
		if size == 0 {
			continue
		}
		for k := groupStarts[i]; k < groupStarts[i+1]; k++ {
			c.coefficients[k] += float32(float32(r.Signed(size+1)) * fineSteps[size])
		}
	}
	clear(c.coefficients[groupStarts[c.groups]:])
}

// applyScales multiplies the coefficients by the scale factors.
//
// Parameters:
//   - groups: the number of groups.
func (c *channel) applyScales(groups int) {
	for i, scale := range c.scales[:groups] {
		factor := scaleFactors[scale]
		for k := groupStarts[i]; k < groupStarts[i+1]; k++ {
			c.coefficients[k] *= factor
		}
	}
}

// extend calculates the highest frequencies.
//
// Parameters:
//   - c: the channel.
//   - groups: the number of groups that have coefficients.
func (d *decoder) extend(c *channel, groups int) {
	const (
		withNoise     = iota // The last group is noise. The other groups have factors from the data.
		onlyNoise            // All groups are noise. They have scale factors.
		twoFactors           // The first and the second part have a factor.
		slope                // The factors decrease with the frequency.
		withOneFactor        // One factor is for all parts.
	)
	row := extensionGroups[groups-extensionStart]
	parts := [4]int{groups, int(row[0]), int(row[1]), max(int(row[1]), 22)}
	var starts [4]int
	for i, group := range parts {
		starts[i] = groupStarts[group]
	}
	all := c.coefficients[:]
	for i, start := range starts[:3] { // Each part is a mirror image of the coefficients below it.
		for k := range starts[i+1] - start {
			all[start+k] = all[start-k-1]
		}
	}
	last, data := parts[3], &c.extensionData
	switch c.extension {
	case withNoise:
		var factors [6]float32
		indexes := [5]int{data[0], data[0], data[1], data[2], data[3]}
		count := 5
		if row[2] == 5 {
			indexes, count = [5]int{data[0], data[1], data[1]}, 3
		}
		for i, index := range indexes[:count] {
			factors[i] = extensionScales0[row[2]-3][i][index]
		}
		factors[last-groups-1] = scaleFactors[c.scales[groups]]
		d.addNoise(all[groupStarts[last-1]:starts[3]])
		for i, factor := range factors[:last-groups] {
			scale(all[groupStarts[groups+i]:groupStarts[groups+i+1]], factor)
		}
	case onlyNoise:
		d.addNoise(all[starts[0]:starts[3]])
		for i := groups; i < last; i++ {
			scale(all[groupStarts[i]:groupStarts[i+1]], scaleFactors[c.scales[i]])
		}
	case twoFactors:
		scale(all[starts[0]:starts[1]], extensionScales2[data[0]])
		scale(all[starts[1]:starts[2]], extensionScales2[data[1]])
	case slope:
		factor := extensionScales3[data[0]][0]
		rate := libm.Pow64To32(2, float64(extensionScales3[data[1]][1]))
		for i := starts[0]; i < starts[3]; i++ {
			factor *= rate
			all[i] *= factor
		}
	case withOneFactor:
		factor := extensionScales4[data[0]]
		for i, part := range [3]float32{0.7079468, 0.5011902, 0.3548279} {
			scale(all[starts[i]:starts[i+1]], part*factor)
		}
	}
}

// scale multiplies coefficients by a factor.
//
// Parameters:
//   - coefficients: the coefficients.
//   - factor: the factor.
func scale(coefficients []float32, factor float32) {
	for i := range coefficients {
		coefficients[i] *= factor
	}
}

// addNoise replaces the coefficients with noise. The largest value is 1 or -1.
//
// Parameters:
//   - dst: the coefficients.
func (d *decoder) addNoise(dst []float32) {
	most := float32(0)
	for pair := range slices.Chunk(dst, 2) {
		first, second := d.random.Gaussian()
		pair[0], pair[1] = float32(first), float32(second)
		most = float32(max(math.Abs(first), math.Abs(second), float64(most)))
	}
	for i := range dst {
		dst[i] /= most
	}
}
