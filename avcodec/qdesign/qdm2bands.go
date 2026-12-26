// Frequency bands of the QDM2 compatible decoder
//
// Copyright (c) 2003 Ewald Snel
// Copyright (c) 2005 Benjamin Larsson
// Copyright (c) 2005 Alex Beregszaszi
// Copyright (c) 2005 Roberto Togni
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

// Ported to Go from libavcodec/qdm2.c and libavcodec/qdm2_tablegen.h in FFmpeg 9.1.

package qdesign

const (
	bandParts   = 64 // The number of levels of a band in a frame.
	bandTimes   = 2 * bandParts
	mostBands   = 30
	noiseSize   = 3840 // The start of the noise returns to zero after this index.
	mostRun     = 10   // The largest number of samples in a code.
	jointBand   = 12   // From this band, the frame selects if the two channels have the same samples.
	alwaysJoint = 24   // From this band, the two channels have the same samples.
)

// noiseSamples contains random numbers from -1.3 to 1.3. The last ones are zero.
var noiseSamples = func() (t [4096 + 20]float32) {
	random := uint32(0)
	for i := range t[:4096] {
		random = noiseFactor*random + noiseOffset
		t[i] = float32(float64(float64(float32(random>>16&0x7fff)*(1.0/16384))-1) * 1.3)
	}
	return t
}()

// smallNoise contains the same random numbers from -1 to 1.
var smallNoise = func() (t [128]float32) {
	random := uint32(0)
	for i := range t {
		random = noiseFactor*random + noiseOffset
		t[i] = float32(float32(random>>16&0x7fff)*(1.0/16384)) - 1
	}
	return t
}()

// bandState contains the data of the frequency bands for each channel.
type bandState struct {
	grid   [2][10][8]int8   // The levels of some bands. The decoder calculates the levels of all bands from them.
	fine   [2][3][8][8]int8 // The reduction of the level for eight bands and each part of the frame.
	middle [2][26][8]int8   // The reduction for each band from band 4, and each eighth of the frame.
	high   [2][26]int8      // The reduction for each band from band 4.
	levels [2][mostBands][bandParts]float32

	hasMethods bool // The decoder knows the coding methods. Before, the samples are noise.
	noise      int  // The index of the next number in noiseSamples.
	samples    [2][bandTimes][synthesisBands]float32
}

// startFrame prepares the state for the next frame.
//
// Parameters:
//   - d: the decoder.
func (b *bandState) startFrame(d *decoder2) {
	b.fine, b.middle, b.high = [2][3][8][8]int8{}, [2][26][8]int8{}, [2][26]int8{}
	for channel := range d.channels {
		for i := range averageCounts[d.grid][d.bands-1] + 1 {
			levels := &b.grid[channel][i]
			sum := 0
			for _, v := range levels {
				sum += int(v)
			}
			if sum /= len(levels); sum > 0 {
				sum--
			}
			for j := range levels {
				levels[j] = int8(sum)
			}
		}
	}
}

// readBands reads the levels and the samples of the frequency bands. The missing data becomes noise.
//
// Parameters:
//   - packets: the packets with the types from gridPacket to highBandPacket. A missing packet is nil.
func (d *decoder2) readBands(packets []*packet2) bool {
	grid, first, low := packets[0], packets[1], packets[2]
	hasLevels := grid != nil && first != nil
	if grid != nil {
		if r, ok := grid.source(); !ok || !d.readGrid(&r) {
			return false
		}
	}
	if first != nil {
		if r, ok := first.source(); !ok || !d.readLevels(&r) {
			return false
		}
	}
	d.setLevels(first != nil)

	var r source
	hasData := hasLevels && low != nil
	if hasData {
		var ok bool
		if r, ok = low.source(); !ok {
			return false
		}
		if hasData = low.size > 0; low.size >= 4 {
			if r.bits(13) > 3 {
				if !d.isType23 {
					return false // The methods of the other types are not known.
				}
				d.bandLevels.hasMethods = true
			}
		}
	}
	if !d.readSamples(&r, hasData, 0, 8) {
		return false
	}
	// FFmpeg ignores the contents of the last packet. But it selects the order of the noise.
	hasData = hasLevels && packets[3] != nil && packets[3].size != 0
	r = source{}
	return d.readSamples(&r, hasData, 8, d.bands)
}

// readGridRow reads the levels of one row of the grid. The packet contains some of the levels, and the others are between them.
//
// Parameters:
//   - r: the bits.
//   - row: the row.
//   - spare: the number of bits that must remain before each code, or 0.
func (d *decoder2) readGridRow(r *source, row *[8]int8, spare int) bool {
	isShort := func() bool { return spare > 0 && r.left() < spare }
	if isShort() {
		return false
	}
	level := r.code(d.codes.levels)
	row[0] = int8(level)
	for i := 0; i < len(row)-1; {
		if isShort() {
			return false
		}
		run := r.code(d.codes.runs) + 1
		if i+run >= len(row) || isShort() {
			return false
		}
		change := r.signedCode(d.codes.changes)
		for k := 1; k <= run; k++ {
			row[i+k] = int8(level + k*change/run)
		}
		level += change
		i += run
	}
	return true
}

