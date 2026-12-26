// The checks of the parameters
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
	"fmt"
	"math"
	"runtime"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// logf sends a message to the program.
//
// Parameters:
//   - level: the importance.
//   - format, args: the message.
func (p *Parameters) logf(level LogLevel, format string, args ...any) {
	if level <= p.LogLevel && p.Log != nil {
		p.Log(level, fmt.Sprintf(format, args...))
	}
}

// fail reports an error to the program and returns it.
//
// Parameters:
//   - format, args: refer to [Parameters.logf].
func (p *Parameters) fail(format string, args ...any) error {
	p.logf(LogError, format+"\n", args...)
	return parameterError(fmt.Sprintf(format, args...))
}

// warnf reports a change of a setting to the program.
//
// Parameters:
//   - format, args: refer to [Parameters.logf].
func (p *Parameters) warnf(format string, args ...any) { p.logf(LogWarning, format+"\n", args...) }

// quantizerOffset returns the difference between the internal quantizers and the quantizers of the standard.
func (p *Parameters) quantizerOffset() int { return 6 * (p.Depth - 8) }

// frameThreads returns the number of pictures that the threads encode at the same time.
func (p *Parameters) frameThreads() int { return pick(p.SlicedThreads, 1, p.Threads) }

// validate checks the settings. It changes settings that the encoder cannot use.
//
// Parameters:
//   - open: the encoder starts. If false, only some settings can change.
func (p *Parameters) validate(open bool) error {
	if err := p.checkPicture(); err != nil {
		return err
	}
	p.checkThreads()
	if err := p.checkMessages(); err != nil {
		return err
	}
	if p.Rate.Method < RateConstantQuantizer || p.Rate.Method > RateAverage {
		return p.fail("no ratecontrol method specified")
	}
	if p.Interlaced {
		p.PictureStructure = true
	}
	if p.AVCIntraClass != 0 {
		if err := p.setAVCIntra(); err != nil {
			return err
		}
	}
	if err := p.checkRate(open); err != nil {
		return err
	}
	p.checkBuffer()
	p.checkSlices()
	p.checkStructure()
	p.checkKeyframes(open)
	p.checkAnalysis(open)
	p.checkDetail(open)
	if open {
		if err := p.selectLevel(); err != nil {
			return err
		}
	}
	p.checkLookaheadThreads()
	p.checkWeights()
	p.checkVectorRange()
	p.checkDecoder()
	return nil
}

// checkPicture checks the size and the format of the pictures.
func (p *Parameters) checkPicture() error {
	const largest = 16384
	if p.Width <= 0 || p.Height <= 0 || p.Width > largest || p.Height > largest {
		return p.fail("invalid width x height (%dx%d)", p.Width, p.Height)
	}
	if p.Format < Gray || p.Format >= colorspaceEnd {
		return p.fail(
			"invalid CSP (only I400/I420/YV12/NV12/NV21/I422/YV16/NV16/YUYV/UYVY/I444/YV24/BGR/BGRA/RGB supported)",
		)
	}
	columns, rows := 1, 1<<toInt(p.Interlaced || p.FakeInterlaced)
	switch p.Format.chroma() {
	case chroma400:
		p.Analysis.ChromaOffset, p.Analysis.ChromaMotion = 0, false
		p.Usability.Matrix = 2 // The matrix is not known.
	case chroma420:
		columns, rows = 2, 2*rows
	case chroma422:
		columns = 2
	}
	if p.Width%columns != 0 {
		return p.fail("width not divisible by %d (%dx%d)", columns, p.Width, p.Height)
	}
	if p.Height%rows != 0 {
		return p.fail("height not divisible by %d (%dx%d)", rows, p.Width, p.Height)
	}
	c := &p.Crop
	if min(c.Left, c.Right, c.Top, c.Bottom) < 0 || c.Left+c.Right >= p.Width || c.Top+c.Bottom >= p.Height {
		return p.fail("invalid crop-rect %d,%d,%d,%d", c.Left, c.Top, c.Right, c.Bottom)
	}
	if c.Left%columns != 0 || c.Right%columns != 0 || c.Top%rows != 0 || c.Bottom%rows != 0 {
		return p.fail("crop-rect %d,%d,%d,%d not divisible by %dx%d", c.Left, c.Top, c.Right, c.Bottom, columns, rows)
	}
	if u := &p.Usability; u.SampleWidth <= 0 || u.SampleHeight <= 0 {
		u.SampleWidth, u.SampleHeight = 0, 0
	}
	return nil
}

