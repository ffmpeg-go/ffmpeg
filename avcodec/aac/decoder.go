// AAC decoder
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

// Ported to Go from libavcodec/aac/aacdec.c, libavcodec/aac/aacdec_float.c and libavcodec/aac/aacdec_fixed.c in
// FFmpeg 9.1.

package aac

import (
	"bytes"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "aac", LongName: "AAC (Advanced Audio Coding)", Type: avcodec.Audio, ID: avcodec.AAC, Options: optionNames,
		},
		ChannelsFromData: true,
		New:              newDecoder[float32],
	})
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "aac_fixed", LongName: "AAC (Advanced Audio Coding)", Type: avcodec.Audio, ID: avcodec.AAC, Options: optionNames,
		},
		ChannelsFromData: true,
		New:              newDecoder[int32],
	})
}

// optionNames lists the options of the decoders.
var optionNames = []string{"dual_mono_mode", "channel_order", "target_level", "strict"}

// decoder converts packets to frames.
type decoder[T number] struct {
	parameters avcodec.Parameters
	frame      avutil.Frame

	// These fields contain the options.
	isStrict       bool
	isCoded        bool // Keep the order of the channels in the stream.
	forcedDualMono dualMono
	targetLevel    int // The loudness of the output of USAC in decibels, or zero for no change.

	present, last outputConfig
	elements      [lowElement + 1][maxElements]*element[T]
	byTag         [lowElement + 1][maxElements]*element[T] // The elements for the numbers in the stream.
	outputs       []*channel[T]                            // The channels in the order of the output.

	// These fields are for the present frame.
	bits      bitio.Reader
	quantized [1024]int32
	samples   [1024]T
	found     int  // The number of elements before the present one.
	isKey     bool // The decoder can start at the frame.
	hasAudio  bool // The frame has a channel that is not a coupling channel.
	delay     int  // The delay of the encoder that the decoder found, or zero.
	dualMono  dualMono

	noise noise
	banks banks[T]
}

// dualMono tells what to do with two separate channels, which can be two languages.
type dualMono int

const (
	automatic dualMono = iota - 1 // Obey the packet.
	both
	onlyFirst
	onlySecond
)

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the private options.
func newDecoder[T number](stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	return newDecoderOf[T](stream, options)
}

// newDecoderOf is newDecoder with a result that other decoders can use.
//
// Parameters: refer to newDecoder.
func newDecoderOf[T number](stream *avcodec.Parameters, options *avutil.Options) (*decoder[T], error) {
	d := &decoder[T]{
		parameters: *stream,
		isStrict:   options.Compliance() >= avutil.ComplianceStrict,
		isCoded:    options.NamedInt("channel_order", 0, 0, 1, map[string]int{"default": 0, "coded": 1}) == 1,
		forcedDualMono: dualMono(options.NamedInt("dual_mono_mode", int(automatic), int(automatic), int(onlySecond),
			map[string]int{"auto": int(automatic), "main": int(onlyFirst), "sub": int(onlySecond), "both": int(both)})),
		targetLevel: int(options.Int("target_level", 0, -70, 0)),
		noise:       0x1f2e3d4c,
	}
	d.parameters.SampleFormat = avutil.SampleFloatPlanar
	if isFixed[T]() {
		d.parameters.SampleFormat = avutil.SampleS32Planar
	}
	if stream.SampleRate > 96000 {
		return nil, fmt.Errorf("the sample rate %d is too high: %w", stream.SampleRate, avutil.ErrInvalidData)
	}
	d.present.config.SampleRate = stream.SampleRate
	if len(stream.Extradata) > 0 {
		if err := d.readExtradata(stream.Extradata); err != nil {
			return nil, err
		}
	} else {
		d.guessConfig()
	}
	d.updatePreroll()
	return d, nil
}

