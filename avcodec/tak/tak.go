// TAK decoder
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavcodec/takdec.c and libavcodec/takdsp.c in FFmpeg 9.1.

// Package tak contains the decoder and the parser for TAK (Tom's lossless Audio Kompressor).
package tak

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	mostSamples   = 1 << 14
	mostChannels  = 6
	mostTaps      = 256
	mostParts     = 8   // The maximum number of parts in a channel. Each part has its own predictor.
	mostSegments  = 128 // The maximum number of segments with different codes in a residual.
	shortFrame    = 16  // A frame with fewer samples is not compressed.
	mostCodes     = 50
	largestScale  = 29
	shortestMixed = 256 // The minimum number of samples for a filter between two channels.
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "tak", LongName: "TAK (Tom's lossless Audio Kompressor)", ChannelsFromData: true, New: newDecoder,
	})
}

// decoder is the decoder for TAK. Each channel has some parts with a linear predictor and a residual. Then a channel can depend on
// a different channel.
type decoder struct {
	audiodec.Base
	header   header
	samples  int // The number of samples for each channel.
	segment  int // The number of samples in a segment of the residual.
	partUnit int // The unit for the size of a part.
	channels [mostChannels]channel

	taps    [mostTaps]int16
	history [mostSamples + mostTaps]int16 // The input of the filters. It has 14 bits for each sample.
}

// channel is the state of a channel.
type channel struct {
	samples []int32
	order   int // The number of times that the decoder must integrate the samples at the end.
	shift   int // The number of low bits that are zero in all samples.
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleNone)}
	d.setRate(stream.SampleRate)
	for i := range d.channels {
		d.channels[i].samples = make([]int32, mostSamples)
	}
	return d, d.setDepth(stream.BitsPerCodedSample)
}

// setDepth sets the number of bits in a sample.
//
// Parameters:
//   - depth: the number of bits.
func (d *decoder) setDepth(depth int) error {
	switch d.Stream.BitsPerRawSample = depth; depth {
	case 8:
		d.Stream.SampleFormat = avutil.SampleU8Planar
	case 16:
		d.Stream.SampleFormat = avutil.SampleS16Planar
	case 24:
		d.Stream.SampleFormat = avutil.SampleS32Planar
	default:
		return fmt.Errorf("%w: %d bits per sample", audiodec.ErrHeader, depth)
	}
	return nil
}

// setRate sets the sample rate. The sizes of the parts depend on it.
//
// Parameters:
//   - rate: the number of samples for each second.
func (d *decoder) setRate(rate int) {
	d.Stream.SampleRate = rate
	unit := ((rate+511)>>9 + 3) &^ 3
	d.partUnit = unit * 2
	switch {
	case rate < 11025:
		d.segment = unit * 8
	case rate < 22050:
		d.segment = unit * 4
	case rate < 44100:
		d.segment = unit * 2
	default:
		d.segment = unit
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet, which has one frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) packet(data []byte) error {
	if len(data) < leastHeader {
		return audiodec.ErrPacket
	}
	r := bitio.NewLittleReader(data)
	if err := d.readHeader(&r); err != nil {
		return err
	}
	channels := d.channels[:d.Channels()]
	d.samples = d.header.samples()
	switch {
	case d.samples < shortFrame:
		for i := range channels {
			samples := channels[i].samples[:d.samples]
			for j := range samples {
				samples[j] = signed(&r, d.Stream.BitsPerRawSample)
			}
		}
	case d.header.Codec == Stereo:
		if err := d.readStereo(&r); err != nil {
			return err
		}
	default:
		if err := d.readMultichannel(&r); err != nil {
			return err
		}
	}
	f := d.NewFrame(d.samples)
	for i := range channels {
		samples := channels[i].samples[:d.samples]
		if d.samples >= shortFrame {
			channels[i].finish(samples)
		}
		switch f.SampleFormat {
		case avutil.SampleU8Planar:
			for j, v := range samples {
				f.Data[i][j] = uint8(v + 0x80)
			}
		case avutil.SampleS16Planar:
			dst := avutil.View[int16](f.Data[i])
			for j, v := range samples {
				dst[j] = int16(v)
			}
		default:
			dst := avutil.View[int32](f.Data[i])
			for j, v := range samples {
				dst[j] = v << 8
			}
		}
	}
	return nil
}

// readHeader reads the header of a frame and sets the format of the samples.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readHeader(r *bitio.LittleReader) error {
	h := &d.header
	if err := h.read(r); err != nil {
		return err
	}
	if h.Codec != Stereo && h.Codec != Multichannel {
		return fmt.Errorf("%w: TAK codec %d", avutil.ErrUnsupported, h.Codec)
	}
	if h.DataType != 0 || h.FrameSamples <= 0 {
		return audiodec.ErrHeader
	}
	if h.Codec == Stereo && h.Channels > 2 || h.Channels > mostChannels {
		return audiodec.ErrChannels
	}
	if err := d.setDepth(h.Depth); err != nil {
		return err
	}
	if h.SampleRate != d.Stream.SampleRate {
		d.setRate(h.SampleRate)
	}
	if d.Stream.Layout = avutil.LayoutFromMask(h.Layout); h.Layout == 0 {
		d.Stream.Layout = avutil.ChannelLayout{Channels: h.Channels}
	}
	return nil
}

