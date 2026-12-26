// source of test pictures for video codecs
// Copyright (c) 2002 Michael Niedermayer <michaelni@gmx.at>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vsrc_mptestsrc.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "mptestsrc", Description: "Generate various test pattern.", Options: []string{"rate", "duration", "test", "max_frames"},
		Aliases: map[string]string{"r": "rate", "d": "duration", "t": "test", "m": "max_frames"}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			names := map[string]int{"all": len(codecPatterns)}
			for i, pattern := range codecPatterns {
				names[pattern.name] = i
			}
			return &codecTester{
				context: c, rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
				duration: o.Duration("duration", -1), pattern: o.NamedInt("test", len(codecPatterns), 0, math.MaxInt32, names),
				length: int64(o.Int("max_frames", 30, 1, math.MaxInt)),
			}, nil
		},
	})
}

const (
	codecPictureSize = 512
	codecPatternSize = 256     // The width and the height of the largest patterns.
	codecGray        = 128 * 8 // The first coefficient of a gray block.
)

// codecPlane is a plane of a test picture.
type codecPlane struct {
	data   []byte
	stride int
}

// codecPatterns has the patterns in the sequence in which the source shows them. The functions draw one picture. The parameter
// step is the index of the picture in the pattern.
var codecPatterns = []struct {
	name string
	draw func(planes [3]codecPlane, step int)
}{
	{"dc_luma", func(planes [3]codecPlane, step int) { planes[0].drawLevels(step) }},
	{"dc_chroma", func(planes [3]codecPlane, step int) { planes[1].drawLevels(step) }},
	{"freq_luma", func(planes [3]codecPlane, step int) { planes[0].drawFrequencies(step) }},
	{"freq_chroma", func(planes [3]codecPlane, step int) { planes[1].drawFrequencies(step) }},
	{"amp_luma", func(planes [3]codecPlane, step int) { planes[0].drawAmplitudes(step) }},
	{"amp_chroma", func(planes [3]codecPlane, step int) { planes[1].drawAmplitudes(step) }},
	{"cbp", drawBlockSets},
	{"mv", func(planes [3]codecPlane, step int) { planes[0].drawMotion(step) }},
	{"ring1", func(planes [3]codecPlane, step int) { planes[0].drawSquares(step) }},
	{"ring2", func(planes [3]codecPlane, step int) { planes[0].drawRings(step) }},
}

// codecTester makes pictures that show the errors of a video codec.
type codecTester struct {
	context  *avfilter.Context
	rate     avutil.Rational
	duration int64 // In microseconds, or a negative number.
	pattern  int   // An index in codecPatterns. A larger number selects all patterns, one after the other.
	length   int64 // The number of pictures in each pattern.
	pts      int64
}

// Negotiate implements [avfilter.Negotiator].
func (c *codecTester) Negotiate() error {
	c.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName("yuv420p")...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (c *codecTester) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height = codecPictureSize, codecPictureSize
	out.FrameRate, out.TimeBase = c.rate, c.rate.Inverse()
	return nil
}

// RequestFrame implements [avfilter.Requester].
func (c *codecTester) RequestFrame(out *avfilter.Link) error {
	if c.duration >= 0 && c.pts > avutil.RescaleTime(c.duration, avutil.Microseconds, out.TimeBase) {
		return io.EOF
	}
	frame, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	frame.PTS, frame.Duration = c.pts, 1
	var planes [3]codecPlane
	for i := range planes {
		planes[i] = codecPlane{frame.Data[i], frame.Linesize[i]}
		value := uint8(128)
		if i == 0 {
			value = 0
		}
		for j := range frame.Data[i] {
			frame.Data[i][j] = value
		}
	}
	pattern, step := c.pattern, c.pts%c.length
	if pattern == len(codecPatterns) && step != 0 { // The first picture before each pattern is black.
		pattern = int(c.pts / c.length % int64(len(codecPatterns)))
	}
	if pattern < len(codecPatterns) {
		codecPatterns[pattern].draw(planes, int(step))
	}
	c.pts++
	return out.Push(frame)
}

// at returns the part of the plane that starts at a pixel.
//
// Parameters:
//   - x, y: the pixel.
func (p codecPlane) at(x, y int) codecPlane { return codecPlane{p.data[y*p.stride+x:], p.stride} }

// fill draws a square with one value.
//
// Parameters:
//   - size: the width and the height.
//   - value: the value.
func (p codecPlane) fill(size, value int) {
	for y := range size {
		row := p.data[y*p.stride:][:size]
		for x := range row {
			row[x] = uint8(value)
		}
	}
}