// checkThreads selects the number of threads.
func (p *Parameters) checkThreads() {
	rows := (p.Height + 15) / 16
	if p.Threads == Automatic {
		// More threads do not increase the speed, and they make the control of the buffer difficult.
		p.Threads = min(runtime.GOMAXPROCS(0)*pick(p.SlicedThreads, 2, 3)/2, max(1, rows/2))
	}
	if p.Threads > 1 && p.SlicedThreads {
		p.Threads = min(p.Threads, max(1, rows/4))
	}
	p.Threads = clip(p.Threads, 1, maxThreads)
	if p.Threads == 1 {
		p.SlicedThreads, p.LookaheadThreads = false, 1
	}
	p.KeyframeMax = clip(p.KeyframeMax, 1, KeyframesNever)
	if p.KeyframeMax == 1 {
		p.useIntraOnly()
	}
}

// useIntraOnly changes the settings for a stream without references.
func (p *Parameters) useIntraOnly() {
	p.IntraRefresh, p.Analysis.WeightedP, p.References, p.DecodedBufferSize = false, weightNone, 1, 1
}

// checkMessages checks the data that the stream has for the player.
func (p *Parameters) checkMessages() error {
	if p.FramePacking < -1 || p.FramePacking > 7 {
		p.warnf("ignoring unknown frame packing value")
		p.FramePacking = -1
	}
	width, height := p.Width-p.Crop.Left-p.Crop.Right, p.Height-p.Crop.Top-p.Crop.Bottom
	if p.FramePacking == 7 && (width%3 != 0 || height%3 != 0) {
		return p.fail("cropped resolution %dx%d not compatible with tile format frame packing", width, height)
	}
	if m := &p.MasteringDisplay; m.Present {
		colors := [8]int{m.GreenX, m.GreenY, m.BlueX, m.BlueY, m.RedX, m.RedY, m.WhiteX, m.WhiteY}
		for _, v := range colors {
			if v < 0 || v > math.MaxUint16 {
				return p.fail("mastering display xy coordinates out of range [0,%d]", math.MaxUint16)
			}
		}
		if min(m.LuminanceMax, m.LuminanceMin) < 0 || max(m.LuminanceMax, m.LuminanceMin) > math.MaxUint32 {
			return p.fail("mastering display brightness out of range [0,%d]", uint32(math.MaxUint32))
		}
		if m.LuminanceMin == 50000 && m.LuminanceMax == 50000 {
			return p.fail("mastering display min and max brightness cannot both be 50000")
		}
	}
	if c := &p.ContentLight; c.Present &&
		(min(c.MaxContentLevel, c.MaxAverage) < 0 || max(c.MaxContentLevel, c.MaxAverage) > math.MaxUint16) {
		return p.fail("content light levels out of range [0,%d]", math.MaxUint16)
	}
	return nil
}

// checkRate checks the quantizers and the bit rate.
func (p *Parameters) checkRate(open bool) error {
	r, offset := &p.Rate, p.quantizerOffset()
	most := maxSpecQuantizer + offset + extraQuantizers
	r.Quality = clip(r.Quality, float32(-offset), maxSpecQuantizer)
	r.QualityMax = clip(r.QualityMax, float32(-offset), maxSpecQuantizer)
	r.Quantizer = clip(r.Quantizer, -1, most)
	p.Analysis.Subpixel = clip(p.Analysis.Subpixel, 0, 11)
	r.IPFactor, r.PBFactor = clip(r.IPFactor, 0.01, 10), clip(r.PBFactor, 0.01, 10)
	if r.Method == RateConstantQuality {
		r.Quantizer, r.Bitrate = int(r.Quality+float32(offset)), 0
	}
	if open && r.Method != RateAverage && r.Quantizer == 0 {
		p.useLossless()
	}
	if r.Method == RateConstantQuantizer {
		if r.Quantizer < 0 {
			return p.fail("qp not specified")
		}
		quantizerP := float32(r.Quantizer)
		quantizerI := quantizerP - float32(6*libm.Log232(r.IPFactor))
		quantizerB := quantizerP + float32(6*libm.Log232(r.PBFactor))
		r.QuantizerMin = clip(int(min(quantizerP, quantizerI, quantizerB)), 0, most)
		r.QuantizerMax = clip(int(float64(max(quantizerP, quantizerI, quantizerB))+0.999), 0, most)
		r.AQ, r.MacroblockTree, r.Bitrate = AQNone, false, 0
	}
	r.QuantizerMax = clip(r.QuantizerMax, 0, most)
	r.QuantizerMin = clip(r.QuantizerMin, 0, r.QuantizerMax)
	r.QuantizerStep = clip(r.QuantizerStep, 2, most)
	r.Bitrate = clip(r.Bitrate, 0, mostRate)
	if r.Method == RateAverage && r.Bitrate == 0 {
		return p.fail("bitrate not specified")
	}
	return nil
}