// finish integrates the samples of a channel and adds the low bits.
//
// Parameters:
//   - samples: the samples of the frame.
func (c *channel) finish(samples []int32) {
	integrate(samples, c.order)
	if c.shift > 0 {
		for i := range samples {
			samples[i] <<= c.shift
		}
	}
}

// signed reads a signed number.
//
// Parameters:
//   - r: the packet.
//   - n: the number of bits.
func signed(r *bitio.LittleReader, n int) int32 {
	return int32(r.Bits(n)<<(32-n)) >> (32 - n)
}

// optional reads a number from 0 to 16. A zero has only one bit.
//
// Parameters:
//   - r: the packet.
func optional(r *bitio.LittleReader) int {
	if r.Flag() {
		return int(r.Bits(4)) + 1
	}
	return 0
}

// integrate is the opposite of a difference between samples.
//
// Parameters:
//   - samples: the function changes them.
//   - order: the number of times, from 0 to 3.
func integrate(samples []int32, order int) {
	if len(samples) < 2 || order == 0 {
		return
	}
	first, second := int32(0), int32(0) // The first and the second difference.
	v := samples[0]
	switch rest := samples[1:]; order {
	case 1:
		for i := range rest {
			v += rest[i]
			rest[i] = v
		}
	case 2:
		for i := range rest {
			first += rest[i]
			v += first
			rest[i] = v
		}
	case 3:
		// The first sample of the rest is the first difference, and the others are third differences.
		first = rest[0]
		v += first
		rest[0] = v
		for i := range rest[1:] {
			second += rest[1+i]
			first += second
			v += first
			rest[1+i] = v
		}
	}
}

// readStereo decodes a frame with one or two channels.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readStereo(r *bitio.LittleReader) error {
	channels := d.Channels()
	for i := range channels {
		if err := d.readChannel(r, &d.channels[i]); err != nil {
			return err
		}
	}
	if channels != 2 {
		return nil
	}
	if r.Flag() {
		r.Skip(6)
	}
	return d.mix(r, int(r.Bits(3)), &d.channels[0], &d.channels[1])
}

// link describes how a channel depends on a different channel.
type link struct {
	channel   int
	isLinked  bool
	isFirst   bool // The other channel comes before this one in the packet, and no link had it.
	other     int
	algorithm int
}

// readMultichannel decodes a frame with links between channels.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readMultichannel(r *bitio.LittleReader) error {
	links, err := d.readLinks(r)
	if err != nil {
		return err
	}
	for _, l := range links {
		if l.isFirst {
			if err := d.readChannel(r, &d.channels[l.other]); err != nil {
				return err
			}
		}
		if err := d.readChannel(r, &d.channels[l.channel]); err != nil {
			return err
		}
		if l.isLinked {
			if err := d.mix(r, l.algorithm, &d.channels[l.other], &d.channels[l.channel]); err != nil {
				return err
			}
		}
	}
	return nil
}

