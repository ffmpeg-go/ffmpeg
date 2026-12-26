// The filter vmafmotion.
// Copyright (c) 2017 Ronald S. Bultje <rsbultje@gmail.com>
// Copyright (c) 2017 Ashish Pratap Singh <ashk43712@gmail.com>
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

// Ported to Go from libavfilter/vf_vmafmotion.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "vmafmotion", Description: "Calculate the VMAF Motion score.", Options: []string{"stats_file"},
		Inputs: []avfilter.Pad{{Name: "reference", Type: avutil.MediaVideo}}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			file, err := avfilter.OpenReport(o.String("stats_file", ""))
			return &motionScore{context: c, file: file}, err
		},
	})
}

// motionScore measures the motion in a video. The score is the mean difference between two successive blurred pictures.
type motionScore struct {
	context *avfilter.Context
	file    io.WriteCloser // Receives the score of each frame, or nil.
	last    []uint16       // The blurred values of the last picture.
	column  []uint16       // A row after the vertical filter, with a border on each side.
	frames  int
	sum     float64 // The sum of the scores.
}

// Negotiate implements [avfilter.Negotiator].
func (m *motionScore) Negotiate() error {
	const excluded = avutil.PixelRGB | avutil.PixelHardware | avutil.PixelBitstream | avutil.PixelPalette
	m.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		depth := d.Component[0].Depth
		return d.Flags&excluded == 0 && (d.Flags&avutil.PixelPlanar != 0 || d.Components == 1) && (depth == 8 || depth == 10)
	})})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *motionScore) ConfigureOutput(*avfilter.Link) error {
	in := m.context.Inputs[0]
	if in.Width < 3 || in.Height < 3 {
		return errors.New("the picture must have a minimum of 3 columns and 3 rows")
	}
	m.last, m.column = make([]uint16, in.Width*in.Height), make([]uint16, in.Width+2*motionBorder)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *motionScore) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	var difference int
	if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
		difference = measureMotion[uint16](m, frame, 10)
	} else {
		difference = measureMotion[uint8](m, frame, 8)
	}
	score := 0.0
	if m.frames > 0 {
		score = float64(difference) / float64(frame.Width*frame.Height<<(motionBits-8))
	}
	m.frames++
	m.sum += score
	frame.Metadata.Set("lavfi.vmafmotion.score", fmt.Sprintf("%0.2f", float32(score)))
	if m.file != nil {
		if _, err := fmt.Fprintf(m.file, "n:%d motion:%0.2f\n", m.frames, score); err != nil {
			return err
		}
	}
	return m.context.Outputs[0].Push(frame)
}

// Close implements [avfilter.Closer].
func (m *motionScore) Close() {
	if m.frames > 0 {
		m.context.Log("VMAF Motion avg: %.3f", m.sum/float64(m.frames))
		m.frames = 0
	}
	if m.file != nil {
		if err := m.file.Close(); err != nil {
			m.context.Log("the results are not complete: %v", err)
		}
		m.file = nil
	}
}

const (
	motionBorder = 2  // The number of values on each side of a value that the blur uses.
	motionBits   = 15 // The number of bits after the binary point in the factors.
)

// These are the factors of the blur for the distances 0, 1 and 2.
const motionFactor0, motionFactor1, motionFactor2 = 13193, 8002, 1785

// measureMotion blurs a picture. The result is the sum of the differences between this picture and the last one.
//
// Parameters:
//   - m: the filter. The function replaces the last picture.
//   - frame: the picture.
//   - shift: the number of bits to remove after the vertical filter.
func measureMotion[T uint8 | uint16](m *motionScore, frame *avutil.Frame, shift int) (difference int) {
	width, height := frame.Width, frame.Height
	row := func(y int) []T { return pixels.PlaneRow[T](frame, 0, mirrorIndex(y, height), width) }
	padded := m.column
	for y := range height {
		above2, above1, center, below1, below2 := row(y-2), row(y-1), row(y), row(y+1), row(y+2)
		column := padded[motionBorder:][:width]
		for x := range column {
			sum := motionFactor0*uint32(center[x]) + motionFactor1*(uint32(above1[x])+uint32(below1[x])) + motionFactor2*(uint32(above2[x])+uint32(below2[x]))
			column[x] = uint16(sum >> shift)
		}
		for x := range motionBorder {
			padded[x], padded[motionBorder+width+x] = column[mirrorIndex(x-motionBorder, width)], column[mirrorIndex(width+x, width)]
		}
		last := m.last[y*width:][:width]
		a, b, c, d, e := padded[:width], padded[1:][:width], padded[2:][:width], padded[3:][:width], padded[4:][:width]
		for x, old := range last {
			v := int32((motionFactor0*uint32(c[x]) + motionFactor1*(uint32(b[x])+uint32(d[x])) + motionFactor2*(uint32(a[x])+uint32(e[x]))) >> motionBits)
			difference += int(distance(v, int32(old)))
			last[x] = uint16(v)
		}
	}
	return difference
}

// mirrorIndex returns the position of the value that replaces a value outside the picture.
//
// Parameters:
//   - v: the position. Its distance from the picture must be smaller than the size.
//   - size: the width or the height of the picture.
func mirrorIndex(v, size int) int {
	if v = max(v, -v); v >= size {
		return 2*size - v - 1
	}
	return v
}
