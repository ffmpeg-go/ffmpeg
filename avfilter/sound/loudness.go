// Filter that measures the loudness of sound
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavfilter/f_ebur128.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/ebur128"
	"github.com/avsuite-go/ffmpeg/swresample"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "ebur128", Description: "EBU R128 scanner.",
		Options: []string{"video", "size", "meter", "framelog", "metadata", "peak", "dualmono", "panlaw", "target", "gauge", "scale"},
		Inputs:  avfilter.AudioPads, New: newLoudnessScanner,
	})
}

// peakMode is a set of methods to find the peaks.
type peakMode int

const (
	peakSamples peakMode = 1 << (iota + 1)
	peakTrue             // The peaks of the sound with a rate of 192 kHz.
)

// loudnessScanner shows the loudness of the sound each 100 ms. It can also draw a graph of the loudness.
type loudnessScanner struct {
	context  *avfilter.Context
	graph    *loudnessGraph // It is nil if there is no video output.
	quiet    bool           // Do not show the result each 100 ms.
	metadata bool
	peaks    peakMode
	dualMono bool
	panLaw   float64
	target   int
	relative bool // Show the difference from the target.

	scanner     *ebur128.Scanner
	resampler   *swresample.Context
	samplePeaks []float64 // The largest absolute value of each channel.
	truePeaks   []float64
	framePeaks  []float64 // The true peaks of the present frame.
}

// newLoudnessScanner makes the filter ebur128.
func newLoudnessScanner(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &loudnessScanner{
		context: c, metadata: o.Bool("metadata", false), dualMono: o.Bool("dualmono", false),
		peaks:    avutil.Flags(o, "peak", 0, map[string]peakMode{"none": 0, "sample": peakSamples, "true": peakTrue}),
		panLaw:   o.Float("panlaw", -3.01029995663978, -10, 0),
		target:   o.Int("target", -23, -23, 0),
		relative: o.NamedInt("scale", 0, 0, 1, map[string]int{"absolute": 0, "LUFS": 0, "relative": 1, "LU": 1}) == 1,
	}
	const quiet, info, verbose = -8, 32, 40 // These are the levels of FFmpeg.
	level := o.NamedInt("framelog", -1, math.MinInt32, math.MaxInt32, map[string]int{"quiet": quiet, "info": info, "verbose": verbose})
	size := avfilter.OptionSize(o, "size", [2]int{640, 480})
	graph := &loudnessGraph{
		width: size[0], height: size[1], meter: o.Int("meter", 9, 9, 18),
		shortTerm: o.NamedInt("gauge", 0, 0, 1, map[string]int{"momentary": 0, "m": 0, "shortterm": 1, "s": 1}) == 1,
	}
	pads := []avfilter.Pad{{Name: "out0", Type: avutil.MediaAudio}}
	if o.Bool("video", false) {
		if graph.width < 640 || graph.height < 480 {
			return nil, errors.New("the smallest video size is 640x480")
		}
		s.graph = graph
		pads = []avfilter.Pad{{Name: "out0", Type: avutil.MediaVideo}, {Name: "out1", Type: avutil.MediaAudio}}
	}
	c.SetOutputs(pads)
	s.quiet = level == quiet || level == verbose || level != info && (s.graph != nil || s.metadata)
	return s, nil
}

// output returns the output for the sound.
func (s *loudnessScanner) output() *avfilter.Link { return s.context.Outputs[len(s.context.Outputs)-1] }

// Negotiate implements [avfilter.Negotiator].
func (s *loudnessScanner) Negotiate() error {
	formats := avfilter.AnyAudio()
	formats.SampleFormats = avfilter.NewList(avutil.SampleDouble)
	s.context.Inputs[0].To, s.output().From = formats, formats
	if s.graph != nil {
		s.context.Outputs[0].From = avfilter.AnyVideo()
		s.context.Outputs[0].From.PixelFormats = avfilter.NewList(avutil.PixelFormatRGB24)
	}
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *loudnessScanner) ConfigureInput(in *avfilter.Link) (err error) {
	channels := in.Layout.Channels
	correction := 0.
	if channels == 1 && s.dualMono {
		correction = s.panLaw
	}
	s.scanner = ebur128.NewScanner(in.Layout, in.SampleRate, correction)
	if s.metadata || s.peaks&peakTrue != 0 {
		in.MinSamples, in.MaxSamples = s.scanner.Block(), s.scanner.Block()
	}
	s.samplePeaks, s.truePeaks = make([]float64, channels), make([]float64, channels)
	s.framePeaks = make([]float64, channels)
	if s.peaks&peakTrue != 0 {
		format := swresample.Format{Sample: in.SampleFormat, Rate: in.SampleRate, Layout: in.Layout}
		fast := format
		fast.Rate = 192000
		s.resampler, err = swresample.New(fast, format, in.TimeBase, swresample.DefaultOptions())
	}
	return err
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *loudnessScanner) ConfigureOutput(out *avfilter.Link) error {
	if out.Type == avutil.MediaVideo {
		s.graph.configure(out)
	}
	return nil
}

