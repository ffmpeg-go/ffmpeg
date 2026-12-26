// filters that show the waves of sound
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

// Ported to Go from libavfilter/avf_showwaves.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

// waveOptions has the options of the two filters.
var waveOptions = []string{"split_channels", "colors", "scale", "draw"}

func init() {
	register(kind{
		name: "showwaves", description: "Convert input audio to a video output.",
		options: append([]string{"mode", "n"}, waveOptions...), size: [2]int{600, 240},
		samples: []avutil.SampleFormat{avutil.SampleS16}, pixels: wavePixels,
		make: func(o *avutil.Options) (painter, error) {
			return &waveHistory{
				wavePen: newWavePen(o, avutil.Choice(o, "mode", wavePoint, waveShapeNames)),
				ratio:   avutil.Option(o, "n", avutil.Rational{}, avutil.ParseRational),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "showwavespic", Description: "Convert input audio to a video output single picture.",
		Options: append([]string{"size", "filter"}, waveOptions...), Aliases: map[string]string{"s": "size"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := avfilter.OptionSize(o, "size", [2]int{600, 240})
			return &waveSummary{
				pictureOutput: pictureOutput{context: c, width: size[0], height: size[1], rate: avutil.Rational{Num: 1, Den: 1}},
				wavePen:       newWavePen(o, waveCentered),
				peak:          o.NamedInt("filter", 0, 0, 1, map[string]int{"average": 0, "peak": 1}) == 1,
			}, nil
		},
	})
}

// wavePixels has the pixel formats of the two filters.
var wavePixels = []avutil.PixelFormat{avutil.PixelFormatRGBA, avutil.PixelFormatGRAY8}

// waveShape is a method to show a sample.
type waveShape int

const (
	wavePoint     waveShape = iota
	waveLine                // A line from the center to the sample.
	waveConnected           // A line from the last sample to this sample.
	waveCentered            // A line with its center in the center of the picture.
)

// waveShapeNames has the names that the option mode accepts.
var waveShapeNames = map[string]waveShape{"point": wavePoint, "line": waveLine, "p2p": waveConnected, "cline": waveCentered}

// waveCurves has the functions that change the absolute value of a sample.
var waveCurves = [...]func(v float64) float64{
	nil, // The linear curve uses integers.
	func(v float64) float64 { return libm.Log10(1 + v) },
	math.Sqrt,
	math.Cbrt,
}

// wavePen draws samples. It collects the samples of one column and then writes the column to the picture.
type wavePen struct {
	shape  waveShape
	curve  int
	split  bool // Each channel has its own part of the picture.
	full   bool // The last sample replaces the others. If it is false, the colors of all samples are added.
	colors string

	gray        bool
	part        int     // The height for one channel.
	rows        []int16 // The row or the length for each sample, with the sample as an unsigned number for the index.
	channelPens []channelPen
	// steps has the change of the sum of colors at each row. Thus one sample changes only two values, although a line
	// has many pixels. Each color component has 16 bits.
	steps  []uint64
	pixels []uint32 // The column if full is true.
	low    int      // The first row that is not empty.
	high   int      // The row after the last one that is not empty.
}

// channelPen is the state for one channel.
type channelPen struct {
	top      int    // The first row of its part of the picture.
	previous int    // The row of the last sample, or 0.
	color    uint32 // The four bytes of a pixel.
	sum      uint64 // The color with 16 bits for each component.
}

// newWavePen reads the options that the two filters have.
//
// Parameters:
//   - o: the options.
//   - shape: the method to show a sample.
func newWavePen(o *avutil.Options, shape waveShape) *wavePen {
	return &wavePen{
		shape: shape, split: o.Bool("split_channels", false),
		colors: o.String("colors", "red|green|blue|yellow|orange|lime|pink|magenta|brown"),
		curve:  o.NamedInt("scale", 0, 0, 3, map[string]int{"lin": 0, "log": 1, "sqrt": 2, "cbrt": 3}),
		full:   o.NamedInt("draw", 0, 0, 1, map[string]int{"scale": 0, "full": 1}) == 1,
	}
}

// prepare calculates the tables.
//
// Parameters:
//   - channels: the number of channels.
//   - height: the height of the picture.
//   - gray: the picture has no colors.
//   - samples: the number of samples in one column.
func (p *wavePen) prepare(channels, height int, gray bool, samples avutil.Rational) {
	p.gray, p.part = gray, height
	overlap := channels
	if p.split {
		p.part, overlap = height/channels, 1
	}
	strength := uint8(255)
	if !p.full {
		strength = uint8(samples.Den * 255 / (overlap * samples.Num))
	}
	p.channelPens = make([]channelPen, channels)
	names := strings.FieldsFunc(p.colors, func(r rune) bool { return r == ' ' || r == '|' })
	color := [4]uint8{255, 255, 255, 255}
	for c := range p.channelPens {
		pen := &p.channelPens[c]
		if p.split {
			pen.top = c * p.part
		}
		if gray {
			pen.color, pen.sum = uint32(strength), uint64(strength)
			continue
		}
		if c < len(names) {
			if parsed, err := avutil.ParseColor(names[c]); err == nil {
				color = parsed
			}
		}
		for i, v := range color {
			v = uint8(float64(v) * float64(strength) / 255)
			pen.color |= uint32(v) << (8 * i)
			pen.sum |= uint64(v) << (16 * i)
		}
	}
	p.steps, p.pixels = make([]uint64, height+1), make([]uint32, height)
	p.low = height
	p.rows = waveRows(waveCurves[p.curve], p.part, p.shape == waveCentered)
}

// waveRows returns the row for each sample.
//
// Parameters:
//   - curve: changes the absolute values. It is nil for the linear curve.
//   - height: the height for one channel.
//   - centered: the result is the length of a line, not a row.
func waveRows(curve func(float64) float64, height int, centered bool) []int16 {
	rows := make([]int16, 1<<16)
	center := height / 2
	reach := center
	if centered {
		reach = height
	}
	for size := range 1<<15 + 1 {
		// The linear curve rounds the length, but the others round the row.
		length := float64(avutil.Rescale(int64(size), int64(reach), math.MaxInt16, avutil.RoundNearest))
		if curve != nil {
			length = curve(float64(size)) * float64(reach) / curve(math.MaxInt16)
		}
		if centered {
			rows[uint16(size)], rows[uint16(-size)] = int16(length), int16(length)
			continue
		}
		if size < 1<<15 {
			rows[size] = int16(float64(center) - length)
		}
		rows[uint16(-size)] = int16(float64(center) + length)
	}
	return rows
}

// add draws a sample in the present column.
//
// Parameters:
//   - channel: the channel.
//   - sample: the sample.
func (p *wavePen) add(channel int, sample int16) {
	pen := &p.channelPens[channel]
	h := int(p.rows[uint16(sample)])
	start, end := h, h+1
	switch p.shape {
	case waveLine:
		h = min(max(h, 0), p.part-1)
		start, end = min(p.part/2, h), max(p.part/2, h)
	case waveConnected:
		if previous := pen.previous; h < p.part && previous != 0 && h != previous {
			start, end = min(previous+1, h), max(previous, h+1)
		}
		pen.previous = h
	case waveCentered:
		start = max((p.part-h)/2, 0)
		end = start + h
	}
	end = min(end, p.part)
	if start >= end {
		return
	}
	start, end = start+pen.top, end+pen.top
	p.low, p.high = min(p.low, start), max(p.high, end)
	if p.full && !p.gray {
		for i := range p.pixels[start:end] {
			p.pixels[start+i] = pen.color
		}
		return
	}
	p.steps[start] += pen.sum
	p.steps[end] -= pen.sum
}

// finish writes the present column to the picture and starts a new column. It does not write pixels with the value 0,
// because the bytes of a new picture have this value.
//
// Parameters:
//   - picture: the picture.
//   - column: the index of the column.
func (p *wavePen) finish(picture *avutil.Frame, column int) {
	if p.low >= p.high {
		return
	}
	data, stride := picture.Data[0], picture.Linesize[0]
	if p.full && !p.gray {
		pixels := p.pixels[p.low:p.high]
		for i, pixel := range pixels {
			if pixel != 0 {
				binary.LittleEndian.PutUint32(data[(p.low+i)*stride+column*4:], pixel)
			}
		}
		clear(pixels)
	} else {
		steps := p.steps[p.low : p.high+1]
		sum := uint64(0)
		for i, step := range steps {
			if sum += step; sum == 0 {
				continue
			}
			if p.gray {
				data[(p.low+i)*stride+column] = byte(sum)
				continue
			}
			even := sum & 0x00FF00FF00FF00FF
			even |= even >> 8
			binary.LittleEndian.PutUint32(data[(p.low+i)*stride+column*4:], uint32(even&0xFFFF|even>>16&0xFFFF0000))
		}
		clear(steps)
	}
	p.low, p.high = len(p.pixels), 0
}

// restart forgets the last samples of the channels.
func (p *wavePen) restart() {
	for c := range p.channelPens {
		p.channelPens[c].previous = 0
	}
}

// waveHistory is the painter of showwaves. Each picture shows the last samples.
type waveHistory struct {
	*wavePen
	ratio      avutil.Rational // The number of samples in one column.
	remainder  int64           // The difference between the ideal number of samples and the used number, with the denominator of ratio.
	history    []int16         // A ring with the last samples of all channels.
	position   int             // The position of the oldest sample in the ring.
	columnSize int             // The number of samples in a column.
	columnFill int             // The number of samples in the present column.
}

// configure implements [painter].
func (w *waveHistory) configure(s *screen, in *avfilter.Link) error {
	channels := in.Layout.Channels
	width := avutil.Rational{Num: in.SampleRate, Den: s.width}
	if w.ratio.Num == 0 {
		w.ratio = width.Mul(s.rate.Inverse())
	} else {
		s.rate = width.Mul(w.ratio.Inverse())
	}
	size := avutil.Rescale(int64(s.width*channels*2), int64(w.ratio.Num), int64(w.ratio.Den), avutil.RoundNearest)
	if size <= 0 || size > math.MaxInt32 {
		return errors.New("the number of samples in one point is not correct")
	}
	w.history = make([]int16, size)
	w.columnSize = (w.ratio.Num + w.ratio.Den - 1) / w.ratio.Den
	w.prepare(channels, s.height, s.output().PixelFormat == avutil.PixelFormatGRAY8, w.ratio)
	w.schedule(s)
	return nil
}

// schedule calculates the number of samples for the next picture.
//
// Parameters:
//   - s: the filter.
func (w *waveHistory) schedule(s *screen) {
	den := int64(w.ratio.Den)
	w.remainder += int64(s.width) * int64(w.ratio.Num)
	samples := max((w.remainder+den/2)/den, 1)
	w.remainder -= samples * den
	s.samples = int(samples)
}

// remember adds samples to the ring.
//
// Parameters:
//   - samples: the samples of all channels.
func (w *waveHistory) remember(samples []int16) {
	if extra := len(samples) - len(w.history); extra > 0 {
		w.position = (w.position + extra) % len(w.history)
		samples = samples[extra:]
	}
	n := copy(w.history[w.position:], samples)
	copy(w.history, samples[n:])
	if w.position += len(samples); w.position >= len(w.history) {
		w.position -= len(w.history)
	}
}

// paint implements [painter].
func (w *waveHistory) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	picture, err := s.newPicture(sound.PTS)
	if err != nil {
		return nil, err
	}
	channels := len(w.channelPens)
	w.remember(avutil.View[int16](sound.Data[0])[:sound.Samples*channels])
	i, column, position := 0, 0, w.position
	for ; i < len(w.history) && column < s.width; i++ {
		for c := range channels {
			w.add(c, w.history[position])
			if position++; position == len(w.history) {
				position = 0
			}
		}
		if w.columnFill++; w.columnFill >= w.columnSize {
			w.columnFill = 0
			w.finish(picture, column)
			column++
		}
	}
	if column < s.width {
		w.finish(picture, column)
		i++
	}
	w.restart()
	// FFmpeg uses the number of values, not of samples, for this time.
	picture.PTS += int64(len(w.history) - i)
	w.schedule(s)
	return picture, nil
}

// waveSummary is the filter showwavespic. It makes one picture for the complete sound.
type waveSummary struct {
	pictureOutput
	*wavePen
	peak   bool // Use the largest sample. If it is false, use the average.
	sounds []*avutil.Frame
	total  int
}

// Negotiate implements [avfilter.Negotiator].
func (w *waveSummary) Negotiate() error {
	w.context.Inputs[0].To = avfilter.AnyAudio()
	w.context.Inputs[0].To.SampleFormats = avfilter.NewList(avutil.SampleS16)
	w.offer(wavePixels...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (w *waveSummary) ConfigureOutput(out *avfilter.Link) error {
	w.describe(out)
	w.prepare(w.context.Inputs[0].Layout.Channels, w.height, out.PixelFormat == avutil.PixelFormatGRAY8, w.rate)
	return nil
}

// Activate implements [avfilter.Activator].
func (w *waveSummary) Activate() error {
	if w.context.StopIfClosed() {
		return nil
	}
	in, out := w.context.Inputs[0], w.context.Outputs[0]
	for sound := in.Next(); sound != nil; sound = in.Next() {
		w.sounds = append(w.sounds, sound)
		w.total += sound.Samples
	}
	status, _ := in.Status()
	if status == nil {
		return w.context.ForwardRequest()
	}
	if status == io.EOF && len(w.sounds) > 0 {
		picture, err := w.summarize()
		if err != nil {
			return err
		}
		if err := w.send(picture); err != nil {
			return err
		}
	}
	out.Finish(status, 1)
	return nil
}

// summarize returns the picture for all sound that the filter keeps.
func (w *waveSummary) summarize() (*avutil.Frame, error) {
	size := w.total / w.width
	if size == 0 {
		return nil, errors.New("there are too few samples")
	}
	picture, err := w.newPicture(0)
	if err != nil {
		return nil, err
	}
	levels := make([]int64, len(w.channelPens))
	column, left := 0, size
	for _, sound := range w.sounds {
		samples := avutil.View[int16](sound.Data[0])[:sound.Samples*len(levels)]
		for len(samples) > 0 {
			if column == w.width-1 && left == size {
				size += w.total % w.width // The last column has the remaining samples.
				left = size
			}
			n := min(left, len(samples)/len(levels))
			w.measure(levels, samples[:n*len(levels)])
			samples = samples[n*len(levels):]
			if left -= n; left > 0 {
				continue
			}
			for c, level := range levels {
				if !w.peak {
					level /= int64(size)
				}
				w.add(c, int16(level))
			}
			clear(levels)
			w.finish(picture, column)
			column++
			left = size
		}
	}
	return picture, nil
}

// measure updates the levels of the channels.
//
// Parameters:
//   - levels: the sum or the maximum of the absolute values for each channel.
//   - samples: the samples of all channels.
func (w *waveSummary) measure(levels []int64, samples []int16) {
	for c := range levels {
		level := levels[c]
		for i := c; i < len(samples); i += len(levels) {
			v := int64(samples[i])
			v = max(v, -v)
			if w.peak {
				level = max(level, v)
			} else {
				level += v
			}
		}
		levels[c] = level
	}
}

// Close implements [avfilter.Closer].
func (w *waveSummary) Close() {
	for _, sound := range w.sounds {
		sound.Release()
	}
}