// readLinks reads the links between the channels. Each channel must be in the list one time.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readLinks(r *bitio.LittleReader) (links []link, err error) {
	channels := d.Channels()
	if !r.Flag() {
		for i := range channels {
			links = append(links, link{channel: i})
		}
		return links, nil
	}
	count, seen := int(r.Bits(4))+1, 0
	if count > channels {
		return nil, audiodec.ErrPacket
	}
	for range count {
		l := link{channel: int(r.Bits(4))}
		if l.channel >= channels || seen>>l.channel&1 != 0 {
			return nil, audiodec.ErrPacket
		}
		if l.isLinked = r.Flag(); l.isLinked {
			kind := r.Bits(2)
			l.isFirst, l.algorithm = kind == 1, [...]int{1, 3, 4, 6}[kind]
			l.other = int(r.Bits(4))
			isKnown := l.other == l.channel || seen>>l.other&1 != 0
			if !l.isFirst {
				isKnown = seen>>l.other&1 == 0
			}
			if l.other >= channels || isKnown {
				return nil, audiodec.ErrPacket
			}
			seen |= 1 << l.other
		}
		seen |= 1 << l.channel
		links = append(links, l)
	}
	if seen != 1<<channels-1 {
		return nil, fmt.Errorf("%w: a channel is missing", avutil.ErrUnsupported)
	}
	return links, nil
}

// readChannel reads the samples of a channel.
//
// Parameters:
//   - r: the packet.
//   - c: the channel.
func (d *decoder) readChannel(r *bitio.LittleReader, c *channel) error {
	depth := d.Stream.BitsPerRawSample
	if c.shift = optional(r); c.shift >= depth {
		return audiodec.ErrPacket
	}
	samples := c.samples[:d.samples]
	samples[0] = signed(r, depth-c.shift)
	c.order = int(r.Bits(2))
	parts := int(r.Bits(3)) + 1
	if parts > 1 && r.Left() < (parts-1)*6 {
		return audiodec.ErrPacket
	}
	var sizes [mostParts]int
	rest, last := d.samples-1, 0
	for i := range sizes[:parts-1] {
		position := int(r.Bits(6))
		sizes[i] = int(int16((position - last) * d.partUnit))
		if sizes[i] <= 0 {
			return audiodec.ErrPacket
		}
		rest -= sizes[i]
		last = position
	}
	if rest <= 0 {
		return audiodec.ErrPacket
	}
	sizes[parts-1] = rest
	start := 1
	for i, size := range sizes[:parts] {
		before := 0
		if i > 0 {
			before = sizes[i-1]
		}
		if err := d.readPart(r, samples[start-before:start+size], before); err != nil {
			return err
		}
		start += size
	}
	return nil
}

// tapCounts contains the numbers of coefficients that a predictor can have.
var tapCounts = [16]int{4, 8, 12, 16, 24, 32, 48, 64, 80, 96, 128, 160, 192, 224, 256, 0}

// readPart reads a part of a channel.
//
// Parameters:
//   - r: the packet.
//   - samples: the samples of the part before this one, and then the samples of this part.
//   - before: the number of samples in the part before this one.
func (d *decoder) readPart(r *bitio.LittleReader, samples []int32, before int) error {
	if !r.Flag() {
		return d.readResidual(r, samples[before:])
	}
	order := tapCounts[r.Bits(4)]
	if before > 0 && r.Flag() {
		// The predictor continues with the samples of the part before.
		if order > before {
			return audiodec.ErrPacket
		}
		samples = samples[before-order:]
	} else {
		samples = samples[before:]
		if order > len(samples) {
			return audiodec.ErrPacket
		}
		differences := int(r.Bits(2))
		if differences > 2 {
			return audiodec.ErrPacket
		}
		if err := d.readResidual(r, samples[:order]); err != nil {
			return err
		}
		integrate(samples[:order], differences)
	}
	shift := optional(r)
	precision, err := d.readTaps(r, order)
	if err != nil {
		return err
	}
	if err := d.readResidual(r, samples[order:]); err != nil {
		return err
	}
	history := d.history[:len(samples)]
	for i, v := range samples[:order] {
		history[i] = int16(v >> shift)
	}
	taps, round := d.taps[:order], int32(1)<<(precision-1)
	for i := order; i < len(samples); i++ {
		sum := round + audiodsp.Product16.Best(taps, history[i-order:])
		v := clip14(sum>>precision)<<shift - samples[i]
		samples[i], history[i] = v, int16(v>>shift)
	}
	return nil
}

