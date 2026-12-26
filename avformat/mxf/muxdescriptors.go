// Descriptors of the MXF muxers
// Copyright (c) 2008 GUCAS, Zhentan Feng <spyfeng at gmail dot com>
// Copyright (c) 2008 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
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

// Ported to Go from libavformat/mxfenc.c in FFmpeg 9.1.

package mxf

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// newDescriptor returns the properties that all descriptors have.
//
// Parameters:
//   - t: the track.
func (m *muxer) newDescriptor(t *outputTrack) properties {
	p := newProperties(descriptorSet, t.Index)
	p.numbers(0x3006, t.Index+2)
	rate := m.base.Inverse()
	if t.isPCM() && !m.d10 {
		rate = avutil.Rational{Num: t.SampleRate, Den: 1}
	}
	p.rational(0x3001, rate)
	p.label(0x3004, t.container)
	return p
}

// describeData returns the descriptor for data that belongs to the pictures. It is a function of an [essence].
func (m *muxer) describeData(t *outputTrack) []byte {
	return longSet(keyDataDescriptor, m.newDescriptor(t))
}

// soundProperties returns the properties that all audio descriptors have.
//
// Parameters:
//   - t: the track.
func (m *muxer) soundProperties(t *outputTrack) properties {
	p := m.newDescriptor(t)
	if m.atom {
		p.long(0x3002, m.bodySize/int64(m.unitSize))
	}
	p.bytes(0x3D02, 1) // The audio has the same clock as the video.
	p.numbers(0x3D03, t.SampleRate, 1)
	channels := t.Layout.Channels
	if m.d10 {
		p.bytes(0x3D04, 0) // The reference level.
		if m.channels >= 0 {
			channels = m.channels
		}
		m.checkChannels(t.Layout.Channels, channels)
	}
	p.numbers(0x3D07, channels)
	p.numbers(0x3D01, t.ID.BitsPerSample())
	return p
}

// checkChannels makes messages if the number of channels is not correct for D-10 files.
//
// Parameters:
//   - present: the number of channels in the stream.
//   - declared: the number for the header.
func (m *muxer) checkChannels(present, declared int) {
	if m.shownWarnings {
		return
	}
	if declared < present {
		m.out.Warn("The option d10_channelcount is smaller than the number of channels. A player will ignore some channels.")
	}
	if declared != 4 && declared != 8 {
		m.out.Warn("The standard for D-10 files permits only 4 or 8 channels. Use the option d10_channelcount to change the number in the header.")
	}
}

// waveProperties returns the properties for audio with the structure of a WAV file.
//
// Parameters:
//   - t: the track.
func (m *muxer) waveProperties(t *outputTrack) properties {
	p := m.soundProperties(t)
	p.halves(0x3D0A, uint16(t.BlockAlign))
	p.numbers(0x3D09, t.BlockAlign*t.SampleRate)
	return p
}

// describeSound returns the descriptor for D-10 audio. It is a function of an [essence].
func (m *muxer) describeSound(t *outputTrack) []byte {
	return longSet(keySoundDescriptor, m.soundProperties(t))
}

// describeWave returns the descriptor for the audio of an OPAtom file. It is a function of an [essence].
func (m *muxer) describeWave(t *outputTrack) []byte {
	return longSet(keyWaveDescriptor, m.waveProperties(t))
}

// describeAES3 returns the descriptor for the audio of a usual file. It is a function of an [essence].
func (m *muxer) describeAES3(t *outputTrack) []byte {
	return longSet(keyAES3Descriptor, m.waveProperties(t))
}

// describePicture returns the descriptor for video, and the set with more information if the codec has one. It is a function of
// an [essence].
func (m *muxer) describePicture(t *outputTrack) []byte {
	p := m.newDescriptor(t)
	m.pictureSize(t, &p)
	format := t.PixelFormat.Descriptor()
	if t.picture == keyRGBDescriptor {
		depth := byte(format.Component[0].Depth)
		layout := ul{'R', depth, 'G', depth, 'B', depth}
		p.label(0x3401, layout)
		p.numbers(0x3406, 1<<depth-1)
		p.numbers(0x3407, 0)
	} else {
		m.componentProperties(t, &p)
	}
	if t.signal != 0 {
		p.bytes(0x3215, t.signal)
	}
	p.bytes(0x320C, byte(t.shift())) // The layout: complete pictures, or two fields.
	top, bottom := t.firstLines()
	p.numbers(0x320D, 2, 4, top, bottom)
	p.rational(0x320E, t.aspect)
	if u, found := findLabel(primaries, t.Color.Primaries); found {
		p.label(0x3219, u)
	}
	if u, found := findLabel(transfers, t.Color.Transfer); found {
		p.label(0x3210, u)
	}
	if u, found := findLabel(spaces, t.Color.Space); found {
		p.label(0x321A, u)
	}
	p.label(0x3201, t.codec)
	displayProperties(t, &p)
	if t.interlaced && t.first != 0 {
		p.bytes(0x3212, t.first)
	}
	if t.details != noSubset {
		p.labels(0x8100, identifier(t.details, 0))
	}
	if t.picture == keyMPEGDescriptor {
		mpegProperties(t, &p)
	}
	b := longSet(t.picture, p)
	switch t.details {
	case h264Set:
		b = append(b, describeH264(t)...)
	case jpeg2000Set:
		b = append(b, describeJPEG2000(t)...)
	case ffv1Set:
		b = append(b, describeFFV1(t)...)
	}
	return b
}

