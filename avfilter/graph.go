// filter graphs
// Copyright (c) 2008 Vitor Sessak
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/avfiltergraph.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// errSourceEmpty shows that a source needs a new frame from the program.
var errSourceEmpty = errors.New("a source of the graph needs a frame")

// Graph contains filters and their connections.
//
// The zero value is an empty graph. A graph is not safe for concurrent use.
type Graph struct {
	Filters []*Context

	// NoConversion stops the automatic conversion between filters with different formats.
	NoConversion bool
	// ScaleOptions are the options of the scale filters that the graph adds, and the default options of the scale
	// filters in the description. ResampleOptions are the options of the aresample filters that the graph adds.
	ScaleOptions, ResampleOptions map[string]string

	// Device is the device for the filters that need one. It can be nil. The graph does not release it.
	Device *avutil.Device

	// Log gets the messages of the filters that show measurements. It can be nil.
	Log func(c *Context, text string)

	converters int     // The number of conversion filters.
	sinks      []*Link // The inputs of the filters without outputs, until they are at the end.
}

// Add puts a new filter in the graph.
//
// Parameters:
//   - d: the type of the filter.
//   - name: the name of the filter in messages.
//   - options: the options.
func (g *Graph) Add(d *Descriptor, name string, options map[string]string) (*Context, error) {
	return g.addFilter(d, name, func(c *Context) (Filter, error) { return c.create(options) })
}

// addFilter puts a filter in the graph.
//
// Parameters:
//   - d: the type of the filter.
//   - name: the name of the filter in messages.
//   - make: the function that makes the part of the filter that is different for each type.
func (g *Graph) addFilter(d *Descriptor, name string, make func(c *Context) (Filter, error)) (*Context, error) {
	c, err := newContext(g, d, name, make)
	if err != nil {
		return nil, err
	}
	g.Filters = append(g.Filters, c)
	return c, nil
}

// Configure selects the formats of all links and prepares the filters. Call it after all filters have connections.
func (g *Graph) Configure() error {
	for _, c := range g.Filters {
		for _, end := range []struct {
			name  string
			links []*Link
			pads  []Pad
		}{{"input", c.Inputs, c.inputPads}, {"output", c.Outputs, c.outputPads}} {
			if i := slices.Index(end.links, nil); i >= 0 {
				return fmt.Errorf("the %s %q (%s) of filter %s has no connection", end.name, end.pads[i].Name, end.pads[i].Type, c.Name)
			}
		}
	}
	if err := g.negotiateFormats(); err != nil {
		return err
	}
	for _, c := range g.Filters {
		if len(c.Outputs) == 0 {
			if err := c.configure(); err != nil {
				return err
			}
			g.sinks = append(g.sinks, c.Inputs...)
		}
	}
	return nil
}

// runOnce activates the filter with the highest priority. The error is [ErrAgain] if no filter has work.
func (g *Graph) runOnce() error {
	next := g.Filters[0]
	for _, c := range g.Filters[1:] {
		if c.ready > next.ready {
			next = c
		}
	}
	if next.ready == 0 {
		return ErrAgain
	}
	return next.activate()
}

// Run lets the filters process the frames in the graph, until the graph needs more input or a sink needs no more frames.
func (g *Graph) Run() error {
	for {
		switch err := g.runOnce(); err {
		case nil, errSourceEmpty:
		case ErrAgain:
			return nil
		default:
			return err
		}
	}
}

// RequestOldest runs the graph until the sink with the smallest time gets a frame.
//
// The error is [ErrAgain] if a source needs a frame. It is io.EOF if all sinks are at the end.
func (g *Graph) RequestOldest() error {
	for len(g.sinks) > 0 {
		oldest := slices.MinFunc(g.sinks, func(a, b *Link) int { return a.compareTime(b) })
		var err error
		if sink, ok := oldest.Dst.filter.(*Sink); ok {
			err = sink.fill()
		} else {
			err = oldest.pull()
		}
		if err != io.EOF {
			return err
		}
		g.sinks = slices.DeleteFunc(g.sinks, func(l *Link) bool { return l == oldest })
	}
	return io.EOF
}

// compareTime compares the times of the last frames that left two links.
//
// Parameters:
//   - other: the other link.
func (l *Link) compareTime(other *Link) int {
	a := avutil.RescaleTime(l.currentPTS, l.TimeBase, avutil.Microseconds)
	b := avutil.RescaleTime(other.currentPTS, other.TimeBase, avutil.Microseconds)
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// pull runs the graph until a sink that has no queue for the program processed one frame.
func (l *Link) pull() error {
	if err := l.RequestFrame(); err != nil {
		return err
	}
	for before := l.FramesOut; l.FramesOut == before; {
		err := l.Src.Graph.runOnce()
		switch {
		case err == nil:
		case err == errSourceEmpty:
			return ErrAgain
		case err == ErrAgain && !l.wanted && !l.blocked && l.statusIn == nil:
			l.RequestFrame()
		case err == ErrAgain && l.statusOut != nil:
			return l.statusOut
		default:
			return err
		}
	}
	return nil
}

// KeepsSamples tells if the graph does not change the contents of the frames, but only their properties.
func (g *Graph) KeepsSamples() bool {
	return !slices.ContainsFunc(g.Filters, func(c *Context) bool {
		t := c.Type
		return !t.KeepsSamples && len(c.Outputs) > 0 && t.Name != "buffer" && t.Name != "abuffer"
	})
}

// Close releases the filters and all frames in the graph.
func (g *Graph) Close() {
	for _, c := range g.Filters {
		if closer, ok := c.filter.(Closer); ok {
			closer.Close()
		}
		for _, link := range c.Inputs {
			if link == nil {
				continue
			}
			for _, frame := range link.queue {
				frame.Release()
			}
			link.queue = nil
		}
	}
	g.Filters, g.sinks = nil, nil
}
