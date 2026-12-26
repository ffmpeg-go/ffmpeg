// COOK compatible decoder
//
// Copyright (c) 2003 Sascha Sommer
// Copyright (c) 2005 Benjamin Larsson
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

// Ported to Go from libavcodec/cook.c and libavcodec/cook_parser.c in FFmpeg 9.1.

// Package cook contains the decoder for Cook, the music codec of RealAudio G2.
//
// The codec is similar to G.722.1. A packet has from one to five parts with one or two channels. Each part has a transform with 256,
// 512 or 1024 samples. The two channels of a part can share the higher coefficients.
package cook

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/g7221"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	mostParts   = 5
	regionSize  = 20
	mostRegions = 53
	mostSamples = 1024
	mostPower   = 63
	gainBlocks  = 8 // The number of blocks in a frame that can have a different volume.
)

const id = avcodec.ID("cook")

func init() {
	audiodec.Register(audiodec.Codec{Name: string(id), LongName: "Cook / Cooker / Gecko (RealAudio G2)", New: newDecoder})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "cook", Codecs: []avcodec.ID{id},
		New: func() avcodec.FrameParser { return parser{} },
	})
}

// parser implements [avcodec.FrameParser]. It only finds the duration of a packet.
type parser struct{}

// Parse implements [avcodec.FrameParser].
func (parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if channels := stream.Layout.Channels; len(stream.Extradata) >= 8 && channels > 0 {
		p.Duration = int(binary.BigEndian.Uint16(stream.Extradata[4:])) / channels
	}
	return data, len(data)
}

// makeBook makes a table for codes in ascending order.
//
// Parameters:
//   - size: refer to [bitio.NewVLC].
//   - counts: the number of codes for each length, from 1 to 16.
//   - symbols: the symbols.
//   - offset: the number to add to each symbol.
func makeBook[S uint8 | uint16](size int, counts *[16]uint8, symbols []S, offset int32) *bitio.VLC {
	var lengths []int8
	for i, n := range counts {
		for range n {
			lengths = append(lengths, int8(i+1))
		}
	}
	codes := bitio.CodesFromLengths(lengths, symbols[:len(lengths)])
	for i := range codes {
		codes[i].Symbol += offset
	}
	return bitio.MustVLC(size, codes)
}

// powerBooks contains the codes for the difference between the powers of two regions.
var powerBooks = makePowerBooks()

// makePowerBooks makes the tables.
func makePowerBooks() (books [len(powerCounts)]*bitio.VLC) {
	for i := range books {
		books[i] = makeBook(9, &powerCounts[i], powerSymbols[i][:], -12)
	}
	return books
}

// category describes how a region contains its coefficients.
type category struct {
	book   *bitio.VLC // It gives a vector with some coefficients.
	levels int32      // The number of values of a coefficient.
	size   int        // The number of coefficients in a vector.
}

var categories = [g7221.NoiseOnly]category{
	{makeBook(9, &vectorCounts[0], vectorSymbols0[:], 0), 14, 2},
	{makeBook(9, &vectorCounts[1], vectorSymbols1[:], 0), 10, 2},
	{makeBook(8, &vectorCounts[2], vectorSymbols2[:], 0), 7, 2},
	{makeBook(9, &vectorCounts[3], vectorSymbols3[:], 0), 5, 4},
	{makeBook(9, &vectorCounts[4], vectorSymbols4[:], 0), 4, 4},
	{makeBook(9, &vectorCounts[5], vectorSymbols5[:], 0), 3, 5},
	{makeBook(6, &vectorCounts[6], vectorSymbols6[:], 0), 2, 5},
}

// noise contains the size of the noise for each category.
var noise = [g7221.NoiseOnly + 1]float32{5: 0.176777, 6: 0.25, 7: 0.707107}

// balanceBook describes the balance between two channels.
type balanceBook struct {
	book    *bitio.VLC
	factors []float32 // The factors for the first channel. The factors for the second channel have the opposite order.
}

// balanceBooks contains the codes for a balance with 2 to 6 bits.
var balanceBooks = [5]balanceBook{
	{makeBook(6, &balanceCounts[0], balanceSymbols2[:], 0), balances2[:]},
	{makeBook(6, &balanceCounts[1], balanceSymbols3[:], 0), balances3[:]},
	{makeBook(6, &balanceCounts[2], balanceSymbols4[:], 0), balances4[:]},
	{makeBook(6, &balanceCounts[3], balanceSymbols5[:], 0), balances5[:]},
	{makeBook(6, &balanceCounts[4], balanceSymbols6[:], 0), balances6[:]},
}

