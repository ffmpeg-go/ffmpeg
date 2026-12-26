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
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

// TestNewCodes examines the lengths of the calculated Huffman codes. The code that has only ones must stay free.
func TestNewCodes(t *testing.T) {
	random := lfg.New(5)
	for _, symbols := range []int{1, 2, 3, 12, 100, 256} {
		var counts [256]int
		size, last := 0, 1
		for i := range symbols {
			// The counts of a Fibonacci series make the longest codes.
			counts[i], size, last = size+last, size+last, size
			if size > 1<<30 || symbols > 100 {
				counts[i], size, last = 1+int(random.Next()>>20), 0, 1
			}
		}
		codes := NewCodes(&counts)
		space := 1 << maxCodeLength
		for i, count := range counts {
			length := codes.Lengths[i]
			if (count != 0) != (length != 0) || length > maxCodeLength {
				t.Fatalf("%d symbols: symbol %d with the count %d has a code with %d bits", symbols, i, count, length)
			}
			if length != 0 {
				space -= 1 << (maxCodeLength - length)
			}
		}
		if space <= 0 {
			t.Errorf("%d symbols: the codes use all bit patterns", symbols)
		}
	}
}

// TestAppendEscaped examines the zero after each byte 0xFF, and the bits at the end.
func TestAppendEscaped(t *testing.T) {
	for _, test := range []struct {
		skip int
		want []byte
	}{{0, []byte{0xFF, 0, 0x12, 0xFF, 0, 0x7F}}, {1, []byte{0xFF, 0x12, 0xFF, 0, 0x7F}}, {-3, []byte{0xFF, 0, 0x12, 0xFF, 0, 0x7F}}} {
		var w, source bitio.Writer
		source.Bits(25, 0xFF12FF<<1)
		if AppendEscaped(&w, &source, test.skip); !bytes.Equal(w.Bytes(), test.want) {
			t.Errorf("skip %d: got % x, want % x", test.skip, w.Bytes(), test.want)
		}
	}
}

// TestHeader examines the segments of a header that has an ICC profile and a gain map. The commands of FFmpeg cannot make these.
func TestHeader(t *testing.T) {
	one, two := avcodec.SideRational{Num: 1, Den: 1}, avcodec.SideRational{Num: 2, Den: 1}
	gain := avcodec.GainMap{BaseColors: 1, BaseRoom: avcodec.SideRational{Den: 1}, AlternateRoom: two, ChannelCount: 1}
	for i := range gain.Channels {
		gain.Channels[i] = avcodec.GainMapChannel{
			Min: avcodec.SideRational{Num: -1, Den: 3}, Max: two, Gamma: one, BaseOffset: avcodec.SideRational{Num: 1, Den: 64}, AlternateOffset: one,
		}
	}
	profile := strings.Repeat("profile ", 10000)
	format := &avcodec.Parameters{PixelFormat: avutil.PixelFormatYUVJ422P, Width: 100, Height: 50, SampleAspect: avutil.Rational{Num: 4, Den: 3}}
	p := &Picture{
		Format: format, Matrices: new([2][64]byte), Tables: &Usual, GainMapXMP: Automatic,
		SideData: avutil.FrameDataList{avcodec.FrameICCProfile{Data: profile}, avcodec.FrameGainMap{GainMap: gain}},
	}
	data, err := p.AppendHeader(nil)
	if err != nil {
		t.Fatal(err)
	}
	var h header
	if h.read(data); h.width != 100 || h.height != 50 || h.aspect != format.SampleAspect || h.sampling != 0x22121200 {
		t.Errorf("the header is %+v", h)
	}
	var markers []byte
	var gotProfile string
	for rest := data[2:]; len(rest) > 0; {
		size := int(binary.BigEndian.Uint16(rest[2:]))
		segment := string(rest[4 : 2+size])
		markers = append(markers, rest[1])
		if after, found := strings.CutPrefix(segment, profileName); found {
			gotProfile += after[2:]
		}
		if rest[1] == markerAPP1 && !strings.Contains(segment, "hdrgm:GainMapMin=\"-0.333333\"\n     hdrgm:GainMapMax=\"2\"") {
			t.Errorf("the XMP packet is %s", segment)
		}
		if after, found := strings.CutPrefix(segment, gainMapName); found {
			if got, err := avcodec.ParseGainMap([]byte(after)); err != nil || got.BaseRoom != gain.BaseRoom || got.Channels != gain.Channels {
				t.Errorf("the gain map is %+v, %v", got, err)
			}
		}
		rest = rest[2+size:]
	}
	want := []byte{markerJFIF, markerAPP2, markerAPP2, markerAPP1, markerAPP2, markerComment, markerQuantizer, markerHuffman, markerFirstFrame, markerScan}
	if !bytes.Equal(markers, want) {
		t.Errorf("the markers are % x, not % x", markers, want)
	}
	if gotProfile != profile {
		t.Errorf("the profile has %d bytes, not %d", len(gotProfile), len(profile))
	}

	gain.BaseColors = 0
	p.SideData, p.GainMapXMP = avutil.FrameDataList{avcodec.FrameGainMap{GainMap: gain}}, Always
	if _, err := p.AppendHeader(nil); err != ErrGainMapXMP {
		t.Errorf("a gain map that XMP cannot describe gives the error %v", err)
	}
}
