// filters that find a color in YUV pictures
// Copyright (c) 2015 Timo Rothenpieler <timo@rothenpieler.org>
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

// Ported to Go from libavfilter/vf_chromakey.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name, description string, hold bool) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: append(keyOptions[:3:3], "yuv"),
			Commands: avfilter.AllOptions,
			Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &chromaKey{context: c, key: parseKey(o), yuv: o.Bool("yuv", false), hold: hold}, nil
			},
		})
	}
	register("chromakey", "Turns a certain color into transparency. Operates on YUV colors.", false)
	register("chromahold", "Turns a certain color range into gray.", true)
}

const (
	// keyFormats are the names of the YUV formats with transparency.
	keyFormats = "yuva420p yuva422p yuva444p " + pixels.YUVAlphaFormats16
	// holdFormats are the names of the formats for the filters that make some colors gray.
	holdFormats = "yuv420p yuv422p yuv444p yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv444p12 yuv422p12 yuv420p12 " +
		"yuv444p14 yuv422p14 yuv420p14 yuv420p16 yuv422p16 yuv444p16 " + keyFormats
)

// chromaKey makes a color transparent, or it makes all other colors gray. It compares only the chroma.
type chromaKey struct {
	key
	context *avfilter.Context
	yuv     bool // The color of the user is in YUV.
	hold    bool // Make the other colors gray.
	u, v    int  // The chroma of the key.
	middle  int  // The chroma of gray.
	limit   int  // The largest value.

	// distances has the distances of the chroma in the rows above, at and below the current row.
	distances [3][]float64
}

// Negotiate implements [avfilter.Negotiator].
func (k *chromaKey) Negotiate() error {
	names := keyFormats
	if k.hold {
		names = holdFormats
	}
	k.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (k *chromaKey) ConfigureOutput(out *avfilter.Link) error {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	k.middle, k.limit = 1<<(depth-1), 1<<depth-1
	k.u, k.v = int(k.color[1]), int(k.color[2])
	if !k.yuv {
		r, g, b := int(k.color[0]), int(k.color[1]), int(k.color[2])
		k.u = (-173*r-339*g+512*b+511)>>10 + 128
		k.v = (512*r-429*g-83*b+511)>>10 + 128
	}
	k.u, k.v = k.u<<(depth-8), k.v<<(depth-8)
	if !k.hold {
		out.Color.Alpha = avutil.AlphaStraight
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *chromaKey) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(k.context, frame, func(frame *avutil.Frame) {
		wide := k.limit > 255
		switch {
		case k.hold && wide:
			holdChroma[uint16](k, frame)
		case k.hold:
			holdChroma[uint8](k, frame)
		case wide:
			keyChroma[uint16](k, frame)
		default:
			keyChroma[uint8](k, frame)
		}
		if !k.hold {
			frame.Color.Alpha = k.context.Outputs[0].Color.Alpha
		}
	})
}

// distance returns the distance between a color and the key.
//
// Parameters:
//   - u, v: the chroma of the color.
func (k *chromaKey) distance(u, v int) float64 {
	u, v = u-k.u, v-k.v
	limit := float64(k.limit)
	return math.Sqrt(float64(u*u+v*v) / (2 * float64(limit*limit)))
}

// part returns the part of the effect for a distance. It is zero for the key color, and one for a different color.
//
// Parameters:
//   - distance: the distance.
func (k *chromaKey) part(distance float64) float64 {
	switch {
	case k.blend > 0.0001:
		return min(max((distance-float64(k.similarity))/float64(k.blend), 0), 1)
	case distance > float64(k.similarity):
		return 1
	}
	return 0
}

// keyChroma calculates the alpha from the mean distance of a pixel and the 8 pixels around it.
//
// Parameters:
//   - k: the filter.
//   - frame: the picture.
func keyChroma[T uint8 | uint16](k *chromaKey, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	columns, _ := pixels.PlaneSize(frame, 1)
	for i := range k.distances {
		k.distances[i] = make([]float64, columns)
	}
	load := func(dst []float64, y int) {
		row := y >> d.ChromaShiftY
		u, v := pixels.PlaneRow[T](frame, 1, row, columns), pixels.PlaneRow[T](frame, 2, row, columns)
		for i := range dst {
			dst[i] = k.distance(int(u[i]), int(v[i]))
		}
	}
	load(k.distances[2], 0)

	// FFmpeg does not change the elements for pixels out of the picture. They keep the values from the pixel before.
	var near [9]float64
	for y := range frame.Height {
		k.distances = [3][]float64{k.distances[1], k.distances[2], k.distances[0]}
		if y+1 < frame.Height {
			load(k.distances[2], y+1)
		}
		alphas := pixels.PlaneRow[T](frame, 3, y, frame.Width)
		for x := range alphas {
			sum := 0.0
			for i := range 3 {
				line := near[3*i:][:3]
				if y+i > 0 && y+i <= frame.Height {
					row := k.distances[i]
					if x > 0 {
						line[0] = row[(x-1)>>d.ChromaShiftX]
					}
					line[1] = row[x>>d.ChromaShiftX]
					if x+1 < frame.Width {
						line[2] = row[(x+1)>>d.ChromaShiftX]
					}
				}
				sum = sum + line[0] + line[1] + line[2]
			}
			alphas[x] = T(k.part(sum/9) * float64(k.limit))
		}
	}
}

// holdChroma makes the colors that are different from the key gray.
//
// Parameters:
//   - k: the filter.
//   - frame: the picture.
func holdChroma[T uint8 | uint16](k *chromaKey, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	columns := frame.Width >> d.ChromaShiftX
	for y := range frame.Height >> d.ChromaShiftY {
		us, vs := pixels.PlaneRow[T](frame, 1, y, columns), pixels.PlaneRow[T](frame, 2, y, columns)
		for x, u := range us {
			part := 1 - k.part(k.distance(int(u), int(vs[x])))
			if part == 1 {
				continue
			}
			us[x] = T(float64(k.middle) + float64(float64(int(u)-k.middle)*part))
			vs[x] = T(float64(k.middle) + float64(float64(int(vs[x])-k.middle)*part))
		}
	}
}
