// Encoders for MPEG-1 and MPEG-2 video
//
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

// Ported to Go from libavcodec/mpeg12enc.c in FFmpeg 9.1.

package mpegenc

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sync"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/mpegvideo"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// mpeg12Names has the options that only the encoders for MPEG-1 and MPEG-2 have.
var mpeg12Names = append(slices.Clone(optionNames),
	"profile", "level", "gop_timecode", "drop_frame_timecode", "scan_offset", "timecode_frame_start")

// mpeg2Names has the options that only the encoder for MPEG-2 has.
var mpeg2Names = append(slices.Clone(mpeg12Names),
	"intra_dc_precision", "intra_vlc", "non_linear_quant", "alternate_scan", "a53cc", "seq_disp_ext", "video_format")

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "mpeg1video", LongName: "MPEG-1 video", ID: avcodec.MPEG1Video, Type: avcodec.Video, Options: mpeg12Names,
		},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P}, FrameRates: mpegvideo.FrameRates[1:14],
			Ranges: []avutil.ColorRange{avutil.RangeLimited}, Location: avutil.ChromaCenter,
		},
		New: func(p *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) { return newMPEG12(p, o, false) },
	})
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "mpeg2video", LongName: "MPEG-2 video", ID: avcodec.MPEG2Video, Type: avcodec.Video, Options: mpeg2Names,
		},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P}, FrameRates: mpeg2FrameRates(),
			Ranges: []avutil.ColorRange{avutil.RangeLimited}, Location: avutil.ChromaLeft, Location422: avutil.ChromaTopleft,
		},
		New: func(p *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) { return newMPEG12(p, o, true) },
	})
}

// mpeg2FrameRates returns the frame rates that programs select from for MPEG-2. The format has more frame rates.
func mpeg2FrameRates() (rates []avutil.Rational) {
	for _, rate := range []int{
		1, 2, 3, 4, 5, 6, 8, 9, 10, 12, 15, 16, 18, 20, 24, 25, 30, 32, 36, 40, 45, 48, 50, 60, 72, 75, 80, 90, 96, 100, 120, 150,
		180, 200, 240,
	} {
		rates = append(rates, avutil.Rational{Num: rate, Den: 1})
	}
	for _, rate := range []int{
		750, 800, 960, 1000, 1200, 1250, 1500, 1600, 1875, 2000, 2400, 2500, 3000, 3750, 4000, 4800, 5000, 6000, 7500, 8000,
		10000, 12000, 15000, 20000, 24000, 30000, 60000,
	} {
		rates = append(rates, avutil.Rational{Num: rate, Den: 1001})
	}
	return rates
}

// These are the start codes.
const (
	startPicture   = 0x100
	startSlice     = 0x101 // The code for the first row. The other rows have the subsequent codes.
	startUserData  = 0x1B2
	startSequence  = 0x1B3
	startExtension = 0x1B5
	startGroup     = 0x1B8

	lastSliceRow = 174 // The last row that has a start code in MPEG-1.
)

// These are the profiles of MPEG-2.
const (
	profile422  = 0
	profileHigh = 1
	profileMain = 4
)

// unspecifiedFormat is the value of the option "video_format" if the type of the video signal is not known.
const unspecifiedFormat = 5

// mpeg12 is the [format] of MPEG-1 and MPEG-2.
type mpeg12 struct {
	plainFormat
	isMPEG2          bool
	rate             int             // The code for the frame rate.
	rateFactor       avutil.Rational // The factor for the frame rate.
	timecode         *avutil.Timecode
	group            int  // The number of the first picture in the group.
	framesOnly       bool // The macroblocks do not use the fields.
	reservesOffsets  bool // Write the data that a program for Super Video CD fills.
	writesCaptions   bool
	displayExtension int // 1 to always write the information about the display, 0 to omit it, and -1 to write it if it is necessary.
	videoFormat      int
	precision        int // The number of additional bits for the mean value.
	intraCodes       *[coefficientCount + 2]code
	tooTall          bool // The start code does not have all bits of the number of the row.
}

// coefficientIndex finds the code for a coefficient.
var coefficientIndex struct {
	first   [64]uint8 // The index of the code for a run of zeros and the coefficient 1.
	largest [64]uint8 // The largest coefficient with a code.
}

// These are the tables with the lengths of the codes for the search and for the trellis quantizer.
var (
	mpeg12VectorCosts                    [maxCode + 1][2*maxDistance + 1]uint8
	coefficientLengths, intraCodeLengths lengthTable
)

