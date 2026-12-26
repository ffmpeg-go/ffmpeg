// Search with the noise ratio in the AAC encoder
// Copyright (c) 2026 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aaccoder_nmr.h and libavcodec/aacenc.c in FFmpeg 9.1.

package aac

import (
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// maxPairs is the largest number of channel pairs of the encoder.
	maxPairs = maxEncoderChannels / 2

	// channelReserve is the number of bits that a channel can save for later frames, or borrow from them.
	channelReserve = 1536

	// isolatedGap is the number of long frames before a transient that is isolated.
	isolatedGap = 10

	// isolatedBurst is the factor for the number of bits of an isolated transient.
	isolatedBurst = 8
)

// ratioCoder is the state of the search with the ratio of the noise to the threshold.
//
// The search uses the same measure as the search with two loops, but it finds the best scale factors with the Viterbi algorithm.
// It minimizes the sum of
//
//	distortion/threshold + lambda*bits
//
// for all bands. A large lambda gives a small frame and more distortion. The coder selects a lambda for each group of channels.
// It has these modes:
//
//   - With a constant bit rate, lambda stays near a center that changes slowly. A reservoir balances the sizes of the frames.
//   - With a constant quality, the mean ratio of the noise to the threshold has a target.
//   - With an average bit rate, the target of the ratio changes slowly until the bit rate is correct.
type ratioCoder struct {
	e         *encoder
	frame     int // The number of the last frame.
	frameBits int // The number of bits that the bit rate permits for each frame.
	reserve   int // The largest number of bits in the reservoir.

	reservoir       int  // The number of bits that the encoder saved. It is negative if the encoder must use fewer bits.
	fullFrames      int  // The number of frames, one after the other, that did not fit into the reservoir.
	isFull          bool // True if the current frame does not fit into the reservoir.
	center          float32
	usesCenter      bool    // True if the coder uses the center in this frame.
	side            float32 // The average number of bits per frame that the search does not count.
	hasSide         bool
	average         averageControl
	lastLambda      float32 // The lambda of the last usual frame.
	shortLambda     float32 // The averages for frames with short and with long windows.
	longLambda      float32
	lowestLambda    float32 // It goes down immediately, but it goes up slowly.
	distortion      float32 // The average ratio of the distortion to the threshold.
	pressure        float32 // It is 0 if the bit rate is sufficient, and 1 if it is much too low.
	longFrames      int     // The number of frames since the last frame with short windows.
	wasShort        bool
	burst           float32 // The factor for the number of bits of a transient.
	channels        [maxEncoderChannels]ratioMemory
	wasShaped       [maxEncoderChannels]bool
	pairs           [maxPairs]stereoMemory
	parts           [2]ratioChannel     // The channels that the coder examines now.
	costs, previous [candidates]float32 // The costs of the paths to the candidates of the last two bands.
	node            [candidates]float32
	edges           [edgeCount]float32
	origins         [maxBands][candidates]uint8
}

// ratioMemory contains the values of a channel that go from one frame to the next one.
type ratioMemory struct {
	windows       int             // The number of windows of the values in wasEmpty.
	wasEmpty      bandTable[bool] // True for each band that was empty.
	thresholds    [64]float32     // The thresholds of the last long window.
	hasThresholds bool
	wasNoise      bandTable[bool]
	noiseFrames   bandTable[uint8] // The number of frames, one after the other, for which noise was the better choice.
	otherFrames   bandTable[uint8] // The number of frames, one after the other, for which it was not.
	lambda        float32          // The lambda of the last frame, or 0.
	lastLambda    float32          // The value of [ratioCoder.lastLambda] for a channel that has its own search.
	inflation     float32          // The error of the measured ratio for short windows.
	counted       int              // The number of bits that the search counted.
}

// newRatioCoder makes the state for an encoder.
//
// Parameters:
//   - e: the encoder.
func newRatioCoder(e *encoder) *ratioCoder {
	r := &ratioCoder{e: e, frameBits: int(e.exactFrameBits())}
	for i := range r.parts {
		r.parts[i].bands = make([]ratioBand, 0, maxBands)
	}
	r.reserve = min(max(maxChannelBits*e.channels-r.frameBits, 256), channelReserve*e.channels)
	if r.usesReservoir() {
		r.reservoir = r.reserve // The memory of the decoder is full at the start.
	}
	return r
}

