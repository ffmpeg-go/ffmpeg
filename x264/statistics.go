// The statistics of the x264 encoder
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
	"os"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// mostDecibels is the result for two equal pictures.
const mostDecibels = 100

// decibels converts a relative error to decibels.
//
// Parameters:
//   - v: the error.
func decibels(v float64) float64 {
	if v <= 0.0000000001 {
		return mostDecibels
	}
	return -10 * libm.Log10(v)
}

// noiseRatio returns the peak signal-to-noise ratio (PSNR).
//
// Parameters:
//   - errors: the sum of the squared errors.
//   - size: the number of samples.
//   - depth: the number of bits in a sample.
func noiseRatio(errors, size float64, depth int) float64 {
	most := float64(int(1)<<depth - 1)
	return decibels(errors / (most * most * size))
}

// chromaSamples returns the number of samples in a chroma plane.
func (h *coder[P]) chromaSamples() int {
	if h.sps.chroma == chroma400 {
		return 0
	}
	return h.param.Width * h.param.Height >> (h.chromaShiftX + h.chromaShiftY)
}

// updateTotals adds the statistics of a picture to the statistics of the video.
//
// Parameters:
//   - out: the picture. It gets the quality.
//   - size: the number of bytes in the picture.
func (h *coder[P]) updateTotals(out *Picture, size int) {
	t, s, kind := &h.totals, &h.stat, h.header.kind
	t.frames[kind]++
	t.sizes[kind] += int64(size)
	t.quantizers[kind] += float64(h.output.quantizerAQ)
	addTo(t.macroblocks[kind][:], s.macroblocks[:])
	addTo(t.transform8x8[:], s.transform8x8[:])
	addTo(t.patterns[:], s.patterns[:])
	addTo(t.fields[:], s.fields[:])
	for i := range s.modes {
		addTo(t.modes[i][:], s.modes[i][:])
	}
	if kind != sliceI {
		addTo(t.partitions[kind][:], s.partitions[:])
		for list := range s.references {
			addTo(t.references[kind][list][:], s.references[list][:])
		}
	}
	if weights := &h.header.weights[0]; kind == sliceP && h.param.Analysis.WeightedP >= weightSimple {
		t.weightedFrames[0] += toInt(weights[0].active)
		t.weightedFrames[1] += toInt(weights[1].active || weights[2].active)
	}
	if kind == sliceB {
		t.directFrames[toInt(h.header.directSpatial)]++
		if h.mb.directWrite {
			if t.directScores[0]+t.directScores[1] > h.mb.count {
				for i := range t.directScores {
					t.directScores[i] = t.directScores[i] * 9 / 10
				}
			}
			addTo(t.directScores[:], s.directScores[:])
		}
	} else {
		t.consecutiveB[h.source.bFrames]++
	}
	text := h.updateQuality(out)
	h.logf(
		LogDebug, "frame=%4d QP=%.2f NAL=%d Slice:%c Poc:%-3d I:%-4d P:%-4d SKIP:%-4d size=%d bytes%s\n", h.frameIndex,
		h.output.quantizerAQ, h.unitPriority, "PBI"[kind], h.output.poc, s.intra, s.inter, s.skipped, size, text,
	)
}

// updateQuality calculates the quality of a picture and adds it to the statistics of the video. It returns a text with the
// quality.
//
// Parameters:
//   - out: gets the quality.
func (h *coder[P]) updateQuality(out *Picture) (text string) {
	t, s, kind, p, q := &h.totals, &h.stat, h.header.kind, h.param, &out.Quality
	seconds := float64(h.source.seconds)
	t.durations[kind] += seconds
	if p.Analysis.PSNR {
		luma, chroma := p.Width*p.Height, h.chromaSamples()
		sum := 0.0
		for i, errors := range s.squaredErrors {
			q.PSNR[i] = noiseRatio(float64(errors), float64(pick(i == 0, luma, chroma)), p.Depth)
			t.psnrPlanes[kind][i] += float64(seconds * q.PSNR[i])
			sum += float64(errors)
		}
		q.MeanPSNR = noiseRatio(sum, float64(luma+2*chroma), p.Depth)
		t.squaredErrors[kind] += float64(seconds * sum)
		t.psnr[kind] += float64(seconds * q.MeanPSNR)
		text = fmt.Sprintf(" PSNR Y:%5.2f U:%5.2f V:%5.2f", q.PSNR[0], q.PSNR[1], q.PSNR[2])
	}
	if p.Analysis.SSIM {
		q.SSIM = s.ssim / float64(s.ssimCount)
		t.ssim[kind] += float64(q.SSIM * seconds)
		text += fmt.Sprintf(" SSIM Y:%.5f", q.SSIM)
	}
	return text
}

