// Tests of Kate and OggSpots in Ogg files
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

package ogg_test

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	_ "github.com/avsuite-go/ffmpeg/avcodec/timedtext"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// TestKate reads a file of the program kateenc of libkate. The first event has an image, a motion and a region of its own.
func TestKate(t *testing.T) {
	in, packets := formattest.Read(t, "", formattest.Load(t, "kate.ogg"), nil)
	s := in.Streams[0]
	if language, _ := s.Metadata.Get("language"); s.ID != "kate" || language != "eng" {
		t.Errorf("got the codec %s and the language %q", s.ID, language)
	}
	found, err := avcodec.FindDecoder(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := found.New(&s.Parameters, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range packets {
		if err := d.Decode(p, func(f *avutil.Frame) error {
			got = append(got, fmt.Sprintf("%d+%d %s", p.PTS, p.Duration, ass.ParseEvent(f.Subtitle.Regions[0].Event).Text))
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
	want := []string{
		`1000+3000 {\an2\pos(192,86)}with {\b1}picture{\b0} & more\Nline`,
		`5000+2000 {\an7\pos(54,204)}{\b1\fnCourier\fs17\1c&H0080FF&}Plain <b> text\Nin two lines`,
		`6000+3000 {\an3}{\q2}{\i1\u1}on{\u0} the {\s1}right{\s0} side`,
		`10000+2000 The usual place`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// page makes an Ogg page with one packet.
//
// Parameters:
//   - number: the number of the page. The first page has a flag.
//   - granule: the time.
//   - packet: the packet. It has less than 255 bytes.
func page(number uint32, granule uint64, packet []byte) []byte {
	le := binary.LittleEndian
	data := append([]byte("OggS\x00"), 0)
	if number == 0 {
		data[5] = 2
	}
	data = le.AppendUint32(le.AppendUint64(data, granule), 1)
	data = le.AppendUint32(le.AppendUint32(data, number), 0)
	return append(append(data, 1, byte(len(packet))), packet...)
}

// TestSpots reads a file with two pictures. The second packet has a format that is not that of the stream.
func TestSpots(t *testing.T) {
	const shift = 32
	le := binary.LittleEndian
	header := le.AppendUint16([]byte("SPOTS\x00\x00\x00\x00\x00"), 1)
	header = le.AppendUint64(le.AppendUint64(header, 1), 30) // These numbers are exchanged in some files.
	header = append(header, shift, 0, 0, 0)
	header = le.AppendUint16(le.AppendUint16(append(header, "PNG\x00\x00\x00\x00\x00"...), 640), 480)
	header = append(header, make([]byte, 52-len(header))...)

	picture := func(format, data string) []byte {
		p := append(le.AppendUint32(nil, 24), format...)
		return append(append(p, make([]byte, 24-len(p))...), data...)
	}
	file := page(0, 0, header)
	file = append(file, page(1, 30<<shift, picture("PNG", "first"))...)
	file = append(file, page(2, 45<<shift, picture("GIF", "other"))...)
	file = append(file, page(3, 60<<shift, picture("PNG", "second"))...)
	repair(file)

	in, packets := formattest.Read(t, "", file, nil)
	s := in.Streams[0]
	if s.ID != avcodec.PNG || s.Width != 640 || s.Height != 480 || s.TimeBase != (avutil.Rational{Num: 1, Den: 30}) {
		t.Errorf("got %s, %dx%d, %v", s.ID, s.Width, s.Height, s.TimeBase)
	}
	var got []string
	for _, p := range packets {
		got = append(got, fmt.Sprintf("%d %s", p.PTS, p.Data))
	}
	if want := []string{"30 first", "60 second"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	formattest.Damage(t, "ogg", file, repair)
}

// TestDamagedKate reads damaged Kate files.
func TestDamagedKate(t *testing.T) {
	formattest.Damage(t, "ogg", formattest.Load(t, "kate.ogg"), repair)
}

// FuzzKate decodes the headers and an event that the fuzzer makes. The decoder must not fail with a panic.
func FuzzKate(f *testing.F) {
	in, packets := formattest.Read(f, "", formattest.Load(f, "kate.ogg"), nil)
	for _, p := range packets {
		f.Add(in.Streams[0].Extradata, p.Data)
	}
	f.Fuzz(func(t *testing.T, headers, event []byte) {
		found, err := avcodec.FindDecoder("kate")
		if err != nil {
			t.Fatal(err)
		}
		d, err := found.New(&avcodec.Parameters{Type: avcodec.Subtitle, ID: "kate", Extradata: headers}, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		_ = d.Decode(&avcodec.Packet{Data: event}, func(*avutil.Frame) error { return nil }) // The data can be damaged.
	})
}
