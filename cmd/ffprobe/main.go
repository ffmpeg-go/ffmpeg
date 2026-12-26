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

// Command ffprobe shows information about a media file. It has the same options and output as the ffprobe command of
// FFmpeg.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const helpText = `Usage: ffprobe [options] INPUT_FILE

The name "-" is the standard input or output.

The information to show:
  -show_format        the file and its format
  -show_streams       the streams
  -show_packets, -show_frames       each packet or each decoded frame
  -show_entries LIST  only some fields, for example "stream=codec_name,width:format=duration"
  -show_error         the error if the program cannot read the file
  -show_programs, -show_stream_groups, -show_chapters
  -show_pixel_formats, -show_program_version, -show_library_versions, -show_versions
  -show_data          the contents of the packets, as text
  -show_data_hash ALGORITHM    a hash value of the contents, for example MD5
  -count_frames, -count_packets     the numbers of frames or packets in each stream

The form of the output:
  -of FORMAT          default, compact, csv, flat, ini, json or xml, with options such as csv=print_section=0
  -o FILE             the output file
  -pretty             units, prefixes, and times as hours:minutes:seconds
  -unit, -prefix, -byte_binary_prefix, -sexagesimal    a part of -pretty
  -data_dump_format FORMAT    xxd or base64
  -show_optional_fields WHEN  fields without a value: always, never or auto
  -print_filename NAME        a different name for the input
  -bitexact           no information that depends on the version of the program

The input:
  -f FORMAT           the file format
  -i FILE             the input file
  -c:a DECODER, -c:v DECODER  the decoder
  -select_streams STREAMS     only some streams, for example a:0
  -read_intervals LIST        only parts of the file, for example "10%+5,60%+#20"
  -v LEVEL            the messages to show: quiet, error, warning or info

Lists:
  -sections           the sections and their names
  -version, -formats, -encoders, -decoders, -filters, -protocols, -pix_fmts, -sample_fmts

