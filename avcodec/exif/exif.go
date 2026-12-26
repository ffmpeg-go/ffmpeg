// EXIF metadata
// Copyright (c) 2013 Thilo Borgmann <thilo.borgmann _at_ mail.de>
// Copyright (c) 2024-2025 Leo Izen <leo.izen@gmail.com>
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

// Ported to Go from libavcodec/exif.c and libavcodec/tiff_common.c in FFmpeg 9.1.

// Package exif reads and writes EXIF metadata: the properties that a camera adds to a picture.
//
// The data has the structure of a TIFF file. It is a tree of directories, and each directory has entries with values.
package exif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Type is the type of the values in an entry.
type Type uint16

// These are the types.
const (
	Byte Type = iota + 1
	Text
	Short
	Long
	Rational
	SignedByte
	Undefined
	SignedShort
	SignedLong
	SignedRational
	Float
	Double
	Subdirectory
)

// typeSizes gives the number of bytes in one value, and in each number of the value.
var typeSizes = [...]struct{ value, number int }{
	Byte: {1, 1}, Text: {1, 1}, Short: {2, 2}, Long: {4, 4}, Rational: {8, 4}, SignedByte: {1, 1}, Undefined: {1, 1},
	SignedShort: {2, 2}, SignedLong: {4, 4}, SignedRational: {8, 4}, Float: {4, 4}, Double: {8, 8}, Subdirectory: {4, 4},
}

// These are the tags that the program uses.
const (
	Orientation = 0x112 // The rotation of the picture, which is a number from 1 to 8.

	Camera         = 0x8769 // The directory with the settings of the camera.
	MakerNote      = 0x927C // Private data of the camera, in the directory [Camera]. For many cameras, it is also a directory.
	gpsDirectory   = 0x8825
	interoperation = 0xA005

	firstExtra = 0xFFFC // The parser gives this number to the second directory in the file, and smaller numbers to the next.
	maxExtras  = 16
)

// Format is the start of the data. It depends on the file that contains the data.
type Format int

// These are the formats.
const (
	TIFF         Format = iota // The data starts with the header of a TIFF file. This is the format of the side data.
	LittleEndian               // The data has no header.
	BigEndian                  // The data has no header.
	Offset                     // A number with 4 bytes gives the distance to the TIFF header.
	JPEG                       // The data starts with "Exif" and two zeros. The TIFF header follows.
)

// Entry is one property.
type Entry struct {
	Tag  uint16
	Type Type
	Data []byte // The values, with the lowest byte of each number first.

	Directory *Directory // The contents, if the type is [Subdirectory].
	Lead      []byte     // The bytes before the directory in the private data of a camera.
}

// Directory is a list of properties.
type Directory struct{ Entries []Entry }

// errDamaged is the error for data that is not correct.
var errDamaged = errors.New("the EXIF metadata is not correct")

// Integers returns the values of an entry that contains integers. The result is nil for other types.
func (e *Entry) Integers() (values []int64) {
	le := binary.LittleEndian
	for data := e.Data; len(data) != 0; data = data[typeSizes[e.Type].value:] {
		var v int64
		switch e.Type {
		case Byte, Undefined:
			v = int64(data[0])
		case SignedByte:
			v = int64(int8(data[0]))
		case Short:
			v = int64(le.Uint16(data))
		case SignedShort:
			v = int64(int16(le.Uint16(data)))
		case Long:
			v = int64(le.Uint32(data))
		case SignedLong:
			v = int64(int32(le.Uint32(data)))
		default:
			return nil
		}
		values = append(values, v)
	}
	return values
}

// Rationals returns the values of an entry that contains rational numbers. The result is nil for other types.
func (e *Entry) Rationals() (values []avutil.Rational) {
	if e.Type != Rational && e.Type != SignedRational {
		return nil
	}
	for data := range slices.Chunk(e.Data, 8) {
		num, den := int32(binary.LittleEndian.Uint32(data)), int32(binary.LittleEndian.Uint32(data[4:]))
		values = append(values, avutil.Rational{Num: int(num), Den: int(den)})
	}
	return values
}

// Get returns the entry with a tag, or nil if there is none.
//
// Parameters:
//   - tag: the tag.
func (d *Directory) Get(tag uint16) *Entry {
	if i := slices.IndexFunc(d.Entries, func(e Entry) bool { return e.Tag == tag }); i >= 0 {
		return &d.Entries[i]
	}
	return nil
}

// Find returns an entry in a subdirectory, or nil if there is none.
//
// Parameters:
//   - path: the tags of the subdirectories and the tag of the entry.
func (d *Directory) Find(path ...uint16) (e *Entry) {
	for _, tag := range path {
		if d == nil {
			return nil
		}
		if e = d.Get(tag); e == nil {
			return nil
		}
		d = e.Directory
	}
	return e
}

// Set adds an entry. It replaces the entry with the same tag.
//
// Parameters:
//   - entry: the entry.
func (d *Directory) Set(entry Entry) {
	if old := d.Get(entry.Tag); old != nil {
		*old = entry
		return
	}
	d.Entries = append(d.Entries, entry)
}