// clip14 limits a number to the range of signed numbers with 14 bits.
//
// Parameters:
//   - v: the number.
func clip14(v int32) int32 { return min(max(v, -1<<13), 1<<13-1) }

// readTaps reads the coefficients of a predictor. It returns the number of their fraction bits.
//
// Parameters:
//   - r: the packet.
//   - order: the number of coefficients.
func (d *decoder) readTaps(r *bitio.LittleReader, order int) (precision int, err error) {
	size := int(r.Bits(1)) + 6
	precision = 10
	if r.Flag() {
		if precision -= int(r.Bits(3)) + 1; precision < 3 {
			return 0, audiodec.ErrPacket
		}
	}
	if r.Left() < 2*10+2*size {
		return 0, audiodec.ErrPacket
	}
	var reflections, taps [mostTaps]int32
	reflections[0], reflections[1] = signed(r, 10), signed(r, 10)
	reflections[2], reflections[3] = signed(r, size)<<(10-size), signed(r, size)<<(10-size)
	if order > 4 {
		most, n := size-int(r.Bits(1)), 0
		for i := 4; i < order; i++ {
			if i&3 == 0 {
				n = most - int(r.Bits(2))
			}
			reflections[i] = signed(r, n) << (10 - size)
		}
	}
	// This changes the reflection coefficients to the coefficients of the linear predictor.
	for i, k := range reflections[:order] {
		for a, b := 0, i-1; a <= b; a, b = a+1, b-1 {
			first, second := taps[a], taps[b]
			taps[b] = second + (k*first+256)>>9
			taps[a] = first + (k*second+256)>>9
		}
		taps[i] = k * 64
	}
	shift := 15 - precision
	for i, tap := range taps[:order] {
		d.taps[order-1-i] = int16(-((tap + 1<<(shift-1)) >> shift))
	}
	return precision, nil
}

// readResidual reads the residual of a part. It has one code, or the code changes after each segment.
//
// Parameters:
//   - r: the packet.
//   - residual: the function fills it.
func (d *decoder) readResidual(r *bitio.LittleReader, residual []int32) error {
	if !r.Flag() {
		return readCodes(r, int(r.Bits(6)), residual)
	}
	count, rest := len(residual)/d.segment, len(residual)%d.segment
	if rest < d.segment/2 {
		rest += d.segment // The last segment is longer.
	} else {
		count++
	}
	if count <= 1 || count > mostSegments {
		return audiodec.ErrPacket
	}
	var modes [mostSegments]int8
	mode := int(r.Bits(6))
	modes[0] = int8(mode)
	for i := range modes[1:count] {
		switch change := r.Unary(6); change {
		case 1:
			mode--
		case 2:
			mode++
		case 3, 4, 5:
			if r.Flag() {
				mode -= change - 1
			} else {
				mode += change - 1
			}
		case 6:
			mode = int(r.Bits(6))
		}
		modes[1+i] = int8(mode)
	}
	for i := 0; i < count; {
		first, size := i, 0
		for ; i < count && modes[i] == modes[first]; i++ {
			size += d.segment
		}
		if i == count {
			size = len(residual)
		}
		if err := readCodes(r, int(modes[first]), residual[:size]); err != nil {
			return err
		}
		residual = residual[size:]
	}
	return nil
}

// code describes the codes for a range of residual values.
type code struct {
	size    int // The number of bits in the shortest code.
	escape  uint32
	scale   uint32
	escape2 uint32
	bias    uint32
}

// codeOf returns the description of the codes for a mode. Each pair of modes is for numbers with one more bit.
//
// Parameters:
//   - mode: the number of the mode, from 1 to 50.
func codeOf(mode int) code {
	switch mode {
	case 1:
		return code{1, 1, 1, 3, 8}
	case 2:
		return code{2, 3, 1, 7, 6}
	case 3:
		return code{3, 5, 2, 14, 13}
	}
	size := (mode + 3) / 2
	if mode%2 == 0 {
		unit := uint32(3) << (size - 3)
		return code{size, unit, unit, 1<<size + unit*5/3, unit * 8}
	}
	unit := uint32(1) << (size - 2)
	return code{size, unit * 11 / 4, unit, 1<<size + unit*3, unit * 25 / 4}
}

