// filter layer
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

// Ported to Go from libavfilter/avfilter.c, libavfilter/avfilter.h and libavfilter/filters.h in FFmpeg 9.1.

// Package avfilter changes decoded audio and video with filters that are connected in a graph.
//
// A program makes a [Graph], adds filters with [Graph.Parse] or [Graph.Add], and calls [Graph.Configure]. Then it
// gives frames to the sources and gets frames from the sinks.
package avfilter

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// Pad is an input or an output of a filter.
type Pad struct {
	Name string
	Type avutil.MediaType
}

// These are the pads of filters with one input and one output.
var (
	AudioPads = []Pad{{"default", avutil.MediaAudio}}
	VideoPads = []Pad{{"default", avutil.MediaVideo}}
)

// Timeline tells how a filter supports the option enable, which switches the filter off for a part of the time.
type Timeline int

const (
	NoTimeline       Timeline = iota
	GenericTimeline           // The graph sends the frames past a filter that is off.
	InternalTimeline          // The filter reads [Context.Disabled].
)

// Descriptor describes a type of filter.
type Descriptor struct {
	Name        string
	Description string

	// Options lists the names of the options. A user can give the first options without their names.
	Options []string
	// Unnamed is the number of options that a user can give without their names. Zero means all options.
	Unnamed int
	// Aliases gives the full name of each short name of an option.
	Aliases map[string]string
	// Commands tells if an option can change while the filter runs. It is nil if no option can. Refer to [Context.Command].
	Commands func(option string) bool

	Inputs, Outputs []Pad
	Timeline        Timeline

	// Hardware is true if the filter sets the field Pool of its outputs. For the other filters, the graph copies it
	// from the first input.
	Hardware bool

	// KeepsSamples is true if the filter does not change the contents of the frames, but only their properties.
	KeepsSamples bool

	// New makes the filter for a context. It can change the pads of the context.
	New func(c *Context, options *avutil.Options) (Filter, error)
}

// Filter is the part of a filter that is different for each type. A filter also has some of the interfaces
// [FrameFilter], [Activator], [Requester], [Negotiator], [InputConfigurer] and [OutputConfigurer].
type Filter interface{}

// FrameFilter is a filter that gets each frame immediately.
type FrameFilter interface {
	// FilterFrame processes a frame, which then belongs to the filter.
	FilterFrame(in *Link, frame *avutil.Frame) error
}

// Activator is a filter that controls the queues of its links. It has priority over [FrameFilter].
type Activator interface {
	// Activate does the next step. The error is [ErrNotReady] if the filter cannot do anything now.
	Activate() error
}

// Requester is a filter with its own function for the request of a frame.
type Requester interface {
	// RequestFrame makes a frame, or requests frames from the inputs. The error [io.EOF] shows that there are
	// no more frames.
	RequestFrame(out *Link) error
}

// Negotiator is a filter that does not support all formats, or that changes the format.
type Negotiator interface {
	// Negotiate sets the formats of the links. The error is [ErrAgain] if other filters must be first.
	Negotiate() error
}

// InputConfigurer is a filter that examines the properties of its inputs.
type InputConfigurer interface {
	ConfigureInput(in *Link) error
}

// OutputConfigurer is a filter that sets the properties of its outputs. All inputs are ready.
type OutputConfigurer interface {
	ConfigureOutput(out *Link) error
}

// Closer is a filter that must release resources.
type Closer interface {
	Close()
}

// These errors control the steps of a graph.
var (
	// ErrAgain shows that a sink needs more input, or that the negotiation of the formats is not complete.
	ErrAgain = errors.New("resource temporarily unavailable")
	// ErrNotReady shows that a filter did nothing.
	ErrNotReady = errors.New("filter is not ready")
)

var filters registry.Registry[Descriptor]

// Register adds a type of filter. Call it only from an init function.
func Register(d *Descriptor) { filters.Add(d.Name, d) }

// Filters returns all types of filters in the order of their names.
func Filters() iter.Seq[*Descriptor] { return filters.All() }

// ByName returns the type of filter with a name.
func ByName(name string) (*Descriptor, error) {
	if d := filters.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("no such filter: '%s'", name)
}