// findPeaks updates the peaks with the samples of a frame.
//
// Parameters:
//   - frame: the frame.
func (s *loudnessScanner) findPeaks(frame *avutil.Frame) error {
	if s.peaks&peakTrue != 0 {
		var fast avutil.Frame
		if err := s.resampler.Convert(&fast, frame); err != nil {
			return err
		}
		clear(s.framePeaks)
		if fast.Samples > 0 {
			ebur128.AddPeaks(s.framePeaks, avutil.View[float64](fast.Data[0])[:fast.Samples*len(s.framePeaks)])
		}
		fast.Release()
		for c, peak := range s.framePeaks {
			s.truePeaks[c] = max(s.truePeaks[c], peak)
		}
	}
	if s.peaks&peakSamples != 0 {
		ebur128.AddPeaks(s.samplePeaks, avutil.View[float64](frame.Data[0])[:frame.Samples*len(s.samplePeaks)])
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *loudnessScanner) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if err := s.findPeaks(frame); err != nil {
		return err
	}
	out := s.output()
	samples := avutil.View[float64](frame.Data[0])[:frame.Samples*in.Layout.Channels]
	for position := 0; position < frame.Samples; {
		used, ready := s.scanner.Add(samples[position*in.Layout.Channels:])
		position += used
		if !ready {
			break
		}
		pts := frame.PTS + avutil.RescaleTime(int64(position-1), avutil.Rational{Num: 1, Den: in.SampleRate}, out.TimeBase)
		r := s.scanner.Result()
		text := s.text(&r)
		if s.graph != nil && !s.context.Outputs[0].Closed() {
			video := s.context.Outputs[0]
			picture, err := s.graph.next(video, &r, float64(s.target), text)
			if err != nil {
				return err
			}
			picture.PTS, picture.Duration = avutil.RescaleTime(pts, in.TimeBase, video.TimeBase), 1
			if err := video.Push(picture); err != nil {
				return err
			}
		}
		if s.metadata {
			s.annotate(&frame.Metadata, &r)
		}
		if !s.quiet {
			s.context.Log("t: %-10s %s%s", avfilter.TimeText(pts, out.TimeBase), text, s.peakText())
		}
	}
	if out.Closed() {
		frame.Release()
		return nil
	}
	return out.Push(frame)
}

// text returns the description of a result.
//
// Parameters:
//   - r: the result.
func (s *loudnessScanner) text(r *ebur128.Result) string {
	offset, unit := 0., "LUFS"
	if s.relative {
		offset, unit = float64(s.target), "LU"
	}
	return fmt.Sprintf("TARGET:%d LUFS    M:%6.1f S:%6.1f     I:%6.1f %s       LRA:%6.1f LU",
		s.target, r.Momentary-offset, r.ShortTerm-offset, r.Integrated-offset, unit, r.Range)
}

// peakText returns the description of the peaks that the user selected.
func (s *loudnessScanner) peakText() string {
	var text strings.Builder
	add := func(mode peakMode, name string, peaks []float64) {
		if s.peaks&mode == 0 {
			return
		}
		text.WriteString("  " + name + ":")
		for _, peak := range peaks {
			text.WriteString(avutil.Format(" %5.1f", toDecibels(peak)))
		}
		text.WriteString(" dBFS")
	}
	add(peakSamples, "SPK", s.samplePeaks)
	add(peakTrue, "FTPK", s.framePeaks)
	add(peakTrue, "TPK", s.truePeaks)
	return text.String()
}