// useLossless changes the settings for a stream without loss of information.
func (p *Parameters) useLossless() {
	r, a := &p.Rate, &p.Analysis
	p.lossless = true
	p.Matrix, p.MatrixFile, p.BFrames = MatrixFlat, "", 0
	r.Method, r.IPFactor, r.PBFactor = RateConstantQuantizer, 1, 1
	a.PSNR, a.SSIM, a.FastSkip, a.Psy = false, false, false, false
	a.ChromaOffset, a.Trellis, a.NoiseReduction = 0, 0, 0
	if !p.CABAC && a.Subpixel < 6 {
		a.Transform8x8 = false
	}
}

// mostRate is the largest bit rate, and the largest size of the buffer.
const mostRate = 2000000

// checkBuffer checks the settings for the buffer of the decoder.
func (p *Parameters) checkBuffer() {
	r := &p.Rate
	r.BufferSize, r.BufferRate = clip(r.BufferSize, 0, mostRate), clip(r.BufferRate, 0, mostRate)
	r.BufferStart = clip(r.BufferStart, 0, mostRate)
	switch {
	case r.BufferSize == 0:
		if r.BufferRate != 0 {
			p.warnf("VBV maxrate specified, but no bufsize, ignored")
			r.BufferRate = 0
		}
	case r.Method == RateConstantQuantizer:
		p.warnf("VBV is incompatible with constant QP, ignored.")
		r.BufferRate, r.BufferSize = 0, 0
	case r.BufferRate == 0 && r.Method == RateAverage:
		p.warnf("VBV maxrate unspecified, assuming CBR")
		r.BufferRate = r.Bitrate
	case r.BufferRate == 0:
		p.warnf("VBV bufsize set but maxrate unspecified, ignored")
		r.BufferSize = 0
	case r.BufferRate < r.Bitrate && r.Method == RateAverage:
		p.warnf("max bitrate less than average bitrate, assuming CBR")
		r.Bitrate = r.BufferRate
	}
}

// checkSlices checks the number and the size of the slices.
func (p *Parameters) checkSlices() {
	p.SliceMaxSize, p.SliceMaxMacroblocks = max(p.SliceMaxSize, 0), max(p.SliceMaxMacroblocks, 0)
	p.SliceMinMacroblocks = max(p.SliceMinMacroblocks, 0)
	if p.SliceMaxMacroblocks != 0 {
		p.SliceMinMacroblocks = min(p.SliceMinMacroblocks, p.SliceMaxMacroblocks/2)
	} else if p.SliceMaxSize == 0 {
		p.SliceMinMacroblocks = 0
	}
	if p.Interlaced && p.SliceMinMacroblocks != 0 {
		p.warnf("interlace + slice-min-mbs is not implemented")
		p.SliceMinMacroblocks = 0
	}
	if width := (p.Width + 15) / 16; p.SliceMinMacroblocks > width {
		p.warnf("slice-min-mbs > row mb size (%d) not implemented", width)
		p.SliceMinMacroblocks = width
	}
	unit := 16 << toInt(p.Interlaced)
	p.Slices = clip(pick(p.SlicedThreads, p.Threads, p.Slices), 0, (p.Height+unit-1)/unit)
	if !p.SlicedThreads && (p.SliceMaxMacroblocks != 0 || p.SliceMaxSize != 0) {
		p.Slices = 0
	}
	if p.SlicesMax > 0 {
		p.SlicesMax = max(p.Slices, p.SlicesMax)
	}
}

