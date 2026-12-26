// Configuration of USAC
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

// Ported to Go from libavcodec/aac/aacdec_usac.c in FFmpeg 9.1.

package aac

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// usacConfig is the part of the configuration that only USAC has.
type usacConfig struct {
	elements []usacElement
	loudness int // The number of the loudness, or noLoudness. A step is a quarter of a decibel.
}

// usacKind is the type of an element in the configuration.
type usacKind uint8

const (
	usacSingle usacKind = iota
	usacPair
	usacLow // A channel for low frequencies.
	usacExtension
)

// usacElement describes an element that is in each frame.
type usacElement struct {
	kind           usacKind
	hasNoise       bool // The stream has levels for noise in the place of small coefficients.
	hasWarp        bool // The stream can have a time scale that is not linear.
	hasReplication bool
	header         replicationHeader // The usual parameters of the spectral band replication.
	stereo         stereoMode
	surround       surroundConfig

	// These fields are for an extension.
	size         int  // The usual number of bytes.
	isFragmented bool // The data can be in more than one frame.
	saved        int  // The number of bytes since the start of the data.
}

// stereoMode tells how the stream makes the second channel of a pair when it has spectral band replication.
type stereoMode uint8

const (
	stereoUsual        stereoMode = iota // All data is for two channels.
	stereoParametric                     // MPEG Surround makes two channels from one.
	stereoResidual                       // The same, but the second channel is a difference signal.
	stereoResidualPair                   // The same, but the spectral band replication is for two channels.
)

const (
	mostUSACElements   = 64
	usacRateInStream   = 31 // The stream contains the sample rate and not its number.
	mostLoudnessValues = 64 // The number of entries that FFmpeg examines.
	noLoudness         = -1 // Refer to usacConfig.loudness.
)

// These are the types of the extensions in the configuration.
const (
	extensionDynamicRange = 4 // An extension in each frame.
	extensionLoudness     = 2 // An extension of the configuration.
	extensionStream       = 7 // The same. It contains the number of the stream.
	loudnessEqualizer     = 1 // An extension of the loudness.
)

// errUSAC shows that the configuration is not correct.
var errUSAC = fmt.Errorf("the configuration of USAC is not correct: %w", avutil.ErrInvalidData)

// readEscaped reads a number that has more bits if all bits of its first part are one.
//
// Parameters:
//   - r: the stream.
//   - sizes: the number of bits in each part.
func readEscaped(r *bitio.Reader, sizes ...int) int {
	sum := 0
	for _, size := range sizes {
		v := int(r.Bits(size))
		if sum += v; v < 1<<size-1 {
			break
		}
	}
	return sum
}

// readUSAC reads the part of the configuration for USAC.
//
// Parameters: refer to readStreamConfig.
func (s *streamConfig) readUSAC(r *bitio.Reader, isStrict bool) error {
	c := &s.config
	if number := r.Bits(5); number == usacRateInStream {
		c.ExtensionRate = int(r.Bits(24))
	} else {
		c.ExtensionRate = usacRates[number]
	}
	if c.ExtensionRate == 0 {
		return errUSAC
	}
	mode := r.Bits(3)
	if mode == 2 || mode == 4 {
		return fmt.Errorf("USAC with this ratio of the sample rates is not supported: %w", avutil.ErrUnsupported)
	}
	c.ShortFrames, c.SBR, c.SampleRate = mode == 0, mpeg4audio.Absent, c.ExtensionRate
	if mode == 3 {
		c.SBR = mpeg4audio.Present
		c.SampleRate /= 2
	}
	c.RateIndex, c.ChannelConfig = nearestRate(c.SampleRate), 0

	placements, channels, err := readUSACChannels(r, isStrict)
	if err != nil {
		return err
	}
	config := &usacConfig{loudness: noLoudness}
	if s.placements, err = config.readElements(r, placements, channels, c.SBR == mpeg4audio.Present); err != nil {
		return err
	}
	if r.Flag() {
		if err := config.readExtensions(r); err != nil {
			return err
		}
	}
	s.usac = config
	return nil
}