// copyPlanes returns the samples of the decoded picture in separate planes.
//
// Parameters:
//   - separated: separate the pairs of chroma samples.
func (h *coder[P]) copyPlanes(separated bool) (planes [3][]byte, strides [3]int) {
	f, width, bytes := h.output, h.param.Width, 1+toInt(depthOf[P]() > 8)
	for i := range f.planeCount {
		pairs, shift := h.planeShape(i)
		height := h.param.Height >> shift
		plane := make([]byte, width*height*bytes)
		half := width / 2
		line := make([]P, 2*half)
		for y := range height {
			src := f.planes[i][f.at[i]+y*f.stride:][:width]
			if pairs && separated {
				separate(line, 0, line[half:], 0, src, 0, half, 1)
				storeSamples(plane[y*half*bytes:], line[:half])
				storeSamples(plane[(y+height)*half*bytes:], line[half:])
			} else {
				storeSamples(plane[y*width*bytes:], src)
			}
		}
		if pairs && separated {
			size := half * height * bytes
			planes[1], planes[2], strides[1], strides[2] = plane[:size], plane[size:], half*bytes, half*bytes
		} else {
			planes[i], strides[i] = plane, width*bytes
		}
	}
	return planes, strides
}

// copyOutput gives the samples of the decoded picture to the program.
//
// Parameters:
//   - out: gets the samples.
func (h *coder[P]) copyOutput(out *Picture) {
	out.Format = [4]Colorspace{chroma400: Gray, chroma420: YUV420, chroma422: YUV422, chroma444: YUV444}[h.sps.chroma]
	out.Planes, out.Strides = h.copyPlanes(true)
}

