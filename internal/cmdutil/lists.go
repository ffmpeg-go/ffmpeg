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

package cmdutil

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Lists contains the names of the options that show a list and stop the program.
var Lists = strings.Fields("version formats muxers demuxers encoders decoders protocols filters pix_fmts sample_fmts")

// ShowList writes a list to the output.
//
// Parameters:
//   - w: the output.
//   - program: the name of the program.
//   - name: the name of the list. Refer to [Lists].
func ShowList(w io.Writer, program, name string) {
	switch name {
	case "version":
		fmt.Fprintf(w, "%s version %s-go\nA Go port of FFmpeg. This is not the official FFmpeg program.\n", program, avutil.Version)
	case "formats", "muxers", "demuxers":
		showFormats(w, name != "muxers", name != "demuxers")
	case "encoders":
		for e := range avcodec.Encoders() {
			showCodec(w, &e.Descriptor)
		}
	case "decoders":
		for d := range avcodec.Decoders() {
			showCodec(w, &d.Descriptor)
		}
	case "protocols":
		fmt.Fprintln(w, strings.Join(avformat.Protocols(), "\n"))
	case "filters":
		for d := range avfilter.Filters() {
			fmt.Fprintf(w, "%-20s %s\n", d.Name, d.Description)
		}
	case "sample_fmts":
		for _, f := range avutil.SampleFormats() {
			fmt.Fprintf(w, "%-5s %d bits\n", f, f.Size()*8)
		}
	case "pix_fmts":
		for _, f := range avutil.PixelFormats() {
			d := f.Descriptor()
			fmt.Fprintf(w, "%-20s %d components, %d bits\n", f, d.Components, d.BitsPerPixel())
		}
	}
}

// showCodec writes one row for a decoder or an encoder.
//
// Parameters:
//   - w: the output.
//   - d: the decoder or the encoder.
func showCodec(w io.Writer, d *avcodec.Descriptor) {
	fmt.Fprintf(w, "%-5s %-20s %s\n", d.Type, d.Name, d.LongName)
}

// showFormats writes one row for each file format. "D" shows that it can be read, and "E" that it can be
// written.
//
// Parameters:
//   - w: the output.
//   - input, output: the types of formats to show.
func showFormats(w io.Writer, input, output bool) {
	type row struct{ flags, longName string }
	rows := map[string]row{}
	if input {
		for d := range avformat.Demuxers() {
			rows[d.Name] = row{"D", d.LongName}
		}
	}
	if output {
		for m := range avformat.Muxers() {
			rows[m.Name] = row{rows[m.Name].flags + "E", m.LongName}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		fmt.Fprintf(w, "%-2s %-10s %s\n", rows[name].flags, name, rows[name].longName)
	}
}
