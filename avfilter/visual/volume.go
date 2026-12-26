// filter that shows the volume of sound
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/avf_showvolume.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"
	"iter"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register(kind{
		name: "showvolume", description: "Convert input audio volume to video output.",
		options: []string{"b", "w", "h", "f", "c", "t", "v", "dm", "dmc", "o", "s", "p", "m", "ds"},
		samples: []avutil.SampleFormat{avutil.SampleFloatPlanar},
		make: func(o *avutil.Options) (painter, error) {
			color, err := eval.Parse(o.String("c", "PEAK*255+floor((1-PEAK)*255)*256+0xff000000"), []string{"VOLUME", "CHANNEL", "PEAK"})
			return &volumeMeter{
				border: o.Int("b", 1, 0, 5), length: o.Int("w", 400, 80, 8192), thickness: o.Int("h", 20, 1, 900),
				fade: o.Float("f", 0.95, 0, 1), color: color, names: o.Bool("t", true), values: o.Bool("v", true),
				peakTime: o.Float("dm", 0, 0, 9000), peakColor: avutil.Option(o, "dmc", [4]uint8{255, 165, 0, 255}, avutil.ParseColor),
				vertical:    o.NamedInt("o", 0, 0, 1, map[string]int{"h": 0, "v": 1}) == 1,
				step:        o.Int("s", 0, 0, 5),
				background:  uint8(float32(o.Float("p", 0, 0, 1)) * 255),
				average:     o.NamedInt("m", 0, 0, 1, map[string]int{"p": 0, "r": 1}) == 1,
				logarithmic: o.NamedInt("ds", 0, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
			}, err
		},
	})
}

// volumeMeter is the painter of showvolume. It draws one bar for each channel.
type volumeMeter struct {
	border, length, thickness int
	fade                      float64
	color                     *eval.Expression
	names, values             bool // Show the names of the channels, and the volumes.
	peakTime                  float64
	peakColor                 [4]uint8
	vertical                  bool
	step                      int // The distance between the segments of a bar.
	background                uint8
	average                   bool // Show the root mean square. If it is false, show the peak.
	logarithmic               bool

	bars       []volumeBar
	peakFrames int           // The number of pictures that show a peak.
	faded      [2][256]uint8 // The next value for each value of a color, and of alpha.
}

// volumeBar is the state for one channel.
type volumeBar struct {
	name       string
	colors     []uint32 // The color for each position in the bar.
	decibels   float64
	peak       float32
	peakFrames int // The number of pictures that showed the peak.
}

// configure implements [painter].
func (v *volumeMeter) configure(s *screen, in *avfilter.Link) error {
	v.bars = make([]volumeBar, in.Layout.Channels)
	for c, channel := range in.Layout.List() {
		bar := &v.bars[c]
		bar.name = channel.String()
		bar.colors = make([]uint32, v.length)
		for i := range bar.colors {
			level := float64(float32(i) / float32(v.length-1))
			bar.colors[i] = uint32(int64(v.color.Eval([]float64{20 * libm.Log10(level), float64(c), level})))
		}
	}
	s.width, s.height = v.length, len(v.bars)*(v.thickness+v.border)-v.border
	if v.vertical {
		s.width, s.height = s.height, s.width
	}
	v.peakFrames = int(max(s.rate.Float()*v.peakTime, 1))
	for i := range 256 {
		value := float64(i) * v.fade
		v.faded[0][i], v.faded[1][i] = uint8(value), uint8(max(value, float64(v.background)))
	}
	return nil
}

// paint implements [painter].
func (v *volumeMeter) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	first := s.canvas == nil
	picture, err := s.draw(sound.PTS, func(canvas *avutil.Frame) {
		v.fadeOut(canvas, first)
		for c := range v.bars {
			v.drawBar(canvas, c, v.measure(avutil.View[float32](sound.Data[c])[:sound.Samples]))
		}
	})
	if err == nil {
		v.drawTexts(picture)
	}
	return picture, err
}

// fadeOut makes the last bars darker.
//
// Parameters:
//   - canvas: the picture.
//   - first: this is the first picture.
func (v *volumeMeter) fadeOut(canvas *avutil.Frame, first bool) {
	if v.fade == 1 && !first {
		return
	}
	for y := range canvas.Height {
		line := row(canvas, y)
		for x := 0; x < len(line); x += 4 {
			pixel := line[x : x+4 : x+4]
			pixel[0], pixel[1], pixel[2] = v.faded[0][pixel[0]], v.faded[0][pixel[1]], v.faded[0][pixel[2]]
			pixel[3] = v.faded[1][pixel[3]]
		}
	}
}