// updatePreroll calculates the number of samples to decode after a seek before the output is correct. Each frame uses the
// end of the last frame.
func (d *decoder[T]) updatePreroll() {
	c := &d.present.config
	frame, frames := 1024, 1
	if c.ShortFrames {
		frame = 960
		if c.Object == mpeg4audio.USAC {
			frame = 768
		}
	}
	if isLowDelay(c.Object) {
		frame /= 2
	}
	if c.Object == mpeg4audio.ERAACELD {
		frames += 2
	}
	if c.SBR == mpeg4audio.Present {
		frames++
		if c.ExtensionRate > c.SampleRate {
			frame *= 2
		}
	}
	d.parameters.SeekPreroll = max(d.parameters.SeekPreroll, frame*frames)
}

// isLowDelay tells if the frames of a format have only the half of the usual number of samples.
//
// Parameters:
//   - object: the format.
func isLowDelay(object mpeg4audio.ObjectType) bool {
	return object == mpeg4audio.ERAACLD || object == mpeg4audio.ERAACELD
}

// Parameters returns the format of the frames.
func (d *decoder[T]) Parameters() *avcodec.Parameters { return &d.parameters }

// TakeDelay implements [avcodec.DelayFinder].
func (d *decoder[T]) TakeDelay() int {
	delay := d.delay
	d.delay = 0
	return delay
}

// Flush implements [avcodec.Flusher].
func (d *decoder[T]) Flush() {
	for _, list := range d.elements {
		for _, e := range list {
			if e != nil {
				clear(e.channels[0].saved[:])
				clear(e.channels[1].saved[:])
			}
		}
	}
	d.resetUSAC()
}

// Decode makes a frame from each frame in a packet. The frames after the first one have no time.
func (d *decoder[T]) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	pts := packet.PTS
	for data := packet.Data; len(data) > 0; {
		samples, err := d.decodePacket(packet, data)
		if err != nil {
			return err
		}
		if err := d.emit(pts, packet.Duration, samples, emit); err != nil {
			return err
		}
		used := (d.bits.Position() + 7) / 8
		if used == 0 || used >= len(data) || len(bytes.TrimLeft(data[used:], "\x00")) == 0 {
			break
		}
		data, pts = data[used:], avutil.NoTimestamp
	}
	return nil
}

// emit makes the output frame from the channels.
//
// Parameters:
//   - pts, duration: the time of the frame.
//   - samples: the number of samples in each channel. If it is zero, there is no frame.
//   - emit: gets the frame.
func (d *decoder[T]) emit(pts, duration int64, samples int, emit func(*avutil.Frame) error) error {
	if samples == 0 {
		return nil
	}
	p := &d.parameters
	if p.SampleRate <= 0 || p.Layout.Channels == 0 {
		return fmt.Errorf("the sample rate or the number of channels is not known: %w", avutil.ErrInvalidData)
	}
	f := &d.frame
	f.PTS, f.Duration, f.Key = pts, duration, d.isKey
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = p.SampleFormat, p.SampleRate, p.Layout, samples
	f.AllocateAudio()
	defer f.Release()
	for i, data := range f.Data {
		if i < len(d.outputs) {
			copy(avutil.View[T](data), d.outputs[i].output[:samples])
		} else {
			clear(data)
		}
	}
	return emit(f)
}

// decodePacket makes the samples of one frame.
//
// Parameters:
//   - packet: the packet.
//   - data: the data of the packet that the decoder did not use.
//
// The result is the number of samples in each channel.
func (d *decoder[T]) decodePacket(packet *avcodec.Packet, data []byte) (int, error) {
	if extradata := packet.SideData.Get(avcodec.SideNewExtradata); extradata != nil {
		d.present.certainty = unknown
		if err := d.readExtradata(extradata); err != nil {
			return 0, err
		}
	}
	d.dualMono = both
	if mode := packet.SideData.Get(avcodec.SideJapaneseDualMono); len(mode) > 0 {
		d.dualMono = onlyFirst + dualMono(mode[0])
	}
	if d.forcedDualMono != automatic {
		d.dualMono = d.forcedDualMono
	}
	d.bits = bitio.NewReader(data)
	return d.decodeFrame()
}

