// WMA 9/3/PRO compatible decoder
// Copyright (c) 2007 Baptiste Coudurier, Benjamin Larsson, Ulion
// Copyright (c) 2008 - 2011 Sascha Sommer, Benjamin Larsson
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

// Ported to Go from libavcodec/wmaprodec.c in FFmpeg 9.1.

package wma

import (
	"encoding/binary"
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	proLeastBits  = 6 // The binary logarithm of the smallest tile and of the largest one.
	proMostBits   = 13
	largestTile   = 1 << proMostBits
	maxProBands   = len(proFrequencies)
	largestProBuf = 32768 // The largest number of bytes of a frame.
)

// proCodes has the variable-length codes of WMA Pro.
type proCodes struct {
	scales, scaleRuns         *bitio.VLC
	coefficients              [2]coefficientBook
	vector4, vector2, vector1 *bitio.VLC // The codes for groups of coefficients.
}

// proBooks returns the codes of WMA Pro.
var proBooks = sync.OnceValue(func() *proCodes {
	b := &proCodes{
		scales:    pairBook(scaleCodes[:]),
		scaleRuns: pairBook(scaleRunCodes[:]),
		vector4:   bitio.MustVLC(9, bitio.CodesFromLengths(vectorLengths4[:], vectorSymbols4[:])),
		vector2:   pairBook(vectorCodes2[:]),
		vector1:   pairBook(vectorCodes1[:]),
	}
	b.coefficients[0].codes = bitio.MustVLC(9, bitio.CodesFromLengths(proLengths0[:], proSymbols0[:]))
	b.coefficients[1].codes = pairBook(proCodes1[:])
	for i, zeros := range proZeros0 {
		b.coefficients[0].runs = append(b.coefficients[0].runs, run{zeros, proLevels0[i]})
	}
	for i, zeros := range proZeros1 {
		b.coefficients[1].runs = append(b.coefficients[1].runs, run{zeros, proLevels1[i]})
	}
	return b
})

// pairBook makes a table from symbols and their lengths.
//
// Parameters:
//   - pairs: the symbol and the length of each code.
func pairBook[T uint8 | int16](pairs [][2]T) *bitio.VLC {
	symbols, lengths := make([]T, len(pairs)), make([]int8, len(pairs))
	for i, pair := range pairs {
		symbols[i], lengths[i] = pair[0], int8(pair[1])
	}
	return bitio.MustVLC(9, bitio.CodesFromLengths(lengths, symbols))
}

// proSize has the parameters for one size of a tile.
type proSize struct {
	bands   []int               // The first coefficient of each band, and the position after the last band.
	sources [][maxProBands]int8 // For each size, the band there that has the same frequencies as a band here.
}

// proTransform changes the coefficients of a tile to samples.
type proTransform struct {
	transform *tx.Transform[float32]
	window    []float32
}

// proChannel has the state of a channel.
type proChannel struct {
	lastSize int  // The number of samples in the last tile.
	isFirst  bool // This is the first tile of the channel in the frame.
	hasData  bool // The present tile has coefficients.
	gain     int  // The gain of the present tile, in dB.

	hasScales    bool                // The frame had scale factors before.
	saved        [2][maxProBands]int // The last scale factors from the stream, and those that agree with the size of the tile.
	last         int                 // The index of the last scale factors from the stream.
	lastTable    int                 // The index of the size of the tile that had these factors.
	scales       *[maxProBands]int   // The scale factors of the present tile.
	largestScale int
	step         int // The value of a scale factor of 1, in dB.

	vectors int       // The number of coefficients that have codes for groups.
	samples []float32 // The coefficients and then the samples of the present tile. It is a part of output.
	output  [largestTile + largestTile/2]float32
}

// proGroup is a group of channels that a matrix mixes.
type proGroup struct {
	channels    []int
	isMixed     bool
	mixesBand   [maxProBands]bool
	matrix      [maxProChannels * maxProChannels]float32
	channelList [maxProChannels]int // The memory for channels.
}

