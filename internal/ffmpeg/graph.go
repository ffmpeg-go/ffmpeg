// Filter graphs of the command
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

// Ported to Go from fftools/ffmpeg_filter.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// filterGraph is a filter graph of the command. It configures itself when the formats of all inputs are known, and again
// when a format changes.
type filterGraph struct {
	conversion   *conversion
	index        int
	text         string
	simple       bool // The graph has one input and one output, and belongs to one output stream.
	noConversion bool
	inputs       []*graphInput
	outputs      []*graphOutput

	graph    *avfilter.Graph // It is nil before the first configuration.
	next     int             // The input that needs a frame. It is the number of inputs if the graph has more output.
	gotFrame bool            // At least one output sent a frame.
	done     bool
}

// graphEnd is the part that the inputs and the outputs have in common.
type graphEnd struct {
	graph *filterGraph
	index int
	kind  avcodec.MediaType
	label string // The text in the brackets, or empty.
	name  string // The name for messages.
	bound bool
}

// graphInput is an input of a filter graph. It gets frames from a decoder or from a different graph.
type graphInput struct {
	graphEnd
	stream *inputStream    // The origin of the frames, if it is a decoder.
	from   *graphOutput    // The origin of the frames, if it is a graph.
	canvas *subtitleCanvas // It changes subtitles to frames. It is nil if the origin gives video or audio.

	start, duration int64           // The part of the input to use, in microseconds. Refer to trim.
	rate            avutil.Rational // The frame rate, or zero.
	constantRate    bool
	reconfigure     bool // Configure the graph again if the format changes.
	dropChanged     bool // Discard the frames that have a different format.
	autorotate      bool // Rotate the frames as their display matrix specifies.
	rotation        rotation

	properties avfilter.Properties
	known      bool            // The properties are known.
	queue      []*avutil.Frame // The frames that came before the configuration.
	source     *avfilter.Source
	ended      bool // The input got the end of the frames.
	closed     bool // The graph needs no more frames from this input.
	finished   bool // The origin sends no more frames.
}

// graphReceiver gets the frames of a graph output.
type graphReceiver interface {
	frameReceiver
	// initialize gives the properties of the frames to the receiver, because there are no frames.
	initialize(p avfilter.Properties) error
	// finish shows that there are no more frames.
	finish() error
}

// outputOptions contains the options of the output stream that a graph output uses.
type outputOptions struct {
	name string

	// These fields are zero or empty if the encoder accepts all values.
	pixelFormat   avutil.PixelFormat
	color         avutil.Color
	video         avcodec.VideoSupport // The values to select from, if the user did not give them.
	width, height int
	sampleFormats []avutil.SampleFormat
	sampleRates   []int
	sampleRate    int
	layouts       []avutil.ChannelLayout
	layout        avutil.ChannelLayout

	noConversion    bool
	noScale         bool
	scale, resample map[string]string
	pad             string // The options of the filter apad, if hasPad is true.
	hasPad          bool

	encoderBase     baseChoice
	fixedBase       avutil.Rational // The time base of the encoder, if encoderBase is baseFixed.
	sync            syncMethod
	rate, maxRate   avutil.Rational
	start, duration int64 // The part of the stream to use, in microseconds. Refer to trim.
}

// graphOutput is an output of a filter graph. It gives the frames times for the encoder.
type graphOutput struct {
	graphEnd
	needed   bool // An output stream or a different graph uses the output.
	options  outputOptions
	receiver graphReceiver
	sink     *avfilter.Sink
	frameTiming

	properties avfilter.Properties
	configured bool // The properties are known.
	finished   bool // The receiver got the end.
	stopped    bool // The receiver does not need more frames.
}

