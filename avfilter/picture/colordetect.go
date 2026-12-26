// The filter colordetect.
// Copyright (c) 2025 Niklas Haas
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

// Ported to Go from libavfilter/vf_colordetect.c and libavfilter/vf_colordetectdsp.h in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the properties that the filter colordetect can find.
const (
	detectRange = 1 << iota
	detectAlpha
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "colordetect", Description: "Detect video color properties.", Options: []string{"mode", "threshold"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &colorDetector{
				context:   c,
				mode:      avutil.Flags(o, "mode", detectRange|detectAlpha, map[string]int{"color_range": detectRange, "alpha_mode": detectAlpha, "all": detectRange | detectAlpha}),
				threshold: float32(o.Float("threshold", 0.001, 0, 0.05)),
			}, nil
		},
	})
}

// alphaKind tells what the alpha values show. A larger number is more certain.
type alphaKind int

const (
	alphaNone        alphaKind = iota // The format has no alpha.
	alphaOpaque                       // All pixels are opaque.
	alphaTransparent                  // Some pixels are transparent.
	alphaStraight                     // Some colors are too large. Thus the program that made them did not multiply them with the alpha.
)

// String implements [fmt.Stringer].
func (a alphaKind) String() string {
	return [...]string{"none", "opaque", "undetermined", "straight"}[a]
}

// colorDetector examines the values of all frames. At the end, it shows the properties of the video.
type colorDetector struct {
	context   *avfilter.Context
	mode      int
	threshold float32 // The part of the full range that a value can be too large or too small.

	format     *avutil.PixelDescriptor
	low, high  int  // The limits of the usual (MPEG) range.
	full       bool // The video uses the full range.
	alphaPlane int
	alpha      alphaKind
	// A color is too large for its alpha if color*colorScale - offset is larger than alpha*alphaScale.
	colorScale, alphaScale, offset int64
}

// Negotiate implements [avfilter.Negotiator].
func (d *colorDetector) Negotiate() error {
	const excluded = avutil.PixelPalette | avutil.PixelHardware | avutil.PixelBitstream | avutil.PixelFloat | avutil.PixelBayer | avutil.PixelXYZ
	d.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(f *avutil.PixelDescriptor) bool {
		return f.Flags&avutil.PixelPlanar != 0 && f.Flags&excluded == 0
	})})
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*colorDetector) AcceptsAllSizes() {}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *colorDetector) ConfigureOutput(*avfilter.Link) error {
	in := d.context.Inputs[0]
	d.format = in.PixelFormat.Descriptor()
	depth := d.format.Component[0].Depth
	limit := int(1)<<depth - 1
	threshold := int(math.RoundToEven(float64(d.threshold * float32(limit))))
	low, high := 16<<(depth-8), 235<<(depth-8)
	d.low, d.high = max(low-threshold, 0), min(high+threshold, limit)
	d.colorScale, d.alphaScale, d.offset = int64(limit), int64(high-low), int64(limit*(low+threshold)+1<<(depth-1))
	if in.Color.Range == avutil.RangeFull {
		d.colorScale, d.alphaScale, d.offset = 1, 1, int64(threshold)
	}
	d.full = d.format.Flags&avutil.PixelRGB != 0
	if d.format.Flags&avutil.PixelAlpha != 0 {
		d.alpha, d.alphaPlane = alphaOpaque, d.format.Component[d.format.Components-1].Plane
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *colorDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if d.format.Component[0].Depth > 8 {
		examineColors[uint16](d, frame)
	} else {
		examineColors[uint8](d, frame)
	}
	return d.context.Outputs[0].Push(frame)
}

// examineColors examines one frame. It stops when the result cannot change.
//
// Parameters:
//   - d: the filter.
//   - frame: the frame.
func examineColors[T uint8 | uint16](d *colorDetector, frame *avutil.Frame) {
	if d.mode&detectRange != 0 {
		for y := 0; y < frame.Height && !d.full; y++ {
			d.full = isOutside(pixels.PlaneRow[T](frame, 0, y, frame.Width), T(d.low), T(d.high))
		}
	}
	if d.mode&detectAlpha == 0 || d.alpha == alphaNone {
		return
	}
	planes, opaque := 1, T(1<<d.format.Component[0].Depth-1)
	if d.format.Flags&avutil.PixelRGB != 0 {
		planes = 3
	}
	for plane := range planes {
		for y := 0; y < frame.Height && d.alpha != alphaStraight; y++ {
			alpha := pixels.PlaneRow[T](frame, d.alphaPlane, y, frame.Width)
			if d.alpha == alphaOpaque && isOutside(alpha, opaque, opaque) {
				d.alpha = alphaTransparent
			}
			if isStraight(d, pixels.PlaneRow[T](frame, plane, y, frame.Width), alpha) {
				d.alpha = alphaStraight
			}
		}
	}
}

// isOutside tells if a row has a value that is not in a range.
//
// Parameters:
//   - row: the values.
//   - low, high: the limits of the range.
func isOutside[T uint8 | uint16](row []T, low, high T) bool {
	for _, v := range row {
		if v < low || v > high {
			return true
		}
	}
	return false
}

// isStraight tells if a row has a color that is too large for its alpha.
//
// Parameters:
//   - d: the filter.
//   - colors: the colors.
//   - alpha: the alpha values.
func isStraight[T uint8 | uint16](d *colorDetector, colors, alpha []T) bool {
	colorScale, alphaScale, offset := d.colorScale, d.alphaScale, d.offset
	alpha = alpha[:len(colors)]
	for x, v := range colors {
		if int64(v)*colorScale-offset > int64(alpha[x])*alphaScale {
			return true
		}
	}
	return false
}

// Close implements [avfilter.Closer]. It shows the result.
func (d *colorDetector) Close() {
	if d.mode == 0 || d.format == nil {
		return
	}
	d.context.Log("Detected color properties:")
	if d.mode&detectRange != 0 {
		text := "undetermined"
		if d.full {
			text = "JPEG / full range"
		}
		d.context.Log("  Color range: %s", text)
	}
	if d.mode&detectAlpha != 0 {
		d.context.Log("  Alpha mode: %s", d.alpha)
	}
	d.format = nil
}