// exactFrameBits returns the number of bits that the bit rate permits for each frame.
func (e *encoder) exactFrameBits() float64 { return float64(e.bitRate) * 1024 / float64(e.sampleRate) }

// usesReservoir reports whether the coder must keep a constant bit rate.
func (r *ratioCoder) usesReservoir() bool { return !r.e.hasQuality && !r.e.isStrict && !r.e.isAverage }

// usesAverage reports whether the coder must keep an average bit rate.
func (r *ratioCoder) usesAverage() bool { return !r.e.hasQuality && r.e.isAverage }

// share returns the part of a number of bits that some of the channels get.
//
// Parameters:
//   - bits: the number of bits of a frame.
//   - channels: the number of channels.
func (r *ratioCoder) share(bits, channels int) int { return bits * channels / r.e.channels }

// finishFrame compares the size of a frame with the number of bits that the search counted.
//
// Parameters:
//   - bits: the size of the frame.
func (r *ratioCoder) finishFrame(bits int) {
	counted := 0
	for i := range r.channels {
		counted += r.channels[i].counted
	}
	if counted <= 0 {
		return
	}
	side := float32(bits) - float32(counted)
	if r.hasSide {
		r.side += float32(0.125 * (side - r.side))
	} else {
		r.side, r.hasSide = side, true
	}
}

// startFrame changes the state for a new frame. It does nothing if the encoder repeats the frame.
//
// Parameters:
//   - isShort: true if the first channel has short windows.
func (r *ratioCoder) startFrame(isShort bool) {
	if r.frame == r.e.frame {
		return
	}
	if r.usesAverage() {
		r.average.update(r, isShort)
	}
	if r.usesReservoir() {
		if r.frame > 0 && r.center > 0 {
			r.reservoir = min(max(r.reservoir+r.frameBits-r.e.lastBits, -r.reserve), r.reserve)
		}
		if r.isFull {
			r.fullFrames++
		} else {
			r.fullFrames = 0
		}
		r.isFull = false
		r.usesCenter = r.center > 0
	}
	switch {
	case !isShort:
		// The frame after a transient gets some of the additional bits. Then, the encoder saves them again in many frames.
		if r.wasShort {
			r.burst = root(r.burst)
		} else {
			r.burst = 1
		}
		r.longFrames++
	case !r.wasShort && r.longFrames >= isolatedGap:
		r.burst = isolatedBurst
	case !r.wasShort:
		// If there are many transients, their factor depends on the difference between short and long windows.
		difference := float32(0)
		if r.longLambda > 0 && r.shortLambda > 0 {
			difference = clip(r.shortLambda/r.longLambda-1, 0, 1)
		}
		r.burst = 1 + float32(difference*float32(r.longFrames)/isolatedGap)
	}
	if isShort {
		r.longFrames = 0
	}
	r.wasShort = isShort
	r.frame = r.e.frame
}

const (
	// finestAverage and coarsestAverage are the limits for the target of the average bit rate. A larger target gives a much lower
	// quality, but only a few bits.
	finestAverage   = -3
	coarsestAverage = 2.5

	// usualRatio is the target for the quality 1. This gives approximately 128 kbit/s for stereo.
	usualRatio = -0.75

	// averageStep is the size of a change of the target.
	averageStep = 0.15
)

// averageControl changes the target of the ratio until the average bit rate is correct. The changes are rare and small, because
// a person can hear the changes of the quality.
type averageControl struct {
	target     float32 // The binary logarithm of the ratio of the noise to the threshold.
	pending    float32 // The part of a change that is not in the target yet.
	size       float32 // The average size of a frame.
	err        float32 // The sum of the errors.
	allocation float32 // The average number of bits that the psychoacoustic model wants.
	frames     int     // The number of frames since the last change.
	longFrames int     // The number of long windows during a measurement.
	hasMeasure bool    // True after a measurement.
	measures   int     // The number of measurements.
}

