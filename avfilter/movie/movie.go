// filters that read media files
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2008 Victor Paesa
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

// Ported to Go from libavfilter/src_movie.c in FFmpeg 9.1.

// Package movie contains the filters that open media files and give the decoded frames to a filter graph.
package movie

import (
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// typedStream is the text that selects a stream by its type and its index.
var typedStream = regexp.MustCompile(`^d([av])(-?[0-9]+)?$`)

func init() {
	for _, v := range []struct {
		name, description string
		usual             string // The start of the stream specifier if the user gives none.
	}{
		{"movie", "Read from a movie source.", "dv"}, {"amovie", "Read audio from a movie source.", "da"},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description,
			Options: []string{"filename", "format_name", "stream_index", "seek_point", "streams", "loop", "discontinuity", "dec_threads", "format_opts"},
			Aliases: map[string]string{"f": "format_name", "si": "stream_index", "sp": "seek_point", "s": "streams"},
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return newSource(c, o, v.usual)
			},
		})
	}
}

// source reads a file. Each output has the frames of one stream.
type source struct {
	context       *avfilter.Context
	file          *avformat.Input
	outputs       []*output
	start         int64 // The first time to read in microseconds, from the start of the file.
	loops         int   // The number of times to read the file. Zero has no limit.
	discontinuity int64 // The largest permitted time between two frames in microseconds. Zero permits all times.
	offset        int64 // The correction of the times in microseconds, after a discontinuity.
	end           bool  // The file has no more packets.
}

// output is one output of the filter.
type output struct {
	link    *avfilter.Link
	stream  *avformat.Stream
	decoder avcodec.Decoder
	last    int64 // The time of the last frame.
}

// newSource opens the file and makes one output for each selected stream.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - usual: the stream specifier without the index, if the user does not select streams.
func newSource(c *avfilter.Context, o *avutil.Options, usual string) (avfilter.Filter, error) {
	s := &source{
		context: c, start: int64(float64(o.Float("seek_point", 0, 0, math.MaxInt64/1000000)*1000000) + 0.5),
		loops: o.Int("loop", 1, 0, math.MaxInt32), discontinuity: o.Duration("discontinuity", 0),
	}
	name, formatName, private := o.String("filename", ""), o.String("format_name", ""), o.String("format_opts", "")
	usual += strconv.Itoa(o.Int("stream_index", -1, -1, math.MaxInt32))
	names := strings.Split(o.String("streams", usual), "+")
	o.Int("dec_threads", 0, 0, math.MaxInt32) // The decoders have no threads.
	if err := o.Err(); err != nil {
		return nil, err
	}
	switch {
	case name == "":
		return nil, errors.New("the name of the file is missing")
	case s.loops != 1 && len(names) > 1:
		return nil, fmt.Errorf("%w: a loop with several streams", avutil.ErrUnsupported)
	}
	if err := s.open(name, formatName, private); err != nil {
		return nil, err
	}
	for _, stream := range s.file.Streams {
		stream.Discard = avcodec.DiscardAll
	}
	var pads []avfilter.Pad
	for i, text := range names {
		stream, err := s.findStream(text)
		if err == nil {
			err = s.addOutput(stream)
		}
		if err != nil {
			s.Close()
			return nil, err
		}
		pads = append(pads, avfilter.Pad{Name: "out" + strconv.Itoa(i), Type: stream.Type})
	}
	c.SetOutputs(pads)
	return s, nil
}

