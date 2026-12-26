// selection of the steps of a conversion
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/utils.c in FFmpeg 9.1.

package swscale

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// side describes the source or the output of a conversion.
type side struct {
	pixels        avutil.PixelFormat
	width, height int
	full          bool // The values use the full range.
	matrix        matrix
	chroma        ChromaPosition
}

// job is a conversion that [builder] divides into steps.
type job struct {
	src, dst side
	adjust   adjustment
	options  Options
}

// stage is a step and its output.
type stage struct {
	step
	dst           avutil.PixelFormat
	width, height int
}

// builder collects the steps of a conversion.
type builder struct {
	stages  []stage
	workers int
}

// ErrUnsupported is the error for a conversion that is not possible.
var ErrUnsupported = errors.New("swscale: the conversion is not possible")

// add adds a step.
//
// Parameters:
//   - s: the step.
//   - f: the output format.
//   - width, height: the size of the output.
func (b *builder) add(s step, f avutil.PixelFormat, width, height int) {
	b.stages = append(b.stages, stage{s, f, width, height})
}

// legacyFormats gives the usual format for the old formats that always have the full range.
var legacyFormats = map[avutil.PixelFormat]avutil.PixelFormat{
	avutil.PixelFormatYUVJ420P: avutil.PixelFormatYUV420P, avutil.PixelFormatYUVJ411P: avutil.PixelFormatYUV411P,
	avutil.PixelFormatYUVJ422P: avutil.PixelFormatYUV422P, avutil.PixelFormatYUVJ444P: avutil.PixelFormatYUV444P,
	avutil.PixelFormatYUVJ440P: avutil.PixelFormatYUV440P,
}

// fullRangeGray has the gray formats that have the full range if the caller does not say something different.
var fullRangeGray = formatSet("gray ya8 gray9+ gray10+ gray12+ gray14+ gray16+ ya16+")

// alphaFormats gives the format with alpha for the formats that have an unused byte.
var alphaFormats = map[avutil.PixelFormat]avutil.PixelFormat{
	avutil.PixelFormat0BGR: avutil.PixelFormatABGR, avutil.PixelFormatBGR0: avutil.PixelFormatBGRA,
	avutil.PixelFormat0RGB: avutil.PixelFormatARGB, avutil.PixelFormatRGB0: avutil.PixelFormatRGBA,
}

// xyzFormats gives the RGB format that has the same layout as an XYZ format.
var xyzFormats = map[avutil.PixelFormat]avutil.PixelFormat{
	avutil.PixelFormatXYZ12BE: avutil.PixelFormatRGB48BE, avutil.PixelFormatXYZ12LE: avutil.PixelFormatRGB48LE,
}

// replace changes a format if the map contains it, and tells if it did.
func replace(f *avutil.PixelFormat, formats map[avutil.PixelFormat]avutil.PixelFormat) bool {
	other, ok := formats[*f]
	if ok {
		*f = other
	}
	return ok
}

// between makes the side for a picture between two steps.
//
// Parameters:
//   - f: the format.
//   - width, height: the size.
func between(f avutil.PixelFormat, width, height int) side {
	auto := ChromaPosition{AutoChromaPosition, AutoChromaPosition}
	return side{f, width, height, fullRangeGray[f], defaultMatrix, auto}
}

// sub makes the options for a part of a conversion. Only the flags and the parameters stay the same.
func (o Options) sub() Options {
	sub := DefaultOptions()
	sub.Flags, sub.Parameters = o.Flags, o.Parameters
	return sub
}

// carriesYUV tells if the range and the matrix have a meaning for a format.
func (f format) carriesYUV() bool { return f.isYUV() || f.isGray() }

