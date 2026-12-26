// ATRAC3 compatible decoder
//
// Copyright (c) 2006-2008 Maxim Poliakovski
// Copyright (c) 2006-2008 Benjamin Larsson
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

// Ported to Go from libavcodec/atrac3.c and libavcodec/atrac3data.h in FFmpeg 9.1.

package atrac

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	frameSamples = 1024
	bandCount    = 4
	bandSize     = frameSamples / bandCount
	blendSize    = 8 // The number of samples during which the factors for two channels change.
	jointMode    = 0x12
	singleMode   = 2
)

const (
	atrac3ID         = avcodec.ID("atrac3")
	atrac3LosslessID = avcodec.ID("atrac3al")
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(atrac3ID), LongName: "ATRAC3 (Adaptive TRansform Acoustic Coding 3)", New: newAtrac3,
	})
	audiodec.Register(audiodec.Codec{
		Name:     string(atrac3LosslessID),
		LongName: "ATRAC3 AL (Adaptive TRansform Acoustic Coding 3 Advanced Lossless)", New: newAtrac3,
	})
}

// sizedBook describes the codes for a type of coefficients. The codes have ascending order.
type sizedBook struct {
	lengths []int8
	values  []int8
}

// coefficientBooks contains the codes for each type of coefficients. The first type does not have a code. A value of the second
// type is an index in [pairs].
var coefficientBooks = makeBooks([]sizedBook{
	{[]int8{1, 3, 3, 4, 4, 5, 5, 5, 5}, []int8{0, 1, 2, 3, 4, 5, 6, 7, 8}},
	{[]int8{1, 3, 3, 3, 3}, []int8{0, 1, -1, 2, -2}},
	{[]int8{1, 3, 3, 4, 4, 4, 4}, []int8{0, 1, -1, 2, -2, 3, -3}},
	{[]int8{1, 3, 3, 4, 4, 5, 5, 5, 5}, []int8{0, 1, -1, 2, -2, 3, -3, 4, -4}},
	{[]int8{2, 3, 3, 4, 4, 4, 4, 4, 4, 5, 5, 6, 6, 6, 6}, []int8{0, 1, -1, 2, -2, 3, -3, 7, -7, 4, -4, 5, -5, 6, -6}},
	{
		[]int8{3, 4, 4, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 5, 5, 6, 6, 6, 6, 6, 6, 6, 6, 7, 7, 7, 7, 7, 7, 7, 7},
		[]int8{
			0, 1, -1, 2, -2, 3, -3, 15, -15, 4, -4, 5, -5, 6, -6, 7, -7, 8, -8, 9, -9, 10, -10, 11, -11, 12, -12, 13, -13, 14, -14,
		},
	},
	{
		[]int8{
			3, 4, 4, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6, 6,
			7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8,
		},
		[]int8{
			0, 31, -31, 1, -1, 2, -2, 3, -3, 4, -4, 5, -5, 6, -6, 7, -7, 8, -8, 9, -9, 10, -10, 11, -11, 12, -12, 13, -13,
			14, -14, 15, -15, 16, -16, 17, -17, 18, -18, 19, -19, 20, -20, 21, -21, 22, -22, 23, -23, 24, -24, 25, -25, 26, -26,
			27, -27, 28, -28, 29, -29, 30, -30,
		},
	},
})

// makeBooks makes the tables for some codes. The first table of the result is nil.
//
// Parameters:
//   - books: the codes.
func makeBooks(books []sizedBook) []*bitio.VLC {
	result := make([]*bitio.VLC, 1+len(books))
	for i, b := range books {
		result[i+1] = bitio.MustVLC(8, bitio.CodesFromLengths(b.lengths, b.values))
	}
	return result
}

// pairs contains the two coefficients for each code of the second type.
var pairs = [9][2]int32{{0, 0}, {0, 1}, {0, -1}, {1, 0}, {-1, 0}, {1, 1}, {1, -1}, {-1, 1}, {-1, -1}}

// fixedSizes contains the number of bits of a coefficient, or of two coefficients of the second type, in the mode without codes.
var fixedSizes = [8]int{0, 4, 3, 3, 4, 4, 5, 6}

// steps contains the difference between two values of a coefficient.
var steps = [8]float32{0, 1 / 1.5, 1 / 2.5, 1 / 3.5, 1 / 4.5, 1 / 7.5, 1 / 15.5, 1 / 31.5}