// checkStructure checks the settings for the types and the references of the pictures.
func (p *Parameters) checkStructure() {
	a := &p.Analysis
	if p.Bluray {
		p.BPyramid, p.BFrames = min(PyramidStrict, p.BPyramid), min(p.BFrames, 3)
		p.Delimiters, p.HRD = true, max(p.HRD, HRDVariable)
		p.SliceMaxSize, p.SliceMaxMacroblocks, p.IntraRefresh = 0, 0, false
		p.References, p.DecodedBufferSize = min(p.References, 6), min(p.DecodedBufferSize, 6)
		p.KeyframeMin = 1 // For a player of this format, an I picture is the same as an IDR picture.
		// Some players cannot use two copies of the same reference picture.
		a.WeightedP = min(a.WeightedP, weightSimple)
		if p.FakeInterlaced {
			p.PictureStructure = true
		}
	}
	p.References = clip(p.References, 1, maxReferences)
	p.DecodedBufferSize = clip(p.DecodedBufferSize, 1, maxReferences)
	p.SceneCut = max(p.SceneCut, 0)
	a.Direct = clip(a.Direct, DirectNone, DirectAuto)
	if a.Subpixel == 0 && a.Direct > DirectSpatial {
		p.warnf("subme=0 + direct=temporal is not supported")
		a.Direct = DirectSpatial
	}
	p.BFrames = clip(p.BFrames, 0, min(maxBFrames, p.KeyframeMax-1))
	p.BBias = clip(p.BBias, -90, 100)
	p.BPyramid = pick(p.BFrames <= 1, PyramidNone, clip(p.BPyramid, PyramidNone, PyramidNormal))
	p.BAdapt = clip(p.BAdapt, AdaptNone, AdaptTrellis)
	if p.BFrames == 0 {
		p.BAdapt, a.Direct, a.WeightedB, p.OpenGOP = AdaptNone, DirectNone, false, false
	}
	if !p.IntraRefresh {
		return
	}
	if p.BPyramid == PyramidNormal {
		p.warnf("b-pyramid normal + intra-refresh is not supported")
		p.BPyramid = PyramidStrict
	}
	if p.References > 1 || p.DecodedBufferSize > 1 {
		p.warnf("ref > 1 + intra-refresh is not supported")
		p.References, p.DecodedBufferSize = 1, 1
	}
	if p.OpenGOP {
		p.warnf("intra-refresh is not compatible with open-gop")
		p.OpenGOP = false
	}
}

// checkKeyframes checks the settings for the keyframes, the picture rate and the lookahead.
//
// Parameters:
//   - open: refer to [Parameters.validate].
func (p *Parameters) checkKeyframes(open bool) {
	r := &p.Rate
	if p.RateNum == 0 || p.RateDen == 0 {
		p.RateNum, p.RateDen = 25, 1
	}
	rate := float32(p.RateNum) / float32(p.RateDen)
	if p.KeyframeMin == Automatic {
		p.KeyframeMin = min(p.KeyframeMax/10, int(rate))
	}
	p.KeyframeMin = clip(p.KeyframeMin, 1, p.KeyframeMax/2+1)
	r.Lookahead = clip(r.Lookahead, 0, maxLookahead)
	pictures := float32(0) // The number of pictures in the buffer.
	if most := max(r.BufferRate, r.Bitrate); most != 0 {
		pictures = float32(r.BufferSize) / float32(most) * rate
	}
	r.Lookahead = int(min(float32(r.Lookahead), max(float32(p.KeyframeMax), pictures)))
	if p.TimeNum == 0 || p.TimeDen == 0 || !(p.VariableRate || p.Pulldown) {
		p.TimeNum, p.TimeDen = p.RateDen, p.RateNum
	}
	r.Compress = clip(r.Compress, 0, 1)
	if p.KeyframeMax == 1 || r.Compress == 1 {
		r.MacroblockTree = false
	}
	if !p.IntraRefresh && p.KeyframeMax != KeyframesNever && r.Lookahead == 0 && r.MacroblockTree {
		p.warnf("lookaheadless mb-tree requires intra refresh or infinite keyint")
		r.MacroblockTree = false
	}
	if open && r.ReadStatistics {
		r.Lookahead = 0
	}
	if p.SyncLookahead < 0 {
		p.SyncLookahead = p.BFrames + 1
	}
	p.SyncLookahead = min(p.SyncLookahead, maxLookahead)
	if r.ReadStatistics || p.frameThreads() == 1 {
		p.SyncLookahead = 0
	}
}

