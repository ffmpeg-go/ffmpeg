// Filter bank of the AAC decoder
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

// Ported to Go from libavcodec/aac/aacdec_dsp_template.c in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// filterBank converts coefficients to samples for one length of the frames.
type filterBank[T number] struct {
	length  int // The number of samples in a frame. A short transform has one eighth of it.
	spacing int // The distance between the coefficients of two short transforms.

	long, short *tx.Transform[T]

	// These are the first halves of the windows. The index is 0 for a sine window, and 1 for a Kaiser-Bessel derived window.
	longWindows, shortWindows [2][]T
}

// newTransform makes the transform from coefficients to samples.
//
// Parameters:
//   - length: the number of coefficients.
func newTransform[T number](length int) (*tx.Transform[T], error) {
	scale := float32(1 / float64(length))
	if isFixed[T]() {
		scale *= 128
	} else {
		scale = float32(1 / float64(length) / 32768)
	}
	return tx.New[T](tx.MDCT, length, true, float64(scale), 0)
}

// newFilterBank makes a filter bank.
//
// Parameters:
//   - length: the number of samples in a frame: 1024, 960 or 768.
func newFilterBank[T number](length int) (*filterBank[T], error) {
	b := &filterBank[T]{length: length, spacing: shortStride}
	if length == 768 {
		b.spacing = length / 8
	}
	var err error
	if b.long, err = newTransform[T](length); err != nil {
		return nil, err
	}
	if b.short, err = newTransform[T](length / 8); err != nil {
		return nil, err
	}
	for i := range b.longWindows {
		b.longWindows[i], b.shortWindows[i] = make([]T, length), make([]T, length/8)
	}
	audiodsp.SineWindow(b.longWindows[0])
	audiodsp.SineWindow(b.shortWindows[0])
	audiodsp.KBDWindow(b.longWindows[1], 4)
	audiodsp.KBDWindow(b.shortWindows[1], 6)
	return b, nil
}

// synthesize calculates the samples of a channel.
//
// Parameters:
//   - c: the channel.
//   - samples: memory for the output of the transform.
func (b *filterBank[T]) synthesize(c *channel[T], samples *[1024]T) {
	half, size := b.length/2, b.length/8 // The half of a frame, and the length of a short transform.
	flat := (b.length - size) / 2        // The number of samples before the overlap of a short transform.
	if c.sequence == eightShort {
		for i := range 8 {
			b.short.Real(samples[i*size:][:size], c.spectrum[i*b.spacing:][:size], 1)
		}
	} else {
		b.long.Real(samples[:b.length], c.spectrum[:b.length], 1)
	}

	// All transitions between long and short transforms have the overlap of two short transforms.
	out, saved, last := c.output[:b.length], c.saved[:half], b.shortWindows[c.previousWindow]
	wasLong := c.previous == onlyLong || c.previous == longStop
	var middle [shortStride]T // The overlap of the transforms 3 and 4. It is in two frames.
	switch {
	case wasLong && (c.sequence == onlyLong || c.sequence == longStart):
		overlap(out, saved, samples[:half], b.longWindows[c.previousWindow])
	case c.sequence == eightShort:
		copy(out, saved[:flat])
		b.join(out[flat:], saved[flat:], samples[:], last)
		window := b.shortWindows[c.window]
		for i := range 3 {
			b.join(out[flat+(i+1)*size:], samples[i*size+size/2:], samples[(i+1)*size:], window)
		}
		b.join(middle[:], samples[3*size+size/2:], samples[4*size:], window)
		copy(out[flat+4*size:], middle[:size/2])
	default:
		copy(out, saved[:flat])
		b.join(out[flat:], saved[flat:], samples[:], last)
		copy(out[flat+size:], samples[size/2:half])
	}

	switch c.sequence {
	case eightShort:
		window := b.shortWindows[c.window]
		copy(saved, middle[size/2:size])
		for i := range 3 {
			b.join(saved[size/2+i*size:], samples[(i+4)*size+size/2:], samples[(i+5)*size:], window)
		}
		copy(saved[flat:], samples[7*size+size/2:][:size/2])
	case longStart:
		copy(saved, samples[half:][:flat])
		copy(saved[flat:], samples[7*size+size/2:][:size/2])
	default:
		copy(saved, samples[half:b.length])
	}
}

// join makes the overlap of two short transforms.
//
// Parameters:
//   - dst, last, next, window: refer to [audiodsp.Overlap]. The slices can be longer.
func (b *filterBank[T]) join(dst, last, next, window []T) {
	size := b.length / 8
	overlap(dst[:size], last[:size/2], next[:size/2], window)
}

// lowDelayBank converts coefficients to samples for AAC-LD. It has only long transforms.
type lowDelayBank[T number] struct {
	transform   *tx.Transform[T]
	long, short [512]T // The windows. The short one has 128 numbers.
}

