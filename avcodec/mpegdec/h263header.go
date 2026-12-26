// Headers of H.263 pictures
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2001 Juan J. Sierralta P
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ituh263dec.c, libavcodec/flvdec.c and libavcodec/intelh263dec.c in FFmpeg 9.1.

package mpegdec

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	parser "github.com/avsuite-go/ffmpeg/avcodec/h263"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the codes for the size of a picture that select a different header.
const (
	sizeCustom   = 6
	sizeExtended = 7
)

// These are the usual values for the sizes that have a code.
var (
	usualAspect = avutil.Rational{Num: 12, Den: 11}
	usualRate   = avutil.Rational{Num: 30000, Den: 1001}
)

// errHeader tells that the header of a picture is damaged.
var errHeader = picture.Invalid("picture header")

// readHeader implements [format].
func (d *h263) readHeader() error {
	r := &d.r
	start := r.Bits(22 - 8)
	for left := r.Left(); left > 24; left -= 8 {
		if start = (start<<8 | r.Bits(8)) & 0x3FFFFF; start == 0x20 {
			break
		}
	}
	if start != 0x20 {
		return errHeader
	}
	// The header has the low bits of the number of the picture.
	number := int(r.Bits(8))
	number -= (number - d.number&255 + 128) &^ 255
	d.number = d.number&^255 + number
	if r.Bits(2) != 2 {
		return errHeader
	}
	r.Skip(3) // These flags are for the display.

	var err error
	if size := int(r.Bits(3)); size < sizeCustom {
		err = d.readFirstHeader(size)
	} else {
		err = d.readPlusHeader()
	}
	if err != nil {
		return err
	}
	if avutil.CheckImageSize(d.width, d.height) != nil || d.width*d.height/256/8 > r.Left() {
		return errHeader
	}
	d.setGroupRows()
	if d.bothFrames != 0 {
		r.Skip(3)
		if d.hasCustomClock {
			r.Skip(2)
		}
		r.Skip(2)
	}
	d.setTimes()
	if !skipExtra(r) {
		return errHeader
	}
	if d.hasSlices {
		// The first slice always starts at the first macroblock.
		if !r.Flag() {
			return errHeader
		}
		d.readPosition()
		if !r.Flag() {
			return errHeader
		}
	}
	if d.picture == avutil.PictureB {
		d.lowDelay = false
	}
	if d.lumaMeans = &eights; d.advancedIntra {
		d.lumaMeans = &mpegtables.DoubledScales
	}
	d.chromaMeans = d.lumaMeans
	// The first picture of some streams has data that is not known.
	const unknown = 85 + 13*3*16 + 50
	if d.picture == avutil.PictureI && d.Tag() == "ZYGO" && r.Left() >= unknown {
		r.Skip(unknown)
	}
	return nil
}

// readFirstHeader reads the remaining part of the header of the first version of H.263.
//
// Parameters:
//   - size: the code of the size.
func (d *h263) readFirstHeader(size int) error {
	width, height := parser.Size(size)
	if width == 0 {
		return errHeader
	}
	if err := d.readModes(); err != nil {
		return err
	}
	d.quantizer = int(d.r.Bits(5))
	d.r.Skip(1)
	d.width, d.height = width, height
	d.Stream.SampleAspect, d.Stream.FrameRate = usualAspect, usualRate
	return nil
}

// readModes reads the type and the modes of a picture of the first version of H.263.
func (d *h263) readModes() error {
	r := &d.r
	d.picture = avutil.PictureI
	if r.Flag() {
		d.picture = avutil.PictureP
	}
	d.hasLongVectors = r.Flag()
	if r.Flag() {
		return picture.Unsupported("arithmetic codes")
	}
	d.overlaps = r.Flag()
	d.bothFrames = int(r.Bit())
	return nil
}