// eachBlock calls a function for each block of 16x16 pixels in a square.
//
// Parameters:
//   - size: the width and the height of the square.
//   - draw: gets the index of the block and the plane that starts at the block.
func (p codecPlane) eachBlock(size int, draw func(i int, block codecPlane)) {
	const blockSize = 16
	for i := range size / blockSize * (size / blockSize) {
		draw(i, p.at(i*blockSize%size, i*blockSize/size*blockSize))
	}
}

// codecCosines has the values of the cosine for each frequency and each position.
var codecCosines = func() (table [8][8]float64) {
	for i := range table {
		scale := 0.5
		if i == 0 {
			scale = math.Sqrt(0.125)
		}
		for j := range table[i] {
			table[i][j] = scale * libm.Cos((math.Pi/8)*float64(i)*(float64(j)+0.5))
		}
	}
	return table
}()

// drawWave draws a block of 8x8 pixels from two coefficients of the cosine transform.
//
// Parameters:
//   - amplitude: the value of the second coefficient.
//   - frequency: the index of the second coefficient.
//   - mean: the first coefficient.
func (p codecPlane) drawWave(amplitude, frequency, mean int) {
	var rows [8][8]float64
	coefficients := [64]float64{0: float64(mean)}
	if amplitude != 0 {
		coefficients[frequency] = float64(amplitude)
	}
	for i := range rows {
		for j := range rows[i] {
			for k := range codecCosines {
				rows[i][j] += float64(codecCosines[k][j] * coefficients[8*i+k])
			}
		}
	}
	for x := range 8 {
		for y := range 8 {
			sum := 0.0
			for k := range codecCosines {
				sum += float64(codecCosines[k][y] * rows[k][x])
			}
			p.data[y*p.stride+x] = uint8(min(max(math.RoundToEven(sum), 0), 255))
		}
	}
}

// drawLevels draws blocks that have different values.
//
// Parameters:
//   - step: the value of the first block.
func (p codecPlane) drawLevels(step int) {
	p.eachBlock(codecPatternSize, func(i int, block codecPlane) { block.fill(8, step+i) })
}

// drawFrequencies draws a block for each coefficient.
//
// Parameters:
//   - step: a larger number makes the coefficients larger.
func (p codecPlane) drawFrequencies(step int) {
	p.eachBlock(8*16, func(i int, block codecPlane) { block.drawWave(4*(96+step), i, codecGray) })
}

// drawAmplitudes draws blocks that have different values for one coefficient.
//
// Parameters:
//   - step: a larger number makes the coefficients larger.
func (p codecPlane) drawAmplitudes(step int) {
	p.eachBlock(codecPatternSize, func(i int, block codecPlane) { block.drawWave(4*(step+i), 1, codecGray) })
}

// drawBlockSets draws macroblocks. Each one has a different set of blocks with a wave.
//
// Parameters:
//   - planes: the planes.
//   - step: a larger number makes the waves larger.
func drawBlockSets(planes [3]codecPlane, step int) {
	const across = 8
	for set := range across * across {
		x, y := set%across*16, set/across*16
		for i, block := range [6]codecPlane{
			planes[0].at(2*x, 2*y), planes[0].at(2*x+8, 2*y), planes[0].at(2*x, 2*y+8), planes[0].at(2*x+8, 2*y+8), planes[1].at(x, y), planes[2].at(x, y),
		} {
			if set>>i&1 != 0 {
				block.drawWave(4*(64+step), 1, codecGray)
			}
		}
	}
}

// drawMotion draws bands that move with different speeds.
//
// Parameters:
//   - step: the index of the picture.
func (p codecPlane) drawMotion(step int) {
	for y := range codecPatternSize {
		if y&16 != 0 {
			continue
		}
		for x := range codecPatternSize {
			p.data[y*p.stride+x] = uint8(x + step*8/(y/32+1))
		}
	}
}

// drawSquares draws bright squares and dark squares.
//
// Parameters:
//   - step: the position of the first square.
func (p codecPlane) drawSquares(step int) {
	color := 0
	for y := step; y < codecPatternSize; y += 16 {
		for x := step; x < codecPatternSize; x += 16 {
			value := -color
			if (x+y)&16 != 0 {
				value = color
			}
			p.at(x, y).fill(16, value)
			color++
		}
	}
}

// drawRings draws rings. The left half has bright rings, and the right half has dark rings.
//
// Parameters:
//   - step: a larger number makes the rings thicker.
func (p codecPlane) drawRings(step int) {
	const middle = codecPatternSize / 2
	for y := range codecPatternSize {
		row := p.data[y*p.stride:][:2*codecPatternSize]
		for x := range codecPatternSize {
			row[x], row[x+codecPatternSize] = uint8(x), uint8(x)
			if _, place := math.Modf(libm.Hypot(float64(x-middle), float64(y-middle)) / 20); place < float64(step)/30 {
				row[x], row[x+codecPatternSize] = 255, 0
			}
		}
	}
}