// groups contains the first coefficient of each group, and the end of the last group.
var groups = [33]int{
	0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192,
	224, 256, 288, 320, 352, 384, 416, 448, 480, 512, 576, 640, 704, 768, 896, 1024,
}

// matrices contains the factors for the first and the second channel in each mode.
var matrices = [4][2]float32{{0, 2}, {2, 2}, {0, 0}, {1, 1}}

// tone is a small group of coefficients at a free position.
type tone struct {
	position int
	count    int
	values   [8]float32
}

// atrac3Channel contains the state of a channel.
type atrac3Channel struct {
	last      [frameSamples]float32
	envelopes [2][bandCount]envelope // The changes of the volume in this frame and in the next one.
	filters   [3]mirrorFilter
}

// pair contains the state for two channels that share data.
type pair struct {
	matrix [3][bandCount]uint32 // The matrices for the last frame, for this frame, and for the next one.
	weight [3]weight            // The weights for the same frames.
}

// weight describes the factors for the channels.
type weight struct {
	isSwapped bool
	index     uint32
}

// atrac3 implements [avcodec.Decoder] for ATRAC3.
type atrac3 struct {
	audiodec.Base
	blockAlign  int
	isJoint     bool // Each pair of channels shares data.
	isScrambled bool
	channels    []atrac3Channel
	pairs       []pair
	control     gainControl
	transform   *tx.Transform[float32]
	window      [2 * bandSize]float32

	joiner       joiner
	bytes        []byte
	reversed     []byte
	coefficients [frameSamples]float32
	inverted     [2 * bandSize]float32
}

// newAtrac3 makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newAtrac3(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const mostChannels, largestBlock = 8, 4096
	channels := stream.Layout.Channels
	if channels < 1 || channels > mostChannels {
		return nil, audiodec.ErrChannels
	}
	d := &atrac3{
		Base:       audiodec.NewBase(stream, avutil.SampleFloatPlanar),
		blockAlign: stream.BlockAlign, channels: make([]atrac3Channel, channels),
	}
	if stream.ID != atrac3LosslessID {
		if err := d.readHeader(stream.Extradata); err != nil {
			return nil, err
		}
	}
	if d.blockAlign <= 0 || d.blockAlign > largestBlock {
		return nil, fmt.Errorf("ATRAC3 with a block size of %d: %w", d.blockAlign, avutil.ErrInvalidData)
	}
	if d.isJoint {
		d.pairs = make([]pair, channels/2)
		for i := range d.pairs {
			for k := range d.pairs[i].matrix {
				d.pairs[i].matrix[k] = [bandCount]uint32{3, 3, 3, 3}
				d.pairs[i].weight[k].index = 7
			}
		}
	}
	for i := range bandSize / 2 {
		j := bandSize - 1 - i
		first := float32(libm.Sin(float64((float64((float64(i)+0.5)/256)-0.5)*math.Pi)) + 1)
		second := float32(libm.Sin(float64((float64((float64(j)+0.5)/256)-0.5)*math.Pi)) + 1)
		sum := float32(0.5 * float64(float32(first*first)+float32(second*second)))
		d.window[i], d.window[len(d.window)-1-i] = first/sum, first/sum
		d.window[j], d.window[len(d.window)-1-j] = second/sum, second/sum
	}
	d.control = newGainControl(4, 8)
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, bandSize, true, 1.0/32768, tx.FullInverse)
	return d, err
}

// readHeader reads the header of a WAV file or of a RealMedia file.
//
// Parameters:
//   - header: the header.
func (d *atrac3) readHeader(header []byte) error {
	const version, delay = 4, 0x88e
	channels := len(d.channels)
	switch len(header) {
	case 14:
		d.isJoint = binary.LittleEndian.Uint16(header[6:]) != 0
		if n := channels * int(binary.LittleEndian.Uint16(header[10:])); !slices.Contains([]int{96 * n, 152 * n, 192 * n}, d.blockAlign) {
			return fmt.Errorf("ATRAC3 with a block size of %d for %d channels: %w", d.blockAlign, channels, avutil.ErrInvalidData)
		}
	case 10, 12:
		mode := binary.BigEndian.Uint16(header[8:])
		if binary.BigEndian.Uint32(header) != version || int(binary.BigEndian.Uint16(header[4:])) != frameSamples*channels ||
			binary.BigEndian.Uint16(header[6:]) != delay || mode != jointMode && mode != singleMode {
			return fmt.Errorf("ATRAC3 with the header %x: %w", header, avutil.ErrInvalidData)
		}
		d.isJoint, d.isScrambled = mode == jointMode, true
	default:
		return fmt.Errorf("ATRAC3 with a header of %d bytes: %w", len(header), avutil.ErrInvalidData)
	}
	if d.isJoint && channels%2 != 0 {
		return fmt.Errorf("ATRAC3 with pairs for %d channels: %w", channels, avutil.ErrInvalidData)
	}
	return nil
}

