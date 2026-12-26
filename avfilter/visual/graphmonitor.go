// filters that show the condition of the filter graph
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/f_graphmonitor.c in FFmpeg 9.1.

package visual

import (
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register := func(name string, inputs []avfilter.Pad) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: "Show various filtergraph stats.", Options: []string{"size", "opacity", "mode", "flags", "rate"},
			Aliases: map[string]string{"s": "size", "o": "opacity", "m": "mode", "f": "flags", "r": "rate"},
			Inputs:  inputs, Outputs: avfilter.VideoPads, New: newGraphMonitor,
		})
	}
	register("graphmonitor", avfilter.VideoPads)
	register("agraphmonitor", avfilter.AudioPads)
}

// These are the bits of the option mode of the filter graphmonitor.
const (
	monitorCompact    = 1 << iota // Show only the links with frames in their queue.
	monitorNoZero                 // Do not show the values that are 0.
	monitorNoEnd                  // Do not show the links that are at the end.
	monitorNoDisabled             // Do not show the filters that are off.
)

// monitorModes has the names of the bits.
var monitorModes = map[string]int{
	"full": 0, "compact": monitorCompact, "nozero": monitorNoZero, "noeof": monitorNoEnd, "nodisabled": monitorNoDisabled,
}

// monitorItems has the names in the option flags. The names of the counts for input and output have their bits exchanged, as in
// FFmpeg.
var monitorItems = map[string]int{
	"none": 0, "all": math.MaxInt32, "queue": 1 << 0, "frame_count_in": 1 << 2, "frame_count_out": 1 << 1, "pts": 1 << 3, "time": 1 << 4,
	"timebase": 1 << 5, "format": 1 << 6, "size": 1 << 7, "rate": 1 << 8, "eof": 1 << 9, "sample_count_in": 1 << 11,
	"sample_count_out": 1 << 10, "pts_delta": 1 << 12, "time_delta": 1 << 13, "frame_count_delta": 1 << 14, "sample_count_delta": 1 << 15,
	"disabled": 1 << 16,
}

// The colors of the texts.
var (
	monitorWhite  = [3]byte{255, 255, 255}
	monitorYellow = [3]byte{255, 255, 0}
	monitorRed    = [3]byte{255, 0, 0}
	monitorGreen  = [3]byte{0, 255, 0}
	monitorBlue   = [3]byte{0, 0, 255}
	monitorGray   = [3]byte{128, 128, 128}
)

// graphMonitor shows the condition of all links in the filter graph.
type graphMonitor struct {
	pictureOutput
	opacity   byte
	mode      int
	items     int
	times     []int64 // The time of each link in the last picture.
	pts, next int64
	end       bool
	last      bool // The filter sent the last picture.
}

