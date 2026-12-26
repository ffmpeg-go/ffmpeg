// Tests for the bitstream filters of JPEG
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

package mjpeg

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// TestMedia100 changes a packet of Media 100 to Motion JPEG B.
func TestMedia100(t *testing.T) {
	const width, height = 720, 486
	// field returns a field. The numbers of its matrices start at the given value.
	field := func(first int, contents string) []byte {
		data := []byte{0, 0, 0, 1}
		for i := range 128 {
			data = binary.BigEndian.AppendUint32(data, uint32(first+i))
		}
		return append(append(data, make([]byte, 8)...), contents...)
	}
	p := &avcodec.Packet{Data: append(field(10, "first"), field(20, "second")...)}
	format := &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: "media100", Width: width, Height: height}}
	f, err := avcodec.NewBitstreamFilter("media100_to_mjpegb", format, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	if err := f.Filter(p, func(p *avcodec.Packet) error { got = p.Data; return nil }); err != nil {
		t.Fatal(err)
	}
	if format.ID != "mjpegb" {
		t.Errorf("got the codec %s", format.ID)
	}
	for i, c := range []struct {
		first    byte
		contents string
	}{{10, "first"}, {20, "second"}} {
		// position returns a number from the header of the field.
		position := func(index int) uint32 { return binary.BigEndian.Uint32(got[8+4*index:]) }
		size, next, tables, frame, contents := position(0), position(2), position(3), position(5), position(7)
		if string(got[4:8]) != "mjpg" || int(size) > len(got) || (next == 0) != (i == 1) {
			t.Fatalf("field %d: the header is not correct: % x", i, got[:40])
		}
		if h := got[frame+3:]; binary.BigEndian.Uint16(h) != height/2 || binary.BigEndian.Uint16(h[2:]) != width {
			t.Errorf("field %d: the size of the picture is not correct", i)
		}
		if m := got[tables+2:]; m[0] != 0 || m[1] != c.first || m[65] != 1 || m[66] != c.first+64 {
			t.Errorf("field %d: the matrices are not correct: % x", i, m[:130])
		}
		if !bytes.Equal(got[contents:size], append([]byte(c.contents), make([]byte, 8)...)) {
			t.Errorf("field %d: got the contents %q", i, got[contents:size])
		}
		got = got[size:]
	}
}

// TestDamaged gives packets with errors to the filters.
func TestDamaged(t *testing.T) {
	const start = "\xFF\xD8"
	for _, c := range []struct {
		filter, sidecar, data string
		correct               bool
	}{
		{"mjpeg2jpeg", "", start, false},
		{"mjpeg2jpeg", "", start + "\xFF\xE0\x00\xFF12345678", false},
		{"mjpeg2jpeg", "", start + "\xFF\xDB\x00\x0212345678", true},
		{"mjpegadump", "", start + "\xFF\xDB\x00\x02", false},
		{"mjpegadump", "", start + "\xFF\xDA\x00", false},
		{"mjpegadump", "", start + "\xFF\xDA\x00\x02", true},
		{"jpegapp", "000000", start, false},                            // The size of the record is not complete.
		{"jpegapp", "00000006FFE10004", start, false},                  // The record is not complete.
		{"jpegapp", "00000006FFDB00046162", start, false},              // The record is not for an application.
		{"jpegapp", "00000005FFE1000461", start, false},                // The segment is not complete.
		{"jpegapp", "00000006FFE100046162", "\xFF\xDB", false},         // The packet is not a picture.
		{"jpegapp", "00000006FFE000046162", start + "\xFF\xE0", false}, // The old segment is not complete.
		{"jpegapp", "00000006FFE100046162", start, true},
	} {
		var options map[string]string
		if c.sidecar != "" {
			options = map[string]string{"sidecar": c.sidecar}
		}
		f, err := avcodec.NewBitstreamFilter(c.filter, &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.MJPEG}}, options)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Filter(&avcodec.Packet{Data: []byte(c.data)}, func(*avcodec.Packet) error { return nil })
		if (err == nil) != c.correct {
			t.Errorf("%s with %q and the option %q: got the error %v", c.filter, c.data, c.sidecar, err)
		}
	}
}
