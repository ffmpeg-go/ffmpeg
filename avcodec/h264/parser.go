// H.264 parser
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_parser.c in FFmpeg 9.1.

package h264

import (
	"bytes"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "h264", Codecs: []avcodec.ID{avcodec.H264}, New: func() avcodec.FrameParser { return newParser() },
	})
}

// parser finds the frames in an H.264 stream.
type parser struct {
	combiner  avcodec.Combiner
	finder    finder
	sets      ParameterSets
	messages  messages
	order     order
	delay     delayFinder
	current   *PPS // The parameter set of the last picture, or nil.
	started   bool
	sizeBytes int // The number of bytes in the size of a NAL unit. It is zero if the stream has start codes.

	lastField       structure // The last picture if it is a field, or zero.
	lastFieldNumber int
	color           avutil.Color // The color properties of the stream.
	reference       int64        // The decoding time at the start of the current buffering period, or avutil.NoTimestamp.
}

// newParser returns the state at the start of a stream.
func newParser() *parser {
	return &parser{finder: finder{state: searchZero}, delay: newDelayFinder(), reference: avutil.NoTimestamp}
}

// Parse implements [avcodec.FrameParser].
func (h *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if !h.started {
		h.started = true
		h.sizeBytes = h.sets.AddExtradata(stream.Extradata)
	}
	next := len(data)
	if !p.Complete {
		h.finder.sizeBytes = h.sizeBytes
		next = h.finder.find(data)
		frame, complete := h.combiner.Combine(next, data)
		if !complete {
			return nil, len(data)
		}
		if next < 0 && next != avcodec.NotFound {
			h.finder.find(h.combiner.Carried()) // Update the state for the bytes of the next frame.
		}
		data = frame
	}
	h.readPicture(p, stream, data)

	p.SyncPoint, p.SyncDistance, p.DisplayDelay = avcodec.Unset, avcodec.Unset, avcodec.Unset
	if h.messages.removalDelay >= 0 {
		p.SyncPoint, p.SyncDistance, p.DisplayDelay = 0, h.messages.removalDelay, h.messages.outputDelay
		if h.messages.period {
			p.SyncPoint = 1
		}
	}
	p.Once = false
	h.setTimes(p, stream.FrameRate)
	return data, next
}

// setTimes calculates the times of the frame from the model of the decoder, if the file does not have them.
//
// Parameters:
//   - p: the parser.
//   - rate: the frame rate of the stream.
func (h *parser) setTimes(p *avcodec.Parser, rate avutil.Rational) {
	if p.SyncPoint < 0 || rate.Num <= 0 || rate.Den <= 0 || p.TimeBase.Num <= 0 {
		return
	}
	// units converts a number of fields to the time base of the stream.
	field := avutil.Rational{Num: rate.Num, Den: rate.Den}.Mul(avutil.Rational{Num: 2, Den: 1}).Inverse()
	units := func(count int) int64 { return avutil.RescaleTime(int64(count), field, p.TimeBase) }
	if p.DTS != avutil.NoTimestamp {
		h.reference = p.DTS - units(p.SyncDistance)
	} else if h.reference != avutil.NoTimestamp {
		p.DTS = h.reference + units(p.SyncDistance)
	}
	if h.reference != avutil.NoTimestamp && p.PTS == avutil.NoTimestamp {
		p.PTS = p.DTS + units(p.DisplayDelay)
	}
	if p.SyncPoint > 0 {
		h.reference = p.DTS
	}
}