// measure returns the level of a channel.
//
// Parameters:
//   - samples: the samples.
func (v *volumeMeter) measure(samples []float32) float32 {
	level := float32(0)
	if v.average {
		for _, x := range samples {
			level += float32(x * x)
		}
		return float32(math.Sqrt(float64(level / float32(len(samples)))))
	}
	for _, x := range samples {
		if x = max(x, -x); x > level {
			level = x
		}
	}
	return level
}

// extent returns the length of a bar. In a vertical bar, it is the distance from the top.
//
// Parameters:
//   - level: the level.
func (v *volumeMeter) extent(level float32) int {
	if v.logarithmic {
		level = min(max(float32(float64(0.21*libm.Log10(float64(level)))+1), 0), 1)
	}
	size := float32(float32(v.length) * level)
	if v.vertical {
		return int(float32(v.length) - size)
	}
	return int(size)
}

// drawBar draws the bar of a channel.
//
// Parameters:
//   - canvas: the picture.
//   - c: the channel.
//   - level: the level of the channel.
func (v *volumeMeter) drawBar(canvas *avutil.Frame, c int, level float32) {
	bar := &v.bars[c]
	bar.decibels = 20 * libm.Log10(float64(level))
	level = min(max(level, 0), 1)
	extent, top := v.extent(level), c*(v.thickness+v.border)
	if v.vertical {
		for y := v.length - 1; y >= extent; y-- {
			line := row(canvas, y)[top*4:][:v.thickness*4]
			for x := 0; x < len(line); x += 4 {
				binary.LittleEndian.PutUint32(line[x:], bar.colors[v.length-1-y])
			}
			if y&v.step != 0 {
				y -= v.step
			}
		}
	} else {
		for y := range v.thickness {
			line := row(canvas, top+y)
			for x := 0; x < extent; x++ {
				binary.LittleEndian.PutUint32(line[x*4:], bar.colors[x])
				if x&v.step != 0 {
					x += v.step
				}
			}
		}
	}
	if v.peakTime > 0 {
		v.drawPeak(canvas, bar, top, level)
	}
}

// drawPeak draws the line for the largest level of the last pictures.
//
// Parameters:
//   - canvas: the picture.
//   - bar: the bar.
//   - top: the first row or column of the bar.
//   - level: the present level.
func (v *volumeMeter) drawPeak(canvas *avutil.Frame, bar *volumeBar, top int, level float32) {
	if level >= bar.peak || bar.peakFrames >= v.peakFrames {
		bar.peak, bar.peakFrames = level, 0
	} else {
		bar.peakFrames++
	}
	position := max(v.extent(bar.peak)-1, 0)
	for i := range v.thickness {
		if v.vertical {
			copy(row(canvas, position)[(top+i)*4:], v.peakColor[:])
		} else {
			copy(row(canvas, top+i)[position*4:], v.peakColor[:])
		}
	}
}

// drawTexts writes the names of the channels and the volumes.
//
// Parameters:
//   - picture: the picture.
func (v *volumeMeter) drawTexts(picture *avutil.Frame) {
	for c, bar := range v.bars {
		top := c * (v.thickness + v.border)
		if v.names && v.thickness >= 10 {
			if v.vertical {
				invertText(picture, top+(v.thickness-10)/2, picture.Height-35, bar.name, true)
			} else {
				invertText(picture, 2, top+(v.thickness-8)/2, bar.name, false)
			}
		}
		if v.values && v.thickness >= 8 {
			text := avutil.Format("%.2f", bar.decibels)
			if v.vertical {
				invertText(picture, top+(v.thickness-8)/2, 2, text, true)
			} else {
				invertText(picture, max(0, v.length-8*len(text)), top+(v.thickness-8)/2, text, false)
			}
		}
	}
}

// invertText writes a text. The color of each pixel in the text changes to the opposite color.
//
// Parameters:
//   - picture: the picture.
//   - x, y: the position of the first character.
//   - text: the text.
//   - vertical: the text goes from the top to the bottom.
func invertText(picture *avutil.Frame, x, y int, text string, vertical bool) {
	for column, line := range textPixels(text, vertical) {
		if column += x; column < picture.Width && line+y < picture.Height {
			pixel := row(picture, line+y)[column*4:]
			binary.LittleEndian.PutUint32(pixel, ^binary.LittleEndian.Uint32(pixel))
		}
	}
}

// textPixels returns the column and the row of each pixel in a text.
//
// Parameters:
//   - text: the text.
//   - vertical: the text goes from the top to the bottom.
func textPixels(text string, vertical bool) iter.Seq2[int, int] {
	font := draw.CGA
	return func(yield func(x, y int) bool) {
		for i, character := range []byte(text) {
			for line := range font.Height {
				bits := font.Row(character, line)
				for column := range 8 {
					if bits>>(7-column)&1 == 0 {
						continue
					}
					x, y := i*8+column, line
					if vertical {
						x, y = font.Height-1-line, i*10+column
					}
					if !yield(x, y) {
						return
					}
				}
			}
		}
	}
}