// proStream decodes a stream of WMA Pro, or one of the streams of XMA.
type proStream struct {
	packets
	tiling
	// planes returns the memory for the samples of the next frame.
	planes func() [][]float32

	sampleBits int
	hasRange   bool
	sizes      []proSize
	transforms [proMostBits - proLeastBits + 1]proTransform
	channel    []proChannel
	groups     [maxProChannels]proGroup

	isFirst   bool // The decoder must remove the next frame, because it is not complete.
	trimStart int  // The number of samples to remove at the start and at the end of the frame.
	trimEnd   int

	channelList [maxProChannels]int
	scaled      [largestTile]float32
}

// newProStream makes the decoder for a stream.
//
// Parameters:
//   - kind: the codec.
//   - packetSize: the number of bytes in a packet.
//   - flags: the flags in the header of the stream.
//   - rate: the sample rate.
//   - sampleBits: the number of bits of a sample before the encoder.
//   - channels: the number of channels.
func newProStream(kind kind, packetSize int, flags uint32, rate, sampleBits, channels int) (*proStream, error) {
	frameSize := 9
	if kind == kindPro {
		frameSize = frameBits(rate, 3, flags)
	} else {
		rate = xmaRate(rate)
	}
	if frameSize > proMostBits || sampleBits < 1 || sampleBits > 32 || rate <= 0 || bits.Len(uint(packetSize)) > 22 {
		return nil, audiodec.ErrHeader
	}
	if channels < 1 || channels > maxProChannels {
		return nil, audiodec.ErrChannels
	}
	tiling, err := newTiling(frameSize, flags, channels)
	if err != nil {
		return nil, err
	}
	if tiling.smallest < 1<<proLeastBits {
		return nil, audiodec.ErrHeader
	}
	s := &proStream{
		packets: newPackets(kind, packetSize, flags, largestProBuf), tiling: tiling, sampleBits: sampleBits,
		hasRange: flags&flagRange != 0, channel: make([]proChannel, channels), isFirst: true,
	}
	s.decode = s.decodeFrame
	for i := range s.channel {
		s.channel[i].lastSize = s.frameSize
	}
	for size := s.frameSize; size >= s.smallest; size /= 2 {
		s.sizes = append(s.sizes, proSize{bands: proBands(size, rate)})
	}
	for i := range s.sizes {
		s.sizes[i].sources = findBands(s.sizes, i)
	}
	for i := range s.transforms {
		size := 1 << (proLeastBits + i)
		if size < s.smallest || size > s.frameSize {
			continue
		}
		t := &s.transforms[i]
		scale := 1 / float64(size/2) / float64(int64(1)<<(sampleBits-1))
		if t.transform, err = tx.New[float32](tx.MDCT, size, true, scale, 0); err != nil {
			return nil, err
		}
		t.window = make([]float32, size)
		audiodsp.SineWindow(t.window)
	}
	return s, nil
}

// xmaRate returns the sample rate that gives the bands of XMA.
//
// Parameters:
//   - rate: the sample rate of the stream.
func xmaRate(rate int) int {
	switch {
	case rate > 44100:
		return 48000
	case rate > 32000:
		return 44100
	case rate > 24000:
		return 32000
	default:
		return 24000
	}
}

// proBands returns the first coefficient of each band, and the position after the last band.
//
// Parameters:
//   - size: the number of coefficients.
//   - rate: the sample rate.
func proBands(size, rate int) []int {
	bands := []int{0}
	for _, frequency := range proFrequencies {
		end := (size*2*frequency/rate + 2) &^ 3
		if end > bands[len(bands)-1] {
			bands = append(bands, end)
		}
		if end >= size {
			break
		}
	}
	bands[len(bands)-1] = size
	return bands
}

// findBands finds the band with the same frequencies in tiles with a different size.
//
// Parameters:
//   - sizes: the bands of each size. Each one is the half of the size before it.
//   - index: the size for which to find the bands.
func findBands(sizes []proSize, index int) [][maxProBands]int8 {
	bands := sizes[index].bands
	sources := make([][maxProBands]int8, len(sizes))
	for b := range len(bands) - 1 {
		middle := (bands[b] + bands[b+1] - 1) << index >> 1
		for other := range sources {
			source := 0
			for sizes[other].bands[source+1]<<other < middle {
				source++
			}
			sources[other][b] = int8(source)
		}
	}
	return sources
}

