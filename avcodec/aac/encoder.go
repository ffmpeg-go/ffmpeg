// AAC encoder
// Copyright (C) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/aacenc.c, libavcodec/aacenc.h and libavcodec/psymodel.h in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/lpc"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "aac", LongName: "AAC (Advanced Audio Coding)", ID: avcodec.AAC, Type: avcodec.Audio,
			Options: []string{
				"b", "q", "global_quality", "bt", "cutoff", "profile", "bitexact", "aac_coder", "aac_ms", "aac_is", "aac_pns",
				"aac_tns", "aac_pce", "aac_rc", "aac_nmr_speed", "aac_allow_71wide",
			},
		},
		SampleFormats:  []avutil.SampleFormat{avutil.SampleFloatPlanar},
		SampleRates:    mpeg4audio.SampleRates[:rateCount],
		SmallLastFrame: true,
		New:            newEncoder,
	})
}

// searchMethod is the method that selects the scale factors.
type searchMethod int

const (
	twoLoopSearch searchMethod = iota
	quickSearch
	ratioSearch // The search uses the ratio of the noise to the threshold. It also controls the bit rate.
)

const (
	// maxEncoderChannels is the largest number of channels of the encoder.
	maxEncoderChannels = 16

	// clippingLevel is the level from which the encoder makes the samples smaller to prevent clipping in the decoder.
	clippingLevel = 0.95

	// scaleOfQuality is the difference between two values of the option q in the unit that the encoder uses.
	scaleOfQuality = 118
)

// encoder converts frames to packets.
type encoder struct {
	parameters avcodec.Parameters
	times      avcodec.FrameTimes
	plan       *channelPlan
	elements   []codedElement
	model      *psychoacousticModel
	quantizer  quantizer
	prediction lpc.Analyzer
	hann       map[int][]float64 // The window functions for the linear prediction. The key is the length.
	ratio      *ratioCoder       // The state of the search with the noise ratio, or nil for the other methods.
	samples    [][3072]float32
	windows    encoderWindows
	buffers    [34][maxBandWidth]float32 // Temporary memory for the coefficients of some bands.

	sampleRate, rateIndex int
	bitRate               int
	channels              int
	bandwidth             int // The highest frequency in Hz.
	quality               int // The quality that the user selected, or 0.
	hasQuality            bool
	isStrict              bool // True if no frame can be larger than the bit rate permits.

	search        searchMethod
	speed         int
	usesNoise     bool
	usesShaping   bool
	usesIntensity bool
	midSide       int  // 0 for never, 1 for all bands, or -1 if the encoder selects the bands.
	isAverage     bool // True if only the average bit rate is important.
	hidesVersion  bool

	out      bitio.Writer
	memory   []byte
	frame    int     // The number of frames before the current one.
	lambda   float32 // The weight of the distortion.
	lastBits int     // The size of the last packet.
	random   uint32
}

// encoderWindows contains the windows and the transforms. The first index is 0 for long and 1 for short transforms.
type encoderWindows struct {
	sine, kaiser [2][]float32
	transforms   [2]*tx.Transform[float32]
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{
		parameters: *frames, times: avcodec.NewFrameTimes(1024), sampleRate: frames.SampleRate, channels: frames.Layout.Channels,
		random: 0x1f2e3d4c, hann: map[int][]float64{},
	}
	allowsWide, needsProgram, tolerance, cutoff := e.readOptions(options)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if e.rateIndex = slices.Index(mpeg4audio.SampleRates[:rateCount], e.sampleRate); e.rateIndex < 0 {
		return nil, fmt.Errorf("the sample rate %d is not possible: %w", e.sampleRate, avutil.ErrUnsupported)
	}
	name := frames.Layout.String()
	plan, isUsual := usualPlans[name]
	// Some decoders use the number 7 for the layout 7.1.
	if !isUsual || needsProgram || plan.number == 7 && !allowsWide {
		if plan, isUsual = programPlans[name]; !isUsual {
			return nil, fmt.Errorf("the channel layout %q is not possible: %w", name, avutil.ErrUnsupported)
		}
	}
	e.plan = &plan
	if e.bitRate == 0 {
		for _, kind := range plan.elements {
			e.bitRate += map[elementType]int{pairElement: 128000, lowElement: 16000, singleElement: 69000}[kind]
		}
	}
	e.bitRate = int(min(float64(maxChannelBits*e.channels)/1024*float64(e.sampleRate), float64(e.bitRate)))
	e.isStrict = tolerance == 0
	e.lambda = e.firstLambda()
	if e.channels > 3 {
		e.midSide = 0 // Mid/side stereo has too many errors with many channels, as in FFmpeg.
	}
	e.setBandwidth(cutoff)
	if err := e.windows.init(); err != nil {
		return nil, err
	}
	e.samples = make([][3072]float32, e.channels)
	for _, kind := range plan.elements {
		count := 1
		if kind == pairElement {
			count = 2
		}
		e.elements = append(e.elements, codedElement{kind: kind, channels: make([]codedChannel, count)})
	}
	if e.search == ratioSearch {
		e.ratio = newRatioCoder(e)
	}
	e.model = newPsychoacousticModel(e)

	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = avcodec.AAC, 0, int64(e.bitRate), 1024, 1024
	p.Extradata = e.configuration(hasHeights(frames.Layout))
	return e, nil
}

