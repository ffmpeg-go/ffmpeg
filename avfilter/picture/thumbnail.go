// a filter that selects typical frames
// Copyright (c) 2011 Smartjog S.A.S, Clément Bœsch <clement.boesch@smartjog.com>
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

// Ported to Go from libavfilter/vf_thumbnail.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the levels of FFmpeg for messages.
const (
	logQuiet   = -8
	logInfo    = 32
	logVerbose = 40
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "thumbnail", Description: "Select the most representative frame in a given sequence of consecutive frames.",
		Options: []string{"n", "log"}, Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			level := o.NamedInt("log", logInfo, math.MinInt32, math.MaxInt32,
				map[string]int{"quiet": logQuiet, "info": logInfo, "verbose": logVerbose})
			return &thumbnail{
				context: c, count: o.Int("n", 100, 2, math.MaxInt32), quiet: level == logQuiet || level > logInfo,
			}, nil
		},
	})
}

// histogram has the number of pixels for each value of up to three components. If the values have more than 8 bits, it
// uses the 8 most significant bits.
type histogram [3][256]int32

// candidate is a frame that the filter thumbnail can select.
type candidate struct {
	frame     *avutil.Frame
	histogram histogram
}

// thumbnail divides the video into groups of frames. From each group, it sends the frame whose histogram is nearest to
// the mean histogram.
type thumbnail struct {
	context *avfilter.Context
	count   int // The number of frames in a group.
	quiet   bool
	frames  []candidate
}

// Negotiate implements [avfilter.Negotiator].
func (t *thumbnail) Negotiate() error {
	t.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		if packedColors(d) {
			return true
		}
		colors, depth := d.Components, d.Component[0].Depth
		if d.HasAlpha() {
			colors--
		}
		return (colors == 1 || d.Flags&avutil.PixelPlanar != 0) && d.Flags&(avutil.PixelFloat|avutil.PixelBitstream) == 0 &&
			(depth <= 8 || depth <= 16 && d.Flags&avutil.PixelBigEndian == 0) &&
			(d.Components < 3 || d.Component[1].Plane != d.Component[2].Plane)
	})})
	return nil
}

// packedColors tells if a format has the components red, green and blue with 8 bits each in one plane.
//
// Parameters:
//   - d: the description of the format.
func packedColors(d *avutil.PixelDescriptor) bool {
	return d.Flags&avutil.PixelRGB != 0 && d.Flags&(avutil.PixelPlanar|avutil.PixelPalette|avutil.PixelBayer) == 0 &&
		d.Component[0].Depth == 8 && d.Component[1].Depth == 8
}

// Close implements [avfilter.Closer].
func (t *thumbnail) Close() {
	for _, c := range t.frames {
		c.frame.Release()
	}
	t.frames = nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *thumbnail) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	t.frames = append(t.frames, candidate{frame: frame})
	t.frames[len(t.frames)-1].histogram.count(frame)
	if len(t.frames) < t.count {
		return nil
	}
	return t.sendBest()
}

// RequestFrame implements [avfilter.Requester].
func (t *thumbnail) RequestFrame(*avfilter.Link) error {
	err := t.context.Inputs[0].RequestFrame()
	if err == io.EOF && len(t.frames) > 0 {
		return t.sendBest()
	}
	return err
}

// sendBest sends the best frame of the group and removes the other ones.
func (t *thumbnail) sendBest() error {
	index := bestCandidate(t.frames)
	frame := t.frames[index].frame.Share()
	if !t.quiet {
		t.context.Log("frame id #%d (pts_time=%f) selected from a set of %d images",
			index, t.context.Inputs[0].PTSSeconds(frame.PTS), len(t.frames))
	}
	t.Close()
	return t.context.Outputs[0].Push(frame)
}

// bestCandidate returns the index of the frame whose histogram has the smallest squared distance to the mean histogram.
//
// Parameters:
//   - frames: the frames.
func bestCandidate(frames []candidate) int {
	var mean [3][256]float64
	for i := range mean {
		for j := range mean[i] {
			sum := 0
			for k := range frames {
				sum += int(frames[k].histogram[i][j])
			}
			mean[i][j] = float64(sum) / float64(len(frames))
		}
	}
	best, smallest := 0, math.Inf(1)
	for k := range frames {
		distance := 0.0
		for i := range mean {
			for j, m := range mean[i] {
				difference := m - float64(frames[k].histogram[i][j])
				distance += float64(difference * difference)
			}
		}
		if distance < smallest {
			best, smallest = k, distance
		}
	}
	return best
}

// count adds the pixels of a picture. It does not include alpha.
//
// Parameters:
//   - frame: the picture.
func (h *histogram) count(frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	if packedColors(d) {
		h.countPacked(frame, d)
		return
	}
	planes, depth := d.Planes(), d.Component[0].Depth
	if d.HasAlpha() {
		planes--
	}
	for plane := range planes {
		if depth > 8 {
			countPlane[uint16](&h[plane], frame, plane, depth-8)
		} else {
			countPlane[uint8](&h[plane], frame, plane, 0)
		}
	}
}

// countPacked adds the pixels of a packed RGB picture. The components are in the order of their bytes.
//
// Parameters:
//   - frame: the picture.
//   - d: the description of its format.
func (h *histogram) countPacked(frame *avutil.Frame, d *avutil.PixelDescriptor) {
	step, first := d.Component[0].Step, min(d.Component[0].Offset, d.Component[2].Offset)
	for y := range frame.Height {
		row := pixels.PlaneRow[uint8](frame, 0, y, frame.Width*step)
		for ; len(row) >= step; row = row[step:] {
			pixel := row[first:][:3]
			h[0][pixel[0]]++
			h[1][pixel[1]]++
			h[2][pixel[2]]++
		}
	}
}

// countPlane adds the values of a plane.
//
// Parameters:
//   - counts: the number of pixels for each value.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - shift: the number of low bits to ignore.
func countPlane[T uint8 | uint16](counts *[256]int32, frame *avutil.Frame, plane, shift int) {
	// The adjacent pixels frequently have the same value. Two tables prevent that each addition waits for the previous one.
	var odd [256]int32
	width, height := pixels.PlaneSize(frame, plane)
	for y := range height {
		row := pixels.PlaneRow[T](frame, plane, y, width)
		for ; len(row) >= 2; row = row[2:] {
			counts[uint8(row[0]>>(shift&15))]++
			odd[uint8(row[1]>>(shift&15))]++
		}
		if len(row) > 0 {
			counts[uint8(row[0]>>(shift&15))]++
		}
	}
	for i, n := range odd {
		counts[i] += n
	}
}