// Context is one filter in a graph.
type Context struct {
	Name            string
	Type            *Descriptor
	Graph           *Graph
	Inputs, Outputs []*Link // A link is nil until something is connected.
	Disabled        bool    // True if the option enable is false for the current frame.

	// SurfaceCount is the number of device frames that the filter must allocate at the start. Zero means that the
	// device selects the number.
	SurfaceCount int

	inputPads, outputPads []Pad
	filter                Filter
	options               map[string]string // The full names and the values of the options.
	enable                *timeline
	ready                 int // The priority of the next activation, or zero.
}

// Filter returns the part of the filter that is different for each type.
func (c *Context) Filter() Filter { return c.filter }

// Log sends a message to the program.
//
// Parameters:
//   - format, values: the parts of the message, as for [fmt.Sprintf].
func (c *Context) Log(format string, values ...any) {
	if c.Graph.Log != nil {
		c.Graph.Log(c, fmt.Sprintf(format, values...))
	}
}

// OpenReport opens the file for the text that a filter writes. The result is nil if there is no file.
//
// Parameters:
//   - name: the name of the file, or "-" for the standard output.
func OpenReport(name string) (io.WriteCloser, error) {
	switch name {
	case "":
		return nil, nil
	case "-":
		return struct {
			io.Writer
			io.Closer
		}{os.Stdout, io.NopCloser(nil)}, nil
	}
	return os.Create(name)
}

// SetInputs changes the number of inputs. Call it only when the filter is made.
func (c *Context) SetInputs(pads []Pad) { setPads(&c.inputPads, &c.Inputs, pads) }

// SetOutputs changes the number of outputs. Call it only when the filter is made.
func (c *Context) SetOutputs(pads []Pad) { setPads(&c.outputPads, &c.Outputs, pads) }

// setPads changes the inputs or the outputs of a filter. If the number of pads is the same, the links stay connected.
//
// Parameters:
//   - pads, links: the fields of the filter.
//   - next: the new pads.
func setPads(pads *[]Pad, links *[]*Link, next []Pad) {
	if *pads = next; len(*links) != len(next) {
		*links = make([]*Link, len(next))
	}
}

// NumberedPads returns pads with names such as "input0" and "input1".
//
// Parameters:
//   - prefix: the start of the names.
//   - t: the type of the pads.
//   - count: the number of pads.
func NumberedPads(prefix string, t avutil.MediaType, count int) []Pad {
	pads := make([]Pad, count)
	for i := range pads {
		pads[i] = Pad{fmt.Sprintf("%s%d", prefix, i), t}
	}
	return pads
}

// newContext makes a filter that has no connections.
//
// Parameters:
//   - g: the graph.
//   - d: the type of the filter.
//   - name: the name of the filter in messages.
//   - make: the function that makes the part of the filter that is different for each type.
func newContext(g *Graph, d *Descriptor, name string, make func(c *Context) (Filter, error)) (*Context, error) {
	c := &Context{Name: name, Type: d, Graph: g}
	c.SetInputs(d.Inputs)
	c.SetOutputs(d.Outputs)
	var err error
	if c.filter, err = make(c); err != nil {
		return nil, fmt.Errorf("filter %s: %w", name, err)
	}
	return c, nil
}

// create makes the part of the filter that is different for each type.
//
// Parameters:
//   - values: the options.
func (c *Context) create(values map[string]string) (Filter, error) {
	full := make(map[string]string, len(values))
	for name, value := range values {
		full[c.Type.fullName(name)] = value
	}
	options := avutil.NewOptions(full)
	if extra := options.Int("extra_hw_frames", -1, -1, 1<<31-1); extra >= 0 {
		c.SurfaceCount = 2 + extra
	}
	for _, name := range []string{"thread_type", "threads"} {
		options.String(name, "") // Each filter of FFmpeg has these options. They have no effect here.
	}
	if c.Type.Timeline != NoTimeline {
		if text := options.String("enable", ""); text != "" {
			var err error
			if c.enable, err = newTimeline(text); err != nil {
				return nil, err
			}
		}
	}
	c.options = maps.Clone(full)
	filter, err := c.Type.New(c, options)
	if optionErr := options.Err(); optionErr != nil {
		return nil, optionErr // The options are the usual cause of the other error.
	}
	return filter, err
}

// fullName returns the full name of an option.
//
// Parameters:
//   - name: the full name or the short name.
func (d *Descriptor) fullName(name string) string {
	if full := d.Aliases[name]; full != "" {
		return full
	}
	return name
}

