// ATRAC3+ compatible decoder
//
// Copyright (c) 2010-2013 Maxim Poliakovski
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

// Ported to Go from libavcodec/atrac3plusdec.c and libavcodec/atrac3plusdsp.c in FFmpeg 9.1.

package atrac

import (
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
	plusID         = avcodec.ID("atrac3p")
	plusLosslessID = avcodec.ID("atrac3pal")
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "atrac3plus", ID: plusID, LongName: "ATRAC3+ (Adaptive TRansform Acoustic Coding 3+)", New: newPlus,
	})
	audiodec.Register(audiodec.Codec{
		Name: "atrac3plusal", ID: plusLosslessID,
		LongName: "ATRAC3+ AL (Adaptive TRansform Acoustic Coding 3+ Advanced Lossless)", New: newPlus,
	})
}

// plusLayout describes how the data contains the channels.
type plusLayout struct {
	mask  uint64
	units []int // The number of channels in each unit.
	order []int // The index in the frame for each channel in the data.
}

// plusLayouts contains the layout for each number of channels.
var plusLayouts = map[int]plusLayout{
	1: {0x4, []int{1}, []int{0}},
	2: {0x3, []int{2}, []int{0, 1}},
	3: {0x7, []int{2, 1}, []int{0, 1, 2}},
	4: {0x107, []int{2, 1, 1}, []int{0, 1, 2, 3}},
	6: {0x3f, []int{2, 1, 2, 1}, []int{0, 1, 2, 4, 5, 3}},
	7: {0x13f, []int{2, 1, 2, 1, 1}, []int{0, 1, 2, 4, 5, 6, 3}},
	8: {0x63f, []int{2, 1, 2, 2, 1}, []int{0, 1, 2, 4, 5, 6, 7, 3}},
}

// The tables for the tones.
var (
	toneWave   = makeToneWave()   // One period of a sine wave.
	toneWindow = makeToneWindow() // A Hann window. It joins the tones of two frames.
	toneScales = makeToneScales()
)

// makeToneWave calculates the table.
func makeToneWave() (table [2048]float32) {
	for i := range table {
		table[i] = float32(libm.Sin(2 * math.Pi * float64(i) / float64(len(table))))
	}
	return table
}

// makeToneWindow calculates the table.
func makeToneWindow() (table [2 * plusBandSize]float32) {
	for i := range table {
		table[i] = float32((1 - libm.Cos(2*math.Pi*float64(i)/float64(len(table)))) * 0.5)
	}
	return table
}

// makeToneScales calculates the table.
func makeToneScales() (table [64]float32) {
	for i := range table {
		table[i] = libm.Exp232(float32(i-3) / 4)
	}
	return table
}

// plus implements [avcodec.Decoder] for ATRAC3+.
type plus struct {
	audiodec.Base
	blockAlign int
	layout     plusLayout
	units      []*plusUnit
	control    gainControl
	transform  *tx.Transform[float32]
	bank       *tx.Transform[float32] // The transform of the filter bank.
	long       [plusBandSize]float32  // The usual window.
	short      [plusBandSize / 2]float32

	coefficients [2][plusSamples]float32
	inverted     [2 * plusBandSize]float32
	bands        [plusSamples]float32
	noise        [plusBandSize]float32
	tones        [2][plusBandSize]float32
	joiner       bankJoiner
}

// newPlus makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newPlus(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if stream.BlockAlign == 0 {
		return nil, fmt.Errorf("ATRAC3+ without a block size: %w", avutil.ErrInvalidData)
	}
	layout, ok := plusLayouts[stream.Layout.Channels]
	if !ok {
		return nil, audiodec.ErrChannels
	}
	d := &plus{
		Base:       audiodec.NewBase(stream, avutil.SampleFloatPlanar),
		blockAlign: stream.BlockAlign, layout: layout, control: newGainControl(6, 4),
	}
	d.Stream.Layout = avutil.LayoutFromMask(layout.mask)
	for _, channels := range layout.units {
		d.units = append(d.units, newPlusUnit(channels))
	}
	audiodsp.SineWindow(d.long[:])
	audiodsp.SineWindow(d.short[:])
	var err error
	if d.transform, err = tx.New[float32](tx.MDCT, plusBandSize, true, -1, tx.FullInverse); err != nil {
		return nil, err
	}
	d.bank, err = tx.New[float32](tx.MDCT, plusBands, true, 32.0/32768, 0)
	return d, err
}

