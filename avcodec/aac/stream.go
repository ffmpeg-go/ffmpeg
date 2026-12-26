// Channels of the AAC decoder
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec.c and libavcodec/aac/aacdec_proc_template.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	rateCount        = 13  // The number of sample rates that have a table of bands.
	shortStride      = 128 // The distance between the coefficients of two short windows.
	maxShapingOrder  = 20
	maxLongTermBands = 40
	maxTypes         = 128 // The largest number of bands in all groups.
)

// windowSequence tells the lengths of the transforms in a frame.
type windowSequence uint8

const (
	onlyLong   windowSequence = iota
	longStart                 // A long transform before short transforms.
	eightShort                // Eight short transforms.
	longStop                  // A long transform after short transforms.
)

// layout contains the parts of a channel that two channels can have in common.
type layout struct {
	bands              int // The number of bands with data in each group.
	sequence, previous windowSequence

	// window and previousWindow select the window of this frame and of the last frame: 0 for a sine window, and 1 for a
	// Kaiser-Bessel derived window.
	window, previousWindow int
	windows                int // The number of transforms: 1 or 8.
	groups                 int // The number of groups of transforms that have their gains in common.
	groupLengths           [8]uint8
	starts                 []uint16 // The first coefficient of all possible bands, and the end of the last band.
	shapedBands            int      // The number of bands that the temporal noise shaping can change.

	hasPrediction  bool
	isPredictorSet bool // The predictors have their first values.
	resetGroup     int  // The number of the predictors to reset, or zero.
	isPredicted    [41]bool
	longTerm       longTermPrediction
}

// longTermPrediction describes a prediction from the output of the last frames.
type longTermPrediction struct {
	isPresent bool
	lag       int
	factor    int // The index in longTermFactors.
	isUsed    [maxLongTermBands]bool
}

// longTermFactors contains the factors of the long-term prediction.
var longTermFactors = [8]float32{0.570829, 0.696616, 0.813004, 0.911304, 0.984900, 1.067894, 1.194601, 1.369533}

// shapingFilter is one filter of the temporal noise shaping.
type shapingFilter[T number] struct {
	length       int // The number of bands.
	isDownward   bool
	order        int
	coefficients [maxShapingOrder]T
}

// shaping contains the filters of the temporal noise shaping for each window.
type shaping[T number] struct {
	isPresent bool
	counts    [8]int
	filters   [8][4]shapingFilter[T]
}

// shapingCoefficients contains the coefficients of the filters. The index is the resolution, plus 2 if the coefficients have
// one bit less than usual.
var shapingCoefficients = [4][]float32{
	{0, -0.43388373, -0.78183150, -0.97492790, 0.98480773, 0.86602539, 0.64278758, 0.34202015},
	{
		0, -0.20791170, -0.40673664, -0.58778524, -0.74314481, -0.86602539, -0.95105654, -0.99452192,
		0.99573416, 0.96182561, 0.89516330, 0.79801720, 0.67369562, 0.52643216, 0.36124167, 0.18374951,
	},
	{0, -0.43388373, 0.64278758, 0.34202015},
	{0, -0.20791170, -0.40673664, -0.58778524, 0.67369562, 0.52643216, 0.36124167, 0.18374951},
}

// channel is the state of one channel.
type channel[T number] struct {
	layout
	types    [maxTypes]bandType
	gains    [maxTypes]T
	shaping  shaping[T]
	spectrum [1024]T
	saved    [1536]T // The end of the last frames before the window.
	output   [2048]T

	predictors predictors[T] // The state of the prediction of AAC Main, or nil.
	history    []T           // The last 3072 output samples for the long-term prediction, or nil.
}

// element is a group of one or two channels.
type element[T number] struct {
	isPresent bool // The present frame contains the element.
	hasSum    [maxTypes]bool
	channels  [2]channel[T]
	coupling  coupling[T]
	usac      *usacState    // The state for USAC, or nil.
	high      replicator[T] // Makes the high frequencies, or nil if the element has no data for it yet.
}

// errPastEnd shows that the data is too short.
var errPastEnd = fmt.Errorf("the frame ends too early: %w", avutil.ErrInvalidData)