// newFilterGraph reads the description of a graph.
//
// Parameters:
//   - text: the description.
//   - simple: refer to [filterGraph].
func (c *conversion) newFilterGraph(text string, simple bool) (*filterGraph, error) {
	g := &filterGraph{conversion: c, index: len(c.graphs), text: text, simple: simple, noConversion: !c.command.flag("auto_conversion_filters", true)}
	graph := &avfilter.Graph{Device: c.devices.graphDevice()}
	defer graph.Close()
	inputs, outputs, err := graph.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("filter graph '%s': %w", text, err)
	}
	// describe makes the part that the inputs and outputs have in common.
	describe := func(pad avfilter.OpenPad, index int, input bool) graphEnd {
		name := pad.Filter.Type.Name
		if pads := len(pad.Filter.Inputs); input && pads > 1 || !input && len(pad.Filter.Outputs) > 1 {
			name += ":" + strconv.Itoa(pad.Index)
		}
		return graphEnd{graph: g, index: index, kind: pad.Type(input), label: pad.Label, name: name}
	}
	for i, pad := range inputs {
		g.inputs = append(g.inputs, &graphInput{
			graphEnd: describe(pad, i, true), start: avutil.NoTimestamp, duration: unlimited, reconfigure: true,
		})
	}
	for i, pad := range outputs {
		g.outputs = append(g.outputs, &graphOutput{graphEnd: describe(pad, i, false)})
	}
	if len(outputs) == 0 {
		return nil, errors.New("a filter graph without outputs is not supported")
	}
	c.graphs = append(c.graphs, g)
	return g, nil
}

// newSimpleGraph makes a graph between a decoder and an output stream.
//
// Parameters:
//   - text: the description.
//   - stream: the input stream.
func (c *conversion) newSimpleGraph(text string, stream *inputStream) (*filterGraph, error) {
	g, err := c.newFilterGraph(text, true)
	if err != nil {
		return nil, err
	}
	if len(g.inputs) != 1 || len(g.outputs) != 1 {
		return nil, fmt.Errorf("simple filter graph '%s' must have exactly 1 input and 1 output, but it has %d inputs and %d outputs; "+
			"use -filter_complex for this graph", text, len(g.inputs), len(g.outputs))
	}
	if g.outputs[0].kind != stream.Type {
		return nil, fmt.Errorf("filter graph has a %s output, which cannot connect to an output stream for %s", g.outputs[0].kind, stream.Type)
	}
	return g, g.inputs[0].bindStream(stream)
}

// bindStream connects an input of a graph to the decoder of a stream.
//
// Parameters:
//   - s: the stream.
func (in *graphInput) bindStream(s *inputStream) error {
	in.bound = true
	if !in.accepts(s) {
		return fmt.Errorf("tried to connect %s stream to %s filter graph input", s.Type, in.kind)
	}
	in.stream, in.rate, in.constantRate = s, s.GuessFrameRate(), false
	if s.rate.Num > 0 {
		in.rate, in.constantRate = s.rate, true
	}
	in.dropChanged = s.options.number("drop_changed", 0) != 0
	in.autorotate = s.options.flag("autorotate", true)
	in.reconfigure = !in.dropChanged && s.options.number("reinit_filter", -1) != 0
	f := s.file
	in.duration = f.recording
	if f.start != avutil.NoTimestamp && f.options.flag("accurate_seek", true) {
		in.start = 0
		if c := f.conversion.command; c.flag("copyts", false) {
			in.start = f.start
			if !c.flag("start_at_zero", false) {
				in.start += orZero(f.in.Start)
			}
		}
	}
	if s.Type == avcodec.Subtitle {
		return s.decodeFor(newSubtitleCanvas(in, s))
	}
	return s.decodeFor(in)
}

// accepts tells if the input can use a stream. An input for video can also use the images of subtitles.
//
// Parameters:
//   - s: the stream.
func (in *graphInput) accepts(s *inputStream) bool {
	return s.Type == in.kind || s.Type == avcodec.Subtitle && in.kind == avcodec.Video
}

// bindOutput connects an input of a graph to the output of a different graph.
//
// Parameters:
//   - out: the output.
func (in *graphInput) bindOutput(out *graphOutput) error {
	in.bound = true
	if in.kind != out.kind {
		return fmt.Errorf("tried to connect %s output to %s input", out.kind, in.kind)
	}
	in.from, out.bound, out.receiver = out, true, in
	out.options = outputOptions{name: fmt.Sprintf("fg:%d:%d", in.graph.index, in.index), start: avutil.NoTimestamp, duration: unlimited}
	return nil
}

