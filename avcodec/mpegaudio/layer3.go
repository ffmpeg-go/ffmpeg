// MPEG Audio decoder, layer 3
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodec_template.c in FFmpeg 9.1.

package mpegaudio

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	bandFrequencies = 18                      // The number of frequencies in each of the 32 bands.
	frequencies     = bands * bandFrequencies // The number of frequencies in a granule.
	shortBlocks     = 2                       // The type of a block that has three short transforms.
	rate8000        = 8                       // The index of the sample rate 8000 Hz, which has special limits.
)

// granule is one half of a frame with a high sample rate, or a full frame with a low sample rate, for one channel.
type granule[T number] struct {
	copied           uint32 // Bits that tell which scale factors are the same as in the first granule.
	size             int    // The number of bits.
	pairs            int    // The number of pairs of large values.
	gain             int
	scaleCompression int // This number gives the sizes of the scale factors.
	blockType        uint32
	mixed            bool // The lowest bands have a long block, and the others have short blocks.
	tables           [3]uint32
	partGains        [3]int // The gains of the three parts of a short block.
	scaleShift       int
	quadTable        uint32
	regions          [3]int // The number of pairs for each table.
	emphasis         uint32 // Add numbers from a table to the scale factors.
	shortStart       int    // The first short band.
	longEnd          int    // The number of long bands.
	scales           [40]uint8
	values           [frequencies]T
}

// layer3 is the memory of the decoder for layer 3.
type layer3[T number] struct {
	granules [maxChannels][2]granule[T]
	memory   [maxChannels][bands][bandFrequencies]T // The second halves of the last blocks.

	// The data of a frame can start in the packets before it. The buffer has the end of these packets and the start of the
	// present one.
	buffer   [lastBufferSize]byte
	size     int    // The number of bytes from the packets before the present one.
	extra    int    // The number of bytes from the present packet.
	packet   source // The remaining part of the packet, while the decoder reads from buffer.
	inBuffer bool   // The decoder reads from buffer.
}

// decodeLayer3 decodes a frame of layer 3. The result is the number of blocks with 32 samples.
//
// Parameters:
//   - data: the packet, without the header.
func (d *frameDecoder[T, O]) decodeLayer3(data []byte) (int, error) {
	granules, begin, err := d.readSideInformation()
	if err == nil {
		d.decodeGranules(data, granules, begin)
	}

	// Keep the end of the data for the next packets.
	l := &d.layer3
	l.size = 0
	if l.inBuffer {
		d.bits.Align()
		if n := (d.bits.size-d.bits.Position())>>3 - l.extra; n >= 0 && n <= backstepSize {
			copy(l.buffer[:], l.buffer[d.bits.Position()>>3:][:n])
			l.size = n
		}
		d.leaveBuffer()
	}
	d.bits.Align()
	n := (d.bits.size-d.bits.Position())>>3 - l.extra
	if n < 0 || n > backstepSize || err != nil {
		n = min(backstepSize, len(data))
	}
	copy(l.buffer[l.size:], data[len(data)-n:])
	l.size += n
	return granules * bandFrequencies, err
}

// leaveBuffer starts to read from the packet.
func (d *frameDecoder[T, O]) leaveBuffer() {
	d.bits, d.layer3.inBuffer, d.layer3.extra = d.layer3.packet, false, 0
}

// readSideInformation reads the parameters of all granules.
//
// The results are the number of granules, and the number of bytes between the start of the data and this packet.
func (d *frameDecoder[T, O]) readSideInformation() (granules, begin int, err error) {
	h, r := &d.header, &d.bits
	if h.LowRate {
		granules, begin = 1, int(r.Bits(8))
		r.Skip(h.Channels)
	} else {
		granules, begin = 2, int(r.Bits(9))
		r.Skip(7 - 2*h.Channels)
		for c := range h.Channels {
			d.layer3.granules[c][0].copied = 0
			d.layer3.granules[c][1].copied = r.Bits(4)
		}
	}
	for i := range granules {
		for c := range h.Channels {
			if err := d.layer3.granules[c][i].read(r, h); err != nil {
				return granules, begin, err
			}
		}
	}
	return granules, begin, nil
}

