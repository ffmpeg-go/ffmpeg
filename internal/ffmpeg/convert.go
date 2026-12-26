// multimedia converter based on the FFmpeg libraries
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg.c and fftools/ffmpeg_sched.c in FFmpeg 9.1.

package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	"io"
	"slices"
	"time"
)

// conversion reads the input files and writes the output files.
//
// FFmpeg uses one thread for each component. This program uses one goroutine for the full conversion: it finds the
// output stream that is the most behind, and then reads the input file that this stream needs. Thus the order of the
// operations is always the same, and the queues stay short.
type conversion struct {
	command *commandLine
	log     *cmdutil.Logger
	stdout  io.Writer
	context context.Context // Another goroutine cancels it to stop the inputs and complete the output early.

	devices deviceSet
	inputs  []*inputFile
	graphs  []*filterGraph
	outputs []*outputFile

	syncSettings syncSettings
}

// warner returns a function that shows a warning about a file.
//
// Parameters:
//   - o: the options of the file.
func (c *conversion) warner(o *fileOptions) func(string) {
	return func(message string) { c.log.Print(cmdutil.LogWarning, "%s: %s", o.path, message) }
}

// newFilter makes the bitstream filters from the option -bsf.
//
// Parameters:
//   - description: the filters.
//   - stream, base: the format of the packets at the input.
//
// The second result is the format of the packets at the output.
func (c *conversion) newFilter(description string, stream avcodec.Parameters, base avutil.Rational) (
	avcodec.BitstreamFilter, avcodec.BitstreamFormat, error) {
	format := avcodec.BitstreamFormat{
		Parameters: stream, TimeBase: base,
		Info: func(text string) { c.log.Print(cmdutil.LogInfo, "%s", text) },
		Warn: func(text string) { c.log.Print(cmdutil.LogWarning, "%s", text) },
	}
	filter, err := avcodec.ParseBitstreamFilters(description, &format)
	return filter, format, err
}

// errorThreshold returns the largest correct change of the times between two packets, in seconds.
func (c *conversion) errorThreshold() float64 {
	return c.command.number("dts_error_threshold", 30*3600)
}

// run does the conversion.
func (c *conversion) run() error {
	start := time.Now()
	c.syncSettings = syncSettings{
		dropThreshold: c.command.number("frame_drop_threshold", 0),
		mostRepeats:   c.errorThreshold() * 30,
		warn:          func(message string) { c.log.Print(cmdutil.LogWarning, "%s", message) },
	}
	c.devices.log = c.log
	err := c.open()
	if err == nil {
		err = c.process()
	}
	failed := err != nil
	for _, f := range c.outputs {
		if closeErr := f.close(failed); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("output file %s: %w", f.options.path, closeErr))
		}
	}
	for _, g := range c.graphs {
		g.close()
	}
	for _, f := range c.inputs {
		for _, s := range f.streams {
			if s.decoder != nil {
				s.decoder.close()
			}
		}
		f.in.Close()
	}
	c.devices.close()
	if err == nil {
		for _, f := range c.outputs {
			c.log.Print(cmdutil.LogInfo, "Output #%d: wrote %d bytes in %.2f seconds", f.index, f.out.Writer.Tell(), time.Since(start).Seconds())
		}
	}
	return err
}

// open opens all files and connects them to the filter graphs.
func (c *conversion) open() error {
	if err := c.devices.open(c.command.optionSet); err != nil {
		return err
	}
	for _, given := range c.command.optionSet["filter_complex"] {
		if _, err := c.newFilterGraph(given.text, false); err != nil {
			return err
		}
	}
	for _, o := range c.command.inputs {
		if err := c.openInput(o); err != nil {
			return fmt.Errorf("opening input file %s: %w", o.path, err)
		}
		f := c.inputs[len(c.inputs)-1]
		c.log.Print(cmdutil.LogInfo, "Input #%d: %s, %s", f.index, f.in.Format.Name, o.path)
		for _, s := range f.streams {
			c.log.Print(cmdutil.LogInfo, "  Stream #%d:%d: %s", f.index, s.index, cmdutil.Describe(&s.Parameters))
		}
	}
	for _, o := range c.command.outputs {
		if err := c.openOutput(o); err != nil {
			return fmt.Errorf("opening output file %s: %w", o.path, err)
		}
	}
	if err := c.bindGraphs(); err != nil {
		return err
	}
	for _, f := range c.inputs {
		f.joinLayers()
		f.discardUnused()
		f.findBegin()
	}
	if err := c.synchronize(); err != nil {
		return err
	}
	for _, f := range c.outputs {
		if err := f.startIfReady(); err != nil {
			return fmt.Errorf("output file %s: %w", f.options.path, err)
		}
	}
	return nil
}

// process converts all data.
func (c *conversion) process() error {
	for c.context.Err() == nil {
		s := c.nextStream()
		if s == nil {
			return nil
		}
		if err := s.advance(); err != nil && err != errFinished {
			return err
		}
	}
	return nil
}

// nextStream returns the output stream that is the most behind, or nil if all streams are complete.
func (c *conversion) nextStream() outputStream {
	var next outputStream
	for _, f := range c.outputs {
		for _, stream := range f.streams {
			s := stream.common()
			if !s.live() {
				continue
			}
			if !s.progress.known() {
				return stream
			}
			if next == nil || s.progress.before(next.common().progress) {
				next = stream
			}
		}
	}
	return next
}

// advance does one step to get more frames from the graph.
func (g *filterGraph) advance() error {
	if g.done {
		return nil
	}
	if g.next >= len(g.inputs) {
		return g.read()
	}
	usable := func(in *graphInput) bool {
		return in.live() && (in.from != nil && !in.from.graph.done || in.stream != nil && !in.stream.file.finished)
	}
	in := g.inputs[g.next]
	if !usable(in) {
		i := slices.IndexFunc(g.inputs, usable)
		if i < 0 {
			// No input has more frames. Get the frames that the filters still have, and stop.
			if err := g.read(); err != nil || g.done || g.next >= len(g.inputs) {
				return err
			}
			return g.complete()
		}
		in = g.inputs[i]
	}
	if in.from != nil {
		return in.from.graph.advance()
	}
	return in.stream.file.step()
}

// tooManyErrors tells if a decoder rejected too many packets.
func (c *conversion) tooManyErrors() bool {
	limit := c.command.number("max_error_rate", 2.0/3)
	for _, f := range c.inputs {
		for _, s := range f.streams {
			if s.decoder != nil && s.decoder.errorRate() > limit {
				return true
			}
		}
	}
	return false
}
