// legend of the filters that show the spectrum of sound
// Copyright (c) 2012-2013 Clément Bœsch
// Copyright (c) 2013 Rudolf Polzer <divverent@xonotic.org>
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

// Ported to Go from libavfilter/avf_showspectrum.c in FFmpeg 9.1.

package visual

import (
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

// writeText writes a text to the luma plane. The value of each pixel in the text changes to the opposite value. The alpha
// plane gets the largest value.
//
// Parameters:
//   - picture: the picture.
//   - x, y: the position of the first character.
//   - text: the text.
//   - vertical: the text goes from the top to the bottom.
func writeText(picture *avutil.Frame, x, y int, text string, vertical bool) {
	for column, line := range textPixels(text, vertical) {
		column, line = column+x, line+y
		if column >= 0 && column < picture.Width && line >= 0 && line < picture.Height {
			pixel := &picture.Data[0][line*picture.Linesize[0]+column]
			*pixel = ^*pixel
		}
	}
	if len(picture.Data) < 4 {
		return
	}
	for i := range len(text) {
		left, top := x+i*8, y
		if vertical {
			left, top = x, y+i*10
		}
		fill(picture, 3, left, top, 8, 8, 255)
	}
}

// fill sets all pixels of a rectangle to one value.
//
// Parameters:
//   - picture: the picture.
//   - p: the plane.
//   - left, top, width, height: the rectangle. The part out of the picture is ignored.
//   - value: the value.
func fill(picture *avutil.Frame, p, left, top, width, height int, value byte) {
	right := min(left+width, picture.Width)
	left = min(max(left, 0), right)
	for y := max(top, 0); y < min(top+height, picture.Height); y++ {
		line := picture.Data[p][y*picture.Linesize[p]:][left:right]
		for x := range line {
			line[x] = value
		}
	}
}

// clockText returns the text for a time.
//
// Parameters:
//   - seconds: the time.
func clockText(seconds float32) string {
	switch {
	case seconds > 1e6:
		return fmt.Sprintf("%.2fh", seconds/3600)
	case seconds > 1e3:
		return fmt.Sprintf("%.2fm", seconds/60)
	}
	return fmt.Sprintf("%.2fs", seconds)
}

// frequencyText returns the text for a frequency.
//
// Parameters:
//   - position: the position on the axis.
//   - length: the length of the axis.
func (g *spectrogram) frequencyText(position, length int) string {
	low, high := g.frequencies()
	part, span := float32(position)/float32(length), high-low
	hertz := low + float32(part*span)
	if g.logarithmic {
		start := libm.Log232(20)
		hertz = low + libm.Exp232(float32(part*(libm.Log232(span)-start))+start)
	}
	if hertz == 0 {
		return "DC"
	}
	return fmt.Sprintf("%.2f", hertz)
}

// drawLegend draws the axes, the scale of the colors and the texts around the spectrum.
//
// Parameters:
//   - picture: the picture.
//   - samples: the number of samples in the picture. It is 0 if the picture does not show a constant time.
func (g *spectrogram) drawLegend(picture *avutil.Frame, samples int) {
	bottom := picture.Height - 10
	writeText(picture, 2, bottom, "CREATED BY LIBAVFILTER", false)
	text := fmt.Sprintf("%d Hz | %s", g.rate, g.layout)
	writeText(picture, picture.Width-2-len(text)*10, bottom, text, false)
	if g.stop != 0 {
		text = fmt.Sprintf("Zoom: %d Hz - %d Hz", g.start, g.stop)
		writeText(picture, picture.Width-2-len(text)*10, 3, text, false)
	}
	fill(picture, 0, g.left-1, g.top-1, g.width+1, 1, 200)
	fill(picture, 0, g.left-1, g.top+g.height, g.width+1, 1, 200)
	fill(picture, 0, g.left-1, g.top-1, 1, g.height+2, 200)
	fill(picture, 0, g.left+g.width, g.top-1, 1, g.height+2, 200)
	time, frequency := "TIME", "FREQUENCY (Hz)"
	if g.horizontal {
		g.drawHorizontalAxes(picture, samples)
		time, frequency = frequency, time
	} else {
		g.drawVerticalAxes(picture, samples)
	}
	writeText(picture, picture.Width/2-4*len(time), picture.Height-g.top/2, time, false)
	writeText(picture, g.left/7, picture.Height/2-4*len(frequency), frequency, true)
	g.drawScale(picture)
}

// axisParts returns the number of frequency axes and the length of each one.
//
// Parameters:
//   - length: the length of all axes.
func (g *spectrogram) axisParts(length int) (parts, part int) {
	if g.separate {
		return g.channels, length / g.channels
	}
	return 1, length
}

// markRow draws the marks on the two sides of a row.
//
// Parameters:
//   - picture: the picture.
//   - y: the row.
//   - long: the marks are long.
func (g *spectrogram) markRow(picture *avutil.Frame, y int, long bool) {
	size := 1
	if long {
		size = 2
	}
	fill(picture, 0, g.left-1-size, y, size, 1, 200)
	fill(picture, 0, g.left+g.width+1, y, size, 1, 200)
}

// markColumns draws the marks above and below the spectrum.
//
// Parameters:
//   - picture: the picture.
//   - start: the first column.
//   - length: the length of the axis.
func (g *spectrogram) markColumns(picture *avutil.Frame, start, length int) {
	for x := 0; x < length; x += 40 {
		size := 1 + (x/40+1)%2
		fill(picture, 0, start+x, g.top-1-size, 1, size, 200)
		fill(picture, 0, start+x, g.top+g.height+1, 1, size, 200)
	}
}

// drawVerticalAxes draws the axes if the time goes from the left to the right.
//
// Parameters:
//   - picture: the picture.
//   - samples: the number of samples in the picture.
func (g *spectrogram) drawVerticalAxes(picture *avutil.Frame, samples int) {
	parts, part := g.axisParts(g.height)
	offset := 1
	if g.separate {
		offset -= g.height % g.channels
	}
	g.markColumns(picture, g.left, g.width)
	for c := range parts {
		start := g.top + part*(c+1) - offset
		for y := 0; y < part; y += 20 {
			g.markRow(picture, start-y, y%40 == 0)
		}
		for y := 0; y < part; y += 40 {
			text := g.frequencyText(y, part)
			writeText(picture, g.left-8*len(text)-4, start-y-4, text, false)
		}
	}
	for x := 0; x < g.width && samples > 0; x += 80 {
		text := "0"
		if x > 0 {
			text = g.timeText(x, samples)
		}
		writeText(picture, g.left+x-4*len(text), g.top+g.height+6, text, false)
		writeText(picture, g.left+x-4*len(text), g.top-12, text, false)
	}
}

// drawHorizontalAxes draws the axes if the time goes from the top to the bottom.
//
// Parameters:
//   - picture: the picture.
//   - samples: the number of samples in the picture.
func (g *spectrogram) drawHorizontalAxes(picture *avutil.Frame, samples int) {
	for y := 0; y < g.height; y += 20 {
		g.markRow(picture, g.top+y, y%40 == 0)
	}
	parts, part := g.axisParts(g.width)
	for c := range parts {
		start := g.left + part*c
		g.markColumns(picture, start, part)
		for x := 0; x < part-79; x += 80 {
			text := g.frequencyText(x, part)
			writeText(picture, start+x-4*len(text), g.top-12, text, false)
			writeText(picture, start+x-4*len(text), g.top+g.height+6, text, false)
		}
	}
	for y := 0; y < g.height && samples > 0; y += 40 {
		text := g.timeText(y, samples)
		if part < 80 {
			text = "0" // FFmpeg does not calculate the time if there is no text for a frequency.
		}
		writeText(picture, g.left-8*len(text)-4, g.top+y-4, text, false)
	}
}

// timeText returns the text for the time of a line.
//
// Parameters:
//   - line: the line.
//   - samples: the number of samples in the picture.
func (g *spectrogram) timeText(line, samples int) string {
	return clockText(float32(float32(line)*(float32(samples)/float32(g.lines()))) / float32(g.rate))
}

// drawScale draws the scale of the colors on the right.
//
// Parameters:
//   - picture: the picture.
func (g *spectrogram) drawScale(picture *avutil.Frame) {
	parts, part := 1, g.height
	strengths := g.strengths
	if g.separate {
		strengths = strengths[:1]
		if g.palette == 0 {
			parts, part = g.axisParts(g.height)
		}
	}
	for c := range parts {
		if parts > 1 {
			strengths = g.strengths[parts-c-1:][:1]
		}
		for y := range part {
			color := background
			for i := range strengths {
				g.add(&color, &strengths[i], float32(y)/float32(part))
			}
			for p := range picture.Data {
				fill(picture, p, g.left+g.width+20, g.top+part*(c+1)-y-1, 10, 1, byte(min(max(color[p], 0), 255)))
			}
		}
	}
	for y := 0; y < part+5; y += 25 {
		value := g.value(min(max(1-float32(y)/float32(part-1), 0), 1))
		text := fmt.Sprintf("%.3f", value)
		if g.scale == scaleLogarithm {
			text = fmt.Sprintf("%.0f", float32(libm.Log1032(value)*20))
		}
		writeText(picture, g.left+g.width+35, g.top+y-3, text, false)
	}
	if g.scale == scaleLogarithm {
		writeText(picture, g.left+g.width+22, g.top+g.height+20, "dBFS", false)
	}
}

// drawClock replaces the time in the legend.
//
// Parameters:
//   - picture: the picture.
//   - pts: the time in samples.
func (h *spectrumHistory) drawClock(picture *avutil.Frame, pts int64) {
	x, y := picture.Width/2, picture.Height-h.top/2-20
	width, height := 10*len(h.clock), 10
	if h.horizontal {
		x, y = h.left/7+20, picture.Height/2
		fill(picture, 0, x, y-4*len(h.clock), height, width, 0)
	} else {
		fill(picture, 0, x-4*len(h.clock), y, width, height, 0)
	}
	h.clock = clockText(float32(pts) / float32(h.rate))
	if h.horizontal {
		y -= 4 * len(h.clock)
	} else {
		x -= 4 * len(h.clock)
	}
	writeText(picture, x, y, h.clock, h.horizontal)
}
