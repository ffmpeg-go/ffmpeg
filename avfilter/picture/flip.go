// flip and aspect ratio filters
// Copyright (c) 2007 Benoit Fouet
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2007 Bobby Bingham
// Copyright (c) 2010 Bobby Bingham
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

// Ported to Go from libavfilter/vf_hflip.c, libavfilter/vf_vflip.c and libavfilter/vf_aspect.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "vflip", Description: "Flip the input video vertically.", Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(*avfilter.Context, *avutil.Options) (avfilter.Filter, error) { return &flip{plane: flipRows}, nil },
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "hflip", Description: "Horizontally flip the input video.", Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &mirror{flip{c, flipColumns}}, nil
		},
	})
	aspect := func(name, description, option string, display bool) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: []string{option, "max"},
			Aliases: map[string]string{"ratio": option, "r": option},
			Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &setAspect{context: c, text: o.String(option, "0"), limit: o.Int("max", 100, 1, math.MaxInt32), display: display}, nil
			},
		})
	}
	aspect("setsar", "Set the pixel sample aspect ratio.", "sar", false)
	aspect("setdar", "Set the frame display aspect ratio.", "dar", true)
}

// planeInfo describes the pixels in a plane.
type planeInfo struct {
	step          int // The number of bytes in a pixel.
	width, height int
	bayer         bool // Two pixels, or two rows, are one unit.
}

// flip changes the order of the pixels in each plane.
type flip struct {
	context *avfilter.Context
	plane   func(dst, src []byte, dstStride, srcStride int, info planeInfo)
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *flip) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	d := in.PixelFormat.Descriptor()
	bayer := d.Flags&avutil.PixelBayer != 0
	if bayer && in.Height%2 != 0 {
		return errors.New("a flip of a Bayer pattern needs an even height")
	}
	out := in.Dst.Outputs[0]
	result, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	result.CopyProperties(frame)
	widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
	if err != nil {
		return err
	}
	steps := d.PixelSteps()
	for p := range d.Planes() {
		info := planeInfo{steps[p], 0, d.PlaneHeight(p, in.Height), bayer}
		if d.Flags&avutil.PixelBitstream != 0 {
			info.step = 1 // Only the vertical flip supports these formats.
		}
		info.width = widths[p] / info.step
		f.plane(result.Data[p], frame.Data[p], result.Linesize[p], frame.Linesize[p], info)
	}
	if d.Flags&avutil.PixelPalette != 0 {
		copy(result.Data[1], frame.Data[1])
	}
	return out.Push(result)
}

// flipRows copies a plane from bottom to top.
//
// Parameters:
//   - dst, src: the planes.
//   - dstStride, srcStride: the numbers of bytes from one row to the next.
//   - info: the size of the plane.
func flipRows(dst, src []byte, dstStride, srcStride int, info planeInfo) {
	unit := 1
	if info.bayer {
		unit = 2
	}
	size := info.width * info.step
	for y := range info.height {
		from := info.height - unit - y/unit*unit + y%unit
		copy(dst[y*dstStride:][:size], src[from*srcStride:])
	}
}

// flipColumns copies a plane from right to left.
//
// Parameters: refer to [flipRows].
func flipColumns(dst, src []byte, dstStride, srcStride int, info planeInfo) {
	step, width := info.step, info.width
	if info.bayer {
		step, width = 2*step, width/2
	}
	for y := range info.height {
		out, in := dst[y*dstStride:][:width*step], src[y*srcStride:][:width*step]
		switch step {
		case 1:
			reverse(out, in)
		case 2:
			reverse(avutil.View[uint16](out), avutil.View[uint16](in))
		case 4:
			reverse(avutil.View[uint32](out), avutil.View[uint32](in))
		case 8:
			reverse(avutil.View[uint64](out), avutil.View[uint64](in))
		default:
			for x := range width {
				copy(out[x*step:][:step], in[(width-1-x)*step:])
			}
		}
	}
}

// reverse copies values in the opposite order.
//
// Parameters:
//   - dst, src: the values. Their lengths must be equal.
func reverse[T any](dst, src []T) {
	last := len(src) - 1
	for i := range dst {
		dst[i] = src[last-i]
	}
}

// mirror is the horizontal flip.
type mirror struct{ flip }

// Negotiate implements [avfilter.Negotiator].
func (m *mirror) Negotiate() error {
	m.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Flags&(avutil.PixelHardware|avutil.PixelBitstream) == 0 &&
			(d.ChromaShiftX == d.ChromaShiftY || d.Component[0].Plane != d.Component[1].Plane)
	})})
	return nil
}

// setAspect changes the aspect ratio in the properties of the frames.
type setAspect struct {
	context *avfilter.Context
	text    string
	limit   int
	display bool // The ratio is for the picture and not for one pixel.
	ratio   avutil.Rational
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *setAspect) ConfigureOutput(out *avfilter.Link) error {
	in := s.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	aspect, sample := float64(in.Width)/float64(in.Height), 1.0
	if in.SampleAspect.Num != 0 {
		sample = in.SampleAspect.Float()
	}
	v, err := eval.Calculate(s.text, strings.Fields("w h a dar sar hsub vsub"), []float64{
		float64(in.Width), float64(in.Height), aspect, aspect * sample, sample, float64(int(1) << d.ChromaShiftX), float64(int(1) << d.ChromaShiftY),
	})
	s.ratio = avutil.FromFloat(v, s.limit)
	if err != nil {
		// The text can be a ratio with a colon.
		num, den, found := strings.Cut(s.text, ":")
		n, errNum := eval.Calculate(num, nil, nil)
		m, errDen := eval.Calculate(den, nil, nil)
		if !found || errNum != nil || errDen != nil || n < 0 || m < 0 {
			return err
		}
		s.ratio, _ = avutil.Reduce(int64(n), int64(m), int64(s.limit))
	}
	if s.ratio.Num < 0 || s.ratio.Den <= 0 {
		return fmt.Errorf("the aspect ratio %q is not valid", s.text)
	}
	if s.display {
		if s.ratio.Num == 0 {
			// FFmpeg sets the ratio 1:1 for the link and the ratio 0 for the frames.
			s.ratio = avutil.Rational{}
			out.SampleAspect = avutil.Rational{Num: 1, Den: 1}
			return nil
		}
		s.ratio, _ = avutil.Reduce(int64(s.ratio.Num)*int64(in.Height), int64(s.ratio.Den)*int64(in.Width), math.MaxInt32)
	}
	out.SampleAspect = s.ratio
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *setAspect) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (s *setAspect) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	frame.SampleAspect = s.ratio
	return s.context.Outputs[0].Push(frame)
}
