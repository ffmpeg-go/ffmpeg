// The changes of the parameters during the encoding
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

// merge copies the settings that can change during the encoding. It returns true if the rate control has new settings.
//
// Parameters:
//   - src: the new settings.
//   - most: the largest number of references in the second list.
//   - small: the encoder has the sums of small blocks for the exhaustive search.
func (p *Parameters) merge(src *Parameters, most int, small bool) (rate bool) {
	a, b, r, s := &p.Analysis, &src.Analysis, &p.Rate, &src.Rate
	p.setAspect(&src.Usability, false)
	p.References, p.BBias = src.References, src.BBias
	if p.SceneCut != 0 {
		p.SceneCut = src.SceneCut
	}
	p.Deblock, p.DeblockAlpha, p.DeblockBeta = src.Deblock, src.DeblockAlpha, src.DeblockBeta
	p.FramePacking, p.MasteringDisplay, p.ContentLight = src.FramePacking, src.MasteringDisplay, src.ContentLight
	p.AlternativeTransfer, p.Crop, p.TopFieldFirst = src.AlternativeTransfer, src.Crop, src.TopFieldFirst
	a.Inter, a.Intra, a.Direct = b.Inter, b.Intra, b.Direct
	// The exhaustive search needs data that the encoder calculates only if it starts with this method.
	exhaustive := a.Motion >= MotionExhaustive
	if !exhaustive || b.MotionRange < a.MotionRange {
		a.MotionRange = b.MotionRange
	}
	if a.Subpixel != 0 {
		a.Subpixel = b.Subpixel
	}
	a.NoiseReduction, a.Trellis, a.ChromaMotion, a.Decimate = b.NoiseReduction, b.Trellis, b.ChromaMotion, b.Decimate
	a.FastSkip, a.MixedReferences, a.PsyRD, a.PsyTrellis = b.FastSkip, b.MixedReferences, b.PsyRD, b.PsyTrellis
	if exhaustive || b.Motion < MotionExhaustive {
		a.Motion = b.Motion
	}
	if a.Motion >= MotionExhaustive && !small {
		a.Inter &^= PartitionP4x4
	}
	if most > 1 {
		p.BPyramid = src.BPyramid
	}
	p.SliceMaxSize, p.SliceMaxMacroblocks, p.SliceMinMacroblocks = src.SliceMaxSize, src.SliceMaxMacroblocks, src.SliceMinMacroblocks
	p.Slices, p.SlicesMax = src.Slices, src.SlicesMax
	// The model of the buffer cannot start later.
	if r.BufferRate > 0 && r.BufferSize > 0 && s.BufferRate > 0 && s.BufferSize > 0 {
		rate = r.BufferRate != s.BufferRate || r.BufferSize != s.BufferSize || r.Bitrate != s.Bitrate
		r.BufferRate, r.BufferSize, r.Bitrate = s.BufferRate, s.BufferSize, s.Bitrate
	}
	rate = rate || r.Quality != s.Quality || r.QualityMax != s.QualityMax
	r.Quality, r.QualityMax = s.Quality, s.QualityMax
	return rate
}

// mergeParameters returns the current settings with some new settings.
//
// Parameters:
//   - p: the new settings. The function ignores the settings that cannot change.
//
// The second result is true if the rate control has new settings.
func (h *coder[P]) mergeParameters(p *Parameters) (*Parameters, bool, error) {
	next := new(*h.param)
	rate := next.merge(p, h.frames.mostReferences[1], h.frames.haveSmallExhaustive)
	if h.pps.transform8x8 {
		next.Analysis.Transform8x8 = p.Analysis.Transform8x8
	}
	return next, rate, next.validate(false)
}

// applyParameters changes the settings from the current picture.
//
// Parameters:
//   - p: the new settings, or nil.
func (h *coder[P]) applyParameters(p *Parameters) {
	if p == nil {
		return
	}
	next, rate, err := h.mergeParameters(p)
	if err != nil {
		return // The function reported the error to the program.
	}
	*h.param = *next
	h.selectComparisons()
	h.sps = new(*h.sps) // Other threads can use the old set.
	h.sps.setCrop(h.param)
	h.sps.setReferences(h.param)
	if rate {
		h.rate.configure(h, false)
	}
}

// reconfigure changes the settings from the next picture.
//
// Parameters:
//   - p: the new settings.
func (e *engine[P]) reconfigure(p *Parameters) error {
	next, _, err := e.threads[e.phase].mergeParameters(p)
	if err == nil {
		e.changes = next
	}
	return err
}
