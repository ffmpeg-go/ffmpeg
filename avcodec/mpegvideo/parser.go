// MPEG-1 and MPEG-2 video parser
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_parser.c, libavcodec/mpeg12dec.c, libavcodec/mpeg12data.c and
// libavcodec/mpeg12framerate.c in FFmpeg 9.1.

// Package mpegvideo contains the decoder, the parser and the headers of MPEG-1 and MPEG-2 video.
package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "mpegvideo", Codecs: []avcodec.ID{avcodec.MPEG1Video, avcodec.MPEG2Video},
		New: func() avcodec.FrameParser { return &parser{picture: avutil.PictureUnknown} },
	})
}

// These are the start codes.
const (
	codePicture     = 0x100
	codeFirstSlice  = 0x101
	codeLastSlice   = 0x1AF
	codeSequence    = 0x1B3
	codeExtension   = 0x1B5
	codeSequenceEnd = 0x1B7
)

// These are the types of extensions.
const (
	extensionSequence = 1
	extensionDisplay  = 2
	extensionPicture  = 8
)

// unknownBitRate is the bit rate of a stream with a variable bit rate, in the unit of the header.
const unknownBitRate = 0x3FFFF

// FrameRates gives the frame rate for each code in a sequence header.
var FrameRates = [16]avutil.Rational{
	{}, {Num: 24000, Den: 1001}, {Num: 24, Den: 1}, {Num: 25, Den: 1}, {Num: 30000, Den: 1001}, {Num: 30, Den: 1},
	{Num: 50, Den: 1}, {Num: 60000, Den: 1001}, {Num: 60, Den: 1},
	{Num: 15, Den: 1},                                                         // The Xing encoder.
	{Num: 5, Den: 1}, {Num: 10, Den: 1}, {Num: 12, Den: 1}, {Num: 15, Den: 1}, // The library libmpeg3.
}

// PixelAspects gives the height of a pixel for each code in an MPEG-1 header. The width is 1.
var PixelAspects = [16]float64{
	0, 1, 0.6735, 0.7031, 0.7615, 0.8055, 0.8437, 0.8935, 0.9157, 0.9815, 1.0255, 1.0695, 1.0950, 1.1575, 1.2015,
}

// DisplayAspects gives the aspect ratio of the picture for each code in an MPEG-2 header.
var DisplayAspects = [16]avutil.Rational{
	{Den: 1}, {Num: 1, Den: 1}, {Num: 4, Den: 3}, {Num: 16, Den: 9}, {Num: 221, Den: 100},
	{Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1},
}

// sequence contains the properties of a sequence of pictures.
type sequence struct {
	width, height  int
	aspect, rate   int // The codes in the header.
	bitRate        int // The unit is 400 bits per second.
	buffer         int // The size of the buffer of the decoder. The unit is 16384 bits.
	profile, level int
	chroma         int // It is 1 for 4:2:0, 2 for 4:2:2 and 3 for 4:4:4.
	lowDelay       bool
	progressive    bool
	isMPEG2        bool
	rateFactor     avutil.Rational
	displayed      avutil.Rational // The size of the visible part of the picture. The unit is one pixel.
	color          avutil.Color
	hasColor       bool // The stream has a header with the colors.
}

// parser finds the pictures in a stream.
type parser struct {
	combiner avcodec.Combiner
	stage    int // The part of the picture that findEnd examines.
	picture  avutil.PictureType
	sequence sequence
	// tightBuffer is true if the last picture has a delay for the buffer. Its bit rate is then constant.
	tightBuffer bool
}

// Parse implements [avcodec.FrameParser].
func (m *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	frame, used := m.combiner.Split(p, data, func(data []byte) int { return m.findEnd(p, data) })
	if len(frame) > 0 {
		m.readHeaders(p, stream, frame)
	}
	return frame, used
}

// These are the values of parser.stage. In the stages with an odd number, the bytes after the start code of an extension
// tell which extension it is.
const (
	seekStart       = iota
	seekExtension   // After the start code of the first extension.
	seekSecondField // The first field of the picture was found.
	seekSecondExtension
	seekSlices
)

// findEnd returns the position of the end of the frame, or [avcodec.NotFound].
//
// Parameters:
//   - p: the parser.
//   - data: the bytes after those of the last call.
func (m *parser) findEnd(p *avcodec.Parser, data []byte) int {
	if len(data) == 0 {
		return 0
	}
	const topOrBottom = 3
	state := m.combiner.State
	for i := 0; i < len(data); i++ {
		if m.stage == seekExtension || m.stage == seekSecondExtension {
			// The state counts the bytes after the start code.
			switch {
			case state == codeExtension && data[i]&0xF0 != extensionPicture<<4:
				m.stage--
			case state == codeExtension+2 && data[i]&topOrBottom == topOrBottom: // The picture has no fields.
				m.stage = seekStart
			case state == codeExtension+2:
				m.stage = (m.stage + 1) % seekSlices
			}
			state++
			continue
		}
		used, code := avcodec.NextCode(data[i:], state)
		i, state = i+used-1, code
		isSlice := code >= codeFirstSlice && code <= codeLastSlice
		switch {
		case m.stage == seekStart && isSlice:
			i++
			m.stage = seekSlices
		case code == codeSequenceEnd:
			m.stage, m.combiner.State = seekStart, 0xFFFFFFFF
			return i + 1
		case m.stage == seekSecondField && code == codeSequence:
			m.stage = seekStart
		}
		if m.stage < seekSlices && code == codeExtension {
			m.stage++
		}
		if m.stage == seekSlices && code>>8 == 1 && !isSlice {
			m.stage, m.combiner.State = seekStart, 0xFFFFFFFF
			return i - 3
		}
		if m.stage == seekStart && code == codePicture {
			p.FetchTimes(i-3, true, i > 3)
		}
	}
	m.combiner.State = state
	return avcodec.NotFound
}

