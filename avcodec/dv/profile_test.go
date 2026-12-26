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

package dv

import (
	"testing"
)

// TestProfiles makes a header for each profile and finds the profile again.
func TestProfiles(t *testing.T) {
	for i := range profiles {
		want := &profiles[i]
		frame := make([]byte, want.FrameSize)
		if want.Second {
			frame[3] = 0x80
		}
		frame[80*5+48+3] = want.Type
		if i == 2 { // Its header is different from that of the profile with IEC 61834 only in the application code.
			frame[4] = 1
		}
		if got := FrameProfile(nil, frame); got != want {
			t.Errorf("profile %d: got %+v", i, got)
		}
		if got := FindProfile(want.Width, want.Height, want.Format, want.TimeBase.Inverse()); got == nil || got.FrameSize != want.FrameSize {
			t.Errorf("profile %d: got %+v for its size", i, got)
		}
		// Each number of the audio order must occur one time. Otherwise samples are missing.
		seen := map[uint8]bool{}
		for _, row := range want.AudioShuffle {
			for _, at := range row {
				seen[at] = true
			}
		}
		if len(seen) != 9*len(want.AudioShuffle) {
			t.Errorf("profile %d: the order of the audio has only %d numbers", i, len(seen))
		}
	}
	if FrameProfile(nil, make([]byte, ProfileSize-1)) != nil {
		t.Error("a short frame has a profile")
	}
}