// setReady asks the graph to activate the filter.
//
// Parameters:
//   - priority: the graph activates the filter with the largest number first.
func (c *Context) setReady(priority int) { c.ready = max(c.ready, priority) }

// SetReady asks the graph to activate the filter one more time, although no link changed.
func (c *Context) SetReady() { c.setReady(100) }

// unblock permits new requests on all outputs. It is necessary after each change of an input.
func (c *Context) unblock() {
	for _, out := range c.Outputs {
		out.blocked = false
	}
}

// Connect makes a link between two filters.
//
// Parameters:
//   - src, output: the filter that makes the frames, and the index of its output.
//   - dst, input: the filter that gets the frames, and the index of its input.
func Connect(src *Context, output int, dst *Context, input int) error {
	from, to := src.outputPads[output], dst.inputPads[input]
	if from.Type != to.Type {
		return fmt.Errorf("media type mismatch between output %d (%s) of filter %s and input %d (%s) of filter %s",
			output, from.Type, src.Name, input, to.Type, dst.Name)
	}
	if src.Outputs[output] != nil || dst.Inputs[input] != nil {
		return fmt.Errorf("output %d of filter %s or input %d of filter %s already has a connection", output, src.Name, input, dst.Name)
	}
	link := &Link{Properties: Properties{Type: from.Type}, Src: src, Dst: dst, output: output, input: input, currentPTS: avutil.NoTimestamp}
	src.Outputs[output], dst.Inputs[input] = link, link
	return nil
}

// insert puts a filter with one input and one output in a link.
//
// Parameters:
//   - link: the link. It becomes the input of the new filter.
//   - c: the new filter.
func insert(link *Link, c *Context) error {
	dst, input := link.Dst, link.input
	dst.Inputs[input] = nil
	if err := Connect(c, 0, dst, input); err != nil {
		return err
	}
	link.Dst, link.input = c, 0
	c.Inputs[0] = link
	c.Outputs[0].To, link.To = link.To, Formats{}
	return nil
}

// configure sets the properties of all links before a filter, and then of its inputs.
func (c *Context) configure() error {
	for _, link := range c.Inputs {
		switch link.state {
		case linkReady:
			continue
		case linkStarted:
			return nil // The graph has a loop.
		}
		link.state = linkStarted
		if err := link.Src.configure(); err != nil {
			return err
		}
		if err := link.configure(); err != nil {
			return err
		}
		link.state = linkReady
	}
	return nil
}

// activate does the next step of the filter.
func (c *Context) activate() error {
	c.ready = 0
	err := error(nil)
	if a, ok := c.filter.(Activator); ok {
		err = a.Activate()
	} else {
		err = c.activateDefault()
	}
	if err == ErrNotReady {
		return nil
	}
	return err
}

// activateDefault is the activation of a filter that has no function for it.
func (c *Context) activateDefault() error {
	if len(c.Outputs) > 0 && !slices.ContainsFunc(c.Outputs, func(out *Link) bool { return !out.Closed() }) {
		for _, in := range c.Inputs {
			in.Close()
		}
		return nil
	}
	for _, in := range c.Inputs {
		if in.ready() {
			return in.filterNext()
		}
	}
	for _, in := range c.Inputs {
		if in.statusIn != nil && in.statusOut == nil {
			return c.forwardStatus(in)
		}
	}
	for _, blocked := range []bool{false, true} {
		for _, out := range c.Outputs {
			if out.wanted && out.blocked == blocked {
				return out.requestFromFilter()
			}
		}
	}
	if len(c.Outputs) == 0 {
		c.Inputs[0].Request()
		return nil
	}
	return ErrNotReady
}

// forwardStatus tells the filter about the end of an input. To do this, it requests frames from the outputs.
//
// Parameters:
//   - in: the input.
func (c *Context) forwardStatus(in *Link) error {
	for in.statusOut == nil {
		progress := false
		for _, out := range c.Outputs {
			if out.statusIn != nil {
				continue
			}
			progress = true
			if err := out.requestFromFilter(); err != nil {
				return err
			}
			if in.statusOut != nil {
				break
			}
		}
		if !progress {
			// All outputs are closed. Thus the input is not necessary.
			in.setStatusOut(in.statusIn, in.statusPTS)
			return nil
		}
	}
	c.setReady(200)
	return nil
}