// readGrid reads all rows of the grid without the first one.
//
// Parameters:
//   - r: the bits.
func (d *decoder2) readGrid(r *source) bool {
	b := &d.bandLevels
	for i := 1; i <= int(averageCounts[d.grid][d.bands-1]); i++ {
		for channel := range d.channels {
			if !d.readGridRow(r, &b.grid[channel][i], 0) {
				return false
			}
		}
	}
	for channel := range d.channels {
		b.grid[channel][0] = [8]int8{}
	}
	return true
}

// readLevels reads the first row of the grid and the reductions of the levels.
//
// Parameters:
//   - r: the bits.
func (d *decoder2) readLevels(r *source) bool {
	const spare = 16 // FFmpeg does not read a code if there are fewer bits.
	b := &d.bandLevels
	for channel := range d.channels {
		row := &b.grid[channel][0]
		if !d.readGridRow(r, row, spare) {
			return false
		}
		if r.left() < spare {
			*row = [8]int8{}
			break
		}
	}
	for i := range d.quality + 1 {
		for channel := range d.channels {
			for j := 0; j < 8 && r.left() >= 1; j++ {
				values := &b.fine[channel][i][j]
				if !r.flag() {
					*values = [8]int8{}
					continue
				}
				for k := 0; k < len(values) && r.left() >= spare; k++ {
					values[k] = int8(r.code(d.codes.fine))
				}
			}
		}
	}
	for i := range d.bands - 4 {
		for channel := range d.channels {
			if r.left() < spare {
				break
			}
			b.high[channel][i] = int8(r.code(d.codes.high))
			if i > 19 {
				b.high[channel][i] -= 16
				continue
			}
			for j := range b.middle[channel][i] {
				b.middle[channel][i][j] = -16
			}
		}
	}
	for i := range d.bands - 5 {
		for channel := range d.channels {
			for j := 0; j < 8 && r.left() >= spare; j++ {
				b.middle[channel][i][j] = int8(r.code(d.codes.middle) - 32)
			}
		}
	}
	return true
}

// setLevels calculates the levels of all bands.
//
// Parameters:
//   - hasReductions: true if the frame contains the reductions of the levels.
func (d *decoder2) setLevels(hasReductions bool) {
	b := &d.bandLevels
	reduce := hasReductions || !d.isType23
	table, silent := &toneLevels[1], 0
	if d.isType23 {
		table, silent = &toneLevels[0], -1
	}
	for channel := range d.channels {
		for band := range d.bands {
			row := int(gridPoints[d.grid][band])
			for i := range bandParts {
				time := i / 8
				v := int32(b.grid[channel][row][time]) * gridWeights[d.grid][row][band]
				if row < gridSizes[d.grid]-1 {
					v += int32(b.grid[channel][row+1][time]) * gridWeights[d.grid][row+1][band]
				}
				if v < 0 {
					v += 0xff
				}
				level := int(int8(v / 256))
				if reduce && band >= 4 {
					level -= int(b.fine[channel][min(band/8, 2)][time][i%8]) + int(b.high[channel][band-4])
					if band <= 23 {
						level -= int(b.middle[channel][band-4][time])
					}
				}
				b.levels[channel][band][i] = 0
				if level > silent {
					b.levels[channel][band][i] = table[level&0x3f]
				}
			}
		}
	}
}

// nextNoise returns the next sample of the noise.
//
// Parameters:
//   - band: the index of the band.
func (b *bandState) nextNoise(band int) float32 {
	v := noiseSamples[b.noise] * noiseLevels[band]
	b.noise++
	return v
}

// limitNoise moves the start of the noise back if it is near the end of the table.
func (b *bandState) limitNoise() {
	if b.noise >= noiseSize {
		b.noise -= noiseSize
	}
}

// addNoise makes the samples of a band for all channels.
//
// Parameters:
//   - channels: the number of channels.
//   - band: the index of the band.
func (b *bandState) addNoise(channels, band int) {
	b.limitNoise()
	for channel := range channels {
		for i := range bandTimes {
			b.samples[channel][i][band] = b.nextNoise(band) * b.levels[channel][band][i/2]
		}
	}
}

// readSamples reads the samples of some bands.
//
// Parameters:
//   - r: the bits. If there are not sufficient bits, the samples are noise.
//   - hasData: false if there is no packet.
//   - start, end: the bands.
func (d *decoder2) readSamples(r *source, hasData bool, start, end int) bool {
	b := &d.bandLevels
	for band := start; band < end; band++ {
		if !hasData {
			b.addNoise(d.channels, band)
			continue
		}
		joint := d.channels > 1 && (band >= alwaysJoint || band >= jointBand && r.left() >= 1 && r.flag())
		if !joint {
			for channel := range d.channels {
				if !d.readBand(r, band, channel, nil) {
					return false
				}
			}
			continue
		}
		var signs [16]bool // The second channel has the opposite sign.
		if r.left() >= len(signs) {
			for i := range signs {
				signs[i] = r.flag()
			}
		}
		if !b.hasMethods {
			b.addNoise(d.channels, band)
			continue
		}
		if !d.readBand(r, band, 0, &signs) {
			return false
		}
	}
	return true
}