// checkAnalysis checks the settings for the decisions.
//
// Parameters:
//   - open: refer to [Parameters.validate].
func (p *Parameters) checkAnalysis(open bool) {
	a, r := &p.Analysis, &p.Rate
	p.DeblockAlpha, p.DeblockBeta = clip(p.DeblockAlpha, -6, 6), clip(p.DeblockBeta, -6, 6)
	a.DeadZone = [2]int{clip(a.DeadZone[0], 0, 32), clip(a.DeadZone[1], 0, 32)}
	p.CABACInit = clip(p.CABACInit, 0, 2)
	if p.Matrix < MatrixFlat || p.Matrix > MatrixCustom {
		p.Matrix = MatrixFlat
	}
	if a.Motion < MotionDiamond || a.Motion > MotionTransformExhaustive {
		a.Motion = MotionHexagon
	}
	a.MotionRange = clip(a.MotionRange, 4, pick(a.Motion <= MotionHexagon, 16, 1024))
	if a.Motion == MotionTransformExhaustive && (p.lossless || a.Subpixel <= 1) {
		a.Motion = MotionExhaustive
	}
	a.MixedReferences = a.MixedReferences && p.References > 1
	a.Inter &= partitionsAll
	a.Intra &= PartitionI4x4 | PartitionI8x8
	if a.Inter&PartitionP8x8 == 0 {
		a.Inter &^= PartitionP4x4
	}
	if !a.Transform8x8 {
		a.Inter &^= PartitionI8x8
		a.Intra &^= PartitionI8x8
	}
	a.Trellis = clip(a.Trellis, 0, 2)
	r.AQ, r.AQStrength = clip(r.AQ, AQNone, AQAutoVarianceBiased), clip(r.AQStrength, 0, 3)
	if r.AQStrength == 0 {
		r.AQ = AQNone
	}
	if p.LogLevel < LogInfo {
		a.PSNR, a.SSIM = false, false
	}
	if !open || !(a.PSNR || a.SSIM) {
		return
	}
	name := ""
	switch {
	case a.Psy:
		name = pick(a.PSNR, "psnr", "ssim")
		p.warnf("--%s used with psy on: results will be invalid!", name)
	case r.AQ == AQNone && a.SSIM:
		name = "ssim"
		p.warnf("--ssim used with AQ off: results will be invalid!")
	case r.AQ != AQNone && a.PSNR:
		name = "psnr"
		p.warnf("--psnr used with AQ on: results will be invalid!")
	}
	if name != "" {
		p.warnf("--tune %s should be used if attempting to benchmark %s!", name, name)
	}
}

// detailFactors returns the strengths of the decisions and of the trellis that keep detail, with 8 bits for the fraction.
func (p *Parameters) detailFactors() (decisions, trellis int) {
	a := &p.Analysis
	if a.Subpixel >= 6 {
		decisions = int(float64(a.PsyRD*256) + 0.5)
	}
	if a.Trellis != 0 {
		trellis = int(float64(a.PsyTrellis/4*256) + 0.5)
	}
	return decisions, trellis
}

// checkDetail checks the settings that keep detail, and the quantizer of the chroma.
//
// Parameters:
//   - open: refer to [Parameters.validate].
func (p *Parameters) checkDetail(open bool) {
	a, r := &p.Analysis, &p.Rate
	if !a.Psy {
		a.PsyRD, a.PsyTrellis = 0, 0
	}
	a.PsyRD, a.PsyTrellis = clip(a.PsyRD, 0, 10), clip(a.PsyTrellis, 0, 10)
	a.ChromaOffset = clip(a.ChromaOffset, -32, 32)
	if open {
		if p.Format >= YUV444 && p.Format < BGR && a.Psy {
			a.ChromaOffset += 6 // The chroma has all of its samples, and thus its quality can be less.
		}
		// These decisions increase all quantizers. This keeps the quality of the chroma.
		decisions, trellis := p.detailFactors()
		if decisions != 0 && p.AVCIntraClass == 0 {
			a.ChromaOffset -= pick(a.PsyRD < 0.25, 1, 2)
		}
		if trellis != 0 && p.AVCIntraClass == 0 {
			a.ChromaOffset -= pick(a.PsyTrellis < 0.25, 1, 2)
		}
	}
	a.ChromaOffset = clip(a.ChromaOffset, -12, 12)
	if r.AQ == AQNone && r.MacroblockTree {
		r.AQ, r.AQStrength = AQVariance, 0
	}
	a.NoiseReduction = clip(a.NoiseReduction, 0, 1<<16)
	if a.Subpixel >= 10 && (a.Trellis != 2 || r.AQ == AQNone) {
		a.Subpixel = 9
	}
}

