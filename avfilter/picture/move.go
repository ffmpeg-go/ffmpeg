// filters that move planes, parts of a picture and frames
// Copyright (c) 2002 Michael Niedermayer
// Copyright (c) 2013-2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_chromashift.c, libavfilter/vf_scroll.c, libavfilter/vf_shuffleplanes.c, libavfilter/vf_swapuv.c, libavfilter/vf_swaprect.c and libavfilter/vf_shuffleframes.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name, description string, options []string, create func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error)) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: options, Timeline: avfilter.GenericTimeline,
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, New: create,
		})
	}
	// The planes of each filter have the order of their options.
	shift := func(name, description, formats string, components []string, planes []int) {
		options := []string{}
		for _, component := range components {
			options = append(options, component+"h", component+"v")
		}
		register(name, description, append(options, "edge"), func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &planeShift{FormatFilter: pixels.NewFormatFilter(c, formats)}
			for i, component := range components {
				s.motion[planes[i]] = [2]int{o.Int(component+"h", 0, -255, 255), o.Int(component+"v", 0, -255, 255)}
			}
			s.wrap = o.NamedInt("edge", 0, 0, 1, map[string]int{"smear": 0, "wrap": 1}) == 1
			return s, nil
		})
	}
	shift("chromashift", "Shift chroma.", pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+
		"yuva420p10 yuva422p10 yuva444p10 yuva422p12 yuva444p12 yuva420p16 yuva422p16 yuva444p16 ", []string{"cb", "cr"}, []int{1, 2})
	shift("rgbashift", "Shift RGBA.", planarRGB, []string{"r", "g", "b", "a"}, []int{2, 0, 1, 3})

	register("shuffleplanes", "Shuffle video planes.", []string{"map0", "map1", "map2", "map3"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &shufflePlanes{context: c}
			for i := range s.source {
				s.source[i] = o.Int("map"+strconv.Itoa(i), i, 0, 3)
			}
			s.supported = s.compatible
			return s, nil
		})
	register("swapuv", "Swap U and V components.", nil, func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
		return &shufflePlanes{context: c, source: [4]int{0, 2, 1, 3}, supported: planarYUV}, nil
	})
	register("shuffleframes", "Shuffle video frames.", []string{"mapping"}, newShuffleFrames)

	names := []string{"w", "h", "x1", "y1", "x2", "y2"}
	register("swaprect", "Swap 2 rectangular objects in video.", names, func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
		s := &swapRectangles{AnyFormat: pixels.NewAnyFormat(c, avutil.PixelPalette|avutil.PixelHardware|avutil.PixelBitstream)}
		for i, value := range []string{"w/2", "h/2", "w/2", "h/2", "0", "0"} {
			s.texts[i] = o.String(names[i], value)
		}
		return s, nil
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "scroll", Description: "Scroll input video.", Options: []string{"horizontal", "vertical", "hpos", "vpos"},
		Commands: avfilter.Except("hpos", "vpos"),
		Aliases:  map[string]string{"h": "horizontal", "v": "vertical"}, Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &scroll{FormatFilter: pixels.NewFormatFilter(c, blurFormats)}
			for i, name := range []string{"horizontal", "vertical"} {
				s.speed[i] = float32(o.Float(name, 0, -1, 1))
				s.position[i] = 1 - float32(o.Float(name[:1]+"pos", 0, 0, 1))
			}
			return s, nil
		},
	})
}

// movePlane moves the values of a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - src: the plane. It has the size of dst, but not the same memory.
//   - size: the number of bytes in a value.
//   - right, down: the distance, in values and in rows. They can be negative.
//   - wrap: if it is true, the values that leave the plane come back at the opposite side. If it is false, the values at
//     the side fill the empty area.
func movePlane(dst, src pixels.RowSet, size, right, down int, wrap bool) {
	if wrap {
		start := modulo(-right*size, src.Width)
		for y := range dst.Height {
			row, to := src.Row(modulo(y-down, src.Height)), dst.Row(y)
			copy(to[copy(to, row[start:]):], row)
		}
		return
	}
	right = min(max(right*size, -src.Width), src.Width)
	from, to := max(-right, 0), max(right, 0)
	for y := range dst.Height {
		row, out := src.Row(min(max(y-down, 0), src.Height-1)), dst.Row(y)
		copy(out[to:], row[from:])
		repeatValue(out[:to], row[:size])
		repeatValue(out[src.Width-from:], row[src.Width-size:])
	}
}

// repeatValue fills a slice.
//
// Parameters:
//   - dst: the slice.
//   - v: the bytes of one value.
func repeatValue(dst, v []byte) {
	for n := copy(dst, v); n < len(dst); n *= 2 {
		copy(dst[n:], dst[:n])
	}
}