// open opens the file and goes to the start time.
//
// Parameters:
//   - name: the address of the file.
//   - format: the name of the format, or an empty text.
//   - private: the options of the format, such as "a=1:b=2".
func (s *source) open(name, format, private string) error {
	pairs, err := avutil.ParsePairs(private, "=", ":")
	if err != nil {
		return err
	}
	options := avformat.InputOptions{Private: map[string]string{}, Warn: func(message string) { s.context.Log("%s", message) }}
	for _, pair := range pairs {
		options.Private[pair[0]] = pair[1]
	}
	if format != "" {
		if options.Format, err = avformat.DemuxerByName(format); err != nil {
			options.Format = nil // As in FFmpeg, the contents of the file then select the format.
		}
	}
	if s.file, err = avformat.OpenInput(name, options); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if s.start > 0 {
		if err := s.seek(); err != nil {
			s.file.Close()
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// seek goes to the start time.
func (s *source) seek() error {
	time := s.start
	if s.file.Start != avutil.NoTimestamp {
		time += s.file.Start
	}
	return s.file.Seek(nil, time, avformat.SeekBackward)
}

// findStream finds the stream for an output.
//
// Parameters:
//   - text: the stream specifier, or a text such as "dv" and "da1". This selects the best stream of a type, or the stream with
//     an index if it has the correct type.
func (s *source) findStream(text string) (*avformat.Stream, error) {
	if match := typedStream.FindStringSubmatch(text); match != nil {
		kind, index := avcodec.Video, -1
		if match[1] == "a" {
			kind = avcodec.Audio
		}
		if match[2] != "" {
			var err error
			if index, err = strconv.Atoi(match[2]); err != nil {
				return nil, err
			}
		}
		if stream := s.file.BestStream(kind, index); stream != nil {
			return stream, nil
		}
		return nil, fmt.Errorf("no %s stream with index '%d' found", kind, index)
	}
	specifier, rest, err := cmdutil.ParseSpecifier(text)
	if err != nil {
		return nil, err
	}
	if rest != "" {
		return nil, fmt.Errorf("invalid stream specifier %q", text)
	}
	for i, stream := range s.file.Streams {
		if stream.Discard != avcodec.DiscardAll || !specifier.Matches(&s.file.Contents, i) {
			continue
		}
		if stream.Type != avcodec.Video && stream.Type != avcodec.Audio {
			return nil, fmt.Errorf("%w: stream specifier %q selects a stream of the type %s", avutil.ErrUnsupported, text, stream.Type)
		}
		return stream, nil
	}
	return nil, fmt.Errorf("stream specifier %q does not match an unused stream", text)
}

// addOutput makes the decoder for a stream.
//
// Parameters:
//   - stream: the stream.
func (s *source) addOutput(stream *avformat.Stream) error {
	stream.Discard = avcodec.DiscardNone
	if stream.Type == avcodec.Audio && !stream.Layout.Known() {
		if usual := avutil.DefaultLayout(stream.Layout.Channels); usual.Known() {
			s.context.Log("Channel layout is not set in output stream %d, guessed channel layout is '%s'", len(s.outputs), usual)
			stream.Layout = usual
		}
	}
	out := &output{stream: stream}
	if err := out.openDecoder(); err != nil {
		return err
	}
	s.outputs = append(s.outputs, out)
	return nil
}

// openDecoder makes a new decoder without data from earlier packets.
func (o *output) openDecoder() error {
	avcodec.Close(o.decoder)
	descriptor, err := avcodec.FindDecoder(o.stream.ID)
	if err != nil {
		return err
	}
	parameters := o.stream.Parameters
	if o.decoder, err = avcodec.OpenDecoder(descriptor, &parameters, o.stream.TimeBase, avutil.NewOptions(nil)); err != nil {
		return fmt.Errorf("decoder %s: %w", descriptor.Name, err)
	}
	return nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *source) Negotiate() error {
	for i, o := range s.outputs {
		formats := &s.context.Outputs[i].From
		if o.stream.Type == avcodec.Video {
			formats.PixelFormats = avfilter.NewList(o.stream.PixelFormat)
			formats.Spaces = avfilter.NewList(o.stream.Color.Space)
			formats.Ranges = avfilter.NewList(o.stream.Color.Range)
			continue
		}
		formats.SampleFormats = avfilter.NewList(o.stream.SampleFormat)
		formats.Rates = avfilter.NewList(o.stream.SampleRate)
		formats.Layouts = avfilter.NewList(o.stream.Layout)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *source) ConfigureOutput(out *avfilter.Link) error {
	o := s.outputs[slices.Index(s.context.Outputs, out)]
	o.link, out.TimeBase = out, o.stream.TimeBase
	if o.stream.Type == avcodec.Video {
		out.Width, out.Height, out.FrameRate = o.stream.Width, o.stream.Height, o.stream.BaseRate
	}
	return nil
}

// Activate implements [avfilter.Activator]. It reads one packet.
func (s *source) Activate() error {
	if s.end || !slices.ContainsFunc(s.context.Outputs, (*avfilter.Link).Wanted) {
		return avfilter.ErrNotReady
	}
	var packet avcodec.Packet
	if err := s.file.ReadPacket(&packet); err != nil {
		return s.finish() // As in FFmpeg, an error in the file ends it.
	}
	defer packet.Release()
	for _, o := range s.outputs {
		if o.stream.Index == packet.Stream {
			if err := s.decode(o, &packet); err != nil {
				return err
			}
		}
	}
	s.context.SetReady()
	return nil
}

// decode sends the frames of a packet to an output.
//
// Parameters:
//   - o: the output.
//   - packet: the packet, or nil to get the frames that the decoder still has.
func (s *source) decode(o *output, packet *avcodec.Packet) error {
	return o.decoder.Decode(packet, func(frame *avutil.Frame) error {
		frame = frame.Take()
		if frame.Surface() == nil {
			frame.ApplyCrop(true)
		}
		s.correctTime(o, frame)
		if o.link.Closed() {
			frame.Release()
			return nil
		}
		return o.link.Push(frame)
	})
}

// correctTime removes a jump of the time, and moves all later frames.
//
// Parameters:
//   - o: the output.
//   - frame: the frame.
func (s *source) correctTime(o *output, frame *avutil.Frame) {
	if frame.PTS == avutil.NoTimestamp {
		return
	}
	base := o.stream.TimeBase
	frame.PTS += avutil.RescaleTimeRounded(s.offset, avutil.Microseconds, base, avutil.RoundUp)
	if limit := avutil.RescaleTime(s.discontinuity, avutil.Microseconds, base); limit != 0 {
		if difference := frame.PTS - o.last; difference < 0 || difference > limit {
			s.offset += avutil.RescaleTimeRounded(-difference, base, avutil.Microseconds, avutil.RoundUp)
			frame.PTS -= difference
		}
	}
	o.last = frame.PTS
}

// finish gets the last frames from the decoders. Then it goes to the start of the file, or it ends the outputs.
func (s *source) finish() error {
	for _, o := range s.outputs {
		if err := s.decode(o, nil); err != nil {
			s.context.Log("%v", err)
		}
	}
	if s.loops != 1 {
		if err := s.seek(); err != nil {
			return fmt.Errorf("the file cannot start again: %w", err)
		}
		s.loops = max(s.loops-1, 0)
		s.context.SetReady()
		return s.outputs[0].openDecoder() // A loop has only one stream.
	}
	s.end = true
	for _, o := range s.outputs {
		o.link.Finish(io.EOF, o.last)
	}
	return nil
}

// Close implements [avfilter.Closer].
func (s *source) Close() {
	for _, o := range s.outputs {
		avcodec.Close(o.decoder)
	}
	s.file.Close()
}
