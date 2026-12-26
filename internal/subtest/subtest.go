// Subtitle files for the tests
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

// Package subtest contains small subtitle files for the tests. The files have the markup and the errors that are frequent.
package subtest

import (
	"embed"
	"maps"
	"path"
	"testing"
)

//go:embed samples
var files embed.FS

// Samples gives the name of the demuxer for each file whose format FFmpeg can read.
var Samples = map[string]string{
	"example.ass": "ass", "example.srt": "srt", "example.vtt": "webvtt", "example.pjs": "pjs", "example.stl": "stl",
	"example.sub": "subviewer1", "example.txt": "vplayer", "example.scc": "scc", "example.aqt": "aqtitle", "example.jss": "jacosub",
	"example.lrc": "lrc", "example-microdvd.sub": "microdvd", "example-mpl2.txt": "mpl2", "example-mpsub.sub": "mpsub",
	"example.rcwt": "rcwt", "example.rt": "realtext", "example.smi": "sami", "example-subviewer.sub": "subviewer",
	"example.json": "tedcaptions", "example.mcc": "mcc",
}

// Others is similar to Samples, for the formats that FFmpeg cannot read.
var Others = map[string]string{"example-ebu.stl": "ebu_stl", "example.ttml": "ttml", "example.usf": "usf"}

// All returns the files of Samples and Others.
func All() map[string]string {
	all := maps.Clone(Samples)
	maps.Copy(all, Others)
	return all
}

// Load returns the contents of a file.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file.
func Load(tb testing.TB, name string) []byte {
	tb.Helper()
	data, err := files.ReadFile(path.Join("samples", name))
	if err != nil {
		tb.Fatal(err)
	}
	return data
}