// bind connects an output of a graph to an output stream.
//
// Parameters:
//   - receiver: the encoder of the stream.
//   - o: the options of the stream.
func (out *graphOutput) bind(receiver graphReceiver, o outputOptions) {
	out.bound, out.needed, out.receiver, out.options = true, true, receiver, o
	out.graph.noConversion = out.graph.noConversion || o.noConversion
	out.frameTiming.rate, out.frameTiming.maxRate, out.frameTiming.method = o.rate, o.maxRate, o.sync
	out.frameTiming.settings = &out.graph.conversion.syncSettings
	p := &out.properties
	out.frameTiming.supported, out.frameTiming.limit = o.video.FrameRates, o.video.RateLimit
	p.PixelFormat, p.Width, p.Height, p.Color = o.pixelFormat, o.width, o.height, o.color
	p.SampleRate, p.Layout = o.sampleRate, o.layout
}

// bindGraphs connects the inputs of the complex graphs.
func (c *conversion) bindGraphs() error {
	complexGraphs := slices.DeleteFunc(slices.Clone(c.graphs), func(g *filterGraph) bool { return g.simple })
	// The first pass only finds the outputs that have a use. Thus an unused output causes an error before a decoder
	// opens.
	for _, commit := range []bool{false, true} {
		for _, g := range complexGraphs {
			for _, in := range g.inputs {
				if in.bound {
					continue
				}
				if err := c.bindInput(in, complexGraphs, commit); err != nil {
					return err
				}
			}
		}
		if commit {
			break
		}
		for _, g := range slices.Backward(complexGraphs) {
			for _, out := range g.outputs {
				if !out.needed {
					label := out.label
					if label == "" {
						label = "unlabeled"
					}
					return fmt.Errorf("Filter '%s' has output %d (%s) unconnected", out.name, out.index, label)
				}
			}
		}
	}
	return nil
}

// bindInput finds the origin of the frames for an input of a complex graph.
//
// Parameters:
//   - in: the input.
//   - graphs: the complex graphs.
//   - commit: true to make the connection. If it is false, the function only sets the field needed of the outputs.
func (c *conversion) bindInput(in *graphInput, graphs []*filterGraph, commit bool) error {
	for _, g := range graphs {
		for _, out := range g.outputs {
			if g != in.graph && !out.bound && out.label == in.label {
				if commit {
					return in.bindOutput(out)
				}
				out.needed = true
				return nil
			}
		}
	}
	stream, err := c.findStream(in)
	if err == nil && commit {
		err = in.bindStream(stream)
	}
	return err
}

// findStream finds the input stream for an input of a complex graph.
//
// Parameters:
//   - in: the input of the graph.
func (c *conversion) findStream(in *graphInput) (*inputStream, error) {
	if in.label == "" {
		for _, f := range c.inputs {
			for _, s := range f.streams {
				if s.Type == in.kind && !s.off && s.decoder == nil && len(s.copies) == 0 {
					return s, nil
				}
			}
		}
		return nil, fmt.Errorf("Cannot find an unused %s input stream to feed the unlabeled input pad %s", in.kind, in.name)
	}
	index, rest, err := cmdutil.LeadingNumber(in.label)
	if err != nil || index < 0 || index >= int64(len(c.inputs)) {
		return nil, fmt.Errorf("Invalid file index %d in filtergraph description %s", index, in.graph.text)
	}
	f := c.inputs[index]
	specifier, _, err := cmdutil.ParseSpecifier(strings.TrimPrefix(rest, ":"))
	if err != nil {
		return nil, fmt.Errorf("invalid stream specifier: %s: %w", rest, err)
	}
	for i, s := range f.streams {
		if in.accepts(s) && specifier.Matches(&f.in.Contents, i) {
			return s, nil
		}
	}
	return nil, fmt.Errorf("Stream specifier '%s' in filtergraph description %s matches no streams", rest, in.graph.text)
}

// chain adds filters between the description of the user and a source or a sink.
type chain struct {
	filter *avfilter.Context
	pad    int
}

// add puts a filter at the end of the chain.
//
// Parameters:
//   - name: the type of the filter.
//   - instance: the name of the filter in messages.
//   - options: the options.
func (c *chain) add(name, instance string, options map[string]string) error {
	d, err := avfilter.ByName(name)
	if err != nil {
		return err
	}
	filter, err := c.filter.Graph.Add(d, instance, options)
	if err != nil {
		return err
	}
	return c.connect(filter, 0)
}