// build adds the steps of a conversion.
//
// Parameters:
//   - j: the conversion.
func (b *builder) build(j job) error {
	for _, s := range []*side{&j.src, &j.dst} {
		if replace(&s.pixels, legacyFormats) {
			s.full = true
		}
	}
	original := j
	srcUnused, dstUnused := replace(&j.src.pixels, alphaFormats), replace(&j.dst.pixels, alphaFormats)
	srcXYZ, dstXYZ := replace(&j.src.pixels, xyzFormats), replace(&j.dst.pixels, xyzFormats)
	src, dst := describe(j.src.pixels), describe(j.dst.pixels)
	j.src.full = j.src.full && src.carriesYUV()
	j.dst.full = j.dst.full && dst.carriesYUV()
	sameSize := j.src.width == j.dst.width && j.src.height == j.dst.height
	if srcUnused {
		j.options.AlphaBlend = AlphaIgnore
	}
	if !(sameSize && src.differsInOrder(dst)) {
		if !SupportsInput(src.PixelFormat) || !SupportsOutput(dst.PixelFormat) {
			return fmt.Errorf("%w: from %v to %v", ErrUnsupported, original.src.pixels, original.dst.pixels)
		}
	}
	s, err := newSetup(&j, src, dst)
	if err != nil {
		return err
	}
	if done, err := b.divide(j, s, sameSize); done || err != nil {
		return err
	}

	if srcUnused && !dstUnused && dst.hasAlpha() {
		b.add(opaqueStep(src.Component[3].Offset), src.PixelFormat, j.src.width, j.src.height)
	}
	if srcXYZ && !(dstXYZ && sameSize) {
		b.add(xyzStep(xyzToRGB(), src.isBigEndian()), src.PixelFormat, j.src.width, j.src.height)
	}
	if converter := j.unscaled(s, sameSize); converter != nil {
		b.add(converter, dst.PixelFormat, j.dst.width, j.dst.height)
	} else if err := b.scale(j, s); err != nil {
		return err
	}
	if dstXYZ && !(srcXYZ && sameSize) {
		b.add(xyzStep(rgbToXYZ(), dst.isBigEndian()), dst.PixelFormat, j.dst.width, j.dst.height)
	}
	return nil
}

// divide makes more than one conversion from a job, if one conversion cannot do it.
//
// Parameters:
//   - j: the job.
//   - s: the decisions for one conversion.
//   - sameSize: true if the source and the output have the same size.
//
// The function returns true if it added all steps.
func (b *builder) divide(j job, s *scalerSetup, sameSize bool) (bool, error) {
	src, dst := s.src, s.dst
	options := j.options.sub()
	const linear = avutil.PixelFormatRGBA64LE
	if j.options.Gamma && !sameSize && (src.PixelFormat != linear || dst.PixelFormat != linear) {
		in, out := between(linear, j.src.width, j.src.height), between(linear, j.dst.width, j.dst.height)
		first := job{j.src, in, j.adjust, options}
		first.dst.matrix = j.dst.matrix
		if err := b.build(first); err != nil {
			return true, err
		}
		b.add(gammaStep(1/2.2), linear, in.width, in.height)
		if err := b.build(job{in, out, noAdjustment, options}); err != nil {
			return true, err
		}
		b.add(gammaStep(2.2), linear, out.width, out.height)
		if dst.PixelFormat == linear {
			return true, nil
		}
		last := j.dst
		last.matrix, last.full = defaultMatrix, fullRangeGray[last.pixels]
		return true, b.build(job{out, last, noAdjustment, options})
	}
	unscaled := j.keepsPositions(src, dst, sameSize)
	if src.isBayer() {
		if unscaled && (dst.PixelFormat == avutil.PixelFormatRGB24 || dst.PixelFormat == avutil.PixelFormatYUV420P ||
			dst.PixelFormat == avutil.PixelFormatRGB48LE) {
			return false, nil
		}
		f := avutil.PixelFormatRGB24
		if src.PaddedBitsPerPixel() > 8 {
			f = avutil.PixelFormatRGB48LE
		}
		middle := between(f, j.src.width, j.src.height)
		first := job{j.src, middle, j.adjust, options}
		first.dst.matrix = j.dst.matrix
		first.src.chroma = middle.chroma
		if err := b.build(first); err != nil {
			return true, err
		}
		last := j.dst
		last.matrix, last.full = defaultMatrix, fullRangeGray[last.pixels]
		return true, b.build(job{middle, last, noAdjustment, options})
	}
	if src.hasAlpha() && !dst.hasAlpha() && j.options.AlphaBlend != AlphaIgnore {
		f, ok := src.withoutAlpha()
		if ok && (!unscaled || dst.PixelFormat != f || j.src.full != j.dst.full) {
			middle := between(f, j.src.width, j.src.height)
			blend := options
			blend.AlphaBlend = j.options.AlphaBlend
			first := j.src
			first.full, first.matrix, first.chroma = fullRangeGray[first.pixels], defaultMatrix, middle.chroma
			if err := b.build(job{first, middle, noAdjustment, blend}); err != nil {
				return true, err
			}
			middle.full, middle.matrix, middle.chroma = j.src.full, j.src.matrix, j.src.chroma
			return true, b.build(job{middle, j.dst, j.adjust, options})
		}
	}
	if src.carriesYUV() && dst.carriesYUV() && j.src.matrix != j.dst.matrix {
		return true, b.convertMatrix(j, src, dst)
	}
	return false, nil
}