// readLayout reads the common part of one or two channels.
//
// Parameters:
//   - l: gets the values.
func (d *decoder[T]) readLayout(l *layout) error {
	err := d.readLayoutFields(l)
	if err == nil && l.bands > len(l.starts)-1 {
		err = fmt.Errorf("%d bands are more than the limit of %d: %w", l.bands, len(l.starts)-1, avutil.ErrInvalidData)
	}
	if err != nil {
		l.bands = 0
	}
	return err
}

// readLayoutFields is the part of [decoder.readLayout] that has no checks of the number of bands.
func (d *decoder[T]) readLayoutFields(l *layout) error {
	r, config := &d.bits, &d.present.config
	object := config.Object
	isLowDelay := object == mpeg4audio.ERAACLD || object == mpeg4audio.ERAACELD
	if object != mpeg4audio.ERAACELD {
		r.Skip(1)
		l.previous, l.sequence = l.sequence, windowSequence(r.Bits(2))
		if object == mpeg4audio.ERAACLD && l.sequence != onlyLong {
			l.sequence = onlyLong
			return fmt.Errorf("AAC-LD cannot have short windows: %w", avutil.ErrInvalidData)
		}
		l.previousWindow, l.window = l.window, int(r.Bit())
	}
	l.groups, l.groupLengths[0] = 1, 1
	if l.sequence == eightShort {
		l.bands = int(r.Bits(4))
		for range 7 {
			if r.Flag() {
				l.groupLengths[l.groups-1]++
			} else {
				l.groupLengths[l.groups] = 1
				l.groups++
			}
		}
		l.setBands(8, &layout128, &layout120, config)
		l.hasPrediction = false
		return nil
	}

	l.bands = int(r.Bits(6))
	if isLowDelay {
		l.setBands(1, &layout512, &layout480, config)
		if l.starts == nil {
			return fmt.Errorf("the low delay formats do not support the sample rate: %w", avutil.ErrInvalidData)
		}
	} else {
		l.setBands(1, &layout1024, &layout960, config)
	}
	if object != mpeg4audio.ERAACELD {
		l.hasPrediction, l.resetGroup = r.Flag(), 0
	}
	if !l.hasPrediction {
		return nil
	}
	switch object {
	case mpeg4audio.AACMain:
		return d.readPrediction(l)
	case mpeg4audio.AACLC, mpeg4audio.ERAACLC:
		return fmt.Errorf("AAC-LC cannot have a prediction: %w", avutil.ErrInvalidData)
	case mpeg4audio.ERAACLD:
		return fmt.Errorf("the long-term prediction of AAC-LD is not supported: %w", avutil.ErrUnsupported)
	}
	d.readLongTerm(l)
	return nil
}

// setBands selects the bands.
//
// Parameters:
//   - windows: the number of transforms.
//   - usual, short: the bands for the usual length of a frame, and for frames with fewer samples.
//   - config: the configuration of the stream.
func (l *layout) setBands(windows int, usual, short *bandLayout, config *mpeg4audio.Config) {
	if config.ShortFrames {
		usual = short
	}
	l.windows, l.starts, l.shapedBands = windows, usual.starts[config.RateIndex], int(usual.shaped[config.RateIndex])
}

// readPrediction reads the data for the prediction of AAC Main.
//
// Parameters:
//   - l: gets the values.
func (d *decoder[T]) readPrediction(l *layout) error {
	r := &d.bits
	if r.Flag() {
		if l.resetGroup = int(r.Bits(5)); l.resetGroup == 0 || l.resetGroup > 30 {
			return fmt.Errorf("the group %d of predictors does not exist: %w", l.resetGroup, avutil.ErrInvalidData)
		}
	}
	for band := range min(l.bands, int(predictedBands[d.present.config.RateIndex])) {
		l.isPredicted[band] = r.Flag()
	}
	return nil
}

// readLongTerm reads the data of the long-term prediction.
//
// Parameters:
//   - l: gets the values.
func (d *decoder[T]) readLongTerm(l *layout) {
	r, p := &d.bits, &l.longTerm
	if p.isPresent = r.Flag(); !p.isPresent {
		return
	}
	p.lag, p.factor = int(r.Bits(11)), int(r.Bits(3))
	for band := range min(l.bands, maxLongTermBands) {
		p.isUsed[band] = r.Flag()
	}
}

