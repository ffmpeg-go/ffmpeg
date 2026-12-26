// Atoms that describe the picture
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"math/big"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// setColor sets the color properties of a track.
//
// Parameters:
//   - primaries, transfer, matrix: the codes of ITU-T H.273.
func (t *track) setColor(primaries, transfer, matrix int) {
	c := &t.stream.Color
	c.Primaries = avutil.KnownColor[avutil.ColorPrimaries](primaries)
	c.Transfer = avutil.KnownColor[avutil.ColorTransfer](transfer)
	c.Space = avutil.KnownColor[avutil.ColorSpace](matrix)
}

// setRange sets the range of the values of the colors.
//
// Parameters:
//   - full: the colors use all values.
func (t *track) setRange(full bool) {
	t.stream.Color.Range = avutil.RangeLimited
	if full {
		t.stream.Color.Range = avutil.RangeFull
	}
}

// readColor reads the color properties or a color profile.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readColor(a atom) error {
	t := d.described()
	if t == nil && d.pictures.edited != nil {
		return d.readItemProfile(d.pictures.edited, a)
	}
	if t == nil {
		return nil
	}
	kind, err := d.bytes(4)
	if err != nil {
		return err
	}
	switch string(kind) {
	case "prof":
		profile, err := d.bytes(a.size - 4)
		if err != nil {
			return err
		}
		t.stream.SideData.Set(avcodec.SideICCProfile, profile)
	case "nclx", "nclc":
		primaries, transfer, matrix := d.r.Big16(), d.r.Big16(), d.r.Big16()
		if string(kind) == "nclx" {
			t.setRange(d.r.Byte()>>7 != 0)
		}
		t.setColor(int(primaries), int(transfer), int(matrix))
	default:
		d.warn("unsupported color_parameter_type %s", kindName(string(kind)))
	}
	return nil
}

// fieldOrders gives the order for the codes in a QuickTime file.
var fieldOrders = map[uint16]avcodec.FieldOrder{
	0x0201: avcodec.FieldTopTop, 0x0206: avcodec.FieldBottomBottom,
	0x0209: avcodec.FieldTopBottom, 0x020E: avcodec.FieldBottomTop,
}

// readFields reads the order of the fields.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFields(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 2 {
		return damaged("the fiel atom is too short")
	}
	code := d.r.Big16()
	order := fieldOrders[code]
	if code>>8 == 1 {
		order = avcodec.FieldProgressive
	} else if order == avcodec.FieldUnknown && code != 0 {
		d.warn("Unknown MOV field order 0x%04x", code)
	}
	t.stream.FieldOrder = order
	return nil
}

// readPixelAspect reads the shape of the pixels. It is more important than the size on the display.
func (d *demuxer) readPixelAspect(atom) error {
	num, den := int(int32(d.r.Big32())), int(int32(d.r.Big32()))
	if t := d.last(); t != nil && den != 0 {
		t.aspect = avutil.Rational{Num: num, Den: den}
	}
	return nil
}

// readAperture reads the visible part of the picture.
func (d *demuxer) readAperture(atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	width, height := t.stream.Width, t.stream.Height
	if i := d.pictures.edited; i != nil && (width == 0 || height == 0) {
		width, height = i.width, i.height
	}
	cropping, correct := readCropping(d.r, width, height)
	if !correct {
		d.warn("Invalid clap box")
		if d.in.Detection&avformat.DetectExplode != 0 {
			return damaged("the clap atom is not correct")
		}
	} else if cropping != [4]uint32{} {
		data := make([]byte, 0, 16)
		for _, v := range cropping {
			data = binary.LittleEndian.AppendUint32(data, v)
		}
		t.stream.SideData.Set(avcodec.SideFrameCropping, data)
	}
	return nil
}

// readCropping reads the size of the visible part of a picture and the position of its center.
//
// Parameters:
//   - r: the reader.
//   - width, height: the size of the picture.
//
// The result is the number of pixels to remove at the top, the bottom, the left and the right.
func readCropping(r *avformat.Reader, width, height int) (cropping [4]uint32, correct bool) {
	if width == 0 || height == 0 {
		return cropping, false
	}
	var fields [8]int64 // Two numbers for each of the width, the height, the horizontal offset and the vertical offset.
	for i := range fields {
		fields[i] = int64(int32(r.Big32()))
	}
	for i := 1; i < len(fields); i += 2 {
		if fields[i] <= 0 {
			return cropping, false
		}
	}

	// edges calculates the positions of the first and the last visible pixel in one direction.
	half := big.NewRat(1, 2)
	edges := func(size int, visible, offset []int64) (before, after int64, correct bool) {
		aperture := big.NewRat(visible[0], visible[1])
		if aperture.Sign() < 0 || aperture.Cmp(big.NewRat(int64(size), 1)) > 0 {
			return 0, 0, false
		}
		center := big.NewRat(int64(size-1), 1)
		center.Mul(center, half).Add(center, big.NewRat(offset[0], offset[1]))
		aperture.Sub(aperture, big.NewRat(1, 1)).Mul(aperture, half)
		truncate := func(v *big.Rat) int64 { return new(big.Int).Quo(v.Num(), v.Denom()).Int64() }
		first, last := truncate(new(big.Rat).Sub(center, aperture)), truncate(new(big.Rat).Add(center, aperture))
		before, after = first, int64(size-1)-last
		return before, after, first >= 0 && last >= 0 && after >= 0 && before+after < int64(size)
	}
	left, right, horizontal := edges(width, fields[0:2], fields[4:6])
	top, bottom, vertical := edges(height, fields[2:4], fields[6:8])
	return [4]uint32{uint32(top), uint32(bottom), uint32(left), uint32(right)}, horizontal && vertical
}