// Decode implements [avcodec.Decoder].
func (d *plus) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *plus) packet(data []byte) (int, error) {
	planes := audiodec.Planes[float32](d.NewFrame(plusSamples))
	if err := d.decode(planes, data); err != nil {
		d.Discard()
		return 0, err
	}
	if d.Stream.ID == plusID && d.blockAlign > 0 {
		return min(d.blockAlign, len(data)), nil
	}
	return len(data), nil
}

// decode decodes a packet.
//
// Parameters:
//   - planes: the samples.
//   - data: the packet.
func (d *plus) decode(planes [][]float32, data []byte) error {
	const extension, end = 2, 3
	r := bitio.NewReader(data)
	if r.Flag() {
		return audiodec.ErrPacket
	}
	order := d.layout.order
	for number := 0; r.Left() >= 2; number++ {
		kind := int(r.Bits(2))
		if kind == end {
			break
		}
		if kind == extension {
			return avutil.ErrUnsupported
		}
		if number >= len(d.units) || len(d.units[number].channels) != kind+1 {
			return audiodec.ErrPacket
		}
		u := d.units[number]
		if err := u.read(&r); err != nil {
			return err
		}
		d.calculateCoefficients(u)
		for i := range u.channels {
			d.synthesize(planes[order[0]], u, i)
			order = order[1:]
		}
		for i := range u.channels {
			c := &u.channels[i]
			c.now, c.last = c.last, c.now
		}
		u.tones, u.lastTones = u.lastTones, u.tones
	}
	for _, i := range order { // The packet does not contain these channels.
		clear(planes[i])
	}
	return nil
}

// calculateCoefficients calculates the coefficients of a unit.
//
// Parameters:
//   - u: the unit.
func (d *plus) calculateCoefficients(u *plusUnit) {
	for i := range u.channels {
		clear(d.coefficients[i][:])
	}
	if u.isMute {
		return
	}
	random := 0 // The start of the noise depends on the scale factors.
	for i := range u.channels {
		for _, v := range u.channels[i].scales[:u.usedGroups] {
			random += v
		}
	}
	for i := range u.channels {
		c, dst := &u.channels[i], &d.coefficients[i]
		for k, size := range c.sizes[:u.usedGroups] {
			if size == 0 {
				continue
			}
			factor := plusScales[c.scales[k]] * plusSteps[size]
			src := c.coefficients[plusGroups[k]:plusGroups[k+1]]
			for n, v := range src {
				dst[plusGroups[k]+n] = float32(v) * factor
			}
		}
		for band := range u.usedBands {
			source := c
			if u.isSwapped[band] {
				source = &u.channels[1-i]
			}
			d.addNoise(dst, u, c, source, band, (random+band*plusBandSize)&0x3fc)
		}
	}
	if len(u.channels) != 2 {
		return
	}
	for band := range u.usedBands {
		first := d.coefficients[0][band*plusBandSize:][:plusBandSize]
		second := d.coefficients[1][band*plusBandSize:][:plusBandSize]
		if u.isSwapped[band] {
			for i, v := range first {
				first[i], second[i] = second[i], v
			}
		}
		if u.isNegative[band] {
			for i := range second {
				second[i] = -second[i]
			}
		}
	}
}

// addNoise adds noise to the coefficients of a frequency band.
//
// Parameters:
//   - dst: the coefficients of the channel.
//   - u: the unit.
//   - c: the channel.
//   - source: the channel that has the volume of the noise.
//   - band: the frequency band.
//   - random: the index of the first number of the noise.
func (d *plus) addNoise(dst *[plusSamples]float32, u *plusUnit, c, source *plusChannel, band, random int) {
	const neutral, withoutNoise = 6, 2
	level := source.noise[noiseGroups[band]]
	if level == noNoise {
		return
	}
	for i := range d.noise {
		d.noise[i] = noiseSamples[(random+i)%len(noiseSamples)]
	}

	// The noise must not become louder when the volume changes.
	now, last := &source.now.envelopes[band], &source.last.envelopes[band]
	start, most := 0, 0
	if now.count > 0 {
		start = neutral - now.points[0].level
	}
	for _, p := range last.points[:last.count] {
		most = max(most, start+neutral-p.level)
	}
	for _, p := range now.points[:now.count] {
		most = max(most, neutral-p.level)
	}
	volume := float32(noiseLevels[level] / float32(int(1)<<most))

	group := int(bandFirstGroups[band])
	if band == 0 {
		group = withoutNoise
	}
	for ; group < int(bandFirstGroups[band+1]); group++ {
		size := c.sizes[group]
		if size == 0 {
			continue
		}
		factor := float32(plusScales[c.scales[group]]*plusSteps[size]/float32(int(1)<<size)) * volume
		coefficients := dst[plusGroups[group]:plusGroups[group+1]]
		audiodsp.MulAdd.Best(coefficients, d.noise[:len(coefficients)], factor)
	}
}