// connect puts a filter that is already in the graph at the end of the chain.
//
// Parameters:
//   - filter, input: the filter and the number of its input.
func (c *chain) connect(filter *avfilter.Context, input int) error {
	err := avfilter.Connect(c.filter, c.pad, filter, input)
	c.filter, c.pad = filter, 0
	return err
}

// trim adds a filter that selects a part of the stream.
//
// Parameters:
//   - kind: the type of the stream.
//   - instance: the name of the filter in messages.
//   - start: the start of the part in microseconds, or avutil.NoTimestamp.
//   - duration: the duration in microseconds, or unlimited.
func (c *chain) trim(kind avcodec.MediaType, instance string, start, duration int64) error {
	options := map[string]string{}
	if duration != unlimited {
		options["duration"] = fmt.Sprintf("%dus", duration)
	}
	if start != avutil.NoTimestamp {
		options["start"] = fmt.Sprintf("%dus", start)
	}
	if len(options) == 0 {
		return nil
	}
	name := "trim"
	if kind == avcodec.Audio {
		name = "atrim"
	}
	return c.add(name, instance, options)
}

// connect puts the source for an input in the graph.
//
// Parameters:
//   - graph: the graph.
//   - pad: the input of the description.
func (in *graphInput) connect(graph *avfilter.Graph, pad avfilter.OpenPad) error {
	if in.canvas != nil && in.source != nil {
		in.canvas.restart()
	}
	source, err := graph.AddSource(fmt.Sprintf("graph_%d_in_%d", in.graph.index, in.index), in.properties)
	if err != nil {
		return err
	}
	in.source = source
	c := chain{filter: source.Context()}
	if in.rotates() {
		if err := in.rotation.connect(&c, in.graph.conversion.log); err != nil {
			return err
		}
	}
	if err := c.trim(in.kind, "trim_in", in.start, in.duration); err != nil {
		return err
	}
	return c.connect(pad.Filter, pad.Index)
}

// connect puts the sink for an output in the graph, with the filters that convert the frames for the encoder.
//
// Parameters:
//   - graph: the graph.
//   - pad: the output of the description.
func (out *graphOutput) connect(graph *avfilter.Graph, pad avfilter.OpenPad) error {
	o, p := &out.options, &out.properties
	c := chain{pad.Filter, pad.Index}
	formats := map[string]string{}
	// set adds a condition to the filter format.
	set := func(name string, set bool, value fmt.Stringer) {
		if set {
			formats[name] = value.String()
		}
	}
	filter := "format"
	if out.kind == avcodec.Video {
		// After a new configuration, the frames keep the size of the first frames. The filter scale cannot do this in a
		// device.
		inDevice := p.PixelFormat.Descriptor().Flags&avutil.PixelHardware != 0 && o.width == 0 && o.height == 0
		if (p.Width != 0 || p.Height != 0) && !o.noScale && !inDevice {
			options := map[string]string{"w": strconv.Itoa(p.Width), "h": strconv.Itoa(p.Height)}
			maps.Copy(options, o.scale)
			if err := c.add("scale", "scaler_out_"+o.name, options); err != nil {
				return err
			}
		}
		if p.PixelFormat != avutil.PixelNone {
			formats["pix_fmts"] = p.PixelFormat.String()
		} else if len(o.video.PixelFormats) > 0 {
			formats["pix_fmts"] = joined(o.video.PixelFormats)
		}
		set("color_spaces", p.Color.Space != avutil.SpaceUnspecified, p.Color.Space)
		if p.Color.Range != avutil.RangeUnknown {
			formats["color_ranges"] = p.Color.Range.String()
		} else if len(o.video.Ranges) > 0 {
			formats["color_ranges"] = joined(o.video.Ranges)
		}
		set("alpha_modes", p.Color.Alpha != avutil.AlphaUnspecified, p.Color.Alpha)
		location := p.Color.Location
		if location == avutil.ChromaUnspecified {
			location = o.video.Location
			if other := o.video.Location422; o.pixelFormat == avutil.PixelFormatYUV422P && other != avutil.ChromaUnspecified {
				location = other
			}
		}
		set("chroma_locations", location != avutil.ChromaUnspecified, location)
	} else {
		filter = "aformat"
		if p.SampleFormat != avutil.SampleNone {
			formats["sample_fmts"] = p.SampleFormat.String()
		} else if len(o.sampleFormats) > 0 {
			formats["sample_fmts"] = joined(o.sampleFormats)
		}
		if p.SampleRate != 0 {
			formats["sample_rates"] = strconv.Itoa(p.SampleRate)
		} else if len(o.sampleRates) > 0 {
			formats["sample_rates"] = joined(o.sampleRates)
		}
		if p.Layout.Channels != 0 {
			formats["channel_layouts"] = p.Layout.String()
		} else if len(o.layouts) > 0 {
			formats["channel_layouts"] = joined(o.layouts)
		}
	}
	if len(formats) > 0 {
		if err := c.add(filter, "format_out_"+o.name, formats); err != nil {
			return err
		}
	}
	if o.hasPad {
		padding, err := avfilter.ByName("apad")
		if err != nil {
			return err
		}
		options, err := parsePadOptions(padding, o.pad)
		if err == nil {
			err = c.add("apad", "apad", options)
		}
		if err != nil {
			return err
		}
	}
	if err := c.trim(out.kind, "trim_out_"+o.name, o.start, o.duration); err != nil {
		return err
	}
	sink, err := graph.AddSink("out_"+o.name, out.kind, avfilter.Formats{})
	if err != nil {
		return err
	}
	out.sink = sink
	return c.connect(sink.Context(), 0)
}