// shift returns 1 if the height in the descriptor is the height of a field, and zero if it is the height of the picture.
func (t *outputTrack) shift() int {
	if t.interlaced {
		return 1
	}
	return 0
}

// pictureSize adds the size of the picture.
//
// Parameters:
//   - t: the track.
//   - p: the properties.
func (m *muxer) pictureSize(t *outputTrack, p *properties) {
	width, height, shift := t.Width, t.Height, t.shift()
	if t.ID == "dvvideo" { // The width in the stream is smaller, because the pixels are not square.
		switch height {
		case 1080:
			width = 1920
		case 720:
			width = 1280
		}
	}
	storedWidth, storedHeight := width, height
	if t.ID == avcodec.MPEG2Video || t.ID == avcodec.H264 || t.ID == "dnxhd" && t.codec[13] >= dnxhrFirst-dnxhdBase {
		storedWidth, storedHeight = (width+15)&^15, (height+15)&^15
	}
	p.numbers(0x3203, storedWidth)
	p.numbers(0x3202, storedHeight>>shift)
	if m.d10 {
		p.numbers(0x3216, 0) // The position of the second field.
		p.numbers(0x3213, 0) // The space at the start of a picture.
		p.numbers(0x3214, 0) // The space at the end.
	}
	p.numbers(0x3205, width)
	p.numbers(0x3204, height>>shift)
	p.numbers(0x3206, 0)
	p.numbers(0x3207, 0)
	p.numbers(0x3209, width)
	visible := height
	switch height { // These pictures have lines with data at the top.
	case 608:
		visible = 576
	case 512:
		visible = 486
	}
	p.numbers(0x3208, visible>>shift)
	p.numbers(0x320A, 0)
	p.numbers(0x320B, (height-visible)>>shift)
	if t.interlaced {
		p.numbers(0x3217, -((height - visible) & 1))
	}
}

// componentProperties adds the properties of a picture with luma and chroma.
//
// Parameters:
//   - t: the track.
//   - p: the properties.
func (m *muxer) componentProperties(t *outputTrack, p *properties) {
	format := t.PixelFormat.Descriptor()
	depth := format.Component[0].Depth
	p.numbers(0x3301, depth)
	p.numbers(0x3302, 1<<format.ChromaShiftX)
	p.numbers(0x3308, 1<<format.ChromaShiftY)

	siting := byte(0xFF)
	switch t.chromaLocation(format) {
	case avutil.ChromaTopleft:
		siting = 0
	case avutil.ChromaLeft:
		siting = 6
	case avutil.ChromaTop:
		siting = 1
	case avutil.ChromaCenter:
		siting = 3
	}
	if m.d10 {
		siting = 0
	}
	p.bytes(0x3303, siting)
	p.halves(0x3307, 0) // The number of bits between the pixels.

	switch t.Color.Range {
	case avutil.RangeUnknown:
	case avutil.RangeLimited:
		p.numbers(0x3304, 1<<(depth-4))
		p.numbers(0x3305, 235<<(depth-8))
		p.numbers(0x3306, 14<<(depth-4)+1)
	default:
		p.numbers(0x3304, 0)
		p.numbers(0x3305, 1<<depth-1)
		p.numbers(0x3306, 1<<depth)
	}
}

// chromaLocation returns the position of the chroma samples. If the stream does not have it, the result is the usual position.
//
// Parameters:
//   - format: the pixel format of the track.
func (t *outputTrack) chromaLocation(format *avutil.PixelDescriptor) avutil.ChromaLocation {
	switch {
	case t.Color.Location != avutil.ChromaUnspecified:
		return t.Color.Location
	case format.ChromaShiftY == 0:
		return avutil.ChromaTopleft
	case format.ChromaShiftX == 1 && format.ChromaShiftY == 1 && t.ID == avcodec.MPEG2Video && t.FieldOrder != avcodec.FieldProgressive:
		return avutil.ChromaLeft
	}
	return avutil.ChromaUnspecified
}

