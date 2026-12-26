// zone plate source
// Copyright (c) 2007 Nicolas George <nicolas.george@normalesup.org>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavfilter/vsrc_testsrc.c in FFmpeg 9.1.

package source

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register(kind{
		name: "zoneplate", description: "Generate zone-plate.",
		last: append([]string{"precision"}, phaseNames...),
		formats: func() avfilter.Formats {
			formats := pixels("yuv444p yuv444p9 yuv444p10 yuv444p12 yuv444p14 yuv444p16")()
			formats.Ranges = avfilter.NewList(avutil.RangeFull)
			return formats
		},
		make: func(o *avutil.Options) painter {
			z := &zonePlate{precision: o.Int("precision", 10, 4, 16)}
			for i, name := range phaseNames {
				z.phases[i] = int32(o.Int(name, 0, math.MinInt32, math.MaxInt32))
			}
			return z
		},
	})
}

// These are the indexes of the phases in [zonePlate]. The names tell which coordinates change a phase: X, Y and the time T.
const (
	offsetX = iota
	offsetY
	offsetT
	phase0
	phaseX
	phaseY
	phaseT
	phaseXT
	phaseYT
	phaseXY
	phaseX2
	phaseY2
	phaseT2
	phaseU
	phaseV
	phaseCount
)

// phaseNames has the names of the options.
var phaseNames = []string{"xo", "yo", "to", "k0", "kx", "ky", "kt", "kxt", "kyt", "kxy", "kx2", "ky2", "kt2", "ku", "kv"}

// zonePlate draws a sine wave. A polynomial of the position and the time gives its phase.
type zonePlate struct {
	precision int // The number of bits for the phase of a full wave.
	phases    [phaseCount]int32
	draw      func(z *zonePlate, frame *avutil.Frame, time int32)
	wave      []uint16
}

// configure implements [painter].
func (z *zonePlate) configure(g *generator, out *avfilter.Link) error {
	if g.width < 2 {
		return errors.New("the width of a zone plate must be 2 or more")
	}
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	z.wave = make([]uint16, 1<<z.precision)
	largest := float32(int(1)<<depth - 1)
	for i := range z.wave {
		sine := libm.Sin32(float32(2 * math.Pi * float64(i) / float64(len(z.wave))))
		z.wave[i] = uint16(math.RoundToEven(float64(largest * (0.5 + float32(0.5*sine)))))
	}
	z.draw = drawWave[uint8]
	if depth > 8 {
		z.draw = drawWave[uint16]
	}
	return nil
}

// paint implements [painter].
func (z *zonePlate) paint(g *generator, frame *avutil.Frame) { z.draw(z, frame, int32(g.pts)) }

// drawWave draws a picture. The phases are 32-bit integers that can overflow, as in FFmpeg.
//
// Parameters:
//   - z: the settings.
//   - frame: the picture.
//   - time: the number of the picture.
func drawWave[T uint8 | uint16](z *zonePlate, frame *avutil.Frame, time int32) {
	k, mask := &z.phases, int32(len(z.wave)-1)
	time += k[offsetT]
	width, height := int32(frame.Width), int32(frame.Height)
	left, top := -(width/2)-k[offsetX], -(height/2)-k[offsetY]
	scaleXY, scaleX2 := 0xffff/(width/2), 0xffff/width
	forTime := k[phase0] + k[phaseT]*time + k[phaseT2]*time*time>>1
	stepX := k[phaseX] + k[phaseXT]*time
	for row := range height {
		var planes [3][]T
		for p := range planes {
			planes[p] = avutil.View[T](frame.Data[p][int(row)*frame.Linesize[p]:])[:width]
		}
		y := top + row
		forRow := forTime + (row+1)*(k[phaseY]+k[phaseYT]*time) + k[phaseY2]*y*y/height
		stepXY := k[phaseXY] * y * scaleXY
		phaseXY := stepXY * left
		for column := range width {
			x := left + column
			phaseXY += stepXY
			phase := forRow + (column+1)*stepX + phaseXY>>16 + k[phaseX2]*x*x*scaleX2>>16
			planes[0][column] = T(z.wave[phase&mask])
			planes[1][column] = T(z.wave[(phase+k[phaseU])&mask])
			planes[2][column] = T(z.wave[(phase+k[phaseV])&mask])
		}
	}
}