// Decode implements [avcodec.Decoder].
func (d *atrac3) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *atrac3) packet(data []byte) (size int, err error) {
	planes := audiodec.Planes[float32](d.NewFrame(frameSamples))
	size = len(data)
	if d.Stream.ID == atrac3LosslessID {
		err = d.decodeStream(planes, data)
	} else if size = d.blockAlign; len(data) < size {
		err = audiodec.ErrPacket
	} else {
		err = d.decodeBlock(planes, data[:size])
	}
	if err != nil {
		d.Discard()
		return 0, err
	}
	for i, plane := range planes { // Join the four bands. The filters reverse the order of the higher two bands.
		low, high, filters := plane[:2*bandSize], plane[2*bandSize:], &d.channels[i].filters
		filters[0].join(&d.joiner, low, low[:bandSize], low[bandSize:])
		filters[1].join(&d.joiner, high, high[bandSize:], high[:bandSize])
		filters[2].join(&d.joiner, plane, low, high)
	}
	return size, nil
}

// decodeStream decodes a packet that has the channels one after the other.
//
// Parameters:
//   - planes: the samples.
//   - data: the packet.
func (d *atrac3) decodeStream(planes [][]float32, data []byte) error {
	r := bitio.NewReader(data)
	for i := range d.channels {
		if err := d.channel(planes[i], &d.channels[i], &r, false); err != nil {
			return err
		}
		for r.Left() > 6 && r.Peek(6) != channelStart {
			r.Skip(1)
		}
	}
	return nil
}

// decodeBlock decodes a packet that has the same size for each channel or for each pair of channels.
//
// Parameters:
//   - planes: the samples.
//   - data: the packet.
func (d *atrac3) decodeBlock(planes [][]float32, data []byte) error {
	if d.isScrambled {
		key := [4]byte{0x53, 0x7f, 0x61, 0x03}
		d.bytes = append(d.bytes[:0], data...)
		for i := range d.bytes {
			d.bytes[i] ^= key[i&3]
		}
		data = d.bytes
	}
	if !d.isJoint {
		size := len(data) / len(d.channels)
		for i := range d.channels {
			r := bitio.NewReader(data[i*len(data)/len(d.channels):][:size])
			if err := d.channel(planes[i], &d.channels[i], &r, false); err != nil {
				return err
			}
		}
		return nil
	}
	size := 2 * (len(data) / len(d.channels))
	for i := range d.pairs {
		if err := d.pair(planes[2*i:][:2], i, data[i*size:][:size]); err != nil {
			return err
		}
	}
	return nil
}

// pair decodes two channels that share data.
//
// Parameters:
//   - planes: the samples of the channels.
//   - number: the number of the pair.
//   - data: the data of the pair.
func (d *atrac3) pair(planes [][]float32, number int, data []byte) error {
	const filler, headerSize = 0xf8, 4
	r := bitio.NewReader(data)
	if err := d.channel(planes[0], &d.channels[2*number], &r, false); err != nil {
		return err
	}
	// The second channel starts at the end of the data. The bytes have the opposite order.
	d.reversed = append(d.reversed[:0], data...)
	slices.Reverse(d.reversed)
	start := 0
	for ; start < len(d.reversed) && d.reversed[start] == filler; start++ {
		if start+headerSize >= len(d.reversed) {
			return audiodec.ErrPacket
		}
	}
	r = bitio.NewReader(d.reversed[start:])
	p := &d.pairs[number]
	copy(p.weight[:], p.weight[1:])
	copy(p.matrix[:], p.matrix[1:])
	p.weight[2] = weight{r.Flag(), r.Bits(3)}
	for i := range p.matrix[2] {
		p.matrix[2][i] = r.Bits(2)
	}
	if err := d.channel(planes[1], &d.channels[2*number+1], &r, true); err != nil {
		return err
	}
	for i := range bandCount {
		first, second := planes[0][i*bandSize:][:bandSize], planes[1][i*bandSize:][:bandSize]
		separate(first, second, p.matrix[0][i], p.matrix[1][i])
		if i > 0 && (p.weight[0].index != 7 || p.weight[1].index != 7) {
			applyWeights(first, second, p.weight[0].factors(), p.weight[1].factors())
		}
	}
	return nil
}