// The tables contain 2^i and 2^(i/2) for the values of i from -mostPower to mostPower.
var powers, rootPowers = makePowers()

// makePowers calculates the tables.
func makePowers() (powers, roots [2*mostPower + 1]float32) {
	for i := range powers {
		exponent := i - mostPower
		powers[i] = float32(math.Ldexp(1, exponent))
		root := float32(1)
		if exponent&1 != 0 {
			root = math.Sqrt2
		}
		roots[i] = root * float32(math.Ldexp(1, exponent>>1))
	}
	return powers, roots
}

// gains contains the logarithm of the volume at the start of each block, and at the end of the frame.
type gains [gainBlocks + 1]int

// channel contains the state of a channel.
type channel struct {
	last [mostSamples]float32 // The second half of the last transform.
}

// part describes a part of a packet.
type part struct {
	version    uint32
	samples    int // The number of samples in each channel.
	regions    int // The number of regions of one channel.
	jointStart int // The first region that both channels share.
	jointBits  int // The number of bits for the balance.
	allRegions int // The number of regions in the data.
	sizeBits   int // The logarithm of the number of sizes that a frame can have.
	channels   int
	isJoint    bool // The two channels share a part of the coefficients.
	mask       uint64

	first int // The index of the first channel.
	state [2]channel
	gains [2][2]gains // The volumes of the last frame and of this frame. Channels that share coefficients also share the volume.
}

// Values of [part.version].
const (
	versionMono   = 0x1000001
	versionStereo = 0x1000002
	versionJoint  = 0x1000003
	versionMany   = 0x2000000
)

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	blockAlign int
	parts      []part
	samples    int
	random     lfg.Generator
	skipped    int // The number of packets at the start that did not give a frame.

	transform *tx.Transform[float32]
	window    []float32
	slopes    [2*15 + 1]float32 // The change of the volume for each sample, for a difference from -15 to 15.

	bytes       []byte
	mixed       [mostRegions * regionSize]float32 // The coefficients of two channels that share a part of them.
	coefficient [2][mostSamples]float32
	inverted    [2 * mostSamples]float32
}

// headerReader reads numbers from a header. After the end, all numbers are zero.
type headerReader []byte

// next reads a number.
//
// Parameters:
//   - size: the number of bytes, 2 or 4.
func (h *headerReader) next(size int) (v uint32) {
	if len(*h) < size {
		*h = nil
		return 0
	}
	for _, b := range (*h)[:size] {
		v = v<<8 | uint32(b)
	}
	*h = (*h)[size:]
	return v
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const leastHeader = 8
	channels := stream.Layout.Channels
	if len(stream.Extradata) < leastHeader || channels <= 0 || stream.BlockAlign <= 0 {
		return nil, fmt.Errorf("invalid header of a Cook stream: %w", avutil.ErrInvalidData)
	}
	d := &decoder{
		Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), blockAlign: stream.BlockAlign, random: lfg.New(0),
	}
	mask, sum := uint64(0), 0
	for header := headerReader(stream.Extradata); len(header) > 0; {
		if len(d.parts) >= min(mostParts, d.blockAlign) {
			return nil, fmt.Errorf("Cook with more than %d parts: %w", len(d.parts), avutil.ErrUnsupported)
		}
		p, err := newPart(&header, channels, len(stream.Extradata))
		if err != nil {
			return nil, err
		}
		d.parts = append(d.parts, p)
		if len(d.parts) > 2 && p.samples != d.samples {
			return nil, fmt.Errorf("Cook parts with %d and %d samples: %w", d.samples, p.samples, avutil.ErrInvalidData)
		}
		d.samples = d.parts[0].samples
		mask |= p.mask
		if sum += p.channels; sum > channels {
			return nil, fmt.Errorf("Cook parts with %d of %d channels: %w", sum, channels, avutil.ErrInvalidData)
		}
	}
	if mask != 0 && bits.OnesCount64(mask) != sum {
		return nil, fmt.Errorf("Cook parts with %d channels for the layout %#x: %w", sum, mask, avutil.ErrInvalidData)
	}
	if d.samples != 256 && d.samples != 512 && d.samples != 1024 {
		return nil, fmt.Errorf("Cook with %d samples in a frame: %w", d.samples, avutil.ErrUnsupported)
	}
	d.Stream.Layout = avutil.DefaultLayout(channels)
	if mask != 0 {
		d.Stream.Layout = avutil.LayoutFromMask(mask)
	}

	for i := range d.slopes {
		d.slopes[i] = libm.Pow64To32(math.Ldexp(1, i-15), 1/float64(d.samples/gainBlocks))
	}
	d.window = make([]float32, d.samples)
	audiodsp.SineWindow(d.window)
	for i, v := range d.window {
		d.window[i] = float32(float64(v) * math.Sqrt(2/float64(d.samples)))
	}
	d.bytes = make([]byte, d.blockAlign)
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, d.samples, true, 1.0/32768, tx.FullInverse)
	return d, err
}

