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

package language

import "testing"

// TestConvert examines languages with one, two and three codes, and codes that FFmpeg does not find.
func TestConvert(t *testing.T) {
	for _, c := range [][4]string{
		{"ger", "ger", "deu", "de"}, {"deu", "ger", "deu", "de"}, {"en", "eng", "eng", "en"}, {"ace", "ace", "ace", ""},
		{"chi", "chi", "zho", "zh"}, {"zh", "", "", ""}, {"iw", "", "", ""}, {"xyz", "", "", ""}, {"", "", "", ""},
	} {
		for space := range Space(3) {
			if got := Convert(c[0], space); got != c[1+space] {
				t.Errorf("Convert(%q, %d) = %q, not %q", c[0], space, got, c[1+space])
			}
		}
	}
}
