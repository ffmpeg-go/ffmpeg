// VVC parser
// Copyright (C) 2021 Nuo Mi <nuomi2021@gmail.com>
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

// Ported to Go from libavcodec/vvc_parser.c, vvc/ps.c and vvc/dec.c in FFmpeg 9.1.

package vvc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vvc", Codecs: []avcodec.ID{avcodec.VVC}, New: func() avcodec.FrameParser { return newParser() },
	})
}

// parser finds the access units in a VVC stream. An access unit contains the pictures of all layers for one time.
type parser struct {
	stream       cbs.Stream
	syntax       *syntax
	combiner     avcodec.Combiner
	hasExtradata bool   // The parser already read the extradata.
	access       []byte // The pictures that the parser collected for the next access unit.

	// These fields are for the last picture. FFmpeg calculates the positions with 32 bits.
	layer     int
	position  int32 // The position in the output order.
	reference int32 // The position of the last picture that sets the high bits of the position.

	pps *RawPPS // The parameter sets of the last access unit, or nil.
	sps *RawSPS
}

// newParser makes a parser.
func newParser() *parser {
	h := &parser{syntax: newSyntax(), layer: math.MaxUint8, position: math.MaxInt32, reference: math.MaxInt32}
	h.stream = cbs.Stream{Codec: h.syntax, Types: []int{
		unitVPS, unitSPS, unitPPS, unitPictureHeader, unitDelimiter,
		unitTrailing, unitStepwise, unitDecodableLead, unitSkippedLead,
		unitRefreshLeading, unitRefresh, unitCleanRandom, unitGradual,
	}}
	return h
}

// Parse implements [avcodec.FrameParser].
func (h *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if len(stream.Extradata) > 0 && !h.hasExtradata {
		h.hasExtradata = true
		h.stream.Read(stream.Extradata, true) // The packets can contain correct headers. Thus an error is not important.
	}
	picture, used := h.combiner.Split(p, data, h.findEnd)
	if len(picture) == 0 {
		return nil, used
	}
	frame := h.add(p, stream, picture)
	if frame == nil && len(data) == 0 {
		frame, h.access = h.access, nil // This is the end of the stream.
	}
	return frame, used
}