// readUSACChannels reads the channels of the output.
//
// Parameters: refer to readStreamConfig.
//
// The result contains the elements, or nil if the stream does not have a usual channel configuration. The second result is the
// number of channels.
func readUSACChannels(r *bitio.Reader, isStrict bool) ([]placement, int, error) {
	if configuration := int(r.Bits(5)); configuration != 0 {
		list, err := defaultPlacement(configuration, isStrict)
		return list, countChannels(list), err
	}
	count := readEscaped(r, 5, 8, 16)
	if count == 0 || count > maxChannels {
		return nil, 0, errUSAC
	}
	r.Skip(5 * count) // The loudspeakers. As in FFmpeg, the types of the elements give the layout of the output.
	return nil, count, nil
}

// readElements reads the description of the elements.
//
// Parameters:
//   - r: the stream.
//   - expected: the elements of the channel configuration, or nil.
//   - channels: the number of channels in the output.
//   - hasReplication: true if the elements use spectral band replication.
//
// The result contains the elements with audio.
func (c *usacConfig) readElements(r *bitio.Reader, expected []placement, channels int, hasReplication bool) ([]placement, error) {
	count := readEscaped(r, 4, 8, 16) + 1
	if count > mostUSACElements {
		return nil, errUSAC
	}
	c.elements = make([]usacElement, count)
	var list []placement
	var numbers [usacExtension]int
	for i := range c.elements {
		e := &c.elements[i]
		e.kind = usacKind(r.Bits(2))
		if e.kind == usacExtension {
			if err := e.readExtension(r); err != nil {
				return nil, err
			}
			continue
		}
		p := placement{kind: [...]elementType{singleElement, pairElement, lowElement}[e.kind], at: front}
		if e.kind == usacLow {
			p.at = low
		}
		if len(list) >= channels || expected != nil && (len(list) >= len(expected) || expected[len(list)].kind != p.kind) {
			return nil, errUSAC
		}
		if expected != nil {
			p.at = expected[len(list)].at
		}
		p.id = numbers[e.kind]
		numbers[e.kind]++
		list = append(list, p)
		if e.kind != usacLow {
			if err := e.readAudio(r, hasReplication); err != nil {
				return nil, err
			}
		}
	}
	if expected != nil && len(list) != len(expected) {
		return nil, errUSAC
	}
	return list, nil
}

// readAudio reads the description of an element with one or two channels.
//
// Parameters:
//   - r: the stream.
//   - hasReplication: true if the element uses spectral band replication.
func (e *usacElement) readAudio(r *bitio.Reader, hasReplication bool) (err error) {
	e.hasWarp, e.hasNoise, e.hasReplication = r.Flag(), r.Flag(), hasReplication
	if !hasReplication {
		return nil
	}
	if r.Bits(3) != 0 {
		return fmt.Errorf("the enhanced spectral band replication of USAC is not supported: %w", avutil.ErrUnsupported)
	}
	e.header.spectrum.start, e.header.spectrum.stop = int(r.Bits(4)), int(r.Bits(4))
	e.header.readOptions(r)
	if e.kind == usacPair {
		if e.stereo = stereoMode(r.Bits(2)); e.stereo != stereoUsual {
			e.surround, err = readSurroundConfig(r, e.stereo >= stereoResidual)
		}
	}
	return err
}

// readExtension reads the description of an extension. The decoder ignores the data of all extensions.
//
// Parameters:
//   - r: the stream.
func (e *usacElement) readExtension(r *bitio.Reader) error {
	kind, size := readEscaped(r, 4, 8, 16), readEscaped(r, 4, 8, 16)
	if r.Flag() {
		e.size = readEscaped(r, 8, 16) + 1
	}
	e.isFragmented = r.Flag()
	switch start := limitedPosition(r); kind {
	case 0: // As in FFmpeg, the size has no effect on a fill element.
	case extensionDynamicRange:
		skipDynamicRange(r)
		left := 8*size - (limitedPosition(r) - start)
		if left < 0 {
			return errUSAC
		}
		r.Skip(left)
	default:
		r.Skip(8 * size)
	}
	return nil
}

