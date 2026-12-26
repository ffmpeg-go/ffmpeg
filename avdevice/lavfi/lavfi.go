// Input device that runs a filter graph
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavdevice/lavfi.c in FFmpeg 9.1.

// Package lavfi contains the demuxer that gets its streams from a filter graph. The address of the input is the
// description of the graph, such as "testsrc=duration=1" or "sine[out0];testsrc[out1]". The label "out0+subcc" also gives the
// closed captions in the pictures as a subtitle stream.
package lavfi

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "lavfi", LongName: "Libavfilter virtual input device", Options: []string{"graph", "graph_file"},
		},
		NoFile: true, Open: open,
	})
}

// codecs gives the PCM codec for each sample format that the demuxer supports.
var codecs = map[avutil.SampleFormat]avcodec.ID{
	avutil.SampleU8: avcodec.PCMU8, avutil.SampleS16: avcodec.PCMS16LE, avutil.SampleS32: avcodec.PCMS32LE,
	avutil.SampleFloat: avcodec.PCMF32LE, avutil.SampleDouble: avcodec.PCMF64LE,
}

// demuxer runs the graph. Each output of the graph is a stream.
type demuxer struct {
	graph    avfilter.Graph
	streams  []output // The streams in the order of their numbers.
	encoders []avcodec.Encoder
	captions avcodec.Packet // The captions of the last picture. The next call returns them.
}

// output is one output of the graph.
type output struct {
	sink     *avfilter.Sink
	next     *avutil.Frame // The next frame, or nil if it is not known.
	end      bool
	captions *avformat.Stream // The stream for the captions in the pictures, or nil.
}

// open makes the graph.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	text, file := options.String("graph", ""), options.String("graph_file", "")
	switch {
	case text != "" && file != "":
		return nil, errors.New("only one of the options graph and graph_file is possible")
	case file != "":
		resource, err := avformat.OpenResource(file, false)
		if err != nil {
			return nil, err
		}
		contents, err := io.ReadAll(resource)
		if err := errors.Join(err, resource.Close()); err != nil {
			return nil, err
		}
		text = string(contents)
	case text == "":
		text = in.Address
	}
	d := &demuxer{}
	d.graph.Log = func(c *avfilter.Context, text string) { in.Warn(fmt.Sprintf("[%s @ %p] %s", c.Name, c, text)) }
	if err := d.configure(in, text); err != nil {
		d.graph.Close()
		return nil, err
	}
	return d, nil
}

// configure prepares the graph and adds the streams to the input.
//
// Parameters:
//   - in: the input.
//   - text: the description of the graph.
func (d *demuxer) configure(in *avformat.Input, text string) error {
	inputs, outputs, err := d.graph.Parse(text)
	if err != nil {
		return err
	}
	if len(inputs) > 0 {
		return errors.New("open inputs in the filtergraph are not acceptable")
	}
	d.streams = make([]output, len(outputs))
	withCaptions := make([]bool, len(outputs))
	for i, pad := range outputs {
		label := pad.Label
		if label == "" && i == len(outputs)-1 {
			label = "out"
		}
		name, hasCaptions := strings.CutSuffix(label, "+subcc")
		index, err := streamIndex(name, len(outputs))
		if err != nil {
			return err
		}
		if d.streams[index].sink != nil {
			return fmt.Errorf("an output with stream index %d was already specified", index)
		}
		kind := pad.Type(false)
		var formats avfilter.Formats
		if kind == avutil.MediaAudio {
			formats.SampleFormats = avfilter.NewList(avutil.SampleU8, avutil.SampleS16, avutil.SampleS32, avutil.SampleFloat, avutil.SampleDouble)
		}
		sink, err := d.graph.AddSink(label, kind, formats)
		if err != nil {
			return err
		}
		if err := avfilter.Connect(pad.Filter, pad.Index, sink.Context(), 0); err != nil {
			return err
		}
		d.streams[index].sink, withCaptions[index] = sink, hasCaptions
	}
	if err := d.graph.Configure(); err != nil {
		return err
	}
	for i := range d.streams {
		if err := d.addStream(in, d.streams[i].sink.Properties()); err != nil {
			return err
		}
	}
	for i := range d.streams {
		if withCaptions[i] {
			d.streams[i].captions = in.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: "eia_608"}, in.Streams[i].TimeBase)
		}
	}
	return nil
}

