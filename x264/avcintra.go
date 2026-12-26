// The settings of the AVC-Intra format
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

// intraClass is a class of the AVC-Intra format.
type intraClass struct {
	number int
	sony   bool // Only the Sony variant has the class.
	chroma chromaFormat
	sizes  [2]intraSize // The pictures with a small size and with a large size.
}

// intraSize has the settings of a class for a size of the pictures.
type intraSize struct {
	pictures         [][2]int // The width and the height.
	size60, size50   int      // The size of a picture in kilobits for the rates from 60 Hz and from 50 Hz.
	chromaOffset     int
	interlaced       bool // The class also has interlaced video.
	fast             bool // The class has only the rates 50 and 60.
	luma4, chroma4   *[16]uint8
	luma8, lumaField *[64]uint8
}

// intraClasses has the classes.
var intraClasses = [...]intraClass{
	{number: 50, chroma: chroma420, sizes: [2]intraSize{
		{
			pictures: [][2]int{{960, 720}}, size60: 912, size50: 1100, chromaOffset: 4,
			luma4: &jvt4Intra, chroma4: &avci50Chroma4, luma8: &avci50Luma8,
		},
		{
			pictures: [][2]int{{1440, 1080}}, size60: 1820, size50: 2196, chromaOffset: 4, interlaced: true,
			luma4: &jvt4Intra, chroma4: &avci50Chroma4, luma8: &avci50Luma8, lumaField: &avci50FieldLuma8,
		},
	}},
	{number: 100, chroma: chroma422, sizes: [2]intraSize{
		{
			pictures: [][2]int{{1280, 720}}, size60: 1848, size50: 2224, chromaOffset: 4,
			luma4: &jvt4Intra, chroma4: &avci100Small4, luma8: &avci100Small8,
		},
		{
			pictures: [][2]int{{1920, 1080}, {2048, 1080}}, size60: 3692, size50: 4444, chromaOffset: 3, interlaced: true,
			luma4: &jvt4Intra, chroma4: &avci100Chroma4, luma8: &avci100Luma8, lumaField: &avci100FieldLuma8,
		},
	}},
	{number: 200, chroma: chroma422, sizes: [2]intraSize{
		{
			pictures: [][2]int{{1280, 720}}, size60: 3724, size50: 4472, chromaOffset: 4, fast: true,
			luma4: &jvt4Intra, chroma4: &avci100Small4, luma8: &avci100Small8,
		},
		{
			pictures: [][2]int{{1920, 1080}, {2048, 1080}}, size60: 7444, size50: 8940, chromaOffset: 3, interlaced: true,
			luma4: &jvt4Intra, chroma4: &avci100Chroma4, luma8: &avci100Luma8, lumaField: &avci100FieldLuma8,
		},
	}},
	{number: 300, sony: true, chroma: chroma422, sizes: [2]intraSize{{
		pictures: [][2]int{{3840, 2160}, {4096, 2160}}, size60: 9844, size50: 9844, chromaOffset: -4,
		luma4: &avci300Luma4, chroma4: &avci300Chroma4, luma8: &avci300Luma8,
	}}},
	{number: 480, sony: true, chroma: chroma422, sizes: [2]intraSize{{
		pictures: [][2]int{{3840, 2160}, {4096, 2160}}, size60: 15700, size50: 15700, chromaOffset: -4,
		luma4: &avci300Luma4, chroma4: &avci300Chroma4, luma8: &avci300Luma8,
	}}},
}

// pictureSize returns the size of a picture in kilobits. It returns zero if the class does not have the picture rate.
//
// Parameters:
//   - num, den: the number of pictures each second.
//   - interlaced: the video is interlaced.
func (s *intraSize) pictureSize(num, den uint32, interlaced bool) int {
	if interlaced {
		switch {
		case !s.interlaced:
			return 0
		case num == 30000 && den == 1001:
			return s.size60
		case num == 25 && den == 1:
			return s.size50
		}
		return 0
	}
	switch [2]uint32{num, den} {
	case [2]uint32{60000, 1001}:
		return s.size60
	case [2]uint32{50, 1}:
		return s.size50
	case [2]uint32{30000, 1001}, [2]uint32{24000, 1001}:
		return pick(s.fast, 0, s.size60)
	case [2]uint32{25, 1}:
		return pick(s.fast, 0, s.size50)
	}
	return 0
}