// flush removes the effect of the packets before the next one.
func (s *proStream) flush() {
	for i := range s.channel {
		clear(s.channel[i].output[:s.frameSize])
	}
	s.isLost, s.isFirst, s.skip = true, true, 0
}

// decodeFrame decodes a frame. If it is not the first one, the function writes its samples to the memory from planes.
//
// Parameters:
//   - r: the data.
func (s *proStream) decodeFrame(r *bitio.Reader) (more bool) {
	size := 0
	if s.hasSizes {
		size = int(r.Bits(s.sizeBits))
	}
	isFixed := s.most == 1 || r.Flag()
	if s.readTiles(r, isFixed, false, s.readTileSize) != nil {
		s.isLost = true
		return false
	}
	if len(s.channel) > 1 && r.Flag() && r.Flag() {
		r.Skip(4 * len(s.channel) * len(s.channel)) // A transform that the decoder does not use.
	}
	if s.hasRange {
		r.Skip(8)
	}
	if r.Flag() {
		n := bits.Len(uint(s.frameSize))
		if r.Flag() {
			s.trimStart = int(r.Bits(n))
		}
		if r.Flag() {
			s.trimEnd = int(r.Bits(n))
		}
	} else {
		s.trimStart, s.trimEnd = 0, 0
	}

	for i := range s.channel {
		s.channel[i].hasScales, s.channel[i].isFirst = false, true
	}
	for isLast := false; !isLast; {
		var block tile
		var channels []int
		block, channels, isLast = s.nextTile(s.channelList[:0])
		if s.decodeTile(r, block, channels) != nil {
			s.isLost = true
			return false
		}
	}
	var planes [][]float32
	if !s.isFirst {
		planes = s.planes()
	}
	for i := range s.channel {
		output := s.channel[i].output[:s.frameSize*3/2]
		if !s.isFirst {
			copy(planes[i], output[:s.frameSize])
		}
		copy(output, output[s.frameSize:])
	}
	s.isFirst = false
	return s.endFrame(r, size)
}

// readTileSize reads the number of samples in a tile.
//
// Parameters:
//   - r: the data.
func (s *proStream) readTileSize(r *bitio.Reader) int {
	n := bits.Len(uint(bits.Len(uint(s.most)) - 1)) // The number of bits in the binary logarithm of the number of tiles.
	if s.most == 4 || s.most == 16 {
		if !r.Flag() {
			return s.frameSize
		}
		return s.frameSize >> (1 + r.Bits(n-1))
	}
	return s.frameSize >> r.Bits(n)
}

// decodeTile decodes one tile for some channels and adds it to the output.
//
// Parameters:
//   - r: the data.
//   - block: the tile.
//   - channels: the channels.
func (s *proStream) decodeTile(r *bitio.Reader, block tile, channels []int) error {
	table := bits.Len(uint(s.frameSize/block.size)) - 1
	size := &s.sizes[table]
	for _, i := range channels {
		c := &s.channel[i]
		c.samples = c.output[s.frameSize/2+block.start:][:block.size]
	}

	if r.Flag() { // There is an extension that the decoder does not use.
		count := int(r.Bits(2))
		if count == 0 {
			count = int(r.Bits(int(r.Bits(4)))) + 1
		}
		if r.Position()+count > s.savedBits {
			return errBlock
		}
		r.Skip(count)
	}
	if r.Flag() {
		return errBlock
	}
	groups, err := s.readGroups(r, channels, len(size.bands)-1)
	if err != nil {
		return err
	}
	hasData := false
	for _, i := range channels {
		s.channel[i].hasData = r.Flag()
		hasData = hasData || s.channel[i].hasData
	}
	hasVectorSizes := false
	if hasData {
		if hasVectorSizes, err = s.readGains(r, channels, block.size); err != nil {
			return err
		}
		if err := s.readScales(r, channels, table); err != nil {
			return err
		}
	}
	for _, i := range channels {
		if c := &s.channel[i]; c.hasData && r.Position() < s.savedBits {
			c.readCoefficients(r, hasVectorSizes)
		} else {
			clear(c.samples)
		}
	}
	if hasData {
		for i := range groups {
			s.mix(&groups[i], size.bands)
		}
		transform := s.transforms[bits.Len(uint(block.size))-1-proLeastBits].transform
		scaled := s.scaled[:block.size]
		for _, i := range channels {
			c := &s.channel[i]
			for b, start := range size.bands[:len(size.bands)-1] {
				end := size.bands[b+1]
				factor := proFactor(c.gain - (c.largestScale-c.scales[b])*c.step)
				audiodsp.Scale.Best(scaled[start:end], c.samples[start:end], factor)
			}
			transform.Real(c.samples, scaled, 1)
		}
	}
	for _, i := range channels {
		s.addTile(&s.channel[i], block)
	}
	return nil
}

