// a filter that adds noise
// Copyright (c) 2002 Michael Niedermayer
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_noise.c and libavfilter/vf_noise.h in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// noiseFlags selects the properties of the noise.
type noiseFlags int

const (
	noiseUniform  noiseFlags = 1  // All values have the same probability. The usual noise has a Gaussian distribution.
	noiseTemporal noiseFlags = 2  // The noise changes from frame to frame.
	noiseAveraged noiseFlags = 8  // The noise is the mean of three frames, thus it changes less.
	noisePattern  noiseFlags = 16 // Mix the noise with a regular pattern.
)

func init() {
	options, aliases := []string{}, map[string]string{}
	components := []string{"all", "c0", "c1", "c2", "c3"}
	for _, name := range components {
		options = append(options, name+"_seed", name+"_strength", name+"_flags")
		aliases[name+"s"], aliases[name+"f"] = name+"_strength", name+"_flags"
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "noise", Description: "Add noise.", Options: options, Aliases: aliases, Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			type settings struct {
				seed, strength int
				flags          noiseFlags
			}
			var s [5]settings
			for i, name := range components {
				s[i].seed = o.Int(name+"_seed", -1, -1, math.MaxInt32)
				s[i].strength = o.Int(name+"_strength", 0, 0, 100)
				s[i].flags = avutil.Flags(o, name+"_flags", 0, map[string]noiseFlags{
					"a": noiseAveraged, "p": noisePattern, "t": noiseTemporal, "u": noiseUniform,
				})
			}
			f := &noiseFilter{context: c}
			for i, component := range s[1:] {
				// As in FFmpeg, the options for all components replace the options for one component. The seed of one
				// component never has an effect.
				if component.seed = s[0].seed; component.seed < 0 {
					component.seed = 123457
				}
				if s[0].strength != 0 {
					component.strength = s[0].strength
				}
				if s[0].flags != 0 {
					component.flags = s[0].flags
				}
				if component.strength != 0 {
					f.planes[i] = newPlaneNoise(uint32(component.seed)+uint32(i)*31415, component.strength, component.flags)
				}
			}
			return f, nil
		},
	})
}

// noiseFilter adds noise to each plane.
type noiseFilter struct {
	context *avfilter.Context
	planes  [4]*planeNoise // The element is nil if the plane does not change.
}

// Negotiate implements [avfilter.Negotiator].
func (n *noiseFilter) Negotiate() error {
	n.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Flags&avutil.PixelPlanar != 0 && d.Flags&avutil.PixelHardware == 0 && d.Component[0].Depth&7 == 0
	})})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (n *noiseFilter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(n.context, frame, func(frame *avutil.Frame) {
		planes := pixels.PlaneRows(frame)
		for i, p := range n.planes {
			if p == nil {
				continue
			}
			p.nextFrame()
			if i < len(planes) {
				p.add(planes[i])
			}
		}
	})
}

// These are the sizes of the noise. Each row uses a part of the noise that starts at a random position.
const (
	noiseLength    = 5120
	noisePositions = 1024
	noiseSpan      = noiseLength - noisePositions // The largest number of bytes that use one part.
)

// planeNoise is the noise for one plane.
type planeNoise struct {
	values    [noiseLength]int8
	flags     noiseFlags
	generator lfg.Generator
	started   bool
	positions [noiseSpan]int    // The start of the noise for each row.
	previous  [noiseSpan][3]int // The last three positions for each row, if the noise is a mean value.
}

// newPlaneNoise calculates the noise.
//
// Parameters:
//   - seed: selects the noise.
//   - strength: the strength from 1 to 100.
//   - flags: the properties.
func newPlaneNoise(seed uint32, strength int, flags noiseFlags) *planeNoise {
	p := &planeNoise{flags: flags, generator: lfg.New(seed)}
	random := func(limit int) int { return int(float64(limit) * float64(p.generator.Next()) / (1 << 32)) }
	pattern := [4]float64{-1, 0, 1, 0}
	at := 0
	for i := range p.values {
		regular := pattern[at%4] * float64(strength)
		if flags&noiseUniform != 0 {
			p.values[i] = uniformNoise(random(strength)-strength/2, regular, flags)
		} else {
			p.values[i] = gaussianNoise(&p.generator, strength, regular, flags)
		}
		if random(6) != 0 { // The pattern stays at the same position from time to time.
			at++
		}
	}
	for i := range p.previous {
		for j := range p.previous[i] {
			p.previous[i][j] = int(p.generator.Next() & (noisePositions - 1))
		}
	}
	return p
}