// readHeaders reads the headers of a picture.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the frame.
func (m *parser) readHeaders(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) {
	const noDelay = 0xFFFF
	delay, newSequence := 0, false
	pictures, first := 0, avcodec.FieldUnknown // The number of fields or frames, and the field that is first.
	for len(data) > 0 {
		used, code := avcodec.NextCode(data, 0xFFFFFFFF)
		data = data[used:]
		if code >= codeFirstSlice && code <= codeLastSlice {
			break // The slices are not important here.
		}
		r := bitio.NewReader(data)
		switch {
		case code == codePicture && len(data) >= 2:
			r.Skip(10)
			m.picture = pictureType(r.Bits(3))
			if len(data) >= 4 {
				delay = int(r.Bits(16))
			}
		case code == codeSequence && len(data) >= 7:
			m.sequence.read(&r)
			stream.FrameRate = m.sequence.frameRate()
			stream.ID, newSequence = avcodec.MPEG1Video, true
		case code == codeExtension && len(data) >= 1:
			switch kind := r.Bits(4); {
			case kind == extensionSequence && len(data) >= 6:
				m.sequence.extend(&r)
				stream.VideoDelay = 1
				if m.sequence.lowDelay {
					stream.VideoDelay = 0
				}
				stream.FrameRate = m.sequence.frameRate()
				stream.ID, newSequence = avcodec.MPEG2Video, true
			case kind == extensionDisplay:
				m.sequence.readDisplay(&r)
			case kind == extensionPicture && len(data) >= 5:
				m.readPicture(p, data)
				if pictures == 0 {
					switch p.Structure {
					case avcodec.StructureBottomField:
						first = avcodec.FieldBottomBottom
					case avcodec.StructureTopField:
						first = avcodec.FieldTopTop
					}
				}
				pictures++
			}
		}
	}
	p.Picture = m.picture
	m.tightBuffer = delay != noDelay

	if s := &m.sequence; newSequence {
		if rate := s.bitRate; rate != 0 && (stream.ID == avcodec.MPEG1Video && rate != unknownBitRate || m.tightBuffer) {
			stream.BitRate = 400 * int64(rate)
		}
		p.Format = s.format()
		p.Width, p.Height = s.width, s.height
		p.CodedWidth, p.CodedHeight = (s.width+15)&^15, (s.height+15)&^15
	}
	if stream.ID == avcodec.MPEG1Video || pictures > 1 {
		p.RepeatPict, p.Structure, p.Order = 1, avcodec.StructureFrame, avcodec.FieldProgressive
		if pictures > 1 {
			p.Order = first
		}
	}
}

// pictureType returns the type of a picture.
//
// Parameters:
//   - code: the number in the header.
func pictureType(code uint32) avutil.PictureType {
	types := [8]avutil.PictureType{
		avutil.PictureUnknown, avutil.PictureI, avutil.PictureP, avutil.PictureB,
		avutil.PictureS, avutil.PictureSI, avutil.PictureSP, avutil.PictureBI,
	}
	return types[code]
}

// readPicture reads the extension of a picture header.
//
// Parameters:
//   - p: the parser.
//   - data: the extension.
func (m *parser) readPicture(p *avcodec.Parser, data []byte) {
	topFirst, repeatFirst, progressive := data[3]&0x80 != 0, data[3]&2 != 0, data[4]&0x80 != 0
	p.RepeatPict = 1
	switch {
	case !repeatFirst:
	case m.sequence.progressive && topFirst:
		p.RepeatPict = 5
	case m.sequence.progressive:
		p.RepeatPict = 3
	case progressive:
		p.RepeatPict = 2
	}
	switch {
	case m.sequence.progressive || progressive:
		p.Order = avcodec.FieldProgressive
	case topFirst:
		p.Order = avcodec.FieldTopTop
	default:
		p.Order = avcodec.FieldBottomBottom
	}
	p.Structure = avcodec.PictureStructure(data[2] & 3)
}