// mpeg12MeanScales has the scale of the mean value for each precision and quantizer.
var mpeg12MeanScales = func() (scales [4][32]uint8) {
	for precision := range scales {
		for q := range scales[precision] {
			scales[precision][q] = 8 >> precision
		}
	}
	return scales
}()

// makeMPEG12Tables calculates the tables of the formats.
var makeMPEG12Tables = sync.OnceFunc(func() {
	for i := len(coefficientRuns) - 1; i >= 0; i-- {
		run := coefficientRuns[i]
		if coefficientIndex.first[run] = uint8(i); coefficientIndex.largest[run] == 0 {
			coefficientIndex.largest[run] = coefficientLevels[i]
		}
	}
	setLengths(&coefficientLengths, &coefficientCodes)
	setLengths(&intraCodeLengths, &intraCoefficientCodes)

	for code := 1; code <= maxCode; code++ {
		costs := &mpeg12VectorCosts[code]
		costs[maxDistance] = 1
		for size := 1; size <= maxDistance; size++ {
			// Larger differences are not possible in the bitstream. Their cost is an estimate.
			cost := 10 + 2 + code - 1
			if index := (size-1)>>(code-1) + 1; index < len(vectorCodes) {
				cost = int(vectorCodes[index].length) + 1 + code - 1
			}
			costs[maxDistance+size], costs[maxDistance-size] = uint8(cost), uint8(cost)
		}
	}
})

// setLengths calculates the length of the code for each coefficient.
//
// Parameters:
//   - lengths: gets the results.
//   - codes: the codes.
func setLengths(lengths *lengthTable, codes *[coefficientCount + 2]code) {
	for run := range 64 {
		for level := 1; level <= maxLevel; level++ {
			length := codes[coefficientCount].length + 6 + 8
			if level <= int(coefficientIndex.largest[run]) {
				length = codes[int(coefficientIndex.first[run])+level-1].length + 1
			}
			if lengths[run*2*maxLevel+maxLevel-level] = length; level < maxLevel {
				lengths[run*2*maxLevel+maxLevel+level] = length
			}
		}
	}
}

// newMPEG12 makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
//   - isMPEG2: selects the format.
func newMPEG12(frames *avcodec.Parameters, o *avutil.Options, isMPEG2 bool) (avcodec.Encoder, error) {
	makeMPEG12Tables()
	e := &encoder{options: readOptions(o)}
	e.remake = func(p *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
		return newMPEG12(p, o, isMPEG2)
	}
	m := &mpeg12{isMPEG2: isMPEG2, intraCodes: &coefficientCodes, videoFormat: unspecifiedFormat, tooTall: isMPEG2 && frames.Height > 2800}
	flags := e.options.flags
	usesFields := flags.Has(avcodec.FlagFieldTransform) || flags.Has(avcodec.FlagFieldMotion)
	e.properties = properties{
		format: m, mpegMatrix: true, hasPackets: isMPEG2, lowDelay: flags.Has(avcodec.FlagLowDelay), progressive: !usesFields,
		vectorCosts: &mpeg12VectorCosts, smallestRange: 8, scan: newScan(zigzagOrder), unquantize: unquantizeMPEG1,
		lengths: codeLengths{
			intra: runLengths{&coefficientLengths, &coefficientLengths}, inter: runLengths{&coefficientLengths, &coefficientLengths},
		},
	}
	t := &e.tables
	t.intraMatrix = intraMatrix
	for i := range t.interMatrix {
		t.interMatrix[i] = 16
	}
	t.minLevel, t.maxLevel = -255, 255
	e.parameters.ID = avcodec.MPEG1Video
	if isMPEG2 {
		t.minLevel, t.maxLevel = -2047, 2047
		e.parameters.ID = avcodec.MPEG2Video
		m.readOptions(e, o)
	}
	m.framesOnly = !isMPEG2 || e.progressive
	e.lumaMeanScales, e.chromaMeanScales = &mpeg12MeanScales[m.precision], &mpeg12MeanScales[m.precision]
	e.firstMean = 128 << m.precision

	if err := m.checkSize(e, frames); err != nil {
		return nil, err
	}
	if err := m.setGrade(e, frames, o); err != nil {
		return nil, err
	}
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	if !isMPEG2 {
		e.moveLastSlice()
	}
	if err := m.setRate(e); err != nil {
		return nil, err
	}
	if r := &e.options.rates; r.largest != 0 && r.smallest == r.largest && 90000*int64(r.buffer-1) > r.largest*0xFFFF {
		e.warn("Warning vbv_delay will be set to 0xFFFF (=VBR) as the specified vbv buffer is too large for the given bitrate!")
	}
	return e, m.setTimecode(o)
}

