// source of Perlin noise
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

// Ported to Go from libavfilter/vsrc_perlin.c and libavfilter/perlin.c in FFmpeg 9.1.

package source

import (
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

func init() {
	register(kind{
		name: "perlin", description: "Generate Perlin noise", formats: pixels("gray"),
		options: []string{"size", "rate", "octaves", "persistence", "xscale", "yscale", "tscale", "random_mode", "random_seed"},
		aliases: map[string]string{"seed": "random_seed"},
		make: func(o *avutil.Options) painter {
			positive := func(name string) float64 { return o.Float(name, 1, 0, math.MaxFloat64) }
			p := &perlin{
				octaves: o.Int("octaves", 1, 1, math.MaxInt32), persistence: positive("persistence"),
				scale: [3]float64{positive("xscale"), positive("yscale"), positive("tscale")}, permutation: kenPermutation,
			}
			seed := uint32(o.Int("random_seed", 0, 0, math.MaxUint32))
			switch o.NamedInt("random_mode", perlinRandom, 0, 2, map[string]int{"random": perlinRandom, "ken": perlinKen, "seed": perlinSeed}) {
			case perlinRandom:
				seed = rand.Uint32()
				fallthrough
			case perlinSeed:
				p.shuffle(lfg.New(seed))
			}
			return p
		},
	})
}

// These are the sources for the permutation of the filter perlin.
const (
	perlinRandom = iota // A new seed for each run.
	perlinKen           // The numbers in the article of Ken Perlin.
	perlinSeed          // The seed from the user.
)

// kenPermutation has all numbers from 0 to 255 in the sequence from the article of Ken Perlin.
var kenPermutation = [256]uint8{
	151, 160, 137, 91, 90, 15, 131, 13, 201, 95, 96, 53, 194, 233, 7, 225,
	140, 36, 103, 30, 69, 142, 8, 99, 37, 240, 21, 10, 23, 190, 6, 148,
	247, 120, 234, 75, 0, 26, 197, 62, 94, 252, 219, 203, 117, 35, 11, 32,
	57, 177, 33, 88, 237, 149, 56, 87, 174, 20, 125, 136, 171, 168, 68, 175,
	74, 165, 71, 134, 139, 48, 27, 166, 77, 146, 158, 231, 83, 111, 229, 122,
	60, 211, 133, 230, 220, 105, 92, 41, 55, 46, 245, 40, 244, 102, 143, 54,
	65, 25, 63, 161, 1, 216, 80, 73, 209, 76, 132, 187, 208, 89, 18, 169,
	200, 196, 135, 130, 116, 188, 159, 86, 164, 100, 109, 198, 173, 186, 3, 64,
	52, 217, 226, 250, 124, 123, 5, 202, 38, 147, 118, 126, 255, 82, 85, 212,
	207, 206, 59, 227, 47, 16, 58, 17, 182, 189, 28, 42, 223, 183, 170, 213,
	119, 248, 152, 2, 44, 154, 163, 70, 221, 153, 101, 155, 167, 43, 172, 9,
	129, 22, 39, 253, 19, 98, 108, 110, 79, 113, 224, 232, 178, 185, 112, 104,
	218, 246, 97, 228, 251, 34, 242, 193, 238, 210, 144, 12, 191, 179, 162, 241,
	81, 51, 145, 235, 249, 14, 239, 107, 49, 192, 214, 31, 181, 199, 106, 157,
	184, 84, 204, 176, 115, 121, 50, 45, 127, 4, 150, 254, 138, 236, 205, 93,
	222, 114, 67, 29, 24, 72, 243, 141, 128, 195, 78, 66, 215, 61, 156, 180,
}

// perlin draws smooth noise, which is the sum of noise with different frequencies.
type perlin struct {
	octaves     int
	persistence float64    // The amplitude of each octave, relative to the octave before it.
	scale       [3]float64 // The number of cubes in the width, in the height and in one second.
	permutation [256]uint8 // Gives a pseudorandom direction to each corner of a cube.
}

// shuffle makes a random permutation.
//
// Parameters:
//   - random: gives the random numbers.
func (p *perlin) shuffle(random lfg.Generator) {
	var numbers [256]uint8
	for i := range numbers {
		numbers[i] = uint8(i)
	}
	for i := range p.permutation {
		rest := numbers[:len(numbers)-i]
		index := random.Next() % uint32(len(rest))
		p.permutation[i] = rest[index]
		rest[index] = rest[len(rest)-1]
	}
}

// configure implements [painter].
func (p *perlin) configure(g *generator, _ *avfilter.Link) error {
	g.aspect = avutil.Rational{Num: 1, Den: 1}
	return nil
}

// paint implements [painter].
func (p *perlin) paint(g *generator, frame *avutil.Frame) {
	t := p.scale[2] * float64(float64(g.pts+1)*g.rate.Inverse().Float())
	for y := range g.height {
		row := frame.Data[0][y*frame.Linesize[0]:][:g.width]
		v := p.scale[1] * float64(y) / float64(g.height)
		for x := range row {
			row[x] = uint8(int(p.value(p.scale[0]*float64(x)/float64(g.width), v, t) * 255))
		}
	}
}

// value returns the noise at a position, from 0 to 1.
//
// Parameters:
//   - x, y, z: the position.
func (p *perlin) value(x, y, z float64) float64 {
	total, largest, frequency, amplitude := 0.0, 0.0, 1.0, 1.0
	for range p.octaves {
		total += float64(p.octave(x*frequency, y*frequency, z*frequency) * amplitude)
		largest += amplitude
		amplitude *= p.persistence
		frequency *= 2
	}
	return total / largest
}

// octave returns the noise with one frequency, from 0 to 1. It mixes the values from the eight corners of the cube around the position.
//
// Parameters:
//   - x, y, z: the position.
func (p *perlin) octave(x, y, z float64) float64 {
	cubeX, cubeY, cubeZ := int(int32(x)), int(int32(y)), int(int32(z))
	x, y, z = x-float64(cubeX), y-float64(cubeY), z-float64(cubeZ)
	u, v, w := perlinFade(x), perlinFade(y), perlinFade(z)
	hash := func(value uint8, position int) uint8 { return p.permutation[uint8(int(value)+position)] }
	left, right := hash(0, cubeX), hash(0, cubeX+1)
	corners := [4]uint8{hash(left, cubeY), hash(right, cubeY), hash(left, cubeY+1), hash(right, cubeY+1)}
	// side returns the value on one of the two sides of the cube in the direction z.
	side := func(position int, z float64) float64 {
		top := mix(perlinCorner(hash(corners[0], position), x, y, z), perlinCorner(hash(corners[1], position), x-1, y, z), u)
		bottom := mix(perlinCorner(hash(corners[2], position), x, y-1, z), perlinCorner(hash(corners[3], position), x-1, y-1, z), u)
		return mix(top, bottom, v)
	}
	return (mix(side(cubeZ, z), side(cubeZ+1, z-1), w) + 1) / 2
}

// perlinCorner returns the product of the direction of a corner and the position relative to that corner.
//
// Parameters:
//   - hash: selects one of the directions.
//   - x, y, z: the relative position.
func perlinCorner(hash uint8, x, y, z float64) float64 {
	first, second := x, z
	if hash&8 != 0 {
		first = y
	}
	switch h := hash & 15; {
	case h < 4:
		second = y
	case h == 12 || h == 14:
		second = x
	}
	if hash&1 != 0 {
		first = -first
	}
	if hash&2 != 0 {
		second = -second
	}
	return first + second
}

// perlinFade makes the change near the corners smooth: 6t^5 - 15t^4 + 10t^3.
//
// Parameters:
//   - t: the position between two corners, from 0 to 1.
func perlinFade(t float64) float64 {
	return t * t * t * (float64(t*(float64(t*6)-15)) + 10)
}

// mix returns a value between two values.
//
// Parameters:
//   - a, b: the values.
//   - position: 0 for a and 1 for b.
func mix(a, b, position float64) float64 { return a + float64(position*(b-a)) }
