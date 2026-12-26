// common parts of filters that show sound as pictures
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

// Ported to Go from libavfilter/avf_avectorscope.c and libavfilter/avf_showvolume.c in FFmpeg 9.1.

// Package visual has the filters that show sound as pictures.
package visual

import (
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// painter makes the pictures of a filter.
type painter interface {
	// configure prepares the painter for the properties of the input. It can change the size of the pictures and
	// the number of samples for each picture.
	configure(s *screen, in *avfilter.Link) error
	// paint returns the picture for a part of the sound. The time of the picture is in the time base of the input. If
	// the result is nil, there is no picture for this part.
	paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error)
}

// finisher is a [painter] that has more to do at the end of the sound.
type finisher interface {
	// finish returns the last picture and the end time in the time base of the output. The picture can be nil.
	finish(s *screen) (*avutil.Frame, int64)
}

// pictureOutput sends pictures to the last output of a filter. The filters of this package embed it.
type pictureOutput struct {
	context       *avfilter.Context
	width, height int
	rate          avutil.Rational
	canvas        *avutil.Frame // The last picture of a filter that changes its pictures. It can be nil.
}

// screen is a filter that makes one picture for each part of the sound.
type screen struct {
	pictureOutput
	kind    *kind
	samples int // The number of samples for the next picture.
	painter
}

// Close implements [avfilter.Closer].
func (s *screen) Close() {
	if closer, ok := s.painter.(avfilter.Closer); ok {
		closer.Close()
	}
	s.pictureOutput.Close()
}

// kind describes a filter with the type [screen].
type kind struct {
	name, description string
	options           []string
	aliases           map[string]string
	size              [2]int // The default size. If it is zero, the painter sets the size.
	samples           []avutil.SampleFormat
	pixels            []avutil.PixelFormat // The default is RGBA.
	stereo            bool                 // The filter accepts stereo sound only.
	ownRate           bool                 // The painter sets the rate of the pictures. There is no option for it.
	make              func(o *avutil.Options) (painter, error)
}

// register adds filters to the list of filters.
//
// Parameters:
//   - kinds: the filters. They also get the options rate and size, if the painter does not have its own.
func register(kinds ...kind) {
	for _, k := range kinds {
		aliases, options := map[string]string{}, slices.Clone(k.options)
		if !k.ownRate {
			aliases["r"] = "rate"
			options = append(options, "rate")
		}
		if k.size != [2]int{} {
			aliases["s"] = "size"
			options = append(options, "size")
		}
		for short, long := range k.aliases {
			aliases[short] = long
		}
		avfilter.Register(&avfilter.Descriptor{
			Name: k.name, Description: k.description, Options: options, Aliases: aliases,
			Inputs: avfilter.AudioPads, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return newScreen(c, &k, o)
			},
		})
	}
}

// newScreen makes a filter.
//
// Parameters:
//   - c: the filter in the graph.
//   - k: the description of the filter.
//   - o: the options.
func newScreen(c *avfilter.Context, k *kind, o *avutil.Options) (*screen, error) {
	s := &screen{kind: k}
	s.context, s.rate = c, avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	if k.size != [2]int{} {
		size := avfilter.OptionSize(o, "size", k.size)
		s.width, s.height = size[0], size[1]
	}
	var err error
	s.painter, err = k.make(o)
	return s, err
}