// newPart reads the header of a part.
//
// Parameters:
//   - header: the rest of the header.
//   - channels: the number of channels in the stream.
//   - headerSize: the size of the full header.
func newPart(header *headerReader, channels, headerSize int) (p part, err error) {
	p = part{version: header.next(4), sizeBits: 5, channels: 1}
	samples := int(header.next(2))
	p.regions = int(header.next(2))
	header.next(4)
	p.jointStart, p.jointBits = int(header.next(2)), int(header.next(2))
	p.samples = samples / channels

	switch p.version {
	case versionMono:
		if channels != 1 {
			return p, fmt.Errorf("mono Cook data for %d channels: %w", channels, avutil.ErrUnsupported)
		}
	case versionStereo:
		p.channels = min(channels, 2)
	case versionJoint:
		if channels != 2 {
			return p, fmt.Errorf("stereo Cook data for %d channels: %w", channels, avutil.ErrUnsupported)
		}
		p.isJoint = headerSize >= 16
	case versionMany:
		p.mask = uint64(header.next(4))
		p.samples = samples
		if p.isJoint = bits.OnesCount64(p.mask) > 1; p.isJoint {
			p.samples = samples / 2
		}
	default:
		return p, fmt.Errorf("version %#x of Cook: %w", p.version, avutil.ErrUnsupported)
	}
	p.allRegions = p.regions
	if p.isJoint {
		p.allRegions += p.jointStart
		p.channels = 2
	}
	if p.version == versionJoint || p.isJoint {
		if p.samples > 512 {
			p.sizeBits = 7
		} else if p.samples > 256 {
			p.sizeBits = 6
		}
	}
	if p.allRegions > mostRegions || p.regions > 50 || p.regions == 0 {
		return p, fmt.Errorf("Cook with %d regions: %w", p.allRegions, avutil.ErrUnsupported)
	}
	if p.jointStart >= len(balanceBands) || p.jointBits > 6 || p.isJoint && (p.jointStart > p.regions || p.jointBits < 2) {
		return p, fmt.Errorf("Cook with %d bits for the balance after region %d: %w", p.jointBits, p.jointStart, avutil.ErrInvalidData)
	}
	return p, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *decoder) packet(data []byte) (int, error) {
	const withoutSamples = 2
	if len(data) < d.blockAlign {
		return len(data), nil
	}
	data = data[:d.blockAlign]
	sizes := [mostParts]int{d.blockAlign}
	for i := 1; i < len(d.parts); i++ { // The sizes of the parts after the first one are at the end.
		sizes[i] = 2 * int(data[d.blockAlign-len(d.parts)+i])
		if sizes[0] -= sizes[i] + 1; sizes[0] < 0 {
			return 0, audiodec.ErrPacket
		}
	}
	planes := make([][]float32, d.Channels())
	if d.skipped >= withoutSamples {
		planes = audiodec.Planes[float32](d.NewFrame(d.samples))
	}
	first := 0
	for i := range d.parts {
		p := &d.parts[i]
		if err := d.part(p, data[:sizes[i]], planes[first:][:p.channels]); err != nil {
			d.Discard()
			return 0, err
		}
		data = data[sizes[i]:]
		first += p.channels
	}
	// FFmpeg does not write the channels that are not in the data.
	if d.skipped < withoutSamples {
		d.skipped++
	} else {
		for _, plane := range planes[first:] {
			clear(plane)
		}
	}
	return d.blockAlign, nil
}

// bitReader reads the data of one or two channels.
type bitReader struct {
	bitio.Reader
	size int // The number of bits.
}