// These are the usual values of the argument of proFactor.
const (
	leastGain = -256
	mostGain  = 255
)

// proFactors has the results of proFactor for the usual arguments. The calculation is slow.
var proFactors = sync.OnceValue(func() *[mostGain - leastGain + 1]float32 {
	var table [mostGain - leastGain + 1]float32
	for i := range table {
		table[i] = exactFactor(i + leastGain)
	}
	return &table
})

// proFactor changes a gain to a factor.
//
// Parameters:
//   - gain: the gain in dB.
func proFactor(gain int) float32 {
	if gain >= leastGain && gain <= mostGain {
		return proFactors()[gain-leastGain]
	}
	return exactFactor(gain)
}

// exactFactor calculates the result of proFactor.
//
// Parameters:
//   - gain: the gain in dB.
func exactFactor(gain int) float32 { return float32(libm.Exp10(float64(gain) / 20)) }

// addTile joins a tile with the tile before it.
//
// Parameters:
//   - c: the channel.
//   - block: the tile.
func (s *proStream) addTile(c *proChannel, block tile) {
	size := min(c.lastSize, block.size) // The shorter tile gives the window.
	window := s.transforms[bits.Len(uint(size))-1-proLeastBits].window
	both := c.output[s.frameSize/2+block.start-size/2:][:size]
	audiodsp.Overlap.Best(both, both[:size/2], both[size/2:], window)
	c.lastSize, c.isFirst = block.size, false
}

// readGains reads the gain of each channel, and the number of coefficients that have codes for groups.
//
// Parameters:
//   - r: the data.
//   - channels: the channels of the tile.
//   - size: the number of samples in the tile.
func (s *proStream) readGains(r *bitio.Reader, channels []int, size int) (hasVectorSizes bool, err error) {
	hasVectorSizes = r.Flag()
	for _, i := range channels {
		vectors := size
		if hasVectorSizes {
			vectors = int(r.Bits(bits.Len(uint(size+3)/4))) * 4
		}
		if vectors > size {
			return false, errBlock
		}
		s.channel[i].vectors = vectors
	}

	const least, most = -32, 31 // The gain continues after these values.
	step := int(r.Signed(6))
	gain := 90*s.sampleBits>>4 + step
	if step == least || step == most {
		sum, last := 0, step
		for r.Position()+5 < s.savedBits {
			if last = int(r.Bits(5)); last != 31 {
				break
			}
			sum += last
		}
		sum += last // If the data comes to an end, FFmpeg adds the last number again.
		if step == least {
			sum = -sum
		}
		gain += sum
	}
	if len(channels) == 1 {
		s.channel[channels[0]].gain = gain
		return hasVectorSizes, nil
	}
	n := int(r.Bits(3))
	for _, i := range channels {
		c := &s.channel[i]
		c.gain = gain
		if r.Flag() {
			c.gain += int(r.Bits(n)) + 1
		}
	}
	return hasVectorSizes, nil
}

