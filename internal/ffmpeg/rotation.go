// Automatic rotation of video
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_filter.c and fftools/cmdutils.c in FFmpeg 9.1.

package ffmpeg

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// rotation is the display matrix of the frames from a decoder.
type rotation struct {
	matrix  avcodec.DisplayMatrix // The last matrix. It applies until a different matrix comes. It is zero if there was none.
	present bool                  // The last frame has the matrix.
}

// after returns the state after a frame.
//
// Parameters:
//   - frame: the frame.
func (r rotation) after(frame *avutil.Frame) rotation {
	data, found := avutil.FindFrameData[avcodec.FrameDisplayMatrix](frame.SideData)
	if found {
		r.matrix = data.DisplayMatrix
	}
	r.present = found
	return r
}

// rotates tells if the graph rotates the frames of the input. The filters cannot rotate frames that are in a device.
func (in *graphInput) rotates() bool {
	return in.autorotate && in.kind == avcodec.Video && in.properties.PixelFormat.Descriptor().Flags&avutil.PixelHardware == 0
}

// angle returns the clockwise angle in degrees, from 0 to less than 360. It is not a number if the matrix is not a rotation.
func (r *rotation) angle() float64 {
	angle := -math.Round(r.matrix.Rotation())
	return angle - float64(360*math.Floor(angle/360+0.9/360))
}

// connect adds the filters that rotate and invert the picture.
//
// Parameters:
//   - c: the filters after the source.
//   - log: gets the messages.
func (r *rotation) connect(c *chain, log *cmdutil.Logger) error {
	add := func(condition bool, name string, options map[string]string) error {
		if !condition {
			return nil
		}
		return c.add(name, "autorotate_"+name, options)
	}
	// transpose adds a rotation by 90 degrees.
	transpose := func(flip bool, usual, flipped string) error {
		if flip {
			usual = flipped
		}
		return add(true, "transpose", map[string]string{"dir": usual})
	}
	m, angle := &r.matrix, r.angle()
	if math.Abs(angle-float64(90*math.Round(angle/90))) > 2 {
		log.Print(cmdutil.LogWarning, "Odd rotation angle: %g degrees", angle)
	}
	// near tells if the difference to an angle is less than one degree.
	near := func(value float64) bool { return math.Abs(angle-value) < 1 }
	switch {
	case near(90):
		return transpose(m[3] > 0, "clock", "cclock_flip")
	case near(180):
		if err := add(m[0] < 0, "hflip", nil); err != nil {
			return err
		}
		return add(m[4] < 0, "vflip", nil)
	case near(270):
		return transpose(m[3] < 0, "cclock", "clock_flip")
	case near(0):
		return add(m[4] < 0, "vflip", nil)
	}
	return add(angle > 1, "rotate", map[string]string{"angle": fmt.Sprintf("%f*PI/180", angle)})
}