// open prepares the data of one or two channels.
//
// Parameters:
//   - data: the data.
//   - size: the number of bits.
func (d *decoder) open(data []byte, size int) bitReader {
	key := [4]byte{0x37, 0xc5, 0x11, 0xf2}
	d.bytes = d.bytes[:(size+7)/8]
	for i := range d.bytes {
		d.bytes[i] = data[i] ^ key[i&3]
	}
	return bitReader{bitio.NewReader(d.bytes), size}
}

// part decodes a part of a packet.
//
// Parameters:
//   - p: the part.
//   - data: the data.
//   - planes: the samples of each channel. The slices are nil if the samples are not necessary.
func (d *decoder) part(p *part, data []byte, planes [][]float32) error {
	size := 8 * len(data)
	left, right := &d.coefficient[0], &d.coefficient[1]
	clear(left[:])
	if p.isJoint {
		r := d.open(data, size)
		p.gains[0][0], p.gains[0][1] = p.gains[0][1], r.gains()
		p.gains[1] = p.gains[0]
		clear(right[:])
		if err := d.joint(p, &r, left, right); err != nil {
			return err
		}
	} else {
		for i := range p.channels {
			r := d.open(data[i*len(data)/2:], size/p.channels)
			p.gains[i][0], p.gains[i][1] = p.gains[i][1], r.gains()
			if err := d.channel(p, &r, d.coefficient[i][:]); err != nil {
				return err
			}
		}
	}
	for i := range p.channels {
		// The volume of a frame applies to the time after the transform, thus the last volume is for the present coefficients.
		d.synthesize(&p.state[i], d.coefficient[i][:d.samples], &p.gains[i])
		for k, v := range d.inverted[d.samples:][:len(planes[i])] {
			planes[i][k] = min(max(v, -1), 1)
		}
	}
	return nil
}

// gains reads the volume of the blocks in a frame.
func (r *bitReader) gains() (g gains) {
	count := 0
	for count < r.size && r.Flag() {
		count++
	}
	next := 0
	for range count {
		last, gain := int(r.Bits(3)), -1
		if r.Flag() {
			gain = int(r.Bits(4)) - 7
		}
		for ; next <= last; next++ {
			g[next] = gain
		}
	}
	return g
}

// joint decodes the coefficients of two channels that share the higher ones.
//
// Parameters:
//   - p: the part.
//   - r: the data.
//   - left, right: the coefficients of each channel. All of them are zero before the call.
func (d *decoder) joint(p *part, r *bitReader, left, right *[mostSamples]float32) error {
	var balances [regionSize]int
	book, most := &balanceBooks[p.jointBits-2], 1<<p.jointBits-1
	hasCodes := r.Flag()
	for i := balanceBands[p.jointStart]; i <= balanceBands[p.regions-1]; i++ {
		if hasCodes {
			balances[i] = int(r.VLC(book.book))
		} else if balances[i] = int(r.Bits(p.jointBits)); balances[i] == most {
			return audiodec.ErrPacket
		}
	}
	clear(d.mixed[:])
	if err := d.channel(p, r, d.mixed[:]); err != nil {
		return err
	}
	for i := range p.jointStart {
		copy(left[i*regionSize:], d.mixed[2*i*regionSize:][:regionSize])
		copy(right[i*regionSize:], d.mixed[(2*i+1)*regionSize:][:regionSize])
	}
	for i := p.jointStart; i < p.regions; i++ {
		balance := balances[balanceBands[i]]
		first, second := book.factors[balance+1], book.factors[most-balance]
		src := d.mixed[(p.jointStart+i)*regionSize:][:regionSize]
		for k, v := range src {
			left[i*regionSize+k], right[i*regionSize+k] = first*v, second*v
		}
	}
	return nil
}