// convertMatrix changes the matrix of YUV with an RGB picture between two steps.
//
// Parameters:
//   - j: the job.
//   - src, dst: the formats.
func (b *builder) convertMatrix(j job, src, dst format) error {
	alpha := src.hasAlpha() && dst.hasAlpha()
	deep := dst.is9To14Bit() || dst.is16Bit()
	f := map[[2]bool]avutil.PixelFormat{
		{false, false}: avutil.PixelFormatBGR24, {false, true}: avutil.PixelFormatBGRA,
		{true, false}: avutil.PixelFormatBGR48LE, {true, true}: avutil.PixelFormatBGRA64LE,
	}[[2]bool{deep, alpha}]
	width, height := j.src.width, j.src.height
	if width*height > j.dst.width*j.dst.height {
		width, height = j.dst.width, j.dst.height
	}
	middle := between(f, width, height)
	options := j.options.sub()
	blend := options
	blend.AlphaBlend = j.options.AlphaBlend
	first := job{j.src, middle, j.adjust, blend}
	first.dst.matrix = j.dst.matrix
	if err := b.build(first); err != nil {
		return err
	}
	last := job{middle, j.dst, noAdjustment, options}
	last.src.matrix = j.src.matrix
	return b.build(last)
}

// divideSize changes the size in two steps.
//
// Parameters:
//   - j: the job.
//   - src: the source format.
func (b *builder) divideSize(j job, src format) error {
	if j.src.width*j.src.height <= 4*j.dst.width*j.dst.height {
		return fmt.Errorf("%w: %v", ErrUnsupported, errFilterTooLarge)
	}
	mean := func(a, b int) int { return int(math.Sqrt(float64(a * b))) }
	f := avutil.PixelFormatYUV420P
	if src.hasAlpha() {
		f = avutil.PixelFormatYUVA420P
	}
	middle := between(f, mean(j.src.width, j.dst.width), mean(j.src.height, j.dst.height))
	first := job{j.src, middle, j.adjust, j.options.sub()}
	first.dst.matrix, first.dst.full = j.dst.matrix, j.dst.full
	if err := b.build(first); err != nil {
		return err
	}
	last := j.dst
	last.matrix, last.full = defaultMatrix, fullRangeGray[last.pixels]
	return b.build(job{middle, last, noAdjustment, j.options.sub()})
}

// centerOffset returns the distance between the center of a chroma sample and the center of the luma samples that it
// covers.
//
// Parameters:
//   - shift: the base-2 logarithm of the subsampling.
//   - position: the chroma position.
func centerOffset(shift, position int) int { return (localPosition(shift, position) - 128) << shift }

// localPosition converts a chroma position to 1/256 of a chroma sample.
//
// Parameters: refer to [centerOffset].
func localPosition(shift, position int) int {
	if position == -1 || position <= AutoChromaPosition {
		position = 128<<shift - 128
	}
	return (position + 128) >> shift
}

// keepsPositions tells if the source and the output have the same size and the same chroma positions, and if there is no
// additional filter.
//
// Parameters:
//   - src, dst: the formats.
//   - sameSize: true if the sizes are equal.
func (j *job) keepsPositions(src, dst format, sameSize bool) bool {
	if len(j.options.LumaFilter) > 1 {
		return false
	}
	if !sameSize || src.isGray() {
		return sameSize
	}
	moves := func(srcShift, dstShift, srcPosition, dstPosition int) bool {
		return dstShift != 0 && centerOffset(srcShift, srcPosition) != centerOffset(dstShift, dstPosition)
	}
	return !moves(src.ChromaShiftX, dst.ChromaShiftX, j.src.chroma.X, j.dst.chroma.X) &&
		!moves(src.ChromaShiftY, dst.ChromaShiftY, j.src.chroma.Y, j.dst.chroma.Y)
}