// read reads the parameters of a granule.
//
// Parameters:
//   - r: the reader.
//   - h: the header of the frame.
func (g *granule[T]) read(r *source, h *Header) error {
	g.size, g.pairs = int(r.Bits(12)), int(r.Bits(9))
	if g.pairs > frequencies/2 {
		return fmt.Errorf("too many large values: %w", avutil.ErrInvalidData)
	}
	g.gain = int(r.Bits(8))
	if h.ModeExtension&(MidSideStereo|intensityStereo) == MidSideStereo {
		g.gain -= 2 // This is the factor 1/sqrt(2).
	}
	if h.LowRate {
		g.scaleCompression = int(r.Bits(9))
	} else {
		g.scaleCompression = int(r.Bits(4))
	}
	if special := r.Flag(); special {
		if g.blockType = r.Bits(2); g.blockType == 0 {
			return fmt.Errorf("invalid type of block: %w", avutil.ErrInvalidData)
		}
		g.mixed = r.Flag()
		g.tables[0], g.tables[1] = r.Bits(5), r.Bits(5)
		for i := range g.partGains {
			g.partGains[i] = int(r.Bits(3))
		}
		g.setUsualRegions(h.RateIndex)
	} else {
		g.blockType, g.mixed = 0, false
		for i := range g.tables {
			g.tables[i] = r.Bits(5)
		}
		first := int(r.Bits(4))
		second := first + int(r.Bits(3))
		starts := &bandStartsLong[h.RateIndex]
		g.regions[0], g.regions[1] = int(starts[first+1]), int(starts[min(second+2, 22)])
	}
	// The regions are limits now. Convert them to sizes.
	g.regions[2] = frequencies / 2
	last := 0
	for i, limit := range g.regions {
		limit = min(limit, g.pairs)
		g.regions[i] = limit - last
		last = limit
	}
	g.setBands(h.RateIndex)

	g.emphasis = 0
	if !h.LowRate {
		g.emphasis = r.Bit()
	}
	g.scaleShift, g.quadTable = int(r.Bit())+1, r.Bit()
	return nil
}

// setUsualRegions sets the limits of the regions for a block that is not a usual long block.
//
// Parameters:
//   - rate: the index of the sample rate.
func (g *granule[T]) setUsualRegions(rate int) {
	switch {
	case g.blockType == shortBlocks && rate != rate8000, g.blockType != shortBlocks && rate <= 2:
		g.regions[0] = 36 / 2
	case g.blockType == shortBlocks:
		g.regions[0] = 72 / 2
	case rate != rate8000:
		g.regions[0] = 54 / 2
	default:
		g.regions[0] = 108 / 2
	}
	g.regions[1] = frequencies / 2
}

// setBands sets the number of long and short bands.
//
// Parameters:
//   - rate: the index of the sample rate.
func (g *granule[T]) setBands(rate int) {
	switch {
	case g.blockType != shortBlocks:
		g.shortStart, g.longEnd = 13, 22
	case !g.mixed:
		g.shortStart, g.longEnd = 0, 0
	case rate <= 2:
		g.shortStart, g.longEnd = 3, 8
	default:
		g.shortStart, g.longEnd = 3, 6
	}
}

