// a synthetic video that is the same on all machines
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from tests/videogen.c and tests/utils.c in FFmpeg 9.1.

package testmedia

// These are the properties of the pictures of [Video].
const (
	VideoWidth, VideoHeight = 352, 288
	noiseX, noiseY          = 10, 30
	noiseSize               = 26
)

// object is a rectangle that moves.
type object struct {
	x, y, width, height int
	color               [3]int
}

// scene draws the pictures.
type scene struct {
	rgb     [VideoHeight][VideoWidth][3]uint8
	objects [10]object
	seed    uint32
}

// next returns a random number.
//
// Parameters:
//   - seed: the state of the generator.
//   - n: the number of different results.
func next(seed *uint32, n uint32) int {
	*seed = *seed*314159 + 1
	if n == 256 {
		return int(*seed >> 24)
	}
	return int(*seed % n)
}

// parabola returns an approximate cosine from -256 to 256.
//
// Parameters:
//   - angle: the angle in 1/256 of a turn.
func parabola(angle int) int {
	angle &= 255
	if angle >= 128 {
		angle = 256 - angle
	}
	if angle > 64 {
		angle = 128 - angle
		return angle*angle>>4 - 256
	}
	return 256 - angle*angle>>4
}

// put sets the color of a pixel. It ignores positions out of the picture.
//
// Parameters:
//   - x, y: the position.
//   - r, g, b: the color. Only the low 8 bits have an effect.
func (s *scene) put(x, y, r, g, b int) {
	if x >= 0 && x < VideoWidth && y >= 0 && y < VideoHeight {
		s.rgb[y][x] = [3]uint8{uint8(r), uint8(g), uint8(b)}
	}
}

// draw draws a picture.
//
// Parameters:
//   - number: the number of the picture.
func (s *scene) draw(number int) {
	dx, dy := parabola(number*256/50)*35, parabola(number*256/50+256/10)*30
	for y := range VideoHeight {
		for x := range VideoWidth {
			x1, y1 := x<<8+dx, y<<8+dy
			s.put(x, y, y1*7>>8, (x1+y1)*9>>8, x1*5>>8)
		}
	}
	seed := uint32(number)
	for y := range noiseSize {
		for x := range noiseSize {
			r, g, b := next(&seed, 256), next(&seed, 256), next(&seed, 256)
			s.put(x+noiseX, y+noiseY, r, g, b)
		}
	}
	for i := range s.objects {
		o := &s.objects[i]
		seed = uint32(i)
		for y := range o.height {
			for x := range o.width {
				r, g, b := next(&seed, 50), next(&seed, 50), next(&seed, 50)
				s.put(x+o.x, y+o.y, o.color[0]+r, o.color[1]+g, o.color[2]+b)
			}
		}
		o.x += next(&s.seed, 21) - 10
		o.y += next(&s.seed, 21) - 10
	}
}

// yuv converts the picture to the format yuv420p and adds it to a slice.
//
// Parameters:
//   - out: the slice.
func (s *scene) yuv(out []byte) []byte {
	for y := range VideoHeight {
		for x := range VideoWidth {
			p := s.rgb[y][x]
			out = append(out, uint8((77*int(p[0])+150*int(p[1])+29*int(p[2])+128)>>8))
		}
	}
	for _, factors := range [2][3]int{{-43, -85, 128}, {128, -107, -21}} {
		for y := 0; y < VideoHeight; y += 2 {
			for x := 0; x < VideoWidth; x += 2 {
				sum := 4*128 - 1
				for i, factor := range factors {
					sum += factor * (int(s.rgb[y][x][i]) + int(s.rgb[y][x+1][i]) + int(s.rgb[y+1][x][i]) + int(s.rgb[y+1][x+1][i]))
				}
				out = append(out, uint8(sum>>10+128))
			}
		}
	}
	return out
}

// Video returns pictures with the format yuv420p, one after the other. They contain gradients, noise and objects that
// move. The result is the same as from the videogen program, which makes the input for the FATE tests.
//
// Parameters:
//   - pictures: the number of pictures. The FATE tests use 50.
func Video(pictures int) []byte {
	s := &scene{seed: 1}
	for i := range s.objects {
		o := &s.objects[i]
		o.x, o.y = next(&s.seed, VideoWidth), next(&s.seed, VideoHeight)
		o.width, o.height = next(&s.seed, VideoWidth/4)+10, next(&s.seed, VideoHeight/4)+10
		o.color = [3]int{next(&s.seed, 256), next(&s.seed, 256), next(&s.seed, 256)}
	}
	var out []byte
	for i := range pictures {
		s.draw(i)
		out = s.yuv(out)
	}
	return out
}
