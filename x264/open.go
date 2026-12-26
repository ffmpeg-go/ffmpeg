// The start of the x264 encoder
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

// Ported to Go from encoder/encoder.c in x264 core 165, commit b35605ac.

package x264

import (
	"math"
	"os"
)

// newCoder returns a coder without tables.
//
// Parameters:
//   - p: the settings. The coder keeps the pointer.
//   - shared: the data for all threads.
func newCoder[P sample](p *Parameters, shared *sharedState[P]) *coder[P] {
	h := &coder[P]{param: p, shared: shared, k: selectKernels[P](), done: make(chan struct{}, 1)}
	h.changed.L = &h.mutex
	h.decision, h.pairs = &analysis[P]{coder: h}, &pairBuffers[P]{}
	h.cabac.h, h.cabacSizer.h, h.cavlc.h, h.cavlcSizer.h = h, h, h, h
	h.cabacSizer.counting, h.cavlcSizer.counting = true, true
	h.cavlc.w = &h.units.bitWriter
	h.cavlc.tables, h.cavlcSizer.tables = newVariableCodes(), newVariableCodes()
	if p.CABAC {
		h.writer, h.sizer = &h.cabac, &h.cabacSizer
	} else {
		h.writer, h.sizer = &h.cavlc, &h.cavlcSizer
	}
	h.predict16, h.predict4 = new(newPredictions16[P]()), new(newPredictions4[P]())
	h.mb.lossless = p.lossless
	return h
}

// selectKernels returns the functions for the processor.
func selectKernels[P sample]() *kernels[P] {
	if k, ok := any(&byteKernels.Best).(*kernels[P]); ok {
		return k
	}
	return any(&wordKernels.Best).(*kernels[P])
}

// setFormat selects the functions for the format of the chroma.
func (h *coder[P]) setFormat() {
	format := h.sps.chroma
	h.chromaShiftX = toInt(format == chroma420 || format == chroma422)
	h.chromaShiftY = toInt(format == chroma420)
	switch format {
	case chroma420:
		h.chromaSizes = [blockSizes]blockSize{size8x8, size8x4, size4x8, size4x4, size4x2, size2x4, size2x2}
	case chroma422:
		h.chromaSizes = [blockSizes]blockSize{size8x16, size8x8, size4x16, size4x8, size4x4, size2x8, size2x4}
	case chroma444:
		h.chromaSizes = [blockSizes]blockSize{size16x16, size16x8, size8x16, size8x8, size8x4, size4x8, size4x4}
	}
	if format == chroma420 || format == chroma422 {
		h.predictChroma = new(newPredictionsChroma[P](16 >> h.chromaShiftY))
	}
}

// selectComparisons selects the functions that compare blocks, and the settings that keep detail.
func (h *coder[P]) selectComparisons() {
	a := &h.param.Analysis
	h.mb.psyRD, h.mb.psyTrellis = h.param.detailFactors()
	transform := !h.param.lossless && a.Subpixel > 1
	h.compare, h.compareWhole = &h.k.sad, &h.k.sad
	if transform {
		h.compare = &h.k.satd
		if a.Motion == MotionTransformExhaustive {
			h.compareWhole = &h.k.satd
		}
	}
	h.compareSATD = h.compare != h.compareWhole
}

// setAspect checks the aspect ratio of the samples.
//
// Parameters:
//   - u: gives the aspect ratio.
//   - first: the encoder starts.
func (p *Parameters) setAspect(u *Usability, first bool) {
	if u.SampleWidth <= 0 || u.SampleHeight <= 0 {
		return
	}
	w, h := reduce(uint32(u.SampleWidth), uint32(u.SampleHeight))
	for w > math.MaxUint16 || h > math.MaxUint16 {
		w, h = w/2, h/2
	}
	if w != 0 && h != 0 {
		w, h = reduce(w, h)
	}
	own := &p.Usability
	if int(w) == own.SampleWidth && int(h) == own.SampleHeight && !first {
		return
	}
	own.SampleWidth, own.SampleHeight = 0, 0
	if w == 0 || h == 0 {
		p.warnf("cannot create valid sample aspect ratio")
		return
	}
	p.logf(pick(first, LogInfo, LogDebug), "using SAR=%d/%d\n", w, h)
	own.SampleWidth, own.SampleHeight = int(w), int(h)
}

