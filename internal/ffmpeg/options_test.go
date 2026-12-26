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

package ffmpeg

import (
	"strings"
	"testing"
)

// FuzzArguments gives bad arguments to the command. The result must have an output file, or there must be an
// error.
func FuzzArguments(f *testing.F) {
	f.Add("-y -i a.wav -c:a pcm_s24le -ss 1 -t 2:00 b.wav")
	f.Add("-f rawvideo -s 4x4 -r 25 -i - -metadata a=b -frames:v 3 -")
	f.Add("-h")
	f.Add("-lavfi sine[a] -itsoffset 1 -i b.wav -map [a] -map 0:a:0? -shortest -c:a:0 copy -")
	f.Fuzz(func(t *testing.T, arguments string) {
		c, err := parseArguments(strings.Split(arguments, " "))
		if err == nil && c.show == "" && len(c.outputs) == 0 {
			t.Errorf("%q: a file is missing", arguments)
		}
	})
}