// dump writes the decoded picture to a file. The pictures in the file have the order of the display.
func (h *coder[P]) dump() error {
	file, err := os.OpenFile(h.param.DumpFile, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	planes, _ := h.copyPlanes(true)
	size := int64(len(planes[0]) + len(planes[1]) + len(planes[2]))
	at := int64(h.output.index) * size
	for _, plane := range planes {
		if _, err := file.WriteAt(plane, at); err != nil {
			file.Close()
			return err
		}
		at += int64(len(plane))
	}
	return file.Close()
}

// percent returns a part of a total in percent.
//
// Parameters:
//   - part, total: the numbers.
func percent[A, B ~int | ~int64](part A, total B) float64 {
	return float64(part) * 100 / float64(total)
}

// report reports the statistics of the video.
func (h *coder[P]) report() {
	t := &h.totals
	for _, kind := range [3]sliceType{sliceI, sliceP, sliceB} {
		if t.frames[kind] > 0 {
			h.reportFrames(kind)
		}
	}
	if h.param.BFrames != 0 && t.frames[sliceB] != 0 {
		total, text := 0, ""
		for i, n := range t.consecutiveB[:h.param.BFrames+1] {
			total += (i + 1) * n
		}
		for i, n := range t.consecutiveB[:h.param.BFrames+1] {
			text += fmt.Sprintf(" %4.1f%%", percent((i+1)*n, total))
		}
		h.logf(LogInfo, "consecutive B-frames:%s\n", text)
	}
	for _, kind := range [3]sliceType{sliceI, sliceP, sliceB} {
		if t.frames[kind] > 0 {
			h.reportTypes(kind)
		}
	}
	h.summary()
	if t.frames[0]+t.frames[1]+t.frames[2] > 0 {
		h.reportDetails()
	}
}

// reportFrames reports the size and the quality of the pictures of a type.
//
// Parameters:
//   - kind: the type.
func (h *coder[P]) reportFrames(kind sliceType) {
	t, p := &h.totals, h.param
	count, seconds := t.frames[kind], t.durations[kind]
	text := fmt.Sprintf(
		"frame %c:%-5d Avg QP:%5.2f  size:%6.0f", "PBI"[kind], count, t.quantizers[kind]/float64(count),
		float64(t.sizes[kind])/float64(count),
	)
	if p.Analysis.PSNR {
		planes := &t.psnrPlanes[kind]
		size := seconds * float64(p.Width*p.Height+2*h.chromaSamples())
		text += fmt.Sprintf(
			"  PSNR Mean Y:%5.2f U:%5.2f V:%5.2f Avg:%5.2f Global:%5.2f", planes[0]/seconds, planes[1]/seconds, planes[2]/seconds,
			t.psnr[kind]/seconds, noiseRatio(t.squaredErrors[kind], size, p.Depth),
		)
	}
	h.logf(LogInfo, "%s\n", text)
}

// reportTypes reports the types of the macroblocks in the slices of a type.
//
// Parameters:
//   - kind: the type of the slices.
func (h *coder[P]) reportTypes(kind sliceType) {
	t := &h.totals
	mbs := t.macroblocks[kind] // This is a copy.
	total := float64(t.frames[kind]) * float64(h.mb.count) / 100
	part := func(n int64) float64 { return float64(n) / total }
	raw := t.macroblocks[0][typeIPCM]+t.macroblocks[1][typeIPCM]+t.macroblocks[2][typeIPCM] != 0
	text := fmt.Sprintf(
		"I16..4%s: %4.1f%% %4.1f%% %4.1f%%", pick(raw, "..PCM", ""), part(mbs[typeI16x16]), part(mbs[typeI8x8]), part(mbs[typeI4x4]),
	)
	if raw {
		text += fmt.Sprintf(" %4.1f%%", part(mbs[typeIPCM]))
	}
	if kind == sliceI {
		h.logf(LogInfo, "mb I  %s\n", text)
		return
	}
	var sizes [blockSizes]int64
	for i, n := range t.partitions[kind] {
		if partition(i) != partDirect8x8 { // The direct blocks have their own number.
			sizes[partitionSizes[i]] += n
		}
	}
	quarter := func(n int64) float64 { return float64(n) / (total * 4) }
	halves := sizes[size16x8] + sizes[size8x16]
	if kind == sliceP {
		h.logf(
			LogInfo, "mb P  %s  P16..4: %4.1f%% %4.1f%% %4.1f%% %4.1f%% %4.1f%%    skip:%4.1f%%\n", text, quarter(sizes[size16x16]),
			quarter(halves), quarter(sizes[size8x8]), quarter(sizes[size8x4]+sizes[size4x8]), quarter(sizes[size4x4]),
			part(mbs[typePSkip]),
		)
		return
	}
	var lists [3]int64 // The numbers for list 0, list 1, and both.
	for i, n := range mbs {
		for j := range 2 {
			first, second := usesList[i][0][j], usesList[i][1][j]
			if first || second {
				lists[pick(first && second, 2, toInt(second))] += 2 * n
			}
		}
	}
	lists[0] += t.partitions[sliceB][partL08x8]
	lists[1] += t.partitions[sliceB][partL18x8]
	lists[2] += t.partitions[sliceB][partBi8x8]
	direct := mbs[typeBDirect] + (t.partitions[sliceB][partDirect8x8]+2)/4
	text += fmt.Sprintf(
		"  B16..8: %4.1f%% %4.1f%% %4.1f%%  direct:%4.1f%%  skip:%4.1f%%", quarter(sizes[size16x16]), quarter(halves),
		quarter(sizes[size8x8]), part(direct), part(mbs[typeBSkip]),
	)
	if sum := lists[0] + lists[1] + lists[2]; sum != 0 {
		text += fmt.Sprintf("  L0:%4.1f%% L1:%4.1f%% BI:%4.1f%%", percent(lists[0], sum), percent(lists[1], sum), percent(lists[2], sum))
	}
	h.logf(LogInfo, "mb B  %s\n", text)
}

// reportDetails reports how the macroblocks use the tools of the format, the quality and the bit rate.
func (h *coder[P]) reportDetails() {
	t, p := &h.totals, h.param
	sum := func(types ...macroblockType) (n int64) {
		for _, kind := range types {
			n += t.macroblocks[0][kind] + t.macroblocks[1][kind] + t.macroblocks[2][kind]
		}
		return n
	}
	intra := sum(typeI4x4, typeI8x8, typeI16x16)
	allIntra, skipped := intra+sum(typeIPCM), sum(typePSkip, typeBSkip)
	total := int64(t.frames[0]+t.frames[1]+t.frames[2]) * int64(h.mb.count)
	if p.Interlaced {
		text := ""
		if inter := total - skipped - allIntra; inter != 0 {
			text += fmt.Sprintf(" inter:%.1f%%", percent(t.fields[1], inter))
		}
		if skipped != 0 {
			text += fmt.Sprintf(" skip:%.1f%%", percent(t.fields[2], skipped))
		}
		h.logf(LogInfo, "field mbs: intra: %.1f%%%s\n", percent(t.fields[0], allIntra), text)
	}
	if h.pps.transform8x8 {
		text := ""
		if t.transform8x8[0] != 0 {
			text = fmt.Sprintf(" inter:%.1f%%", percent(t.transform8x8[1], t.transform8x8[0]))
		}
		h.logf(LogInfo, "8x8 transform intra:%.1f%%%s\n", percent(sum(typeI8x8), max(intra, 1)), text)
	}
	if count := t.frames[sliceB]; count != 0 && (p.Analysis.Direct == DirectAuto || t.directFrames[0] != 0 && t.directFrames[1] != 0) {
		h.logf(
			LogInfo, "direct mvs  spatial:%.1f%% temporal:%.1f%%\n", percent(t.directFrames[1], count), percent(t.directFrames[0], count),
		)
	}
	h.reportPatterns(allIntra, total-allIntra)
	h.reportModes()
	h.reportReferences()
	h.reportQuality()
}

// reportPatterns reports how many blocks have coefficients.
//
// Parameters:
//   - intra, inter: the numbers of macroblocks.
func (h *coder[P]) reportPatterns(intra, inter int64) {
	names, sizes, format := []string{"y"}, [3]int64{4, 1, 1}, h.sps.chroma
	switch format {
	case chroma444:
		names, sizes = []string{"y", "u", "v"}, [3]int64{4, 4, 4}
	case chroma420, chroma422:
		names = []string{"y", "uvDC", "uvAC"}
	}
	parts := func(first int, count int64) (text string) {
		for i := range names {
			text += fmt.Sprintf(" %.1f%%", percent(h.totals.patterns[first+2*i], count*sizes[i]))
		}
		return text
	}
	text := ""
	if inter != 0 {
		text = " inter:" + parts(1, inter)
	}
	h.logf(LogInfo, "coded %s intra:%s%s\n", strings.Join(names, ","), parts(0, intra), text)
}

// reportModes reports the modes of the intra predictions.
func (h *coder[P]) reportModes() {
	groups := [4]struct {
		name string
		mode func(i int) int
		size int
	}{
		{"i16 v,h,dc,p:", func(i int) int { return int(codedMode16[i]) }, 4},
		{"i8 v,h,dc,ddl,ddr,vr,hd,vl,hu:", func(i int) int { return pick(i > 8, 2, i) }, 9},
		{"i4 v,h,dc,ddl,ddr,vr,hd,vl,hu:", func(i int) int { return pick(i > 8, 2, i) }, 9},
		{"i8c dc,h,v,p:", func(i int) int { return i }, 4},
	}
	for i, g := range groups {
		var modes [9]int64
		sum := int64(0)
		for mode, n := range h.totals.modes[i] {
			if n != 0 {
				modes[g.mode(mode)] += n
				sum += n
			}
		}
		if sum == 0 || i == 3 && h.sps.chroma == chroma444 {
			continue
		}
		text := g.name
		for _, n := range modes[:g.size] {
			text += fmt.Sprintf(" %2.0f%%", percent(n, sum))
		}
		h.logf(LogInfo, "%s\n", text)
	}
}

// reportReferences reports how the slices use the weights and the reference pictures.
func (h *coder[P]) reportReferences() {
	t := &h.totals
	if count := t.frames[sliceP]; count > 0 && h.param.Analysis.WeightedP >= weightSimple {
		text := ""
		if h.sps.chroma != chroma400 {
			text = fmt.Sprintf(" UV:%.1f%%", percent(t.weightedFrames[1], count))
		}
		h.logf(LogInfo, "Weighted P-Frames: Y:%.1f%%%s\n", percent(t.weightedFrames[0], count), text)
	}
	for list := range 2 {
		for kind := range 2 {
			total, last := int64(0), 0
			uses := &t.references[kind][list]
			for i, n := range uses {
				if n != 0 {
					total += n
					last = i
				}
			}
			if last == 0 {
				continue
			}
			text := ""
			for _, n := range uses[:last+1] {
				text += fmt.Sprintf(" %4.1f%%", percent(n, total))
			}
			h.logf(LogInfo, "ref %c L%d:%s\n", "PB"[kind], list, text)
		}
	}
}

// reportQuality reports the quality and the bit rate of the video.
func (h *coder[P]) reportQuality() {
	t, p := &h.totals, h.param
	sum := func(list [3]float64) float64 { return list[sliceI] + list[sliceP] + list[sliceB] }
	seconds := sum(t.durations)
	if p.Analysis.SSIM {
		similarity := float64(float32(sum(t.ssim) / seconds))
		h.logf(LogInfo, "SSIM Mean Y:%.7f (%6.3fdb)\n", similarity, decibels(1-similarity))
	}
	text := ""
	if p.Analysis.PSNR {
		var planes [3]float64
		for i := range planes {
			planes[i] = (t.psnrPlanes[sliceI][i] + t.psnrPlanes[sliceP][i] + t.psnrPlanes[sliceB][i]) / seconds
		}
		size := seconds * float64(p.Width*p.Height+2*h.chromaSamples())
		text = fmt.Sprintf(
			"PSNR Mean Y:%6.3f U:%6.3f V:%6.3f Avg:%6.3f Global:%6.3f ", planes[0], planes[1], planes[2], sum(t.psnr)/seconds,
			noiseRatio(sum(t.squaredErrors), size, p.Depth),
		)
	}
	rate := float32(float64(t.sizes[0]+t.sizes[1]+t.sizes[2]) / seconds / 125)
	h.logf(LogInfo, "%skb/s:%.2f\n", text, rate)
}