// uniformNoise returns a value of noise that has the same probability for all values.
//
// Parameters:
//   - v: a random number.
//   - regular: the value of the regular pattern.
//   - flags: the properties.
func uniformNoise(v int, regular float64, flags noiseFlags) int8 {
	averaged := flags&noiseAveraged != 0
	switch {
	case flags&noisePattern == 0 && averaged:
		return int8(v / 3)
	case flags&noisePattern == 0:
		return int8(v)
	case averaged:
		return int8(float64(v/6) + regular*0.25/3)
	}
	return int8(float64(v/2) + float64(regular*0.25))
}

// gaussianNoise returns a value of noise with a Gaussian distribution.
//
// Parameters:
//   - g: supplies the random numbers.
//   - strength: the strength.
//   - regular, flags: refer to [uniformNoise].
func gaussianNoise(g *lfg.Generator, strength int, regular float64, flags noiseFlags) int8 {
	// This is the polar method of Marsaglia: it uses a random point in a circle.
	var x, w float64
	for {
		x = float64(2*float64(g.Next())/(1<<32)) - 1
		y := float64(2*float64(g.Next())/(1<<32)) - 1
		if w = float64(x*x) + float64(y*y); w < 1 {
			break
		}
	}
	v := x * math.Sqrt(-2*libm.Log(w)/w) * (float64(strength) / math.Sqrt(3))
	if flags&noisePattern != 0 {
		v = float64(v/2) + float64(regular*0.35)
	}
	v = float64(min(max(float32(v), -128), 127))
	if flags&noiseAveraged != 0 {
		v /= 3
	}
	return int8(v)
}

// nextFrame selects the noise for the next frame.
func (p *planeNoise) nextFrame() {
	if p.started && p.flags&noiseTemporal == 0 {
		return
	}
	p.started = true
	for i := range p.positions {
		p.positions[i] = int(p.generator.Next() & (noisePositions - 1))
	}
}

// add adds the noise to a plane.
//
// Parameters:
//   - plane: the plane.
func (p *planeNoise) add(plane pixels.RowSet) {
	for y := range plane.Height {
		index := y & (noiseSpan - 1)
		position, previous := p.positions[index], &p.previous[index]
		for row := plane.Row(y); len(row) > 0; {
			part := row[:min(len(row), noiseSpan)]
			row = row[len(part):]
			if p.flags&noiseAveraged == 0 {
				addNoise.Best(part, p.values[position:][:len(part)])
				continue
			}
			scaleNoise(part, p.values[previous[0]:], p.values[previous[1]:], p.values[previous[2]:])
			previous[position%3] = position
		}
	}
}

// addNoise adds a row of noise. It has a version with vectors.
var addNoise = kernel.New(addNoisePlain)

// addNoisePlain is the plain version of [addNoise].
//
// Parameters:
//   - row: the values.
//   - noise: the noise. It has the same length.
func addNoisePlain(row []uint8, noise []int8) {
	for x, v := range noise[:len(row)] {
		row[x] = pixels.ClipUint8(int(row[x]) + int(v))
	}
}

// scaleNoise adds noise that is proportional to the value. As in FFmpeg, the values have a sign.
//
// Parameters:
//   - row: the values.
//   - a, b, c: three rows of noise. The function uses their sum.
func scaleNoise(row []uint8, a, b, c []int8) {
	a, b, c = a[:len(row)], b[:len(row)], c[:len(row)]
	for x := range row {
		v := int(int8(row[x]))
		row[x] = uint8(v + (int(a[x])+int(b[x])+int(c[x]))*v>>7)
	}
}