// channel decodes the coefficients of one channel, or of two channels that share a part of them.
//
// Parameters:
//   - p: the part.
//   - r: the data.
//   - dst: the coefficients.
func (d *decoder) channel(p *part, r *bitReader, dst []float32) error {
	var memory struct{ power, categories [mostRegions]int }
	power, list := memory.power[:p.allRegions], memory.categories[:p.allRegions]
	if !r.powers(p, power) {
		return audiodec.ErrPacket
	}
	control := int(r.Bits(p.sizeBits))
	size := r.size - r.Position()
	if size > d.samples {
		size = d.samples + (size-d.samples)*5/8
	}
	var changes [127]int
	g7221.Categorize(list, changes[:1<<p.sizeBits-1], power, size)
	for _, region := range changes[:control] {
		list[region]++
	}
	for _, v := range list {
		if v > g7221.NoiseOnly {
			return audiodec.ErrPacket
		}
	}

	isComplete := true
	for i, number := range list {
		region := (*[regionSize]float32)(dst[i*regionSize:])
		var codes [regionSize]int8
		if isComplete && number < g7221.NoiseOnly {
			isComplete = r.region(&codes, &categories[number])
		}
		if !isComplete {
			codes, number = [regionSize]int8{}, g7221.NoiseOnly
		}
		d.scale(region, &codes, number, rootPowers[power[i]+mostPower])
	}
	return nil
}

// powers reads the power of each region. The result is false if a power is not possible.
//
// Parameters:
//   - p: the part.
//   - power: the powers.
func (r *bitReader) powers(p *part, power []int) bool {
	last := int(r.Bits(6)) - 6
	power[0] = last
	for i := 1; i < len(power); i++ {
		book := i - p.jointStart
		if i < 2*p.jointStart {
			book = max(i/2, 1)
		}
		last += int(r.VLC(powerBooks[min(book, len(powerBooks))-1]))
		if last > mostPower || last < -mostPower {
			return false
		}
		power[i] = last
	}
	return true
}

// region reads the coefficients of a region. The result is false if there is not sufficient data.
//
// Parameters:
//   - codes: the code of each coefficient. It is negative for a negative coefficient.
//   - c: the category.
func (r *bitReader) region(codes *[regionSize]int8, c *category) bool {
	ok := true
	for i := 0; i < regionSize; i += c.size {
		vector := r.VLC(c.book)
		if r.Position() > r.size {
			return false
		}
		list := codes[i : i+c.size]
		for k := len(list) - 1; k >= 0; k-- {
			list[k] = int8(vector % c.levels)
			vector /= c.levels
		}
		for k, v := range list {
			if v == 0 {
				continue
			}
			if ok = ok && r.Position() < r.size; ok && r.Flag() {
				list[k] = -v
			}
		}
	}
	return ok
}

// scale calculates the coefficients of a region. It replaces zeros with noise.
//
// Parameters:
//   - dst: the coefficients.
//   - codes: refer to [bitReader.region].
//   - number: the category.
//   - factor: the factor for the region.
func (d *decoder) scale(dst *[regionSize]float32, codes *[regionSize]int8, number int, factor float32) {
	levels := &g7221.Levels[min(number, g7221.NoiseOnly-1)]
	for i, code := range codes {
		var v float32
		switch {
		case code > 0:
			v = levels[code]
		case code < 0:
			v = -levels[-code]
		default:
			if v = noise[number]; d.random.Next() < 1<<31 {
				v = -v
			}
		}
		dst[i] = v * factor
	}
}

// synthesize changes coefficients to samples. The samples are the second half of d.inverted.
//
// Parameters:
//   - c: the state of the channel.
//   - coefficients: the coefficients.
//   - volume: the volumes of the last frame and of this one.
func (d *decoder) synthesize(c *channel, coefficients []float32, volume *[2]gains) {
	n := d.samples
	d.transform.Real(d.inverted[:2*n], coefficients, 1)
	// The transform gives the halves in the opposite order. The first one, which is for the next frame, has the wrong sign.
	samples, last := d.inverted[n:2*n], c.last[:n]
	factor := powers[volume[1][0]+mostPower]
	for i, v := range samples {
		samples[i] = float32(v*factor*d.window[i]) - float32(last[i]*d.window[n-1-i])
	}
	size := n / gainBlocks
	for i := range gainBlocks {
		if from, to := volume[0][i], volume[0][i+1]; from != 0 || to != 0 {
			d.changeVolume(samples[i*size:][:size], from, to)
		}
	}
	copy(last, d.inverted[:n])
}

// changeVolume changes the volume of a block.
//
// Parameters:
//   - block: the samples.
//   - from, to: the logarithm of the volume at the start and at the end.
func (d *decoder) changeVolume(block []float32, from, to int) {
	factor := powers[from+mostPower]
	if from == to {
		for i := range block {
			block[i] *= factor
		}
		return
	}
	slope := d.slopes[to-from+len(d.slopes)/2]
	for i := range block {
		block[i] *= factor
		factor *= slope
	}
}