// skipDynamicRange ignores the description of the dynamic range.
//
// Parameters:
//   - r: the stream.
func skipDynamicRange(r *bitio.Reader) {
	if r.Flag() {
		r.Skip(18) // The sample rate.
	}
	downmixes, coefficients, instructions := int(r.Bits(7)), 0, 0
	if r.Flag() {
		coefficients, instructions = int(r.Bits(3)), int(r.Bits(4))
	}
	if r.Bits(3+6) != 0 {
		return // FFmpeg does not support this description. It then uses only the size of the data.
	}
	channels := int(r.Bits(7))
	if r.Flag() && r.Bits(8) == 0 {
		r.Skip(7 * channels) // The positions of the loudspeakers.
	}
	for range downmixes {
		r.Skip(7)
		outputs := int(r.Bits(7))
		if r.Skip(8); r.Flag() {
			r.Skip(4 * outputs * channels)
		}
	}
	r.Skip((4 + 7) * coefficients)
	for range instructions {
		r.Skip(6 + 4 + 7)
		if r.Flag() {
			r.Skip(7 * int(r.Bits(3)))
		}
		if effects := r.Bits(16); effects&(3<<10) == 0 && r.Flag() {
			r.Skip(8) // The highest level.
		}
		if r.Flag() { // The range of the loudness.
			if r.Skip(6); r.Flag() {
				r.Skip(6)
			}
		}
	}
	if r.Flag() {
		skipSizedExtensions(r, nil)
	}
}

// skipSizedExtensions reads extensions until the end mark.
//
// Parameters:
//   - r: the stream.
//   - read: reads the data of an extension, or nil to ignore all data.
//
// The result is false if an extension has more data than its size.
func skipSizedExtensions(r *bitio.Reader, read func(kind uint32)) bool {
	for {
		kind := r.Bits(4)
		if kind == 0 {
			return true
		}
		size := int(r.Bits(int(r.Bits(4))+4)) + 1
		start := limitedPosition(r)
		if read != nil {
			read(kind)
		}
		left := size - (limitedPosition(r) - start)
		if left < 0 {
			return false
		}
		r.Skip(left)
	}
}

// readExtensions reads the extensions of the configuration.
//
// Parameters:
//   - r: the stream.
func (c *usacConfig) readExtensions(r *bitio.Reader) error {
	for range readEscaped(r, 2, 4, 8) + 1 {
		kind, size := readEscaped(r, 4, 8, 16), readEscaped(r, 4, 8, 16)
		switch kind { // As in FFmpeg, the size has no effect on the known extensions.
		case extensionLoudness:
			c.loudness = noLoudness
			if !c.readLoudness(r) {
				return errUSAC
			}
		case extensionStream:
			r.Skip(16)
		default:
			r.Skip(8 * size)
		}
	}
	return nil
}

// readLoudness reads the loudness of the sound.
//
// Parameters:
//   - r: the stream.
//
// The result is false if the data is not correct.
func (c *usacConfig) readLoudness(r *bitio.Reader) bool {
	total := 0 // The number of entries for this sound.
	read := func(hasEqualizer bool) {
		albums, count := int(r.Bits(6)), int(r.Bits(6))
		for i := range albums + count {
			loudness := readLoudnessEntry(r, hasEqualizer)
			if i < albums {
				continue // The entry is for all sounds of an album.
			}
			if total++; total <= mostLoudnessValues && c.loudness == noLoudness {
				c.loudness = loudness
			}
		}
	}
	read(false)
	return !r.Flag() || skipSizedExtensions(r, func(kind uint32) {
		if kind == loudnessEqualizer {
			read(true)
		}
	})
}

// readLoudnessEntry reads one entry of the loudness data.
//
// Parameters:
//   - r: the stream.
//   - hasEqualizer: true if the entry has the number of an equalizer.
//
// The result is the number of the loudness of the sound without a change by the decoder, or noLoudness if the entry does not
// contain it.
func readLoudnessEntry(r *bitio.Reader, hasEqualizer bool) int {
	target := r.Bits(6) // This is zero for the sound without a change of its dynamic range.
	if hasEqualizer {
		target |= r.Bits(6)
	}
	target |= r.Bits(7) // The number of the downmix.
	if r.Flag() {
		r.Skip(12) // The level of the highest sample.
	}
	if r.Flag() {
		r.Skip(12 + 4 + 2) // The highest level of the signal between the samples.
	}
	result := noLoudness
	for range r.Bits(4) {
		method, size := r.Bits(4), 8
		switch method {
		case 7: // The level of the mix.
			size = 5
		case 8: // The type of the room.
			size = 2
		}
		value := int(r.Bits(size))
		r.Skip(4 + 2)
		// Method 1 is for the complete sound, and method 2 is for a typical part.
		if target == 0 && (method == 1 || method == 2) && result == noLoudness {
			result = value
		}
	}
	return result
}