// engine encodes the pictures of a video with samples of one size.
type engine[P sample] struct {
	shared  *sharedState[P]
	threads []*coder[P] // The threads for pictures or for slices.
	phase   int         // The thread of the last picture.
	state   frameState[P]
	changes *Parameters // New settings for the next picture, or nil.
}

// openEngine starts the encoder.
//
// Parameters:
//   - p: the settings. The function changes them.
func openEngine[P sample](p *Parameters) (*engine[P], error) {
	if err := p.validate(true); err != nil {
		return nil, err
	}
	if p.MatrixFile != "" {
		if err := p.loadMatrices(p.MatrixFile); err != nil {
			return nil, err
		}
	}
	p.RateNum, p.RateDen = reduce(p.RateNum, p.RateDen)
	p.TimeNum, p.TimeDen = reduce(p.TimeNum, p.TimeDen)
	if uint64(p.TimeDen)*2 > math.MaxUint32 {
		return nil, p.fail("Effective timebase denominator %d exceeds H.264 maximum", p.TimeDen)
	}
	p.setAspect(&p.Usability, true)

	shared := &sharedState[P]{}
	h := newCoder(p, shared)
	h.sps = newSequence(p)
	h.sps.setMatrices(p)
	h.pps = newPictureSet(p, h.sps)
	checkLevel(p, h.sps, func(message string) { p.warnf("%s", message) })
	h.chromaQuantizer = newChromaQuantizers(p.Depth, p.Analysis.ChromaOffset)
	if err := h.initMatrices(); err != nil {
		return nil, h.fail("%s", err)
	}
	h.initState()
	h.setFormat()
	h.selectComparisons()
	h.costs = &costTables{}
	h.initCosts()

	e := &engine[P]{shared: shared}
	if err := e.openThreads(h); err != nil {
		return nil, err
	}
	h.logProfile()
	return e, nil
}

// newChromaQuantizers returns the quantizer of the chroma for each quantizer of the luma.
//
// Parameters:
//   - depth: the number of bits in a sample.
//   - offset: the difference between the quantizers.
func newChromaQuantizers(depth, offset int) []uint8 {
	most := maxSpecQuantizer + 6*(depth-8)
	table := make([]uint8, most+1)
	for q := range table {
		v := clip(q+offset, 0, most)
		if spec := v - 6*(depth-8); spec > 0 {
			v += int(chromaQuantizers[spec]) - spec
		}
		table[q] = uint8(v)
	}
	return table
}

// initState calculates the size of the video in macroblocks and the number of pictures that wait in the encoder.
func (h *coder[P]) initState() {
	p, mb, f := h.param, &h.mb, &h.frames
	h.frameIndex, h.frameThreads = -1, p.frameThreads()
	if p.AVCIntraClass != 0 {
		h.idrID = pick(p.AVCIntraClass > 200, 4, 5)
	}
	mb.width, mb.height, mb.count = h.sps.width, h.sps.height, h.sps.width*h.sps.height
	// Subpixel zero does not permit vectors with a fraction, and a change between fields and frames needs them.
	mb.adaptiveFields = p.Interlaced && p.Analysis.Subpixel != 0

	f.delay = p.BFrames
	if p.BAdapt == AdaptTrellis && !p.Rate.ReadStatistics {
		f.delay = max(p.BFrames, 3) * 4
	}
	if p.Rate.MacroblockTree || p.Rate.BufferSize != 0 {
		f.delay = max(f.delay, p.Rate.Lookahead)
	}
	f.delay += h.frameThreads - 1 + p.SyncLookahead + toInt(p.VariableRate)
	if p.BFrames != 0 {
		f.delayB = 1 + toInt(p.BPyramid != PyramidNone)
	}
	f.mostReferences = [2]int{p.References, min(h.sps.reorderFrames, p.References)}
	if p.Rate.ReadStatistics {
		f.haveLow = p.Rate.BufferSize > 0
	} else {
		f.haveLow = p.Rate.Method != RateConstantQuantizer || p.BAdapt != AdaptNone || p.SceneCut != 0 ||
			p.Rate.MacroblockTree || p.Analysis.WeightedP != weightNone
	}
	f.haveSmallExhaustive = p.Analysis.Inter&PartitionP4x4 != 0
	f.lastIDR, f.lastKeyframe = -p.KeyframeMax, -p.KeyframeMax
	f.largestPTS, f.secondPTS, f.lastOpenPOC = -1, -1, -1
	h.previousDuration = int64(uint64(p.RateDen) * uint64(h.sps.scale) / (uint64(p.RateNum) * uint64(h.sps.units)))
	h.lastDisplayedFields = -1
}

