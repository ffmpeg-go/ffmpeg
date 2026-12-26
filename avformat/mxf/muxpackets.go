// Headers of the packets for the MXF muxers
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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// wide is the aspect of most television pictures.
var wide = avutil.Rational{Num: 16, Den: 9}

// mostAspect is the largest number in a fraction for the aspect of MPEG video.
const mostAspect = 1024 * 1024

// setAspect calculates the aspect of the picture from the aspect of a pixel.
//
// Parameters:
//   - pixel: the aspect of a pixel.
//   - limit: the largest number in the result.
func (t *outputTrack) setAspect(pixel avutil.Rational, limit int64) {
	t.aspect, _ = avutil.Reduce(int64(t.Width)*int64(pixel.Num), int64(t.Height)*int64(pixel.Den), limit)
}

// examineProRes finds the label for the profile of ProRes video. It is a function of an [essence].
func (m *muxer) examineProRes(t *outputTrack, p *avcodec.Packet, _ *indexUnit) error {
	if m.hasHeader {
		return nil
	}
	const profiles = 6
	profile := t.Profile.Or(-1)
	if profile < 0 || profile >= profiles {
		return errors.New("the profile is not known")
	}
	t.codec, t.size = proResCodec.with(14, byte(profile+1)), len(p.Data)
	return nil
}

const (
	dnxhdBase  = 1234 // The number that gives the byte 13 of the label.
	dnxhrFirst = 1270 // The first number for pictures with all sizes.
)

// These are the numbers of the DNxHD compressions that have a label.
var (
	dnxhdNumbers = []int{
		1235, 1237, 1238, 1241, 1242, 1243, 1244, 1250, 1251, 1252, 1253, 1256, 1258, 1259, 1260, 1270, 1271, 1272, 1273, 1274,
	}
	dnxhdInterlaced = []int{1241, 1242, 1243, 1244, 1260}
	dnxhdRGB        = []int{1256, 1270}
)

// examineDNxHD finds the type of DNxHD video. It is a function of an [essence].
func (m *muxer) examineDNxHD(t *outputTrack, p *avcodec.Packet, _ *indexUnit) error {
	const numberAt = 0x28
	if m.hasHeader {
		return nil
	}
	if len(p.Data) < numberAt+4 {
		return errors.New("the packet is too small")
	}
	number := int(binary.BigEndian.Uint32(p.Data[numberAt:]))
	if !slices.Contains(dnxhdNumbers, number) {
		return fmt.Errorf("the compression %d has no label", number)
	}
	t.codec, t.size = dnxhdCodec.with(13, byte(number-dnxhdBase)), len(p.Data)
	t.interlaced = slices.Contains(dnxhdInterlaced, number)
	if t.aspect = wide; number >= dnxhrFirst {
		t.setAspect(avutil.Rational{Num: 1, Den: 1}, math.MaxInt32)
	}
	if slices.Contains(dnxhdRGB, number) {
		t.picture = keyRGBDescriptor
	}
	return nil
}

// examineDV finds the type of DV video. It is a function of an [essence].
func (m *muxer) examineDV(t *outputTrack, p *avcodec.Packet, _ *indexUnit) error {
	const (
		smallest = 120000
		source   = 80*5 + 48 // The position of the pack with the type of the video.
		control  = source + 5
	)
	if m.hasHeader {
		return nil
	}
	if len(p.Data) < smallest {
		return nil // As in FFmpeg, the size is zero, and the packet is thus not possible.
	}
	kind, isPAL := p.Data[source+3]&0x1F, int(p.Data[source+3]>>5&1)
	if t.aspect = (avutil.Rational{Num: 4, Den: 3}); p.Data[control+2]&7 == 2 {
		t.aspect = wide
	}
	t.interlaced = p.Data[control+3]>>4&1 != 0
	index := isPAL
	switch kind {
	case 0x18: // DV100 with 720 lines.
		if index += 8; t.interlaced {
			m.out.Warn("The DV video is marked as interlaced, but its profile is progressive.")
			t.interlaced = false
		}
	case 0x14: // DV100 with 1080 lines.
		index += 6
	case 0x04: // DV50.
		index += 4
	default:
		if isIEC := p.Data[4]&7 == 0; !isIEC {
			index += 2
		}
	}
	t.container, t.codec, t.size = dvLabels[index].container, dvLabels[index].codec, len(p.Data)
	return nil
}