// read reads the header of a sequence.
//
// Parameters:
//   - r: the header.
func (s *sequence) read(r *bitio.Reader) {
	*s = sequence{
		width: int(r.Bits(12)), height: int(r.Bits(12)), chroma: 1, progressive: true,
		color: s.color, hasColor: s.hasColor, displayed: s.displayed,
	}
	s.aspect, s.rate, s.bitRate = int(r.Bits(4)), int(r.Bits(4)), int(r.Bits(18))
	r.Skip(1)
	s.buffer = int(r.Bits(10))
}

// extend reads the extension of a sequence header.
//
// Parameters:
//   - r: the extension.
func (s *sequence) extend(r *bitio.Reader) {
	r.Skip(1)
	s.isMPEG2, s.profile, s.level = true, int(r.Bits(3)), int(r.Bits(4))
	s.progressive, s.chroma = r.Flag(), int(r.Bits(2))
	s.width = s.width&0xFFF | int(r.Bits(2))<<12
	s.height = s.height&0xFFF | int(r.Bits(2))<<12
	s.bitRate = s.bitRate&0x3FFFF | int(r.Bits(12))<<18
	r.Skip(1)
	s.buffer += int(r.Bits(8)) << 10
	s.lowDelay = r.Flag()
	s.rateFactor.Num, s.rateFactor.Den = int(r.Bits(2))+1, int(r.Bits(5))+1
}

// readDisplay reads the extension with the colors and the visible size.
//
// Parameters:
//   - r: the extension.
func (s *sequence) readDisplay(r *bitio.Reader) {
	r.Skip(3)
	if r.Flag() {
		s.hasColor = true
		s.color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(r.Bits(8)))
		s.color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(r.Bits(8)))
		s.color.Space = avutil.FromColorCode[avutil.ColorSpace](int(r.Bits(8)))
	}
	s.displayed.Num = int(r.Bits(14))
	r.Skip(1)
	s.displayed.Den = int(r.Bits(14))
}

// format returns the pixel format of the decoded pictures.
func (s *sequence) format() avutil.PixelFormat {
	switch s.chroma {
	case 2:
		return avutil.PixelFormatYUV422P
	case 3:
		return avutil.PixelFormatYUV444P
	}
	return avutil.PixelFormatYUV420P
}

// frameRate returns the number of frames in one second.
func (s *sequence) frameRate() avutil.Rational {
	rate := FrameRates[s.rate]
	if s.isMPEG2 {
		rate.Num, rate.Den = rate.Num*s.rateFactor.Num, rate.Den*s.rateFactor.Den
	}
	reduced, _ := avutil.Reduce(int64(rate.Num), int64(rate.Den), 1<<30)
	return reduced
}

// sampleAspect returns the aspect ratio of a pixel.
func (s *sequence) sampleAspect() avutil.Rational {
	if !s.isMPEG2 {
		inverse := avutil.FromFloat(PixelAspects[s.aspect], 255)
		return avutil.Rational{Num: inverse.Den, Den: inverse.Num}
	}
	shown := DisplayAspects[s.aspect]
	if s.aspect <= 1 {
		return shown
	}
	size := avutil.Rational{Num: s.width, Den: s.height}
	if s.displayed.Num != 0 && s.displayed.Den != 0 {
		// Many streams do not agree with the standard. Use the visible size only if the result is a usual aspect ratio.
		if full := shown.Mul(s.displayed.Inverse()).Mul(size); full == DisplayAspects[2] || full == DisplayAspects[3] {
			size = s.displayed
		}
	}
	return shown.Mul(size.Inverse())
}

// Describe implements [avcodec.Describer].
func (m *parser) Describe(stream *avcodec.Parameters) bool {
	s := &m.sequence
	stream.Color.Range = avutil.RangeLimited // A decoder sets this value before the first picture.
	if s.width == 0 || s.height == 0 {
		return false
	}
	stream.SampleAspect = s.sampleAspect()
	stream.Color = s.color
	stream.Color.Range = avutil.RangeLimited
	s.describe(stream)
	if !s.isMPEG2 && s.bitRate != 0 {
		stream.BitRate = 400 * int64(s.bitRate) // FFmpeg also uses the value for a variable bit rate here.
	}
	return true
}

// describe stores the properties that the parser and the decoder find in the same way.
//
// Parameters:
//   - p: the format of the stream.
func (s *sequence) describe(p *avcodec.Parameters) {
	p.Width, p.Height, p.PixelFormat = s.width, s.height, s.format()
	p.VideoDelay = 1
	if s.lowDelay {
		p.VideoDelay = 0
	}
	switch {
	case !s.isMPEG2:
		p.Color.Location = avutil.ChromaCenter
	case s.chroma == 1:
		p.Color.Location = avutil.ChromaLeft
	default:
		p.Color.Location = avutil.ChromaTopleft
	}
	p.RateLimits.Buffer = 16384 * int64(s.buffer)
	if s.isMPEG2 {
		if s.bitRate != unknownBitRate {
			p.RateLimits.Max = 400 * int64(s.bitRate)
		}
		p.Profile, p.Level = avcodec.KnownGrade(s.profile), avcodec.KnownGrade(s.level)
	}
}