// synthesize calculates the samples of a channel.
//
// Parameters:
//   - dst: the samples.
//   - u: the unit.
//   - number: the number of the channel in the unit.
func (d *plus) synthesize(dst []float32, u *plusUnit, number int) {
	c := &u.channels[number]
	for band := range u.bands {
		start, end := band*plusBandSize, (band+1)*plusBandSize
		coefficients := d.coefficients[number][start:end]
		if band&1 != 0 { // The filter bank reverses the frequencies.
			slices.Reverse(coefficients)
		}
		d.transform.Real(d.inverted[:], coefficients, 1)
		d.applyWindow(c.last.isSteep[band], c.now.isSteep[band])
		d.control.join(d.bands[start:end], d.inverted[:], c.overlap[start:end], &c.last.envelopes[band], &c.now.envelopes[band])
	}
	clear(c.overlap[u.bands*plusBandSize:])
	clear(d.bands[u.bands*plusBandSize:])
	if u.tones.isActive || u.lastTones.isActive {
		for band := range u.bands {
			if c.now.tones[band].count > 0 || c.last.tones[band].count > 0 {
				d.addTones(d.bands[band*plusBandSize:][:plusBandSize], u, c, band)
			}
		}
	}
	c.filter.join(&d.joiner, dst, &d.bands, d.bank)
}

// applyWindow applies a window to the output of the transform. A steep window has a flat part at its start and at its end.
//
// Parameters:
//   - lastSteep, nowSteep: the window of the last frame, or of this frame, has a steep slope.
func (d *plus) applyWindow(lastSteep, nowSteep bool) {
	const flat = plusBandSize / 4
	rising, falling := d.inverted[:plusBandSize], d.inverted[plusBandSize:]
	if lastSteep {
		clear(rising[:flat])
		audiodsp.Multiply.Best(rising[flat:][:len(d.short)], d.short[:])
	} else {
		audiodsp.Multiply.Best(rising, d.long[:])
	}
	window := d.long[:]
	if nowSteep {
		clear(falling[plusBandSize-flat:])
		falling, window = falling[flat:][:len(d.short)], d.short[:]
	}
	for i := range falling {
		falling[i] *= window[len(window)-1-i]
	}
}

// addTones adds sine waves to the samples of a frequency band.
//
// Parameters:
//   - dst: the samples.
//   - u: the unit.
//   - c: the channel.
//   - band: the frequency band.
func (d *plus) addTones(dst []float32, u *plusUnit, c *plusChannel, band int) {
	last, now := &c.last.tones[band], &c.now.tones[band]
	now.full = joinParts(&last.part, &now.part)
	hasLast := last.count > 0 && last.full.stop >= envelopeUnits
	hasNow := now.count > 0 && now.full.start < envelopeUnits

	first, second := &d.tones[0], &d.tones[1]
	clear(first[:])
	clear(second[:])
	if hasLast {
		*first = makeTones(u.lastTones, last, plusBandSize, c.number > 0 && u.lastTones.isInverted[band])
	}
	if hasNow {
		*second = makeTones(u.tones, now, 0, c.number > 0 && u.tones.isInverted[band])
	}
	both := hasLast && hasNow
	if both || last.count > 0 && !last.full.hasStop {
		audiodsp.Multiply.Best(first[:], toneWindow[plusBandSize:])
	}
	if both || now.count > 0 && !now.full.hasStart {
		audiodsp.Multiply.Best(second[:], toneWindow[:plusBandSize])
	}
	for i := range dst {
		dst[i] += first[i] + second[i]
	}
}