// Negotiate implements [avfilter.Negotiator].
func (s *screen) Negotiate() error {
	sound := avfilter.AnyAudio()
	sound.SampleFormats = avfilter.NewList(s.kind.samples...)
	if s.kind.stereo {
		sound.Layouts = avfilter.NewList(avutil.Stereo)
	}
	s.context.Inputs[0].To = sound
	s.offer(s.kind.pixels...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *screen) ConfigureOutput(out *avfilter.Link) error {
	in := s.context.Inputs[0]
	s.samples = samplesOf(in, s.rate)
	if err := s.configure(s, in); err != nil {
		return err
	}
	s.describe(out)
	return nil
}

// samplesOf returns the number of samples in the time of one picture.
//
// Parameters:
//   - in: the input.
//   - rate: the number of pictures in one second.
func samplesOf(in *avfilter.Link, rate avutil.Rational) int {
	return int(max(1, avutil.Rescale(int64(in.SampleRate), int64(rate.Den), int64(rate.Num), avutil.RoundNearest)))
}

// Activate implements [avfilter.Activator].
func (s *screen) Activate() error {
	if s.context.StopIfClosed() {
		return nil
	}
	in, out := s.context.Inputs[0], s.context.Outputs[0]
	if sound := in.NextSamples(s.samples, s.samples); sound != nil {
		defer sound.Release()
		picture, err := s.paint(s, sound)
		if err != nil || picture == nil {
			return err
		}
		return s.send(picture)
	}
	if status, pts := in.Status(); status != nil {
		pts = avutil.RescaleTime(pts, in.TimeBase, out.TimeBase)
		if f, ok := s.painter.(finisher); ok {
			var picture *avutil.Frame
			if picture, pts = f.finish(s); picture != nil {
				if err := s.send(picture); err != nil {
					return err
				}
			}
		}
		out.Finish(status, pts)
		return nil
	}
	if in.QueuedSamples() >= s.samples {
		s.context.SetReady()
		return nil
	}
	return s.context.ForwardRequest()
}

// output returns the output for the pictures. If there is also an output for the sound, it is the first one.
func (p *pictureOutput) output() *avfilter.Link { return p.context.Outputs[len(p.context.Outputs)-1] }

// offer sets the pixel formats of the output.
//
// Parameters:
//   - pixels: the formats. If there are none, the format is RGBA.
func (p *pictureOutput) offer(pixels ...avutil.PixelFormat) {
	if len(pixels) == 0 {
		pixels = []avutil.PixelFormat{avutil.PixelFormatRGBA}
	}
	p.output().From = avfilter.AnyVideo()
	p.output().From.PixelFormats = avfilter.NewList(pixels...)
}

// describe sets the properties of the output.
//
// Parameters:
//   - out: the output.
func (p *pictureOutput) describe(out *avfilter.Link) {
	out.Width, out.Height = p.width, p.height
	out.SampleAspect = avutil.Rational{Num: 1, Den: 1}
	out.FrameRate, out.TimeBase = p.rate, p.rate.Inverse()
}

// send gives a picture to the output.
//
// Parameters:
//   - picture: the picture. Its time is in the time base of the input.
func (p *pictureOutput) send(picture *avutil.Frame) error {
	in, out := p.context.Inputs[0], p.output()
	picture.PTS, picture.Duration = avutil.RescaleTime(picture.PTS, in.TimeBase, out.TimeBase), 1
	return out.Push(picture)
}

// newPicture returns a picture with the value 0 in all bytes.
//
// Parameters:
//   - pts: the time in the time base of the input.
func (p *pictureOutput) newPicture(pts int64) (*avutil.Frame, error) {
	picture, err := p.output().NewVideoFrame()
	if err != nil {
		return nil, err
	}
	for _, plane := range picture.Data {
		clear(plane)
	}
	picture.PTS = pts
	return picture, nil
}

// draw changes the canvas and returns a copy of it.
//
// Parameters:
//   - pts: the time in the time base of the input.
//   - change: draws on the canvas. The first canvas has the value 0 in all bytes.
func (p *pictureOutput) draw(pts int64, change func(canvas *avutil.Frame)) (picture *avutil.Frame, err error) {
	if p.canvas == nil {
		if p.canvas, err = p.newPicture(pts); err != nil {
			return nil, err
		}
	}
	change(p.canvas)
	p.canvas.PTS = pts
	return p.canvas.Copy()
}

// Close implements [avfilter.Closer].
func (p *pictureOutput) Close() {
	if p.canvas != nil {
		p.canvas.Release()
	}
}

// row returns the bytes of one row of a packed picture with four bytes for each pixel.
//
// Parameters:
//   - picture: the picture.
//   - y: the row.
func row(picture *avutil.Frame, y int) []byte {
	return picture.Data[0][y*picture.Linesize[0]:][:picture.Width*4]
}

// channelColors returns the red, green, blue and alpha values for each channel.
//
// Parameters:
//   - text: the names of the colors with spaces or "|" between them. The last color is also the color of the remaining
//     channels.
//   - channels: the number of channels.
func channelColors(text string, channels int) [][4]uint8 {
	names := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '|' })
	colors := make([][4]uint8, channels)
	color := [4]uint8{255, 255, 255, 255}
	for c := range colors {
		if c < len(names) {
			if parsed, err := avutil.ParseColor(names[c]); err == nil {
				color = parsed
			}
		}
		colors[c] = color
	}
	return colors
}

// defaultColors has the default colors of the channels.
const defaultColors = "red|green|blue|yellow|orange|lime|pink|magenta|brown"
