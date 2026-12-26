// Comparison of many small files with FFmpeg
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

package formattest

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// referenceExtension is the extension of the texts with the correct results in an archive.
const referenceExtension = ".txt"

// Archive returns the files of a ZIP archive in the directory testdata. One archive has less data than many small files.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the archive.
func Archive(tb testing.TB, name string) map[string][]byte {
	tb.Helper()
	data := Load(tb, name)
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		tb.Fatal(err)
	}
	files := make(map[string][]byte, len(archive.File))
	for _, entry := range archive.File {
		file, err := entry.Open()
		if err != nil {
			tb.Fatal(err)
		}
		files[entry.Name], err = io.ReadAll(file)
		if err = errors.Join(err, file.Close()); err != nil {
			tb.Fatal(err)
		}
	}
	return files
}

// CheckArchive reads all files of an archive and compares the results with those of FFmpeg, which are in the same archive. It also
// reads the files with errors in them. A file in a directory needs the name of the directory as its format, because the format has
// no probe function. All other tests find the format from the data.
//
// Parameters:
//   - t: the test.
//   - name: the name of the archive in the directory testdata.
func CheckArchive(t *testing.T, name string) {
	t.Helper()
	files := Archive(t, name)
	// Each file has a text. A large archive has many similar files, thus the test makes fewer copies of each.
	const total, least, most = 20000, 50, 400
	copies := min(max(total/max(len(files)/2, 1), least), most)
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(file, referenceExtension) {
			continue
		}
		t.Run(file, func(t *testing.T) {
			format := formatOf(file)
			if got, want := DescribeFile(format, files[file]), string(files[file+referenceExtension]); got != want {
				t.Errorf("got\n%swant\n%s", got, want)
			}
			damage(t, format, files[file], nil, copies)
		})
	}
}

// Rewrite describes a copy of a file from an archive to a different file.
type Rewrite struct {
	File    string            // The name in the archive.
	Format  string            // The new format.
	Options map[string]string // The options of the muxer. The map can be nil.
	Sum     string            // The MD5 checksum of the file that FFmpeg makes.

	// Prepare changes the input before the copy, or is nil. A test can set the properties that only a decoder finds.
	Prepare func(in *avformat.Input)
}

// CheckArchiveRemux does the same as [CheckRemux] for files of an archive.
//
// Parameters:
//   - t: the test.
//   - name: the name of the archive in the directory testdata.
//   - rewrites: the copies.
func CheckArchiveRemux(t *testing.T, name string, rewrites []Rewrite) {
	t.Helper()
	files := Archive(t, name)
	for _, r := range rewrites {
		if got := remux(t, r.Format, r.Options, formatOf(r.File), files[r.File], r.Prepare); got != r.Sum {
			t.Errorf("%s to %s %v: incorrect file with the checksum %s", r.File, r.Format, r.Options, got)
		}
	}
}

// FuzzArchive reads files that the fuzzer makes from the files of an archive.
//
// Parameters:
//   - f: the test.
//   - name: the name of the archive in the directory testdata.
func FuzzArchive(f *testing.F, name string) {
	files := Archive(f, name)
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(file, referenceExtension) {
			f.Add(formatOf(file), files[file], false)
			f.Add(formatOf(file), files[file], true)
		}
	}
	f.Fuzz(func(t *testing.T, format string, data []byte, pipe bool) { CheckDamaged(t, format, data, pipe) })
}

// formatOf returns the format for a file in an archive, or an empty text.
//
// Parameters:
//   - file: the name of the file.
func formatOf(file string) string {
	if directory := path.Dir(file); directory != "." {
		return directory
	}
	return ""
}

// DescribeFile returns a text with the results for a file. Refer to describeInput.
//
// Parameters:
//   - format: the name of the format, or empty to find it from the data.
//   - data: the file.
func DescribeFile(format string, data []byte) string {
	return describeInput(open(format, &testmedia.Memory{Data: data}, nil))
}

// DescribeAddress does the same as [DescribeFile] for a file that refers to other files.
//
// Parameters:
//   - format: the name of the format, or empty to find it from the data.
//   - address: the address of the file.
//   - private: the options of the demuxer. The map can be nil.
func DescribeAddress(format, address string, private map[string]string) string {
	options, err := inputOptions(format, private)
	if err != nil {
		return describeInput(nil, err)
	}
	return describeInput(avformat.OpenInput(address, options))
}

// CheckAddress reads a file in the directory testdata that refers to other files, and compares the result with that of FFmpeg. It
// is in a file with the same name and the extension ".txt".
//
// Parameters:
//   - t: the test.
//   - format: the name of the format, or empty to find it from the data.
//   - name: the name of the file.
func CheckAddress(t *testing.T, format, name string) {
	t.Helper()
	got := DescribeAddress(format, filepath.Join("testdata", name), nil)
	if want := string(Load(t, name+referenceExtension)); got != want {
		t.Errorf("%s: got\n%swant\n%s", name, got, want)
	}
}

// describeInput returns a text with the format, the metadata, the streams, the packets, the chapters, the error at the end of a file
// and the result of a seek operation. Refer to [Describe].
//
// Parameters:
//   - in: the input. The function closes it.
//   - err: the error if there is no input.
func describeInput(in *avformat.Input, err error) string {
	const seekTime = 100_000 // In microseconds.
	if err != nil {
		return fmt.Sprintf("error: %v\n", err)
	}
	defer in.Close()
	packets, err := readAll(in, -1)
	text := fmt.Sprintf("format %s %s\n%s", in.Format.Name, describeMetadata(&in.Metadata), Describe(in, packets))
	for _, c := range in.Chapters {
		text += fmt.Sprintf("chapter,%d,%s,%s,%s,%s\n", c.Code, c.TimeBase, number(c.Start), number(c.End), describeMetadata(&c.Metadata))
	}
	if !errors.Is(err, io.EOF) {
		text += fmt.Sprintf("error: %v\n", err)
	}
	if err := in.SeekTo(seekTime); err != nil {
		return text + fmt.Sprintf("seek error: %v\n", err)
	}
	p := &avcodec.Packet{}
	if err := in.ReadPacket(p); err != nil {
		return text + fmt.Sprintf("seek and read error: %v\n", err)
	}
	return text + fmt.Sprintf("seek pts=%s size=%d\n", number(p.PTS), len(p.Data))
}
