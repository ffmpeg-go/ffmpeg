// SoX Effect Spectrogram
// Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/spectrogram.c in sox_ng 14.9.0.1.

package spectrogram

import (
	"fmt"
	"image"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/internal/ctext"
)

// The sizes of the borders in pixels.
const (
	below      = 48
	above      = 30
	titleSpace = 20
	left       = 58
	between    = 37 // Between the spectrum and the scale of the levels.
	scaleWidth = 14
	right      = 35
)

// drawing makes the picture from the levels of all channels.
type drawing struct {
	canvas
	*layout
	channels       []*channel
	low, high      float64 // The limits of the frequencies.
	columns        int     // The number of columns that have levels.
	spectrumHeight int     // The height of the spectra of all channels together.
	gain           float32 // The correction for the option -n.
	tick           int     // The length of the small lines at the labels.
}

// draw returns the picture.
//
// Parameters:
//   - l: the sizes.
//   - channels: the channels. The first one is at the top.
func draw(l *layout, channels []*channel) image.Image {
	d := &drawing{layout: l, channels: channels, low: l.low, high: l.high, columns: len(channels[0].columns), tick: 3}
	if d.high < 0 {
		d.high = l.rate / 2
	}
	if d.low < 0 {
		d.low = 0
		if l.logarithmic {
			d.low = 1
		}
	}
	if l.normalize {
		d.gain = float32(-channels[0].peak)
	}
	d.spectrumHeight = l.rows + (len(channels)-1)*d.pitch()
	width, height := d.columns, d.spectrumHeight
	if !l.raw {
		width += left + between + scaleWidth + right
		height += below + above
		if l.title != "" {
			height += titleSpace
		}
	}
	if l.noAxes {
		d.tick = 2
	}
	d.canvas = newCanvas(width, height, l.palette())
	d.drawSpectra()
	if !l.raw {
		d.drawTitles()
		d.drawTime()
		if l.logarithmic {
			d.drawLogarithmic()
		} else {
			d.drawFrequencies()
		}
		d.drawLevels()
	}
	return d.canvas
}

// lines tells if there are lines around the spectra.
func (d *drawing) lines() bool { return !d.raw && !d.noAxes }

// pitch returns the distance between the spectra of two channels.
func (d *drawing) pitch() int {
	if d.lines() {
		return d.rows + 1
	}
	return d.rows
}

// frequency returns the frequency for a pixel row.
//
// Parameters:
//   - row: the row in the spectrum.
func (d *drawing) frequency(row int) float64 {
	if d.logarithmic {
		low, high := float64(math.Log10(d.low)), float64(math.Log10(d.high))
		return math.Pow(10, float64(float64(row)*((high-low)/float64(d.rows-1)))+low)
	}
	return float64(float64(row)*((d.high-d.low)/float64(d.rows-1))) + d.low
}

// nextFrequency returns the frequency that ends the range of a pixel row for the option -i.
//
// The C version calculates "row + 1 * factor" instead of "(row + 1) * factor". The port gives the same picture. On a
// logarithmic axis, the C version always stops with a memory error, thus the port uses the correct frequency.
//
// Parameters:
//   - row: the row in the spectrum.
func (d *drawing) nextFrequency(row int) float64 {
	if d.logarithmic {
		return d.frequency(row + 1)
	}
	return float64(row) + (d.high-d.low)/float64(d.rows-1) + d.low
}

// bin returns the position of a frequency in the levels of a column.
//
// Parameters:
//   - frequency: the frequency.
func (d *drawing) bin(frequency float64) float64 {
	return min(frequency*float64(d.rows)/(d.rate/2), float64(d.rows))
}

// sampler returns the function that gets the level for a pixel row from a column.
//
// Parameters:
//   - row: the row in the spectrum.
func (d *drawing) sampler(row int) func(column []float32) float32 {
	if !d.interpolate {
		nearest := min(int(math.RoundToEven(d.bin(d.frequency(row)))), d.rows-1)
		return func(column []float32) float32 { return column[nearest] }
	}
	// The C version reads the memory after the list for the frequencies above the limit. Here, the last level continues.
	at := func(column []float32, i int) float32 { return column[min(i, d.rows-1)] }
	from, to := float32(d.bin(d.frequency(row))), float32(d.bin(d.nextFrequency(row)))
	first, last := int(from), int(to)
	start, end := from-float32(first), to-float32(last)
	if to-from <= 1 {
		return func(column []float32) float32 {
			level := at(column, first)
			if start == 0 {
				return level // The next level can be infinite.
			}
			return level + float32(start*(at(column, first+1)-level))
		}
	}
	return func(column []float32) float32 {
		count := float32(1 - float64(start))
		sum := float32(at(column, first) * count)
		for i := first + 1; i < last; i++ {
			sum += at(column, i)
			count++
		}
		sum += float32(at(column, last) * end)
		count += end
		return sum / count
	}
}