// newLowDelayBank makes a filter bank.
func newLowDelayBank[T number]() (*lowDelayBank[T], error) {
	b := &lowDelayBank[T]{}
	audiodsp.SineWindow(b.long[:])
	audiodsp.SineWindow(b.short[:128])
	var err error
	b.transform, err = newTransform[T](len(b.long))
	return b, err
}

// synthesize implements [synthesizer].
func (b *lowDelayBank[T]) synthesize(c *channel[T], samples *[1024]T) {
	b.transform.Real(samples[:512], c.spectrum[:512], 1)
	out, saved := c.output[:512], c.saved[:256]
	if c.previousWindow == 1 {
		// This format has a window with a small overlap in the place of a Kaiser-Bessel derived window.
		copy(out, saved[:192])
		overlap(out[192:320], saved[192:], samples[:64], b.short[:128])
		copy(out[320:], samples[64:256])
	} else {
		overlap(out, saved, samples[:256], b.long[:])
	}
	copy(saved, samples[256:512])
}

// enhancedBank converts coefficients to samples for AAC-ELD, which has a window with the length of four frames.
type enhancedBank[T number] struct {
	transform *tx.Transform[T]
	window    []T // It starts in the middle of the first quarter of the window in the standard.
}

// newEnhancedBank makes a filter bank.
//
// Parameters:
//   - length: the number of samples in a frame: 512 or 480.
func newEnhancedBank[T number](length int) (*enhancedBank[T], error) {
	window := delayWindow512[:]
	if length == 480 {
		window = delayWindow480[:]
	}
	b := &enhancedBank[T]{window: make([]T, len(window))}
	for i, v := range window {
		if isFixed[T]() {
			b.window[i] = T(int32(math.RoundToEven(float64(v) * (1 << 30))))
		} else {
			b.window[i] = T(v)
		}
	}
	var err error
	b.transform, err = newTransform[T](length)
	return b, err
}

// synthesize implements [synthesizer]. The method is from "Efficient algorithms for MPEG-4 AAC-ELD, AAC-LD and AAC-LC
// filterbanks" by R.K. Chivukula, Y.A. Reznik and V. Devarajan.
func (b *enhancedBank[T]) synthesize(c *channel[T], samples *[1024]T) {
	n := len(b.window) * 4 / 15 // The window has 3.75 frames.
	half, quarter := n/2, n/4
	in := c.spectrum[:n]
	for i := 0; i < half; i += 2 {
		in[i], in[n-1-i] = -in[n-1-i], in[i]
		in[i+1], in[n-2-i] = in[n-2-i], -in[i+1]
	}
	b.transform.Real(samples[:n], in, 1)
	factor := T(1)
	if isFixed[T]() {
		factor = 2 // The numbers in the window have one bit less than usual.
	}
	for i := 0; i < n; i += 2 {
		samples[i], samples[i+1] = -factor*samples[i], factor*samples[i+1]
	}

	// This part has the middle of the transform. The left half is symmetrical, and the right half has the opposite sign.
	// term multiplies a sample by the window.
	w, saved, out := b.window, &c.saved, &c.output
	term := func(v T, at int) T { return product(v, w[at-quarter], 31) }
	for i := quarter; i < half; i++ {
		out[i-quarter] = term(samples[half-1-i], i) + term(saved[i+half], i+n) +
			term(-saved[n+half-1-i], i+2*n) + term(-saved[2*n+half+i], i+3*n)
	}
	for i := range half {
		out[quarter+i] = term(samples[i], i+half) + term(-saved[n-1-i], i+half+n) +
			term(-saved[n+i], i+half+2*n) + term(saved[3*n-1-i], i+half+3*n)
	}
	for i := range quarter {
		out[half+quarter+i] = term(samples[i+half], i+n) + term(-saved[half-1-i], i+2*n) + term(-saved[n+half+i], i+3*n)
	}
	copy(saved[n:], saved[:2*n])
	copy(saved[:], samples[:n])
}

// synthesizer converts the coefficients of a channel to samples.
type synthesizer[T number] interface {
	// synthesize writes the samples of one frame to the output of the channel.
	//
	// Parameters:
	//   - c: the channel.
	//   - samples: gets the output of the transform before the windows.
	synthesize(c *channel[T], samples *[1024]T)
}

// longTermPredictor predicts the coefficients of a channel from its last output samples.
type longTermPredictor[T number] struct {
	transform *tx.Transform[T]
	bank      *filterBank[T] // It has the windows.
	predicted [1024]T
}

// historySize is the number of samples of a channel for the long-term prediction.
const historySize = 3072