// examineH264 finds the type of H.264 video and of each picture. It is a function of an [essence].
func (m *muxer) examineH264(t *outputTrack, p *avcodec.Packet, unit *indexUnit) error {
	const slice, keySlice, sequenceSet, pictureSet = 1, 5, 7, 8
	missing := 512 // The size of the parameter sets, which AVC-Intra files do not always have.
	var sps *parameters
units:
	for position, header := range nal.StartCodes(p.Data) {
		rest := p.Data[position+4:]
		if len(rest) == 0 {
			break
		}
		switch header & 0x1F {
		case sequenceSet:
			if unit.flags |= unitHasHeader; m.hasHeader {
				continue
			}
			if end := bytes.Index(rest, []byte{0, 0, 1}); end >= 0 {
				rest = rest[:end]
			}
			sps = readParameters(rest)
			t.setAspect(sps.pixel, mostAspect)
			t.interlaced = !sps.framesOnly
		case pictureSet:
			if unit.flags&unitHasHeader != 0 {
				unit.flags |= unitRandomAccess
				missing = 0
			}
		case keySlice:
			unit.flags |= 0x04
			break units
		case slice:
			r := bitio.NewReader(rest)
			r.UE() // The position of the slice.
			switch r.UE() % 5 {
			case 0:
				unit.flags |= unitForward | 0x06
			case 1:
				unit.flags |= unitBoth | 0x03
			}
			break units
		}
	}
	if m.hasHeader {
		return nil
	}
	if sps == nil {
		t.interlaced = t.FieldOrder != avcodec.FieldProgressive
	}
	return m.findH264Label(t, sps, len(p.Data), missing)
}

// findH264Label finds the label for H.264 video. The packets of AVC-Intra video have one of a few sizes.
//
// Parameters:
//   - t: the track.
//   - sps: the sequence parameter set, or nil.
//   - size: the number of bytes of the packet.
//   - missing: the number of bytes of the parameter sets that are not in the packet.
func (m *muxer) findH264Label(t *outputTrack, sps *parameters, size, missing int) error {
	found := false
	for i := range h264Labels {
		label := &h264Labels[i]
		if label.size == size+missing && label.interlaced == t.interlaced {
			t.codec, t.aspect, t.size, t.picture = label.codec, wide, size, keyMPEGDescriptor
			t.Profile = avcodec.KnownGrade(int(label.profile))
			m.constant = true
			if t.interlaced {
				t.first = 1
			}
			return nil
		}
		if sps == nil || label.size != 0 || label.profile != sps.profile {
			continue
		}
		const intraFlag = 0x10
		if isIntra := sps.constraints&intraFlag != 0; label.distance == anyDistance || (label.distance == intraOnly) == isIntra {
			t.codec, found = label.codec, true
			t.Profile, t.Level = avcodec.KnownGrade(int(sps.profile)), avcodec.KnownGrade(int(sps.level))
		}
	}
	if !found {
		return errors.New("the profile has no label")
	}
	t.details = h264Set
	return nil
}

// examineFFV1 reads the version of FFV1 video. It is a function of an [essence].
func (m *muxer) examineFFV1(t *outputTrack, p *avcodec.Packet, _ *indexUnit) error {
	t.size = len(p.Data)
	if m.hasHeader {
		return nil
	}
	states := rangecoder.NewStates()
	if len(t.Extradata) > 0 {
		r := rangecoder.NewDecoder(t.Extradata)
		if t.version[0] = int(r.Number(&states, false)); t.version[0] < 2 || t.version[0] > 4 {
			return fmt.Errorf("the version %d has no label", t.version[0])
		}
		t.version[1] = int(r.Number(&states, false))
	} else {
		r := rangecoder.NewDecoder(p.Data)
		isKey := uint8(rangecoder.Middle)
		r.Bit(&isKey)
		if t.version[0] = int(r.Number(&states, false)); t.version[0] < 0 || t.version[0] > 1 {
			return errors.New("the configuration is missing")
		}
	}
	t.codec, t.details = ffv1Codec.with(14, byte(t.version[0]+1)), ffv1Set
	if t.FieldOrder > avcodec.FieldProgressive {
		t.interlaced, t.first = true, 2 // As in FFmpeg, the first field is always the bottom one.
	}
	t.setAspect(t.SampleAspect, math.MaxInt32)
	if t.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0 {
		t.picture = keyRGBDescriptor
	}
	return nil
}