// readPlusHeader reads the remaining part of the header of H.263+.
func (d *h263) readPlusHeader() error {
	r := &d.r
	update := r.Bits(3)
	if update > 1 {
		return errHeader
	}
	size := 0
	if update == 1 {
		size = int(r.Bits(3))
		d.hasCustomClock, d.hasFreeVectors = r.Flag(), r.Flag()
		r.Skip(1) // Arithmetic codes
		d.overlaps, d.advancedIntra, d.filters, d.hasSlices = r.Flag(), r.Flag(), r.Flag(), r.Flag()
		r.Skip(2) // Selection of the reference, and independent segments
		d.alternatesInter, d.modifiesQuantizer = r.Flag(), r.Flag()
		if d.modifiesQuantizer {
			d.chromaQuantizers = &mpegtables.ModifiedChromaScales
		}
		r.Skip(4)
	}
	switch r.Bits(3) {
	case 0, 7:
		d.picture = avutil.PictureI
	case 1:
		d.picture = avutil.PictureP
	case 2:
		d.picture, d.bothFrames = avutil.PictureP, bothFramesImproved
	case 3:
		d.picture = avutil.PictureB
	default:
		return errHeader
	}
	r.Skip(2)
	d.roundsDown = r.Flag()
	r.Skip(4)
	if update == 1 {
		if err := d.readPlusSize(size); err != nil {
			return err
		}
	}
	if d.hasCustomClock {
		r.Skip(2)
	}
	if update == 1 {
		if d.hasFreeVectors && !r.Flag() {
			r.Skip(1)
		}
		if d.hasSlices {
			r.Skip(2)
		}
		if d.picture == avutil.PictureB {
			r.Skip(8) // The numbers of the layers
		}
	}
	d.quantizer = int(r.Bits(5))
	return nil
}

// readPlusSize reads the size and the frame rate in the header of H.263+.
//
// Parameters:
//   - size: the code of the size.
func (d *h263) readPlusSize(size int) error {
	r, aspect := &d.r, usualAspect
	width, height := parser.Size(size)
	if size == sizeCustom {
		code := int(r.Bits(4))
		width = 4 * (int(r.Bits(9)) + 1)
		r.Skip(1)
		height = 4 * int(r.Bits(9))
		aspect = readCodedAspect(r, code)
	}
	if d.isHalfWide {
		aspect.Den *= 2
	}
	d.Stream.SampleAspect = aspect
	if width == 0 || height == 0 {
		return errHeader
	}
	d.width, d.height = width, height
	d.Stream.FrameRate = usualRate
	if d.hasCustomClock {
		den := 1000 + int(r.Bit())
		if den *= int(r.Bits(7)); den == 0 {
			return errHeader
		}
		d.Stream.FrameRate, _ = avutil.Reduce(1800000, int64(den), math.MaxInt32)
	}
	return nil
}

// readCodedAspect returns the aspect ratio of a pixel for a code. One code is for numbers that come after it.
//
// Parameters:
//   - r: the bitstream after the code.
//   - code: the code.
func readCodedAspect(r *bitio.Reader, code int) avutil.Rational {
	if code == 15 {
		num := int(r.Bits(8))
		return avutil.Rational{Num: num, Den: int(r.Bits(8))}
	}
	return parser.Aspect(code)
}

// skipExtra skips the additional bytes of a header. The result is false if the data ends there.
//
// Parameters:
//   - r: the bitstream.
func skipExtra(r *bitio.Reader) bool {
	for r.Left() > 0 {
		if !r.Flag() {
			return true
		}
		r.Skip(8)
	}
	return false
}

// setGroupRows calculates the number of macroblock rows in a group.
func (d *h263) setGroupRows() {
	switch {
	case d.height <= 400:
		d.groupRows = 1
	case d.height <= 800:
		d.groupRows = 2
	default:
		d.groupRows = 4
	}
}