// readGroups reads how the encoder mixed the channels.
//
// Parameters:
//   - r: the data.
//   - channels: the channels of the tile.
//   - bands: the number of bands.
func (s *proStream) readGroups(r *bitio.Reader, channels []int, bands int) ([]proGroup, error) {
	if len(s.channel) == 1 {
		return nil, nil
	}
	if r.Flag() {
		return nil, errBlock
	}
	var isGrouped [maxProChannels]bool
	count := 0
	for left := len(channels); left > 0 && count < len(channels); count++ {
		g := &s.groups[count]
		g.channels, g.isMixed = g.channelList[:0], false
		for _, i := range channels {
			if !isGrouped[i] && (left <= 2 || r.Flag()) {
				isGrouped[i] = true
				g.channels = append(g.channels, i)
			}
		}
		left -= len(g.channels)
		if err := s.readMatrix(r, g); err != nil {
			return nil, err
		}
		if g.isMixed {
			all := r.Flag()
			for b := range g.mixesBand[:bands] {
				g.mixesBand[b] = all || r.Flag()
			}
		}
	}
	return s.groups[:count], nil
}

// readMatrix reads the matrix of a group.
//
// Parameters:
//   - r: the data.
//   - g: the group.
func (s *proStream) readMatrix(r *bitio.Reader, g *proGroup) error {
	const half = 0.70703125 // The square root of 1/2, with less accuracy.
	n := len(g.channels)
	switch {
	case n < 2:
	case n == 2:
		if r.Flag() {
			if r.Flag() {
				return errBlock
			}
			return nil
		}
		g.isMixed = true
		if len(s.channel) == 2 {
			copy(g.matrix[:], []float32{1, -1, 1, 1})
		} else {
			copy(g.matrix[:], []float32{half, -half, half, half})
		}
	case r.Flag():
		g.isMixed = true
		if r.Flag() {
			g.readRotations(r)
		} else if start := (n - 1) * n * (2*n - 1) / 6; start+n*n <= len(fixedMatrices) {
			copy(g.matrix[:], fixedMatrices[start:][:n*n])
		}
	}
	return nil
}

// readRotations calculates a matrix from angles.
//
// Parameters:
//   - r: the data.
func (g *proGroup) readRotations(r *bitio.Reader) {
	n := len(g.channels)
	var angles [maxProChannels * maxProChannels]int
	for i := range n * (n - 1) / 2 {
		angles[i] = int(r.Bits(6))
	}
	clear(g.matrix[:n*n])
	for i := range n {
		g.matrix[i*n+i] = -1
		if r.Flag() {
			g.matrix[i*n+i] = 1
		}
	}
	next := angles[:]
	for i := 1; i < n; i++ {
		row := g.matrix[i*n:][:n]
		for x := range i {
			angle := next[x]
			sin, cos := proSine(angle), proSine(angle+32)
			other := g.matrix[x*n:][:n]
			for y := range i + 1 {
				a, b := other[y], row[y]
				other[y] = float32(a*sin) - float32(b*cos)
				row[y] = float32(a*cos) + float32(b*sin)
			}
		}
		next = next[i:]
	}
}

// proSine returns the sine of an angle.
//
// Parameters:
//   - angle: the angle in units of pi/64, from 0 to 96.
func proSine(angle int) float32 {
	quarter := func(i int) float32 { return float32(libm.Sin(float64(float64(i)*math.Pi) / 64)) }
	switch {
	case angle <= 32:
		return quarter(angle)
	case angle < 64:
		return quarter(64 - angle)
	default:
		return -quarter(angle - 64)
	}
}

// mix replaces the channels of a group with their mixes.
//
// Parameters:
//   - g: the group.
//   - bands: the first coefficient of each band, and the position after the last band.
func (s *proStream) mix(g *proGroup, bands []int) {
	if !g.isMixed {
		return
	}
	n := len(g.channels)
	var planes [maxProChannels][]float32
	for b, start := range bands[:len(bands)-1] {
		size := bands[b+1] - start
		for i, c := range g.channels {
			planes[i] = s.channel[c].samples[start:][:size]
		}
		switch {
		case g.mixesBand[b] && n == 2:
			second := planes[1]
			m := &g.matrix
			for i, v := range planes[0] {
				w := second[i]
				planes[0][i] = float32(v*m[0]) + float32(w*m[1])
				second[i] = float32(v*m[2]) + float32(w*m[3])
			}
		case g.mixesBand[b]:
			mixMany(planes[:n], g.matrix[:n*n])
		case len(s.channel) == 2:
			const root = 181.0 / 128 // The square root of 2, with less accuracy.
			for _, plane := range planes[:n] {
				audiodsp.Scale.Best(plane, plane, root)
			}
		}
	}
}

