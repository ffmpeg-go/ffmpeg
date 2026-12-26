// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dcadec.c, libavcodec/dca_core.c, libavcodec/dca_xll.c and libavcodec/dca_lbr.c in FFmpeg 9.1.

package dca

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the limits of the size of a packet.
const (
	smallestPacket = 16
	largestPacket  = 0x104000
)

// These are the profiles.
const (
	profileUsual      = 20
	profileSurround   = 30
	profileWide       = 40
	profileResolution = 50
	profileLossless   = 60
	profileObjects    = 61
	profileIMAX       = 62
	profileExpress    = 70
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "dca", LongName: "DCA (DTS Coherent Acoustics)", Type: avcodec.Audio, ID: avcodec.DTS,
			Options: []string{"core_only", "channel_order", "downmix", "bitexact"},
		},
		ChannelsFromData: true, New: newDecoder,
	})
}

// contents is a set of the parts of a packet that the decoder can use.
type contents uint8

// These are the values of contents.
const (
	containsCore contents = 1 << iota
	containsSubstream
	containsLossless
	containsExpress
	needsRecovery // The lossless data is not available yet, thus the output comes only from the core.
	hasResidualOK // The filters of the core have the correct history for the lossless decoder.

	parts = containsCore | containsSubstream | containsLossless | containsExpress
)

// decoder converts packets to frames.
type decoder struct {
	parameters avcodec.Parameters
	frame      avutil.Frame
	swapped    []byte

	// These fields contain the options.
	coreOnly   bool
	isCoded    bool // Keep the order of the channels in the stream.
	isBitExact bool // Use only integers.
	downmix    speakerMask

	contents  contents
	core      core
	substream substream
	lossless  lossless
	express   *express

	integers       output[int32]
	floats         output[float32]
	isFixed, wides bool // The type of the filters for the last frame.
	source         coreSource
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the private options.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		parameters: *stream,
		coreOnly:   options.Bool("core_only", false),
		isCoded:    options.NamedInt("channel_order", 0, 0, 1, map[string]int{"default": 0, "coded": 1}) == 1,
		isBitExact: options.Bool("bitexact", false),
		express:    newExpress(),
	}
	const (
		layout50      = 0x607
		layout51      = 0x60F
		stereoDownmix = 0x60000000
	)
	layout := avutil.Option(options, "downmix", avutil.ChannelLayout{}, avutil.ParseLayout)
	switch layout.Mask {
	case avutil.Stereo.Mask, stereoDownmix:
		d.downmix, layout = maskStereo, avutil.Stereo
	case layout50:
		d.downmix = mask50
	case layout51:
		d.downmix = mask51
	}
	if d.downmix != 0 {
		d.parameters.Layout = layout
	}
	d.core.coreOnly, d.core.noChannels, d.lossless.downmix = d.coreOnly, d.downmix != 0, d.downmix
	d.core.wide.noise = 1
	d.integers.arithmetic = fixedArithmetic{}
	var err error
	d.floats.arithmetic, err = newFloatArithmetic()
	return d, err
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	d.core.flush()
	d.integers.reset()
	d.floats.reset()
	d.lossless.flush()
	d.express.flush()
	d.contents &= parts
}

// Decode makes a frame from a packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	last := d.contents
	d.contents = 0
	data, err := d.findFrame(packet.Data)
	if err != nil {
		return err
	}
	substream, err := d.parse(data, last)
	if err != nil {
		return err
	}
	f := &d.frame
	f.PTS, f.Duration, f.Key, f.SideData = packet.PTS, packet.Duration, true, nil
	if err := d.synthesize(last, substream); err != nil {
		return err
	}
	p := &d.parameters
	p.SampleFormat, p.SampleRate, p.Layout = f.SampleFormat, f.SampleRate, f.Layout
	f.RawBits = p.BitsPerRawSample
	err = emit(f)
	f.Release()
	return err
}

// findFrame returns the frame in a packet in the usual order of the bits.
//
// Parameters:
//   - data: the packet.
func (d *decoder) findFrame(data []byte) ([]byte, error) {
	if len(data) < smallestPacket || len(data) > largestPacket {
		return nil, invalid("size of the DTS packet")
	}
	switch binary.BigEndian.Uint32(data) {
	case syncCore, syncSubstream:
		return data, nil
	}
	for ; len(data) >= smallestPacket; data = data[1:] {
		if frame, err := normalize(d.swapped, data); err == nil {
			d.swapped = append(d.swapped[:0], frame...)
			return d.swapped, nil
		}
	}
	return nil, errSync
}