The private options of the input formats are the same as for the command ffmpeg.
`

// run is the command without its effects on the process.
//
// Parameters:
//   - arguments: the arguments without the name of the program.
//   - stdout: the output.
//   - stderr: the output for messages.
//
// The result is the exit code.
func run(arguments []string, stdout, stderr io.Writer) int {
	log := &cmdutil.Logger{Level: cmdutil.LogInfo, Out: stderr}
	c, err := parseArguments(arguments)
	if err == nil {
		switch c.list {
		case "":
			log.Level = c.level
			err = c.run(stdout, log)
		case "h":
			fmt.Fprint(stdout, helpText)
		case "sections":
			showSections(stdout)
		default:
			cmdutil.ShowList(stdout, "ffprobe", c.list)
		}
	}
	if err != nil {
		log.Print(cmdutil.LogError, "%v", err)
		return 1
	}
	return 0
}

// run writes the information that the user selected.
//
// Parameters:
//   - stdout: the output if the user did not give a file.
//   - log: the receiver of messages.
func (c *commandLine) run(stdout io.Writer, log *cmdutil.Logger) (err error) {
	version, libraries := c.selection.section("program_version"), c.selection.section("library_versions")
	if c.bitExact && (version || libraries) {
		return errors.New("-bitexact and -show_program_version or -show_library_versions options are incompatible")
	}
	if c.output != "" {
		file, err := avformat.OpenResource(c.output, true)
		if err != nil {
			return fmt.Errorf("opening output file %s: %w", c.output, err)
		}
		defer func() { err = errors.Join(err, file.Close()) }()
		stdout = file
	}
	buffer := bufio.NewWriter(stdout)
	w, err := textformat.New(buffer, c.format, sections, c.text)
	if err != nil {
		return err
	}
	w.Begin("root")
	if version {
		showProgramVersion(w)
	}
	if libraries {
		showLibraryVersions(w)
	}
	pixelFormats := c.selection.section("pixel_formats")
	if pixelFormats {
		c.showPixelFormats(w)
	}
	switch {
	case c.input != "":
		err = c.probe(w, log)
		if err != nil && c.selection.section("error") {
			showError(w, err)
		}
	case !version && !libraries && !pixelFormats || c.needsInput():
		err = errors.New("You have to specify one input file.\nUse -h to get full help")
	}
	w.End()
	return errors.Join(err, w.Err(), buffer.Flush())
}

// needsInput tells if the user selected information about a file.
func (c *commandLine) needsInput() bool {
	for _, name := range []string{"format", "programs", "stream_groups", "streams", "chapters", "packets", "error"} {
		if c.selection.section(name) {
			return true
		}
	}
	return false
}

// showProgramVersion writes the version of the program.
//
// Parameters:
//   - w: the output.
func showProgramVersion(w *textformat.Writer) {
	w.Begin("program_version")
	w.String("version", avutil.Version+"-go")
	w.String("copyright", "Copyright (c) 2007-2026 the FFmpeg developers")
	w.String("compiler_ident", runtime.Version())
	w.String("configuration", "")
	w.End()
}

// libraryVersion is the version of a library of FFmpeg that the port follows.
type libraryVersion struct {
	name, prefix        string
	major, minor, micro int64
}

// libraryVersions contains the versions of the libraries in FFmpeg 9.1.
var libraryVersions = []libraryVersion{
	{"libavutil", "Lavu", 61, 19, 100}, {"libavcodec", "Lavc", 63, 24, 100}, {"libavformat", "Lavf", 63, 16, 100},
	{"libavdevice", "Lavd", 63, 5, 100}, {"libavfilter", "Lavfi", 12, 8, 100}, {"libswscale", "SwS", 10, 5, 100},
	{"libswresample", "SwR", 7, 6, 100},
}

// showLibraryVersions writes the versions of the libraries.
//
// Parameters:
//   - w: the output.
func showLibraryVersions(w *textformat.Writer) {
	w.Begin("library_versions")
	for _, v := range libraryVersions {
		w.Begin("library_version")
		w.String("name", v.name)
		w.Integer("major", v.major)
		w.Integer("minor", v.minor)
		w.Integer("micro", v.micro)
		w.Integer("version", v.major<<16|v.minor<<8|v.micro)
		w.String("ident", fmt.Sprintf("%s%d.%d.%d", v.prefix, v.major, v.minor, v.micro))
		w.End()
	}
	w.End()
}

// showPixelFormats writes the properties of all pixel formats.
//
// Parameters:
//   - w: the output.
func (c *commandLine) showPixelFormats(w *textformat.Writer) {
	flags := []struct {
		name string
		flag avutil.PixelFlags
	}{
		{"big_endian", avutil.PixelBigEndian}, {"palette", avutil.PixelPalette}, {"bitstream", avutil.PixelBitstream},
		{"hwaccel", avutil.PixelHardware}, {"planar", avutil.PixelPlanar}, {"rgb", avutil.PixelRGB}, {"alpha", avutil.PixelAlpha},
	}
	showFlags := c.selection.section("pixel_format_flags")
	showComponents := c.selection.section("pixel_format_components")
	w.Begin("pixel_formats")
	for _, format := range avutil.PixelFormats() {
		d := format.Descriptor()
		w.Begin("pixel_format")
		w.String("name", d.Name)
		w.Integer("nb_components", int64(d.Components))
		if d.Components >= 3 && d.Flags&avutil.PixelRGB == 0 {
			w.Integer("log2_chroma_w", int64(d.ChromaShiftX))
			w.Integer("log2_chroma_h", int64(d.ChromaShiftY))
		} else {
			w.Missing("log2_chroma_w", "N/A")
			w.Missing("log2_chroma_h", "N/A")
		}
		if bits := d.BitsPerPixel(); bits > 0 {
			w.Integer("bits_per_pixel", int64(bits))
		} else {
			w.Missing("bits_per_pixel", "N/A")
		}
		if showFlags {
			w.Begin("pixel_format_flags")
			for _, f := range flags {
				w.Bool(f.name, d.Flags&f.flag != 0)
			}
			w.End()
		}
		if showComponents && d.Components > 0 {
			w.Begin("pixel_format_components")
			for i, component := range d.Component[:d.Components] {
				w.Begin("component")
				w.Integer("index", int64(i+1))
				w.Integer("bit_depth", int64(component.Depth))
				w.End()
			}
			w.End()
		}
		w.End()
	}
	w.End()
}
