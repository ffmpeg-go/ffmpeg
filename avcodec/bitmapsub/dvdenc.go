// DVD subtitle encoder
// Copyright (c) 2005 Wolfram Gloger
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

// Ported to Go from libavcodec/dvdsubenc.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	const evenRowsOption = "even_rows_fix"
	registerEncoder(dvdName, dvdLongName, avcodec.DVDSubtitle, func(stream *avcodec.Parameters, options *avutil.Options) (packetWriter, error) {
		e := &dvdEncoder{palette: &usualDVDPalette, evenRows: options.Bool(evenRowsOption, false), width: stream.Width, height: stream.Height}
		if text := options.String(paletteOption, ""); text != "" {
			e.palette = parseDVDPalette(text)
		}
		stream.Extradata = e.header()
		return e, nil
	}, paletteOption, evenRowsOption)
}

// usualDVDPalette contains the colors of a stream if the user selects no colors.
var usualDVDPalette = dvdPalette{
	0x000000, 0x0000FF, 0x00FF00, 0xFF0000, 0xFFFF00, 0xFF00FF, 0x00FFFF, 0xFFFFFF,
	0x808000, 0x8080FF, 0x800080, 0x80FF80, 0x008080, 0xFF8080, 0x555555, 0xAAAAAA,
}

// dvdEncoder is the encoder for the subtitles of a DVD.
type dvdEncoder struct {
	palette       *dvdPalette
	evenRows      bool // Add a row to an image if its height is odd. Some players need this.
	width, height int  // The size of the video, or zero.
}

// header returns the header of the stream. It is a text with the size of the video and the palette.
func (e *dvdEncoder) header() (header []byte) {
	if e.width != 0 && e.height != 0 {
		header = fmt.Appendf(header, "size: %dx%d\n", e.width, e.height)
	}
	separator := "palette: "
	for _, color := range e.palette {
		header = fmt.Appendf(header, "%s%06x", separator, color&0xFFFFFF)
		separator = ", "
	}
	return append(header, '\n')
}

// write implements [packetWriter].
func (e *dvdEncoder) write(s *avutil.Subtitle, _ int64) ([]byte, error) {
	image, colors, numbers, err := e.convert(s.Regions)
	if err != nil {
		return nil, err
	}
	const headerSize, commandsSize = 4, 17 + 21
	if headerSize+image.Height*((image.Width+1)/2)+commandsSize > largestPacket {
		return nil, errTooLarge
	}
	out := make([]byte, headerSize)
	var starts [2]int
	for field := range starts {
		starts[field] = len(out)
		for row := range fieldRows(&image, field) {
			out = appendDVDRow(out, row, &numbers)
		}
	}
	if e.evenRows && image.Height&1 != 0 {
		image.Height++
		out = append(out, 0, 0) // An empty row.
	}
	right, bottom := image.X+image.Width-1, image.Y+image.Height-1
	if e.width > 0 && right > e.width || e.height > 0 && bottom > e.height {
		return nil, fmt.Errorf("the video with the size %dx%d is too small for a subtitle at %dx%d", e.width, e.height, right, bottom)
	}

	binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
	showCommand := byte(dvdStart)
	if slices.ContainsFunc(s.Regions, func(r avutil.SubtitleRegion) bool { return r.Forced }) {
		showCommand = dvdMenu
	}
	// range12 returns two numbers with 12 bits.
	range12 := func(first, last int) []byte { return []byte{byte(first >> 4), byte(first<<4 | last>>8&15), byte(last)} }
	stop := len(out) + 24 // The position of the commands that remove the subtitle.
	out = append(out, 0, 0, byte(stop>>8), byte(stop))
	out = append(out, dvdColors, byte(colors[3].number<<4|colors[2].number), byte(colors[1].number<<4|colors[0].number))
	out = append(out, dvdAlpha, colors[3].alpha&0xF0|colors[2].alpha>>4, colors[1].alpha&0xF0|colors[0].alpha>>4)
	out = append(append(append(out, dvdArea), range12(image.X, right)...), range12(image.Y, bottom)...)
	out = append(out, dvdFields, byte(starts[0]>>8), byte(starts[0]), byte(starts[1]>>8), byte(starts[1]))
	out = append(out, showCommand, dvdEnd)
	out = binary.BigEndian.AppendUint16(out, uint16(s.End*90>>10))
	out = append(out, byte(stop>>8), byte(stop), dvdStop, dvdEnd)
	binary.BigEndian.PutUint16(out, uint16(len(out)))
	return out, nil
}