// joined returns the values for an option of a filter, with "|" between them.
//
// Parameters:
//   - values: the values.
func joined[T any](values []T) string {
	var names []string
	for _, v := range values {
		names = append(names, fmt.Sprint(v))
	}
	return strings.Join(names, "|")
}

// parsePadOptions reads the options of the filter apad.
//
// Parameters:
//   - d: the filter.
//   - text: the options, such as "pad_len=100:whole_dur=2" or "4096:100".
func parsePadOptions(d *avfilter.Descriptor, text string) (map[string]string, error) {
	options := map[string]string{}
	index := 0
	for text != "" {
		var item string
		item, text = avutil.NextToken(text, ":")
		text = strings.TrimPrefix(text, ":")
		if item == "" {
			continue
		}
		name, value, named := strings.Cut(item, "=")
		if !named {
			if index >= len(d.Options) {
				return nil, fmt.Errorf("filter %s has no option for the value %q", d.Name, item)
			}
			name, value = d.Options[index], item
			index++
		}
		options[name] = value
	}
	return options, nil
}

// allKnown tells if the formats of all inputs are known.
func (g *filterGraph) allKnown() bool {
	return !slices.ContainsFunc(g.inputs, func(in *graphInput) bool { return !in.known })
}

// close releases the graph and the frames that wait for its configuration.
func (g *filterGraph) close() {
	if g.graph != nil {
		g.graph.Close()
		g.graph = nil
	}
	for _, in := range g.inputs {
		for _, frame := range in.queue {
			frame.Release()
		}
		in.queue = nil
		in.properties.Pool.Release()
		in.properties.Pool = nil
	}
	for _, out := range g.outputs {
		out.frameTiming.release()
	}
}

// configure makes the graph for the present formats of the inputs.
func (g *filterGraph) configure() error {
	if g.graph != nil {
		g.graph.Close()
	}
	g.graph = &avfilter.Graph{
		NoConversion: g.noConversion, Device: g.conversion.devices.graphDevice(),
		Log: func(c *avfilter.Context, text string) {
			// Programs that read these messages expect an address.
			g.conversion.log.Print(cmdutil.LogInfo, "[%s @ %p] %s", c.Name, c, text)
		},
	}
	if g.simple {
		o := &g.outputs[0].options
		g.graph.ScaleOptions, g.graph.ResampleOptions = o.scale, o.resample
	}
	inputs, outputs, err := g.graph.Parse(g.text)
	if err != nil {
		return err
	}
	for i, pad := range inputs {
		if err := g.inputs[i].connect(g.graph, pad); err != nil {
			return err
		}
	}
	for i, pad := range outputs {
		if err := g.outputs[i].connect(g.graph, pad); err != nil {
			return err
		}
	}
	if err := g.graph.Configure(); err != nil {
		return err
	}
	for _, out := range g.outputs {
		out.properties, out.configured = out.sink.Properties(), true
		// The first frame can change these values. They are for an output without frames.
		out.setTentative(out.properties)
	}
	for _, in := range g.inputs {
		for i, frame := range in.queue {
			if err := in.source.Write(frame); err != nil && err != io.EOF {
				in.queue = in.queue[i+1:]
				return err
			}
		}
		in.queue = nil
	}
	ended := false
	for _, in := range g.inputs {
		if in.ended || in.closed {
			in.source.Finish(avutil.NoTimestamp)
			ended = true
		}
	}
	if ended {
		// The end goes through the graph immediately.
		if err := g.graph.RequestOldest(); err != nil && err != avfilter.ErrAgain && err != io.EOF {
			return err
		}
	}
	return nil
}

