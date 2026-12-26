// filters that show, change and examine the metadata of frames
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

// Ported to Go from libavfilter/f_metadata.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"io"

	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

// metadataMode tells what the filter does with the metadata.
type metadataMode int

const (
	metadataSelect metadataMode = iota // Send only the frames that have the key.
	metadataAdd                        // Add the key if the frame does not have it.
	metadataModify                     // Change the value of the key if the frame has it.
	metadataDelete
	metadataPrint
)

func init() {
	for _, v := range []variant{
		{"metadata", "Manipulate video frame metadata.", avfilter.VideoPads},
		{"ametadata", "Manipulate audio frame metadata.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Timeline: avfilter.GenericTimeline, KeepsSamples: true,
			Options: []string{"mode", "key", "value", "function", "expr", "file", "direct"}, Inputs: v.pads, Outputs: v.pads, New: newMetadata,
		})
	}
}

// metadata shows, changes or examines the metadata of frames.
type metadata struct {
	context    *avfilter.Context
	mode       metadataMode
	key, value string                        // An empty text shows that the user did not set the option.
	matches    func(value, user string) bool // Compares the value in a frame with the option value.
	file       io.WriteCloser                // Receives the text, or nil.
}

// newMetadata reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newMetadata(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	m := &metadata{
		context: c, key: o.String("key", ""), value: o.String("value", ""),
		mode: avutil.Choice(o, "mode", metadataSelect, map[string]metadataMode{
			"select": metadataSelect, "add": metadataAdd, "modify": metadataModify, "delete": metadataDelete, "print": metadataPrint,
		}),
	}
	o.Bool("direct", false) // The file has no buffer, thus this option has no effect.
	if m.key == "" && m.mode != metadataPrint && m.mode != metadataDelete {
		return nil, errors.New("the option key is necessary for this mode")
	}
	if m.value == "" && (m.mode == metadataModify || m.mode == metadataAdd) {
		return nil, errors.New("the option value is necessary for this mode")
	}
	name, expression := o.String("function", "same_str"), o.String("expr", "")
	switch name {
	case "same_str":
		m.matches = func(value, user string) bool { return value == user }
	case "starts_with":
		m.matches = strings.HasPrefix
	case "ends_with":
		m.matches = strings.HasSuffix
	case "less":
		m.matches = compareNumbers(func(a, b float32) bool { return a-b < smallDifference })
	case "equal":
		m.matches = compareNumbers(func(a, b float32) bool { return a-b < smallDifference && b-a < smallDifference })
	case "greater":
		m.matches = compareNumbers(func(a, b float32) bool { return b-a < smallDifference })
	case "expr":
		if expression == "" {
			return nil, errors.New("the option expr is necessary for this function")
		}
		e, err := eval.Parse(expression, []string{"VALUE1", "VALUE2", "FRAMEVAL", "USERVAL"})
		if err != nil {
			return nil, err
		}
		m.matches = func(value, user string) bool {
			a, b, ok := readNumbers(value, user)
			return ok && int64(e.Eval([]float64{a, b, a, b})) != 0
		}
	default:
		return nil, fmt.Errorf("the function %q is not known", name)
	}
	var err error
	m.file, err = avfilter.OpenReport(o.String("file", ""))
	return m, err
}

// smallDifference is the largest difference between two numbers that are equal.
const smallDifference = 0x1p-23

// readNumbers reads the number at the start of two texts. The last result is false if one of them has no number.
//
// Parameters:
//   - value, user: the texts.
func readNumbers(value, user string) (a, b float64, ok bool) {
	a, restA := eval.ScanFloat(strings.TrimSpace(value))
	b, restB := eval.ScanFloat(strings.TrimSpace(user))
	return a, b, restA != strings.TrimSpace(value) && restB != strings.TrimSpace(user)
}

// compareNumbers makes a function for texts from a function for numbers.
//
// Parameters:
//   - f: compares two numbers.
func compareNumbers(f func(a, b float32) bool) func(value, user string) bool {
	return func(value, user string) bool {
		a, b, ok := readNumbers(value, user)
		return ok && f(float32(a), float32(b))
	}
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (m *metadata) AcceptsAllSizes() {}

// Close implements [avfilter.Closer].
func (m *metadata) Close() {
	if m.file != nil {
		if err := m.file.Close(); err != nil {
			m.context.Log("the file is not complete: %v", err)
		}
		m.file = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *metadata) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	value, found := frame.Metadata.Get(m.key)
	matches := found && (m.value == "" || m.matches(value, m.value))
	var err error
	switch m.mode {
	case metadataSelect:
		if !matches {
			frame.Release()
			return nil
		}
	case metadataAdd:
		if !found {
			frame.Metadata.Set(m.key, m.value)
		}
	case metadataModify:
		if found {
			frame.Metadata.Set(m.key, m.value)
		}
	case metadataDelete:
		if m.key == "" {
			frame.Metadata = avutil.Dict{}
		} else if matches {
			frame.Metadata.Delete(m.key)
		}
	case metadataPrint:
		if m.key == "" && frame.Metadata.Len() > 0 {
			lines := []string{describeTime(in, frame)}
			for key, value := range frame.Metadata.All() {
				lines = append(lines, key+"="+value)
			}
			err = m.print(lines)
		} else if matches {
			err = m.print([]string{describeTime(in, frame), m.key + "=" + value})
		}
	}
	if err != nil {
		frame.Release()
		return err
	}
	return m.context.Outputs[0].Push(frame)
}

// describeTime returns the number and the time of a frame as text.
//
// Parameters:
//   - in: the input.
//   - frame: the frame.
func describeTime(in *avfilter.Link, frame *avutil.Frame) string {
	pts := "NOPTS"
	if frame.PTS != avutil.NoTimestamp {
		pts = strconv.FormatInt(frame.PTS, 10)
	}
	return fmt.Sprintf("frame:%-4d pts:%-7s pts_time:%s", in.FramesOut, pts, avfilter.TimeText(frame.PTS, in.TimeBase))
}

// print writes lines to the file or sends them to the program.
//
// Parameters:
//   - lines: the lines.
func (m *metadata) print(lines []string) error {
	if m.file != nil {
		_, err := io.WriteString(m.file, strings.Join(lines, "\n")+"\n")
		return err
	}
	for _, line := range lines {
		m.context.Log("%s", line)
	}
	return nil
}
