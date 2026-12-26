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

package sei

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// messages has examples of all types, with the data that a frame gets from them.
var messages = []struct {
	name, data string
	kind       int
	want       string
}{
	{"captions", "b500314741393403c2fffc9420fc942cff", typeRegistered, "avcodec.FrameCaptions{frameProperty:{} Data:\xfc\x94 \xfc\x94,}"},
	{"unregistered", "000102030405060708090a0b0c0d0e0f41", typeUnregistered, "avcodec.FrameUserData{frameProperty:{} Data:\x00\x01\x02\x03\x04\x05\x06\a\b\t\n\v\f\r\x0e\x0fA}"},
	{"two views", "8182090000", typePacking, "right_leftavcodec.FrameStereo3D{frameProperty:{} Stereo3D:{Type:side by side Flags:1 View:packed PrimaryEye:none Baseline:0 " +
		"DisparityAdjustment:{Num:0 Den:1} FieldOfView:{Num:0 Den:1}}}"},
	{"one view", "a0", typePacking, "mono"},
	{"orientation", "10000004", typeOrientation, "avcodec.FrameDisplayMatrix{frameProperty:{} " +
		"DisplayMatrix:[-65536 0 0 0 -65536 0 0 0 1073741824]}"},
	{"no orientation", "80", typeOrientation, ""},
	{"mastering", "33c2 86c4 1d4c 0bb8 84d0 3e80 3d13 4042 00989680 00000032", typeMastering, "avcodec.FrameMasteringDisplay{" +
		"colorProperty:{frameProperty:{}} MasteringDisplay:{Primaries:[[{Num:34000 Den:50000} {Num:16000 Den:50000}] [{Num:13250 Den:50000} " +
		"{Num:34500 Den:50000}] [{Num:7500 Den:50000} {Num:3000 Den:50000}]] WhitePoint:[{Num:15635 Den:50000} {Num:16450 Den:50000}] " +
		"MinLuminance:{Num:50 Den:10000} MaxLuminance:{Num:10000000 Den:10000} HasPrimaries:1 HasLuminance:1}}"},
	{"content light", "03e80190", typeContentLight, "avcodec.FrameContentLight{colorProperty:{frameProperty:{}} ContentLight:{Max:1000 MaxAverage:400}}"},
	{"ambient viewing", "0000c3503d134042", typeAmbientViewing, "avcodec.FrameAmbientViewing{frameProperty:{} " +
		"AmbientViewing:{Illuminance:{Num:50000 Den:10000} X:{Num:15635 Den:50000} Y:{Num:16450 Den:50000}}}"},
	{"format", "b500314454473141f9", typeRegistered, "avcodec.FrameActiveFormat{frameProperty:{} Format:9}"},
	{"enhancement", "b4000050010203", typeRegistered, "avcodec.FrameEnhancement{frameProperty:{} Data:\x01\x02\x03}"},
	{"unknown", "0102", 250, ""},
}

// add gives a message to an empty collection and returns the data that a frame gets.
//
// Parameters:
//   - kind: the type of the message.
//   - data: the contents.
func add(kind int, data []byte) string {
	m, f := Messages{H264: true}, avutil.Frame{}
	m.Add(kind, data)
	m.Attach(&f)
	text := m.StereoMode()
	for _, s := range f.SideData {
		text += fmt.Sprintf("%T%+v", s, s)
	}
	return strings.TrimSpace(text)
}

// TestMessages reads messages and the damaged forms of them.
func TestMessages(t *testing.T) {
	for _, c := range messages {
		data, err := hex.DecodeString(strings.ReplaceAll(c.data, " ", ""))
		if err != nil {
			t.Fatal(err)
		}
		if got := add(c.kind, data); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		for size := range data {
			add(c.kind, data[:size]) // This must not fail with a panic.
		}
	}
}

// TestReset examines which information stays valid for the next picture.
func TestReset(t *testing.T) {
	var m Messages
	m.Add(typeTransfer, []byte{18})
	m.Add(typeContentLight, []byte{1, 2, 3, 4})
	m.Reset()
	var f avutil.Frame
	if m.Attach(&f); len(f.SideData) != 0 {
		t.Errorf("the next picture also has %v", f.SideData)
	}
	if got := m.Transfer(avutil.TransferBT709); got != 18 {
		t.Errorf("got the function %v, want 18", got)
	}
}