// Describe implements [avcodec.Describer].
func (h *parser) Describe(stream *avcodec.Parameters) bool {
	if h.current == nil {
		return false
	}
	s := h.current.SPS
	width, height := s.Size()
	// The file can have a smaller visible part than the codec.
	align := func(v int) int { return (v + 15) &^ 15 }
	if stream.Width <= 0 || stream.Height <= 0 || s.CropTop != 0 || s.CropLeft != 0 ||
		align(stream.Width) != align(width) || align(stream.Height) != align(height) ||
		stream.Width > width || stream.Height > height {
		stream.Width, stream.Height = width, height
	}
	color := s.Display.Color
	if color.Location != avutil.ChromaUnspecified {
		stream.Color.Location = color.Location
	}
	if s.Display.HasSignal {
		stream.Color.Range = color.Range
	}
	if s.Display.HasColor {
		stream.Color.Primaries, stream.Color.Transfer, stream.Color.Space = color.Primaries, color.Transfer, color.Space
	}
	stream.PixelFormat = pixelFormat(s, stream.Color)
	stream.SampleAspect = s.Display.Aspect
	stream.VideoDelay = max(stream.VideoDelay, h.delay.delay)
	stream.BitsPerRawSample = int(s.BitDepth)
	return stream.VideoDelay != 0 && s.HasRestrictions && s.ReorderFrames == stream.VideoDelay
}

// planarFormats gives the pixel formats for each bit depth, for the chroma formats 4:2:0, 4:2:2, 4:4:4 and RGB.
var planarFormats = map[uint8][4]avutil.PixelFormat{
	8: {avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P, avutil.PixelFormatGBRP},
	9: {avutil.PixelFormatYUV420P9LE, avutil.PixelFormatYUV422P9LE, avutil.PixelFormatYUV444P9LE, avutil.PixelFormatGBRP9LE},
	10: {
		avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV444P10LE, avutil.PixelFormatGBRP10LE,
	},
	12: {
		avutil.PixelFormatYUV420P12LE, avutil.PixelFormatYUV422P12LE, avutil.PixelFormatYUV444P12LE, avutil.PixelFormatGBRP12LE,
	},
	14: {
		avutil.PixelFormatYUV420P14LE, avutil.PixelFormatYUV422P14LE, avutil.PixelFormatYUV444P14LE, avutil.PixelFormatGBRP14LE,
	},
}

// pixelFormat returns the format of the decoded frames.
//
// Parameters:
//   - s: the sequence parameter set.
//   - color: the color properties of the stream.
func pixelFormat(s *SPS, color avutil.Color) avutil.PixelFormat {
	formats, known := planarFormats[s.BitDepth]
	if !known {
		return avutil.PixelNone
	}
	chroma := max(int(s.ChromaFormat), 1) - 1 // Gray pictures have empty chroma planes.
	switch {
	case s.ChromaFormat == 3 && color.Space == avutil.SpaceRGB:
		chroma = 3
	case s.BitDepth == 8 && color.Range == avutil.RangeFull:
		return [...]avutil.PixelFormat{
			avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUVJ422P, avutil.PixelFormatYUVJ444P,
		}[chroma]
	}
	return formats[chroma]
}

// readPicture reads the headers of a frame up to its first slice.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the frame.
func (h *parser) readPicture(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) {
	p.Picture, p.Key, p.Structure = avutil.PictureI, avcodec.KeyNo, avcodec.StructureUnknown
	h.messages = newMessages()

	units := nal.Units(data)
	if h.sizeBytes > 0 {
		units = nal.SizedUnits(data, h.sizeBytes)
	}
	for unit := range units {
		if len(unit) == 0 {
			continue
		}
		reference := unit[0]>>5&3 != 0
		switch kind := unit[0] & 0x1F; kind {
		case unitSPS:
			_ = h.sets.AddSPS(nal.Payload(unit, 1)[1:], false) // The parser ignores damaged parameter sets.
		case unitPPS:
			_ = h.sets.AddPPS(nal.Payload(unit, 1)[1:])
		case unitMessages:
			h.messages.add(nal.Payload(unit, 1)[1:], &h.sets)
		case unitSlice, unitPartitionA, unitKeySlice:
			// The commands for reference pictures are the last part that is important here.
			most := 60
			if reference && kind != unitKeySlice {
				most = 1000
			}
			h.readSlice(p, stream, nal.Payload(unit[:min(len(unit), most)], 1)[1:], kind == unitKeySlice, reference)
			return
		}
	}
}