// streamIndex gets the number of a stream from the label of an output, such as "out1".
//
// Parameters:
//   - label: the label.
//   - count: the number of outputs.
func streamIndex(label string, count int) (int, error) {
	digits, found := strings.CutPrefix(label, "out")
	if !found {
		return 0, fmt.Errorf("invalid outpad name '%s'; the names must be out0, out1 and so on", label)
	}
	if digits == "" {
		return 0, nil
	}
	index, err := strconv.Atoi(digits)
	if err != nil || index < 0 || index >= count {
		return 0, fmt.Errorf("invalid index in output '%s'; it must be less than %d", label, count)
	}
	return index, nil
}

// addStream adds a stream for an output of the graph.
//
// Parameters:
//   - in: the input.
//   - p: the format of the frames.
func (d *demuxer) addStream(in *avformat.Input, p avfilter.Properties) error {
	stream := avcodec.Parameters{
		Type: p.Type, ID: avcodec.WrappedFrame,
		PixelFormat: p.PixelFormat, Width: p.Width, Height: p.Height, SampleAspect: p.SampleAspect,
		SampleFormat: p.SampleFormat, SampleRate: p.SampleRate, Layout: p.Layout,
	}
	if p.Type == avutil.MediaAudio {
		stream.ID = codecs[p.SampleFormat]
	}
	descriptor, err := avcodec.FindEncoder(stream.ID)
	if err != nil {
		return err
	}
	encoder, err := descriptor.New(&stream, nil)
	if err != nil {
		return err
	}
	d.encoders = append(d.encoders, encoder)
	added := in.AddStream(*encoder.Parameters(), p.TimeBase)
	added.AverageRate, added.BaseRate, added.Aspect = p.FrameRate, p.FrameRate, p.SampleAspect
	return nil
}

// ReadPacket gets the frame with the smallest time, or the captions of the last frame.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if len(d.captions.Data) > 0 {
		*p = *d.captions.Take()
		return nil
	}
	first := -1
	var firstTime int64
	for i := range d.streams {
		s := &d.streams[i]
		if s.next == nil && !s.end {
			var err error
			if s.next, err = s.sink.Read(); err == io.EOF {
				s.end = true
			} else if err != nil {
				return err
			}
		}
		if s.next == nil {
			continue
		}
		time := avutil.RescaleTime(s.next.PTS, s.sink.Properties().TimeBase, avutil.Microseconds)
		if first < 0 || time < firstTime {
			first, firstTime = i, time
		}
	}
	if first < 0 {
		return io.EOF
	}
	frame := d.streams[first].next
	d.streams[first].next = nil
	defer frame.Release()
	if stream := d.streams[first].captions; stream != nil {
		if data, ok := avutil.FindFrameData[avcodec.FrameCaptions](frame.SideData); ok {
			d.captions = avcodec.Packet{Data: []byte(data.Data), Stream: stream.Index, PTS: frame.PTS, DTS: avutil.NoTimestamp, Position: -1}
		}
	}
	frame.Duration = 0 // As in FFmpeg, the frame rate of the stream gives the duration.
	return d.encoders[first].Encode(frame, func(encoded *avcodec.Packet) error {
		*p = *encoded.Take()
		p.Stream, p.Position = first, -1
		if d.streams[first].sink.Properties().Type == avutil.MediaVideo {
			p.Key = false // FFmpeg does not mark these packets. A copy of the stream thus has no packets.
		}
		return nil
	})
}

// Close releases the graph.
func (d *demuxer) Close() error {
	for _, s := range d.streams {
		if s.next != nil {
			s.next.Release()
		}
	}
	d.graph.Close()
	return nil
}