// mixMany multiplies the samples of some channels by a matrix.
//
// Parameters:
//   - planes: the samples of each channel.
//   - matrix: one row for each channel.
func mixMany(planes [][]float32, matrix []float32) {
	var values [maxProChannels]float32
	n := len(planes)
	for i := range planes[0] {
		for c := range planes {
			values[c] = planes[c][i]
		}
		for c := range planes {
			var sum float32
			for j, factor := range matrix[c*n:][:n] {
				sum += float32(values[j] * factor)
			}
			planes[c][i] = sum
		}
	}
}

// readScales reads the scale factors of the channels.
//
// Parameters:
//   - r: the data.
//   - channels: the channels of the tile.
//   - table: the index of the size of the tile.
func (s *proStream) readScales(r *bitio.Reader, channels []int, table int) error {
	size := &s.sizes[table]
	bands := len(size.bands) - 1
	for _, i := range channels {
		c := &s.channel[i]
		c.scales = &c.saved[1-c.last]
		scales := c.scales[:bands]
		if c.hasScales {
			last := &c.saved[c.last]
			for b, source := range size.sources[c.lastTable][:bands] {
				scales[b] = last[source]
			}
		}
		if c.isFirst || r.Flag() {
			if !c.hasScales {
				c.step = int(r.Bits(2)) + 1
				v := 45 / c.step
				for b := range scales {
					v += int(r.VLC(proBooks().scales)) - 60
					scales[b] = v
				}
			} else if err := readScaleChanges(r, scales); err != nil {
				return err
			}
			c.last, c.lastTable, c.hasScales = 1-c.last, table, true
		}
		c.largestScale = scales[0]
		for _, v := range scales[1:] {
			c.largestScale = max(c.largestScale, v)
		}
	}
	return nil
}

// readScaleChanges changes the scale factors from an earlier tile.
//
// Parameters:
//   - r: the data.
//   - scales: the scale factors.
func readScaleChanges(r *bitio.Reader, scales []int) error {
	for b := 0; b < len(scales); b++ {
		var level int
		switch symbol := r.VLC(proBooks().scaleRuns); {
		case symbol < 0:
			return errBlock
		case symbol == symbolEnd:
			return nil
		case symbol == symbolEscape:
			level = int(r.Bits(8))
			b += int(r.Bits(5))
		default:
			level = int(scaleRunLevels[symbol])
			b += int(scaleRunZeros[symbol])
		}
		if !r.Flag() {
			level = -level
		}
		if b >= len(scales) {
			return errBlock
		}
		scales[b] += level
	}
	return nil
}

// readLarge reads a large number.
//
// Parameters:
//   - r: the data.
func readLarge(r *bitio.Reader) uint32 {
	switch {
	case !r.Flag():
		return r.Bits(8)
	case !r.Flag():
		return r.Bits(16)
	case !r.Flag():
		return r.Bits(24)
	default:
		return r.Bits(31)
	}
}

// readCoefficients reads the coefficients of a tile. An error in the data ends the coefficients, but not the frame.
//
// Parameters:
//   - r: the data.
//   - hasVectorSizes: the number of coefficients in groups is exact. If not, the groups end after many zeros.
func (c *proChannel) readCoefficients(r *bitio.Reader, hasVectorSizes bool) {
	books, book := proBooks(), &proBooks().coefficients[r.Bit()]
	samples := c.samples
	zeros, limit := 0, len(samples)>>8
	i := 0
	for (hasVectorSizes || zeros <= limit) && i+3 < c.vectors {
		values := books.readVector(r)
		for j, v := range values {
			if v == 0 {
				zeros++
			} else {
				if zeros <= limit { // After too many zeros, the count does not start again.
					zeros = 0
				}
				if !r.Flag() {
					v = -v
				}
			}
			samples[i+j] = v
		}
		i += len(values)
	}
	if i < len(samples) {
		clear(samples[i:])
		n := bits.Len(uint(len(samples) - 1))
		_ = book.read(r, samples, i, len(samples), func(r *bitio.Reader) (zeros int, level int32, err error) {
			level = int32(readLarge(r))
			switch {
			case !r.Flag():
			case !r.Flag():
				zeros = int(r.Bits(2)) + 1
			case !r.Flag():
				zeros = int(r.Bits(n)) + 4
			default:
				err = errCoefficients
			}
			return zeros, level, err
		})
	}
}