// live implements [frameReceiver].
func (in *graphInput) live() bool { return !in.closed && !in.ended && !in.finished && !in.graph.done }

// changed tells if a frame has a different format than the frames before it.
//
// Parameters:
//   - frame: the frame.
func (in *graphInput) changed(frame *avutil.Frame) bool {
	p := &in.properties
	switch {
	case !in.known:
		return true
	case in.kind == avcodec.Audio:
		return p.SampleFormat != frame.SampleFormat || p.SampleRate != frame.SampleRate || p.Layout != frame.Layout ||
			!slices.Equal(p.SideData, graphData(frame))
	}
	return p.PixelFormat != frame.PixelFormat || p.Pool != frame.Pool() || p.Width != frame.Width || p.Height != frame.Height || p.Color != graphColor(frame.Color) ||
		in.rotation != in.rotation.after(frame)
}

// graphData returns the information of a frame that the filters use for their configuration.
//
// Parameters:
//   - frame: the frame.
func graphData(frame *avutil.Frame) (list avutil.FrameDataList) {
	for _, d := range frame.SideData {
		switch d.(type) {
		case avutil.DownmixInfo, avutil.DownmixMatrix:
			list = append(list, d)
		}
	}
	return list
}

// graphColor returns the part of the color properties that a filter graph uses.
//
// Parameters:
//   - c: the color properties of a frame.
func graphColor(c avutil.Color) avutil.Color {
	c.Primaries, c.Transfer = 0, 0
	return c
}

// setProperties gets the format of the input from a frame.
//
// Parameters:
//   - frame: the frame.
//   - base: the time base of the frame.
func (in *graphInput) setProperties(frame *avutil.Frame, base avutil.Rational) {
	in.known = true
	if in.from != nil && in.rate.Num == 0 {
		in.rate = in.from.frameTiming.rate
		in.constantRate = in.rate.Num > 0
	}
	if in.kind == avcodec.Audio {
		base = avutil.Rational{Num: 1, Den: frame.SampleRate}
	} else if in.constantRate {
		base = in.rate.Inverse()
	}
	in.rotation = in.rotation.after(frame)
	in.properties.Pool.Release()
	in.properties = avfilter.Properties{
		Pool: frame.Pool().Retain(),
		Type: in.kind, TimeBase: base,
		PixelFormat: frame.PixelFormat, Width: frame.Width, Height: frame.Height, SampleAspect: frame.SampleAspect,
		FrameRate: in.rate, Color: graphColor(frame.Color),
		SampleFormat: frame.SampleFormat, SampleRate: frame.SampleRate, Layout: frame.Layout,
		SideData: graphData(frame),
	}
}

// receive implements [frameReceiver].
func (in *graphInput) receive(frame *avutil.Frame, base avutil.Rational) error {
	err := in.send(frame, base)
	if err == io.EOF {
		in.closed = true
		err = nil
	}
	if err != nil {
		return fmt.Errorf("filter graph %d: %w", in.graph.index, err)
	}
	return in.graph.read()
}

// send puts a frame in the graph. The graph gets a new configuration if it is necessary.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
//   - base: the time base of the frame.
//
// The error is io.EOF if the graph needs no more frames from this input.
func (in *graphInput) send(frame *avutil.Frame, base avutil.Rational) error {
	g := in.graph
	changed := in.changed(frame)
	if g.graph != nil {
		if changed && in.dropChanged {
			frame.Release()
			return nil
		}
		changed = changed && in.reconfigure
	}
	if changed {
		in.setProperties(frame, base)
	}
	if len(frame.SideData) > 0 && in.rotates() {
		frame.SideData = avutil.RemoveFrameData[avcodec.FrameDisplayMatrix](frame.SideData)
	}
	if changed || g.graph == nil {
		if !g.allKnown() {
			in.queue = append(in.queue, frame)
			return nil
		}
		if g.graph != nil {
			// Get the frames with the old format.
			if err := g.read(); err != nil || g.done {
				frame.Release()
				return err
			}
			g.conversion.log.Print(cmdutil.LogInfo, "Reconfiguring filter graph because %s parameters changed", in.kind)
		}
		if err := g.configure(); err != nil {
			frame.Release()
			return err
		}
	}
	frame.PTS = avutil.RescaleTime(frame.PTS, base, in.properties.TimeBase)
	frame.Duration = avutil.RescaleTime(frame.Duration, base, in.properties.TimeBase)
	return in.pass(frame)
}