// valueSize returns the number of bytes in a value of a planar format.
//
// Parameters:
//   - f: the pixel format.
func valueSize(f avutil.PixelFormat) int { return (f.Descriptor().Component[0].Depth + 7) / 8 }

// planeShift moves each plane by a fixed distance.
type planeShift struct {
	pixels.FormatFilter
	motion [4][2]int // The distances to the right and down.
	wrap   bool
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *planeShift) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	src := pixels.PlaneRows(frame)
	return pixels.Replace(s.Context, frame, func(out *avutil.Frame) {
		for i, dst := range pixels.PlaneRows(out) {
			if s.motion[i] != [2]int{} {
				movePlane(dst, src[i], valueSize(frame.PixelFormat), s.motion[i][0], s.motion[i][1], s.wrap)
			}
		}
	})
}

// scroll moves the picture a small distance for each frame.
type scroll struct {
	pixels.FormatFilter
	speed    [2]float32 // The horizontal and the vertical distance, as a part of the size of the picture.
	position [2]float32 // The part of the picture at the top left. After the first frame, it is a number of pixels.
	started  bool
}

// Succeed implements [avfilter.Successor].
func (s *scroll) Succeed(previous avfilter.Filter) {
	old := previous.(*scroll)
	s.position, s.started = old.position, old.started
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *scroll) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	size, whole := [2]float32{float32(frame.Width), float32(frame.Height)}, [2]int{}
	for i, length := range size {
		if !s.started {
			s.position[i] *= length
		}
		s.position[i] = float32(math.Mod(float64(s.position[i]), float64(length)))
		if whole[i] = int(s.position[i]); whole[i] < 0 {
			whole[i] += int(length)
		}
		s.position[i] += float32(s.speed[i] * length)
	}
	s.started = true

	d := frame.PixelFormat.Descriptor()
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		src := pixels.PlaneRows(frame)
		for i, dst := range pixels.PlaneRows(out) {
			left, up := whole[0], whole[1]
			if i == 1 || i == 2 {
				left, up = (left+1<<d.ChromaShiftX-1)>>d.ChromaShiftX, (up+1<<d.ChromaShiftY-1)>>d.ChromaShiftY
			}
			movePlane(dst, src[i], valueSize(frame.PixelFormat), -left, -up, true)
		}
	})
}

// shufflePlanes changes the order of the planes.
type shufflePlanes struct {
	context   *avfilter.Context
	source    [4]int // The input plane for each output plane.
	supported func(d *avutil.PixelDescriptor) bool
}

// Negotiate implements [avfilter.Negotiator].
func (s *shufflePlanes) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(s.supported)})
	return nil
}

// compatible tells if all selected planes are available in a format, and if the planes have the correct size.
//
// Parameters:
//   - d: the format.
func (s *shufflePlanes) compatible(d *avutil.PixelDescriptor) bool {
	if d.Components == 0 || d.Flags&(avutil.PixelPalette|avutil.PixelHardware) != 0 {
		return false
	}
	isChroma := func(plane int) bool { return plane == 1 || plane == 2 }
	for i, source := range s.source {
		if source >= d.Planes() || d.ChromaShiftX+d.ChromaShiftY > 0 && isChroma(i) != isChroma(source) {
			return false
		}
	}
	return true
}

// planarYUV tells if each component of a YUV format has its own plane.
//
// Parameters:
//   - d: the format.
func planarYUV(d *avutil.PixelDescriptor) bool {
	const permitted = avutil.PixelBigEndian | avutil.PixelPlanar | avutil.PixelAlpha
	if d.Flags&^permitted != 0 || d.Components < 3 || d.Component[1].Depth != d.Component[2].Depth {
		return false
	}
	for i, c := range d.Component[:d.Components] {
		if c.Offset != 0 || c.Shift != 0 || c.Plane != i {
			return false
		}
	}
	return true
}

// FilterFrame implements [avfilter.FrameFilter]. It does not copy the pixels if each plane occurs only one time.
func (s *shufflePlanes) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	data, linesize, used := slices.Clone(frame.Data), frame.Linesize, 0
	for i := range frame.PixelFormat.Descriptor().Planes() {
		source := s.source[i]
		data[i], linesize[i] = frame.Data[source], frame.Linesize[source]
		used |= 1 << source
	}
	unique := used == 1<<frame.PixelFormat.Descriptor().Planes()-1
	frame.Data, frame.Linesize = data, linesize
	if !unique {
		// The planes must not use the same memory, because the next filter can write to them.
		separate, err := frame.Copy()
		frame.Release()
		if err != nil {
			return err
		}
		frame = separate
	}
	return s.context.Outputs[0].Push(frame)
}

