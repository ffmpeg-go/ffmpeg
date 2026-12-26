// Decoder for USAC (xHE-AAC)
// Copyright (c) 2024 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aac/aacdec_usac.c and aacdec_lpd.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// usacState is the state of an element that only USAC uses.
type usacState struct {
	channels      [2]usacChannel
	isCommon      bool // The channels have the same windows.
	isShapedAtEnd bool // The temporal noise shaping is for the output channels, and not for the channels in the stream.
	stereo        usacStereo
	stereoBands   int // The number of bands with data in one of the channels.
	lastGroups    int // The number of groups in the last frame.
	predictor     stereoPredictor
}

// usacChannel is the state of a channel that only USAC uses.
type usacChannel struct {
	reader      spectrumReader
	random      uint32 // The last random number for the noise.
	isSpeech    bool   // The channel uses the codec for speech, which FFmpeg does not have.
	hasFilters  bool   // The data of the channel contains the filters of the temporal noise shaping.
	grouping    uint32 // One bit for each short transform after the first one. It is 1 if the transform is in the last group.
	noiseLevel  int
	noiseOffset int             // The change of the gain of a band that has only noise.
	scales      [maxTypes]int16 // The exponents of the gains, in units of 1.5 dB.
}

// secondSeed is the first random number of the second channel of an element. The number of the first channel is zero.
const secondSeed = 0x10932

// usacTypes contains the usual type of each element with audio.
var usacTypes = [usacExtension]elementType{usacSingle: singleElement, usacPair: pairElement, usacLow: lowElement}

// resetUSAC puts the elements of USAC into their first state.
func (d *decoder[T]) resetUSAC() {
	if d.present.usac == nil {
		return
	}
	var numbers [usacExtension]int
	for _, c := range d.present.usac.elements {
		if c.kind == usacExtension {
			continue
		}
		e := d.byTag[usacTypes[c.kind]][numbers[c.kind]]
		numbers[c.kind]++
		e.usac = new(usacState)
		e.usac.channels[1].random = secondSeed
		if c.hasReplication && e.high != nil {
			e.high.turnOff()
		}
	}
}

// usacDecoder adds the functions for USAC to a decoder. FFmpeg has no fixed-point decoder for this format.
type usacDecoder struct{ *decoder[float32] }

// decodeUSAC makes the samples of a frame of USAC.
//
// The result is the number of samples in each channel.
func (d *decoder[T]) decodeUSAC() (int, error) {
	if d, ok := any(d).(*decoder[float32]); ok {
		return usacDecoder{d}.decode()
	}
	return 0, fmt.Errorf("the fixed-point decoder does not support USAC: %w", avutil.ErrUnsupported)
}

// decode makes the samples of a frame.
//
// The result is the number of samples in each channel.
func (d usacDecoder) decode() (int, error) {
	r, c := &d.bits, d.present.usac
	d.setProfile()
	d.isKey = r.Flag()
	if c == nil {
		return 0, nil // The last configuration was not correct.
	}
	var numbers [usacExtension]int
	for i := range c.elements {
		e := &c.elements[i]
		if e.kind == usacExtension {
			e.skipData(r)
			continue
		}
		if err := d.decodeElement(e, d.byTag[usacTypes[e.kind]][numbers[e.kind]]); err != nil {
			return 0, err
		}
		numbers[e.kind]++
	}
	if len(d.outputs) == 0 {
		return 0, nil
	}
	config := &d.present.config
	samples := 1024
	if config.ShortFrames {
		samples = 768
	}
	if config.SBR == mpeg4audio.Present {
		samples *= 2
	}
	p := &d.parameters
	p.SampleRate, p.FrameSize, p.SeekPreroll = config.ExtensionRate, samples, max(p.SeekPreroll, samples)
	d.present.certainty = locked
	if d.targetLevel != 0 && c.loudness != noLoudness {
		loudness := -57.75 + float32(0.25*float32(c.loudness))
		gain := float32(math.Pow(10, float64((float32(d.targetLevel)-loudness)/20)))
		for _, output := range d.outputs {
			scaleBand(output.output[:samples], output.output[:samples], gain, 0)
		}
	}
	d.chooseLanguage(numbers[usacSingle])
	return samples, nil
}