var (
	// fullChromaFormats has the packed RGB formats that can have different chroma for each pixel.
	fullChromaFormats = formatSet(`rgba64+ bgra64+ rgb48+ bgr48+ rgba argb bgra abgr rgb24 bgr24 bgr4_byte rgb4_byte
		bgr8 rgb8 x2rgb10le x2bgr10le`)
	// lowColorFormats has the formats that need a dither method for full chroma.
	lowColorFormats = formatSet("bgr4_byte rgb4_byte bgr8 rgb8")
	// noHalfChroma has the RGB formats for which the reader cannot join two pixels.
	noHalfChroma = formatSet(`rgb8 bgr8 rgb4 bgr4 rgb4_byte bgr4_byte gbrp9+ gbrp10+ gbrp10msb+ gbrap10+ gbrp12+
		gbrp12msb+ gbrap12+ gbrap14+ gbrp14+ gbrp16+ gbrap16+ gbrpf32+ gbrapf32+ gbrpf16+ gbrapf16+`)
)

// selectAlgorithm makes sure that the flags contain one algorithm.
//
// Parameters:
//   - srcWidth, dstWidth: the widths.
func (o *Options) selectAlgorithm(srcWidth, dstWidth int) error {
	switch selected := o.Flags & algorithms; {
	case selected == 0:
		o.Flags |= Bicubic
	case selected&(selected-1) != 0:
		return errors.New("swscale: the flags contain more than one algorithm")
	case selected == FastBilinear && (srcWidth < 8 || dstWidth <= 8 || srcWidth >= 65536):
		o.Flags ^= FastBilinear | Bilinear
	}
	return nil
}

// selectChroma decides if each RGB pixel has its own chroma. It also selects the dither method.
//
// Parameters:
//   - src, dst: the formats.
//   - width: the width of the output.
func (o *Options) selectChroma(src, dst format, width int) {
	if dst.isAnyRGB() && (width&1 != 0 || src.ChromaShiftX == 0 && src.ChromaShiftY == 0 &&
		o.Dither != DitherBayer && o.Flags&FastBilinear == 0) {
		o.Flags |= FullChromaInt
	}
	if o.Dither == DitherAuto && o.Flags&ErrorDiffusion != 0 {
		o.Dither = DitherErrorDiffusion
	}
	if lowColorFormats[dst.PixelFormat] {
		if o.Dither == DitherAuto {
			o.Dither = DitherErrorDiffusion
			if o.Flags&FullChromaInt == 0 {
				o.Dither = DitherBayer
			}
		}
		if o.Dither != DitherBayer {
			o.Flags |= FullChromaInt
		} else if o.Flags&FullChromaInt != 0 {
			o.Dither = DitherErrorDiffusion
		}
	}
	if dst.isPlanarRGB() {
		o.Flags |= FullChromaInt
	} else if dst.isAnyRGB() && !fullChromaFormats[dst.PixelFormat] {
		o.Flags &^= FullChromaInt
	}
}

// newSetup makes the decisions that do not need the filters. It also changes the options of the job.
//
// Parameters:
//   - j: the job.
//   - src, dst: the formats.
func newSetup(j *job, src, dst format) (*scalerSetup, error) {
	o := &j.options
	if j.src.width < 1 || j.src.height < 1 || j.dst.width < 1 || j.dst.height < 1 {
		return nil, fmt.Errorf("swscale: the size is not valid: %dx%d to %dx%d", j.src.width, j.src.height, j.dst.width, j.dst.height)
	}
	if err := o.selectAlgorithm(j.src.width, j.dst.width); err != nil {
		return nil, err
	}
	o.selectChroma(src, dst, j.dst.width)
	s := &scalerSetup{
		src: src, dst: dst, srcWidth: j.src.width, srcHeight: j.src.height, dstWidth: j.dst.width, dstHeight: j.dst.height,
		srcShiftX: src.ChromaShiftX, srcShiftY: src.ChromaShiftY,
		dstShiftX: dst.ChromaShiftX, dstShiftY: dst.ChromaShiftY,
		srcBits: max(src.depth(), 8), dstBits: max(dst.depth(), 8),
		alpha: src.hasAlpha() && dst.hasAlpha(), fullChroma: o.Flags&FullChromaInt != 0, dither: o.Dither,
		fast: o.Flags&FastBilinear != 0, clearErrors: o.Flags&BitExact != 0,
	}
	if dst.isAnyRGB() && !s.fullChroma {
		s.dstShiftX = 1
	}
	s.srcShiftY += int(o.Flags & chromaDropMask >> chromaDropShift)
	if src.isAnyRGB() && s.srcWidth&1 == 0 && o.Flags&FullChromaInput == 0 && !noHalfChroma[src.PixelFormat] &&
		(s.dstWidth>>s.dstShiftX <= s.srcWidth>>1 || s.fast) {
		s.srcShiftX = 1
	}
	if src.isAnyRGB() || src.isPalette() || src.isFloat() {
		s.srcBits = 16
	}
	s.chromaSrcWidth, s.chromaDstWidth = ceilShift(s.srcWidth, s.srcShiftX), ceilShift(s.dstWidth, s.dstShiftX)
	s.fast = s.fast && s.srcBits == 8 && s.dstBits <= 14
	return s, nil
}

