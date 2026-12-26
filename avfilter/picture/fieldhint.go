// selection of fields with a list
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vf_fieldhint.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// hintSyntax is the syntax of a line: the frames of the top field and the bottom field, and two optional characters.
var hintSyntax = regexp.MustCompile(`^\s*([+-]?\d+),\s*([+-]?\d+)\s*(\S)?\s*(\S)?`)

// fieldSource selects a field of a frame.
type fieldSource struct {
	frame  int // The index of the frame, relative to the current frame.
	bottom bool
}

// hint is one line of the list.
type hint struct {
	top, bottom fieldSource
	interlaced  byte // The character "+" or "-" changes the property of the frame.
}

// fieldHint makes each frame from the fields that a list specifies. It can use the current frame, the frame before it, and the
// frame after it.
type fieldHint struct {
	pixels.AnyFormat
	hints    []hint
	absolute bool // The list has the numbers of the frames. If false, the numbers are relative to the current frame.
	repeat   bool // The list starts again after its end.
	frames   [3]*avutil.Frame
	ended    bool
}

// newFieldHint makes the filter fieldhint.
func newFieldHint(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	mode := o.NamedInt("mode", 0, 0, 2, map[string]int{"absolute": 0, "relative": 1, "pattern": 2})
	f := &fieldHint{AnyFormat: pixels.NewAnyFormat(c, avutil.PixelBitstream|avutil.PixelHardware|avutil.PixelPalette)}
	f.absolute, f.repeat = mode == 0, mode == 2
	name := o.String("hint", "")
	if name == "" {
		return nil, errors.New("the option hint is necessary")
	}
	text, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	number := 0
	for line := range strings.Lines(string(text)) {
		number++
		if line[0] == '#' || line[0] == ';' {
			continue
		}
		h, err := parseHint(line)
		if err != nil {
			return nil, fmt.Errorf("line %d of the list: %w", number, err)
		}
		f.hints = append(f.hints, h)
	}
	return f, nil
}

// parseHint reads one line.
//
// Parameters:
//   - line: the line.
func parseHint(line string) (h hint, err error) {
	parts := hintSyntax.FindStringSubmatch(line)
	if parts == nil {
		return h, errors.New("the syntax is not correct")
	}
	top, topErr := strconv.Atoi(parts[1])
	bottom, bottomErr := strconv.Atoi(parts[2])
	h.top, h.bottom = fieldSource{top, false}, fieldSource{bottom, true}
	// The second character has its effect first.
	for i, character := range []string{parts[4], parts[3]} {
		switch character {
		case "b":
			h.top = h.bottom
		case "t":
			h.bottom = h.top
		case "+", "-":
			if i == 0 {
				return h, fmt.Errorf("the field %q is not known", character)
			}
			h.interlaced = character[0]
		case "", "=":
		default:
			return h, fmt.Errorf("the hint %q is not known", character)
		}
	}
	return h, errors.Join(topErr, bottomErr)
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fieldHint) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if f.frames[0] != nil {
		f.frames[0].Release()
	}
	f.frames = [3]*avutil.Frame{f.frames[1], f.frames[2], frame}
	if f.frames[1] == nil {
		return nil
	}
	if f.frames[0] == nil {
		f.frames[0] = f.frames[1].Share()
	}
	out := f.Context.Outputs[0]
	index := int(out.FramesIn)
	if f.repeat && len(f.hints) > 0 {
		index %= len(f.hints)
	}
	if index >= len(f.hints) {
		return fmt.Errorf("the list has no line for frame %d", out.FramesIn)
	}
	h := f.hints[index]
	if f.absolute {
		h.top.frame -= int(out.FramesIn)
		h.bottom.frame -= int(out.FramesIn)
	}
	for _, source := range []fieldSource{h.top, h.bottom} {
		if source.frame < -1 || source.frame > 1 || f.absolute && int(out.FramesIn)+source.frame < 0 {
			return fmt.Errorf("the list has a frame for frame %d that is not next to it", out.FramesIn)
		}
	}
	return f.send(h)
}

// send makes a frame from two fields and sends it.
//
// Parameters:
//   - h: the fields. The indexes of the frames are relative.
func (f *fieldHint) send(h hint) error {
	return pixels.Draw(f.Context, f.frames[1].Share(), func(out *avutil.Frame) {
		if h.interlaced != 0 {
			out.Interlaced = h.interlaced == '+'
		}
		planes := pixels.PlaneRows(out)
		for i, source := range []fieldSource{h.top, h.bottom} {
			for plane, rows := range pixels.PlaneRows(f.frames[1+source.frame]) {
				dst, src := planes[plane].Field(i == 1), rows.Field(source.bottom)
				dst.CopyFrom(src)
				if dst.Height > src.Height && src.Height > 0 { // The bottom field can have one row less.
					copy(dst.Row(src.Height), src.Row(src.Height-1))
				}
			}
		}
	})
}

// RequestFrame implements [avfilter.Requester]. After the last frame, the last frame replaces the next one.
func (f *fieldHint) RequestFrame(*avfilter.Link) error {
	err := f.Context.Inputs[0].RequestFrame()
	if err != io.EOF || f.ended || f.frames[2] == nil {
		return err
	}
	f.ended = true
	return f.FilterFrame(f.Context.Inputs[0], f.frames[2].Share())
}

// Close implements [avfilter.Closer].
func (f *fieldHint) Close() {
	for _, frame := range f.frames {
		if frame != nil {
			frame.Release()
		}
	}
	f.frames = [3]*avutil.Frame{}
}
