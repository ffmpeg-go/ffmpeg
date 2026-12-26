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

package avutil

import (
	"testing"
	"time"
)

// TestParseDate reads dates in the forms that FFmpeg permits.
func TestParseDate(t *testing.T) {
	for text, want := range map[string]string{
		"2026-12-25T10:20:30.5Z":     "2026-12-25T10:20:30.500000Z",
		"2026 - 12 - 25  102030z":    "2026-12-25T10:20:30.000000Z",
		"20261225 10:20:30+01:30":    "2026-12-25T08:50:30.000000Z",
		"20261225t10:20:30-0130":     "2026-12-25T11:50:30.000000Z",
		"1969-1-1 1:2:3.1234567-02":  "1969-01-01T03:02:03.123456Z",
		"2021-02-30T00:00:00Z":       "2021-03-02T00:00:00.000000Z",
		"2026-12-25":                 "",
		"2026-13-25T10:20:30Z":       "",
		"2026-12-25T10:20:30Z extra": "",
		"2026-12-25T10:20:30+":       "",
		"":                           "",
	} {
		got, err := ParseDate(text)
		if (err != nil) != (want == "") || err == nil && FormatDate(got) != want {
			t.Errorf("%q: %v, %v, not %s", text, got, err, want)
		}
	}
	if got, err := ParseDate("12:30:00Z"); err != nil || got.Format("2006-01-02 15:04") != time.Now().UTC().Format("2006-01-02 ")+"12:30" {
		t.Errorf("a time without a date: %v, %v", got, err)
	}
	if got, err := ParseDate("now"); err != nil || time.Since(got) > time.Minute {
		t.Errorf("now: %v, %v", got, err)
	}
}

// TestFormatClock compares the text with that of the C library.
func TestFormatClock(t *testing.T) {
	const format = "%a|%A|%b|%B|%c|%C|%d|%D|%e|%F|%g|%G|%h|%H|%I|%j|%k|%l|%m|%M|%p|%P|%r|%R|%s|%S|%T|%u|%U|%V|%w|%W|%x|%X|%y|%Y|%z|%Z|%%"
	for seconds, want := range map[int64]string{
		1137023999: "Wed|Wednesday|Jan|January|Wed Jan 11 23:59:59 2006|20|11|01/11/06|11|2006-01-11|06|2006|Jan|23|11|011|23|11|01|59|PM|pm|11:59:59 PM|23:59|1137023999|59|23:59:59|3|02|02|3|02|01/11/06|23:59:59|06|2006|+0000|UTC|%",
		1735736465: "Wed|Wednesday|Jan|January|Wed Jan  1 13:01:05 2025|20|01|01/01/25| 1|2025-01-01|25|2025|Jan|13|01|001|13| 1|01|01|PM|pm|01:01:05 PM|13:01|1735736465|05|13:01:05|3|00|01|3|00|01/01/25|13:01:05|25|2025|+0000|UTC|%",
	} {
		if got := FormatClock(format, time.Unix(seconds, 0).UTC()); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	if got := FormatClock("a%n%t%", time.Unix(0, 0)); got != "a\n\t%" {
		t.Errorf("got %q", got)
	}
}
