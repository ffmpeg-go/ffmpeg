// The filters sendcmd and asendcmd, which send commands to other filters
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/f_sendcmd.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	for name, pads := range map[string][]avfilter.Pad{"sendcmd": avfilter.VideoPads, "asendcmd": avfilter.AudioPads} {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: "Send commands to filters.", Options: []string{"commands", "filename"},
			Aliases: map[string]string{"c": "commands", "f": "filename"}, Inputs: pads, Outputs: pads, KeepsSamples: true, New: newCommandSender,
		})
	}
}

// commandTime is a set of flags that tell when to send a command.
type commandTime int

// These are the flags.
const (
	commandEnter      commandTime = 1 << iota // At the first frame in the interval.
	commandLeave                              // At the first frame after the interval.
	commandExpression                         // At each frame in the interval. The value is an expression.
)

// commandTimes has the names of the flags.
var commandTimes = []struct {
	name string
	time commandTime
}{{"enter", commandEnter}, {"leave", commandLeave}, {"expr", commandExpression}}

// command is a command for a filter.
type command struct {
	time                commandTime
	target, name, value string
}

// commandInterval has the commands for a part of the time.
type commandInterval struct {
	start, end int64 // In microseconds.
	commands   []command
	active     bool // The last frame was in the interval.
}

// commandSender is the filter sendcmd. It sends commands to other filters at the times in a list.
type commandSender struct {
	context   *avfilter.Context
	intervals []*commandInterval
}

// newCommandSender makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newCommandSender(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	text, name := o.String("commands", ""), o.String("filename", "")
	if (text == "") == (name == "") {
		return nil, errors.New("one of the options commands and filename is necessary")
	}
	if name != "" {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		text = string(data)
	}
	s := &commandSender{context: c}
	for text = skipComments(text); text != ""; text = skipComments(text) {
		interval, rest, err := parseCommandInterval(text)
		if err != nil {
			return nil, fmt.Errorf("interval %d: %w", len(s.intervals), err)
		}
		s.intervals, text = append(s.intervals, interval), rest
	}
	if len(s.intervals) == 0 {
		return nil, errors.New("there are no commands")
	}
	slices.SortStableFunc(s.intervals, func(a, b *commandInterval) int { return int(min(max(a.start-b.start, -1), 1)) })
	return s, nil
}

// commandSpaces has the characters that have no effect between the parts of a list of commands.
const commandSpaces = " \f\t\n\r"

// skipComments removes the spaces and the lines that start with "#" before the next interval.
//
// Parameters:
//   - text: the remaining text.
func skipComments(text string) string {
	for text = strings.TrimLeft(text, commandSpaces); strings.HasPrefix(text, "#"); text = strings.TrimLeft(text, commandSpaces) {
		_, text, _ = strings.Cut(text, "\n")
	}
	return text
}

// parseCommandInterval reads an interval such as "1.5-3 [enter] volume volume 2, volume volume 1;".
//
// Parameters:
//   - text: the remaining text.
func parseCommandInterval(text string) (interval *commandInterval, rest string, err error) {
	times, text := avutil.NextToken(text, commandSpaces+",;")
	start, end, limited := strings.Cut(strings.TrimLeft(times, "-"), "-")
	interval = &commandInterval{end: math.MaxInt64}
	if interval.start, err = avutil.ParseDuration(start); err != nil {
		return nil, "", err
	}
	if limited {
		if interval.end, err = avutil.ParseDuration(end); err != nil {
			return nil, "", err
		}
	}
	if interval.end < interval.start {
		return nil, "", errors.New("the end is before the start")
	}
	for text != "" {
		c, rest, err := parseCommand(text)
		if err != nil {
			return nil, "", fmt.Errorf("command %d: %w", len(interval.commands), err)
		}
		interval.commands = append(interval.commands, c)
		text = strings.TrimLeft(rest, commandSpaces)
		if after, last := strings.CutPrefix(text, ";"); last {
			return interval, after, nil
		}
		after, more := strings.CutPrefix(text, ",")
		if !more && text != "" {
			return nil, "", fmt.Errorf("there is no separator before %q", text)
		}
		text = after
	}
	return interval, "", nil
}

// parseCommand reads a command such as "[enter+leave] volume volume 2".
//
// Parameters:
//   - text: the remaining text.
func parseCommand(text string) (c command, rest string, err error) {
	text = strings.TrimLeft(text, commandSpaces)
	if flags, found := strings.CutPrefix(text, "["); found {
		list, after, closed := strings.Cut(flags, "]")
		if !closed {
			return c, "", errors.New("there is no \"]\" after the flags")
		}
		for name := range strings.FieldsFuncSeq(list, func(r rune) bool { return r == '+' || r == '|' }) {
			i := slices.IndexFunc(commandTimes, func(t struct {
				name string
				time commandTime
			}) bool {
				return strings.HasPrefix(name, t.name)
			})
			if i < 0 {
				return c, "", fmt.Errorf("unknown flag %q", name)
			}
			c.time |= commandTimes[i].time
		}
		text = after
	} else {
		c.time = commandEnter
	}
	const ends = commandSpaces + ",;"
	c.target, text = avutil.NextToken(strings.TrimLeft(text, commandSpaces), ends)
	c.name, text = avutil.NextToken(strings.TrimLeft(text, commandSpaces), ends)
	c.value, text = avutil.NextToken(strings.TrimLeft(text, commandSpaces), ends)
	if c.target == "" || c.name == "" {
		return c, "", errors.New("the target or the name of the command is missing")
	}
	return c, text, nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *commandSender) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if frame.PTS != avutil.NoTimestamp {
		now := avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Microseconds)
		for _, interval := range s.intervals {
			if err := s.send(interval, now, in, frame); err != nil {
				frame.Release()
				return err
			}
		}
	}
	return s.context.Outputs[0].Push(frame)
}

// send sends the commands of an interval that apply to the present frame.
//
// Parameters:
//   - interval: the interval.
//   - now: the time in microseconds.
//   - in, frame: the input and its frame.
func (s *commandSender) send(interval *commandInterval, now int64, in *avfilter.Link, frame *avutil.Frame) error {
	active, time := now >= interval.start && now < interval.end, commandTime(0)
	switch {
	case active && !interval.active:
		time = commandEnter
	case !active && interval.active:
		time = commandLeave
	}
	if active {
		time |= commandExpression
	}
	interval.active = active
	for _, c := range interval.commands {
		if c.time&time == 0 {
			continue
		}
		if c.time&commandExpression != 0 {
			start, end, current := float64(float64(interval.start)*1e-6), float64(float64(interval.end)*1e-6), in.PTSSeconds(frame.PTS)
			v, err := eval.Calculate(c.value, []string{"N", "T", "PTS", "TS", "TE", "TI", "W", "H"}, []float64{
				float64(in.FramesIn), current, float64(frame.PTS), start, end, (current - start) / (end - start), float64(frame.Width), float64(frame.Height),
			})
			if err != nil {
				return err
			}
			c.value = avutil.Format("%.6g", v)
		}
		if err := s.context.Graph.Command(c.target, c.name, c.value); err != nil && err != avfilter.ErrNoCommand {
			s.context.Log("%v", err)
		}
	}
	return nil
}