// annotate writes a result in the metadata.
//
// Parameters:
//   - metadata: the metadata of the present frame.
//   - r: the result.
func (s *loudnessScanner) annotate(metadata *avutil.Dict, r *ebur128.Result) {
	set := func(key string, value float64) {
		metadata.Set("lavfi.r128."+key, strconv.FormatFloat(value, 'f', 3, 64))
	}
	set("M", r.Momentary)
	set("S", r.ShortTerm)
	set("I", r.Integrated)
	set("LRA", r.Range)
	set("LRA.low", r.Low)
	set("LRA.high", r.High)
	setPeaks := func(mode peakMode, name string, peaks []float64) {
		if s.peaks&mode == 0 {
			return
		}
		for c, peak := range peaks {
			set(name+"_peaks_ch"+strconv.Itoa(c), peak)
		}
		set(name+"_peak", largestOf(peaks))
	}
	setPeaks(peakSamples, "sample", s.samplePeaks)
	setPeaks(peakTrue, "true", s.truePeaks)
}

// largestOf returns the largest value, or 0 if all values are negative.
//
// Parameters:
//   - values: the values.
func largestOf(values []float64) float64 {
	largest := 0.
	for _, v := range values {
		largest = max(largest, v)
	}
	return largest
}

// Close implements [avfilter.Closer]. It shows the result for all sound.
func (s *loudnessScanner) Close() {
	if s.scanner == nil {
		return
	}
	r := s.scanner.Summary()
	text := fmt.Sprintf("Summary:\n\n"+
		"  Integrated loudness:\n    I:         %5.1f LUFS\n    Threshold: %5.1f LUFS\n\n"+
		"  Loudness range:\n    LRA:       %5.1f LU\n    Threshold: %5.1f LUFS\n"+
		"    LRA low:   %5.1f LUFS\n    LRA high:  %5.1f LUFS",
		r.Integrated, r.Threshold, r.Range, r.RangeThreshold, r.Low, r.High)
	if s.peaks&peakSamples != 0 {
		text += avutil.Format("\n\n  Sample peak:\n    Peak:      %5.1f dBFS", toDecibels(largestOf(s.samplePeaks)))
	}
	if s.peaks&peakTrue != 0 {
		text += avutil.Format("\n\n  True peak:\n    Peak:      %5.1f dBFS", toDecibels(largestOf(s.truePeaks)))
	}
	s.context.Log("%s", text)
}

// loudnessPadding is the distance between the parts of the graph.
const loudnessPadding = 8

// rectangle is a part of the picture.
type rectangle struct{ x, y, width, height int }

// loudnessGraph draws the loudness. The graph shows the short-term loudness of the last seconds, and the gauge shows the
// present loudness.
type loudnessGraph struct {
	width, height int
	meter         int  // The largest value of the scale in LU above the target.
	shortTerm     bool // The gauge shows the short-term loudness.

	picture      *avutil.Frame
	graph, gauge rectangle
	lines        []bool // The rows of the graph with a line for a value of the scale.
	high, low    int    // The rows for 1 LU above and below the target.
}

// row returns the row of the graph for a loudness.
//
// Parameters:
//   - loudness: the loudness in LU above the target.
func (g *loudnessGraph) row(loudness float64) int {
	scale := float64(3 * g.meter)
	v := float64(float32(min(max(loudness+float64(2*g.meter), 0), scale)))
	return int((scale - v) * float64(g.graph.height) / scale)
}

// These are the colors of the text and of the scale.
var (
	loudnessTextColor  = [3]byte{0xdd, 0xdd, 0}
	loudnessScaleColor = [3]byte{0, 0x96, 0x96}
	loudnessFrameColor = [3]byte{0, 0xff, 0}
)

// color returns the color of a row in the graph. Red is for loud sound, green for the target and blue for quiet sound.
//
// Parameters:
//   - value: the row of the loudness.
//   - y: the row.
func (g *loudnessGraph) color(value, y int) [3]byte {
	strong, weak := byte(0xdd), byte(0x66) // This is the background.
	reached := y >= value
	switch line := g.lines[y]; {
	case line && reached:
		weak = 0x33
	case line:
		weak = 0x96
	case reached:
		strong, weak = 0x96, 0x33
	}
	switch {
	case y <= g.high:
		return [3]byte{strong, weak, weak}
	case y >= g.low:
		return [3]byte{weak, weak, strong}
	}
	return [3]byte{weak, strong, weak}
}