// readOptions reads the options that only MPEG-2 has.
//
// Parameters:
//   - e: the encoder.
//   - o: the options.
func (m *mpeg12) readOptions(e *encoder, o *avutil.Options) {
	m.precision = max(o.Int("intra_dc_precision", 0, -1, 3), 0)
	m.writesCaptions = o.Bool("a53cc", true)
	m.displayExtension = o.NamedInt("seq_disp_ext", -1, -1, 1, map[string]int{"auto": -1, "never": 0, "always": 1})
	m.videoFormat = o.NamedInt("video_format", unspecifiedFormat, 0, 7, map[string]int{
		"component": 0, "pal": 1, "ntsc": 2, "secam": 3, "mac": 4, "unspecified": unspecifiedFormat,
	})
	if o.Bool("intra_vlc", false) {
		m.intraCodes, e.lengths.intra = &intraCoefficientCodes, runLengths{&intraCodeLengths, &intraCodeLengths}
	}
	if o.Bool("alternate_scan", false) {
		e.alternateScan, e.progressive, e.scan = true, false, newScan(alternateOrder)
	}
	e.tables.nonLinear = o.Bool("non_linear_quant", false)
	if e.options.compliance >= avutil.ComplianceNormal {
		e.rangeLimit = 256
	}
	if e.unquantize = unquantizeMPEG2; e.options.flags.Has(avcodec.FlagBitExact) {
		e.unquantize = unquantizeExact
	}
}

// checkSize finds sizes that the format does not support.
//
// Parameters:
//   - e: the encoder.
//   - frames: the format of the frames.
func (m *mpeg12) checkSize(e *encoder, frames *avcodec.Parameters) error {
	name, largest := "MPEG-1 video", 4095
	if m.isMPEG2 {
		name, largest = "MPEG-2 video", 16383
	}
	width, height := frames.Width&0xFFF, frames.Height&0xFFF
	switch {
	case frames.Width > largest || frames.Height > largest:
		return fmt.Errorf("%s does not support resolutions above %dx%d", name, largest, largest)
	case width == 0 && height == 1:
		return errors.New("Width / Height is invalid for MPEG2")
	case e.options.compliance > avutil.ComplianceUnofficial && (width == 0 || height == 0):
		return errors.New("Width or Height are not allowed to be multiples of 4096. Add '-strict unofficial' if you want to use them anyway")
	case e.tables.nonLinear && e.options.largestQuantizer > 28:
		return errors.New("non linear quant only supports qmax <= 28 currently")
	}
	return nil
}

// setGrade selects the profile and the level.
//
// Parameters:
//   - e: the encoder.
//   - frames: the format of the frames.
//   - o: the options.
func (m *mpeg12) setGrade(e *encoder, frames *avcodec.Parameters, o *avutil.Options) error {
	const unknown = -99
	profiles, levels := map[string]int{"unknown": unknown}, map[string]int{"unknown": unknown}
	if m.isMPEG2 {
		profiles = map[string]int{
			"unknown": unknown, "422": profile422, "high": profileHigh, "ss": 2, "snr": 3, "main": profileMain, "simple": 5,
		}
		levels = map[string]int{"unknown": unknown, "high": 4, "high1440": 6, "main": 8, "low": 10}
	}
	profile := avutil.Choice(o, "profile", unknown, profiles)
	level := avutil.Choice(o, "level", unknown, levels)
	is420 := frames.PixelFormat == avutil.PixelFormatYUV420P
	if profile == unknown {
		if level != unknown {
			return errors.New("Set profile and level")
		}
		if profile = profile422; is420 {
			profile = profileMain
		}
	}
	if level == unknown {
		width, height := frames.Width, frames.Height
		switch {
		case profile == profile422 && width <= 720 && height <= 608:
			level = 5
		case profile == profile422:
			level = 2
		case profile != profileHigh && !is420:
			return errors.New("Only High(1) and 4:2:2(0) profiles support 4:2:2 color sampling")
		case width <= 720 && height <= 576:
			level = 8
		case width <= 1440:
			level = 6
		default:
			level = 4
		}
	}
	e.parameters.Profile, e.parameters.Level = avcodec.KnownGrade(profile), avcodec.KnownGrade(level)
	return nil
}

