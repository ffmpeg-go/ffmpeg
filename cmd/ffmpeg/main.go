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

// Command ffmpeg converts media files. It has the same options as the ffmpeg command of FFmpeg.
//
// This version has one input file, one output file and the options that the first formats need.
package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// These are the exit codes of the command. They are the same as in FFmpeg.
const (
	exitOK          = 0
	exitError       = 1
	exitTooManyBad  = 69 // The input is damaged so much that the output is not useful.
	exitInterrupted = 255
)

// run is the command without its effects on the process.
//
// Parameters:
//   - arguments: the arguments without the name of the program.
//   - stdout: the output for lists.
//   - stderr: the output for messages.
//
// The result is the exit code.
func run(arguments []string, stdout, stderr io.Writer) int {
	log := &logger{logInfo, stderr}
	c, err := parseArguments(arguments)
	if err != nil {
		log.print(logError, "Error: %v", err)
		return exitError
	}
	if c.show != "" {
		showList(stdout, c.show)
		return exitOK
	}
	log.level = c.level

	// The first interrupt completes the output file. The second interrupt stops the program immediately.
	var stop atomic.Bool
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	go func() {
		<-interrupts
		stop.Store(true)
		signal.Stop(interrupts)
	}()

	conversion := &conversion{command: c, log: log, stop: &stop}
	if err := conversion.run(); err != nil {
		log.print(logError, "Error: %v", err)
		return exitError
	}
	switch {
	case stop.Load():
		log.print(logInfo, "Exiting normally, received signal")
		return exitInterrupted
	case conversion.tooManyErrors():
		log.print(logError, "Error: too many packets are damaged")
		return exitTooManyBad
	}
	return exitOK
}

const helpText = `Usage: ffmpeg [input options] -i INPUT [output options] OUTPUT

The name "-" is the standard input or output. The options of a file are before its name.

Options for the format of a file:
  -f FORMAT           the file format
  -c CODEC            the codec, or "copy" to keep the stream; -c:a and -c:v select one type of stream
  -an, -vn            no audio, no video
  -ss, -t, -to TIME   the start, the duration and the end, in seconds or as hours:minutes:seconds
  -frames:a, -frames:v COUNT   the number of frames to write
  -metadata KEY=VALUE          a metadata tag of the output
  -map_metadata -1    do not copy the metadata of the input
  -keep_metadata KEY  keep a tag that describes the original encoder
  -bitexact           do not write the name of the program or the date

Options for an input file that has no header:
  -ar RATE, -ac CHANNELS, -ch_layout LAYOUT   the format of the audio
  -s WIDTHxHEIGHT, -r RATE, -pix_fmt FORMAT   the format of the video

General options:
  -y                  replace an existing output file
  -v LEVEL            the messages to show: quiet, error, warning or info
  -version, -formats, -encoders, -decoders, -protocols, -pix_fmts   show a list

Private options of the file formats:
`

// showList writes a list to the output.
//
// Parameters:
//   - w: the output.
//   - name: the name of the option, without "-".
func showList(w io.Writer, name string) {
	switch name {
	case "help":
		fmt.Fprint(w, helpText)
		private := map[string]bool{}
		for d := range avformat.Demuxers() {
			if len(d.Options) > 0 && !private[strings.Join(d.Options, " ")] {
				private[strings.Join(d.Options, " ")] = true
				fmt.Fprintf(w, "  input %s: -%s\n", d.Name, strings.Join(d.Options, ", -"))
			}
		}
		for m := range avformat.Muxers() {
			if len(m.Options) > 0 {
				fmt.Fprintf(w, "  output %s: -%s\n", m.Name, strings.Join(m.Options, ", -"))
			}
		}
	case "version":
		fmt.Fprintf(w, "ffmpeg version %s-go\nA Go port of FFmpeg. This is not the official FFmpeg program.\n", avutil.Version)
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