// drawSpectra draws the levels and the lines around them.
func (d *drawing) drawSpectra() {
	x0, y0 := left, below
	if d.raw {
		x0, y0 = 0, 0
	}
	for row := range d.rows {
		sample := d.sampler(row)
		for i, c := range d.channels {
			y := y0 + (len(d.channels)-1-i)*d.pitch() + row
			line := d.Pix[(d.height-1-y)*d.Stride+x0:]
			for x, column := range c.columns {
				line[x] = d.color(float64(sample(column) + d.gain))
			}
		}
	}
	if !d.lines() {
		return
	}
	for i := range d.channels {
		y := y0 + i*d.pitch()
		d.vertical(x0-1, y, d.rows)
		d.vertical(x0+d.columns, y, d.rows)
		d.horizontal(x0-1, y-1, d.columns+2)
		d.horizontal(x0-1, y+d.rows, d.columns+2)
	}
}

// drawTitles writes the title at the top and the comment at the bottom, if there is sufficient space.
func (d *drawing) drawTitles() {
	if size := textWidth(d.title); size <= d.width {
		d.print((d.width-size)/2, d.height-fontHeight, text, d.title)
	}
	if textWidth(d.comment) <= d.width {
		d.print(1, fontHeight, text, d.comment)
	}
}

// drawTime draws the horizontal axis.
func (d *drawing) drawTime() {
	end := d.start + float64(d.columns)*float64(d.step)*float64(d.blocks)/d.rate
	a := newAxis(float32(d.start), float32(end), d.columns, letterWidth*9/2)
	name := "Time (" + a.prefix + "s)"
	d.print(left+(d.columns-textWidth(name))/2, 24, text, name)
	top := below + d.spectrumHeight
	for i, value := range a.values {
		x := left
		if d.columns > 0 {
			x = int(left + float64(d.columns)*(float64(value)-d.start)/(end-d.start))
		}
		d.vertical(x-1, below-d.tick, d.tick)
		d.vertical(x-1, top, d.tick)
		if a.isHalf(i) {
			continue
		}
		label := a.label(i)
		if d.clock && a.prefix == "" && len(a.values) > 1 && a.values[1]-a.values[0] > 1 {
			label = clock(int(value / a.unit))
		}
		x -= 3 * len(label)
		d.print(x, below-6, labels, label)
		d.print(x, top+14, labels, label)
	}
}

// clock returns a time in minutes and seconds. It includes the hours if the time has at least one.
//
// Parameters:
//   - seconds: the time.
func clock(seconds int) string {
	if seconds >= 3600 { // As in the C version, the minutes include the hours.
		return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60, seconds%60)
	}
	return fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
}

// drawFrequencyName writes the name of the vertical axis.
//
// Parameters:
//   - unit: the unit.
func (d *drawing) drawFrequencyName(unit string) {
	name := "Frequency (" + unit + ")"
	d.printUp(10, below+(d.spectrumHeight-textWidth(name))/2, text, name)
}

// drawFrequencyTick draws small lines at the two sides of a spectrum.
//
// Parameters:
//   - y: the position.
func (d *drawing) drawFrequencyTick(y int) {
	d.horizontal(left-d.tick, y, d.tick)
	d.horizontal(left+d.columns, y, d.tick)
}

// drawFrequencyLabel writes a label at the two sides of a spectrum.
//
// Parameters:
//   - y: the position.
//   - label: the label.
func (d *drawing) drawFrequencyLabel(y int, label string) {
	d.print(left-4-textWidth("12345"), y+5, labels, fmt.Sprintf("%5s", label))
	d.print(left+d.columns+6, y+5, labels, label)
}

// drawFrequencies draws the vertical axis if it is linear.
func (d *drawing) drawFrequencies() {
	a := newAxis(float32(d.low), float32(d.high), d.rows, fontHeight*3/2)
	d.drawFrequencyName(a.prefix + "Hz")
	// height returns the position of a value on an axis with a number of pixels.
	height := func(value float32, pixels int) float64 {
		return float64(pixels) * (float64(value) - d.low) / (d.high - d.low)
	}
	// The label at the bottom of a spectrum must not touch the label at the top of the spectrum below. The C version uses
	// this distance, which is a little less than the correct one.
	pitch := d.rows
	if d.noAxes {
		pitch--
	}
	topLabel := int(below + height(a.values[len(a.values)-1], d.rows))
	bottomLabel := int(float64(below+pitch) + height(a.values[0], d.rows))
	for i := range d.channels {
		for j, value := range a.values {
			y := int(float64(below+i*d.pitch()) + height(value, d.rows-1))
			d.drawFrequencyTick(y)
			if a.isHalf(j) || i > 0 && j == 0 && bottomLabel-topLabel < fontHeight {
				continue
			}
			label := "DC"
			if value != 0 {
				label = a.label(j)
			}
			d.drawFrequencyLabel(y, label)
		}
	}
}