// moveLastSlice makes the last slice larger if its first row does not have a start code.
func (e *encoder) moveLastSlice() {
	count := len(e.slices) - 1
	last := e.slices[count]
	if last.startY <= lastSliceRow {
		return
	}
	last.startY = lastSliceRow
	for i, s := range e.slices[:count] {
		s.startY, s.endY = (lastSliceRow*i+count/2)/count, (lastSliceRow*(i+1)+count/2)/count
	}
}

// setRate finds the code and the factor for the frame rate.
//
// Parameters:
//   - e: the encoder.
func (m *mpeg12) setRate(e *encoder) error {
	target, best := e.timeBase.Inverse(), avutil.Rational{}
	codes, factors := 8, avutil.Rational{Num: 1, Den: 1}
	if e.options.compliance <= avutil.ComplianceUnofficial {
		codes = 13 // The other codes are not in the standard.
	}
	if m.isMPEG2 {
		factors = avutil.Rational{Num: 4, Den: 32}
	}
	for i := 1; i <= codes; i++ {
		for num := 1; num <= factors.Num; num++ {
			for den := 1; den <= factors.Den; den++ {
				factor := avutil.Rational{Num: num, Den: den}
				if reduced, _ := avutil.Reduce(int64(num), int64(den), math.MaxInt32); reduced != factor {
					continue
				}
				rate := factor.Mul(mpegvideo.FrameRates[i])
				order := 1
				if best.Num != 0 {
					order = target.CompareDistance(rate, best)
				}
				if order > 0 || order == 0 && num == 1 && den == 1 {
					best, m.rate, m.rateFactor = rate, i, factor
				}
			}
		}
	}
	if target.Compare(best) == 0 {
		return nil
	}
	message := fmt.Sprintf("MPEG-1/2 does not support %d/%d fps", target.Num, target.Den)
	if e.options.compliance > avutil.ComplianceExperimental {
		return errors.New(message)
	}
	e.warn(message + ", there may be AV sync issues")
	return nil
}

// setTimecode reads the options for the time of the first picture.
//
// Parameters:
//   - o: the options.
func (m *mpeg12) setTimecode(o *avutil.Options) (err error) {
	const ntsc = 4 // The code for 30000/1001 frames per second.
	drops := o.Bool("drop_frame_timecode", false)
	o.Int("timecode_frame_start", -1, -1, math.MaxInt) // FFmpeg does not use this option.
	m.reservesOffsets = o.Bool("scan_offset", false)
	if drops && m.rate != ntsc {
		return errors.New("Drop frame time code only allowed with 1001/30000 fps")
	}
	rate := mpegvideo.FrameRates[m.rate]
	if text := o.String("gop_timecode", ""); text != "" {
		m.timecode, err = avutil.ParseTimecode(rate, text)
	} else {
		m.timecode, err = avutil.NewTimecode(rate, drops)
	}
	return err
}

// writeStart writes a start code.
//
// Parameters:
//   - w: the output.
//   - code: the code.
func writeStart(w *bitio.Writer, code uint32) {
	w.Align()
	w.Bits(32, code)
}

// writeMatrix writes a matrix for the quantizer.
//
// Parameters:
//   - w: the output.
//   - matrix: the matrix, or nil for the usual matrix of the format.
func writeMatrix(w *bitio.Writer, matrix []uint16) {
	w.Flag(matrix != nil)
	if matrix != nil {
		for _, j := range zigzagOrder {
			w.Bits(8, uint32(matrix[j]))
		}
	}
}

