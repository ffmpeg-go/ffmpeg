// filters that draw curves from the metadata of the frames
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/f_drawgraph.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	register := func(name, description string, inputs []avfilter.Pad) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description,
			Options: []string{"m1", "fg1", "m2", "fg2", "m3", "fg3", "m4", "fg4", "bg", "min", "max", "mode", "slide", "size", "rate"},
			Aliases: map[string]string{"s": "size", "r": "rate"}, Inputs: inputs, Outputs: avfilter.VideoPads, New: newCurveDiagram,
		})
	}
	register("drawgraph", "Draw a graph using input video metadata.", avfilter.VideoPads)
	register("adrawgraph", "Draw a graph using input audio metadata.", avfilter.AudioPads)
}

// curve is one of the curves of the filter drawgraph.
type curve struct {
	key    string
	color  *eval.Expression
	last   int       // The last row, or -1.
	values []float32 // The values for a diagram in one picture. A missing value is not a number.
}

// These are the values of the option slide of the filter drawgraph.
const (
	diagramNew         = iota // Start with an empty picture when the diagram is full.
	diagramReplace            // Replace the old columns.
	diagramScroll             // Move the diagram to the left.
	diagramScrollRight        // Move the diagram to the right.
	diagramOnePicture         // Make one picture at the end.
)

// These are the values of the option mode of the filter drawgraph.
const (
	diagramBars = iota
	diagramDots
	diagramLines
)

// curveDiagram draws the values from the metadata of the frames.
type curveDiagram struct {
	pictureOutput
	curves     [4]curve
	background uint32
	low, high  float32
	mode       int
	slide      int
	column     int
	count      int
	lastPTS    int64
}

// newCurveDiagram makes the filters drawgraph and adrawgraph.
func newCurveDiagram(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size := avfilter.OptionSize(o, "size", [2]int{900, 256})
	background := avutil.Option(o, "bg", [4]uint8{255, 255, 255, 255}, avutil.ParseColor)
	d := &curveDiagram{
		pictureOutput: pictureOutput{
			context: c, width: size[0], height: size[1],
			rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
		},
		background: binary.LittleEndian.Uint32(background[:]), lastPTS: avutil.NoTimestamp,
		low: float32(o.Float("min", -1, math.MinInt32, math.MaxInt32)), high: float32(o.Float("max", 1, math.MinInt32, math.MaxInt32)),
		mode:  o.NamedInt("mode", diagramLines, 0, 2, map[string]int{"bar": diagramBars, "dot": diagramDots, "line": diagramLines}),
		slide: o.NamedInt("slide", 0, 0, 4, map[string]int{"frame": 0, "replace": 1, "scroll": 2, "rscroll": 3, "picture": 4}),
	}
	if d.high <= d.low {
		return nil, errors.New("the option max must be larger than the option min")
	}
	for i, color := range []string{"0xffff0000", "0xff00ff00", "0xffff00ff", "0xffffff00"} {
		number := strconv.Itoa(i + 1)
		expression, err := eval.Parse(o.String("fg"+number, color), []string{"MAX", "MIN", "VAL"})
		if err != nil {
			return nil, err
		}
		d.curves[i] = curve{key: o.String("m"+number, ""), color: expression, last: -1}
	}
	return d, nil
}