// decodeFrame makes the samples of the frame at the present position.
//
// The result is the number of samples in each channel.
func (d *decoder[T]) decodeFrame() (int, error) {
	d.found, d.isKey = 0, true
	decode := d.decodeUsual
	if object := d.present.config.Object; object == mpeg4audio.USAC {
		decode = d.decodeUSAC
	} else if object >= mpeg4audio.ERAACLC {
		return d.decodeResilient()
	}
	samples, err := decode()
	if err != nil {
		d.goBack()
	}
	return samples, err
}

// setProfile sets the profile from the format in the configuration.
func (d *decoder[T]) setProfile() {
	d.parameters.Profile = avcodec.KnownGrade(int(d.present.config.Object) - 1)
}

// readHeader reads the header of a frame in an ADTS file.
func (d *decoder[T]) readHeader() error {
	h, err := ParseADTSHeader(d.bits.Rest())
	if err != nil {
		return err
	}
	d.bits.Skip(8 * ADTSHeaderSize)
	d.save()
	c := &d.present.config
	c.ChannelConfig = h.ChannelConfig
	if h.ChannelConfig != 0 {
		list, err := defaultPlacement(h.ChannelConfig, d.isStrict)
		if err != nil {
			return err
		}
		if err := d.configure(list, trialFrame); err != nil {
			return err
		}
	} else if d.dualMono != both && d.last.certainty == unknown {
		// Japanese television has streams with two languages that do not have a program configuration.
		if err := d.configure(twoSingles(), trialFrame); err != nil {
			return err
		}
	}
	c.SampleRate, c.RateIndex, c.Object, c.ShortFrames = h.SampleRate, h.RateIndex, h.Object, false
	if last := &d.last; last.certainty != locked || last.config.ChannelConfig != h.ChannelConfig ||
		last.config.SampleRate != h.SampleRate {
		c.SBR, c.PS = mpeg4audio.Unknown, mpeg4audio.Unknown
	}
	if h.HasChecksum {
		d.bits.Skip(16)
	}
	return nil
}

// decodeUsual makes the samples of a frame that contains the types of its elements.
//
// The result is the number of samples in each channel.
func (d *decoder[T]) decodeUsual() (int, error) {
	r, c := &d.bits, &d.present.config
	if r.Peek(12) == 0xFFF {
		if err := d.readHeader(); err != nil {
			return 0, err
		}
		if c.RateIndex >= rateCount {
			return 0, fmt.Errorf("invalid number %d for the sample rate: %w", c.RateIndex, avutil.ErrInvalidData)
		}
	}
	d.setProfile()
	samples, singles, err := d.readElements()
	if err != nil || d.parameters.Layout.Channels == 0 {
		return 0, err
	}
	isDoubled := c.SBR == mpeg4audio.Present && c.ExtensionRate > c.SampleRate
	rate := c.SampleRate
	if isDoubled {
		samples, rate = 2*samples, 2*rate
	}
	if err := d.synthesize(samples); err != nil {
		return 0, err
	}
	if d.present.certainty != unknown && d.hasAudio {
		d.parameters.SampleRate, d.parameters.FrameSize = rate, samples
		d.updatePreroll()
		d.present.certainty = locked
	}
	d.chooseLanguage(singles)
	return samples, nil
}

// chooseLanguage copies one of two separate channels to the other channel, if the packet or the options select it.
//
// Parameters:
//   - singles: the number of separate channels in the frame.
func (d *decoder[T]) chooseLanguage(singles int) {
	if d.dualMono == both || singles != 2 || d.present.outputLayout != avutil.Stereo {
		return
	}
	switch first, second := d.outputs[0], d.outputs[1]; d.dualMono {
	case onlyFirst:
		second.output = first.output
	case onlySecond:
		first.output = second.output
	}
}