// selectLevel finds the smallest level that permits the settings, or checks the level that the user selected.
func (p *Parameters) selectLevel() error {
	r, selected := &p.Rate, &levels[0]
	if p.Level < 0 {
		rate := r.BufferRate
		if r.Method == RateAverage && r.BufferSize <= 0 {
			r.BufferRate = r.Bitrate * 2
		}
		s := newSequence(p)
		for i := range levels {
			selected = &levels[i]
			p.Level = selected.number
			if checkLevel(p, s, nil) {
				break
			}
		}
		r.BufferRate = rate
	} else {
		found := false
		for i := range levels {
			if levels[i].number == p.Level {
				selected, found = &levels[i], true
				break
			}
		}
		if !found {
			return p.fail("invalid level_idc: %d", p.Level)
		}
	}
	if a, shift := &p.Analysis, toInt(p.Interlaced); a.VectorRange <= 0 {
		a.VectorRange = selected.vectorRange >> shift
	} else {
		a.VectorRange = clip(a.VectorRange, 32, 8192>>shift)
	}
	return nil
}

// lookaheadDivisors has the ratio between the number of threads of the encoder and of the lookahead. The indexes are the method for
// the number of B pictures, the quality of the search, and the number of B pictures.
var lookaheadDivisors = [2][5][4]int{
	{{6, 6, 6, 6}, {3, 3, 3, 3}, {4, 4, 4, 4}, {6, 6, 6, 6}, {12, 12, 12, 12}},
	{{3, 2, 1, 1}, {2, 1, 1, 1}, {4, 3, 2, 1}, {6, 4, 3, 2}, {12, 9, 6, 4}},
}

// checkLookaheadThreads selects the number of threads for the lookahead.
func (p *Parameters) checkLookaheadThreads() {
	if p.LookaheadThreads == Automatic {
		if p.SlicedThreads {
			p.LookaheadThreads = p.Threads
		} else {
			subpixel := min(p.Analysis.Subpixel/3, 3) + toInt(p.Analysis.Subpixel > 1)
			divisor := lookaheadDivisors[toInt(p.BAdapt == AdaptTrellis)][subpixel][min((p.BFrames-1)/3, 3)]
			// Threads with few rows decrease the quality of the lookahead.
			p.LookaheadThreads = min(p.Threads/divisor, p.Height/128)
		}
	}
	p.LookaheadThreads = clip(p.LookaheadThreads, 1, min(max(1, (p.Height+15)/16/4), maxLookaheadThreads))
}

// checkWeights checks the weights for the prediction, and the limits for interlaced video.
func (p *Parameters) checkWeights() {
	a := &p.Analysis
	a.WeightedP = clip(a.WeightedP, weightNone, weightSmart)
	if p.Interlaced {
		if a.Motion >= MotionExhaustive {
			p.warnf("interlace + me=esa is not implemented")
			a.Motion = MotionMultiHexagon
		}
		if a.WeightedP > weightNone {
			p.warnf("interlace + weightp is not implemented")
			a.WeightedP = weightNone
		}
	}
	if a.WeightedP == weightNone && p.Rate.MacroblockTree && a.Psy {
		a.WeightedP = weightFake
	}
}

// checkVectorRange selects the space between two threads.
func (p *Parameters) checkVectorRange() {
	threads, a := p.frameThreads(), &p.Analysis
	if threads <= 1 {
		return
	}
	size := a.VectorRangeThread
	if size <= 0 {
		// The threads share half of the picture. A thread can also use the other half if the thread before is fast.
		size = ((p.Height+threadHeight)/threads - threadHeight) / 2
	}
	size = min(max(size, a.MotionRange), a.VectorRange)
	rounded := size&^15 + -threadHeight&15
	if rounded < size {
		rounded += 16
	}
	p.logf(LogDebug, "using mv_range_thread = %d\n", rounded)
	a.VectorRangeThread = rounded
}

// checkDecoder checks the settings for the reference decoder.
func (p *Parameters) checkDecoder() {
	r := &p.Rate
	r.Tolerance, r.QuantizerBlur, r.ComplexityBlur = max(r.Tolerance, 0), max(r.QuantizerBlur, 0), max(r.ComplexityBlur, 0)
	p.SetID &= 31
	p.HRD = clip(p.HRD, HRDNone, HRDConstant)
	if p.HRD != HRDNone && r.BufferSize == 0 {
		p.warnf("NAL HRD parameters require VBV parameters")
		p.HRD = HRDNone
	}
	if p.HRD == HRDConstant && (r.Bitrate != r.BufferRate || r.BufferRate == 0) {
		p.warnf("CBR HRD requires constant bitrate")
		p.HRD = HRDVariable
	}
	if p.HRD == HRDConstant {
		r.Filler = true
	}
}
