// The rate control of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/ratecontrol.c in x264 core 165, commit b35605ac.

package x264

import (
	"bufio"
	"fmt"
	"math"
	"math/bits"
	"os"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// In this code, a scale is the linear form of a quantizer. An increase of the quantizer by six doubles the scale.

// inverseScaleBase is the inverse of the scale for the quantizer 12.
var inverseScaleBase = 1 / float32(0.85)

// toScale converts a quantizer to a scale.
//
// Parameters:
//   - quantizer: the quantizer.
//   - offset: the difference from the quantizers of the standard.
func toScale(quantizer float32, offset int) float32 {
	return libm.Exp232((quantizer-float32(12+offset))*(1.0/6)) * 0.85
}

// toQuantizer converts a scale to a quantizer.
//
// Parameters:
//   - scale: the scale.
//   - offset: the difference from the quantizers of the standard.
func toQuantizer(scale float32, offset int) float32 {
	return float32(libm.Log232(scale*inverseScaleBase)*6) + float32(12+offset)
}

// predictor estimates the size of data from its cost. It learns from the real sizes.
type predictor struct {
	least  float32 // The smallest factor.
	factor float32
	count  float32
	offset float32
}

// newPredictor returns a predictor.
//
// Parameters:
//   - factor: the first factor.
//   - part: the part of the factor that is the smallest factor.
func newPredictor(factor, part float32) predictor {
	return predictor{least: factor * part, factor: factor, count: 1}
}

// size returns the estimated number of bits.
//
// Parameters:
//   - scale: the scale of the quantizer.
//   - cost: the cost.
func (p *predictor) size(scale, cost float32) float32 {
	return (float32(p.factor*cost) + p.offset) / float32(scale*p.count)
}

// update gives the real size to the predictor.
//
// Parameters:
//   - scale, cost: refer to [predictor.size].
//   - bits: the number of bits.
func (p *predictor) update(scale, cost, bits float32) {
	const decay, part = 0.5, 1.5
	if cost < 10 {
		return
	}
	oldFactor, oldOffset := p.factor/p.count, p.offset/p.count
	size := float32(bits * scale)
	factor := max((size-oldOffset)/cost, p.least)
	clipped := clip(factor, float32(oldFactor*(1/float32(part))), float32(oldFactor*part))
	offset := size - float32(clipped*cost)
	if offset >= 0 {
		factor = clipped
	} else {
		offset = 0
	}
	p.count = float32(p.count*decay) + 1
	p.factor = float32(p.factor*decay) + factor
	p.offset = float32(p.offset*decay) + offset
}

// atomicFloat is a number that other threads can read.
type atomicFloat uint32

// load returns the number.
func (a *atomicFloat) load() float32 { return math.Float32frombits(atomic.LoadUint32((*uint32)(a))) }

// store changes the number.
//
// Parameters:
//   - v: the number.
func (a *atomicFloat) store(v float32) { atomic.StoreUint32((*uint32)(a), math.Float32bits(v)) }

// rateShared has the data of the rate control that all threads share.
type rateShared struct {
	onePass, secondPass   bool // Find the quantizers during the encoding, or with the results of a first pass.
	buffer                bool // There is a model of the buffer.
	constantBuffer        bool // The bit rate that fills the buffer is the bit rate of the stream.
	rate                  float64
	tolerance             float64
	compress              float64
	constants             [3]int // The quantizers for the method with a constant quantizer.
	offsetI, offsetB      float64
	least, most           [3]float64 // The limits of the scales.
	step                  float64    // The largest factor between the scales of two pictures.
	bufferFill, leastFill int64      // The content of the buffer after the complete pictures, in units of the time scale.
	predictors            [][3]predictor
	predictorB            predictor // It estimates the size of B pictures from the cost of P pictures.
	delayDivisor          uint64
	zones                 []Zone
	passes                passFiles
	entries               []rateEntry
	ordered               []*rateEntry // The entries in the order of the stream.
	tree                  treeFile
}

// rateStart has the values that change when a picture starts. The thread of the next picture gets them.
type rateStart struct {
	sumP, normP      float64 // The mean quantizer of the P pictures.
	lastCost         int
	lastRatio        float64
	lastScales       [3]float64 // The last scale for each type.
	lastKind         sliceType  // The type of the last picture that is not a B picture, or -1.
	complexity       float64
	complexityCount  float64
	bFrames          int
	zone             *Zone
	treePosition     int
	bitrate          float64
	size             float64 // The size of the buffer in bits.
	fillRate         float64 // The number of bits that fill the buffer in a picture.
	maxRate          float64 // The number of bits that fill the buffer in a second.
	singlePicture    bool    // The buffer has only the space for one picture.
	decay            float64
	qualityFactor    float64
	qualityIncrement float32 // The largest increase of the quantizer because of the buffer.
}

// rateEnd has the values that change when a picture ends. The thread of the next picture to end gets them.
type rateEnd struct {
	complexitySum       float64
	expectedBits        float64
	fillerBits          int64
	wantedBits          float64
	bitsB               int
	initialDelay        int
	initialOffset       int
	firstRemoval        float64
	previousArrivalTime float64
}

// rateControl selects the quantizers for one thread.
type rateControl[P sample] struct {
	*rateShared
	rateStart
	rateEnd

	entry         *rateEntry
	quantizer     float32 // The quantizer of the current row.
	sum           float32 // The sum of the quantizers of the macroblocks before the adaptive changes.
	previousSum   float32
	sumAQ         int // The sum of the quantizers of the macroblocks.
	previousSumAQ int
	unlimited     float32 // The quantizer without the limits of the buffer.
	lastScale     float64
	lastNormP     float64

	fill         float64     // The content of the buffer if all pictures get the planned sizes.
	estimated    atomicFloat // The estimated size of the picture or the slice.
	done         atomicFloat // The number of bits that are complete.
	mostSize     float64     // The largest permitted size of the picture.
	planned      float64
	plannedSlice float64
	row          *[2]predictor
	rows         [3][2]predictor
}

// fail reports an error to the program and returns it.
//
// Parameters:
//   - format, args: refer to [coder.logf].
func (h *coder[P]) fail(format string, args ...any) error {
	h.logf(LogError, format+"\n", args...)
	return parameterError(fmt.Sprintf(format, args...))
}

// kilobit returns the number of bits in a kilobit.
func (p *Parameters) kilobit() int { return pick(p.AVCIntraClass != 0, 1024, 1000) }

// pictureComplexity returns the typical complexity of a picture, and the change of the quantizer for the macroblock tree.
func (h *coder[P]) pictureComplexity() (complexity, change float64) {
	complexity = float64(h.mb.count * pick(h.param.BFrames != 0, 120, 80))
	if h.param.Rate.MacroblockTree {
		change = (1 - float64(h.param.Rate.Compress)) * 13.5
	}
	return complexity, change
}

// configure calculates the values that can change during the encoding.
//
// Parameters:
//   - first: this is the start of the encoder.
func (r *rateControl[P]) configure(h *coder[P], first bool) {
	p, hrd := &h.param.Rate, &h.sps.hrd
	if !first && r.secondPass {
		return
	}
	if p.Method == RateConstantQuality {
		// This makes the quality similar to a constant quantizer.
		complexity, change := h.pictureComplexity()
		offset := quantizerOffset[P]()
		r.qualityFactor = libm.Pow(complexity, 1-r.compress) /
			float64(toScale(float32(float64(p.Quality)+change+float64(offset)), offset))
	}
	if p.BufferRate <= 0 || p.BufferSize <= 0 {
		return
	}
	if r.constantBuffer {
		p.BufferRate = p.Bitrate
	}
	if least := int(float64(p.BufferRate) / r.rate); p.BufferSize < least {
		p.BufferSize = least
		h.logf(LogWarning, "VBV buffer size cannot be smaller than one frame, using %d kbit\n", p.BufferSize)
	}
	size, most := p.BufferSize*h.param.kilobit(), p.BufferRate*h.param.kilobit()
	if h.param.HRD != HRDNone {
		if !first {
			h.logf(LogWarning, "VBV parameters cannot be changed when NAL HRD is in use\n")
			return
		}
		hrd.set(h.param, h.sps, size, most)
		size, most = hrd.size, hrd.rate
	}
	hrd.size, hrd.rate = size, most
	if r.constantBuffer {
		r.bitrate = float64(p.Bitrate) * float64(h.param.kilobit())
	}
	r.fillRate, r.maxRate, r.size = float64(most)/r.rate, float64(most), float64(size)
	r.singlePicture = r.fillRate*1.1 > r.size
	if r.onePass && p.Method == RateAverage {
		r.decay = 1 - float64(r.fillRate/r.size*0.5*max(0, 1.5-r.fillRate*r.rate/r.bitrate))
	}
	if p.Method == RateConstantQuality && p.QualityMax != 0 {
		r.qualityIncrement = p.QualityMax - p.Quality
		if r.qualityIncrement <= 0 {
			h.logf(LogWarning, "CRF max must be greater than CRF\n")
			r.qualityIncrement = 0
		}
	}
	if first {
		if p.BufferStart > 1 {
			p.BufferStart = clip(p.BufferStart/float32(p.BufferSize), 0, 1)
		}
		p.BufferStart = float32(clip(max(float64(p.BufferStart), r.fillRate/r.size), 0, 1))
		r.bufferFill = int64(r.size * float64(p.BufferStart) * float64(h.sps.scale))
		r.leastFill = r.bufferFill
		r.buffer = true
		r.constantBuffer = !r.secondPass && p.Method == RateAverage && p.BufferRate <= p.Bitrate
	}
}

// set calculates the fields of the reference decoder.
//
// Parameters:
//   - p: the settings.
//   - s: the sequence parameter set.
//   - size, rate: the size of the buffer, and the rate that fills it.
func (d *referenceDecoder) set(p *Parameters, s *sequence, size, rate int) {
	const rateShift, sizeShift, longest = 6, 4, 0.5
	split := func(v, shift int) (value, scale, complete int) {
		scale = clip(bits.TrailingZeros32(uint32(v))-shift, 0, 15)
		value = v >> (scale + shift)
		return value, scale, value << (scale + shift)
	}
	length := func(v int) int { return 32 - bits.LeadingZeros32(uint32(v)) }
	d.constant, d.timeOffsetLength = p.HRD == HRDConstant, 0
	d.rateValue, d.rateScale, d.rate = split(rate, rateShift)
	d.sizeValue, d.sizeScale, d.size = split(size, sizeShift)
	ticks := float64(s.scale) / float64(s.units)
	removal := int(min(float64(p.KeyframeMax)*longest*ticks, math.MaxInt32))
	output := int(float64(s.bufferFrames) * longest * ticks)
	delay := int(90000*float64(d.size)/float64(d.rate) + 0.5)
	d.initialDelayLength = 2 + clip(length(delay), 4, 22)
	d.removalDelayLength = clip(length(removal), 4, 31)
	d.outputDelayLength = clip(length(output), 4, 31)
}

// firstQuantizer returns the quantizer that the rate control uses before it has data.
func (h *coder[P]) firstQuantizer() float32 {
	quantizer := float32(24)
	if h.param.Rate.Method == RateConstantQuality {
		quantizer = h.param.Rate.Quality
	}
	return quantizer + float32(quantizerOffset[P]())
}

// openRateControl prepares the rate control of all threads.
func (h *coder[P]) openRateControl() error {
	p, offset := &h.param.Rate, quantizerOffset[P]()
	r := &rateControl[P]{rateShared: &rateShared{}}
	h.rate = r
	r.onePass = p.Method != RateConstantQuantizer && !p.ReadStatistics
	r.secondPass = p.Method == RateAverage && p.ReadStatistics
	r.rate = 25
	if h.param.RateNum > 0 && h.param.RateDen > 0 {
		r.rate = float64(float32(h.param.RateNum) / float32(h.param.RateDen))
	}
	r.compress = float64(p.Compress)
	if p.MacroblockTree {
		p.PBFactor = 1
		r.compress = 1
	}
	r.bitrate = float64(p.Bitrate) * float64(h.param.kilobit())
	r.tolerance = float64(p.Tolerance)
	r.lastKind, r.decay = -1, 1
	if p.Method != RateAverage && p.ReadStatistics {
		return h.fail("CRF/CQP is incompatible with 2pass.")
	}
	r.configure(h, true)
	if h.param.HRD != HRDNone {
		part, _ := reduce(90000, uint64(h.sps.hrd.rate)*uint64(h.sps.scale))
		r.delayDivisor = 90000 / part
		if libm.Log2(float64(part))+libm.Log2(float64(h.sps.scale))+libm.Log2(float64(h.sps.hrd.size)) >= 63 {
			return h.fail("HRD with very large timescale and bufsize not supported")
		}
	}
	if r.tolerance < 0.01 {
		h.logf(LogWarning, "bitrate tolerance too small, using .01\n")
		r.tolerance = 0.01
	}
	h.mb.variableQuantizer = r.buffer || p.AQ != AQNone
	if r.onePass {
		r.normP = 0.01
		r.sumP = float64(h.firstQuantizer()) * r.normP
		// This gives a good quantizer for the first I picture.
		r.complexitySum = 0.01 * libm.Pow(7e5, r.compress) * math.Sqrt(float64(h.mb.count))
		r.wantedBits = r.bitrate / r.rate
		r.lastKind = sliceI
	}
	most := maxQuantizer[P]()
	r.offsetI, r.offsetB = float64(6*float64(libm.Log232(p.IPFactor))), float64(6*float64(libm.Log232(p.PBFactor)))
	r.constants[sliceP] = p.Quantizer
	r.constants[sliceI] = int(clip(float64(p.Quantizer)-r.offsetI+0.5, 0, float64(most)))
	r.constants[sliceB] = int(clip(float64(p.Quantizer)+r.offsetB+0.5, 0, float64(most)))
	h.mb.intraOffset = int(r.offsetI + 0.5)
	r.step = libm.Exp2(float64(p.QuantizerStep) / 6)
	r.lastScale = float64(toScale(float32(26+offset), offset))
	r.predictors = make([][3]predictor, pick(h.param.SlicedThreads, h.param.Threads, 0)+1)
	for kind := range 3 {
		r.lastScales[kind] = float64(toScale(h.firstQuantizer(), offset))
		r.least[kind] = float64(toScale(float32(p.QuantizerMin), offset))
		r.most[kind] = float64(toScale(float32(p.QuantizerMax), offset))
		for i := range r.predictors {
			r.predictors[i][kind] = newPredictor(pick[float32](sliceType(kind) == sliceI, 1.5, 1), 0.5)
		}
		r.rows[kind] = [2]predictor{newPredictor(0.25, 0.25), newPredictor(0.25, 0.25)}
	}
	r.predictorB = newPredictor(0.5, 0.5)
	if err := h.openZones(); err != nil {
		return err
	}
	if err := h.openPasses(); err != nil {
		return err
	}
	for _, t := range h.shared.threads[1:h.param.Threads] {
		t.rate = new(*r)
		t.param = new(*h.param)
		t.mb.variableQuantizer, t.mb.intraOffset = h.mb.variableQuantizer, h.mb.intraOffset
	}
	return nil
}

// openZones reads the zones.
func (h *coder[P]) openZones() error {
	p := &h.param.Rate
	if p.ZoneText != "" && len(p.Zones) == 0 {
		zones, err := h.param.parseZones(p.ZoneText)
		if err != nil {
			h.logf(LogError, "%v\n", err)
			return err
		}
		p.Zones = zones
	}
	if len(p.Zones) == 0 {
		return nil
	}
	for _, z := range p.Zones {
		if z.Start < 0 || z.Start > z.End {
			return h.fail("invalid zone: start=%d end=%d", z.Start, z.End)
		}
		if !z.ForceQuantizer && z.BitrateFactor <= 0 {
			return h.fail("invalid zone: bitrate_factor=%f", z.BitrateFactor)
		}
	}
	// The first zone is for the pictures that are not in a zone.
	standard := new(*h.param)
	h.rate.zones = append([]Zone{{End: math.MaxInt32, BitrateFactor: 1, Parameters: standard}}, p.Zones...)
	for i := range h.rate.zones {
		if z := &h.rate.zones[i]; z.Parameters == nil {
			z.Parameters = standard
		}
	}
	return nil
}

// zoneOf returns the zone of a picture, or nil.
//
// Parameters:
//   - number: the picture.
func (r *rateShared) zoneOf(number int) *Zone {
	for i := len(r.zones) - 1; i >= 0; i-- {
		if z := &r.zones[i]; number >= z.Start && number <= z.End {
			return z
		}
	}
	return nil
}

// apply changes a scale for the zone.
//
// Parameters:
//   - scale: the scale.
//   - offset: refer to [toScale].
func (z *Zone) apply(scale float64, offset int) float64 {
	if z == nil {
		return scale
	}
	if z.ForceQuantizer {
		return float64(toScale(float32(z.Quantizer), offset))
	}
	return scale / float64(z.BitrateFactor)
}

// startZone applies the settings of the zone of the current picture.
func (h *coder[P]) startZone() {
	z, last := h.rate.zoneOf(h.source.index), h.rate.zone
	if z != nil && (last == nil || z.Parameters != last.Parameters) {
		h.applyParameters(z.Parameters)
	}
	h.rate.zone = z
}

// startRate selects the quantizer of the current picture.
//
// Parameters:
//   - forced: the quantizer that the user selected plus one, or zero.
//   - overhead: the number of bits that the encoder wrote before the picture.
func (h *coder[P]) startRate(forced, overhead int) {
	r, p, kind := h.rate, &h.param.Rate, h.header.kind
	offset := quantizerOffset[P]()
	z := r.zoneOf(h.source.index)
	r.entry = nil
	if p.ReadStatistics {
		r.entry = &r.entries[h.source.index]
		if kind == sliceB && h.param.Analysis.Direct == DirectAuto {
			h.header.directSpatial = r.entry.direct == 's'
			h.mb.directRead = r.entry.direct == 's' || r.entry.direct == 't'
		}
	}
	if r.buffer {
		h.startBuffer(overhead)
	}
	if kind != sliceB {
		r.bFrames = h.source.bFrames
	}
	var q float32
	switch {
	case r.onePass:
		q = toQuantizer(h.estimateScale(), offset)
	case r.secondPass:
		scale := h.estimateScale()
		r.entry.newScale = float64(scale)
		q = toQuantizer(scale, offset)
	default:
		q = float32(r.constants[kind])
		if kind == sliceB && h.output.kept {
			q = float32((r.constants[sliceB] + r.constants[sliceP]) / 2)
		}
		if z != nil {
			if z.ForceQuantizer {
				q += float32(z.Quantizer - r.constants[sliceP])
			} else {
				q -= float32(6 * libm.Log232(z.BitrateFactor))
			}
		}
	}
	if forced != 0 {
		q = float32(forced - 1)
	}
	q = clip(q, float32(p.QuantizerMin), float32(p.QuantizerMax))
	r.sum, r.previousSum, r.sumAQ, r.previousSumAQ = 0, 0, 0, 0
	h.output.quantizerRate, h.output.quantizerAQ, r.quantizer = q, q, q
	if r.entry != nil {
		r.entry.newQuantizer = q
	}
	r.sumP = float64(r.sumP*0.95) + float64(q)
	r.normP = float64(r.normP*0.95) + 1
	if kind == sliceI {
		r.sumP += r.offsetI
	}
	if kind != sliceB {
		r.lastKind = kind
	}
}

// pictureQuantizer returns the quantizer of the current row.
func (h *coder[P]) pictureQuantizer() int {
	return clip(int(h.rate.quantizer+0.5), h.param.Rate.QuantizerMin, h.param.Rate.QuantizerMax)
}

// macroblockQuantizer returns the quantizer of the current macroblock.
func (h *coder[P]) macroblockQuantizer() int {
	p, q := &h.param.Rate, h.rate.quantizer
	if p.AQ != AQNone {
		// The macroblock tree does not change the pictures that are not references.
		offsets := h.source.offsetsAQ
		if h.output.kept {
			offsets = h.source.quantizerOffsets
		}
		change := offsets[h.mb.at]
		if spec, most := float32(maxQuantizerSpec[P]()), float32(maxQuantizer[P]()); q > spec {
			change *= (most - q) * (1 / (most - spec))
		}
		q += change
	}
	return clip(int(q+0.5), p.QuantizerMin, p.QuantizerMax)
}

// pictureType returns the type of a picture from the first pass.
//
// Parameters:
//   - number: the picture.
func (h *coder[P]) pictureType(number int) PictureType {
	r, p, offset := h.rate, &h.param.Rate, quantizerOffset[P]()
	if !p.ReadStatistics {
		return TypeAutomatic
	}
	if number < len(r.entries) {
		return r.entries[number].kind
	}
	// The first pass has fewer pictures. Continue with a constant quantizer.
	p.Quantizer = 24 + offset
	if n := h.totals.frames[sliceP]; n > 0 {
		p.Quantizer = int(1 + h.totals.quantizers[sliceP]/float64(n))
	}
	most, scale := maxQuantizer[P](), toScale(float32(p.Quantizer), offset)
	r.constants[sliceP] = clip(p.Quantizer, 0, most)
	r.constants[sliceI] = clip(int(toQuantizer(scale/p.IPFactor, offset)+0.5), 0, most)
	r.constants[sliceB] = clip(int(toQuantizer(scale*p.PBFactor, offset)+0.5), 0, most)
	h.logf(LogError, "2nd pass has more frames than 1st pass (%d)\n", len(r.entries))
	h.logf(LogError, "continuing anyway, at constant QP=%d\n", p.Quantizer)
	if h.param.BAdapt != AdaptNone {
		h.logf(LogError, "disabling adaptive B-frames\n")
	}
	r.onePass, r.secondPass = false, false
	for _, t := range append(h.shared.threads, h) {
		t.param.Rate.Method, t.param.Rate.ReadStatistics, t.param.Rate.MacroblockTree = RateConstantQuantizer, false, false
		t.param.BAdapt, t.param.SceneCut, t.param.BFrames = AdaptNone, 0, min(t.param.BFrames, 1)
	}
	return TypeAutomatic
}

// endRate gives the size of a picture to the rate control. It returns the number of bytes of filler data that are necessary.
//
// Parameters:
//   - size: the size of the picture in bits.
func (h *coder[P]) endRate(size int) (filler int, err error) {
	r, s, kind, out := h.rate, &h.stat, h.header.kind, h.output
	offset, mbs := quantizerOffset[P](), &s.macroblocks
	s.skipped = mbs[typePSkip] + mbs[typeBSkip]
	s.intra = mbs[typeI16x16] + mbs[typeI8x8] + mbs[typeI4x4] + mbs[typeIPCM]
	s.inter = mbs[typePL0] + mbs[typeP8x8]
	for _, n := range mbs[typeBDirect : typeB8x8+1] {
		s.inter += n
	}
	r.sum /= float32(h.mb.count)
	out.quantizerRate = r.sum
	out.quantizerAQ = float32(r.sumAQ) / float32(h.mb.count)
	out.quality = h.param.Rate.Quality + out.quantizerRate - r.unlimited
	if h.param.Rate.WriteStatistics {
		if err := h.writeEntry(); err != nil {
			return 0, h.fail("ratecontrol_end: stats file could not be written to")
		}
	}
	scale := toScale(r.sum, offset)
	if r.onePass {
		part := float64(float32(size) * scale)
		if kind == sliceB {
			// The quantizer of a B picture has a constant difference from the quantizer of the next P picture.
			part /= r.lastRatio * float64(h.param.Rate.PBFactor)
		} else {
			part /= r.lastRatio
		}
		r.complexitySum = (r.complexitySum + part) * r.decay
		r.wantedBits = (r.wantedBits + float64(float64(h.source.seconds)*r.bitrate)) * r.decay
	}
	if r.secondPass {
		r.expectedBits += r.entry.bits(float64(toScale(r.entry.newQuantizer, offset)))
	}
	if h.mb.variableQuantizer && kind == sliceB {
		r.bitsB += size
		if h.source.lastB {
			r.predictorB.update(scale, float32(h.references[1][h.referenceCounts[1]-1].satd), float32(r.bitsB/r.bFrames))
			r.bitsB = 0
		}
	}
	filler = h.updateBuffer(size)
	r.fillerBits += int64(filler) * 8
	if h.sps.hrdPresent {
		h.setTiming(size, filler)
	}
	return filler, nil
}

// syncRate gives the changes of the rate control to the next threads.
//
// Parameters:
//   - previous: the thread of the last picture that started.
//   - next: the thread of the next picture that ends.
func (r *rateControl[P]) syncRate(previous, next *rateControl[P]) {
	if r != previous {
		r.rateStart = previous.rateStart
	}
	if r != next {
		next.rateEnd = r.rateEnd
	}
}

// summary reports the quality that gives the same bit rate.
func (h *coder[P]) summary() {
	r := h.rate
	if r.onePass && h.param.Rate.Method == RateAverage && r.decay > 0.9999 {
		complexity, change := h.pictureComplexity()
		offset := quantizerOffset[P]()
		scale := float32(libm.Pow(complexity, 1-r.compress) * r.complexitySum / r.wantedBits)
		h.logf(LogInfo, "final ratefactor: %.2f\n", float64(toQuantizer(scale, offset))-change-float64(offset))
	}
}

// passFiles has the files for the statistics of a first pass.
type passFiles struct {
	text, tree *passFile
}

// passFile is a file that gets its final name when it is complete.
type passFile struct {
	*bufio.Writer
	file *os.File
	name string
}

// createPassFile makes a file with a temporary name.
//
// Parameters:
//   - name: the final name.
func createPassFile(name string) (*passFile, error) {
	file, err := os.Create(name + ".temp")
	if err != nil {
		return nil, err
	}
	return &passFile{bufio.NewWriter(file), file, name}, nil
}

// close closes the file.
//
// Parameters:
//   - complete: give the final name to the file.
func (f *passFile) close(complete bool) error {
	if f == nil {
		return nil
	}
	err := f.Flush()
	info, statError := f.file.Stat()
	if closeError := f.file.Close(); err == nil {
		err = closeError
	}
	if complete && err == nil && statError == nil && info.Mode().IsRegular() {
		err = os.Rename(f.name+".temp", f.name)
	}
	return err
}

// closeRate closes the files of the rate control.
func (h *coder[P]) closeRate() error {
	complete := h.frameIndex >= len(h.rate.entries)
	var result error
	for _, f := range []*passFile{h.rate.passes.text, h.rate.passes.tree} {
		if err := f.close(complete); err != nil {
			result = h.fail("failed to complete \"%s\"", f.name)
		}
	}
	return result
}