// writeSequence writes the header of a sequence.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
func (m *mpeg12) writeSequence(e *encoder, w *bitio.Writer) {
	const unknownRate = 0x3FFFF
	o := &e.options
	writeStart(w, startSequence)
	w.Bits(12, uint32(e.width))
	w.Bits(12, uint32(e.height))
	w.Bits(4, uint32(m.aspectCode(e)))
	w.Bits(4, uint32(m.rate))

	bitRate := int64(unknownRate) // The unit is 400 bits per second.
	if o.rates.largest != 0 {
		if bitRate = (o.rates.largest + 399) / 400; !m.isMPEG2 {
			bitRate = min(bitRate, unknownRate)
		}
	}
	buffer := int64(o.rates.buffer)
	if buffer == 0 {
		// The scale gives the correct size of 40 kilobytes for a Video CD.
		buffer = avutil.Rescale(o.rates.bitRate, 20, 1151929/2, avutil.RoundZero) * 8 * 1024
	}
	buffer = int64((int32(buffer) + 16383) / 16384)
	w.Bits(18, uint32(bitRate))
	w.Flag(true)
	w.Bits(10, uint32(buffer))

	rate := mpegvideo.FrameRates[m.rate]
	isConstrained := !m.isMPEG2 && e.width <= 768 && e.height <= 576 && e.mbCount <= 396 &&
		e.mbCount*rate.Num <= 396*25*rate.Den && rate.Num <= 30*rate.Den &&
		o.searchRange != 0 && o.searchRange < 128 && buffer <= 20 && bitRate <= 1856000/400
	w.Flag(isConstrained)
	writeMatrix(w, o.intraMatrix)
	writeMatrix(w, o.interMatrix)
	if m.isMPEG2 {
		m.writeSequenceExtension(e, w, bitRate, buffer)
	}

	writeStart(w, startGroup)
	m.group = e.current.coded
	hours, minutes, seconds, frames := m.timecode.Digits(m.group)
	w.Flag(m.timecode.Drop)
	w.Bits(5, uint32(hours%24))
	w.Bits(6, uint32(minutes))
	w.Flag(true)
	w.Bits(6, uint32(seconds))
	w.Bits(6, uint32(frames))
	w.Flag(o.flags.Has(avcodec.FlagClosedGroup) || e.intraOnly || m.group == 0)
	w.Flag(false) // The link to the pictures before the group is not broken.
}

// aspectCode finds the code for the shape of the pixels.
//
// Parameters:
//   - e: the encoder.
func (m *mpeg12) aspectCode(e *encoder) (code int) {
	const one = 1 << 32
	aspect := e.parameters.SampleAspect
	if aspect.Num == 0 || aspect.Den == 0 {
		aspect = avutil.Rational{Num: 1, Den: 1}
	}
	best := int64(math.MaxInt64)
	for i := 1; i < 15; i++ {
		difference := int64(aspect.Num) * one / int64(aspect.Den)
		if display := mpegvideo.DisplayAspects[i]; !m.isMPEG2 || i == 1 {
			difference = int64(float32(difference) - one/float32(mpegvideo.PixelAspects[i]))
		} else if display.Den != 0 {
			difference -= one * int64(display.Num) * int64(e.height) / int64(e.width) / int64(display.Den)
		}
		if difference = max(difference, -difference); difference-2 <= best {
			best, code = difference, i
		}
	}
	return code
}

// writeSequenceExtension writes the additional headers of MPEG-2.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
//   - bitRate, buffer: the values of the first header.
func (m *mpeg12) writeSequenceExtension(e *encoder, w *bitio.Writer, bitRate, buffer int64) {
	profile := e.parameters.Profile.Or(profileMain)
	writeStart(w, startExtension)
	w.Bits(4, 1)
	w.Flag(profile == profile422)
	w.Bits(3, uint32(profile))
	w.Bits(4, uint32(e.parameters.Level.Or(0)))
	w.Flag(e.progressive)
	w.Bits(2, uint32(2-e.chromaShift))
	w.Bits(2, uint32(e.width>>12))
	w.Bits(2, uint32(e.height>>12))
	w.Bits(12, uint32(bitRate>>18))
	w.Flag(true)
	w.Bits(8, uint32(buffer>>10))
	w.Flag(e.lowDelay)
	w.Bits(2, uint32(m.rateFactor.Num-1))
	w.Bits(5, uint32(m.rateFactor.Den-1))

	color := &e.parameters.Color
	isKnown := color.Primaries != avutil.PrimariesUnspecified || color.Transfer != avutil.TransferUnspecified ||
		color.Space != avutil.SpaceUnspecified || m.videoFormat != unspecifiedFormat
	if m.displayExtension == 0 || m.displayExtension < 0 && !isKnown {
		return
	}
	writeStart(w, startExtension)
	w.Bits(4, 2)
	w.Bits(3, uint32(m.videoFormat))
	w.Flag(true)
	w.Bits(8, uint32(avutil.ColorCode(color.Primaries)))
	w.Bits(8, uint32(avutil.ColorCode(color.Transfer)))
	w.Bits(8, uint32(avutil.ColorCode(color.Space)))
	w.Bits(14, uint32(e.width))
	w.Flag(true)
	w.Bits(14, uint32(e.height))
	w.Bits(3, 0)
}

