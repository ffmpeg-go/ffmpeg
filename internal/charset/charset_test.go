// Tests for the character sets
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

package charset

import "testing"

// TestDecode converts one text of each type.
func TestDecode(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"ISO6937", "T\xC2el\xC2evision \xA4 \xD4 \xE1", ""},
		{"ISO6937", "T\xC2el\xC2evision \xA8 \xD4 \xE1", "Télévision ¤ ™ Æ"},
		{"ISO6937", "caf\xC2", ""},
		{"ISO-8859-5", "\xBF\xE0\xD8", "При"},
		{"ISO-8859-9", "\xFD", "ı"},
		{"UCS-2BE", "\x04\x1F\x04\x40", "Пр"},
		{"GB2312", "\xB0\xA1", "啊"},
		{"KSC_5601", "\xB0\xA1", "가"},
		{"UTF-8", "é", "é"},
		{"UTF-8", "\xE9", ""},
		{"ASCII", "abc", "abc"},
		{"ASCII", "\xE9", ""},
		{"other", "abc", ""},
	} {
		got, err := Decode(c.name, []byte(c.in))
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: got %q and %v, want %q", c.name, got, err, c.want)
		}
	}
}