// shuffleFrames changes the order of the frames in groups with a fixed length.
type shuffleFrames struct {
	context *avfilter.Context
	source  []int // The input frame for each output frame. A negative value removes the output frame.
	frames  []*avutil.Frame
}

// newShuffleFrames makes the filter shuffleframes.
func newShuffleFrames(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &shuffleFrames{context: c}
	mapping := strings.FieldsFunc(o.String("mapping", "0"), func(r rune) bool { return r == ' ' || r == '|' })
	for _, text := range mapping {
		index, err := strconv.Atoi(text)
		if err != nil || index < -1 || index >= len(mapping) {
			return nil, fmt.Errorf("the index %q is not a number from -1 to %d", text, len(mapping)-1)
		}
		s.source = append(s.source, index)
	}
	if len(s.source) == 0 {
		return nil, errors.New("the mapping is empty")
	}
	return s, nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *shuffleFrames) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if s.frames = append(s.frames, frame); len(s.frames) < len(s.source) {
		return nil
	}
	defer s.Close()
	for i, source := range s.source {
		if source < 0 {
			continue
		}
		out := s.frames[source].Share()
		out.PTS = s.frames[i].PTS
		if err := s.context.Outputs[0].Push(out); err != nil {
			return err
		}
	}
	return nil
}

// Close implements [avfilter.Closer].
func (s *shuffleFrames) Close() {
	for _, frame := range s.frames {
		frame.Release()
	}
	s.frames = s.frames[:0]
}

// swapRectangles exchanges two parts of the picture that have the same size.
type swapRectangles struct {
	pixels.AnyFormat
	texts  [6]string // The expressions for the width, the height, and the two positions.
	buffer []byte
}

// swapNames are the variables in the expressions.
var swapNames = strings.Fields("w h a n t sar dar")

// FilterFrame implements [avfilter.FrameFilter].
func (s *swapRectangles) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	area, err := s.rectangles(in, frame)
	if err != nil {
		frame.Release()
		return err
	}
	return pixels.Edit(s.Context, frame, func(frame *avutil.Frame) { s.exchange(frame, area) })
}

// rectangles calculates the size and the positions.
//
// Parameters:
//   - in: the input.
//   - frame: the picture.
func (s *swapRectangles) rectangles(in *avfilter.Link, frame *avutil.Frame) (area [6]int, err error) {
	shape, pixel := float64(float32(in.Width)/float32(in.Height)), 1.0
	if in.SampleAspect.Num != 0 {
		pixel = in.SampleAspect.Float()
	}
	values := []float64{
		float64(in.Width), float64(in.Height), shape, float64(in.FramesOut), in.PTSSeconds(frame.PTS), pixel, shape * pixel,
	}
	for i, text := range s.texts {
		v, err := eval.Calculate(text, swapNames, values)
		if err != nil {
			return area, err
		}
		if !(math.Abs(v) < math.MaxInt32) || i < 2 && v < 1 {
			return area, fmt.Errorf("the value %g of the expression %q is not possible", v, text)
		}
		area[i] = int(v)
	}
	return area, nil
}

// exchange exchanges the rectangles. If a rectangle is not fully in the picture, a plane does not change.
//
// Parameters:
//   - frame: the picture.
//   - area: the result of [swapRectangles.rectangles].
func (s *swapRectangles) exchange(frame *avutil.Frame, area [6]int) {
	d := frame.PixelFormat.Descriptor()
	steps := d.PixelSteps()
	x1, x2 := min(max(area[2], 0), frame.Width-1), min(max(area[4], 0), frame.Width-1)
	y1, y2 := min(max(area[3], 0), frame.Height-1), min(max(area[5], 0), frame.Height-1)
	width, height := min(area[0], frame.Width-max(x1, x2)), min(area[1], frame.Height-max(y1, y2))
	for i, plane := range pixels.PlaneRows(frame) {
		shiftX, shiftY := 0, 0
		if i == 1 || i == 2 {
			shiftX, shiftY = d.ChromaShiftX, d.ChromaShiftY
		}
		columns, rows := (width+1<<shiftX-1)>>shiftX, (height+1<<shiftY-1)>>shiftY
		if columns != (area[0]+1<<shiftX-1)>>shiftX || rows != (area[1]+1<<shiftY-1)>>shiftY {
			continue
		}
		size := columns * steps[i]
		for y := range rows {
			first := plane.Row(y1>>shiftY + y)[x1>>shiftX*steps[i]:][:size]
			second := plane.Row(y2>>shiftY + y)[x2>>shiftX*steps[i]:][:size]
			s.buffer = append(s.buffer[:0], first...)
			copy(first, second)
			copy(second, s.buffer)
		}
	}
}