// skipData ignores the data of an extension.
//
// Parameters:
//   - r: the stream.
func (e *usacElement) skipData(r *bitio.Reader) {
	if !r.Flag() {
		return
	}
	size := e.size
	if !r.Flag() {
		if size = int(r.Bits(8)); size == 255 {
			size += int(r.Bits(16)) - 2
		}
	}
	if size == 0 {
		return
	}
	isStart, isEnd := true, true
	if e.isFragmented {
		isStart, isEnd = r.Flag(), r.Flag()
	}
	if isStart {
		e.saved = 0
	}
	if !isStart || !isEnd {
		r.Skip(8 * size)
	}
	if e.saved += size; isEnd {
		// As in FFmpeg, this also occurs after the last part of fragmented data, which is not correct.
		r.Skip(8 * e.saved)
	}
}

// decodeElement makes the samples of an element.
//
// Parameters:
//   - c: the description of the element.
//   - e: the element.
func (d usacDecoder) decodeElement(c *usacElement, e *element[float32]) error {
	r, s, config := &d.bits, e.usac, &d.present.config
	kind, count := usacTypes[c.kind], 1
	if kind == pairElement {
		count = 2
	}
	s.isCommon = false
	for i := range count {
		e.channels[i].shaping.isPresent = false
		s.channels[i].hasFilters, s.channels[i].isSpeech = false, r.Flag()
	}

	// These are the number of channels in the stream, and the number of channels with their own high frequencies.
	coded, replicated := count, count
	switch c.stereo {
	case stereoParametric:
		coded, replicated = 1, 1
	case stereoResidual:
		replicated = 1
	}
	if coded == 2 {
		if err := d.readStereo(c, e); err != nil {
			return err
		}
	}
	for i := range coded {
		if err := d.readChannel(c, e, i, coded == 1 || s.channels[0].isSpeech != s.channels[1].isSpeech); err != nil {
			return err
		}
	}
	if config.SBR == mpeg4audio.Present {
		if err := e.prepareReplication(); err != nil {
			return err
		}
	}
	if c.hasReplication {
		if err := e.high.readUSAC(r, &c.header, replicated == 2, d.isKey, config.ExtensionRate); err != nil {
			return err
		}
	}
	if c.stereo != stereoUsual {
		if err := c.surround.skip(r, d.isKey); err != nil {
			return err
		}
	}

	if err := d.synthesizeElement(e, coded); err != nil {
		return err
	}
	first, second := &e.channels[0], &e.channels[1]
	if config.SBR == mpeg4audio.Present {
		if kind = singleElement; replicated == 2 {
			kind = pairElement
		}
		e.high.apply(kind, usualSlots, config.ExtensionRate, false, first.output[:], second.output[:])
	}
	if replicated < count {
		second.output = first.output // Refer to surroundConfig.
	}
	return nil
}

// readWindow reads the length and the window of the transforms of a channel.
//
// Parameters:
//   - l: gets the values.
func (d usacDecoder) readWindow(l *layout) {
	r := &d.bits
	l.previous, l.sequence = l.sequence, windowSequence(r.Bits(2))
	l.previousWindow, l.window = l.window, int(r.Bit())
}

// readBands reads the number of bands with data.
//
// Parameters:
//   - l: gets the value.
func (d usacDecoder) readBands(l *layout) {
	size := 6
	if l.sequence == eightShort {
		size = 4
	}
	l.bands = int(d.bits.Bits(size))
}

// readGrouping reads the groups of short transforms.
//
// Parameters:
//   - l: the layout of the channel.
//
// The result is a value for usacChannel.grouping.
func (d usacDecoder) readGrouping(l *layout) uint32 {
	if l.sequence != eightShort {
		return 0
	}
	return d.bits.Bits(7)
}

