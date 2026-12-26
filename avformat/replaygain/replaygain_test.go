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

package replaygain

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestParse reads correct and incorrect numbers.
func TestParse(t *testing.T) {
	const missing = -7
	for text, want := range map[string]int32{
		"-6.50 dB": -650000, "+1.234567 dB": 123456, " 0.5": 50000, "-0.25": -25000, "3": 300000,
		"21474.83647": 2147483647, "21474.83648": missing, "99999999999": missing, "x": 0,
	} {
		var d avutil.Dict
		d.Set("key", text)
		if got := parse(&d, "key", missing); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
	if got := parse(&avutil.Dict{}, "key", missing); got != missing {
		t.Errorf("no key: got %d", got)
	}
}

// TestStream moves the information from metadata to a stream and back.
func TestStream(t *testing.T) {
	var d avutil.Dict
	d.Set("replaygain_track_gain", "-3.5 dB")
	d.Set("replaygain_track_peak", "0.987654")
	want := Gain{Track: -350000, TrackPeak: 98765, Album: Unknown}
	var s avcodec.Parameters
	FromMetadata(&d).Export(&s)
	if got, ok := FromStream(&s); !ok || got != want {
		t.Errorf("got %+v, %v, want %+v", got, ok, want)
	}
	var empty avcodec.Parameters
	FromMetadata(&avutil.Dict{}).Export(&empty)
	if got, ok := FromStream(&empty); ok {
		t.Errorf("got %+v from a stream without a gain", got)
	}
}