// sideRational returns a rational number for side data.
//
// Parameters:
//   - num: the numerator.
//   - den: the denominator.
func sideRational(num uint32, den int32) avcodec.SideRational {
	return avcodec.SideRational{Num: int32(num), Den: den}
}

// startOptional checks an atom with one property that a track can have only one time.
//
// Parameters:
//   - a: the atom.
//   - least: the smallest number of bytes.
//   - versioned: the atom starts with a version.
//   - known: this function tells if the track already has the property.
//
// The result is the track, or nil if the program must ignore the atom.
func (d *demuxer) startOptional(a atom, least int64, versioned bool, known func(t *track) bool) (*track, error) {
	t := d.last()
	if t == nil {
		return nil, damaged("the atom '%s' does not belong to a track", kindName(a.kind))
	}
	if a.size < least {
		return nil, damaged("the atom '%s' is too short", kindName(a.kind))
	}
	if versioned {
		if version, _ := d.readVersion(); version != 0 {
			d.warn("Unsupported version %d of the atom '%s'", version, kindName(a.kind))
			return nil, nil
		}
	}
	if known(t) {
		d.warn("Ignoring duplicate '%s'", kindName(a.kind))
		return nil, nil
	}
	return t, nil
}

// hasMastering tells if the properties of the mastering display are known.
func (t *track) hasMastering() bool { return t.mastering != nil }

// hasLight tells if the light levels are known.
func (t *track) hasLight() bool { return t.light != nil }

// readMasteringDisplay reads the colors and the luminance of the display on which a person made the video.
//
// Parameters:
//   - primaries: the position in the result for each color in the file.
//   - chroma: the denominator of the positions of the colors.
//   - most, least: the denominators of the largest and the smallest luminance.
func (d *demuxer) readMasteringDisplay(primaries [3]int, chroma, most, least int32) *avcodec.MasteringDisplay {
	m, r := &avcodec.MasteringDisplay{HasPrimaries: 1, HasLuminance: 1}, d.r
	point := func() [2]avcodec.SideRational {
		return [2]avcodec.SideRational{sideRational(uint32(r.Big16()), chroma), sideRational(uint32(r.Big16()), chroma)}
	}
	for _, i := range primaries {
		m.Primaries[i] = point()
	}
	m.WhitePoint = point()
	m.MaxLuminance = sideRational(r.Big32(), most)
	m.MinLuminance = sideRational(r.Big32(), least)
	return m
}

// readMatroskaMastering reads the properties of the mastering display in the format of the VP9 specification.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMatroskaMastering(a atom) error {
	t, err := d.startOptional(a, 5, true, (*track).hasMastering)
	if t != nil {
		t.mastering = d.readMasteringDisplay([3]int{0, 1, 2}, 1<<16, 1<<8, 1<<14)
	}
	return err
}

// readMastering reads the properties of the mastering display.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMastering(a atom) error {
	t, err := d.startOptional(a, 24, false, (*track).hasMastering)
	if t != nil {
		t.mastering = d.readMasteringDisplay([3]int{1, 2, 0}, 50000, 10000, 10000)
	}
	return err
}

// readMatroskaLight reads the light levels in the format of the VP9 specification.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMatroskaLight(a atom) error {
	t, err := d.startOptional(a, 5, true, (*track).hasLight)
	if t != nil {
		t.light = &avcodec.ContentLight{Max: uint32(d.r.Big16()), MaxAverage: uint32(d.r.Big16())}
	}
	return err
}

// readLight reads the light levels.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readLight(a atom) error {
	t, err := d.startOptional(a, 4, false, (*track).hasLight)
	if t != nil {
		t.light = &avcodec.ContentLight{Max: uint32(d.r.Big16()), MaxAverage: uint32(d.r.Big16())}
	}
	return err
}

// readAmbient reads the light in the room for which the video is made.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readAmbient(a atom) error {
	t, err := d.startOptional(a, 6, false, func(t *track) bool { return t.ambient != nil })
	if t != nil {
		const chroma = 50000
		t.ambient = &avcodec.AmbientViewing{
			Illuminance: sideRational(d.r.Big32(), 10000),
			X:           sideRational(uint32(d.r.Big16()), chroma), Y: sideRational(uint32(d.r.Big16()), chroma),
		}
	}
	return err
}