// setLayout calculates the bands and the groups of a channel.
//
// Parameters:
//   - l: gets the values.
//   - grouping: refer to usacChannel.
func (d usacDecoder) setLayout(l *layout, grouping uint32) error {
	config := &d.present.config
	l.groups, l.groupLengths[0] = 1, 1
	if l.sequence == eightShort {
		l.setBands(8, &layout128, &layout96, config)
		l.shapedBands = int(layout96.shaped[config.RateIndex])
		for i := range 7 {
			if grouping&(1<<(6-i)) != 0 {
				l.groupLengths[l.groups-1]++
			} else {
				l.groupLengths[l.groups] = 1
				l.groups++
			}
		}
	} else {
		l.setBands(1, &layout1024, &layout768, config)
		l.shapedBands = int(layout768.shaped[config.RateIndex])
	}
	if limit := len(l.starts) - 1; l.bands > limit {
		err := fmt.Errorf("%d bands are more than the limit of %d: %w", l.bands, limit, avutil.ErrInvalidData)
		l.bands = 0
		return err
	}
	return nil
}

// errWarp shows that a stream uses a tool that FFmpeg does not have.
var errWarp = fmt.Errorf("the time warping of USAC is not supported: %w", avutil.ErrUnsupported)

// readChannel reads one channel.
//
// Parameters:
//   - c: the description of the element.
//   - e: the element.
//   - index: the number of the channel in the element.
//   - isAlone: true if the channel has its own flag for the temporal noise shaping.
func (d usacDecoder) readChannel(c *usacElement, e *element[float32], index int, isAlone bool) error {
	r, s, channel := &d.bits, &e.usac.channels[index], &e.channels[index]
	if s.isSpeech {
		return fmt.Errorf("the speech codec of USAC is not supported: %w", avutil.ErrUnsupported)
	}
	if isAlone {
		s.hasFilters = r.Flag()
	}
	global := int(r.Bits(8))
	s.noiseLevel = 0
	if c.hasNoise {
		s.noiseLevel, s.noiseOffset = int(r.Bits(3)), int(r.Bits(5))-16
	}
	if !e.usac.isCommon {
		d.readWindow(&channel.layout)
		d.readBands(&channel.layout)
		s.grouping = d.readGrouping(&channel.layout)
		if err := d.setLayout(&channel.layout, s.grouping); err != nil {
			return err
		}
	}
	if c.hasWarp && r.Flag() {
		return errWarp
	}
	if err := s.readScales(r, channel.groups*channel.bands, global); err != nil {
		return err
	}
	if s.hasFilters {
		channel.shaping.isPresent = true
		if err := d.readShaping(&channel.shaping, &channel.layout); err != nil {
			return err
		}
	}
	isReset, length := d.isKey || r.Flag(), 1024
	if d.present.config.ShortFrames {
		length = 768
	}
	length /= channel.windows
	clear(channel.spectrum[:])
	for window := range channel.windows {
		spectrum := channel.spectrum[window*shortStride:]
		if err := s.reader.read(r, spectrum, int(channel.starts[channel.bands]), length, isReset && window == 0); err != nil {
			return err
		}
	}
	if r.Flag() {
		return skipAliasing(r, length, channel.windows)
	}
	return nil
}

// readScales reads the exponents of the gains.
//
// Parameters:
//   - r: the stream.
//   - count: the number of bands in all groups.
//   - scale: the first exponent.
func (s *usacChannel) readScales(r *bitio.Reader, count, scale int) error {
	for i := range count {
		if i > 0 {
			scale += int(r.VLC(scaleBook)) - scaleZero
		}
		if scale < 0 || scale > math.MaxUint8 {
			return fmt.Errorf("the scale factor %d is not correct: %w", scale, avutil.ErrInvalidData)
		}
		s.scales[i] = int16(scale + lowestGain)
	}
	return nil
}