// update changes the target for a new frame.
//
// Parameters:
//   - r: the coder.
//   - isShort: true if the frame has short windows.
func (a *averageControl) update(r *ratioCoder, isShort bool) {
	const (
		tolerance      = 0.02 // The error that needs a new measurement.
		maxMeasures    = 6
		settleFrames   = 100   // The number of frames between two measurements.
		holdFrames     = 120   // The number of frames between two changes.
		largestPending = 0.012 // The largest change in one frame.
	)
	step := float32(averageStep)
	rate := float32(r.frameBits)
	if r.frame == 0 {
		ratio := float32(r.e.bitRate) / float32(81500*float32(r.e.channels))
		a.target = clip(usualRatio-float32(2.5*libm.Log232(ratio)), finestAverage, coarsestAverage)
		a.size = rate
		return
	}
	if r.e.lastBits <= 0 {
		return
	}
	weight := float32(0.0023)
	if !a.hasMeasure {
		weight = 0.02
	}
	a.size += float32(weight * (float32(r.e.lastBits) - a.size))
	a.frames++
	errorNow := libm.Log232(a.size / rate)
	switch {
	case !a.hasMeasure:
		if !isShort {
			a.longFrames++
		}
		// A start with many transients is not typical. Then, the measurement continues.
		if a.frames >= 86 && a.longFrames >= a.frames/2 || a.frames >= 400 {
			a.pending = float32(1.2*errorNow) / 0.24
			a.hasMeasure = true
			a.measures++
			a.frames = 0
		}
	case a.measures < maxMeasures && a.pending == 0 && a.frames >= settleFrames && absolute(errorNow) > tolerance:
		*a = averageControl{target: a.target, size: rate, allocation: a.allocation, measures: a.measures}
	default:
		a.err = clip(a.err+float32(0.003*errorNow), -4*step, 4*step)
		if absolute(a.err) >= step && a.frames >= holdFrames && (r.longFrames >= 12 || a.frames >= 3*holdFrames) {
			largest := step
			if absolute(a.err) > 3*step {
				largest = 2 * step
			}
			change := clip(a.err, -largest, largest)
			a.pending += change
			a.err -= change
			a.frames = 0
		}
	}
	if a.pending == 0 {
		return
	}
	change := clip(a.pending, -largestPending, largestPending)
	a.target = clip(a.target+change, finestAverage, coarsestAverage)
	a.pending -= change
	if absolute(a.pending) < 1e-4 {
		a.pending = 0
	}
}

// searchWithRatio selects the parameters of an element.
//
// Parameters:
//   - el: the element.
//   - first: the number of its first channel.
func (e *encoder) searchWithRatio(el *codedElement, first int) {
	r, isPair := e.ratio, len(el.channels) == 2
	for i := range el.channels {
		c := &el.channels[i]
		if !e.usesShaping {
			break
		}
		if !isPair && e.usesNoise {
			e.markNoise(c, first) // The filters do not change the bands with noise.
		}
		e.findFilters(c, first+i)
		e.applyFilters(c)
	}
	if el.isCommon {
		if e.usesNoise {
			// Noise is possible only if it is possible in the two channels. If not, the stereo image changes.
			left, right := &el.channels[0], &el.channels[1]
			e.markNoise(left, first)
			e.markNoise(right, first+1)
			for i := range left.allowsNoise {
				allowsNoise := left.allowsNoise[i] && right.allowsNoise[i]
				left.allowsNoise[i], right.allowsNoise[i] = allowsNoise, allowsNoise
			}
		}
		if e.midSide != 0 || e.usesIntensity {
			r.selectStereo(el, first)
		}
	}
	r.startFrame(el.channels[0].isShort())
	isPooled := isPair && r.usesCenter
	var pool []*ratioChannel
	for i := range el.channels {
		part := &r.parts[0]
		if isPooled {
			part = &r.parts[i]
		}
		r.channels[first+i].counted = 0
		if r.prepareChannel(part, &el.channels[i], first+i, isPair) {
			pool = append(pool, part)
		} else {
			el.channels[i].removeBands()
		}
		if !isPooled && len(pool) > 0 {
			r.searchGroup(pool, 1)
			pool = pool[:0]
		}
	}
	if len(pool) > 0 {
		r.searchGroup(pool, 2)
	}
}

// removeBands makes all bands empty, but it keeps the bands with intensity stereo.
func (c *codedChannel) removeBands() {
	for i, kind := range c.kinds {
		if kind != bandIntensity && kind != bandIntensity2 {
			c.isEmpty[i], c.kinds[i] = true, bandZero
		}
	}
}
