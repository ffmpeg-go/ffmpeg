// filter that shows how frequently each bit of the samples is set
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/avf_abitscope.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(kind{
		name: "abitscope", description: "Convert input audio to audio bit scope video output.",
		options: []string{"colors", "mode"}, aliases: map[string]string{"m": "mode"}, size: [2]int{1024, 256},
		samples: []avutil.SampleFormat{
			avutil.SampleS16Planar, avutil.SampleS32Planar, avutil.SampleU8Planar, avutil.SampleS64Planar,
			avutil.SampleFloatPlanar, avutil.SampleDoublePlanar,
		},
		make: func(o *avutil.Options) (painter, error) {
			return &bitScope{
				names: o.String("colors", defaultColors),
				trace: o.NamedInt("mode", 0, 0, 1, map[string]int{"bars": 0, "trace": 1}) == 1,
			}, nil
		},
	})
}

// bitScope is the painter of abitscope.
type bitScope struct {
	names  string
	trace  bool // Each picture adds a row. If it is false, each picture shows bars.
	colors [][4]uint8
	row    int   // The next row of the trace.
	counts []int // The number of samples for each bit in which the bit is set.
}

// configure implements [painter].
func (b *bitScope) configure(_ *screen, in *avfilter.Link) error {
	b.colors = channelColors(b.names, in.Layout.Channels)
	b.counts = make([]int, in.SampleFormat.Size()*8)
	return nil
}

// paint implements [painter].
func (b *bitScope) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	if b.trace {
		return s.draw(sound.PTS, func(canvas *avutil.Frame) {
			b.eachChannel(sound, func(c int) { b.drawTrace(canvas, c, sound.Samples) })
			if b.row++; b.row >= canvas.Height {
				b.row = 0
			}
		})
	}
	picture, err := s.newPicture(sound.PTS)
	if err == nil {
		b.eachChannel(sound, func(c int) { b.drawBars(picture, c, sound.Samples) })
	}
	return picture, err
}

// eachChannel counts the bits in the samples of each channel and then calls a function.
//
// Parameters:
//   - sound: the frame.
//   - show: uses the counts of the channel.
func (b *bitScope) eachChannel(sound *avutil.Frame, show func(c int)) {
	size := sound.SampleFormat.Size()
	for c := range b.colors {
		samples := sound.Data[c][:sound.Samples*size]
		clear(b.counts)
		for position := range size {
			// It is faster to count the values of the bytes and then the bits of these values.
			var values [256]int
			for i := position; i < len(samples); i += size {
				values[samples[i]]++
			}
			counts := b.counts[position*8:][:8]
			for value, count := range values {
				for bit := range counts {
					counts[bit] += count * (value >> bit & 1)
				}
			}
		}
		show(c)
	}
}

// drawBars draws a horizontal bar for each bit. The most significant bit is at the top.
//
// Parameters:
//   - picture: the picture.
//   - c: the channel.
//   - samples: the number of samples.
func (b *bitScope) drawBars(picture *avutil.Frame, c, samples int) {
	width, height := picture.Width/len(b.colors), picture.Height/len(b.counts)
	color := b.colors[c][:]
	for bit := range b.counts {
		length := int(float32(b.counts[len(b.counts)-1-bit]) / float32(samples) * float32(width-1))
		for y := 1; y < height-1; y++ {
			line := row(picture, bit*height+y)[width*c*4:][:length*4]
			for x := 0; x < len(line); x += 4 {
				copy(line[x:x+4], color)
			}
		}
	}
}

// drawTrace draws the present row. The brightness shows the count of each bit.
//
// Parameters:
//   - picture: the picture.
//   - c: the channel.
//   - samples: the number of samples.
func (b *bitScope) drawTrace(picture *avutil.Frame, c, samples int) {
	depth := len(b.counts)
	width := picture.Width / len(b.colors)
	size := width / depth
	line := row(picture, b.row)[width*c*4:]
	for bit := range depth {
		level := b.counts[depth-1-bit] * 255 / samples
		var pixel [4]byte
		for i, v := range b.colors[c] {
			pixel[i] = uint8((level*int(v) + 127) / 255)
		}
		value := binary.LittleEndian.Uint32(pixel[:])
		for x := range size {
			binary.LittleEndian.PutUint32(line[(bit*size+x)*4:], value)
		}
	}
}