// skipAliasing ignores the data for a change between the usual codec and the speech codec.
//
// Parameters:
//   - r: the stream.
//   - length, windows: the length and the number of the transforms.
func skipAliasing(r *bitio.Reader, length, windows int) error {
	errAliasing := fmt.Errorf("the change to the speech codec of USAC is not supported: %w", avutil.ErrUnsupported)
	// The size is one eighth of a frame, or one sixteenth for short transforms.
	size := length / 8
	if windows > 1 {
		size = length / 2
	}
	if size > 64 {
		return errAliasing
	}
	r.Skip(7) // The gain.
	for range size / 8 {
		number := 0 // The number of the codebook.
		for number < 68 && r.Flag() {
			number++
		}
		if number > 0 {
			number++
		}
		extension := 0
		if number > 4 {
			extension = (number - 3) / 2
			number -= 2 * extension
		}
		if extension > 25 {
			return errAliasing
		}
		r.Skip(4*number + 8*extension)
	}
	return nil
}

// noiseStarts contains the first coefficients that can be noise, for long and short transforms, and for the usual frames and
// the short frames.
var noiseStarts = [2][2]uint16{{160, 20}, {120, 15}}

// noiseGains contains the size of the noise for each level. The first level has no noise.
var noiseGains = func() (gains [8]float32) {
	for level := range gains {
		gains[level] = float32(math.Pow(2, float64(float32(level-14)/3)))
	}
	return gains
}()

// fillNoise puts noise in the place of coefficients that are zero.
//
// Parameters:
//   - c: the channel.
//   - isShort: true if the frames have only 768 samples.
func (s *usacChannel) fillNoise(c *channel[float32], isShort bool) {
	start, gain := noiseStarts[0], noiseGains[s.noiseLevel]
	if isShort {
		start = noiseStarts[1]
	}
	first := start[0]
	if c.sequence == eightShort {
		first = start[1]
	}
	c.eachBand(c.bands, func(i int, parts [][2]int) {
		if c.starts[i%c.bands] < first {
			return
		}
		isEmpty, random := true, s.random
		for _, part := range parts {
			band := c.spectrum[part[0]:part[1]]
			for j, v := range band {
				if v != 0 {
					isEmpty = false
					continue
				}
				random = random*69069 + 5
				if band[j] = gain; random&0x10000 != 0 {
					band[j] = -gain
				}
			}
		}
		if s.random = random; isEmpty {
			s.scales[i] = int16(max(int(s.scales[i])+s.noiseOffset, lowestExponent))
		}
	})
}

// scale multiplies the coefficients by their gains.
//
// Parameters: refer to fillNoise.
func (s *usacChannel) scale(c *channel[float32], isShort bool) {
	if s.noiseLevel != 0 {
		s.fillNoise(c, isShort)
	}
	c.eachBand(c.bands, func(i int, parts [][2]int) {
		gain := -gain[float32](int(s.scales[i]))
		for _, part := range parts {
			band := c.spectrum[part[0]:part[1]]
			scaleBand(band, band, gain, 0)
		}
	})
}

// synthesizeElement converts the coefficients to samples.
//
// Parameters:
//   - e: the element.
//   - count: the number of channels in the stream.
func (d usacDecoder) synthesizeElement(e *element[float32], count int) error {
	bank, err := d.banks.find(&d.present.config)
	if err != nil {
		return err
	}
	s, channels := e.usac, e.channels[:count]
	for i := range channels {
		s.channels[i].scale(&channels[i], d.present.config.ShortFrames)
	}
	// shape removes the effect of the temporal noise shaping.
	shape := func() {
		for i := range channels {
			if c := &channels[i]; c.shaping.isPresent {
				c.shaping.apply(&c.spectrum, &c.layout, true)
			}
		}
	}
	if count == 2 {
		if s.isCommon {
			if !s.isShapedAtEnd {
				shape()
			}
			d.separate(e)
		}
		s.predictor.keepFactors()
	}
	if count == 1 || s.isShapedAtEnd {
		shape()
	}
	for i := range channels {
		bank.synthesize(&channels[i], &d.samples)
	}
	return nil
}