// setTimes calculates the distances between the pictures.
func (d *h263) setTimes() {
	if d.picture != avutil.PictureB {
		d.distance = (d.number - d.lastTime) & 0xFFFF
		d.lastTime = d.number
		return
	}
	d.position = (d.distance - (d.lastTime - d.number)) & 0xFFFF
	if d.position == 0 || d.position >= d.distance {
		d.distance, d.position = 2, 1
	}
}

// flash is the decoder for the H.263 of Flash video.
type flash struct{ h263 }

// openFlash returns a decoder for Flash video.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openFlash(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := new(flash)
	d.initializeH263(stream, d)
	return d, nil
}

// flashSizes has the size of a picture for each code from 2.
var flashSizes = [5][2]int{{352, 288}, {176, 144}, {128, 96}, {320, 240}, {160, 120}}

// readHeader implements [format].
func (d *flash) readHeader() error {
	r := &d.r
	if r.Bits(17) != 1 {
		return errHeader
	}
	switch r.Bits(5) {
	case 0:
		d.readEscape = readEscape
	case 1:
		d.readEscape = readFlashEscape
	default:
		return errHeader
	}
	d.number = int(r.Bits(8))
	var width, height int
	switch code := int(r.Bits(3)); code {
	case 0:
		width, height = int(r.Bits(8)), int(r.Bits(8))
	case 1:
		width, height = int(r.Bits(16)), int(r.Bits(16))
	case 7:
	default:
		width, height = flashSizes[code-2][0], flashSizes[code-2][1]
	}
	if err := d.setSize(width, height); err != nil {
		return err
	}
	kind := r.Bits(2)
	if d.picture = avutil.PictureP; kind == 0 {
		d.picture = avutil.PictureI
	}
	d.isDroppable = kind > 1
	r.Skip(1)
	d.quantizer = int(r.Bits(5))
	if !skipExtra(r) {
		return errHeader
	}
	if d.isHalfWide {
		d.Stream.SampleAspect = avutil.Rational{Num: 1, Den: 2}
	}
	return nil
}

// readFlashEscape is [readEscape] for Flash video.
//
// Parameters: refer to [readEscape].
func readFlashEscape(r *bitio.Reader) (run, level int) {
	size := 7
	if r.Flag() {
		size = 11
	}
	run = escapedRun(r.Bits(7))
	return run, int(r.Signed(size))
}

// intel is the decoder for the H.263 of Intel.
type intel struct{ h263 }

// openIntel returns a decoder for the H.263 of Intel.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openIntel(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := new(intel)
	d.initializeH263(stream, d)
	return d, nil
}

// readHeader implements [format].
func (d *intel) readHeader() error {
	r := &d.r
	if r.Left() == 64 {
		return errNotCoded
	}
	if r.Bits(22) != 0x20 {
		return errHeader
	}
	d.number = int(r.Bits(8))
	if r.Bits(2) != 2 {
		return errHeader
	}
	r.Skip(3) // These flags are for the display.
	size := int(r.Bits(3))
	if size == 0 || size == sizeCustom {
		return errHeader
	}
	if err := d.readModes(); err != nil {
		return err
	}
	if size != sizeExtended {
		d.width, d.height = parser.Size(size)
		d.Stream.SampleAspect = usualAspect
	} else {
		if size = int(r.Bits(3)); size == 0 || size == sizeExtended {
			return errHeader
		}
		r.Skip(2)
		d.filters = r.Flag()
		r.Skip(1)
		if r.Flag() {
			d.bothFrames = bothFramesIntel
		}
		r.Skip(5 + 5)
	}
	if size == sizeCustom {
		code := int(r.Bits(4))
		r.Skip(9 + 1 + 9) // The size for the display. The size of the picture is that of the container.
		d.Stream.SampleAspect = readCodedAspect(r, code)
	}
	d.quantizer = int(r.Bits(5))
	r.Skip(1)
	if d.bothFrames != 0 {
		r.Skip(3 + 2)
	}
	if !skipExtra(r) {
		return errHeader
	}
	d.setGroupRows()
	return nil
}