// readCodes reads values with one type of code. Values that are not frequent have an escape.
//
// Parameters:
//   - r: the packet.
//   - mode: the type of the code. If it is zero, all values are zero.
//   - dst: the function fills it.
func readCodes(r *bitio.LittleReader, mode int, dst []int32) error {
	if mode == 0 {
		clear(dst)
		return nil
	}
	if mode < 0 || mode > mostCodes {
		return audiodec.ErrPacket
	}
	c, reader := codeOf(mode), *r
	for i := range dst {
		v := reader.Bits(c.size)
		if v >= c.escape && reader.Flag() {
			if v |= 1 << c.size; v < c.escape2 {
				v -= c.escape
			} else if count := reader.Unary(9); count < 9 {
				v += c.scale*uint32(count) - c.escape
			} else {
				size := int(reader.Bits(3))
				if size == 7 {
					if size += int(reader.Bits(5)); size > largestScale {
						return audiodec.ErrPacket
					}
				}
				if size > 0 {
					v += c.scale * (reader.Bits(size) + 1)
				}
				v += c.bias
			}
		}
		dst[i] = bitio.Unzigzag(v)
	}
	*r = reader
	return nil
}

// mix calculates the samples of a channel that depends on a different channel.
//
// Parameters:
//   - r: the packet.
//   - algorithm: how the channel depends on the other one.
//   - a, b: the channels.
func (d *decoder) mix(r *bitio.LittleReader, algorithm int, a, b *channel) error {
	// The first sample has no difference.
	first, second := a.samples[1:d.samples], b.samples[1:d.samples]
	switch algorithm {
	case 1:
		for i, v := range first {
			second[i] += v
		}
	case 2:
		for i, v := range second {
			first[i] = v - first[i]
		}
	case 3:
		for i, v := range second {
			first[i] -= v >> 1
			second[i] = first[i] + v
		}
	case 4:
		mixScaled(r, second, first)
	case 5:
		mixScaled(r, first, second)
	case 6:
		return d.mixFiltered(r, second, first)
	case 7:
		return d.mixFiltered(r, first, second)
	}
	return nil
}

// mixScaled calculates the samples of a channel from the difference to a different channel, which is multiplied by a factor.
//
// Parameters:
//   - r: the packet.
//   - dst: the difference. The function replaces it with the samples.
//   - other: the samples of the other channel.
func mixScaled(r *bitio.LittleReader, dst, other []int32) {
	shift := optional(r)
	factor := signed(r, 10)
	for i, v := range other {
		dst[i] = (factor*(v>>shift)+128)>>8<<shift - dst[i]
	}
}

// mixFiltered calculates the samples of a channel from the difference to a different channel, which goes through a filter.
//
// Parameters:
//   - r: the packet.
//   - dst: the difference. The function replaces it with the samples.
//   - other: the samples of the other channel.
func (d *decoder) mixFiltered(r *bitio.LittleReader, dst, other []int32) error {
	if len(dst) < shortestMixed {
		return audiodec.ErrPacket
	}
	shift := optional(r)
	order := 8 << r.Bits(1)
	hasStart, hasEnd := r.Flag(), r.Flag()
	taps, size := d.taps[:order], 0
	for i := range taps {
		if i&3 == 0 {
			size = 14 - int(r.Bits(3))
		}
		taps[i] = int16(signed(r, size))
	}
	// The samples at the start and at the end do not have sufficient samples for the filter.
	start, end := order/2, len(dst)-order/2+1
	if hasStart {
		for i, v := range other[:start] {
			dst[i] += v
		}
	}
	if hasEnd {
		for i, v := range other[end:] {
			dst[end+i] += v
		}
	}
	history := d.history[:len(other)]
	for i, v := range other {
		history[i] = int16(v >> shift)
	}
	for i := range dst[start:end] {
		sum := 1<<9 + audiodsp.Product16.Best(taps, history[i:])
		dst[start+i] = clip14(sum>>10)<<shift - dst[start+i]
	}
	return nil
}