// readTypes reads the type of each band.
//
// Parameters:
//   - c: the channel.
func (d *decoder[T]) readTypes(c *channel[T]) error {
	r, size := &d.bits, 5
	if c.sequence == eightShort {
		size = 3
	}
	for g := range c.groups {
		types := c.types[g*c.bands:][:c.bands]
		for len(types) > 0 {
			kind := bandType(r.Bits(4))
			if kind == bandReserved {
				return fmt.Errorf("invalid band type: %w", avutil.ErrInvalidData)
			}
			length := 0
			for isLast := false; !isLast; {
				part := int(r.Bits(size))
				length += part
				isLast = part != 1<<size-1
				if r.Left() < 0 {
					return errPastEnd
				}
				if length > len(types) {
					return fmt.Errorf("a section has too many bands: %w", avutil.ErrInvalidData)
				}
			}
			for i := range types[:length] {
				types[i] = kind
			}
			types = types[length:]
		}
	}
	return nil
}

// scaleZero is the number of the scale factor code for no difference.
const scaleZero = 60

// readGains reads the gain of each band.
//
// Parameters:
//   - c: the channel.
//   - global: the first gain.
func (d *decoder[T]) readGains(c *channel[T], global int) error {
	const noiseOffset = 90
	r := &d.bits
	difference := func() int { return int(r.VLC(scaleBook)) - scaleZero }
	scale, energy, position, isFirst := global, global-noiseOffset, 0, true
	for i := range c.groups * c.bands {
		switch c.types[i] {
		case bandZero:
			c.gains[i] = 0
		case bandIntensity, bandIntensity2:
			position += difference()
			c.gains[i] = gain[T](-min(max(position, -highestGain), -lowestGain))
		case bandNoise:
			if isFirst {
				energy += int(r.Bits(9)) - 256
			} else {
				energy += difference()
			}
			isFirst = false
			c.gains[i] = -gain[T](min(max(energy, lowestGain), highestGain))
		default:
			if scale += difference(); scale < 0 || scale > math.MaxUint8 {
				return fmt.Errorf("the scale factor %d is not correct: %w", scale, avutil.ErrInvalidData)
			}
			c.gains[i] = -gain[T](scale + lowestGain)
		}
	}
	return nil
}

// readPulses reads pulses.
//
// Parameters:
//   - c: the channel.
//   - pulses: memory for the pulses.
//
// The result contains the pulses.
func (d *decoder[T]) readPulses(c *channel[T], pulses *[4]pulse) ([]pulse, error) {
	r := &d.bits
	count, band, bands := int(r.Bits(2))+1, int(r.Bits(6)), len(c.starts)-1
	if c.sequence == eightShort || band >= bands {
		return nil, errPulse
	}
	position := int(c.starts[band])
	for i := range pulses[:count] {
		position += int(r.Bits(5))
		if position >= int(c.starts[bands]) {
			return nil, errPulse
		}
		pulses[i] = pulse{position, int32(r.Bits(4))}
	}
	return pulses[:count], nil
}

// errPulse shows that the pulses are not correct.
var errPulse = fmt.Errorf("the pulses are not correct: %w", avutil.ErrInvalidData)

// readShaping reads the filters of the temporal noise shaping.
//
// Parameters:
//   - s: gets the filters.
//   - l: the layout of the channel.
func (d *decoder[T]) readShaping(s *shaping[T], l *layout) error {
	// These are the sizes of the fields and the limit of the order.
	countSize, lengthSize, orderSize, highest := 2, 6, 5, 12
	if l.sequence == eightShort {
		countSize, lengthSize, orderSize, highest = 1, 4, 3, 7
	} else if d.present.config.Object == mpeg4audio.AACMain {
		highest = maxShapingOrder
	}
	if d.present.config.Object == mpeg4audio.USAC {
		highest = maxShapingOrder // USAC has no limit, but the field has only 4 bits.
		if l.sequence != eightShort {
			orderSize = 4
		}
	}
	r := &d.bits
	for window := range l.windows {
		s.counts[window] = int(r.Bits(countSize))
		if s.counts[window] == 0 {
			continue
		}
		resolution := int(r.Bit())
		for i := range s.counts[window] {
			f := &s.filters[window][i]
			f.length, f.order = int(r.Bits(lengthSize)), int(r.Bits(orderSize))
			if f.order > highest {
				err := fmt.Errorf("the filter order %d is larger than %d: %w", f.order, highest, avutil.ErrInvalidData)
				f.order = 0
				return err
			}
			if f.order == 0 {
				continue
			}
			f.isDownward = r.Flag()
			compression := int(r.Bit())
			values := shapingCoefficients[2*compression+resolution]
			for j := range f.order {
				f.coefficients[j] = fromFloat[T](values[r.Bits(resolution+3-compression)], 31)
			}
		}
	}
	return nil
}