// parse reads all parts of a frame that the decoder needs. It returns the asset of the extension substream, or nil.
//
// Parameters:
//   - data: the frame.
//   - last: the parts of the last frame.
func (d *decoder) parse(data []byte, last contents) (*asset, error) {
	if binary.BigEndian.Uint32(data) == syncCore {
		if err := d.core.parse(data); err != nil {
			return nil, err
		}
		d.contents |= containsCore
		if size := (d.core.size + 3) &^ 3; len(data)-4 > size {
			data = data[size:]
		}
	}
	if d.coreOnly {
		return nil, nil
	}

	var a *asset
	if binary.BigEndian.Uint32(data) == syncSubstream && d.substream.parse(data) == nil {
		d.contents |= containsSubstream
		a = &d.substream.asset
		if a.components&hasLossless != 0 {
			err := d.lossless.parse(a.lossless.of(data), a)
			switch {
			case err == nil:
				d.contents |= containsLossless
			case errors.Is(err, errNoSync) && last&containsLossless != 0 && d.contents&containsCore != 0:
				d.contents |= containsLossless | needsRecovery
			}
		}
		if a.components&hasExpress != 0 && d.express.parse(a.express.of(data)) == nil {
			d.contents |= containsExpress
		}
	}
	if d.contents&containsCore != 0 {
		d.core.parseExtensions(data, a, d.contents&containsLossless != 0)
	}
	return a, nil
}

// synthesize makes the output frame.
//
// Parameters:
//   - last: the parts of the last frame.
//   - a: the asset of the extension substream, or nil.
func (d *decoder) synthesize(last contents, a *asset) error {
	hasCore := d.contents&containsCore != 0
	switch {
	case d.contents&containsExpress != 0:
		d.writeExpress()
		return nil
	case d.contents&containsLossless != 0:
		if hasCore {
			if err := d.filterForLossless(last); err != nil {
				return err
			}
		}
		err := d.writeLossless(a)
		if err != nil && hasCore && errors.Is(err, avutil.ErrInvalidData) {
			return d.writeCore(true)
		}
		return err
	case hasCore:
		isFixed := d.isBitExact || a != nil && a.components&hasLossless != 0
		if isFixed {
			if err := d.filterIntegers(wideUsual); err != nil {
				return err
			}
			d.contents |= hasResidualOK
		}
		return d.writeCore(isFixed)
	}
	return fmt.Errorf("no valid DTS substream: %w", avutil.ErrInvalidData)
}

// setFilters clears the filters if the last frame had a different type.
//
// Parameters:
//   - isFixed: true for integers.
//   - isWide: true for the double sample rate.
func (d *decoder) setFilters(isFixed, isWide bool) {
	if d.isFixed != isFixed || d.wides != isWide {
		d.integers.reset()
		d.floats.reset()
		d.isFixed, d.wides = isFixed, isWide
	}
}

// filterIntegers calculates the samples of the core with integers.
//
// Parameters:
//   - mode: refer to output.synthesize.
func (d *decoder) filterIntegers(mode wideMode) error {
	c, isWide := &d.core, d.core.isWide(mode)
	d.setFilters(true, isWide)
	count, err := d.integers.synthesize(c, mode)
	d.source = coreSource{mask: c.mask, rate: wideRate(c.SampleRate, isWide), count: count, samples: &d.integers.samples}
	return err
}

// wideRate returns the sample rate of the output.
//
// Parameters:
//   - rate: the sample rate of the core.
//   - isWide: true for the double sample rate.
func wideRate(rate int, isWide bool) int {
	if isWide {
		rate *= 2
	}
	return rate
}

// filterForLossless calculates the samples of the core for a frame with lossless audio.
//
// Parameters:
//   - last: the parts of the last frame.
func (d *decoder) filterForLossless(last contents) error {
	mode := wideNever
	if d.lossless.groups[0].rate == 96000 && d.core.SampleRate == 48000 {
		mode = wideEmpty
	}
	if err := d.filterIntegers(mode); err != nil {
		return err
	}
	// The history of the filters is not correct in the first frame. Thus the difference to the core gives clicks.
	if last&hasResidualOK == 0 && d.lossless.residuals > 0 && len(d.lossless.groups) > 1 {
		d.contents |= needsRecovery
	}
	d.contents |= hasResidualOK
	return nil
}