// readElements reads all elements of a frame.
//
// The result is the number of samples in a channel for the usual sample rate, and the number of elements with one channel.
func (d *decoder[T]) readElements() (samples, singles int, err error) {
	r, c := &d.bits, &d.present.config
	alignment := r.Position()
	var counts [lowElement + 1][maxElements]int
	hasProgram := false
	var last *element[T]
	lastKind := endElement
	d.hasAudio = false
	for {
		kind := elementType(r.Bits(3))
		if kind == endElement {
			return samples, singles, nil
		}
		id := int(r.Bits(4))
		if d.parameters.Layout.Channels == 0 && kind != programElement {
			return 0, 0, fmt.Errorf("the channels are not known: %w", avutil.ErrInvalidData)
		}
		switch {
		case kind <= lowElement:
			if counts[kind][id]++; counts[kind][id] > 2 {
				return 0, 0, fmt.Errorf("the frame has a channel element too often: %w", avutil.ErrInvalidData)
			}
			e := d.find(kind, id)
			if e == nil {
				return 0, 0, fmt.Errorf("the configuration does not have the channel element %d.%d: %w", kind, id, avutil.ErrInvalidData)
			}
			if samples = 1024; c.ShortFrames {
				samples = 960
			}
			e.isPresent = true
			last, lastKind = e, kind
			if kind == singleElement {
				singles++
			}
			if kind == couplingElement {
				err = d.readCoupling(e)
			} else {
				err = d.readAudio(e, kind)
				d.hasAudio = true
			}
		case kind == dataElement:
			err = skipData(r)
		case kind == programElement:
			isSaved := d.save()
			if hasProgram && !isSaved {
				return 0, 0, fmt.Errorf("the frame has more than one program configuration: %w", avutil.ErrInvalidData)
			}
			var list []placement
			if list, err = readProgram(r, alignment); err != nil {
				break
			}
			if hasProgram {
				d.goBack()
				break
			}
			if err = d.configure(list, trialProgram); err == nil {
				c.ChannelConfig = 0
			}
			hasProgram = true
		default:
			err = d.readFill(id, last, lastKind)
		}
		if err != nil {
			return 0, 0, err
		}
		if r.Left() < 3 {
			return 0, 0, errPastEnd
		}
	}
}

// readAudio reads an element with channels.
//
// Parameters:
//   - e: the element.
//   - kind: the type of the element.
func (d *decoder[T]) readAudio(e *element[T], kind elementType) error {
	if kind == pairElement {
		return d.readPair(e)
	}
	return d.readChannel(&e.channels[0], false)
}

// skipData ignores an element with data.
//
// Parameters:
//   - r: the stream.
func skipData(r *bitio.Reader) error {
	isAligned, count := r.Flag(), int(r.Bits(8))
	if count == 255 {
		count += int(r.Bits(8))
	}
	if isAligned {
		r.Align()
	}
	if r.Left() < 8*count {
		return errPastEnd
	}
	r.Skip(8 * count)
	return nil
}

// These are the types of the extensions in a fill element.
const (
	extensionFill  = 0
	extensionRange = 11
	extensionSBR   = 13 // Spectral band replication. The next number is for the same data with a checksum.
)

// readFill reads a fill element, which can contain extensions.
//
// Parameters:
//   - count: the number of the element, which is a number of bytes.
//   - last: the last element with audio in the frame, or nil.
//   - kind: the type of the last element.
func (d *decoder[T]) readFill(count int, last *element[T], kind elementType) error {
	r := &d.bits
	if count == 15 {
		count += int(r.Bits(8)) - 1
	}
	if r.Left() < 8*count {
		return errPastEnd
	}
	for count > 0 {
		switch extension := r.Bits(4); extension {
		case extensionSBR, extensionSBR + 1:
			if last != nil { // As in FFmpeg, the data becomes a part of the next element if there is no audio before it.
				data := *r
				r.Skip(8*count - 4)
				return d.readReplication(data, count, last, kind, extension != extensionSBR)
			}
		case extensionRange:
			count -= skipRange(r)
			continue
		case extensionFill:
			d.readText(8*count - 4)
		default:
			r.Skip(8*count - 4)
		}
		return nil
	}
	return nil
}

