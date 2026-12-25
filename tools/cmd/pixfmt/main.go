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

// Command pixfmt writes the pixel format table of avutil from the FFmpeg source.
//
// Usage, from the repository root:
//
//	pixfmt SOURCE > avutil/pixdesc_table.go
package main

import (
	"errors"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	entryPattern     = regexp.MustCompile(`(?s)\n    \[AV_PIX_FMT_(\w+)\]\s*=\s*\{(.*?)\n {4,5}\},`)
	namePattern      = regexp.MustCompile(`\.name\s*=\s*"(\w+)"`)
	aliasPattern     = regexp.MustCompile(`\.alias\s*=\s*"([\w,]+)"`)
	numberPattern    = regexp.MustCompile(`\.(nb_components|log2_chroma_w|log2_chroma_h)\s*=\s*(\d+)`)
	componentPattern = regexp.MustCompile(`\{\s*(\d+),\s*(\d+),\s*(-?\d+),\s*(\d+),\s*(\d+)\s*\}`)
	macroPattern     = regexp.MustCompile(`(?m)^#define (BAYER\d+_DESC_COMMON) ((?:.*\\\n)*.*)`)
	memberPattern    = regexp.MustCompile(`(?m)^    AV_PIX_FMT_(\w+),`)
	flagPattern      = regexp.MustCompile(`AV_PIX_FMT_FLAG_(\w+)`)
)

// flagNames gives the Go name of each format flag in the C source.
var flagNames = map[string]string{
	"BE": "PixelBigEndian", "PAL": "PixelPalette", "BITSTREAM": "PixelBitstream", "HWACCEL": "PixelHardware",
	"PLANAR": "PixelPlanar", "RGB": "PixelRGB", "ALPHA": "PixelAlpha", "BAYER": "PixelBayer",
	"FLOAT": "PixelFloat", "XYZ": "PixelXYZ",
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "pixfmt:", err)
		os.Exit(1)
	}
}

// run reads the C table and writes the Go table.
//
// Parameters:
//   - args: the command line without the program name.
//   - out: the destination of the Go source.
func run(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: pixfmt SOURCE")
	}
	source, err := os.ReadFile(filepath.Join(args[0], "libavutil", "pixdesc.c"))
	if err != nil {
		return err
	}
	header, err := os.ReadFile(filepath.Join(args[0], "libavutil", "pixfmt.h"))
	if err != nil {
		return err
	}
	table, err := generate(string(source), string(header))
	if err != nil {
		return err
	}
	_, err = out.Write(table)
	return err
}

// generate converts the text of pixdesc.c to a Go source file.
//
// Parameters:
//   - source: the text of pixdesc.c.
//   - header: the text of pixfmt.h. It gives the order of the formats, which has an effect on the selection of a
//     format.
func generate(source, header string) ([]byte, error) {
	_, table, found := strings.Cut(source, "av_pix_fmt_descriptors[AV_PIX_FMT_NB] = {")
	if !found {
		return nil, errors.New("the table is not in pixdesc.c")
	}
	table, _, _ = strings.Cut(table, "\n};")
	for _, macro := range macroPattern.FindAllStringSubmatch(source, -1) {
		table = regexp.MustCompile(`(?m)^ +`+macro[1]+`$`).ReplaceAllLiteralString(table, macro[2])
	}

	names := map[string]string{}
	var constants, rows strings.Builder
	for _, entry := range entryPattern.FindAllStringSubmatch(table, -1) {
		id, body := "PixelFormat"+strings.ReplaceAll(entry[1], "_", ""), entry[2]
		name := namePattern.FindStringSubmatch(body)
		if name == nil {
			return nil, fmt.Errorf("%s has no name", entry[1])
		}
		numbers := map[string]string{"nb_components": "0", "log2_chroma_w": "0", "log2_chroma_h": "0"}
		for _, n := range numberPattern.FindAllStringSubmatch(body, -1) {
			numbers[n[1]] = n[2]
		}
		var components, flags []string
		for _, c := range componentPattern.FindAllStringSubmatch(body, -1) {
			components = append(components, "{"+strings.Join(c[1:], ", ")+"}")
		}
		for _, f := range flagPattern.FindAllStringSubmatch(body, -1) {
			if flagNames[f[1]] == "" {
				return nil, fmt.Errorf("%s has the unknown flag %s", entry[1], f[1])
			}
			flags = append(flags, flagNames[f[1]])
		}
		if flags == nil {
			flags = []string{"0"}
		}
		if fmt.Sprint(len(components)) < numbers["nb_components"] {
			return nil, fmt.Errorf("%s has %d components, want %s", entry[1], len(components), numbers["nb_components"])
		}
		alias := []string{""}
		if a := aliasPattern.FindStringSubmatch(body); a != nil {
			alias = a
		}
		names[entry[1]] = fmt.Sprintf("%s // %s\n", id, name[1])
		fmt.Fprintf(&rows, "%s: {%q, %q, %s, %s, %s, %s, [4]PixelComponent{%s}},\n", id, name[1], alias[len(alias)-1], numbers["nb_components"],
			numbers["log2_chroma_w"], numbers["log2_chroma_h"], strings.Join(flags, "|"), strings.Join(components, ", "))
	}
	if n := strings.Count(table, "\n    [AV_PIX_FMT_"); n != strings.Count(rows.String(), "\n") {
		return nil, fmt.Errorf("the C table has %d formats, but only %d agree with the pattern", n, strings.Count(rows.String(), "\n"))
	}

	for _, member := range memberPattern.FindAllStringSubmatch(header, -1) {
		constants.WriteString(names[member[1]])
		delete(names, member[1])
	}
	if len(names) > 0 {
		return nil, fmt.Errorf("pixfmt.h does not have these formats: %v", names)
	}

	text := notice + "// The pixel formats of FFmpeg.\nconst (\n_ PixelFormat = iota // The value of PixelNone.\n" + constants.String() + ")\n\n" +
		"// pixelDescriptors describes each pixel format.\nvar pixelDescriptors = [...]PixelDescriptor{\n" + rows.String() + "}\n"
	return format.Source([]byte(text))
}

// notice is the start of the generated file.
const notice = `// pixel format descriptor
// Copyright (c) 2009 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/pixdesc.c in FFmpeg 9.1.
// Code generated by tools/cmd/pixfmt. DO NOT EDIT.

package avutil

`
