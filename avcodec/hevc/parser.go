// HEVC parser
// Copyright (C) 2012 - 2013 Guillaume Martres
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

// Ported to Go from libavcodec/hevc/parser.c, hevc/sei.c and hevc/hevcdec.c in FFmpeg 9.1.

package hevc

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "hevc", Codecs: []avcodec.ID{avcodec.HEVC}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// These are the types of messages (SEI).
const (
	messagePictureTiming = 1
	messageActiveSets    = 129
	messageTransfer      = 147
	messageDisplays      = 176
)

// parser finds the frames in an HEVC stream.
type parser struct {
	combiner  avcodec.Combiner
	sets      ParameterSets
	current   *SPS // The parameter set of the last picture, or nil.
	described *SPS // The parameter set in the last call of Describe.
	started   bool
	sizeBytes int // The number of bytes in the size of a NAL unit. It is zero if the stream has start codes.

	activeSPS uint32               // The parameter set for the messages.
	structure int                  // How to show the picture, or zero if it is not known.
	transfer  avutil.ColorTransfer // A better transfer function than the one in the parameter set, or zero.
	views     [2]uint32            // The numbers of the left view and the right view.
	hasViews  bool
	reference int // The position in the output order of the last picture that sets the high bits.
}

// Parse implements [avcodec.FrameParser].
func (h *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if !h.started {
		h.started = true
		h.sizeBytes = AddExtradata(stream.Extradata, h.add)
	}
	frame, used := h.combiner.Split(p, data, h.findEnd)
	if len(frame) > 0 {
		h.readPicture(p, stream, frame)
	}
	return frame, used
}

// isSlice tells if a unit contains a part of a picture.
//
// Parameters:
//   - kind: the type of the unit.
func isSlice(kind byte) bool {
	return kind <= unitSkippedLeadRef || kind >= unitBrokenLink && kind <= unitCleanRandom
}

// findEnd returns the position of the end of the frame, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (h *parser) findEnd(data []byte) int {
	const extra = headerSize + 1
	for i, state := range h.combiner.Codes(data, extra) {
		kind, layer := byte(state>>17)&0x3F, state>>11&0x3F
		if layer > 0 {
			continue
		}
		starts := false
		switch {
		case kind >= unitVPS && kind <= unitEndOfBitstream, kind == unitMessages, kind >= 41 && kind <= 44, kind >= 48 && kind <= 55:
			starts = h.combiner.Started
		case isSlice(kind) && data[i]&0x80 != 0: // This is the first slice of a picture.
			starts = h.combiner.Started
			h.combiner.Started = true
		}
		if starts {
			h.combiner.Started = false
			size := 3 // The size of the start code.
			if state>>48&0xFF == 0 {
				size = 4
			}
			return i + 1 - extra - size
		}
	}
	return avcodec.NotFound
}

// add reads a unit with a parameter set or with messages.
//
// Parameters:
//   - unit: the NAL unit.
func (h *parser) add(unit []byte) error {
	if len(unit) <= headerSize {
		return nil
	}
	if unitType(unit) == unitMessages {
		h.readMessages(nal.Payload(unit, headerSize)[headerSize:])
		return nil
	}
	return h.sets.Add(unit)
}

// These are the values that parser.structure can have, together with the values of [avcodec.PictureStructure].
const (
	pictureTwoTimes   = 7
	pictureThreeTimes = 8
)

// readMessages reads the messages of one NAL unit.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (h *parser) readMessages(payload []byte) {
	for kind, data := range nal.Messages(payload) {
		r := bitio.NewReader(data)
		switch kind {
		case messagePictureTiming:
			s := h.sets.SPS[h.activeSPS]
			if s == nil {
				return
			}
			if !s.HasFieldInfo {
				continue
			}
			switch code := int(r.Bits(4)); code {
			case 1, 9, 11:
				h.structure = int(avcodec.StructureTopField)
			case 2, 10, 12:
				h.structure = int(avcodec.StructureBottomField)
			case pictureTwoTimes, pictureThreeTimes:
				h.structure = code
			default:
				h.structure = int(avcodec.StructureUnknown)
			}
		case messageActiveSets:
			r.Skip(6)
			count, id := r.UE(), r.UE()
			if count > 15 || id >= mostSPS {
				return
			}
			h.activeSPS = id
		case messageTransfer:
			h.transfer = nal.KnownColor[avutil.ColorTransfer](r.Bits(8))
		case messageDisplays:
			h.readDisplays(&r)
		}
	}
}