// pictureTypes gives the type of a picture for each code.
var pictureTypes = [...]avutil.PictureType{
	avutil.PictureP, avutil.PictureB, avutil.PictureI, avutil.PictureSP, avutil.PictureSI,
}

// readSlice reads the header of the first slice of a picture.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the slice without its unit header.
//   - first: true if the picture starts a new sequence.
//   - reference: true if other pictures use the picture.
func (h *parser) readSlice(p *avcodec.Parser, stream *avcodec.Parameters, data []byte, first, reference bool) {
	r := bitio.NewReader(data)
	r.UE() // The position of the first block.
	p.Picture = pictureTypes[r.UE()%5]
	if first {
		h.order.start()
	}
	if first || h.messages.recovery >= 0 {
		p.Key = avcodec.KeyYes
	}
	id := r.UE()
	if id >= mostPPS || h.sets.PPS[id] == nil {
		return
	}
	pps := h.sets.PPS[id]
	s := pps.SPS
	h.current = pps
	// Some streams do not mark the pictures at which a decoder can start.
	if s.ReferenceFrames <= 1 && pps.ReferenceCounts[0] <= 1 && p.Picture == avutil.PictureI {
		p.Key = avcodec.KeyYes
	}
	h.order.frameNumber = int(r.Bits(s.FrameNumberBits))

	p.CodedWidth, p.CodedHeight = 16*s.WidthInBlocks, 16*s.HeightInBlocks
	p.Width, p.Height = s.Size()
	p.Format = pixelFormat(s, avutil.Color{})
	stream.Profile, stream.Level = s.Grade(), avcodec.KnownGrade(int(s.Level))

	picture := fullFrame
	if s.FramesOnly {
		p.Order = avcodec.FieldProgressive
	} else if r.Flag() {
		if picture = topField; r.Flag() {
			picture = bottomField
		}
	}
	if first {
		r.UE() // The number of the picture.
	}
	h.readOrder(&r, pps, picture)
	fields, correct := h.order.calculate(s, picture, reference)
	if !correct {
		return
	}
	p.Number = min(fields[0], fields[1])

	reset := false
	if reference && !first {
		if reset, correct = h.hasReset(&r, p.Picture, picture); !correct {
			return
		}
	}
	top := fields[0]
	if picture == bottomField {
		top = 0
	}
	h.order.finish(reference, reset, top)
	if first {
		h.delay.reset()
	}
	if picture != bottomField || h.lastField != topField {
		h.delay.add(s, p.Number, p.Picture == avutil.PictureB)
	}

	h.messages.useTiming(s)
	h.setStructure(p, s, picture, fields)
	if s.HasTiming {
		units := int64(s.TimeScale)
		if build := h.messages.encoderBuild; build >= 0 && build < 44 {
			units *= 2 // Old versions of x264 wrote an incorrect value.
		}
		stream.FrameRate, _ = avutil.Reduce(units, int64(s.UnitsInTick)*2, 1<<30)
	}
}

// readOrder reads the position of the picture in the output order.
//
// Parameters:
//   - r: the header of the slice.
//   - pps: the parameter set.
//   - picture: the fields of the picture.
func (h *parser) readOrder(r *bitio.Reader, pps *PPS, picture structure) {
	s, hasDelta := pps.SPS, pps.HasOrderDelta && picture == fullFrame
	switch {
	case s.OrderType == 0:
		h.order.low = int(r.Bits(s.OrderBits))
		if hasDelta {
			h.order.bottomDelta = int(r.SE())
		}
	case s.OrderType == 1 && !s.OrderDeltaAlwaysZero:
		h.order.deltas[0] = int(r.SE())
		if hasDelta {
			h.order.deltas[1] = int(r.SE())
		}
	}
}