// examineJPEG2000 reads the sizes of the tiles and of the components of JPEG 2000 video. It is a function of an [essence]. If the
// header is not correct, the file does not have these sizes.
func (m *muxer) examineJPEG2000(t *outputTrack, p *avcodec.Packet, _ *indexUnit) error {
	if m.hasHeader {
		return nil
	}
	const (
		start      = "\xFF\x4F\xFF\x51" // The start of the image and the marker for the sizes.
		gridAt     = 4 + 2*4            // The position of the offsets after a length, the capabilities and the size of the image.
		gridSize   = 6 * 4
		countAt    = gridAt + gridSize
		components = countAt + 2
	)
	count := t.PixelFormat.Descriptor().Components
	at := bytes.Index(p.Data, []byte(start[:2]))
	if at < 0 || !bytes.HasPrefix(p.Data[at:], []byte(start)) {
		m.out.Warn("The JPEG 2000 video does not have the necessary markers.")
		return nil
	}
	header := p.Data[at+4:]
	if len(header) < components+3*count || int(binary.BigEndian.Uint16(header[countAt:])) != count {
		m.out.Warn("The number of components in the JPEG 2000 video is not correct.")
		return nil
	}
	t.grid, t.components = slices.Clone(header[gridAt:countAt]), slices.Clone(header[components:components+3*count])
	t.size, t.details = len(p.Data), jpeg2000Set
	return nil
}

// examineMPEG2 finds the properties of MPEG-2 video and of each picture. It is a function of an [essence].
func (m *muxer) examineMPEG2(t *outputTrack, p *avcodec.Packet, unit *indexUnit) error {
	const picture, sequence, extension, group = 0x00, 0xB3, 0xB5, 0xB8
	const sequenceExtension, pictureExtension = 1, 8
codes:
	for position, code := range nal.StartCodes(p.Data) {
		if position+3 >= len(p.Data)-4 {
			break
		}
		var b [7]byte // A packet that is too short has zeros here.
		copy(b[:], p.Data[position+4:])
		switch code {
		case sequence:
			unit.flags |= unitHasHeader
			t.mpegAspect(b[3] >> 4)
		case extension:
			if b[0]>>4 == sequenceExtension {
				t.Profile, t.Level = avcodec.KnownGrade(int(b[0]&7)), avcodec.KnownGrade(int(b[1]>>4))
				t.mpeg.lowDelay = b[5] >> 7
			} else if b[0]>>4 == pictureExtension && position+8 < len(p.Data) {
				if t.interlaced = b[4]&0x80 == 0; t.interlaced {
					t.first = 2 - b[3]>>7
				}
				break codes
			}
		case group:
			if t.mpeg.closed = b[3]&0x40 != 0; !t.mpeg.closed {
				t.mpeg.allClosed = 0
				continue
			}
			t.mpeg.allClosed = max(t.mpeg.allClosed, -t.mpeg.allClosed)
			if unit.flags&unitHasHeader != 0 {
				unit.flags |= unitRandomAccess
			}
		case picture:
			unit.order = uint16(b[0])<<2 | uint16(b[1]>>6)
			if err := t.addPicture(b[1]>>3&7, unit); err != nil {
				return err
			}
		}
	}
	if m.d10 {
		return nil
	}
	grade, found := mpeg2Grades[[2]int{t.Profile.Or(-1), t.Level.Or(-1)}]
	if !found {
		return errors.New("the profile and the level have no label")
	}
	t.codec, t.picture = mpeg2Codec.with(13, grade[0]).with(14, grade[1]), keyMPEGDescriptor
	return nil
}

// mpegAspect sets the aspect of the picture from the number in an MPEG-2 sequence header.
//
// Parameters:
//   - code: the number.
func (t *outputTrack) mpegAspect(code byte) {
	switch code {
	case 2:
		t.aspect = avutil.Rational{Num: 4, Den: 3}
	case 3:
		t.aspect = wide
	case 4:
		t.aspect = avutil.Rational{Num: 221, Den: 100}
	default:
		t.setAspect(avutil.Rational{Num: 1, Den: 1}, mostAspect)
	}
}

// addPicture sets the flags for an MPEG-2 picture.
//
// Parameters:
//   - kind: the type of the picture.
//   - unit: the function changes the flags of this entry.
func (t *outputTrack) addPicture(kind byte, unit *indexUnit) error {
	const forbidden, predicted, bidirectional = 0, 2, 3
	switch kind {
	case forbidden:
		return avutil.ErrInvalidData
	case predicted:
		unit.flags |= unitForward | 0x02
		t.mpeg.closed = false // The next pictures can use this one.
	case bidirectional:
		if unit.flags |= unitBoth | 0x03; t.mpeg.closed {
			unit.flags &^= unitForward // It does not use the group before this one.
		}
		t.mpeg.reorders = true
	}
	return nil
}