// writePictureHeader implements [format].
func (m *mpeg12) writePictureHeader(s *slice) {
	w := &s.bits[0]
	if s.kind == avutil.PictureI {
		m.writeSequence(s.encoder, w)
	}
	writeStart(w, startPicture)
	w.Bits(10, uint32(s.pictureNumber-m.group))
	w.Bits(3, uint32(kindIndex(s.kind)))
	s.delayPosition = w.Len() / 8
	w.Bits(16, 0xFFFF) // The delay of the buffer of the decoder is not known.
	hasForward, hasBackward := s.kind != avutil.PictureI, s.kind == avutil.PictureB
	for _, direction := range [2]struct {
		used bool
		code int
	}{{hasForward, s.forwardCode}, {hasBackward, s.backwardCode}} {
		if !direction.used {
			continue
		}
		code := direction.code
		if m.isMPEG2 {
			code = 7 // The extension has the correct value.
		}
		w.Flag(false) // The unit of the vectors is a half pixel.
		w.Bits(3, uint32(code))
	}
	w.Flag(false)
	if m.isMPEG2 {
		m.writePictureExtension(s, hasForward, hasBackward)
	}
	m.writeUserData(s.encoder, w)
	s.mbY = 0
	m.startPacket(s)
}

// writePictureExtension writes the additional header of a picture in MPEG-2.
//
// Parameters:
//   - s: the first slice.
//   - hasForward, hasBackward: true if the picture has vectors for the direction.
func (m *mpeg12) writePictureExtension(s *slice, hasForward, hasBackward bool) {
	const unused, framePicture = 15, 3
	w := &s.bits[0]
	writeStart(w, startExtension)
	w.Bits(4, 8)
	forward, backward := unused, unused
	if hasForward {
		forward = s.forwardCode
	}
	if hasBackward {
		backward = s.backwardCode
	}
	for _, code := range [4]int{forward, forward, backward, backward} { // For each direction, x and y.
		w.Bits(4, uint32(code))
	}
	w.Bits(2, uint32(m.precision))
	w.Bits(2, framePicture)
	w.Flag(!s.progressive && s.topFieldFirst)
	w.Flag(m.framesOnly)
	w.Flag(false) // There are no additional vectors in intra macroblocks.
	w.Flag(s.tables.nonLinear)
	w.Flag(m.intraCodes == &intraCoefficientCodes)
	w.Flag(s.alternateScan)
	w.Flag(false) // The decoder does not show a field again.
	w.Flag(s.progressive && s.chromaShift == 1)
	w.Flag(s.progressive)
	w.Flag(false)
}

// writeUserData writes additional information about the picture.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
func (m *mpeg12) writeUserData(e *encoder, w *bitio.Writer) {
	write := func(text string) {
		for _, c := range []byte(text) {
			w.Bits(8, uint32(c))
		}
	}
	if m.reservesOffsets {
		writeStart(w, startUserData)
		write("\x10\x0E\x00\x80\x81\x00\x80\x81\xFF\xFF\xFF\xFF\xFF\xFF")
	}
	if stereo, found := avutil.FindFrameData[avcodec.FrameStereo3D](e.current.sideData); found {
		types := map[avcodec.StereoType]string{
			avcodec.StereoSideBySide: "\x83", avcodec.StereoTopBottom: "\x84", avcodec.Stereo2D: "\x88",
			avcodec.StereoSideBySideQuincunx: "\xA3",
		}
		if code, isKnown := types[stereo.Type]; isKnown {
			writeStart(w, startUserData)
			write("JP3D\x03" + code + "\x04\xFF")
		}
	}
	captions, found := avutil.FindFrameData[avcodec.FrameCaptions](e.current.sideData)
	if !found || !m.writesCaptions {
		return
	}
	const captionSize, mostCaptions = 3, 31
	size := len(captions.Data)
	if size > captionSize*mostCaptions || size%captionSize != 0 {
		e.warn(fmt.Sprintf("Closed Caption size (%d) can not exceed 93 bytes and must be a multiple of 3", size))
		return
	}
	writeStart(w, startUserData)
	write("GA94\x03" + string([]byte{byte(size/captionSize) | 0x40}) + "\xFF" + captions.Data + "\xFF")
}

// startsPacket implements [format].
func (m *mpeg12) startsPacket(s *slice, wanted bool) bool {
	if m.isMPEG2 {
		wanted = wanted || s.mbX == 0 && s.mbY != 0
	} else if s.mbY > lastSliceRow {
		return false
	}
	return wanted && s.skipRun == 0
}