// newGraphMonitor makes the filters graphmonitor and agraphmonitor.
func newGraphMonitor(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size := avfilter.OptionSize(o, "size", [2]int{1280, 720})
	return &graphMonitor{
		pictureOutput: pictureOutput{
			context: c, width: size[0], height: size[1],
			rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
		},
		opacity: byte(255 * float32(o.Float("opacity", .9, 0, 1))),
		mode:    avutil.Flags(o, "mode", 0, monitorModes), items: avutil.Flags(o, "flags", 1, monitorItems),
		pts: avutil.NoTimestamp, next: avutil.NoTimestamp,
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (g *graphMonitor) Negotiate() error {
	g.offer()
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (g *graphMonitor) ConfigureOutput(out *avfilter.Link) error {
	g.describe(out)
	return nil
}

// Activate implements [avfilter.Activator].
func (g *graphMonitor) Activate() error {
	if g.context.StopIfClosed() {
		return nil
	}
	in, out := g.context.Inputs[0], g.output()
	if g.end {
		g.next = g.pts + 1
		if g.last {
			out.Finish(io.EOF, g.next)
			return nil
		}
		g.last = true
		return g.show()
	}
	if frame := in.Next(); frame != nil {
		if frame.PTS != avutil.NoTimestamp {
			g.next = avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase)
			if g.pts == avutil.NoTimestamp {
				g.pts = g.next
			}
		}
		frame.Release()
	}
	if g.pts < g.next && out.Wanted() {
		return g.show()
	}
	if status, _ := in.Status(); status != nil {
		g.end = true
		g.context.SetReady()
		return nil
	}
	return g.context.ForwardRequest()
}

// show sends a picture of the graph.
func (g *graphMonitor) show() error {
	picture, err := g.newPicture(g.pts)
	if err != nil {
		return err
	}
	for y := range g.height {
		line := row(picture, y)
		for x := 3; x < len(line); x += 4 {
			line[x] = g.opacity
		}
	}
	text := monitorText{picture: picture}
	links := 0
	for _, c := range g.context.Graph.Filters {
		if g.hides(c) {
			continue
		}
		text.x = 0
		text.write(monitorWhite, c.Name)
		text.x += 10
		text.write(monitorWhite, c.Type.Name)
		text.y += 10
		show := func(name string, list []*avfilter.Link, other func(l *avfilter.Link) *avfilter.Context) {
			for i, l := range list {
				if g.mode&monitorCompact != 0 && l.Queued() == 0 || g.mode&monitorNoEnd != 0 && l.Closed() {
					continue
				}
				text.x = 10
				text.write(monitorWhite, fmt.Sprintf("%s%d: ", name, i))
				text.write(monitorWhite, other(l).Name)
				text.x += 10
				if links == len(g.times) {
					g.times = append(g.times, 0)
				}
				g.describeLink(&text, c, l, &g.times[links])
				links++
				text.y += 10
			}
		}
		show("in", c.Inputs, func(l *avfilter.Link) *avfilter.Context { return l.Src })
		text.y += 2
		show("out", c.Outputs, func(l *avfilter.Link) *avfilter.Context { return l.Dst })
		text.y += 5
	}
	picture.Duration = 1
	g.pts++
	return g.output().Push(picture)
}

// hides tells if the picture does not show a filter.
//
// Parameters:
//   - c: the filter.
func (g *graphMonitor) hides(c *avfilter.Context) bool {
	queued, open := false, false
	for _, list := range [][]*avfilter.Link{c.Inputs, c.Outputs} {
		for _, l := range list {
			queued = queued || l.Queued() > 0
			open = open || !l.Closed()
		}
	}
	return g.mode&monitorCompact != 0 && !queued || g.mode&monitorNoEnd != 0 && !open || g.mode&monitorNoDisabled != 0 && c.Disabled
}

// describeLink writes the properties of a link.
//
// Parameters:
//   - text: the writer.
//   - c: the filter to which the line belongs.
//   - l: the link.
//   - last: the time of the link in the last picture. The function changes it.
func (g *graphMonitor) describeLink(text *monitorText, c *avfilter.Context, l *avfilter.Link, last *int64) {
	selected := func(item string) bool { return g.items&monitorItems[item] != 0 }
	write := func(item, format string, values ...any) {
		if selected(item) {
			text.write(monitorWhite, " | "+fmt.Sprintf(format, values...))
		}
	}
	// count writes a number, but not a zero if the mode does not permit it.
	count := func(item, name string, value int64, format func(value int64) string) {
		if value != 0 || g.mode&monitorNoZero == 0 {
			write(item, "%s: %s", name, format(value))
		}
	}
	decimal := func(value int64) string { return strconv.FormatInt(value, 10) }
	stamp := func(value int64) string {
		if value == avutil.NoTimestamp {
			return "NOPTS"
		}
		return decimal(value)
	}
	seconds := func(value int64) string { return avfilter.TimeText(value, avutil.Microseconds) }

	if l.Type == avutil.MediaVideo {
		write("format", "format: %s", l.PixelFormat)
		write("size", "size: %dx%d", l.Width, l.Height)
		write("rate", "fps: %d/%d", l.FrameRate.Num, l.FrameRate.Den)
	} else {
		write("format", "format: %s", l.SampleFormat)
		write("size", "channels: %d", l.Layout.Channels)
		write("rate", "samplerate: %d", l.SampleRate)
	}
	write("timebase", "tb: %d/%d", l.TimeBase.Num, l.TimeBase.Den)
	if queued := l.Queued(); selected("queue") && (queued > 0 || g.mode&monitorNoZero == 0) {
		text.write(monitorWhite, " | queue: ")
		color := monitorWhite
		switch {
		case queued >= 50:
			color = monitorRed
		case queued >= 10:
			color = monitorYellow
		case queued > 0:
			color = monitorGreen
		}
		text.write(color, strconv.Itoa(queued))
	}
	now := l.CurrentTime()
	count("frame_count_out", "in", l.FramesIn, decimal)
	count("frame_count_in", "out", l.FramesOut, decimal)
	count("frame_count_delta", "delta", l.FramesIn-l.FramesOut, decimal)
	count("sample_count_out", "sin", l.SamplesIn, decimal)
	count("sample_count_in", "sout", l.SamplesOut, decimal)
	count("sample_count_delta", "sdelta", l.SamplesIn-l.SamplesOut, decimal)
	count("pts", "pts", now, stamp)
	count("pts_delta", "pts_delta", now-*last, stamp)
	count("time", "time", now, seconds)
	count("time_delta", "time_delta", now-*last, seconds)
	if selected("eof") && l.Closed() {
		text.write(monitorBlue, " | eof")
	}
	if selected("disabled") && c.Disabled {
		text.write(monitorGray, " | off")
	}
	*last = now
}

// monitorText writes texts in a picture.
type monitorText struct {
	picture *avutil.Frame
	x, y    int // The position of the next text.
}

// write draws a text if it is fully in the picture, and moves the position to its end.
//
// Parameters:
//   - color: the color.
//   - text: the text.
func (w *monitorText) write(color [3]byte, text string) {
	width := 8 * len(text)
	if w.y+8 < w.picture.Height && w.x+width < w.picture.Width {
		for x, y := range textPixels(text, false) {
			copy(row(w.picture, w.y+y)[4*(w.x+x):], color[:])
		}
	}
	w.x += width
}