// joinParts finds the part with tones in the time of two frames.
//
// Parameters:
//   - last, now: the parts from the data of the last frame and of this one.
func joinParts(last, now *tonePart) (full tonePart) {
	full.stop = 2 * envelopeUnits
	if now.hasStart && now.start < now.stop {
		full.hasStart, full.start = true, now.start+envelopeUnits
	} else if last.hasStart {
		full.hasStart, full.start = true, last.start
	}
	if last.hasStop && last.stop >= full.start {
		full.hasStop, full.stop = true, last.stop
	} else if now.hasStop {
		full.hasStop, full.stop = true, now.stop+envelopeUnits
	}
	return full
}

// makeTones calculates the sum of the sine waves in a frequency band.
//
// Parameters:
//   - data: the tones of the unit.
//   - g: the tones of the band.
//   - offset: the position of the samples in the time of two frames.
//   - isInverted: the samples have the opposite sign.
func makeTones(data *toneData, g *toneGroup, offset int, isInverted bool) (dst [plusBandSize]float32) {
	const mask, unit = len(toneWave) - 1, 4
	for _, t := range data.tones[g.first:][:g.count] {
		amplitude := float64(toneScales[t.scale])
		position := t.phase<<6 - (offset^plusBandSize)*t.frequency
		for i := range dst {
			dst[i] = float32(float64(dst[i]) + float64(float64(toneWave[position&mask])*amplitude))
			position += t.frequency
		}
	}
	if isInverted {
		for i := range dst {
			dst[i] = -dst[i]
		}
	}
	// The tones start and stop with a short slope.
	if start := unit*g.full.start - offset; g.full.hasStart && start > 0 {
		clear(dst[:start])
		if !g.full.hasStop || g.full.start != g.full.stop {
			for i := range unit {
				dst[start+i] *= toneWindow[32*i]
			}
		}
	}
	if stop := unit*(g.full.stop+1) - offset; g.full.hasStop && stop > 0 && stop <= plusBandSize {
		for i := range unit {
			dst[stop-1-i] *= toneWindow[32*i]
		}
		clear(dst[stop:])
	}
	return dst
}

const (
	bankTaps   = len(filterBank1)
	bankMemory = 2*bankTaps - 1
)

// filterBank joins 16 frequency bands. It contains the last output of the transform.
type filterBank struct {
	last [plusBands][bankMemory]float32
}

// bankJoiner is the temporary memory for [filterBank.join].
type bankJoiner struct {
	history      [plusBands][bankMemory + plusBandSize]float32
	in, out      [plusBands]float32
	sum, product [plusBandSize]float32
}

// join makes the samples from the bands.
//
// Parameters:
//   - memory: temporary memory.
//   - dst: the samples.
//   - bands: the samples of each band.
//   - transform: the transform for one sample of each band.
func (f *filterBank) join(memory *bankJoiner, dst []float32, bands *[plusSamples]float32, transform *tx.Transform[float32]) {
	history, in, out := &memory.history, &memory.in, &memory.out
	for i := range history {
		copy(history[i][:], f.last[i][:])
	}
	for i := range plusBandSize {
		for band := range in {
			in[band] = bands[band*plusBandSize+i]
		}
		transform.Real(out[:], in[:], 1)
		for k, v := range out {
			history[k][bankMemory+i] = v
		}
	}
	for i := range history {
		copy(f.last[i][:], history[i][plusBandSize:])
	}

	// The transform gives only a half of the different values. The other half has the opposite order.
	const half = plusBands / 2
	for i := range plusBands {
		first, second := half+i, half-1-i
		if i >= half {
			first, second = plusBands+half-1-i, i-half
		}
		sum, product := &memory.sum, &memory.product
		clear(sum[:])
		for tap := range bankTaps {
			delay := bankMemory - 2*tap
			audiodsp.Scale.Best(product[:], history[first][delay:][:plusBandSize], filterBank1[tap][i])
			audiodsp.MulAdd.Best(product[:], history[second][delay-1:][:plusBandSize], filterBank2[tap][i])
			audiodsp.MulAdd.Best(sum[:], product[:], 1)
		}
		for k, v := range sum {
			dst[k*plusBands+i] = v
		}
	}
}