// startPacket implements [format].
func (m *mpeg12) startPacket(s *slice) {
	w := &s.bits[0]
	if m.tooTall {
		writeStart(w, startSlice+uint32(s.mbY&127))
		w.Bits(3, uint32(s.mbY>>7))
	} else {
		writeStart(w, startSlice+uint32(s.mbY))
	}
	w.Bits(5, uint32(s.qscale))
	w.Flag(false)
	s.lastMeans = [3]int{s.firstMean, s.firstMean, s.firstMean}
	s.lastVectors = [2][2]point{}
}

// writeStuffing implements [format].
func (*mpeg12) writeStuffing(w *bitio.Writer, count int) { w.Append(make([]byte, count)) }

// writeMacroblock implements [format].
func (m *mpeg12) writeMacroblock(s *slice, v point) {
	if !s.intra {
		s.lastMeans = [3]int{s.firstMean, s.firstMean, s.firstMean}
	}
	pattern := uint32(0) // The blocks that have coefficients. The first block has the highest bit.
	for _, last := range s.lastIndex[:s.blockCount] {
		pattern <<= 1
		if last >= 0 {
			pattern |= 1
		}
	}
	isFirst := s.mbX == s.packetX && s.mbY == s.packetY
	if pattern == 0 && !isFirst && m.canSkip(s, v) {
		s.skipRun++
		s.qscale -= s.change
		s.otherBits++
		s.lastBits++
		if s.kind == avutil.PictureP {
			s.lastVectors[0] = [2]point{}
		}
		return
	}
	w, run := &s.bits[0], s.skipRun
	if isFirst {
		run = s.mbX
	}
	for ; run >= 33; run -= 33 {
		w.Bits(11, 8)
	}
	skipCodes[run].write(w)
	s.skipRun = 0

	hasMotion := m.writeType(s, v, pattern)
	s.otherBits += s.takeBits()
	if s.intra {
		s.intraCount++
		s.lastVectors = [2][2]point{}
	} else {
		m.writeVectors(s, hasMotion)
		s.vectorBits += s.takeBits()
		if pattern != 0 && s.chromaShift == 1 {
			patternCodes[pattern].write(w)
		} else if pattern != 0 {
			patternCodes[pattern>>2].write(w)
			w.Bits(2, pattern)
		}
	}
	for i := range s.blockCount {
		if s.lastIndex[i] >= 0 {
			m.writeBlock(s, i)
		}
	}
	if s.intra {
		s.intraBits += s.takeBits()
	} else {
		s.interBits += s.takeBits()
	}
}

// write writes the code.
//
// Parameters:
//   - w: the output.
func (c *code) write(w *bitio.Writer) { w.Bits(int(c.length), uint32(c.bits)) }

// canSkip tells if the bitstream can omit a macroblock without coefficients.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector of the macroblock.
func (m *mpeg12) canSkip(s *slice, v point) bool {
	isLast := s.mbX == s.mbWidth-1 && (m.isMPEG2 || s.mbY == s.endY-1)
	switch {
	case s.intra || isLast || s.vectorType != motion16x16:
		return false
	case s.kind == avutil.PictureP:
		return v == point{}
	case s.kind != avutil.PictureB || s.directions != s.lastDirections:
		return false
	}
	return (s.directions&moveForward == 0 || s.mv[0][0] == s.lastVectors[0][0]) &&
		(s.directions&moveBackward == 0 || s.mv[1][0] == s.lastVectors[1][0])
}

// writeType writes the type of a macroblock and its quantizer. It tells if vectors come after the type.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector of the macroblock.
//   - pattern: the blocks that have coefficients.
func (m *mpeg12) writeType(s *slice, v point, pattern uint32) (hasMotion bool) {
	changes, isCoded := s.change != 0 && pattern != 0, pattern != 0
	direction := uint8(s.directions) // 1 for forward, 2 for backward, and 3 for both.
	hasMotion = !s.intra && (s.kind == avutil.PictureB || !isCoded || s.vectorType != motion16x16 || v != point{})
	var c code
	switch {
	case s.kind == avutil.PictureI && changes:
		c = code{1, 2}
	case s.kind == avutil.PictureI:
		c = code{1, 1}
	case s.intra && changes:
		c = code{1, 6}
	case s.intra:
		c = code{3, 5}
	case s.kind == avutil.PictureP && !isCoded:
		c = code{1, 3}
	case s.kind == avutil.PictureP && changes && hasMotion:
		c = code{2, 5}
	case s.kind == avutil.PictureP && changes:
		c = code{1, 5}
	case s.kind == avutil.PictureP && hasMotion:
		c = code{1, 1}
	case s.kind == avutil.PictureP:
		c = code{1, 2}
	case !isCoded:
		c = code{2, 5 - direction}
	case changes && s.directions == moveForward:
		c = code{3, 6}
	case changes:
		c = code{2, 8 - direction}
	default:
		c = code{3, 5 - direction}
	}
	w := &s.bits[0]
	c.write(w)
	if !m.framesOnly {
		const fieldMotion, frameMotion = 1, 2
		if hasMotion && s.vectorType == motionFields {
			w.Bits(2, fieldMotion)
		} else if hasMotion {
			w.Bits(2, frameMotion)
		}
		if isCoded {
			w.Flag(s.interlaced)
		}
	}
	if changes {
		w.Bits(5, uint32(s.qscale))
	} else {
		s.qscale -= s.change
	}
	return hasMotion
}