// appendDVDRow adds a row.
//
// Parameters:
//   - out: the packet.
//   - row: the pixels.
//   - numbers: the number from 0 to 3 for each color.
func appendDVDRow(out, row []byte, numbers *[256]byte) []byte {
	const longest = 0xFF
	isHalf := false // The last byte has space for 4 bits.
	// put writes 4 bits.
	put := func(values ...int) {
		for _, value := range values {
			if isHalf {
				out[len(out)-1] |= byte(value & 15)
			} else {
				out = append(out, byte(value<<4))
			}
			isHalf = !isHalf
		}
	}
	for len(row) > 0 {
		color, length := int(numbers[row[0]]), runAt(row)
		if length >= 0x40 && length == len(row) {
			put(0, 0, 0, color) // The run continues until the end of the row.
			break
		}
		length = min(length, longest)
		switch code := length<<2 | color; {
		case length < 0x04:
			put(code)
		case length < 0x10:
			put(length>>2, code)
		case length < 0x40:
			put(0, length>>2, code)
		default:
			put(0, length>>6, length>>2, code)
		}
		row = row[length:]
	}
	return out
}

// dvdColor is one of the four colors of an image.
type dvdColor struct {
	number int  // The number of the color in the palette of the stream.
	alpha  byte // 0x00, 0x80 or 0xFF.
}

// convert makes one image and selects its four colors. The result numbers has the number from 0 to 3 for each value of a pixel.
//
// Parameters:
//   - regions: the images of the subtitle.
func (e *dvdEncoder) convert(regions []avutil.SubtitleRegion) (
	image avutil.SubtitleRegion, colors [4]dvdColor, numbers [256]byte, err error) {
	first := &regions[0]
	image = avutil.SubtitleRegion{X: first.X, Y: first.Y, Width: first.Width, Height: first.Height}
	var hits dvdHits
	if len(regions) > 1 {
		right, bottom := image.X+image.Width, image.Y+image.Height
		for _, r := range regions[1:] {
			image.X, image.Y = min(image.X, r.X), min(image.Y, r.Y)
			right, bottom = max(right, r.X+r.Width), max(bottom, r.Y+r.Height)
		}
		image.Width, image.Height = right-image.X, bottom-image.Y
		if err := avutil.CheckImageSize(image.Width, image.Height); err != nil {
			return image, colors, numbers, err
		}
		// The pixels between the images are transparent.
		hits[0] = uint32(image.Width * image.Height)
		for _, r := range regions {
			hits[0] -= uint32(r.Width * r.Height)
		}
	}
	for i := range regions {
		e.count(&hits, &regions[i])
	}
	if colors = e.selectColors(&hits); len(regions) == 1 {
		return *first, colors, e.nearestColors(first.Palette, colors), nil
	}
	for i := range colors {
		numbers[i] = byte(i)
	}
	image.Linesize = image.Width
	image.Pixels = make([]byte, image.Width*image.Height)
	for i := range regions {
		r := &regions[i]
		nearest := e.nearestColors(r.Palette, colors)
		for y := range r.Height {
			out := image.Pixels[(r.Y-image.Y+y)*image.Linesize+r.X-image.X:]
			for x, pixel := range r.Pixels[y*r.Linesize:][:r.Width] {
				out[x] = nearest[pixel]
			}
		}
	}
	return image, colors, numbers, nil
}

// dvdHits contains the number of pixels for each color. The first number is for transparent pixels. The next 16 numbers are for the
// colors of the palette with a small alpha, and the last 16 numbers are for the same colors without transparency.
type dvdHits [1 + 2*16]uint32