// writeCore writes the output of the core.
//
// Parameters:
//   - isFixed: true if the samples are integers. Then the filters are complete.
func (d *decoder) writeCore(isFixed bool) error {
	c, f, p := &d.core, &d.frame, &d.parameters
	all := c.mask
	if d.downmix == maskStereo && c.mode > modeMono && c.hasMix && c.mix.isStereo() {
		all = maskStereo
	}
	toStereo := all != c.mask
	var speakers []speaker
	f.Layout, speakers = arrange(all, d.isCoded)
	if isFixed {
		if err := d.integers.finish(c, toStereo); err != nil {
			return err
		}
		f.SampleRate, f.Samples, p.BitsPerRawSample = d.source.rate, d.source.count, 24
		storeIntegers(f, speakers, &d.integers.samples, 24, 24)
	} else {
		isWide := c.isWide(wideUsual)
		d.setFilters(false, isWide)
		count, err := d.floats.synthesize(c, wideUsual)
		if err == nil {
			err = d.floats.finish(c, toStereo)
		}
		if err != nil {
			return err
		}
		f.SampleRate, f.Samples, p.BitsPerRawSample = wideRate(c.SampleRate, isWide), count, 0
		storeFloats(f, speakers, &d.floats.samples)
	}

	profile := profileUsual
	switch {
	case c.used&anySubstream != 0:
		profile = profileResolution
	case c.used&(coreChannels|coreChannel) != 0:
		profile = profileSurround
	case c.used&coreWideBand != 0:
		profile = profileWide
	}
	p.Profile = avcodec.KnownGrade(profile)
	p.BitRate = 0
	if c.BitRate > 3 && c.used&anySubstream == 0 {
		p.BitRate = c.BitRate
	}

	if !toStereo && c.hasMix && !c.hasFrontDifference && !c.hasSurroundDifference && c.used&(anyChannels|coreChannel) == 0 &&
		c.mode >= mode2F2R && c.mix.isStereo() {
		n := all.count()
		f.SideData = append(f.SideData, downmixMatrix(c.mix, all, f.Layout, c.mixLevels[:n], c.mixLevels[n:]))
	}
	encoding := avutil.MatrixEncodingNone
	if c.mode == modeMatrix || toStereo && c.mix == mixLtRt {
		encoding = avutil.MatrixEncodingDolby
	}
	f.SideData = append(f.SideData, encoding)
	return nil
}

// writeLossless writes the output of the lossless decoder.
//
// Parameters:
//   - a: the asset of the extension substream.
func (d *decoder) writeLossless(a *asset) error {
	l, f, p := &d.lossless, &d.frame, &d.parameters
	var source *coreSource
	if d.contents&containsCore != 0 {
		source = &d.source
	}
	var samples [speakerCount][]int32
	mask, err := l.filter(source, d.contents&needsRecovery != 0, &samples)
	if err != nil {
		return err
	}
	if d.downmix != 0 { // Use the usual surround speakers.
		for from, to := range map[speaker]speaker{sideLeft: surroundLeft, sideRight: surroundRight} {
			if mask.has(from) {
				samples[to], mask = samples[from], mask&^from.mask()|to.mask()
			}
		}
	}

	g := &l.groups[0]
	hasMix := g.hasMix && g.mix.isStereo()
	all := mask
	if d.downmix == maskStereo && mask&maskStereo == maskStereo && hasMix {
		all = maskStereo
	}
	toStereo := all != mask
	toLeft, toRight := g.levels[0][:g.channels], g.levels[1][:g.channels] // For a mix, only this group is active.
	if toStereo {
		mixToStereo(arithmetic[int32](fixedArithmetic{}), &samples, mask, toLeft, toRight)
	}
	var speakers []speaker
	f.Layout, speakers = arrange(all, d.isCoded)
	f.SampleRate, f.Samples = g.rate*l.bands, l.samples*l.bands
	storeIntegers(f, speakers, &samples, g.storageBits, g.sourceBits)

	profile := profileLossless
	switch {
	case l.hasIMAX:
		profile = profileIMAX
	case l.hasObjects:
		profile = profileObjects
	}
	p.Profile, p.BitsPerRawSample, p.BitRate = avcodec.KnownGrade(profile), g.storageBits, 0

	if g.mask == mask && d.downmix == 0 && hasMix {
		f.SideData = append(f.SideData, downmixMatrix(g.mix, mask, f.Layout, toLeft, toRight))
	}
	encoding := avutil.MatrixEncodingNone
	switch {
	case !a.hasDirectSpeakers && a.hasStereoTotal, a.hasDirectSpeakers && toStereo && g.mix == mixLtRt:
		encoding = avutil.MatrixEncodingDolby
	case !a.hasDirectSpeakers && a.hasHeadphone:
		encoding = avutil.MatrixEncodingDolbyHeadphone
	}
	f.SideData = append(f.SideData, encoding)
	return nil
}

// writeExpress writes the output of DTS Express.
func (d *decoder) writeExpress() {
	e, f, p := d.express, &d.frame, &d.parameters
	var mask speakerMask
	for _, s := range e.speakers() {
		mask |= s.mask()
	}
	if e.hasLow {
		mask |= lowFrequency.mask()
	}
	var speakers []speaker
	f.Layout, speakers = arrange(mask, false)
	f.SampleRate, f.Samples, f.SampleFormat = e.sampleRate, e.frameSize(), avutil.SampleFloatPlanar
	f.AllocateAudio()
	var output [speakerCount][]float32
	for i, s := range speakers {
		output[s] = avutil.View[float32](f.Data[i])[:f.Samples]
	}
	e.synthesize(&output)
	p.Profile, p.BitRate, p.BitsPerRawSample = avcodec.KnownGrade(profileExpress), int64(e.bitRate), 0
	f.SideData = append(f.SideData, avutil.MatrixEncodingNone)
}