// readOptions reads the options.
//
// Parameters:
//   - o: the options.
//
// The results are true if the layout 7.1(wide) can use its number, true if the stream must contain a program, the tolerance of
// the bit rate, and the highest frequency.
func (e *encoder) readOptions(o *avutil.Options) (allowsWide, needsProgram bool, tolerance, cutoff int) {
	// Some switches can have the value -1, which is not zero.
	flag := func(name string, value int) int {
		return o.NamedInt(name, value, -1, 1, map[string]int{
			"auto": -1, "true": 1, "yes": 1, "on": 1, "y": 1, "enable": 1, "enabled": 1, "false": 0, "no": 0, "off": 0, "n": 0,
			"disable": 0, "disabled": 0,
		})
	}
	e.search = avutil.Choice(o, "aac_coder", ratioSearch, map[string]searchMethod{
		"twoloop": twoLoopSearch, "fast": quickSearch, "nmr": ratioSearch,
	})
	e.midSide = flag("aac_ms", -1)
	e.usesIntensity = flag("aac_is", 1) != 0
	e.usesNoise = flag("aac_pns", 1) != 0
	e.usesShaping = flag("aac_tns", 1) != 0
	needsProgram = flag("aac_pce", 0) != 0
	e.isAverage = o.NamedInt("aac_rc", 0, 0, 1, map[string]int{"cbr": 0, "abr": 1}) == 1
	e.speed = o.Int("aac_nmr_speed", 0, 0, 4)
	allowsWide = o.Bool("aac_allow_71wide", false)
	e.hidesVersion = o.Bool("bitexact", false)

	const unknownProfile, lowComplexity, lowComplexity2 = -99, 1, 128
	profile := avutil.Option(o, "profile", unknownProfile, func(s string) (int, error) {
		switch s {
		case "aac_low", "1":
			return lowComplexity, nil
		case "mpeg2_aac_low", "128":
			return lowComplexity2, nil
		case "unknown", "-99":
			return unknownProfile, nil
		}
		return 0, fmt.Errorf("the profile %q is not possible: %w", s, avutil.ErrUnsupported)
	})
	if profile == lowComplexity2 {
		e.usesNoise = false
	}

	e.bitRate = o.Int("b", 0, 0, math.MaxInt32)
	e.quality = o.Int("global_quality", 0, math.MinInt32, math.MaxInt32)
	if quality := o.Float("q", -1, -math.MaxFloat32, math.MaxFloat32); quality >= 0 {
		e.quality, e.hasQuality = int(scaleOfQuality*quality), true
	}
	return allowsWide, needsProgram, o.Int("bt", 4000000, 0, math.MaxInt32), o.Int("cutoff", 0, 0, math.MaxInt32)
}

// firstLambda returns the weight of the distortion that the encoder starts with.
func (e *encoder) firstLambda() float32 {
	if e.quality > 0 {
		return float32(e.quality)
	}
	return neutralLambda
}

// usualQuality returns the quality that the user selected, or the usual one.
func (e *encoder) usualQuality() float32 {
	if e.quality != 0 {
		return float32(e.quality)
	}
	return neutralLambda
}

// isQualityTarget reports whether the search has a target for the quality, and not for the size of each frame.
func (e *encoder) isQualityTarget() bool {
	return (e.hasQuality || e.isAverage) && e.search == ratioSearch
}