// readBand reads the samples of one band for one channel, or for two channels that have the same samples.
//
// Parameters:
//   - r: the bits.
//   - band: the index of the band.
//   - channel: the index of the channel.
//   - signs: tells for each part of the frame if the second channel has the opposite sign. If it is nil, there is one channel.
func (d *decoder2) readBand(r *source, band, channel int, signs *[16]bool) bool {
	b := &d.bandLevels
	b.limitNoise()
	c := sampleReader{r: r, d: d, band: band, channel: channel, hasZeros: r.left() >= 1 && r.flag(), isFirst: true}
	if signs != nil {
		c.ternary = 1
	}
	if b.hasMethods {
		c.method = methods[d.method][band]
	}
	for i := 0; i < bandTimes; {
		n := c.read(i)
		if n == 0 {
			return false
		}
		for k, v := range c.values[:min(n, bandTimes-i)] {
			b.samples[channel][i+k][band] = b.levels[channel][band][(i+k)/2] * v
			if signs != nil {
				if signs[(i+k)/8] {
					v = -v
				}
				b.samples[1][i+k][band] = b.levels[1][band][(i+k)/2] * v
			}
		}
		i += n
	}
	return true
}

// sampleReader reads the samples of one band.
type sampleReader struct {
	r        *source
	d        *decoder2
	band     int
	channel  int
	method   uint8
	ternary  int  // The index in ternaryValues.
	hasZeros bool // Digits with the value zero have a special code.

	values  [mostRun]float32 // The samples that the last call of read returned.
	isFirst bool             // The next sample with a delta does not depend on the last one.
	last    float32
	divisor float32
}

// addNoise makes some samples that are noise.
//
// Parameters:
//   - values: the function writes the samples here.
func (c *sampleReader) addNoise(values []float32) int {
	for i := range values {
		values[i] = c.d.bandLevels.nextNoise(c.band)
	}
	return len(values)
}

// read reads the next samples. The result is their number, or 0 if the data is not correct.
//
// Parameters:
//   - time: the index of the first sample.
func (c *sampleReader) read(time int) int {
	r := c.r
	switch c.method {
	case 8: // Each second sample is noise.
		if r.left() < 10 {
			return c.addNoise(c.values[:10])
		}
		if !c.readDigits(2, bandTimes-time) {
			return 0
		}
		for i := 1; i < 10; i += 2 {
			c.addNoise(c.values[i : i+1])
		}
		return 10
	case 10:
		if r.left() < 1 {
			break
		}
		v := float32(0.81)
		if r.flag() {
			v = -v
		}
		noise := smallNoise[(c.band+1)*(time+5*c.channel+1)&127]
		c.values[0] = float32(float64(v) - float64(noise)*9/40)
		return 1
	case 16:
		if r.left() < 10 {
			return c.addNoise(c.values[:5])
		}
		if !c.readDigits(1, bandTimes-time) {
			return 0
		}
		return 5
	case 24:
		if r.left() < 7 {
			return c.addNoise(c.values[:3])
		}
		v := r.bits(7)
		if v >= 125 {
			return 0
		}
		for i, digit := range [3]int{v / 25, v / 5 % 5, v % 5} {
			c.values[i] = float32(digit-2) * 0.5
		}
		return 3
	case 30:
		if r.left() < 4 {
			break
		}
		index := r.code(c.d.codes.direct)
		if index >= len(directValues) {
			return 0
		}
		c.values[0] = directValues[index]
		return 1
	case 34:
		if r.left() < 7 {
			break
		}
		if c.isFirst {
			c.isFirst = false
			c.divisor = float32(int(1) << r.bits(2))
			c.last = float32((float64(r.bits(5)) - 16) / 15)
		} else {
			index := r.code(c.d.codes.deltas)
			if index >= len(deltaValues) {
				return 0
			}
			c.last += deltaValues[index] / c.divisor
		}
		c.values[0] = c.last
		return 1
	}
	return c.addNoise(c.values[:1])
}

// readDigits reads five samples that can have three values.
//
// Parameters:
//   - step: the distance between two samples.
//   - limit: the number of samples until the end of the band. If digits have separate codes, the last ones can be missing.
func (c *sampleReader) readDigits(step, limit int) bool {
	r, table := c.r, &ternaryValues[c.ternary]
	if c.hasZeros {
		for i := 0; i < 5 && i*step < limit; i++ {
			c.values[i*step] = 0
			if r.flag() {
				c.values[i*step] = table[2*r.bits(1)]
			}
		}
		return true
	}
	v := r.bits(8)
	if v >= 243 {
		return false
	}
	for i := 4; i >= 0; i-- {
		c.values[i*step] = table[v%3]
		v /= 3
	}
	return true
}