// writeVectors writes the vectors of a macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - hasMotion: true if the bitstream has the vectors. If it is false, the vector is zero.
func (m *mpeg12) writeVectors(s *slice, hasMotion bool) {
	w := &s.bits[0]
	for direction, code := range [2]int{s.forwardCode, s.backwardCode} {
		if s.directions&(moveForward<<direction) == 0 {
			continue
		}
		last, vectors := &s.lastVectors[direction], &s.mv[direction]
		if s.vectorType == motion16x16 {
			if hasMotion {
				writeVector(w, vectors[0].sub(last[0]), code)
			}
			last[0], last[1] = vectors[0], vectors[0]
			continue
		}
		for i, v := range vectors[:2] {
			w.Bits(1, uint32(s.fieldSelect[direction][i]))
			writeVector(w, point{v.x - last[i].x, v.y - last[i].y>>1}, code)
			last[i] = point{v.x, 2 * v.y}
		}
	}
}

// writeVector writes the difference of two vectors.
//
// Parameters:
//   - w: the output.
//   - v: the difference.
//   - code: the code for the range of the vectors.
func writeVector(w *bitio.Writer, v point, code int) {
	extra := code - 1 // The number of bits after the code.
	for _, value := range [2]int{v.x, v.y} {
		// Large differences continue at the other end of the range.
		value = value << (59 - extra) >> (59 - extra)
		if value == 0 {
			vectorCodes[0].write(w)
			continue
		}
		size := absolute(value) - 1
		vectorCodes[size>>extra+1].write(w)
		w.Flag(value < 0)
		w.Bits(extra, uint32(size))
	}
}

// writeMean writes the difference of two mean values.
//
// Parameters:
//   - w: the output.
//   - codes: the codes for the size of the difference.
//   - difference: the difference.
func writeMean(w *bitio.Writer, codes *[12]code, difference int) {
	size := bits.Len(uint(absolute(difference)))
	if difference < 0 {
		difference--
	}
	codes[size].write(w)
	w.Bits(size, uint32(difference))
}

// writeBlock writes the coefficients of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block in the macroblock.
func (m *mpeg12) writeBlock(s *slice, n int) {
	w, b, codes := &s.bits[0], &s.coefficients[n], &coefficientCodes
	first := 0
	if s.intra {
		component, sizes := 0, &lumaSizeCodes
		if n > 3 {
			component, sizes = n&1+1, &chromaSizeCodes
		}
		mean := int(b[0])
		writeMean(w, sizes, mean-s.lastMeans[component])
		s.lastMeans[component] = mean
		first, codes = 1, m.intraCodes
	} else if b[0] == 1 || b[0] == -1 {
		// The first coefficient of a block has a shorter code.
		w.Flag(true)
		w.Flag(b[0] < 0)
		first = 1
	}
	last := first - 1 // The position of the last coefficient that is not zero.
	for i := first; i <= s.lastIndex[n]; i++ {
		level := int(b[s.scan.order[i]])
		if level == 0 {
			continue
		}
		run, size, sign := i-last-1, absolute(level), uint32(0)
		if level < 0 {
			sign = 1
		}
		if last = i; size <= int(coefficientIndex.largest[run]) {
			c := &codes[int(coefficientIndex.first[run])+size-1]
			w.Bits(int(c.length)+1, uint32(c.bits)<<1|sign)
			continue
		}
		w.Bits(12, 1<<6|uint32(run))
		switch {
		case m.isMPEG2:
			w.Bits(12, uint32(level))
		case size < 128:
			w.Bits(8, uint32(level))
		case level < 0:
			w.Bits(16, uint32(0x8001+level+255))
		default:
			w.Bits(16, uint32(level))
		}
	}
	codes[coefficientCount+1].write(w)
}