// newLongTermPredictor makes a predictor.
//
// Parameters:
//   - bank: the filter bank for frames with 1024 samples.
func newLongTermPredictor[T number](bank *filterBank[T]) (*longTermPredictor[T], error) {
	scale := -32786.0*2 + 36
	if isFixed[T]() {
		scale = -1
	}
	transform, err := tx.New[T](tx.MDCT, 1024, false, scale, 0)
	return &longTermPredictor[T]{transform: transform, bank: bank}, err
}

// predict adds the prediction to the coefficients of a channel.
//
// Parameters:
//   - c: the channel. The function also uses the memory for its output.
func (p *longTermPredictor[T]) predict(c *channel[T]) {
	if c.sequence == eightShort {
		return
	}
	if c.history == nil {
		c.history = make([]T, historySize)
	}
	l := &c.longTerm
	factor := fromFloat[T](longTermFactors[l.factor], 30)
	samples := c.output[:min(2048, l.lag+1024)]
	for i, v := range c.history[2048-l.lag:][:len(samples)] {
		samples[i] = product(v, factor, 30)
	}
	clear(c.output[len(samples):])

	first, second := c.output[:1024], c.output[1024:]
	if c.sequence != longStop {
		multiply(first, p.bank.longWindows[c.previousWindow])
	} else {
		clear(first[:448])
		multiply(first[448:576], p.bank.shortWindows[c.previousWindow])
	}
	if c.sequence != longStart {
		multiplyReversed(second, second, p.bank.longWindows[c.window])
	} else {
		multiplyReversed(second[448:576], second[448:576], p.bank.shortWindows[c.window])
		clear(second[576:])
	}
	p.transform.Real(p.predicted[:], c.output[:], 1)

	if c.shaping.isPresent {
		c.shaping.apply(&p.predicted, &c.layout, false)
	}
	for band := range min(c.bands, maxLongTermBands) {
		if l.isUsed[band] {
			for i := c.starts[band]; i < c.starts[band+1]; i++ {
				c.spectrum[i] += p.predicted[i]
			}
		}
	}
}

// update keeps the samples of a frame for the next prediction.
//
// Parameters:
//   - c: the channel. The function also uses the memory for its coefficients.
//   - samples: the output of the transform.
func (p *longTermPredictor[T]) update(c *channel[T], samples *[1024]T) {
	if c.history == nil {
		c.history = make([]T, historySize)
	}
	// The end of the history is the present frame after its window, without the overlap with the next frame.
	end := c.spectrum[:]
	short := p.bank.shortWindows[c.window]
	window, size := short, 64
	switch c.sequence {
	case eightShort:
		copy(end, c.saved[:448])
	case longStart:
		copy(end, samples[512:960])
	default:
		window, size = p.bank.longWindows[c.window], 512
	}
	middle := 512 - size
	clear(end[512+size:])
	multiplyReversed(end[middle:512], samples[1024-size:], window[size:])
	for i := range size {
		end[512+i] = product(samples[1023-i], window[size-1-i], 31)
	}
	copy(c.history, c.history[1024:2048])
	copy(c.history[1024:], c.output[:1024])
	copy(c.history[2048:], end)
}

// banks contains the filter banks of a decoder. The decoder makes each one when a stream needs it.
type banks[T number] struct {
	usual    [3]*filterBank[T] // The filter banks for frames with 1024, 960 and 768 samples.
	lowDelay *lowDelayBank[T]
	enhanced [2]*enhancedBank[T] // The filter banks for frames with 512 and 480 samples.
	longTerm *longTermPredictor[T]
}

// find returns the filter bank for a configuration.
//
// Parameters:
//   - c: the configuration.
func (b *banks[T]) find(c *mpeg4audio.Config) (bank synthesizer[T], err error) {
	index := 0
	if c.ShortFrames {
		index = 1
	}
	switch c.Object {
	case mpeg4audio.ERAACLD:
		if b.lowDelay == nil {
			b.lowDelay, err = newLowDelayBank[T]()
		}
		return b.lowDelay, err
	case mpeg4audio.ERAACELD:
		if b.enhanced[index] == nil {
			b.enhanced[index], err = newEnhancedBank[T]([2]int{512, 480}[index])
		}
		return b.enhanced[index], err
	case mpeg4audio.USAC:
		index *= 2
	}
	if b.usual[index] == nil {
		if b.usual[index], err = newFilterBank[T]([3]int{1024, 960, 768}[index]); err != nil {
			return nil, err
		}
	}
	if c.Object == mpeg4audio.AACLTP && b.longTerm == nil {
		if b.usual[0] == nil {
			if b.usual[0], err = newFilterBank[T](1024); err != nil {
				return nil, err
			}
		}
		b.longTerm, err = newLongTermPredictor(b.usual[0])
	}
	return b.usual[index], err
}
