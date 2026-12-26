// The filter fsync.
// Copyright (c) 2023 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavfilter/vf_fsync.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fsync", Description: "Synchronize video frames from external source.", Options: []string{"file"}, Aliases: map[string]string{"f": "file"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			text, err := os.ReadFile(o.String("file", ""))
			if err != nil {
				return nil, err
			}
			lines := strings.Split(string(text), "\n")
			return &frameMap{context: c, lines: slices.DeleteFunc(lines, func(line string) bool { return line == "" })}, nil
		},
	})
}

// frameMap repeats and drops frames as a file tells. Each line of the file makes one frame of the output.
type frameMap struct {
	context *avfilter.Context
	lines   []string // The lines without a frame.
	last    *avutil.Frame
}

// parseLine reads a line of the file.
//
// Parameters:
//   - line: the time of a frame of the input, the time of the frame of the output, and the time base of the output.
func parseLine(line string) (in, out int64, timeBase avutil.Rational, err error) {
	if _, err = fmt.Sscanf(line, "%d %d %d/%d", &in, &out, &timeBase.Num, &timeBase.Den); err != nil {
		err = fmt.Errorf("the line %q does not have the format \"time time number/number\": %w", line, err)
	}
	return in, out, timeBase, err
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*frameMap) AcceptsAllSizes() {}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *frameMap) ConfigureOutput(out *avfilter.Link) (err error) {
	line := ""
	if len(f.lines) > 0 {
		line = f.lines[0]
	}
	out.FrameRate = avutil.Rational{Num: 1, Den: 0} // The frame rate can change.
	_, _, out.TimeBase, err = parseLine(line)
	return err
}

// Close implements [avfilter.Closer].
func (f *frameMap) Close() {
	if f.last != nil {
		f.last.Release()
		f.last = nil
	}
}

// Activate implements [avfilter.Activator].
func (f *frameMap) Activate() error {
	if f.context.StopIfClosed() {
		return nil
	}
	if f.last == nil || len(f.lines) == 0 {
		return f.readFrame()
	}
	pts, newPTS, _, err := parseLine(f.lines[0])
	if err != nil {
		return err
	}
	// The filter must continue immediately with the next line or with the next frame.
	f.context.SetReady()
	if f.last.PTS < pts {
		f.Close()
		return nil
	}
	f.lines = f.lines[1:]
	frame := f.last.Share()
	frame.PTS = newPTS
	return f.context.Outputs[0].Push(frame)
}

// readFrame gets the next frame from the input. If there are no more lines, the filter drops all frames.
func (f *frameMap) readFrame() error {
	f.Close()
	in := f.context.Inputs[0]
	f.last = in.Next()
	if status, pts := in.Status(); status != nil {
		f.context.Outputs[0].Finish(status, pts)
		return nil
	}
	return f.context.ForwardRequest()
}
