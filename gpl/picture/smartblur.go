// a filter that blurs a picture but not its outlines
// Copyright (c) 2002 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2012 Jeremy Tran
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_smartblur.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/swscale"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "smartblur", Description: "Blur the input video without impacting the outlines.", Timeline: avfilter.GenericTimeline,
		Options: []string{
			"luma_radius", "luma_strength", "luma_threshold", "chroma_radius", "chroma_strength", "chroma_threshold",
			"alpha_radius", "alpha_strength", "alpha_threshold",
		},
		Aliases: map[string]string{
			"lr": "luma_radius", "ls": "luma_strength", "lt": "luma_threshold", "cr": "chroma_radius", "cs": "chroma_strength",
			"ct": "chroma_threshold", "ar": "alpha_radius", "as": "alpha_strength", "at": "alpha_threshold",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			luma := outlineBlur{1, 1, 0, nil}.with(o, "luma", 0)
			chroma := luma.with(o, "chroma", 1)
			return &smartBlur{
				pixels.NewFormatFilter(c, "yuv444p yuva444p yuv422p yuva422p yuv420p yuva420p yuv411p yuv410p yuv440p gray"),
				[4]outlineBlur{luma, chroma, chroma, luma.with(o, "alpha", 1)},
			}, nil
		},
	})
}

// outlineBlur has the settings of the filter smartblur for one plane.
type outlineBlur struct {
	radius, strength float64
	threshold        int // Refer to [outlineBlur.limit].
	blur             *planeBlur
}

// with returns the settings from the options for one type of plane. The defaults are the settings b.
//
// Parameters:
//   - o: the options.
//   - plane: the first part of the names.
//   - extra: how far a value can be below the lowest value. This selects the default.
func (b outlineBlur) with(o *avutil.Options, plane string, extra int) outlineBlur {
	const lowRadius, lowStrength, lowThreshold = 0.1, -1.0, -30
	below := float64(extra)
	if v := roundedFloat(o, plane+"_radius", b.radius, lowRadius-below, 5); v >= lowRadius {
		b.radius = v
	}
	if v := roundedFloat(o, plane+"_strength", b.strength, lowStrength-below, 1); v >= lowStrength {
		b.strength = v
	}
	if v := o.Int(plane+"_threshold", b.threshold, lowThreshold-extra, 30); v >= lowThreshold {
		b.threshold = v
	}
	vector := swscale.GaussianVector(b.radius, 3)
	for i := range vector {
		vector[i] *= b.strength
	}
	vector[len(vector)/2] += 1 - b.strength
	b.blur = newPlaneBlur(swscale.Bicubic, vector)
	return b
}

// roundedFloat reads an option that FFmpeg keeps with 32 bits.
//
// Parameters:
//   - o: the options.
//   - name: the name.
//   - value: the default.
//   - low, high: the limits.
func roundedFloat(o *avutil.Options, name string, value, low, high float64) float64 {
	return float64(float32(o.Float(name, value, low, high)))
}

// limit changes the blurred values where the difference to the source is large or small.
//
// Parameters:
//   - row: the blurred values.
//   - src: the values of the source.
func (b *outlineBlur) limit(row, src []uint8) {
	threshold := b.threshold
	if threshold == 0 {
		return
	}
	src = src[:len(row)]
	for x, v := range row {
		difference := int(src[x]) - int(v)
		sign := 1
		if difference < 0 {
			difference, sign = -difference, -1
		}
		switch {
		case threshold > 0 && difference > 2*threshold, difference <= -threshold:
			row[x] = src[x]
		case threshold > 0 && difference > threshold:
			row[x] = uint8(int(src[x]) - sign*threshold)
		case difference <= -2*threshold:
			row[x] = uint8(int(v) - sign*threshold)
		}
	}
}

// smartBlur blurs or sharpens only the areas with outlines, or only the other areas.
type smartBlur struct {
	pixels.FormatFilter
	planes [4]outlineBlur
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *smartBlur) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	var err error
	drawn := pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		src := pixels.PlaneRows(frame)
		for p, dst := range pixels.PlaneRows(out) {
			b := &s.planes[p]
			if err = b.blur.apply(dst, src[p]); err != nil {
				return
			}
			for y := range dst.Height {
				b.limit(dst.Row(y), src[p].Row(y))
			}
		}
	})
	if err != nil {
		return err
	}
	return drawn
}

// planeBlur blurs planes with 8 bits. It uses the picture scaler with an additional filter.
type planeBlur struct{ scaler *swscale.Context }

// newPlaneBlur returns a blur.
//
// Parameters:
//   - algorithm: the algorithm of the scaler.
//   - vector: the weights for the two directions.
func newPlaneBlur(algorithm swscale.Flags, vector []float64) *planeBlur {
	options := swscale.DefaultOptions()
	options.Flags, options.LumaFilter = algorithm, vector
	return &planeBlur{swscale.New(options)}
}

// apply blurs a plane.
//
// Parameters:
//   - dst: the result.
//   - src: the source. It has the same size as the result.
func (b *planeBlur) apply(dst, src pixels.RowSet) error {
	return b.scaler.Scale(grayPicture(dst), grayPicture(src))
}

// grayPicture returns a picture that uses the memory of a plane.
//
// Parameters:
//   - plane: the plane.
func grayPicture(plane pixels.RowSet) *avutil.Frame {
	return &avutil.Frame{
		Width: plane.Width, Height: plane.Height, PixelFormat: avutil.PixelFormatGRAY8, Data: [][]byte{plane.Data}, Linesize: [4]int{plane.Stride},
	}
}