// decodeGranules decodes all granules of a frame.
//
// Parameters:
//   - data: the packet, without the header.
//   - count: the number of granules.
//   - begin: refer to [frameDecoder.readSideInformation].
func (d *frameDecoder[T, O]) decodeGranules(data []byte, count, begin int) {
	l, channels := &d.layer3, d.header.Channels
	first := 0
	l.extra = 0
	if !d.adu {
		first = d.startBuffer(data, count, begin)
	}
	for i := first; i < count; i++ {
		for c := range channels {
			g := &l.granules[c][i]
			start := d.bits.Position()
			if d.header.LowRate {
				g.readLowRateScales(&d.bits, d.header.ModeExtension&intensityStereo != 0 && c == 1)
			} else {
				g.readScales(&d.bits, &l.granules[c][0])
			}
			var exponents [frequencies]int16
			g.exponents(&exponents, d.header.RateIndex)
			d.readValues(g, &exponents, start+g.size)
		}
		if d.header.Mode == JointStereo {
			d.joinStereo(&l.granules[0][i], &l.granules[1][i])
		}
		for c := range channels {
			g := &l.granules[c][i]
			g.reorder(d.header.RateIndex)
			g.removeAlias(d.alias)
			d.inverse(g, c, i)
		}
	}
}

// startBuffer goes to the start of the data of the frame, which can be in the packets before this one. If these packets are
// not available, some granules become silent.
//
// Parameters: refer to [frameDecoder.decodeGranules].
//
// The result is the number of the first granule that has data.
func (d *frameDecoder[T, O]) startBuffer(data []byte, count, begin int) (first int) {
	l := &d.layer3
	rest := data[min(d.bits.Position()>>3, len(data)):]
	l.extra = copy(l.buffer[l.size:], rest)
	l.packet, l.inBuffer = d.bits, true
	d.bits = newSource(l.buffer[:l.size+l.extra], l.size+l.extra)
	available := l.size * 8
	for ; first < count && available>>3 < begin; first++ {
		for c := range d.header.Channels {
			g := &l.granules[c][first]
			available += g.size
			g.values = [frequencies]T{}
			d.inverse(g, c, first)
		}
	}
	if skip := available - 8*begin; skip >= d.bits.size-l.extra*8 {
		l.packet.Move(skip - d.bits.size + l.extra*8)
		d.leaveBuffer()
	} else {
		d.bits.Move(skip)
	}
	return first
}

// ScaleSizes contains the sizes of the scale factors for the lower and the higher bands.
var ScaleSizes = [2][16]uint8{
	{0, 0, 0, 0, 3, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4},
	{0, 1, 2, 3, 0, 1, 2, 3, 1, 2, 3, 1, 2, 3, 2, 3},
}

// readScales reads the scale factors for a sample rate of MPEG-1.
//
// Parameters:
//   - r: the reader.
//   - first: the first granule of the frame for the same channel.
func (g *granule[T]) readScales(r *source, first *granule[T]) {
	low, high := int(ScaleSizes[0][g.scaleCompression]), int(ScaleSizes[1][g.scaleCompression])
	at := 0
	// next reads some scale factors.
	next := func(count, size int) {
		for range count {
			g.scales[at] = uint8(r.Bits(size))
			at++
		}
	}
	if g.blockType == shortBlocks {
		if g.mixed {
			next(17, low)
		} else {
			next(18, low)
		}
		next(18, high)
		next(3, 0)
		return
	}
	for i, count := range [4]int{6, 5, 5, 5} {
		switch {
		case g.copied&(8>>i) != 0:
			copy(g.scales[at:at+count], first.scales[at:])
			at += count
		case i < 2:
			next(count, low)
		default:
			next(count, high)
		}
	}
	g.scales[at] = 0
}

// splitScale separates the sizes of the scale factors for a low sample rate.
//
// Parameters:
//   - v: the number that contains the sizes.
//   - bases: the bases of the last three sizes, or 1 for a size that does not exist.
func splitScale(v int, bases [3]int) (sizes [4]int) {
	for i := 2; i >= 0; i-- {
		sizes[i+1] = v % bases[i]
		v /= bases[i]
	}
	sizes[0] = v
	return sizes
}