// readDisplays reads the message that tells which views are for the left eye and the right eye.
//
// Parameters:
//   - r: the message.
func (h *parser) readDisplays(r *bitio.Reader) {
	const most = 31
	if r.UE() > most || r.Flag() && r.UE() > most || r.UE() > most {
		return
	}
	h.views, h.hasViews = [2]uint32{r.UE(), r.UE()}, true
}

// readPicture reads the headers of a frame up to its first slice.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the frame.
func (h *parser) readPicture(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) {
	p.Picture, p.Key, p.Structure = avutil.PictureI, avcodec.KeyNo, avcodec.StructureUnknown

	units := nal.Units(data)
	if h.sizeBytes > 0 {
		units = nal.SizedUnits(data, h.sizeBytes)
	}
	for unit := range units {
		if len(unit) <= headerSize || unitLayer(unit) > 0 {
			continue
		}
		if !isSlice(unitType(unit)) {
			_ = h.add(unit) // The parser ignores damaged parameter sets.
			continue
		}
		switch h.structure {
		case pictureTwoTimes:
			p.RepeatPict = 1
		case pictureThreeTimes:
			p.RepeatPict = 2
		}
		// The first part of the header is sufficient.
		if h.readSlice(p, stream, nal.Payload(unit[:min(len(unit), 64)], headerSize)) {
			return
		}
	}
}

// pictureTypes gives the type of a picture for each code.
var pictureTypes = [...]avutil.PictureType{avutil.PictureB, avutil.PictureP, avutil.PictureI}

// readSlice reads the header of a slice. The result is false if the header depends on the slice before it.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - unit: the start of the unit.
func (h *parser) readSlice(p *avcodec.Parser, stream *avcodec.Parameters, unit []byte) bool {
	kind := unitType(unit)
	r := bitio.NewReader(unit[headerSize:])
	isFirst := r.Flag()
	if h.structure < pictureTwoTimes {
		// FFmpeg uses the same number for the field order, although its values have a different meaning.
		p.Structure, p.Order = avcodec.PictureStructure(h.structure), avcodec.FieldOrder(h.structure)
	}
	if kind >= unitBrokenLink && kind <= unitKeyLast {
		p.Key = avcodec.KeyYes
		r.Skip(1)
	}
	id := r.UE()
	if id >= mostPPS || h.sets.PPS[id] == nil {
		return true
	}
	pps := h.sets.PPS[id]
	s := pps.SPS
	h.current = s
	p.CodedWidth, p.CodedHeight, p.Format = s.Width, s.Height, s.Format
	p.Width, p.Height = s.Size(true)
	stream.Profile, stream.Level = avcodec.KnownGrade(s.Profile), avcodec.KnownGrade(s.Level)
	if rate := s.FrameRate(); rate.Num > 0 {
		stream.FrameRate = rate
	}

	if !isFirst {
		if pps.DependentSlices && r.Flag() {
			return false
		}
		if int(r.Bits(bits.Len(uint(s.Blocks-1)))) >= s.Blocks {
			return true
		}
	}
	r.Skip(pps.ExtraHeaderBits)
	code := r.UE()
	if int(code) >= len(pictureTypes) {
		return true
	}
	p.Picture = pictureTypes[code]
	if pps.HasOutputFlag {
		r.Skip(1)
	}
	if s.SeparatePlanes {
		r.Skip(2)
	}
	p.Number = 0
	if kind != unitInstantRefresh && kind != unitInstantLast {
		p.Number = pictureOrder(h.reference, int(r.Bits(s.OrderBits)), s.OrderBits, kind)
	}
	if isOrderReference(int(unit[1]&7)-1, kind) {
		h.reference = p.Number
	}
	return true
}

// isOrderReference tells if a picture gives the high bits of the positions to the next pictures. The pictures of higher temporal
// layers, and those that a decoder can drop, do not do this.
//
// Parameters:
//   - layer: the temporal layer.
//   - kind: the type of the unit.
func isOrderReference(layer int, kind byte) bool {
	isLeading := kind >= unitDecodableLeading && kind <= unitSkippedLeadRef
	isDropped := kind == unitTrailing || kind == unitTemporalSwitch || kind == unitStepSwitch
	return layer == 0 && !isLeading && !isDropped
}