// findEnd returns the position of the end of the picture, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (h *parser) findEnd(data []byte) int {
	const extra = 3 // The header of a unit and one byte.
	for i, state := range h.combiner.Codes(data, extra) {
		kind := int(state>>11) & 0x1F
		starts := false
		switch {
		case kind == unitPictureHeader, hasSlice(kind) && data[i]&0x80 != 0: // The header of the picture is in the slice.
			starts = h.combiner.Started
			h.combiner.Started = true
		case kind >= unitOperatingPoint && kind <= unitPrefixAPS, kind == unitDelimiter, kind == unitMessages,
			kind == unitReserved, kind == unitUnspecified, kind == unitUnspecified+1:
			starts = h.combiner.Started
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

// add adds a picture to the access unit. The result is the access unit if it is complete, or nil. The function also removes a
// damaged picture.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the picture.
func (h *parser) add(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) []byte {
	units, err := h.stream.Read(data, false)
	if err != nil {
		return nil
	}
	picture, slice := firstSlice(units)
	if picture == nil || slice == nil {
		return nil
	}
	pps := h.syntax.sets.pps[picture.PicParameterSetID]
	if pps == nil || h.syntax.sets.sps[pps.SeqParameterSetID] == nil {
		return nil
	}
	sps := h.syntax.sets.sps[pps.SeqParameterSetID]
	if h.access != nil {
		data = append(h.access, data...)
	}
	if !h.isStart(sps, picture, slice) {
		// The next call can change the memory of the data.
		h.access = append([]byte(nil), data...)
		return nil
	}
	h.access = nil
	h.pps, h.sps = pps, sps
	h.describePicture(p, stream, slice.NALUnitType)
	p.Picture = pictureType(units)
	return data
}

// firstSlice returns the first slice in the units and the header of its picture. They are nil if the units do not have them.
//
// Parameters:
//   - units: the units of the picture.
func firstSlice(units []cbs.Unit) (picture *RawPictureHeader, slice *RawSlice) {
	for _, u := range units {
		switch h := u.Content.(type) {
		case *RawPH:
			picture = &h.RawPictureHeader
		case *RawSlice:
			if h.PictureHeaderInSliceHeaderFlag {
				picture = &h.PictureHeader
			}
			return picture, h
		}
	}
	return picture, nil
}

// pictureType returns the type of a picture. It is the type of the slice that has the most possibilities for the prediction.
//
// Parameters:
//   - units: the units of the picture.
func pictureType(units []cbs.Unit) avutil.PictureType {
	least := sliceI
	for _, u := range units {
		if h, isSlice := u.Content.(*RawSlice); isSlice {
			least = min(least, h.SliceType)
		}
	}
	return [...]avutil.PictureType{sliceB: avutil.PictureB, sliceP: avutil.PictureP, sliceI: avutil.PictureI}[least]
}

// isStart tells if a picture starts an access unit. FFmpeg returns the pictures that it collected together with that picture.
//
// Parameters:
//   - sps: the sequence of the picture.
//   - picture: the header of the picture.
//   - slice: the first slice of the picture.
func (h *parser) isStart(sps *RawSPS, picture *RawPictureHeader, slice *RawSlice) bool {
	position := h.outputPosition(sps, picture, slice.NALUnitType)
	starts := slice.NuhLayerID <= h.layer || position != h.position
	h.layer, h.position = slice.NuhLayerID, position
	isLeading := slice.NALUnitType == unitDecodableLead || slice.NALUnitType == unitSkippedLead
	if slice.NuhTemporalIDPlus1 == 1 && !picture.NonRefPicFlag && !isLeading {
		h.reference = position
	}
	return starts
}

// outputPosition calculates the position of a picture in the output order.
//
// Parameters:
//   - sps: the sequence of the picture.
//   - picture: the header of the picture.
//   - kind: the type of the slices.
func (h *parser) outputPosition(sps *RawSPS, picture *RawPictureHeader, kind int) int32 {
	size := int32(1) << uint(sps.pocBits())
	low := int32(picture.PicOrderCntLsb)
	if picture.POCMsbCyclePresentFlag {
		return int32(picture.POCMsbCycleVal)*size + low
	}
	if isRefresh(kind) {
		return low
	}
	last := h.reference & (size - 1)
	high := h.reference - last
	switch {
	case low < last && last-low >= size/2:
		high += size
	case low > last && low-last > size/2:
		high -= size
	}
	return high + low
}

// describePicture sets the properties of a picture and of the stream.
//
// Parameters:
//   - p: the parser.
//   - stream: the format of the stream.
//   - kind: the type of the slices.
func (h *parser) describePicture(p *avcodec.Parser, stream *avcodec.Parameters, kind int) {
	p.Key = avcodec.KeyNo
	if kind >= unitRefreshLeading && kind <= unitGradual {
		p.Key = avcodec.KeyYes
	}
	p.Structure = avcodec.StructureFrame
	if p.Format = h.sps.pixelFormat(); h.sps.BitdepthMinus8 > 2 {
		p.Format = avutil.PixelNone // The parser of FFmpeg does not know the formats with 12 bits.
	}
	p.CodedWidth, p.CodedHeight = h.pps.PicWidthInLumaSamples, h.pps.PicHeightInLumaSamples
	p.Width, p.Height = h.visibleSize()

	stream.Profile = avcodec.KnownGrade(h.sps.ProfileTierLevel.GeneralProfileIDC)
	stream.Level = avcodec.KnownGrade(h.sps.ProfileTierLevel.GeneralLevelIDC)
	if t := &h.sps.Timing; h.sps.TimingHRDParamsPresentFlag && t.NumUnitsInTick != 0 && t.TimeScale != 0 {
		stream.FrameRate, _ = avutil.Reduce(int64(t.TimeScale), int64(t.NumUnitsInTick), 1<<30)
	}
}

// visibleSize returns the size of the visible part of the picture.
func (h *parser) visibleSize() (width, height int) {
	w := &h.pps.ConformanceWindow
	stepX, stepY := h.sps.chromaStep()
	return h.pps.PicWidthInLumaSamples - (w.LeftOffset+w.RightOffset)*stepX,
		h.pps.PicHeightInLumaSamples - (w.TopOffset+w.BottomOffset)*stepY
}

// Describe implements [avcodec.Describer]. It gives the values of the decoder.
func (h *parser) Describe(stream *avcodec.Parameters) bool {
	if h.sps == nil {
		return false
	}
	stream.Width, stream.Height = h.visibleSize()
	stream.PixelFormat = h.sps.pixelFormat()
	stream.VideoDelay = 0
	if h.sps.DPBParams[h.sps.MaxSublayersMinus1].MaxNumReorderPics > 0 {
		stream.VideoDelay = 1
	}
	v := &h.sps.VUI
	stream.SampleAspect = nal.Aspect(v.AspectRatioIDC, v.SARWidth, v.SARHeight)
	stream.Color = avutil.Color{Range: avutil.RangeLimited}
	if v.ColourDescriptionPresentFlag {
		stream.Color.Primaries = avutil.KnownColor[avutil.ColorPrimaries](v.ColourPrimaries)
		stream.Color.Transfer = avutil.KnownColor[avutil.ColorTransfer](v.TransferCharacteristics)
		stream.Color.Space = avutil.KnownColor[avutil.ColorSpace](v.MatrixCoeffs)
		if v.FullRangeFlag {
			stream.Color.Range = avutil.RangeFull
		}
	}
	return true
}

// pixelFormats gives the format of the decoded frames for each format of the chroma and for 8, 10 or 12 bits.
var pixelFormats = [4][3]avutil.PixelFormat{
	{avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY10LE, avutil.PixelFormatGRAY12LE},
	{avutil.PixelFormatYUV420P, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV420P12LE},
	{avutil.PixelFormatYUV422P, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV422P12LE},
	{avutil.PixelFormatYUV444P, avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV444P12LE},
}

// pixelFormat returns the format of the decoded frames. It is [avutil.PixelNone] if FFmpeg does not have the format.
func (h *RawSPS) pixelFormat() avutil.PixelFormat {
	if depth := h.BitdepthMinus8; depth <= 4 && depth%2 == 0 {
		return pixelFormats[h.ChromaFormatIDC][depth/2]
	}
	return avutil.PixelNone
}