// readReplication reads the data for spectral band replication. This data can change the format of the output.
//
// Parameters:
//   - r: the data.
//   - size: the number of bytes in the fill element.
//   - e, kind: the element with the low frequencies, and its type.
//   - hasChecksum: true if the data has a checksum.
func (d *decoder[T]) readReplication(r bitio.Reader, size int, e *element[T], kind elementType, hasChecksum bool) error {
	c := &d.present.config
	isLocked := d.present.certainty == locked
	if c.SBR == mpeg4audio.Absent || c.SBR == mpeg4audio.Unknown && isLocked {
		return nil // The sample rate must not change after the first frame.
	}
	c.SBR = mpeg4audio.Present
	d.parameters.Profile = avcodec.KnownGrade(int(mpeg4audio.SBR) - 1)
	if c.PS == mpeg4audio.Unknown && !isLocked && d.parameters.Layout.Channels == 1 {
		// The parametric stereo can start in a later frame. Thus the output always has two channels.
		c.PS = mpeg4audio.Present
		d.parameters.Profile = avcodec.KnownGrade(int(mpeg4audio.PS) - 1)
		if err := d.arrange(d.present.placements, d.present.certainty); err != nil {
			return err
		}
	}
	if err := e.prepareReplication(); err != nil {
		return err
	}
	if c.ExtensionRate == 0 {
		c.ExtensionRate = 2 * c.SampleRate
	}
	if e.high.readExtension(r, size, kind, d.slots(), hasChecksum, 2*c.SampleRate, c.PS != mpeg4audio.Absent) {
		d.parameters.Profile = avcodec.KnownGrade(int(mpeg4audio.PS) - 1)
	}
	return nil
}

// slots returns the number of time slots in a frame for the spectral band replication.
func (d *decoder[T]) slots() int {
	if d.present.config.ShortFrames {
		return shortFrameSlots
	}
	return usualSlots
}

// prepareReplication makes the replicator of an element if it has none.
func (e *element[T]) prepareReplication() (err error) {
	if e.high == nil {
		e.high, err = newReplicator[T]()
	}
	return err
}

// readText reads a fill extension, which can contain the name of the encoder.
//
// Parameters:
//   - size: the number of bits in the extension.
func (d *decoder[T]) readText(size int) {
	r := &d.bits
	end := r.Position() + size
	if size >= 13+7*8 {
		r.Skip(13)
		text := make([]byte, 0, 255)
		for left := size - 13; left >= 8 && len(text) < cap(text); left -= 8 {
			text = append(text, byte(r.Bits(8)))
		}
		var major, minor int
		if n, _ := fmt.Sscanf(string(text), "libfaac %d.%d", &major, &minor); n == 2 {
			d.delay = 1024 // This encoder has a delay of one frame.
		}
	}
	r.SetPosition(end)
}

// skipRange ignores the information about the dynamic range.
//
// Parameters:
//   - r: the stream.
//
// The result is the number of bytes that the function used.
func skipRange(r *bitio.Reader) int {
	start, bands := r.Position()-4, 1
	if r.Flag() {
		r.Skip(8) // The number of the program.
	}
	if r.Flag() { // These channels do not use the information.
		for channels := 7; ; channels += 7 {
			if r.Skip(7); channels >= maxChannels-7 || !r.Flag() {
				break
			}
		}
	}
	if r.Flag() {
		bands += int(r.Bits(4))
		r.Skip(4 + 8*bands)
	}
	if r.Flag() {
		r.Skip(8) // The reference level.
	}
	r.Skip(8 * bands)
	return (r.Position() - start) / 8
}