// drawLogarithmic draws the vertical axis if it is logarithmic.
func (d *drawing) drawLogarithmic() {
	d.drawFrequencyName("Hz")
	low, high := float64(math.Log10(d.low)), float64(math.Log10(d.high))
	scale := float64(float32(float64(d.rows-1) / (high - low)))
	// height returns the position of a frequency. The result is negative if it is below the axis.
	height := func(frequency int) int {
		return int(max((float64(float32(math.Log10(float64(frequency))))-low)*scale, -1000))
	}
	inside := func(y int) bool { return y >= 0 && y < d.rows }
	digits := "" // The first digits of the frequencies that have a label.
	for i := range d.channels {
		base := below + i*d.pitch()
		for exponent := int(low); exponent <= int(high); exponent++ {
			decade := int(math.Pow10(exponent))
			for j := 1; j < 10; j++ {
				if y := height(j * decade); inside(y) {
					d.drawFrequencyTick(base + y)
				}
			}
			if digits == "" {
				top := height(10 * decade)
				switch {
				case top-height(9*decade) >= fontHeight*3/2:
					digits = "123456789"
				case top-height(5*decade) >= fontHeight*3/2:
					digits = "125"
				default:
					digits = "1"
				}
			}
			for _, digit := range digits {
				frequency := int(digit-'0') * decade
				if y := height(frequency); inside(y) {
					d.drawFrequencyLabel(base+y, fmt.Sprint(frequency))
				}
			}
		}
	}
}

// drawLevels draws the scale that shows the levels of the colors.
func (d *drawing) drawLevels() {
	size := min(400, d.spectrumHeight)
	x, y := d.width-right, below+(d.spectrumHeight-size)/2
	d.print(x-2-letterWidth, y-13, text, "dBFS")
	for i := range size {
		c := d.color(float64(d.depth) * (float64(i)/float64(size-1) - 1))
		for j := range scaleWidth {
			d.set(x-1-j, y+i, c)
		}
	}
	step := 10 * int(math.Ceil(float64(d.depth)/10*(fontHeight+2)/float64(size-1)))
	maximum := d.top - int(float64(d.gain)+.5)
	for level := 0; level <= d.depth; level += step {
		at := y + int(float64(float64(level)/float64(d.depth)*float64(size-1))+.5)
		d.print(x+1, at+5, labels, fmt.Sprintf("%+d", level-d.depth+maximum))
	}
}

// axis has the values for the labels of a linear axis.
type axis struct {
	unit   float32 // The factor for the prefix, such as 1000 for "k".
	prefix string
	values []float32
}

// newAxis selects values that have a distance of 1, 2 or 5 times a power of 10. The calculations have the precision of the C
// version.
//
// Parameters:
//   - from, to: the limits.
//   - size: the length of the axis in pixels.
//   - spacing: the minimum number of pixels between two labels.
func newAxis(from, to float32, size, spacing int) axis {
	unit := float32(1e-12)
	for _, prefix := range "pnum kMGTPE" {
		distance := float32(size) / ((to - from) / unit)
		for _, factor := range []float64{.1, .2, .5, 1, 2, 5, 10, 20, 50} {
			if float64(float64(distance)*factor) >= float64(spacing) {
				return axis{unit, strings.TrimSpace(string(prefix)), steps(from, to, float32(float64(unit)*factor))}
			}
		}
		unit *= 1000
	}
	return axis{unit, "?", steps(from, to, unit)}
}

// tolerance is the maximum rounding error in the comparisons of the labels.
const tolerance = 1e-6

// steps returns the multiples of a step between two limits.
//
// Parameters:
//   - from, to: the limits.
//   - step: the step.
func steps(from, to, step float32) []float32 {
	first := float32(0)
	for float64(first) < float64(from)-tolerance && first+step > first {
		first += step
	}
	values := []float32{first}
	for value := first + step; float64(value) <= float64(to)+tolerance && value > values[len(values)-1]; value += step {
		values = append(values, value)
	}
	return values
}

// label returns the text for a value.
//
// Parameters:
//   - i: the position of the value.
func (a *axis) label(i int) string {
	var s strings.Builder
	ctext.Printf(&s, "%g", float64(a.values[i]/a.unit))
	return s.String()
}

// isHalf tells if a value is between two whole numbers and thus has no label. This occurs if the step is one half.
//
// Parameters:
//   - i: the position of the value.
func (a *axis) isHalf(i int) bool {
	equalsHalf := func(v float64) bool { return math.Abs(v-.5) <= tolerance }
	value := a.values[i] / a.unit
	if !equalsHalf(float64(value) - math.Floor(float64(value))) {
		return false
	}
	return i > 0 && equalsHalf(float64(value-a.values[i-1]/a.unit)) ||
		i+1 < len(a.values) && equalsHalf(float64(a.values[i+1]/a.unit-value))
}