// readLowRateScales reads the scale factors for a sample rate of MPEG-2.
//
// Parameters:
//   - r: the reader.
//   - intensity: true for the right channel of intensity stereo.
func (g *granule[T]) readLowRateScales(r *source, intensity bool) {
	v, kind := g.scaleCompression, 0
	var sizes [4]int
	switch {
	case intensity && v>>1 < 180:
		sizes, kind = splitScale(v>>1, [3]int{6, 6, 1}), 3
	case intensity && v>>1 < 244:
		sizes, kind = splitScale(v>>1-180, [3]int{4, 4, 1}), 4
	case intensity:
		sizes, kind = splitScale(v>>1-244, [3]int{3, 1, 1}), 5
	case v < 400:
		sizes, kind = splitScale(v, [3]int{5, 4, 4}), 0
	case v < 500:
		sizes, kind = splitScale(v-400, [3]int{5, 4, 1}), 1
	default:
		sizes, kind = splitScale(v-500, [3]int{3, 1, 1}), 2
		g.emphasis = 1
	}
	block := 0
	if g.blockType == shortBlocks {
		if block = 1; g.mixed {
			block = 2
		}
	}
	at := 0
	for i, count := range LowRateFactors[kind][block] {
		for range count {
			g.scales[at] = uint8(r.Bits(sizes[i]))
			at++
		}
	}
	clear(g.scales[at:])
}

// Emphasis contains the numbers that the emphasis of a granule adds to the scale factors.
var Emphasis = [22]uint8{11: 1, 1, 1, 1, 2, 2, 3, 3, 3, 2}

// emphasisTable contains the numbers to add for each value of the field emphasis of a granule.
var emphasisTable = [2][22]uint8{1: Emphasis}

// exponents calculates the exponent of each frequency from the scale factors.
//
// Parameters:
//   - dst: the exponents. They are 4 times the exponent of 2, plus 400.
//   - rate: the index of the sample rate.
func (g *granule[T]) exponents(dst *[frequencies]int16, rate int) {
	at, gain := 0, g.gain-210+400
	// next sets the exponent of a band.
	next := func(count uint8, exponent int) {
		for i := range dst[at : at+int(count)] {
			dst[at+i] = int16(exponent)
		}
		at += int(count)
	}
	for i := range g.longEnd {
		next(bandSizesLong[rate][i], gain-int(g.scales[i]+emphasisTable[g.emphasis][i])<<g.scaleShift)
	}
	k := g.longEnd
	for i := g.shortStart; i < 13; i++ {
		for _, part := range g.partGains {
			next(bandSizesShort[rate][i], gain-part<<3-int(g.scales[k])<<g.scaleShift)
			k++
		}
	}
}

// reorder changes the order of the values in short blocks. In the stream, a band has all values of the first part, and then
// those of the second and the third part.
//
// Parameters:
//   - rate: the index of the sample rate.
func (g *granule[T]) reorder(rate int) {
	if g.blockType != shortBlocks {
		return
	}
	at := 0
	if g.mixed {
		if at = 36; rate == rate8000 {
			at = 72
		}
	}
	var tmp [frequencies]T
	for i := g.shortStart; i < 13; i++ {
		size := int(bandSizesShort[rate][i])
		if at+3*size > frequencies {
			return
		}
		band := g.values[at:][:3*size]
		first, second, third := band[:size], band[size:][:size], band[2*size:][:size]
		for j, v := range first {
			tmp[3*j], tmp[3*j+1], tmp[3*j+2] = v, second[j], third[j]
		}
		copy(band, tmp[:])
		at += 3 * size
	}
}