// scale adds a step with a [scaler].
//
// Parameters:
//   - j: the job.
//   - s: the decisions.
func (b *builder) scale(j job, s *scalerSetup) error {
	s.toYUV = newRGBToYUV(j.dst.matrix)
	if s.dst.isRGB() {
		s.toRGB = newYUVToRGB(j.src.matrix, j.src.full, j.adjust, s.dst, !s.src.hasAlpha())
	}
	if j.src.full != j.dst.full && !s.dst.isAnyRGB() && s.dstBits < 32 {
		s.lumaRange, s.chromaRange = newRangeChange(j.dst.full, 235, s.dstBits), newRangeChange(j.dst.full, 240, s.dstBits)
	}
	err := s.makeFilters(&j)
	if errors.Is(err, errFilterTooLarge) {
		return b.divideSize(j, s.src)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	b.add(newScalerStep(*s, b.workers), s.dst.PixelFormat, s.dstWidth, s.dstHeight)
	return nil
}

// makeFilters calculates the four filter banks.
//
// Parameters:
//   - j: the job.
func (s *scalerSetup) makeFilters(j *job) error {
	o := &j.options
	luma, chroma := o.Flags&algorithms, o.Flags&algorithms
	if luma == Bicublin {
		luma, chroma = Bicubic, Bilinear
	}
	if o.Chroma == AlgorithmAuto {
		chroma = o.Luma.flag(chroma)
	} else {
		chroma = o.Chroma.flag(chroma)
	}
	luma = o.Luma.flag(luma)
	accurate := o.Flags&AccurateRounding != 0
	center := localPosition(0, 0)
	bank := func(g *geometry, isChroma bool, source, target, unity, from, to int) error {
		step := (int64(source)<<16 + int64(target>>1)) / int64(target)
		if step < 10 || step > math.MaxInt32 {
			return errors.New("the ratio of the sizes is too large")
		}
		algorithm, blur := luma, o.LumaFilter
		if isChroma {
			algorithm, blur = chroma, nil
		}
		filter, err := newFilterBank(axis{source, target, step, unity, from, to, algorithm, o.Parameters, accurate, blur})
		if isChroma {
			g.chroma, g.chromaStep = filter, int(step)
		} else {
			g.luma, g.lumaStep = filter, int(step)
		}
		return err
	}
	srcRows, dstRows := ceilShift(s.srcHeight, s.srcShiftY), ceilShift(s.dstHeight, s.dstShiftY)
	const horizontalUnity, verticalUnity = 1 << 14, 1 << 12
	return errors.Join(
		bank(&s.horizontal, false, s.srcWidth, s.dstWidth, horizontalUnity, center, center),
		bank(&s.horizontal, true, s.chromaSrcWidth, s.chromaDstWidth, horizontalUnity,
			localPosition(s.srcShiftX, j.src.chroma.X), localPosition(s.dstShiftX, j.dst.chroma.X)),
		bank(&s.vertical, false, s.srcHeight, s.dstHeight, verticalUnity, center, center),
		bank(&s.vertical, true, srcRows, dstRows, verticalUnity,
			localPosition(s.srcShiftY, j.src.chroma.Y), localPosition(s.dstShiftY, j.dst.chroma.Y)),
	)
}