const (
	softColors  = 1  // The position of the first color with a small alpha in [dvdHits].
	solidColors = 17 // The position of the first color without transparency.
)

// colorDistance compares two colors. The parts of a color with a high transparency are less important.
//
// Parameters:
//   - a, b: the colors.
func colorDistance(a, b uint32) (distance int) {
	alphaA, alphaB := 8, 8
	for shift := 24; shift >= 0; shift -= 8 {
		difference := alphaA*int(a>>shift&0xFF) - alphaB*int(b>>shift&0xFF)
		distance += difference * difference
		alphaA, alphaB = int(a>>28), int(b>>28)
	}
	return distance
}

// count adds the pixels of an image to the numbers.
//
// Parameters:
//   - hits: the numbers.
//   - r: the image.
func (e *dvdEncoder) count(hits *dvdHits, r *avutil.SubtitleRegion) {
	var pixels [256]uint32
	for y := range r.Height {
		for _, pixel := range r.Pixels[y*r.Linesize:][:r.Width] {
			pixels[pixel]++
		}
	}
	for i, number := range pixels {
		if number == 0 {
			continue
		}
		color := colorAt(r.Palette, i)
		group := softColors
		switch {
		case color < 0x33<<24:
			hits[0] += number
			continue
		case color >= 0xCC<<24:
			group = solidColors
		}
		best, bestDistance := 0, math.MaxInt
		for j, other := range e.palette {
			if distance := colorDistance(alphaMask|color, alphaMask|other); distance < bestDistance {
				best, bestDistance = j, distance
			}
		}
		hits[group+best] += number
	}
}

// selectColors returns the four colors with the largest number of pixels. The order is that of most DVDs: the background, the text and
// the outline.
//
// Parameters:
//   - hits: the numbers. The function changes them.
func (e *dvdEncoder) selectColors(hits *dvdHits) (colors [4]dvdColor) {
	hits[0] *= 16 // The background can have a small number of pixels, but it is important.
	for i, color := range e.palette {
		// Clear and dark parts of a color make it more visible.
		strongParts := uint32(0)
		for range 3 {
			if part := color & 0xFF; part < 0x40 || part >= 0xC0 {
				strongParts++
			}
			color >>= 8
		}
		factor := 2 + min(strongParts, 2)
		hits[softColors+i] *= factor
		hits[solidColors+i] *= factor
	}
	var selected [4]int
	for i := range selected {
		for j, number := range hits {
			if number > hits[selected[i]] {
				selected[i] = j
			}
		}
		hits[selected[i]] = 0
	}

	// colorOf returns the color for a position in the numbers.
	colorOf := func(position int) uint32 {
		switch {
		case position == 0:
			return 0
		case position < solidColors:
			return 0x80<<24 | e.palette[position-softColors]
		}
		return alphaMask | e.palette[position-solidColors]
	}
	for i, usual := range [...]uint32{0, 0xFFFFFFFF, 0xFF000000} {
		best := colorDistance(usual, colorOf(selected[i]))
		for j := i + 1; j < len(selected); j++ {
			if distance := colorDistance(usual, colorOf(selected[j])); distance < best {
				selected[i], selected[j], best = selected[j], selected[i], distance
			}
		}
	}
	for i, position := range selected {
		if position != 0 {
			colors[i] = dvdColor{(position - 1) & 15, byte(colorOf(position) >> 24)}
		}
	}
	return colors
}

// nearestColors returns the number from 0 to 3 for each color of a palette.
//
// Parameters:
//   - palette: the palette of an image.
//   - colors: the four colors.
func (e *dvdEncoder) nearestColors(palette []uint32, colors [4]dvdColor) (nearest [256]byte) {
	for i := range nearest {
		best := math.MaxInt
		for j, c := range colors {
			own := uint32(c.alpha)<<24 | e.palette[c.number]
			if distance := colorDistance(own, colorAt(palette, i)); distance < best {
				nearest[i], best = byte(j), distance
			}
		}
	}
	return nearest
}