// channelStart is the number at the start of the data of a channel.
const channelStart = 0x28

// channel decodes the four bands of a channel.
//
// Parameters:
//   - dst: the samples of the bands.
//   - c: the channel.
//   - r: the data.
//   - isSecond: it is the second channel of a pair.
func (d *atrac3) channel(dst []float32, c *atrac3Channel, r *bitio.Reader, isSecond bool) error {
	size, start := 6, uint32(channelStart)
	if isSecond {
		size, start = 2, 3
	}
	if r.Bits(size) != start {
		return audiodec.ErrPacket
	}
	bands := int(r.Bits(2)) + 1
	now, next := &c.envelopes[0], &c.envelopes[1]
	if !readEnvelopes(r, next, bands) {
		return audiodec.ErrPacket
	}
	var memory [64]tone
	tones, ok := readTones(r, memory[:0], bands)
	if !ok {
		return audiodec.ErrPacket
	}
	last := d.readCoefficients(r)
	for i := range tones {
		t := &tones[i]
		for k, v := range t.values[:t.count] {
			d.coefficients[t.position+k] += v
		}
		last = max(last, t.position+t.count)
	}
	for i := range bandCount {
		if start := i * bandSize; start < last {
			coefficients := d.coefficients[start:][:bandSize]
			if i&1 != 0 { // The filters reverse the frequencies.
				slices.Reverse(coefficients)
			}
			d.transform.Real(d.inverted[:], coefficients, 1)
			audiodsp.Multiply.Best(d.inverted[:], d.window[:])
		} else {
			clear(d.inverted[:])
		}
		d.control.join(dst[i*bandSize:][:bandSize], d.inverted[:], c.last[i*bandSize:][:bandSize], &now[i], &next[i])
	}
	c.envelopes[0] = c.envelopes[1]
	return nil
}

// readEnvelopes reads the changes of the volume. The result is false if the order is not possible.
//
// Parameters:
//   - r: the data.
//   - envelopes: the changes for each band.
//   - bands: the number of bands that have data.
func readEnvelopes(r *bitio.Reader, envelopes *[bandCount]envelope, bands int) bool {
	for i := range envelopes {
		e := &envelopes[i]
		if e.count = 0; i >= bands {
			continue
		}
		e.count = int(r.Bits(3))
		for k := range e.count {
			e.points[k].level, e.points[k].position = int(r.Bits(4)), int(r.Bits(5))
			if k > 0 && e.points[k].position <= e.points[k-1].position {
				return false
			}
		}
	}
	return true
}

// readTones reads the groups of coefficients that have a free position. The result ok is false if the data is not correct.
//
// Parameters:
//   - r: the data.
//   - tones: the memory for the result. The function does not make it larger.
//   - bands: the number of bands that have data.
func readTones(r *bitio.Reader, tones []tone, bands int) (result []tone, ok bool) {
	const eachGroup, blocksInBand, blockSize = 3, 4, 64
	groups := int(r.Bits(5))
	if groups == 0 {
		return tones, true
	}
	mode := r.Bits(2)
	if mode == 2 {
		return nil, false
	}
	for range groups {
		var isActive [bandCount]bool
		for i := range bands {
			isActive[i] = r.Flag()
		}
		count, kind := int(r.Bits(3))+1, int(r.Bits(3))
		if kind <= 1 {
			return nil, false
		}
		isFixed := mode == 1
		if mode == eachGroup {
			isFixed = r.Flag()
		}
		for block := range bands * blocksInBand {
			if !isActive[block/blocksInBand] {
				continue
			}
			for range r.Bits(3) {
				if len(tones) == cap(tones) {
					return nil, false
				}
				scale := scaleFactors[r.Bits(6)] * steps[kind]
				t := tone{position: block*blockSize + int(r.Bits(6))}
				t.count = min(count, frameSamples-t.position)
				readValues(r, t.values[:t.count], kind, isFixed, scale)
				tones = append(tones, t)
			}
		}
	}
	return tones, true
}