// joinStereo converts the values of joint stereo to the values of the left and the right channel.
//
// Parameters:
//   - left, right: the granules of the two channels.
func (d *frameDecoder[T, O]) joinStereo(left, right *granule[T]) {
	extension := d.header.ModeExtension
	if extension&intensityStereo == 0 {
		if extension&MidSideStereo != 0 {
			// The gain already contains the factor 1/sqrt(2).
			for i, a := range &left.values {
				b := right.values[i]
				left.values[i], right.values[i] = a+b, a-b
			}
		}
		return
	}
	table, limit := d.intensity, uint8(7)
	if d.header.LowRate {
		table, limit = &d.lowIntensity[right.scaleCompression&1], 16
	}
	at := frequencies
	// join converts one band. The bands above the last band with values in the right channel have intensity stereo.
	join := func(size uint8, scaleIndex int, found *bool) {
		at -= int(size)
		a, b := left.values[at:][:size], right.values[at:][:size]
		for i := 0; i < len(b) && !*found; i++ {
			*found = b[i] != 0
		}
		if s := right.scales[scaleIndex]; !*found && s < limit {
			for i, v := range a {
				a[i], b[i] = scaleLong(v, table[0][s]), scaleLong(v, table[1][s])
			}
		} else if extension&MidSideStereo != 0 {
			root := longFactor[T](0.70710678118654752440)
			for i, v := range a {
				a[i], b[i] = scaleLong(v+b[i], root), scaleLong(v-b[i], root)
			}
		}
	}
	rate := d.header.RateIndex
	var found [3]bool
	k := (13-right.shortStart)*3 + right.longEnd - 3
	for i := 12; i >= right.shortStart; i-- {
		if i != 11 { // The last band uses the scale factor of the band before it.
			k -= 3
		}
		for part := 2; part >= 0; part-- {
			join(bandSizesShort[rate][i], k+part, &found[part])
		}
	}
	any := found[0] || found[1] || found[2]
	for i := right.longEnd - 1; i >= 0; i-- {
		join(bandSizesLong[rate][i], min(i, 20), &any)
	}
}

// removeAlias corrects the frequencies near the limits of the bands.
//
// Parameters:
//   - table: the factors.
func (g *granule[T]) removeAlias(table *[8][4]T) {
	limits := bands - 1
	if g.blockType == shortBlocks {
		if !g.mixed {
			return
		}
		limits = 1
	}
	for i := range limits {
		low, high := (*[8]T)(g.values[bandFrequencies*i+10:]), (*[8]T)(g.values[bandFrequencies*(i+1):])
		for j, f := range table {
			a, b := low[7-j], high[j]
			if isFixed[T]() {
				sum := scale(a+b, f[0], 1)
				low[7-j], high[j] = 4*(sum-scale(b, f[2], 1)), 4*(sum+scale(a, f[3], 1))
			} else {
				low[7-j], high[j] = T(a*f[0])-T(b*f[1]), T(a*f[1])+T(b*f[0])
			}
		}
	}
}

// inverse does the inverse transform of a granule.
//
// Parameters:
//   - g: the granule. The function changes its values.
//   - channel: the channel.
//   - number: the number of the granule in the frame.
func (d *frameDecoder[T, O]) inverse(g *granule[T], channel, number int) {
	// Find the last band that is not empty. The first two bands always go through the transform. As in FFmpeg, a band with
	// negative zeros is not empty.
	last := frequencies - 1
	for last >= 2*bandFrequencies && math.Float32bits(float32(g.values[last])) == 0 {
		last--
	}
	used := last/bandFrequencies + 1
	long := used
	if g.blockType == shortBlocks {
		if long = 0; g.mixed {
			long = 2
		}
	}
	samples, memory := d.bandSamples[channel][bandFrequencies*number:], &d.layer3.memory[channel]
	dst := asSlice(samples[:bandFrequencies])
	for band := range bands {
		m := &memory[band]
		if band >= used {
			for i, v := range m {
				dst[bands*i+band] = v
			}
			*m = [bandFrequencies]T{}
			continue
		}
		values := (*[bandFrequencies]T)(g.values[bandFrequencies*band:])
		kind := g.blockType
		if g.mixed && band < 2 {
			kind = 0
		}
		window := &d.windows[kind+4*uint32(band&1)]
		if band < long {
			transformLong(dst[band:], m, values, window)
		} else {
			transformThree(dst[band:], m, values, window)
		}
	}
}
