// Tests for the demuxer for SBaGen scripts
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

package sbg

import (
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// files is an archive with scripts that have absolute and relative times, blocks, changes between sounds, and all types of sound.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg.
func TestRead(t *testing.T) {
	const reference = ".txt"
	scripts := formattest.Archive(t, files)
	for name, script := range scripts {
		if strings.HasSuffix(name, reference) {
			continue
		}
		if got, want := formattest.DescribeFile("", script), string(scripts[name+reference]); got != want {
			t.Errorf("%s: got\n%swant\n%s", name, got, want)
		}
	}
}

// TestErrors reads scripts that FFmpeg also refuses.
func TestErrors(t *testing.T) {
	const tone = "a: 1/1\n"
	for name, text := range map[string]string{
		"a sound that needs a file":     "a: mix/50\nNOW a\n",
		"a sequence":                    "-i 100/10\n",
		"a block in itself":             "a: {\n+0:00 a\n}\nNOW a\n",
		"a name without a definition":   tone + "NOW b\n",
		"no absolute time":              tone + "+0:10 a\n",
		"a wave":                        "wave01: 1 2 3\nNOW a\n",
		"a frequency that is too large": "a: 40000/1\nNOW a\n",
		"a block without an end":        "a: {\n+0:0 b\n",
		"too many sounds":               "a: 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1 1/1\nNOW a\n",
		"text after a name":             tone + "NOW a x\n",
		"a sample rate":                 "-r 20\n" + tone + "NOW a\n",
		"an unknown option":             "-x\n" + tone + "NOW a\n",
		"an option without a value":     "-L\n" + tone + "NOW a\n",
		"a different speed":             "-q 2\n" + tone + "NOW a\n",
		"a negative duration":           "-L 0:0:-5\n" + tone + "NOW a\n",
		"an absolute time in a block":   tone + "b: {\n1:00 a\n}\nNOW b\n",
		"no events":                     "# text\n",
		"times in the wrong order":      tone + "200:00 a\n1:00 a\n",
	} {
		if _, err := openScript([]byte(text)); err == nil {
			t.Errorf("no error for %s", name)
		}
	}
}

// FuzzDemuxer reads scripts that the fuzzer makes. Most of them have no end, thus the test reads only some packets.
func FuzzDemuxer(f *testing.F) {
	for _, script := range formattest.Archive(f, files) {
		f.Add(script)
	}
	f.Fuzz(func(_ *testing.T, script []byte) {
		in, err := openScript(script)
		if err != nil {
			return
		}
		defer in.Close()
		for range 10 {
			if in.ReadPacket(&avcodec.Packet{}) != nil {
				break
			}
		}
	})
}

// openScript opens a script.
//
// Parameters:
//   - script: the text.
func openScript(script []byte) (*avformat.Input, error) {
	descriptor, err := avformat.DemuxerByName("sbg")
	if err != nil {
		return nil, err
	}
	return avformat.NewInput(avformat.NewMemoryResource(script), "", avformat.InputOptions{Format: descriptor})
}

// BenchmarkParse measures the speed of the parser, which also examines the start of files with other formats.
func BenchmarkParse(b *testing.B) {
	text := string(formattest.Archive(b, files)["abs.sbg"])
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		if _, err := parse(text); err != nil {
			b.Fatal(err)
		}
	}
}
