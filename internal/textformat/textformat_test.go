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

package textformat

import (
	"errors"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/hash"
)

// testSections is a small tree of sections.
var testSections = []Section{
	{Name: "root", Unique: "root", Flags: Wrapper, Children: []string{"files"}},
	{Name: "files", Unique: "files", Flags: Array, Children: []string{"file"}},
	{Name: "file", Unique: "file", Children: []string{"file_tags"}},
	{Name: "tags", Unique: "file_tags", Element: "tag", Flags: VariableFields},
}

// writeFile writes a section with all types of fields.
//
// Parameters:
//   - w: the output.
//   - number: the number of the file.
func writeFile(w *Writer, number int64) error {
	w.Begin("file")
	defer w.End()
	w.Integer("index", number)
	w.Missing("codec", "N/A")
	w.Begin("file_tags")
	defer w.End()
	return w.Text("the title", "a \"b\"\n")
}

// TestFormats compares the output of all formats with the output that FFmpeg gives for such sections.
func TestFormats(t *testing.T) {
	for format, want := range map[string]string{
		"default": "[FILE]\nindex=0\ncodec=N/A\nTAG:the title=a \"b\"\n\n[/FILE]\n" +
			"[FILE]\nindex=1\ncodec=N/A\nTAG:the title=a \"b\"\n\n[/FILE]\n",
		"compact":             "file|index=0|codec=N/A|tag:the title=a \"b\"\\n\nfile|index=1|codec=N/A|tag:the title=a \"b\"\\n\n",
		"csv=print_section=0": "0,N/A,\"a \"\"b\"\"\n\"\n1,N/A,\"a \"\"b\"\"\n\"\n",
		"flat": "files.file.0.index=0\nfiles.file.0.codec=\"N/A\"\nfiles.file.0.tags.the_title=\"a \\\"b\\\"\\n\"\n" +
			"files.file.1.index=1\nfiles.file.1.codec=\"N/A\"\nfiles.file.1.tags.the_title=\"a \\\"b\\\"\\n\"\n",
		"ini": "# ffprobe output\n\n[files.file.0]\nindex=0\ncodec=N/A\n\n[files.file.0.tags]\nthe title=a \"b\"\\n\n\n" +
			"[files.file.1]\nindex=1\ncodec=N/A\n\n[files.file.1.tags]\nthe title=a \"b\"\\n\n",
		"json=c=1": `{
    "files": [
        { "index": 0,
            "tags": { "the title": "a \"b\"\n" } },
        { "index": 1,
            "tags": { "the title": "a \"b\"\n" } }
    ]
}
`,
		"xml": `<?xml version="1.0" encoding="UTF-8"?>
<ffprobe>
    <files>
        <file index="0">
            <tags>
                <tag key="the title" value="a &quot;b&quot;
"/>
            </tags>
        </file>
        <file index="1">
            <tags>
                <tag key="the title" value="a &quot;b&quot;
"/>
            </tags>
        </file>
    </files>
</ffprobe>
`,
	} {
		var out strings.Builder
		w, err := New(&out, format, testSections, Options{})
		if err != nil {
			t.Fatal(err)
		}
		w.Begin("root")
		w.Begin("files")
		if err := errors.Join(writeFile(w, 0), writeFile(w, 1)); err != nil {
			t.Fatal(err)
		}
		w.End()
		w.End()
		if got := out.String(); got != want || w.Err() != nil {
			t.Errorf("%s: got\n%s\nwant\n%s\nerror %v", format, got, want, w.Err())
		}
	}
}

// TestQuantities examines the prefixes, the units and the times.
func TestQuantities(t *testing.T) {
	md5, err := hash.New("md5")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	w, err := New(&out, "default=nk=1:nw=1", testSections, Options{
		Unit: true, Prefix: true, BinaryPrefix: true, Sexagesimal: true, Hash: md5,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Begin("file")
	w.Quantity("a", 1, Byte)
	w.Quantity("b", 1536, Byte)
	w.Quantity("c", 44100, "Hz")
	w.Quantity("d", 2_000_000, "bit/s")
	w.Time("e", 3723500, avutil.Rational{Num: 1, Den: 1000})
	w.Time("f", avutil.NoTimestamp, avutil.Microseconds)
	w.DataHash("g", []byte("abc"))
	w.Data("h", []byte("0123456789abcdef\x00"))
	w.End()
	const want = `1 byte
1.500000 Kibyte
44.100000 KHz
2 Mbit/s
1:02:03.500000
N/A
MD5:900150983cd24fb0d6963f7d28e17f72

00000000: 3031 3233 3435 3637 3839 6162 6364 6566  0123456789abcdef
00000010: 00                                       .

`
	if got := out.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// failing is an output that is full.
type failing struct{}

// Write returns an error.
func (failing) Write([]byte) (int, error) { return 0, errors.New("full") }

// TestErrors examines incorrect formats, incorrect text and an output with an error.
func TestErrors(t *testing.T) {
	for _, format := range []string{"", "none", "csv=e=none:s=", "json=c", "json=c=2", "flat=s=::", "default=sv=never", "default=a=b"} {
		if _, err := New(nil, format, testSections, Options{}); err == nil {
			t.Errorf("%q: no error", format)
		}
	}
	w, err := New(failing{}, "default=sv=fail", testSections, Options{})
	if err != nil {
		t.Fatal(err)
	}
	w.Begin("file")
	if err := w.Text("key", "\xff"); err == nil {
		t.Error("no error for incorrect text")
	}
	w.End()
	if w.Err() == nil {
		t.Error("no error for a full output")
	}
}