// hasReset tells if the picture starts the output order again. The function reads the header up to the commands for the
// reference pictures.
//
// Parameters:
//   - r: the header of the slice.
//   - kind: the type of the picture.
//   - picture: the fields of the picture.
func (h *parser) hasReset(r *bitio.Reader, kind avutil.PictureType, picture structure) (reset, correct bool) {
	pps := h.current
	predicted := kind == avutil.PictureP || kind == avutil.PictureSP
	bidirectional := kind == avutil.PictureB
	if pps.HasRedundantSlices {
		r.UE()
	}
	if bidirectional {
		r.Skip(1)
	}
	lists := 0
	counts := pps.ReferenceCounts
	if predicted {
		lists = 1
	} else if bidirectional {
		lists = 2
	}
	if lists > 0 && r.Flag() {
		for i := range lists {
			counts[i] = int(r.UE()) + 1
		}
	}
	most := 32
	if picture == fullFrame {
		most = 16
	}
	for i := range lists {
		if counts[i] > most {
			return false, false
		}
	}
	// The changes in the order of the reference pictures.
	for i := range lists {
		if !r.Flag() {
			continue
		}
		for n := 0; ; n++ {
			operation := r.UE()
			if operation == 3 {
				break
			}
			if operation > 3 || n >= counts[i] {
				return false, false
			}
			r.UE()
		}
	}
	if pps.Weighted && predicted || pps.WeightedBipred == 1 && bidirectional {
		skipWeights(r, counts[:lists], pps.SPS.ChromaFormat != 0)
	}
	if !r.Flag() {
		return false, true
	}
	const (
		end = iota
		shortToUnused
		shortToLong
		longToUnused
		mostLong
		resetAll
		currentToLong
	)
	for range 66 {
		if r.Left() < 1 {
			return false, false
		}
		operation := r.UE()
		switch operation {
		case end:
			return false, true
		case resetAll:
			return true, true
		case shortToUnused, longToUnused, mostLong, currentToLong:
			r.UE()
		case shortToLong:
			r.UE()
			r.UE()
		default:
			return false, false
		}
	}
	return false, true
}

// skipWeights reads the weights of the reference pictures.
//
// Parameters:
//   - r: the header of the slice.
//   - counts: the number of reference pictures in each list.
//   - hasChroma: true if the stream has chroma planes.
func skipWeights(r *bitio.Reader, counts []int, hasChroma bool) {
	r.UE()
	if hasChroma {
		r.UE()
	}
	for _, count := range counts {
		for range count {
			if r.Flag() {
				r.SE()
				r.SE()
			}
			if hasChroma && r.Flag() {
				for range 4 {
					r.SE()
				}
			}
		}
	}
}

// setStructure sets the fields that tell how to show the picture.
//
// Parameters:
//   - p: the parser.
//   - s: the sequence parameter set.
//   - picture: the fields of the picture.
//   - positions: the positions of the fields in the output order.
func (h *parser) setStructure(p *avcodec.Parser, s *SPS, picture structure, positions [2]int) {
	timed := s.HasPictureTiming && h.messages.timing != nil
	p.RepeatPict = 0
	if picture == fullFrame {
		p.RepeatPict = 1
	}
	if timed {
		// This is the number of fields minus one.
		p.RepeatPict = [...]int{1, 0, 0, 1, 1, 2, 2, 3, 5}[h.messages.structure]
	}
	if picture == fullFrame {
		p.Structure = avcodec.StructureFrame
		switch {
		case timed:
			switch p.Order = avcodec.FieldProgressive; h.messages.structure {
			case pictureTopBottom, pictureTopBottomTop:
				p.Order = avcodec.FieldTopTop
			case pictureBottomTop, pictureBottomTopBottom:
				p.Order = avcodec.FieldBottomBottom
			}
		case positions[0] < positions[1]:
			p.Order = avcodec.FieldTopTop
		case positions[0] > positions[1]:
			p.Order = avcodec.FieldBottomBottom
		case s.AdaptiveFields:
			p.Order = avcodec.FieldTopTop // The decoder has the same behavior.
		}
		return
	}
	p.Structure, p.Order = avcodec.StructureTopField, avcodec.FieldUnknown
	if picture == bottomField {
		p.Structure = avcodec.StructureBottomField
	}
	if h.lastField != 0 && h.lastField != picture && h.lastFieldNumber == h.order.frameNumber {
		if p.Order = avcodec.FieldTopTop; h.lastField == bottomField {
			p.Order = avcodec.FieldBottomBottom
		}
	}
	h.lastField, h.lastFieldNumber = picture, h.order.frameNumber
}