// Remove removes the entry with a tag. The result is false if there is none.
//
// Parameters:
//   - tag: the tag.
func (d *Directory) Remove(tag uint16) bool {
	i := slices.IndexFunc(d.Entries, func(e Entry) bool { return e.Tag == tag })
	if i < 0 {
		return false
	}
	d.Entries = slices.Delete(d.Entries, i, i+1)
	return true
}

// AddTo adds all properties to metadata as text. The names of the properties in a subdirectory start with the name of this
// subdirectory.
//
// Parameters:
//   - metadata: the destination.
func (d *Directory) AddTo(metadata *avutil.Dict) { d.addTo(metadata, "") }

// addTo implements [Directory.AddTo].
//
// Parameters:
//   - metadata: the destination.
//   - prefix: the start of all names.
func (d *Directory) addTo(metadata *avutil.Dict, prefix string) {
	for i := range d.Entries {
		e := &d.Entries[i]
		name, known := tagNames[e.Tag]
		if !known {
			name = fmt.Sprintf("0x%04X", e.Tag)
		}
		if e.Directory != nil {
			e.Directory.addTo(metadata, prefix+name+"/")
		} else {
			metadata.Set(prefix+name, e.text())
		}
	}
}

// text returns the values as text, in columns.
func (e *Entry) text() string {
	var fields []string
	columns := 4
	switch e.Type {
	case Text:
		text, _, _ := bytes.Cut(e.Data, []byte{0})
		return string(text)
	case Rational, SignedRational:
		for _, r := range e.Rationals() {
			fields = append(fields, fmt.Sprintf("%7d:%-7d", r.Num, r.Den))
		}
	case Float, Double:
		for _, v := range e.floats() {
			fields = append(fields, avutil.Format("%.15g", v))
		}
	default:
		width := 7
		columns = 8
		if typeSizes[e.Type].value == 1 {
			width, columns = 3, 16
		}
		for _, v := range e.Integers() {
			fields = append(fields, fmt.Sprintf("%*d", width, v))
		}
	}
	lines := make([]string, 0, len(fields)/columns+1)
	for line := range slices.Chunk(fields, columns) {
		lines = append(lines, strings.Join(line, ", "))
	}
	return strings.Join(lines, "\n")
}

// OrientationOf returns the value of the tag [Orientation] for a matrix, or 0 if there is none.
//
// Parameters:
//   - m: the matrix.
func OrientationOf(m *avcodec.DisplayMatrix) int {
	rotation := m.Rotation()
	if rotation != rotation { // It is not a number.
		return 0
	}
	quarters := ((int(rotation+0.5)%360 + 360) % 360) / 90
	if int64(m[0])*int64(m[4])-int64(m[1])*int64(m[3]) < 0 { // The matrix inverts the picture.
		return [4]int{4, 7, 2, 5}[quarters]
	}
	return [4]int{1, 8, 3, 6}[quarters]
}

// Matrix returns the matrix for a value of the tag [Orientation]. The second result is false if the value is not correct.
//
// Parameters:
//   - orientation: the value.
func Matrix(orientation int) (m avcodec.DisplayMatrix, correct bool) {
	if orientation < 1 || orientation > 8 {
		return m, false
	}
	m = avcodec.NewRotation([8]float64{0, 0, 180, 180, 90, 90, -90, -90}[orientation-1])
	if orientation == 2 || orientation == 4 || orientation == 5 || orientation == 7 {
		m.Flip(true, false)
	}
	return m, true
}

// Attach adds the properties of a camera to a frame.
//
// The frame gets a display matrix if the data has an orientation. Then the function removes the orientation from the data, so
// that a program does not rotate the picture two times.
//
// Parameters:
//   - f: the frame.
//   - metadata: the function adds the properties to it.
//   - data: the properties.
//   - format: the format of the data.
func Attach(f *avutil.Frame, metadata *avutil.Dict, data []byte, format Format) error {
	d, err := Parse(data, format)
	if err != nil {
		return err
	}
	d.attach(f, metadata, data)
	return nil
}

// AttachTo adds the properties to a frame. Refer to [Attach].
//
// Parameters:
//   - f: the frame.
func (d *Directory) AttachTo(f *avutil.Frame) { d.attach(f, &f.Metadata, nil) }

// attach is [Attach] for a directory.
//
// Parameters:
//   - f, metadata: refer to Attach.
//   - data: the contents of the directory, or nil.
func (d *Directory) attach(f *avutil.Frame, metadata *avutil.Dict, data []byte) {
	if e := d.Get(Orientation); e != nil && e.Type == Short && len(e.Integers()) > 0 {
		if m, correct := Matrix(int(e.Integers()[0])); correct {
			f.SideData = append(f.SideData, avcodec.FrameDisplayMatrix{DisplayMatrix: m})
			d.Remove(Orientation)
			data = nil
		}
	}
	d.AddTo(metadata)
	if data == nil {
		data = d.Append(nil, TIFF)
	}
	f.SideData = append(f.SideData, avcodec.FrameEXIF{Data: string(data)})
}

// floats returns the values of an entry that contains floating-point numbers.
func (e *Entry) floats() (values []float64) {
	for data := range slices.Chunk(e.Data, typeSizes[e.Type].value) {
		if e.Type == Float {
			values = append(values, float64(math.Float32frombits(binary.LittleEndian.Uint32(data))))
		} else {
			values = append(values, math.Float64frombits(binary.LittleEndian.Uint64(data)))
		}
	}
	return values
}