// configure draws the parts that do not change.
//
// Parameters:
//   - out: the video output.
func (g *loudnessGraph) configure(out *avfilter.Link) {
	out.Width, out.Height = g.width, g.height
	out.SampleAspect = avutil.Rational{Num: 1, Den: 1}
	out.FrameRate, out.TimeBase = avutil.Rational{Num: 10, Den: 1}, avutil.Rational{Num: 1, Den: 10}

	const top, textWidth, gaugeWidth = 40, 3 * 8, 20
	height := g.height - loudnessPadding - top
	g.gauge = rectangle{g.width - loudnessPadding - gaugeWidth, top, gaugeWidth, height}
	left := loudnessPadding + textWidth + loudnessPadding
	g.graph = rectangle{left, top, g.gauge.x - left - loudnessPadding, height}
	g.high, g.low = g.row(1), g.row(-1)

	g.picture = &avutil.Frame{PixelFormat: avutil.PixelFormatRGB24, Width: g.width, Height: g.height, SampleAspect: out.SampleAspect}
	g.picture.Linesize[0] = g.width * 3
	g.picture.Data = [][]byte{make([]byte, g.width*g.height*3)}
	g.text(draw.CGA, loudnessPadding, loudnessPadding+16, loudnessScaleColor, " LU")
	g.lines = make([]bool, height+1)
	for i := g.meter; i >= -2*g.meter; i-- {
		y := g.row(float64(i))
		g.lines[y] = true
		x := loudnessPadding
		if i < 10 && i > -10 {
			x += 8
		}
		text := fmt.Sprintf("%+d", i)
		if i == 0 {
			text = " 0"
		}
		g.text(draw.CGA, x, y-4+top, loudnessScaleColor, text)
	}
	for y := range height {
		color := g.color(math.MaxInt, y)
		for x := range g.graph.width {
			g.set(g.graph.x+x, top+y, color)
		}
	}
	for _, r := range []rectangle{g.graph, g.gauge} {
		for x := range r.width {
			g.set(r.x+x, r.y-1, loudnessFrameColor)
			g.set(r.x+x, r.y+r.height, loudnessFrameColor)
		}
		for y := range r.height {
			g.set(r.x-1, r.y+y, loudnessFrameColor)
			g.set(r.x+r.width, r.y+y, loudnessFrameColor)
		}
	}
}

// set changes the color of a pixel.
//
// Parameters:
//   - x, y: the position.
//   - color: the color.
func (g *loudnessGraph) set(x, y int, color [3]byte) {
	copy(g.picture.Data[0][y*g.picture.Linesize[0]+x*3:], color[:])
}

// text writes a text on a black background.
//
// Parameters:
//   - font: the font.
//   - x, y: the position of the first character.
//   - color: the color.
//   - text: the text.
func (g *loudnessGraph) text(font draw.Font, x, y int, color [3]byte, text string) {
	for i, character := range []byte(text) {
		for row := range font.Height {
			bits := font.Row(character, row)
			for column := range 8 {
				pixel := [3]byte{}
				if bits>>(7-column)&1 != 0 {
					pixel = color
				}
				g.set(x+i*8+column, y+row, pixel)
			}
		}
	}
}

// next adds a result to the graph. It returns a new frame.
//
// Parameters:
//   - out: the video output.
//   - r: the result.
//   - target: the loudness that has the value 0 on the scale.
//   - text: the text above the graph.
func (g *loudnessGraph) next(out *avfilter.Link, r *ebur128.Result, target float64, text string) (*avutil.Frame, error) {
	value := r.Momentary
	if g.shortTerm {
		value = r.ShortTerm
	}
	graph, gauge := g.row(r.ShortTerm-target), g.row(value-target)
	for y := range g.graph.height {
		row := g.picture.Data[0][(g.graph.y+y)*g.picture.Linesize[0]+g.graph.x*3:][:g.graph.width*3]
		color := g.color(graph, y)
		copy(row, row[3:])
		copy(row[len(row)-3:], color[:])
		color = g.color(gauge, y)
		for x := range g.gauge.width {
			g.set(g.gauge.x+x, g.gauge.y+y, color)
		}
	}
	// The spaces remove the remaining characters of the last text.
	g.text(draw.VGA, loudnessPadding, loudnessPadding/2, loudnessTextColor, text+"     ")
	frame, err := out.NewVideoFrame()
	if err != nil {
		return nil, err
	}
	avutil.CopyRows(frame.Data[0], g.picture.Data[0], frame.Linesize[0], g.picture.Linesize[0], g.width*3, g.height)
	frame.SampleAspect = out.SampleAspect
	return frame, nil
}
