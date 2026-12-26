// Conversion of the frames and of their side data
// Copyright (C) 2005  Mans Rullgard <mans@mansr.com>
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

// Ported to Go from libavcodec/libx264.c and libavcodec/atsc_a53.c in FFmpeg 9.1.

package libx264

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/x264"
)

// These are the types of the messages in the stream.
const (
	messageRegistered   = 4 // The syntax is from an organization with a number.
	messageUnregistered = 5 // Only the sender knows the syntax.
)

// macroblock is the width and the height of a macroblock in pixels.
const macroblock = 16

// newPicture converts a frame.
//
// Parameters:
//   - frame: the frame.
func (e *encoder) newPicture(frame *avutil.Frame) (*x264.Picture, error) {
	p := &x264.Picture{PTS: frame.PTS, Format: e.settings.Format, Opaque: frame.Duration}
	if len(frame.Data) < e.format.Planes() {
		return nil, avutil.ErrInvalidData
	}
	for i := range e.format.Planes() {
		p.Planes[i], p.Strides[i] = frame.Data[i], frame.Linesize[i]
	}
	switch frame.Picture {
	case avutil.PictureI:
		if p.Type = x264.TypeKeyframe; e.options.forcedIDR {
			p.Type = x264.TypeIDR
		}
	case avutil.PictureP:
		p.Type = x264.TypeP
	case avutil.PictureB:
		p.Type = x264.TypeB
	}
	e.reconfigure(frame)

	if captions, found := avutil.FindFrameData[avcodec.FrameCaptions](frame.SideData); found && e.options.captions {
		p.Messages = append(p.Messages, x264.Message{Type: messageRegistered, Data: captionMessage(captions.Data)})
	}
	if e.options.userData {
		for _, data := range frame.SideData {
			if user, isUserData := data.(avcodec.FrameUserData); isUserData {
				p.Messages = append(p.Messages, x264.Message{Type: messageUnregistered, Data: []byte(user.Data)})
			}
		}
	}
	regions, found := avutil.FindFrameData[*avutil.RegionsOfInterest](frame.SideData)
	if !found {
		return p, nil
	}
	switch {
	case e.settings.Rate.AQ == x264.AQNone:
		e.warnRegions("Adaptive quantization must be enabled to use ROI encoding, skipping ROI.")
	case frame.Interlaced:
		e.warnRegions("interlaced_frame not supported for ROI encoding yet, skipping ROI.")
	default:
		var err error
		if p.QuantizerOffsets, err = e.quantizerOffsets(regions.Regions, frame.Width, frame.Height); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// warnRegions tells the user one time that the encoder ignores the regions of interest.
//
// Parameters:
//   - reason: the reason.
func (e *encoder) warnRegions(reason string) {
	if !e.warned {
		e.warned = true
		e.warnings(reason)
	}
}

// captionMessage makes a message with closed captions of ATSC A/53.
//
// Parameters:
//   - captions: the captions. Each one has three bytes.
func captionMessage(captions string) []byte {
	const country, provider, captionType = "\xB5", "\x00\x31", "\x03"
	const captionSize, mostCaptions = 3, 0x1F
	count := byte(len(captions)/captionSize)&mostCaptions | 0x40
	return []byte(country + provider + "GA94" + captionType + string([]byte{count, 0}) + captions + "\xFF")
}

// quantizerOffsets returns the change of the quantizer for each macroblock.
//
// Parameters:
//   - regions: the regions. If two regions have a common part, the first one applies.
//   - width, height: the size of the frame.
func (e *encoder) quantizerOffsets(regions []avutil.RegionOfInterest, width, height int) ([]float32, error) {
	columns, rows := (width+macroblock-1)/macroblock, (height+macroblock-1)/macroblock
	// An interlaced picture has an even number of rows.
	offsets := make([]float32, columns*((rows+1)&^1))
	limit := float32(51 + 6*(e.settings.Depth-8))
	for i := len(regions) - 1; i >= 0; i-- {
		r := &regions[i]
		if r.Offset.Den == 0 {
			return nil, errors.New("AVRegionOfInterest.qoffset.den must not be zero.")
		}
		top, bottom := min(rows, r.Top/macroblock), min(rows, (r.Bottom+macroblock-1)/macroblock)
		if e.settings.Interlaced && top < bottom {
			// The two rows of a pair of macroblocks can contain the two fields, thus both rows need the offset.
			top, bottom = top&^1, (bottom+1)&^1
		}
		left, right := min(columns, r.Left/macroblock), min(columns, (r.Right+macroblock-1)/macroblock)
		offset := float32(r.Offset.Num) / float32(r.Offset.Den)
		offset = min(max(float32(offset*limit), -limit), limit)
		for y := top; y < bottom; y++ {
			for x := left; x < right; x++ {
				offsets[y*columns+x] = offset
			}
		}
	}
	return offsets, nil
}

// packings has the number of the arrangement in the standard for each type of stereo picture.
var packings = map[avcodec.StereoType]int{
	avcodec.StereoCheckerboard: 0, avcodec.StereoColumns: 1, avcodec.StereoLines: 2, avcodec.StereoSideBySide: 3,
	avcodec.StereoTopBottom: 4, avcodec.StereoFrameSequence: 5, avcodec.Stereo2D: 6,
}

// reconfigure changes the settings of the encoder to the properties of a frame.
//
// Parameters:
//   - frame: the frame.
func (e *encoder) reconfigure(frame *avutil.Frame) {
	p, r := e.settings, &e.settings.Rate
	// set changes one setting. The encoder ignores the changes that are not possible, thus an error is not important.
	set := func(isDifferent bool, change func()) {
		if isDifferent {
			change()
			_ = e.encoder.Reconfigure(p)
		}
	}
	if o := &e.options; o.avcIntraClass < 0 {
		// The options for x264 can have other values than the options of the codec. The options of the codec have priority here.
		aspect, u := e.parameters.SampleAspect, &p.Usability
		set(u.SampleHeight*aspect.Num != aspect.Den*u.SampleWidth, func() { u.SampleWidth, u.SampleHeight = aspect.Num, aspect.Den })
		set(r.BufferSize != o.bufferSize/1000 || r.BufferRate != o.bufferRate/1000, func() {
			r.BufferSize, r.BufferRate = o.bufferSize/1000, o.bufferRate/1000
		})
		set(o.quality >= 0 && r.Method == x264.RateConstantQuality && r.Quality != o.quality, func() { r.Quality = o.quality })
		set(r.Method == x264.RateConstantQuantizer && o.quantizer >= 0 && r.Quantizer != o.quantizer, func() { r.Quantizer = o.quantizer })
		set(o.qualityMax >= 0 && r.QualityMax != o.qualityMax, func() { r.QualityMax = o.qualityMax })
		set(p.Interlaced && p.TopFieldFirst != frame.TopFieldFirst, func() { p.TopFieldFirst = frame.TopFieldFirst })
	}
	if stereo, found := avutil.FindFrameData[avcodec.FrameStereo3D](frame.SideData); found {
		packing, isKnown := packings[stereo.Type]
		if inverted := stereo.Flags&1 != 0; inverted || !isKnown {
			packing = -1
		}
		set(packing != p.FramePacking, func() { p.FramePacking = packing })
	}
}
