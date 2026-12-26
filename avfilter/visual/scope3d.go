// filter that shows the waves of sound in three dimensions
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/avf_a3dscope.c in FFmpeg 9.1.

package visual

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register(kind{
		name: "a3dscope", description: "Convert input audio to 3d scope video output.",
		options: []string{"fov", "roll", "pitch", "yaw", "xzoom", "yzoom", "zzoom", "xpos", "ypos", "zpos", "length"},
		size:    [2]int{1280, 720}, samples: []avutil.SampleFormat{avutil.SampleFloatPlanar},
		make: func(o *avutil.Options) (painter, error) {
			number := func(name string, value, low, high float64) float32 { return float32(o.Float(name, value, low, high)) }
			return &scope3D{
				fieldOfView: number("fov", 90, 40, 150),
				roll:        number("roll", 0, -180, 180), pitch: number("pitch", 0, -180, 180), yaw: number("yaw", 0, -180, 180),
				zoom:   [3]float32{number("xzoom", 1, .01, 10), number("yzoom", 1, .01, 10), number("zzoom", 1, .01, 10)},
				eye:    [3]float32{number("xpos", 0, -60, 60), number("ypos", 0, -60, 60), number("zpos", 0, -60, 60)},
				length: o.Int("length", 15, 1, 60),
			}, nil
		},
	})
}

// scope3D is the painter of a3dscope. The camera looks along the time axis, and each channel has its own plane.
type scope3D struct {
	fieldOfView, roll, pitch, yaw float32 // The angles of the camera in degrees.
	zoom, eye                     [3]float32
	length                        int // The number of frames in a picture.

	samples               int     // The number of samples in a full frame.
	halfWidth, halfHeight float32 // The center of the picture.
	projection            matrix4
	sounds                []*avutil.Frame // The last frames. The newest frame is the first.
}

// matrix4 changes a row vector with four elements.
type matrix4 [4][4]float32

// configure implements [painter].
func (p *scope3D) configure(s *screen, _ *avfilter.Link) error {
	p.samples = s.samples
	p.halfWidth, p.halfHeight = float32(s.width-1)*.5, float32(s.height-1)*.5
	const near, far = .1, 1000000
	scale := 1 / libm.Tan32(float32(float64(p.fieldOfView*.5)*math.Pi/180))
	perspective := matrix4{
		{scale * (p.halfWidth / p.halfHeight)}, {1: scale},
		{2: -(float32(far) + float32(near)) / (float32(far) - float32(near)), 3: -1},
		{2: -(float32(near) * float32(far)) / (float32(far) - float32(near))},
	}
	view := p.view()
	p.projection = perspective.multiply(&view)
	return nil
}

// view returns the matrix for the position and the angles of the camera.
func (p *scope3D) view() matrix4 {
	turn := func(degrees float32) (sin, cos float32) {
		angle := float32(float64(degrees) * math.Pi / 180)
		return libm.Sin32(angle), libm.Cos32(angle)
	}
	sr, cr := turn(p.roll)
	sp, cp := turn(p.pitch)
	sy, cy := turn(p.yaw)
	x := matrix4{{p.zoom[0]}, {1: cy, 2: -sy}, {1: sy, 2: cy}, {3: 1}}
	y := matrix4{{cp, 0, sp}, {1: p.zoom[1]}, {-sp, 0, cp}, {3: 1}}
	z := matrix4{{cr, -sr}, {sr, cr}, {2: p.zoom[2]}, {3: 1}}
	m := x.multiply(&y)
	m = z.multiply(&m)
	for i := range 3 {
		m[3][i] = -(float32(m[i][0]*p.eye[0]) + float32(m[i][1]*p.eye[1]) + float32(m[i][2]*p.eye[2]))
	}
	return m
}

// multiply returns the matrix that has the effect of this matrix and then of a different matrix.
//
// Parameters:
//   - next: the matrix.
func (m *matrix4) multiply(next *matrix4) (result matrix4) {
	for i := range m {
		result[i] = next.apply(m[i])
	}
	return result
}

// apply multiplies a vector by the matrix.
//
// Parameters:
//   - v: the vector.
func (m *matrix4) apply(v [4]float32) (d [4]float32) {
	for i := range d {
		d[i] = float32(v[0]*m[0][i]) + float32(v[1]*m[1][i]) + float32(v[2]*m[2][i]) + float32(v[3]*m[3][i])
	}
	return d
}

// paint implements [painter].
func (p *scope3D) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	picture, err := s.newPicture(sound.PTS)
	if err != nil {
		return nil, err
	}
	if len(p.sounds) == p.length {
		p.sounds[len(p.sounds)-1].Release()
		p.sounds = p.sounds[:len(p.sounds)-1]
	}
	p.sounds = append([]*avutil.Frame{sound.Share()}, p.sounds...)
	for age := len(p.sounds) - 1; age >= 0; age-- {
		for c := range sound.Layout.Channels {
			p.drawChannel(picture, avutil.View[float32](p.sounds[age].Data[c])[:p.sounds[age].Samples], age, c, sound.Layout.Channels)
		}
	}
	return picture, nil
}

// scopeColor returns the color of a channel.
//
// Parameters:
//   - c: the channel.
//   - last: the index of the last channel.
func scopeColor(c, last int) [3]int32 {
	if last == 0 {
		// FFmpeg divides by zero and then converts the result to this integer.
		return [3]int32{math.MinInt32, math.MinInt32, math.MinInt32}
	}
	position := float32(c) / float32(last)
	angle := float32(float64(position) * math.Pi)
	return [3]int32{
		int32(128 + float32(127*libm.Sin32(angle))), int32(128 + float32(127*float32(c))/float32(last)), int32(128 + float32(127*libm.Cos32(angle))),
	}
}

// drawChannel draws the samples of one frame. The oldest sample is the first, because the new samples are in front of it.
//
// Parameters:
//   - picture: the picture.
//   - samples: the samples.
//   - age: the number of newer frames.
//   - c, channels: the channel and the number of channels.
func (p *scope3D) drawChannel(picture *avutil.Frame, samples []float32, age, c, channels int) {
	color := scopeColor(c, channels-1)
	unit := 1 / float32(p.samples)
	plane := float32(c) - float32(float32(channels-1)*.5)
	width, height := float32(picture.Width), float32(picture.Height)
	for i := range samples {
		value, time := samples[len(samples)-1-i], -.1+float32(float32(-(p.samples*age+i))*unit)
		// This is the multiplication of the vector (value, plane, time, 1) by the matrix without the third element.
		m := &p.projection
		dx := float32(value*m[0][0]) + float32(plane*m[1][0]) + float32(time*m[2][0]) + m[3][0]
		dy := float32(value*m[0][1]) + float32(plane*m[1][1]) + float32(time*m[2][1]) + m[3][1]
		distance := float32(value*m[0][3]) + float32(plane*m[1][3]) + float32(time*m[2][3]) + m[3][3]
		x := float32(dx/distance*p.halfWidth) + p.halfWidth
		y := float32(dy/distance*p.halfHeight) + p.halfHeight
		if !(x > -1 && x < width && y > -1 && y < height) {
			continue
		}
		light := min(max(1/distance, 0), 1)
		pixel := picture.Data[0][int(y)*picture.Linesize[0]+int(x)*4:][:4]
		for i, v := range color {
			pixel[i] = uint8(int32(float32(v) * light))
		}
		pixel[3] = uint8(255 * light)
	}
}

// Close releases the frames.
func (p *scope3D) Close() {
	for _, sound := range p.sounds {
		sound.Release()
	}
}