// openThreads allocates the threads, and starts the lookahead and the rate control.
//
// Parameters:
//   - h: the first thread.
func (e *engine[P]) openThreads(h *coder[P]) error {
	p := h.param
	for i := range p.Threads {
		t := h
		if i > 0 {
			t = h.newThread()
		}
		if i == 0 || !p.SlicedThreads {
			t.output = h.takeFrame(true)
			t.allocateMacroblocks()
		} else {
			t.output = h.output
			t.mb = h.mb
		}
		t.index = i
		e.shared.threads = append(e.shared.threads, t)
	}
	e.threads = e.shared.threads
	helper := func() *coder[P] {
		t := h.newThread()
		t.output = h.output
		t.allocateMacroblocks()
		t.allocateThread(t)
		return t
	}
	if p.LookaheadThreads > 1 {
		for range p.LookaheadThreads {
			e.shared.lookaheadCoder = append(e.shared.lookaheadCoder, helper())
		}
	}
	for _, t := range e.threads {
		t.allocateThread(h)
	}
	length := h.frames.delay - (h.frameThreads - 1) - p.SyncLookahead - toInt(p.VariableRate)
	h.openLookahead(length, helper)
	if err := h.openRateControl(); err != nil {
		e.closeLookahead()
		return err
	}
	if p.HRD != HRDNone {
		h.logf(LogDebug, "HRD bitrate: %d bits/sec\n", h.sps.hrd.rate)
		h.logf(LogDebug, "CPB size: %d bits\n", h.sps.hrd.size)
	}
	if p.DumpFile != "" {
		f, err := os.Create(p.DumpFile)
		if err != nil {
			e.closeLookahead()
			return h.fail("dump_yuv: can't write to %s", p.DumpFile)
		}
		f.Close()
	}
	e.state = h.frameState
	return nil
}

// closeLookahead stops the thread of the lookahead.
func (e *engine[P]) closeLookahead() {
	look := e.shared.lookahead
	look.endInput()
	if look.done != nil {
		<-look.done
	}
}

// logProfile reports the profile and the level.
func (h *coder[P]) logProfile() {
	s := h.sps
	var profile string
	switch s.profile {
	case profileBaseline:
		profile = "Constrained Baseline"
	case profileMain:
		profile = "Main"
	case profileHigh:
		profile = "High"
	case profileHigh10:
		profile = pick(s.constraint3, "High 10 Intra", "High 10")
	case profileHigh422:
		profile = pick(s.constraint3, "High 4:2:2 Intra", "High 4:2:2")
	default:
		profile = pick(s.constraint3, "High 4:4:4 Intra", "High 4:4:4 Predictive")
	}
	format := [4]string{"4:0:0", "4:2:0", "4:2:2", "4:4:4"}[s.chroma]
	if s.level == 9 || s.level == 11 && s.constraint3 && s.profile <= profileMain {
		h.logf(LogInfo, "profile %s, level 1b, %s, %d-bit\n", profile, format, h.param.Depth)
		return
	}
	h.logf(LogInfo, "profile %s, level %d.%d, %s, %d-bit\n", profile, s.level/10, s.level%10, format, h.param.Depth)
}