// setBandwidth selects the highest frequency.
//
// Parameters:
//   - cutoff: the highest frequency that the user wants, or zero.
func (e *encoder) setBandwidth(cutoff int) {
	if cutoff > 0 {
		e.bandwidth = cutoff
		return
	}
	rate := e.bitRate / e.channels
	if e.hasQuality {
		rate = int(float32(e.bitRate) / 2 * (e.lambda / neutralLambda) * 1.5)
		if e.search == ratioSearch {
			quality := float32(1)
			if e.quality > 0 {
				quality = float32(e.quality) / scaleOfQuality
			}
			rate = int(66000 * libm.Pow32(quality, 0.29))
		}
	}
	if e.search == ratioSearch && rate >= 24000 {
		rates := [...]int{24000, 32000, 48000, 64000, 96000, 192000}
		bandwidths := [...]int{14000, 14000, 15000, 16000, 19500, 22000}
		i := 0
		for i < len(rates)-2 && rate > rates[i+1] {
			i++
		}
		e.bandwidth = bandwidths[i] + (bandwidths[i+1]-bandwidths[i])*(rate-rates[i])/(rates[i+1]-rates[i])
		e.bandwidth = min(e.bandwidth, 22000)
	} else {
		if e.usesNoise || e.usesIntensity {
			rate = int(float32(rate) * 1.15)
		}
		e.bandwidth = e.sampleRate / 2
		if rate != 0 {
			e.bandwidth = min(max(rate/5, rate*15/32-5500), 3000+rate/4, 12000+rate/16, 22000, e.bandwidth)
		}
	}
	e.bandwidth = min(max(e.bandwidth, 8000), e.sampleRate/2)
}

// init calculates the windows and prepares the transforms.
func (w *encoderWindows) init() (err error) {
	for i, size := range [...]int{1024, 128} {
		w.sine[i], w.kaiser[i] = make([]float32, size), make([]float32, size)
		audiodsp.SineWindow(w.sine[i])
		audiodsp.KBDWindow(w.kaiser[i], [...]float64{4, 6}[i])
		if w.transforms[i], err = tx.New[float32](tx.MDCT, size, false, 32768, 0); err != nil {
			return err
		}
	}
	return nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder]. The first frame does not give a packet.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		e.times.Add(frame)
		if err := e.encodeFrame(frame, emit); err != nil {
			return err
		}
		e.frame++
		return nil
	}
	for i := 0; !e.times.Empty(); i++ {
		if err := e.encodeFrame(nil, emit); err != nil {
			return err
		}
		if i == 0 {
			e.frame++ // FFmpeg counts the call that shows the end of the stream, but not the calls that follow.
		}
	}
	return nil
}

// addSamples moves the samples of the last frames and adds a frame.
//
// Parameters:
//   - frame: the frame, or nil for silence.
func (e *encoder) addSamples(frame *avutil.Frame) {
	for i := range e.samples {
		s := e.samples[i][1024:]
		copy(s, s[1024:])
		end := 1024
		if frame != nil {
			end += copy(s[1024:], avutil.View[float32](frame.Data[e.plan.order[i]])[:frame.Samples])
		}
		clear(s[end:])
	}
}

// encodeFrame adds a frame and makes one packet from the samples before it.
//
// Parameters:
//   - frame: the frame, or nil for silence.
//   - emit: the receiver of the packet.
func (e *encoder) encodeFrame(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	e.addSamples(frame)
	if e.frame == 0 {
		return nil
	}
	first := 0
	for i := range e.elements {
		el := &e.elements[i]
		if err := e.transformElement(el, first, frame != nil); err != nil {
			return err
		}
		first += len(el.channels)
	}
	e.encodeWithRate()
	e.out.Bits(3, uint32(endElement))
	e.memory = e.out.Bytes()
	e.lastBits = 8 * len(e.memory)
	if e.ratio != nil {
		e.ratio.finishFrame(e.lastBits)
	}
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(len(e.memory))
	copy(packet.Data, e.memory)
	e.times.Remove(&packet, 1024)
	return emit(&packet)
}