// pictureOrder calculates the position of a picture in the output order.
//
// Parameters:
//   - reference: the position of the last picture for which [isOrderReference] is true.
//   - low: the low bits of the position.
//   - lowBits: the number of those bits.
//   - kind: the type of the unit.
func pictureOrder(reference, low, lowBits int, kind byte) int {
	if kind >= unitBrokenLink && kind <= unitBrokenLinkEnd {
		return low
	}
	size := 1 << lowBits
	last := reference % size
	high := reference - last
	switch {
	case low < last && last-low >= size/2:
		high += size
	case low > last && low-last > size/2:
		high -= size
	}
	return high + low
}

// alphaFormats gives the format with transparency for the formats that have one.
var alphaFormats = map[avutil.PixelFormat]avutil.PixelFormat{
	avutil.PixelFormatYUV420P:     avutil.PixelFormatYUVA420P,
	avutil.PixelFormatYUVJ420P:    avutil.PixelFormatYUVA420P,
	avutil.PixelFormatYUV420P10LE: avutil.PixelFormatYUVA420P10LE,
	avutil.PixelFormatYUV422P:     avutil.PixelFormatYUVA422P,
	avutil.PixelFormatYUV422P10LE: avutil.PixelFormatYUVA422P10LE,
	avutil.PixelFormatYUV422P12LE: avutil.PixelFormatYUVA422P12LE,
	avutil.PixelFormatYUV444P:     avutil.PixelFormatYUVA444P,
	avutil.PixelFormatYUV444P10LE: avutil.PixelFormatYUVA444P10LE,
	avutil.PixelFormatYUV444P12LE: avutil.PixelFormatYUVA444P12LE,
}

// Describe implements [avcodec.Describer].
func (h *parser) Describe(stream *avcodec.Parameters) bool {
	s := h.current
	if s == nil {
		// There is no picture yet. The extradata can have the properties.
		if s = h.sets.first(); s == nil {
			return false
		}
		stream.Profile, stream.Level = avcodec.KnownGrade(s.Profile), avcodec.KnownGrade(s.Level)
	}
	stream.Width, stream.Height = s.Size(false)
	stream.PixelFormat = s.Format
	if h.current != nil && s.VPS.HasAlpha() {
		if format, found := alphaFormats[s.Format]; found {
			stream.PixelFormat = format
		}
	}
	if s != h.described {
		stream.VideoDelay = s.ReorderFrames // The demuxer can correct this value later.
		h.described = s
	}
	stream.SampleAspect = s.Display.Aspect
	stream.Color = s.Display.Color
	if !s.Display.HasSignal {
		stream.Color.Range = avutil.RangeLimited
	}
	if h.transfer != 0 {
		stream.Color.Transfer = h.transfer
	}
	return true
}

// Properties contains the information that a decoder finds in the extradata and that is not in [avcodec.Parameters].
type Properties struct {
	CodedWidth, CodedHeight int
	Views                   []uint32 // The numbers of the views in a stream with more than one view.
	Positions               []int    // The eye for each view: 1 for left, 2 for right and 3 if it is not known.
}

// ReadProperties reads the extradata of a stream. The result is empty if the extradata has no parameter sets.
//
// Parameters:
//   - extradata: the extradata.
func ReadProperties(extradata []byte) (p Properties) {
	h := &parser{}
	AddExtradata(extradata, h.add)
	if s := h.sets.first(); s != nil {
		p.CodedWidth, p.CodedHeight = s.Width, s.Height
		if s.VPS.Layers < 2 && s.VPS.ViewIDs[0] == 0 {
			return p // This is an ordinary stream.
		}
		for _, id := range s.VPS.ViewIDs[:s.VPS.Layers] {
			p.Views = append(p.Views, id)
			if !h.hasViews {
				continue
			}
			position := 3
			if id == h.views[0] {
				position = 1
			} else if id == h.views[1] {
				position = 2
			}
			p.Positions = append(p.Positions, position)
		}
	}
	return p
}