// setAVCIntra selects the settings for a class of the AVC-Intra format.
func (p *Parameters) setAVCIntra() error {
	if p.Depth != 10 {
		return p.fail("%2d-bit AVC-Intra is not widely compatible, 10-bit x264 is required to encode AVC-Intra", p.Depth)
	}
	var class *intraClass
	for i := range intraClasses {
		if intraClasses[i].number == p.AVCIntraClass {
			class = &intraClasses[i]
		}
	}
	switch {
	case class == nil:
		return p.fail("Invalid AVC-Intra class")
	case class.sony && p.AVCIntraFlavor != FlavorSony:
		return p.fail("AVC-Intra %d only supported by Sony XAVC flavor", p.AVCIntraClass)
	case p.Format.chroma() != class.chroma:
		return p.fail("Invalid colorspace for AVC-Intra %d", p.AVCIntraClass)
	}
	var size *intraSize
	large := false
	for i := range class.sizes {
		for _, picture := range class.sizes[i].pictures {
			if picture == [2]int{p.Width, p.Height} {
				size, large = &class.sizes[i], i == 1
			}
		}
	}
	if size == nil {
		return p.fail("Resolution %dx%d invalid for AVC-Intra %d", p.Width, p.Height, p.AVCIntraClass)
	}
	if !p.RepeatHeaders {
		return p.fail("Separate headers not supported in AVC-Intra mode")
	}
	num, den := reduce(p.RateNum, p.RateDen)
	bits := size.pictureSize(num, den, p.Interlaced)
	if bits == 0 {
		return p.fail(
			"FPS %d/%d%s not compatible with AVC-Intra %d", p.RateNum, p.RateDen, pick(p.Interlaced, "i", "p"), p.AVCIntraClass,
		)
	}

	p.KeyframeMax = 1
	p.useIntraOnly()
	p.Bluray, p.VariableRate, p.Delimiters, p.HRD = false, false, true, HRDNone
	p.Deblock, p.Stitchable, p.PictureStructure = false, true, false
	p.CABAC = class.number == 50
	p.Analysis.Transform8x8, p.Analysis.Intra, p.Analysis.ChromaOffset = true, PartitionI8x8, size.chromaOffset
	r, u := &p.Rate, &p.Usability
	r.BufferSize = bits
	r.BufferRate = int(uint32(bits) * num / den)
	r.Bitrate, r.Method, r.BufferStart, r.Filler = r.BufferRate, RateAverage, 1, true
	p.Matrix = MatrixCustom
	p.Matrices4[0], p.Matrices4[2] = *size.luma4, *size.chroma4
	p.Matrices8[0] = *size.luma8
	if p.Interlaced {
		p.Matrices8[0] = *size.lumaField
	}
	if p.AVCIntraFlavor == FlavorSony {
		p.Slices = 8
		if p.SlicedThreads {
			p.Threads = p.Slices
		}
	} else {
		// The format needs ten slices with the same number of macroblocks.
		p.SliceMaxMacroblocks, p.SliceMaxSize = ((p.Width+15)/16)*((p.Height+15)/16)/10, 0
		if p.SlicedThreads {
			if large {
				p.Threads = min(2, p.Threads)
			} else {
				p.Threads = pick(p.Threads >= 5, 5, 1)
			}
		}
		// Some programs cannot read negative quantizers.
		r.QuantizerMin = max(r.QuantizerMin, p.quantizerOffset()+1)
	}
	u.ChromaLocation = 0
	u.SampleWidth, u.SampleHeight = 1, 1
	if class.number == 50 {
		u.SampleWidth, u.SampleHeight = 4, 3
	}
	return nil
}