// Negotiate implements [avfilter.Negotiator].
func (d *curveDiagram) Negotiate() error {
	d.offer()
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *curveDiagram) ConfigureOutput(out *avfilter.Link) error {
	d.describe(out)
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (d *curveDiagram) AcceptsAllSizes() {}

// value returns the value of a curve in a frame.
//
// Parameters:
//   - c: the curve.
//   - frame: the frame.
func (d *curveDiagram) value(c *curve, frame *avutil.Frame) (v float32, found bool) {
	text, found := frame.Metadata.Get(c.key)
	if !found || cscan.Scan(text, "%f", &v) != 1 {
		return 0, false
	}
	if !(v > d.low) {
		return d.low, true
	}
	return min(v, d.high), true
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *curveDiagram) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	if d.canvas == nil {
		canvas, err := d.newPicture(0)
		if err != nil {
			return err
		}
		d.canvas = canvas
		d.clear()
	}
	if d.slide != diagramOnePicture || d.count == 0 {
		color := d.canvas.Color
		d.canvas.CopyProperties(frame)
		d.canvas.Color = color
	}
	for i := range d.curves {
		c := &d.curves[i]
		v, found := d.value(c, frame)
		if d.slide == diagramOnePicture {
			if !found {
				v = float32(math.NaN())
			}
			c.values = append(c.values, v)
			continue
		}
		if !found {
			continue
		}
		if i == 0 {
			d.nextColumn()
		}
		d.plot(c, v, i == 0 && d.slide != diagramNew)
	}
	d.count++
	d.column++
	out := d.output()
	pts := avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase)
	if d.slide == diagramOnePicture || pts == d.lastPTS {
		return nil
	}
	d.lastPTS = pts
	picture, err := d.canvas.Copy()
	if err != nil {
		return err
	}
	picture.PTS, picture.Duration = pts, avutil.RescaleTime(frame.Duration, in.TimeBase, out.TimeBase)
	return out.Push(picture)
}

// clear fills the picture with the background.
func (d *curveDiagram) clear() {
	for y := range d.height {
		line := row(d.canvas, y)
		for x := range d.width {
			binary.LittleEndian.PutUint32(line[4*x:], d.background)
		}
	}
}

// nextColumn makes space for the next column if the diagram is full.
func (d *curveDiagram) nextColumn() {
	if d.column < d.width && d.slide != diagramScrollRight {
		return
	}
	d.column = 0
	switch d.slide {
	case diagramNew:
		d.clear()
	case diagramScroll:
		d.column = d.width - 1
		for y := range d.height {
			line := row(d.canvas, y)
			copy(line, line[4:])
		}
	case diagramScrollRight:
		for y := range d.height {
			line := row(d.canvas, y)
			copy(line[4:], line)
		}
	}
}

// plot draws a value in the present column.
//
// Parameters:
//   - c: the curve.
//   - v: the value.
//   - erase: first fill the column with the background.
func (d *curveDiagram) plot(c *curve, v float32, erase bool) {
	if d.column >= d.width {
		return // This occurs if the first curve has no value.
	}
	color := uint32(int64(c.color.Eval([]float64{float64(d.high), float64(d.low), float64(v)})))
	pixel := func(y int) []byte { return row(d.canvas, y)[4*d.column:] }
	draw := func(first, last int, color uint32) {
		for y := first; y <= last; y++ {
			binary.LittleEndian.PutUint32(pixel(y), color)
		}
	}
	if erase {
		draw(0, d.height-1, d.background)
	}
	y := int(float32(d.height-1) * (1 - float32((v-d.low)/(d.high-d.low))))
	switch d.mode {
	case diagramBars:
		// A bar ends at the top of a different bar.
		old := binary.LittleEndian.Uint32(pixel(y))
		for end := false; y < d.height && !end; y++ {
			end = old != d.background && binary.LittleEndian.Uint32(pixel(y)) != old ||
				binary.LittleEndian.Uint32(pixel(min(y+1, d.height-1))) != old
			draw(y, y, color)
		}
	case diagramDots:
		draw(y, y, color)
	case diagramLines:
		if c.last < 0 {
			c.last = y
		}
		draw(min(y, c.last), max(y, c.last), color)
		c.last = y
	}
}

// RequestFrame implements [avfilter.Requester].
func (d *curveDiagram) RequestFrame(out *avfilter.Link) error {
	err := d.context.Inputs[0].RequestFrame()
	if err != io.EOF || d.slide != diagramOnePicture || d.count == 0 {
		return err
	}
	step := int(math.Ceil(float64(float32(d.count) / float32(d.width))))
	for k := range d.count {
		d.column = k / step
		for i := range d.curves {
			if c := &d.curves[i]; c.values[k] == c.values[k] {
				d.plot(c, c.values[k], false)
			}
		}
	}
	d.count = 0
	picture := d.canvas.Take()
	d.canvas = nil
	picture.PTS = 0
	return out.Push(picture)
}
