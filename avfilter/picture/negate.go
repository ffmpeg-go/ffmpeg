// filter that makes a negative picture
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

// Ported to Go from libavfilter/vf_negate.c in FFmpeg 9.1.

package picture

import (
	"encoding/binary"
	"errors"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "negate", Description: "Negate input video.", Options: []string{"components", "negate_alpha"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			n := &negate{context: c, alpha: o.Bool("negate_alpha", false)}
			n.selected = avutil.Flags(o, "components", negateAll, map[string]negateFlags{
				"r": negateRed, "g": negateGreen, "b": negateBlue, "a": negateAlpha, "y": negateLuma, "u": negateU, "v": negateV,
			})
			return n, nil
		},
	})
}

// negateFlags is a set of components.
type negateFlags int

const (
	negateRed negateFlags = 1 << iota
	negateGreen
	negateBlue
	negateAlpha
	negateLuma
	negateU
	negateV

	negateAll = negateRed | negateGreen | negateBlue | negateLuma | negateU | negateV
)

// negate replaces each value with the difference to the largest value. It changes the bits of 8 bytes at the same time.
type negate struct {
	context  *avfilter.Context
	selected negateFlags
	alpha    bool
	// masks has the bits to change in the bytes of each plane. The number of bytes in a pixel is always a divisor of 24.
	masks [4][24]byte
}

// Negotiate implements [avfilter.Negotiator].
func (n *negate) Negotiate() error {
	n.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		pixels.YUVFormats8 + pixels.YUVFormats16 + "yuva444p10 yuva422p10 yuva420p10 yuva444p12 yuva422p12 yuva444p16 yuva422p16 yuva420p16 " +
			"argb rgba abgr bgra rgb24 bgr24 rgb48 rgba64 bgr48 bgra64 gbrp gbrap gbrp9 gbrp10 gbrap10 gbrap14 gbrp12 gbrp14 " +
			"gbrp16 gbrap12 gbrap16 " + pixels.GrayFormats)...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (n *negate) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	rgb, planar := d.Flags&avutil.PixelRGB != 0, d.Flags&avutil.PixelPlanar != 0
	flags := [4]negateFlags{negateLuma, negateU, negateV, negateAlpha}
	if rgb {
		flags = [4]negateFlags{negateRed, negateGreen, negateBlue, negateAlpha}
	}
	available := negateFlags(0)
	n.masks = [4][24]byte{}
	for i, component := range d.Component[:d.Components] {
		available |= flags[i]
		selected := n.selected&flags[i] != 0
		if planar && i == 3 && n.selected == negateAll {
			selected = n.alpha // The option has an effect only on planar formats, as in FFmpeg.
		}
		if !selected {
			continue
		}
		mask := &n.masks[component.Plane]
		for at := component.Offset; at < len(mask); at += component.Step {
			if component.Depth > 8 {
				binary.NativeEndian.PutUint16(mask[at:], 1<<component.Depth-1)
			} else {
				mask[at] = 255
			}
		}
	}
	if n.selected != negateAll && n.selected&^available != 0 {
		return errors.New("the pixel format does not have the selected components")
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (n *negate) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	d := in.PixelFormat.Descriptor()
	widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
	if err != nil {
		return err
	}
	return pixels.Edit(n.context, frame, func(frame *avutil.Frame) {
		for p := range d.Planes() {
			if n.masks[p] == [24]byte{} {
				continue
			}
			for y := range d.PlaneHeight(p, frame.Height) {
				invert(frame.Data[p][y*frame.Linesize[p]:][:widths[p]], &n.masks[p])
			}
		}
	})
}

// invert changes the selected bits of a row.
//
// Parameters:
//   - row: the bytes.
//   - mask: the bits. The function uses it again for each group of 24 bytes.
func invert(row []byte, mask *[24]byte) {
	order := binary.NativeEndian
	a, b, c := order.Uint64(mask[:8]), order.Uint64(mask[8:16]), order.Uint64(mask[16:])
	for len(row) >= 24 {
		group := row[:24]
		order.PutUint64(group, order.Uint64(group)^a)
		order.PutUint64(group[8:], order.Uint64(group[8:])^b)
		order.PutUint64(group[16:], order.Uint64(group[16:])^c)
		row = row[24:]
	}
	for i := range row {
		row[i] ^= mask[i]
	}
}