// transformElement selects the windows of an element and calculates its coefficients.
//
// Parameters:
//   - el: the element.
//   - first: the number of its first channel.
//   - hasNext: true if there is a frame after the current one.
func (e *encoder) transformElement(el *codedElement, first int, hasNext bool) error {
	if el.kind == lowElement {
		el.channels[0].setWindows(onlyLong, false, 0)
	} else {
		e.model.chooseWindows(first, el.channels, func(channel int) []float32 {
			if !hasNext {
				return nil
			}
			return e.samples[channel][1024+448+64:]
		})
	}
	for i := range el.channels {
		c, samples := &el.channels[i], &e.samples[first+i]
		e.setBands(c, el.kind == lowElement)
		e.findClipping(c, samples[:2048])
		e.transform(c, samples[:2048])
		copy(samples[:1024], samples[1024:])
		for _, v := range c.coefficients {
			if !(absolute(v) < 1e16) {
				return fmt.Errorf("the samples contain numbers that are too large: %w", avutil.ErrInvalidData)
			}
		}
		c.original = c.coefficients
		if c.attenuation < 1 {
			for w := range c.windows {
				band := c.coefficients[w*shortStride:][:c.starts[c.coded]]
				audiodsp.Scale.Best(band, band, c.attenuation)
			}
		}
	}
	return nil
}

// setBands selects the bands for the windows of a channel.
//
// Parameters:
//   - c: the channel.
//   - isLow: true for a channel with low frequencies.
func (e *encoder) setBands(c *codedChannel, isLow bool) {
	layout := &layout1024
	if c.isShort() {
		layout = &layout128
	}
	c.starts, c.shaped = layout.starts[e.rateIndex], int(layout.shaped[e.rateIndex])
	c.bands = len(c.starts) - 1
	if isLow {
		// Such a channel has only the lowest 12 coefficients.
		c.bands = 3
		if e.rateIndex >= 8 {
			c.bands = 1
		}
	}
	c.coded = min(c.coded, c.bands)
}

// findClipping finds the windows with samples that are near the maximum.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples of the last two frames.
func (e *encoder) findClipping(c *codedChannel, samples []float32) {
	c.clips, c.attenuation = [8]bool{}, 1
	if e.search == ratioSearch {
		return
	}
	highest := float32(0)
	for w := range c.windows {
		peak := peakOf(samples[w*shortStride:][:2048/c.windows], 0)
		if peak > clippingLevel {
			c.clips[w] = true
			highest = maximum(highest, peak)
		}
	}
	if highest > clippingLevel {
		c.attenuation = clippingLevel / highest
	}
}

// transform calculates the coefficients of a channel.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples of the last two frames.
func (e *encoder) transform(c *codedChannel, samples []float32) {
	windows := func(isKaiser bool) *[2][]float32 {
		if isKaiser {
			return &e.windows.kaiser
		}
		return &e.windows.sine
	}
	current, previous := windows(c.kaiser), windows(c.previousKaiser)
	out := c.windowed[:]
	switch c.sequence {
	case eightShort:
		for w := range shortWindows {
			first := previous[1]
			if w == 0 {
				first = current[1]
			}
			from, to := samples[448+w*shortStride:], out[2*w*shortStride:]
			multiplyWindow(to[:128], from, first)
			reverseWindow(to[128:256], from[128:], current[1])
		}
		for w := range shortWindows {
			e.windows.transforms[1].Real(c.coefficients[w*shortStride:][:128], out[2*w*shortStride:][:256], 1)
		}
		return
	case longStart:
		multiplyWindow(out[:1024], samples, previous[0])
		copy(out[1024:1472], samples[1024:])
		reverseWindow(out[1472:1600], samples[1472:], current[1])
		clear(out[1600:])
	case longStop:
		clear(out[:448])
		multiplyWindow(out[448:576], samples[448:], previous[1])
		copy(out[576:1024], samples[576:])
		reverseWindow(out[1024:], samples[1024:], current[0])
	default:
		// FFmpeg uses the current window for the first part.
		multiplyWindow(out[:1024], samples, current[0])
		reverseWindow(out[1024:], samples[1024:], previous[0])
	}
	e.windows.transforms[0].Real(c.coefficients[:], out, 1)
}

// multiplyWindow multiplies samples by a window.
//
// Parameters:
//   - dst: the output. It has the length of the window.
//   - src: the samples.
//   - window: the window.
func multiplyWindow(dst, src, window []float32) {
	src, window = src[:len(dst)], window[:len(dst)]
	for i := range dst {
		dst[i] = src[i] * window[i]
	}
}

// reverseWindow multiplies samples by a window in the opposite order.
//
// Parameters:
//   - dst: the output. It has the length of the window.
//   - src: the samples.
//   - window: the window.
func reverseWindow(dst, src, window []float32) {
	src, window = src[:len(dst)], window[:len(dst)]
	for i := range dst {
		dst[i] = src[i] * window[len(window)-1-i]
	}
}