// searchState is the position of a finder in the pattern that it searches.
type searchState int

const (
	afterTwoZeros  searchState = iota // The next byte must be 1.
	afterOneZero                      // The next byte must be 0.
	afterFirstZero                    // The first zero of a possible start code was at the previous byte.
	_
	afterCode // The next byte is the type of a unit, after two zeros and a one.
	afterLongCode
	_
	searchZero

	// insideSlice is added to the state while the finder reads the position of the first block.
	insideSlice searchState = 8
)

// finder finds the end of a frame.
type finder struct {
	state     searchState
	sizeBytes int  // The number of bytes in the size of a unit, or zero for start codes.
	started   bool // The finder found the first slice of the frame.
	number    []byte
	lastBlock uint32
}

// find returns the position of the end of the frame, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (f *finder) find(data []byte) int {
	end := len(data) // The end of the unit, if the units have sizes.
	if f.sizeBytes > 0 {
		end = 0
	}
	for i := 0; i < len(data); i++ {
		if i >= end {
			size := 0
			for i = end; i < min(end+f.sizeBytes, len(data)); i++ {
				size = size<<8 | int(data[i])
			}
			if size == 0 || size > len(data)-i {
				return len(data)
			}
			end = i + size
			f.state = afterLongCode
		}
		b := data[i]
		switch {
		case f.state == searchZero:
			zero := bytes.IndexByte(data[i:end], 0)
			if zero < 0 {
				i = end - 1
				continue
			}
			i += zero
			f.state = afterFirstZero
		case f.state <= afterFirstZero:
			switch b {
			case 1:
				f.state ^= 5
			case 0:
				f.state >>= 1
			default:
				f.state = searchZero
			}
		case f.state <= afterLongCode:
			switch b & 0x1F {
			case unitMessages, unitSPS, unitPPS, unitDelimiter:
				if f.started {
					return f.end(i+1, end)
				}
				f.state = searchZero
			case unitSlice, unitPartitionA, unitKeySlice:
				f.state += insideSlice
			default:
				f.state = searchZero
			}
		default:
			f.number = append(f.number, b)
			r := bitio.NewReader(f.number)
			block := r.UE()
			if r.Left() <= 0 && len(f.number) <= 5 {
				continue // The number is not complete.
			}
			last, size := f.lastBlock, len(f.number)
			f.number = f.number[:0]
			f.lastBlock = block
			if f.started && block <= last {
				return f.end(i-size+1, end)
			}
			f.started = true
			f.state = searchZero
		}
	}
	if f.sizeBytes > 0 {
		return end
	}
	return avcodec.NotFound
}

// end returns the position of the end of the frame and prepares for the next frame.
//
// Parameters:
//   - position: the position after the header of the first unit that is not in the frame.
//   - unitEnd: the position of the end of the unit.
func (f *finder) end(position, unitEnd int) int {
	code := int(f.state & 5) // The number of bytes from the start of the unit.
	f.state, f.started = searchZero, false
	if f.sizeBytes > 0 {
		return unitEnd
	}
	return position - code
}