// pass gives a frame to the filters. If the graph has no configuration yet, the frame waits.
//
// Parameters:
//   - frame: the frame. It belongs to the function. Its times are in the time base of the input.
func (in *graphInput) pass(frame *avutil.Frame) error {
	if in.graph.graph == nil {
		in.queue = append(in.queue, frame)
		return nil
	}
	if err := in.source.Write(frame); err != nil {
		return err
	}
	return in.graph.graph.Run()
}

// end implements [frameReceiver].
func (in *graphInput) end(t instant) error {
	pts := t.in(in.properties.TimeBase)
	if pts == avutil.NoTimestamp {
		pts = 0
	}
	return in.endAt(pts)
}

// endAt tells the graph that the input has no more frames.
//
// Parameters:
//   - pts: the time of the end in the time base of the input. If it is avutil.NoTimestamp, the last frame gives the time.
func (in *graphInput) endAt(pts int64) error {
	if in.ended {
		return nil
	}
	g := in.graph
	in.ended = true
	if g.graph != nil {
		in.source.Finish(pts)
		if err := g.graph.Run(); err != nil && err != io.EOF {
			return err
		}
	} else if !in.known {
		// The input had no frames, thus the parameters of the stream give the format.
		if in.stream == nil {
			return fmt.Errorf("cannot determine format of input %s after EOF", in.name)
		}
		p := in.stream.decoder.codec.Parameters()
		in.setProperties(&avutil.Frame{
			PixelFormat: p.PixelFormat, Width: p.Width, Height: p.Height, SampleAspect: p.SampleAspect, Color: p.Color,
			SampleFormat: p.SampleFormat, SampleRate: p.SampleRate, Layout: p.Layout,
		}, in.stream.TimeBase)
		if g.allKnown() {
			if err := g.configure(); err != nil {
				return err
			}
		}
	}
	if err := g.read(); err != nil {
		return err
	}
	return in.finish()
}

// initialize implements [graphReceiver]. As in FFmpeg, a graph cannot use the properties of a graph that had no frames.
func (in *graphInput) initialize(avfilter.Properties) error { return in.end(noInstant) }

// finish implements [graphReceiver].
//
// As in FFmpeg, a graph does not get the end of the frames from a different graph. When all inputs are at the end, the
// graph stops, although its filters can still have frames.
func (in *graphInput) finish() error {
	in.finished = true
	return in.graph.stopWithoutInput()
}

// stopWithoutInput completes the graph if it needs input and all inputs are at the end.
func (g *filterGraph) stopWithoutInput() error {
	if g.done || len(g.inputs) == 0 || g.next >= len(g.inputs) ||
		slices.ContainsFunc(g.inputs, func(in *graphInput) bool { return !in.finished }) {
		return nil
	}
	return g.complete()
}

// complete tells the receivers that the graph is at its end.
func (g *filterGraph) complete() error {
	if g.done {
		return nil
	}
	g.done = true
	if g.graph == nil {
		return nil
	}
	for _, out := range g.outputs {
		if !out.finished {
			if err := out.end(); err != nil {
				return err
			}
		}
	}
	return nil
}