// firstLines returns the numbers of the first lines of the two fields in the video signal.
func (t *outputTrack) firstLines() (top, bottom int) {
	isDV := t.ID == "dvvideo"
	switch t.Height {
	case 576:
		if top, bottom = 23, 336; isDV {
			bottom = 335
		}
	case 608:
		top, bottom = 7, 320
	case 480:
		if top, bottom = 20, 283; isDV {
			bottom = 285
		}
	case 512:
		top, bottom = 7, 270
	case 720:
		top = 26
	case 1080:
		top, bottom = 21, 584
	}
	if !t.interlaced && bottom != 0 {
		return 2 * top, 0
	}
	return top, bottom
}

// displayProperties adds the properties of the display of the producer.
//
// Parameters:
//   - t: the track.
//   - p: the properties.
func displayProperties(t *outputTrack, p *properties) {
	const chromaScale, lightScale = 50000, 10000
	scaled := func(r avcodec.SideRational, scale int64) int64 {
		return avutil.Rescale(int64(r.Num), scale, int64(r.Den), avutil.RoundNearest)
	}
	d, correct := avcodec.UnpackSideData[avcodec.MasteringDisplay](t.SideData.Get(avcodec.SideMasteringDisplay))
	if !correct {
		return
	}
	if d.HasPrimaries != 0 {
		var points []uint16
		for _, point := range append(d.Primaries[:], d.WhitePoint) {
			for _, value := range point {
				points = append(points, uint16(min(max(scaled(value, chromaScale), 0), math.MaxUint16)))
			}
		}
		p.halves(0x8301, points[:6]...)
		p.halves(0x8302, points[6:]...)
	}
	if d.HasLuminance != 0 {
		p.numbers(0x8303, int(scaled(d.MaxLuminance, lightScale)))
		p.numbers(0x8304, int(scaled(d.MinLuminance, lightScale)))
	}
}

// mpegProperties adds the properties of MPEG video.
//
// Parameters:
//   - t: the track.
//   - p: the properties.
func mpegProperties(t *outputTrack, p *properties) {
	const unknown = -99
	profile := t.Profile.Or(unknown)
	grade := byte(profile<<4) | byte(t.Level.Or(unknown))
	if profile == 0 {
		grade |= 0x80 // The grade is not one of the usual combinations.
	}
	p.numbers(0x8000, int(t.BitRate))
	p.bytes(0x8007, grade)
	p.bytes(0x8003, t.mpeg.lowDelay)
	p.bytes(0x8004, byte(t.mpeg.allClosed))
	p.halves(0x8006, uint16(t.mpeg.mostGOP))
	p.halves(0x8008, uint16(t.mpeg.mostB))
}

// describeH264 returns the set with the properties of H.264 video.
//
// Parameters:
//   - t: the track.
func describeH264(t *outputTrack) []byte {
	const unknownDelay = 0xFF
	p := newProperties(h264Set, 0)
	p.bytes(0x8200, unknownDelay)
	p.bytes(0x8201, byte(t.Profile.Or(0)))
	p.bytes(0x8202, byte(t.Level.Or(0)))
	return longSet(keyH264Descriptor, p)
}

// describeJPEG2000 returns the set with the properties of JPEG 2000 video.
//
// Parameters:
//   - t: the track.
func describeJPEG2000(t *outputTrack) []byte {
	const firstOffset, componentSize = 0x8404, 3
	count := len(t.components) / componentSize
	p := newProperties(jpeg2000Set, 0)
	p.halves(0x8401, 0) // As in FFmpeg, the capabilities are always zero.
	p.numbers(0x8402, t.Width)
	p.numbers(0x8403, t.Height)
	for i := range len(t.grid) / 4 { // The offset of the picture, the size of the tiles, and their offset.
		p.bytes(firstOffset+i, t.grid[4*i:4*i+4]...)
	}
	p.halves(0x840A, uint16(count))
	p.start(0x840B, 8+len(t.components))
	p = append(append(p, 0, 0, 0, byte(count), 0, 0, 0, componentSize), t.components...)
	return longSet(keyJPEG2000Descriptor, p)
}

// describeFFV1 returns the set with the properties of FFV1 video.
//
// Parameters:
//   - t: the track.
func describeFFV1(t *outputTrack) []byte {
	p := newProperties(ffv1Set, 0)
	if len(t.Extradata) > 0 {
		p.bytes(0xDFDB, t.Extradata...)
	}
	p.halves(0xDFDA, uint16(t.version[0]))
	if len(t.Extradata) > 0 {
		p.halves(0xDFD9, uint16(t.version[1]))
	}
	return longSet(keyFFV1Descriptor, p)
}
