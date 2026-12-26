// Tests of the text for dates
// Copyright (c) 2026 The ffmpeg-go authors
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

package strftime

import (
	"testing"
	"time"
)

// TestFormat compares the texts with those of the C library.
func TestFormat(t *testing.T) {
	date := time.Date(2026, time.March, 5, 14, 7, 9, 0, time.FixedZone("CET", 3600))
	for pattern, want := range map[string]string{
		"%Y%m%d-%H%M%S.ts":     "20260305-140709.ts",
		"%a %A %b %B %e":       "Thu Thursday Mar March  5",
		"%y %C %j %U %W %V %G": "26 20 064 09 09 10 2026",
		"%I%p %l %P %u %w":     "02PM  2 pm 4 4",
		"%s %z %Z":             "1772716029 +0100 CET",
		"%F %T %R %D":          "2026-03-05 14:07:09 14:07 03/05/26",
		"%%03d %v %5d %":       "%03d %v 00005 %",
	} {
		if got := Format(pattern, date); got != want {
			t.Errorf("%q: got %q, want %q", pattern, got, want)
		}
	}
}