// decodeResilient makes the samples of a frame of a format with error resilience. The configuration has the types of the
// elements.
//
// The result is the number of samples in each channel.
func (d *decoder[T]) decodeResilient() (int, error) {
	r, c := &d.bits, &d.present.config
	d.setProfile()
	samples := 1024
	if c.ShortFrames {
		samples = 960
	}
	if isLowDelay(c.Object) {
		samples /= 2
	}
	if c.ChannelConfig >= 13 {
		return 0, fmt.Errorf("the channel configuration %d is not supported: %w", c.ChannelConfig, avutil.ErrInvalidData)
	}
	for _, p := range defaultPlacements[c.ChannelConfig] {
		e := d.find(p.kind, p.id)
		if e == nil {
			return 0, fmt.Errorf("the configuration does not have the channel element %d.%d: %w", p.kind, p.id, avutil.ErrInvalidData)
		}
		e.isPresent = true
		if c.Object != mpeg4audio.ERAACELD {
			r.Skip(4)
		}
		if err := d.readAudio(e, p.kind); err != nil {
			return 0, err
		}
	}
	if err := d.synthesize(samples); err != nil {
		return 0, err
	}
	r.Skip(r.Left())
	return samples, nil
}

// synthesize converts the coefficients of all elements to samples.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (d *decoder[T]) synthesize(samples int) error {
	config := &d.present.config
	bank, err := d.banks.find(config)
	if err != nil {
		return err
	}
	hasLongTerm, hasStereo := config.Object == mpeg4audio.AACLTP, config.PS == mpeg4audio.Present
	for kind := lowElement; ; kind-- { // The coupling elements must be before their targets.
		for id, e := range d.elements[kind] {
			if e == nil {
				continue
			}
			channels := e.channels[:1]
			if kind == pairElement {
				channels = e.channels[:2]
			}
			if !e.isPresent {
				for i := range channels {
					clear(channels[i].output[:samples])
				}
				continue
			}
			e.isPresent = false
			if kind <= pairElement {
				d.couple(e, kind, id, beforeShaping)
			}
			if hasLongTerm && e.channels[0].hasPrediction {
				for i := range channels {
					if channels[i].longTerm.isPresent {
						d.banks.longTerm.predict(&channels[i])
					}
				}
			}
			for i := range e.channels {
				if c := &e.channels[i]; c.shaping.isPresent {
					c.shaping.apply(&c.spectrum, &c.layout, true)
				}
			}
			if kind <= pairElement {
				d.couple(e, kind, id, beforeTransform)
			}
			if kind != couplingElement || e.coupling.point == afterTransform {
				for i := range channels {
					bank.synthesize(&channels[i], &d.samples)
					if hasLongTerm {
						d.banks.longTerm.update(&channels[i], &d.samples)
					}
				}
				if config.SBR == mpeg4audio.Present {
					if err := e.prepareReplication(); err != nil {
						return err
					}
					e.high.apply(kind, d.slots(), config.ExtensionRate, hasStereo, e.channels[0].output[:], e.channels[1].output[:])
				}
			}
			if kind <= couplingElement {
				d.couple(e, kind, id, afterTransform)
			}
			if kind == singleElement && hasStereo {
				channels = e.channels[:2]
			}
			for i := range channels {
				finish(channels[i].output[:samples])
			}
		}
		if kind == singleElement {
			return nil
		}
	}
}

// finish changes the level of fixed-point samples to the level of the output format.
//
// Parameters:
//   - samples: the samples.
func finish[T number](samples []T) {
	if samples, ok := any(samples).([]int32); ok {
		for i, v := range samples {
			samples[i] = int32(min(max(int64(v)*128, math.MinInt32), math.MaxInt32-0x8000)) + 0x8000
		}
	}
}