// read gets the frames that the graph has, and finds the input that needs a frame.
func (g *filterGraph) read() error {
	if g.done {
		return nil
	}
	if g.graph == nil {
		if g.allKnown() {
			if err := g.configure(); err != nil {
				return fmt.Errorf("filter graph %d: %w", g.index, err)
			}
			return g.read()
		}
		g.next = max(0, slices.IndexFunc(g.inputs, func(in *graphInput) bool { return !in.known && !in.ended }))
		return nil
	}
	if !slices.ContainsFunc(g.outputs, func(out *graphOutput) bool { return !out.stopped }) {
		return g.complete()
	}
	for _, out := range g.outputs {
		if err := out.read(); err != nil {
			return err
		}
	}
	err := g.graph.RequestOldest()
	for _, in := range g.inputs {
		in.closed = in.closed || in.source.Closed()
	}
	switch err {
	case nil:
		g.next = len(g.inputs)
		return nil
	case io.EOF:
		return g.complete()
	case avfilter.ErrAgain:
		g.next = g.chooseInput()
		return nil
	}
	return fmt.Errorf("filter graph %d: %w", g.index, err)
}

// chooseInput returns the input that the filters asked for most often.
func (g *filterGraph) chooseInput() int {
	best, most := 0, -1
	for i, in := range g.inputs {
		if !in.ended && !in.closed && in.source.Requests() > most {
			best, most = i, in.source.Requests()
		}
	}
	return best
}

// read gets all frames that are ready at the output.
func (out *graphOutput) read() error {
	for {
		frame, err := out.sink.Poll()
		switch {
		case err == avfilter.ErrAgain || err == io.EOF && out.finished:
			return nil
		case err == io.EOF:
			return out.end()
		case err != nil:
			return err
		case out.finished:
			frame.Release()
			continue
		}
		if frame.RawBits != 0 && !out.graph.graph.KeepsSamples() {
			frame.RawBits = 0
		}
		p := out.sink.Properties()
		base := p.TimeBase
		if !out.locked {
			chosen := out.options.fixedBase
			switch out.options.encoderBase {
			case baseFilter:
				chosen = base
			case baseDemuxer:
				if chosen = out.graph.demuxerBase(); chosen.Num == 0 {
					return errors.New("the time base of the input file is not available for the encoder")
				}
			}
			if out.kind == avcodec.Audio {
				out.lockAudio(chosen, p)
			} else {
				out.lockVideo(chosen, p)
			}
		}
		if out.kind == avcodec.Video && frame.Duration == 0 && p.FrameRate.Num > 0 {
			frame.Duration = avutil.RescaleTime(1, p.FrameRate.Inverse(), base)
		}
		if err := out.sendFrame(frame, base); err != nil {
			return err
		}
	}
}

// demuxerBase returns the time base of the first input file of the graph, or zero.
func (g *filterGraph) demuxerBase() avutil.Rational {
	for _, in := range g.inputs {
		if in.stream != nil {
			return in.stream.TimeBase
		}
		if in.from != nil {
			return in.from.graph.demuxerBase()
		}
	}
	return avutil.Rational{}
}

// sendFrame gives a frame its time and sends it to the receiver.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
//   - base: the time base of the frame.
func (out *graphOutput) sendFrame(frame *avutil.Frame, base avutil.Rational) error {
	if out.kind == avcodec.Audio {
		out.setAudioTime(frame, base, orZero(out.options.start))
		return out.deliver(frame)
	}
	return out.synchronize(frame, base, orZero(out.options.start), out.deliver)
}

// deliver sends a frame to the receiver.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
func (out *graphOutput) deliver(frame *avutil.Frame) error {
	if out.finished {
		frame.Release()
		return nil
	}
	err := out.receiver.receive(frame, out.base)
	if err == errFinished {
		out.finished, out.stopped = true, true
		return nil
	}
	if err == nil {
		out.graph.gotFrame = true
	}
	return err
}

// end sends the last frames and tells the receiver that there are no more frames.
func (out *graphOutput) end() error {
	if out.kind == avcodec.Video && out.graph.gotFrame {
		if err := out.synchronize(nil, avutil.Rational{}, 0, out.deliver); err != nil {
			return err
		}
	}
	if out.finished {
		return nil
	}
	out.finished = true
	if !out.graph.gotFrame {
		out.graph.conversion.log.Print(cmdutil.LogWarning, "No filtered frames for output stream %s, trying to initialize anyway.", out.options.name)
		p := out.properties
		p.TimeBase, p.FrameRate = out.base, out.frameTiming.rate
		if err := out.receiver.initialize(p); err != nil && err != errFinished {
			return err
		}
	}
	if err := out.receiver.finish(); err != nil && err != errFinished {
		return err
	}
	return nil
}