// readVector reads four coefficients without their signs.
//
// Parameters:
//   - r: the data.
func (b *proCodes) readVector(r *bitio.Reader) (values [4]float32) {
	if symbol := r.VLC(b.vector4); symbol > 0 {
		symbol--
		return [4]float32{float32(symbol >> 12), float32(symbol >> 8 & 15), float32(symbol >> 4 & 15), float32(symbol & 15)}
	}
	for i := 0; i < len(values); i += 2 {
		if symbol := r.VLC(b.vector2); symbol > 0 {
			symbol--
			values[i], values[i+1] = float32(symbol>>4), float32(symbol&15)
			continue
		}
		for j := range values[i : i+2] {
			v := uint32(r.VLC(b.vector1))
			if v == uint32(len(vectorCodes1)-1) {
				v += readLarge(r)
			}
			values[i+j] = float32(v)
		}
	}
	return values
}

// proDecoder converts packets of WMA Pro to frames.
type proDecoder struct {
	audiodec.Base
	stream *proStream
}

// newProDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newProDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header, err := parseHeader(stream)
	if err != nil {
		return nil, err
	}
	d := &proDecoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar)}
	d.Stream.Layout = header.layout(avutil.ChannelLayout{Channels: stream.Layout.Channels})
	if d.Channels() > stream.Layout.Channels {
		return nil, audiodec.ErrChannels
	}
	d.stream, err = newProStream(kindPro, stream.BlockAlign, header.flags, stream.SampleRate, header.sampleBits, d.Channels())
	if err != nil {
		return nil, err
	}
	d.stream.planes = func() [][]float32 { return audiodec.Planes[float32](d.NewFrame(d.stream.frameSize)) }
	return d, nil
}

// Flush removes the effect of the packets before the next one.
func (d *proDecoder) Flush() { d.stream.flush() }

// Decode implements [avcodec.Decoder].
func (d *proDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decodeFrame)
}

// decodeFrame decodes the next frame of a packet.
//
// Parameters:
//   - data: the packet, from the position of the frame.
func (d *proDecoder) decodeFrame(data []byte) (used int, err error) {
	return d.Until(data, func(data []byte) (int, error) {
		used, err := d.stream.next(data)
		if f := d.Frame(); err == nil && f != nil {
			start, end := d.stream.trimStart, d.stream.trimEnd
			if start+end < f.Samples {
				f.Trim(start, f.Samples-start-end, avutil.Rational{})
			} else {
				d.Discard()
			}
		}
		d.stream.trimStart, d.stream.trimEnd = 0, 0
		return used, err
	})
}

// header has the information from the header of WMA Pro and WMA Lossless.
type header struct {
	sampleBits int
	mask       uint32 // The channels, or zero.
	flags      uint32
}

// parseHeader reads the header.
//
// Parameters:
//   - stream: the format of the stream.
func parseHeader(stream *avcodec.Parameters) (h header, err error) {
	data := stream.Extradata
	if len(data) < 18 || stream.BlockAlign <= 0 {
		return h, audiodec.ErrHeader
	}
	h.sampleBits = int(binary.LittleEndian.Uint16(data) & 0xFF)
	h.mask = binary.LittleEndian.Uint32(data[2:])
	h.flags = uint32(binary.LittleEndian.Uint16(data[14:]))
	return h, nil
}

// layout returns the layout of the channels.
//
// Parameters:
//   - other: the layout if the header has none.
func (h header) layout(other avutil.ChannelLayout) avutil.ChannelLayout {
	if h.mask == 0 {
		return other
	}
	return avutil.LayoutFromMask(uint64(h.mask))
}
