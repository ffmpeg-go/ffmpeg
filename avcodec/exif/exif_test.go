// Tests of EXIF metadata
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

package exif

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// sample returns metadata with all types of values, a subdirectory, private data of a camera and a second directory.
func sample() *Directory {
	small := &Directory{Entries: []Entry{{Tag: 0x103, Type: Short, Data: []byte{6, 0}}}}
	private := &Directory{Entries: []Entry{{Tag: 1, Type: Long, Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}}}}
	return &Directory{Entries: []Entry{
		{Tag: Orientation, Type: Short, Data: []byte{6, 0}},
		{Tag: 0x10F, Type: Text, Data: []byte("Camera\x00")},
		{Tag: 0x11A, Type: Rational, Data: []byte{72, 0, 0, 0, 1, 0, 0, 0}},
		{Tag: 0x9999, Type: SignedShort, Data: []byte{0xFE, 0xFF, 5, 0, 6, 0}},
		{Tag: 0x9998, Type: Double, Data: []byte{0, 0, 0, 0, 0, 0, 0xF8, 0x3F}},
		{Tag: 0x9997, Type: SignedByte, Data: []byte{0xFF}},
		{Tag: Camera, Type: Subdirectory, Directory: &Directory{Entries: []Entry{
			{Tag: MakerNote, Type: Subdirectory, Directory: private, Lead: []byte("SIGMA\x00\x00\x00\x01\x02")},
		}}},
		{Tag: firstExtra, Type: Subdirectory, Directory: small},
	}}
}

// TestRoundTrip writes metadata in each format and reads it.
func TestRoundTrip(t *testing.T) {
	want := &avutil.Dict{}
	sample().AddTo(want)
	for format := TIFF; format <= JPEG; format++ {
		data := sample().Append(nil, format)
		d, err := Parse(data, format)
		if err != nil {
			t.Errorf("format %d: %v", format, err)
			continue
		}
		got := &avutil.Dict{}
		d.AddTo(got)
		if got.Len() != want.Len() {
			t.Errorf("format %d: %d properties, want %d", format, got.Len(), want.Len())
		}
		for key, value := range want.All() {
			if v, _ := got.Get(key); v != value {
				t.Errorf("format %d: %s is %q, want %q", format, key, v, value)
			}
		}
		if again := d.Append(nil, format); !bytes.Equal(again, data) {
			t.Errorf("format %d: the second copy is different", format)
		}
	}
	for key, value := range map[string]string{
		"Make": "Camera", "XResolution": "     72:1      ", "0x9999": "     -2,       5,       6", "0x9998": "1.5", "0x9997": " -1",
		"ExifIFD/MakerNote/GPSLatitudeRef": "67305985, 134678021",
	} {
		if v, _ := want.Get(key); v != value {
			t.Errorf("%s is %q, want %q", key, v, value)
		}
	}
}

// TestDirectory makes sure that a program can change the entries.
func TestDirectory(t *testing.T) {
	d := sample()
	if v := d.Get(Orientation).Integers(); len(v) != 1 || v[0] != 6 {
		t.Errorf("the orientation is %v", v)
	}
	d.Set(Entry{Tag: Orientation, Type: Short, Data: []byte{1, 0}})
	if n := len(sample().Entries); len(d.Entries) != n || d.Get(Orientation).Integers()[0] != 1 {
		t.Error("the entry did not change")
	}
	if !d.Remove(Orientation) || d.Remove(Orientation) || d.Get(Orientation) != nil {
		t.Error("the entry still exists")
	}
}

// TestOrientation makes sure that the matrix of each orientation gives the same orientation.
func TestOrientation(t *testing.T) {
	for want := 1; want <= 8; want++ {
		m, correct := Matrix(want)
		if got := OrientationOf(&m); !correct || got != want {
			t.Errorf("orientation %d becomes %d", want, got)
		}
	}
	if _, correct := Matrix(9); correct {
		t.Error("orientation 9 is correct")
	}
}

// FuzzParse makes sure that damaged data does not stop the program, and that the parser can read the data that it accepted again.
func FuzzParse(f *testing.F) {
	for format := TIFF; format <= JPEG; format++ {
		f.Add(sample().Append(nil, format), int(format))
	}
	f.Fuzz(func(t *testing.T, data []byte, format int) {
		if d, err := Parse(data, Format(format)); err == nil {
			d.AddTo(&avutil.Dict{})
			d.Append(nil, Format(format))
		}
	})
}

// TestAttach makes sure that the orientation becomes a display matrix, and that the frame keeps the other properties.
func TestAttach(t *testing.T) {
	d := sample()
	d.Remove(Orientation)
	d.Entries = append(d.Entries, Entry{Tag: Orientation, Type: Short, Data: []byte{6, 0}})
	var f avutil.Frame
	var metadata avutil.Dict
	if err := Attach(&f, &metadata, d.Append(nil, TIFF), TIFF); err != nil {
		t.Fatal(err)
	}
	if len(f.SideData) != 2 || metadata.Len() == 0 {
		t.Fatalf("the frame has %d properties and %d tags", len(f.SideData), metadata.Len())
	}
	m := f.SideData[0].(avcodec.FrameDisplayMatrix).DisplayMatrix
	if got := OrientationOf(&m); got != 6 {
		t.Errorf("the orientation is %d", got)
	}
	kept, err := Parse([]byte(f.SideData[1].(avcodec.FrameEXIF).Data), TIFF)
	if err != nil || kept.Get(Orientation) != nil {
		t.Errorf("the data still has the orientation (error %v)", err)
	}
}