// skipGainControl ignores the data of the gain control, which FFmpeg does not support.
//
// Parameters:
//   - sequence: the sequence of the channel.
func (d *decoder[T]) skipGainControl(sequence windowSequence) {
	// These are the number of windows, and the sizes of a location in the first window and in the other windows.
	form := [4][3]int{onlyLong: {1, 5, 5}, longStart: {2, 4, 2}, eightShort: {8, 2, 2}, longStop: {2, 4, 5}}[sequence]
	r := &d.bits
	for range r.Bits(2) {
		size := form[1]
		for range form[0] {
			r.Skip(int(r.Bits(3)) * (4 + size))
			size = form[2]
		}
	}
}

// readChannel reads one channel.
//
// Parameters:
//   - c: the channel.
//   - isCommon: true if the channel already has its layout from the pair.
func (d *decoder[T]) readChannel(c *channel[T], isCommon bool) (err error) {
	defer func() {
		if err != nil {
			c.shaping.isPresent = false
		}
	}()
	r, object := &d.bits, d.present.config.Object
	global := int(r.Bits(8))
	if !isCommon {
		if err := d.readLayout(&c.layout); err != nil {
			return err
		}
	}
	if err := d.readTypes(c); err != nil {
		return err
	}
	if err := d.readGains(c, global); err != nil {
		return err
	}

	isEnhanced := object == mpeg4audio.ERAACELD
	var memory [4]pulse
	var pulses []pulse
	if !isEnhanced && r.Flag() {
		if pulses, err = d.readPulses(c, &memory); err != nil {
			return err
		}
	}
	// The formats with error resilience have the filters after the gain control.
	isResilient := object >= mpeg4audio.ERAACLC
	c.shaping.isPresent = r.Flag()
	if c.shaping.isPresent && !isResilient {
		if err := d.readShaping(&c.shaping, &c.layout); err != nil {
			return err
		}
	}
	if !isEnhanced && r.Flag() {
		d.skipGainControl(c.sequence)
	}
	if c.shaping.isPresent && isResilient {
		if err := d.readShaping(&c.shaping, &c.layout); err != nil {
			return err
		}
	}
	if err := d.readSpectrum(c, pulses); err != nil {
		return err
	}
	if object == mpeg4audio.AACMain && !isCommon {
		d.predict(c)
	}
	return nil
}

// readPair reads an element with two channels.
//
// Parameters:
//   - e: the element.
func (d *decoder[T]) readPair(e *element[T]) error {
	r, object := &d.bits, d.present.config.Object
	first, second := &e.channels[0], &e.channels[1]
	isCommon, stereo := object == mpeg4audio.ERAACELD || r.Flag(), uint32(0)
	if isCommon {
		if err := d.readLayout(&first.layout); err != nil {
			return err
		}
		window := second.window
		second.layout = first.layout
		second.previousWindow = window
		if second.hasPrediction && object != mpeg4audio.AACMain {
			d.readLongTerm(&second.layout)
		}
		if stereo = r.Bits(2); stereo == 3 {
			return fmt.Errorf("the stereo mode is not correct: %w", avutil.ErrInvalidData)
		}
		if stereo != 0 {
			for i := range e.hasSum[:first.groups*first.bands] {
				e.hasSum[i] = stereo == 2 || r.Flag()
			}
		}
	}
	for i := range e.channels {
		if err := d.readChannel(&e.channels[i], isCommon); err != nil {
			return err
		}
	}
	if isCommon {
		if stereo != 0 {
			e.separate(first.bands)
		}
		if object == mpeg4audio.AACMain {
			d.predict(first)
			d.predict(second)
		}
	}
	e.copyIntensity(stereo != 0)
	return nil
}