// readCoefficients reads all coefficients that do not have a free position. The result is the number of the coefficients.
//
// Parameters:
//   - r: the data.
func (d *atrac3) readCoefficients(r *bitio.Reader) int {
	var kinds, scales [len(groups) - 1]int
	count, isFixed := int(r.Bits(5))+1, r.Flag()
	for i := range count {
		kinds[i] = int(r.Bits(3))
	}
	for i, kind := range kinds {
		if kind != 0 {
			scales[i] = int(r.Bits(6))
		}
	}
	for i, kind := range kinds {
		dst := d.coefficients[groups[i]:groups[i+1]]
		if kind == 0 {
			clear(dst)
			continue
		}
		readValues(r, dst, kind, isFixed, scaleFactors[scales[i]]*steps[kind])
	}
	return groups[count]
}

// readValues reads some coefficients.
//
// Parameters:
//   - r: the data.
//   - dst: the coefficients. Their number is even for the second type.
//   - kind: the type of the coefficients. It is not zero.
//   - isFixed: each coefficient has the same number of bits.
//   - scale: the factor for the coefficients.
func readValues(r *bitio.Reader, dst []float32, kind int, isFixed bool, scale float32) {
	size, book := fixedSizes[kind], coefficientBooks[kind]
	switch {
	case kind == 1:
		for i := 0; i+1 < len(dst); i += 2 {
			var v [2]int32
			if isFixed {
				v = [2]int32{r.Signed(2), r.Signed(2)}
			} else {
				v = pairs[r.VLC(book)]
			}
			dst[i], dst[i+1] = float32(v[0])*scale, float32(v[1])*scale
		}
	case isFixed:
		for i := range dst {
			dst[i] = float32(r.Signed(size)) * scale
		}
	default:
		for i := range dst {
			dst[i] = float32(r.VLC(book)) * scale
		}
	}
}

// blend returns the factor for one of the first samples in a frame.
//
// Parameters:
//   - from, to: the factors of the last frame and of this one.
//   - i: the number of the sample.
func blend(from, to float32, i int) float64 {
	return float64(from) + float64(float64(i)/blendSize*float64(to-from))
}

// separate calculates the samples of two channels in one band.
//
// Parameters:
//   - first, second: the samples. Before the call, they are a mixture.
//   - last, matrix: the numbers of the matrices for the last frame and for this one.
func separate(first, second []float32, last, matrix uint32) {
	if last != matrix {
		from, to := &matrices[last], &matrices[matrix]
		for i, a := range first[:blendSize] {
			left := float32(float64(float64(a)*blend(from[0], to[0], i)) + float64(float64(second[i])*blend(from[1], to[1], i)))
			first[i], second[i] = left, float32(2*float64(a)-float64(left))
		}
		first, second = first[blendSize:], second[blendSize:]
	}
	second = second[:len(first)]
	switch matrix {
	case 0:
		for i, b := range second {
			first[i], second[i] = 2*b, (first[i]-b)*2
		}
	case 1:
		for i, b := range second {
			first[i], second[i] = (first[i]+b)*2, -2*b
		}
	default:
		audiodsp.Butterfly.Best(first, second)
	}
}

// factors returns the factors for the two channels.
func (w weight) factors() [2]float32 {
	if w.index == 7 {
		return [2]float32{1, 1}
	}
	first := float32(float64(w.index) / 7)
	second := float32(math.Sqrt(float64(2 - float32(first*first))))
	if w.isSwapped {
		first, second = second, first
	}
	return [2]float32{first, second}
}

// applyWeights multiplies the samples of two channels in one band by the weights. FFmpeg has the same change at the start, although
// it goes from the first channel to the second channel and not from one frame to the next one.
//
// Parameters:
//   - first, second: the samples.
//   - last, now: the factors for the last frame and for this one.
func applyWeights(first, second []float32, last, now [2]float32) {
	for i := range blendSize {
		first[i] = float32(float64(first[i]) * blend(last[0], last[1], i))
		second[i] = float32(float64(second[i]) * blend(now[0], now[1], i))
	}
	audiodsp.Scale.Best(first[blendSize:], first[blendSize:], now[0])
	audiodsp.Scale.Best(second[blendSize:], second[blendSize:], now[1])
}
