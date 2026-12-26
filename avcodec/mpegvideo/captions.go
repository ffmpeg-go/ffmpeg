// Captions and other information in MPEG-2 video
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

// Ported to Go from libavcodec/mpeg12dec.c in FFmpeg 9.1.

package mpegvideo

import (
	"bytes"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// captionFormat is a method to put closed captions into the user data of a stream.
type captionFormat int

// These are the values of [captionFormat].
const (
	captionsAuto   captionFormat = iota // Use the first format in the stream.
	captionsATSC                        // ATSC A/53 Part 4.
	captionsSCTE20                      // SCTE 20, which cable television uses.
	captionsDVD
	captionsDish // Dish Network.
)

// captionFormats has the names of the formats in the option "cc_format".
var captionFormats = map[string]captionFormat{
	"auto": captionsAuto, "a53": captionsATSC, "scte20": captionsSCTE20, "dvd": captionsDVD, "dish": captionsDish,
}

const (
	captionSize  = 3 // The number of bytes in one caption of ATSC A/53.
	mostCaptions = 2000

	// These are the first bytes of captions for the two fields of line 21, with and without valid data.
	validField1 = 0xFC
	validField2 = 0xFD
)

// userData keeps the information from the user data until the next picture.
type userData struct {
	format   captionFormat
	captions []byte // The format is ATSC A/53.
	active   int    // The format of the active part, or -1.
	stereo   avcodec.StereoType
	isStereo bool // The field stereo has a value.
}

// read reads the data after the start code of user data. It ignores data that it does not know.
//
// Parameters:
//   - data: the data. Other elements can follow it.
//   - topFieldFirst: refer to [coding].
func (u *userData) read(data []byte, topFieldFirst bool) {
	const (
		activeFormatID = "DTG1"
		stereoID       = "JP3D\x03"
	)
	switch {
	case len(data) >= 5 && bytes.HasPrefix(data, []byte(activeFormatID)):
		const hasRegion, hasFormat = 0x80, 0x40
		at := 5
		if data[4]&hasRegion != 0 {
			at += 2
		}
		if data[4]&hasFormat != 0 && len(data) > at {
			u.active = int(data[at] & 0x0F)
		}
	case len(data) >= 6 && bytes.HasPrefix(data, []byte(stereoID)):
		types := map[byte]avcodec.StereoType{
			0x03: avcodec.StereoSideBySide, 0x04: avcodec.StereoTopBottom, 0x08: avcodec.Stereo2D,
			0x23: avcodec.StereoSideBySideQuincunx,
		}
		if kind, ok := types[data[5]&0x7F]; ok {
			u.stereo, u.isStereo = kind, true
		}
	default:
		u.readCaptions(data, topFieldFirst)
	}
}

// readCaptions reads captions. The parameters are the same as for [userData.read].
func (u *userData) readCaptions(data []byte, topFieldFirst bool) {
	for _, f := range []struct {
		format captionFormat
		size   int    // The smallest number of bytes.
		start  []byte // The first bytes of the data.
		read   func(data []byte, topFirst bool) []byte
	}{
		{captionsATSC, 6, []byte("GA94\x03"), readATSC},
		{captionsSCTE20, 2, []byte{0x03}, readSCTE20},
		{captionsDVD, 11, []byte("CC\x01\xF8"), readDVD},
		{captionsDish, 12, []byte{0x05, 0x02}, readDish},
	} {
		if u.format != captionsAuto && u.format != f.format || len(data) < f.size || !bytes.HasPrefix(data, f.start) {
			continue
		}
		captions := f.read(data, topFieldFirst)
		if len(captions) == 0 || len(u.captions)+len(captions) > captionSize*mostCaptions {
			continue
		}
		u.captions = append(u.captions, captions...)
		u.format = f.format
		return
	}
}

// readATSC reads captions of ATSC A/53 Part 4.
//
// Parameters:
//   - data: the user data.
func readATSC(data []byte, _ bool) []byte {
	const hasCaptions = 0x40
	size := captionSize * int(data[5]&0x1F)
	if data[5]&hasCaptions == 0 || len(data) < 7+size {
		return nil
	}
	return data[7:][:size]
}

// readSCTE20 reads captions of SCTE 20.
//
// Parameters:
//   - data: the user data.
//   - topFieldFirst: refer to [coding].
func readSCTE20(data []byte, topFieldFirst bool) []byte {
	const itemBits = 26
	if data[1]&0x7F != 1 {
		return nil
	}
	r := bitio.NewReader(data[2:])
	captions := make([]byte, captionSize*int(r.Bits(5)))
	for i := 0; i < len(captions) && r.Left() >= itemBits; i += captionSize {
		r.Skip(2)
		field := r.Bits(2)
		r.Skip(5)
		first, second := bits.Reverse8(uint8(r.Bits(8))), bits.Reverse8(uint8(r.Bits(8)))
		r.Skip(1)
		if field == 0 { // This value is not permitted.
			continue
		}
		kind := byte(0x04)
		if (field == 2) == topFieldFirst {
			kind |= 1
		}
		captions[i], captions[i+1], captions[i+2] = kind, first, second
	}
	return captions
}

// readDVD reads the captions of a DVD. The data has the captions for a group of pictures. Each picture has a caption for each
// of its two fields.
//
// Parameters:
//   - data: the user data.
func readDVD(data []byte, _ bool) (captions []byte) {
	const oddFieldFirst, invalidMark = 0x80, 0xFF
	// The mark of the field is often incorrect. Thus the first field in the header is important.
	kind := func(mark byte, isField1 bool) byte {
		if mark == invalidMark && isField1 {
			return validField1
		}
		return validField2
	}
	isField1 := data[4]&oddFieldFirst != 0
	// The number of captions in the header is often incorrect.
	for data = data[5:]; len(data) >= 2*captionSize && data[0]&0xFE == 0xFE; data = data[2*captionSize:] {
		captions = append(captions, kind(data[0], isField1), data[1], data[2], kind(data[3], !isField1), data[4], data[5])
	}
	return captions
}

// readDish reads the captions of Dish Network.
//
// Parameters:
//   - data: the user data.
func readDish(data []byte, _ bool) []byte {
	const twoBytes, fourBytes, more = 0x02, 0x04, 0x05
	kind := data[7]
	if data = data[8:]; kind == more && len(data) >= 7 {
		kind = data[6]
		data = data[7:]
	}
	switch {
	case kind == twoBytes && len(data) >= 4:
		captions := []byte{validField1, data[1], data[2]}
		if data[3] == fourBytes && data[1]&0x7F < ' ' { // The decoder must get a control code two times.
			captions = append(captions, captions...)
		}
		return captions
	case kind == fourBytes && len(data) >= 5:
		return []byte{validField1, data[1], data[2], validField1, data[3], data[4]}
	}
	return nil
}
