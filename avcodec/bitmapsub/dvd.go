// DVD subtitle decoder
// Copyright (c) 2005 Fabrice Bellard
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

// Ported to Go from libavcodec/dvdsubdec.c and libavcodec/dvdsub.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// dvdName and dvdLongName are the names of the decoder and the encoder.
const dvdName, dvdLongName = "dvdsub", "DVD subtitles"

// These are the names of the options.
const (
	paletteOption     = "palette"
	paletteFileOption = "ifo_palette"
)

func init() {
	registerDecoder(dvdName, dvdLongName, avcodec.DVDSubtitle, newDVDDecoder, paletteOption, paletteFileOption, forcedOnly)
}

// dvdPalette contains the 16 colors of a stream. The colors have no alpha.
type dvdPalette [16]uint32

// parseDVDPalette reads hexadecimal numbers with commas between them.
//
// Parameters:
//   - text: the numbers.
func parseDVDPalette(text string) *dvdPalette {
	const spaces = " \t\n\v\f\r"
	p := new(dvdPalette)
	for i := range p {
		value, size := cscan.Integer(strings.TrimLeft(text, spaces), 16)
		if size > 0 {
			text = strings.TrimLeft(text, spaces)[size:]
		}
		p[i] = uint32(value)
		text = strings.TrimLeft(text, spaces+",")
	}
	return p
}

// readDVDPalette reads the palette from an information file of a DVD. Such a file has the extension IFO.
//
// Parameters:
//   - path: the path of the file.
func readDVDPalette(path string) (*dvdPalette, error) {
	const mark, tableStart, chainStart, paletteStart, sectorSize = "DVDVIDEO-VTS", 0xCC, 0x0C, 0xA4, 2048
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	start := make([]byte, len(mark))
	if _, err := io.ReadFull(file, start); err != nil || string(start) != mark {
		return nil, invalid("%q is not a proper IFO file", path)
	}
	// number reads a number at a position.
	number := func(position int64) (int64, error) {
		var data [4]byte
		_, err := file.ReadAt(data[:], position)
		return int64(binary.BigEndian.Uint32(data[:])), err
	}
	table, err := number(tableStart)
	if err != nil {
		return nil, err
	}
	table *= sectorSize
	chain, err := number(table + chainStart)
	if err != nil {
		return nil, err
	}
	var colors [len(dvdPalette{})][4]byte
	p := new(dvdPalette)
	for i := range p {
		c := &colors[i]
		if _, err := file.ReadAt(c[:], table+chain+paletteStart+int64(i*len(c))); err != nil {
			return nil, err
		}
		p[i] = standardMatrix.toRGB(c[1], c[3], c[2])
	}
	return p, nil
}

// dvdDecoder is the decoder for the subtitles of a DVD.
type dvdDecoder struct {
	format
	forcedOnly bool
	palette    *dvdPalette // It is nil if the file has no palette. Then the decoder uses shades of gray.
	parts      []byte      // The start of a subtitle that is in more than one packet.
	colors     [4]byte     // The numbers of the colors in the palette. They stay for the next subtitles.
	alpha      [256]byte
}

// newDVDDecoder makes the decoder. The parameters are those of [registerDecoder].
func newDVDDecoder(f format, options *avutil.Options) (packetReader, error) {
	d := &dvdDecoder{format: f, forcedOnly: options.Bool(forcedOnly, false)}
	header, _, _ := strings.Cut(string(f.stream.Extradata), "\x00")
	for line := range strings.FieldsFuncSeq(header, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if text, found := strings.CutPrefix(line, "palette:"); found {
			d.palette = parseDVDPalette(text)
		} else if text, found := strings.CutPrefix(line, "size:"); found {
			var width, height int
			if cscan.Scan(text, "%dx%d", &width, &height) == 2 {
				if err := d.setSize(width, height); err != nil {
					return nil, err
				}
			}
		}
	}
	if path := options.String(paletteFileOption, ""); path != "" {
		p, err := readDVDPalette(path)
		if err != nil {
			return nil, fmt.Errorf("the palette of a DVD: %w", err)
		}
		d.palette = p
	}
	if text := options.String(paletteOption, ""); text != "" {
		d.palette = parseDVDPalette(text)
	}
	return d, nil
}

// errMoreData is the result if the subtitle continues in the next packet.
var errMoreData = invalid("a subtitle is not complete")

// read implements [packetReader]. As in C, a subtitle that is not correct is not an error.
func (d *dvdDecoder) read(p *avcodec.Packet, start int64) (*avutil.Frame, error) {
	const largest = 1 << 16
	data := p.Data
	hasParts := len(d.parts) > 0
	// keep adds the packet to the parts.
	keep := func() error {
		if len(d.parts)+len(p.Data) >= largest {
			d.parts = d.parts[:0]
			return invalid("a subtitle with more than %d bytes", largest)
		}
		d.parts = append(d.parts, p.Data...)
		return nil
	}
	if hasParts {
		if err := keep(); err != nil {
			return nil, err
		}
		data = d.parts
	}
	s, isMenu, err := d.decode(data)
	switch {
	case err == errMoreData:
		if hasParts {
			return nil, nil
		}
		return nil, keep()
	case err != nil:
		d.parts = d.parts[:0]
		return nil, nil
	case len(s.Regions) == 0 || !isMenu && !crop(&s.Regions[0]) || d.forcedOnly && !s.Regions[0].Forced:
		return nil, nil
	}
	d.parts = d.parts[:0]
	return &avutil.Frame{PTS: start, Subtitle: s}, nil
}

// dvdImage is the description of an image in the commands.
type dvdImage struct {
	left, right, top, bottom int
	fields                   [2]int // The positions of the even rows and the odd rows, or -1.
	manyColors               bool   // The pixels have 8 bits. HD DVDs can have such images.
	palette                  []byte // The colors for such an image, or nil.
}

// decode reads the commands of a subtitle.
//
// Parameters:
//   - data: the subtitle.
//
// The result isMenu shows that the subtitle belongs to a menu.
func (d *dvdDecoder) decode(data []byte) (s *avutil.Subtitle, isMenu bool, err error) {
	if len(data) < 10 {
		return nil, false, invalid("a subtitle with %d bytes", len(data))
	}
	// The subtitles of HD DVDs start with zero, and have positions with 4 bytes.
	offsetSize, sizeAt := 2, 0
	if binary.BigEndian.Uint16(data) == 0 {
		offsetSize, sizeAt = 4, 2
	}
	offset := func(at int) int {
		if offsetSize == 4 {
			return int(int32(binary.BigEndian.Uint32(data[at:])))
		}
		return int(binary.BigEndian.Uint16(data[at:]))
	}
	s = new(avutil.Subtitle)
	last := len(data) - 2 - offsetSize
	position := offset(sizeAt + offsetSize)
	if position < 0 || position > last {
		if uint32(position) > uint32(offset(sizeAt)) {
			return s, false, nil
		}
		return nil, false, errMoreData
	}
	image := dvdImage{}
	for position > 0 && position < last {
		date := uint32(binary.BigEndian.Uint16(data[position:])) << 10 / 90
		next := offset(position + 2)
		image.left, image.right, image.top, image.bottom, image.fields = 0, 0, 0, 0, [2]int{-1, -1}
		commands := data[position+2+offsetSize:]
		for len(commands) > 0 {
			command := commands[0]
			size := dvdCommandSizes[command]
			if size < 0 {
				break
			}
			if commands = commands[1:]; len(commands) < size {
				return nil, false, invalid("the command %#x", command)
			}
			switch command {
			case dvdMenu:
				isMenu = true
			case dvdStart:
				s.Start = date
			case dvdStop:
				s.End = date
			default:
				d.setProperty(&image, command, commands[:size])
			}
			commands = commands[size:]
		}
		if max(image.fields[0], image.fields[1]) >= len(data) {
			return nil, false, invalid("the position of an image")
		}
		if image.right >= image.left && image.bottom > image.top && min(image.fields[0], image.fields[1]) >= 0 {
			region, err := d.draw(&image, data)
			if err != nil {
				return nil, false, err
			}
			region.Forced = isMenu
			s.Regions = []avutil.SubtitleRegion{region}
		}
		if next <= position {
			break
		}
		position = next
	}
	if len(s.Regions) == 0 {
		return nil, false, invalid("a subtitle without an image")
	}
	return s, isMenu, nil
}

// These are the commands. Those with a large number are for HD DVDs.
const (
	dvdMenu      = 0x00
	dvdStart     = 0x01
	dvdStop      = 0x02
	dvdColors    = 0x03
	dvdAlpha     = 0x04
	dvdArea      = 0x05
	dvdFields    = 0x06
	dvdHDPalette = 0x83
	dvdHDAlpha   = 0x84
	dvdHDArea    = 0x85
	dvdHDFields  = 0x86
	dvdEnd       = 0xFF
)

// dvdCommandSizes contains the size of the parameters of each command. It is -1 for other commands, which end the list.
var dvdCommandSizes = func() (sizes [256]int) {
	for i := range sizes {
		sizes[i] = -1
	}
	for command, size := range map[byte]int{
		dvdMenu: 0, dvdStart: 0, dvdStop: 0, dvdColors: 2, dvdAlpha: 2, dvdArea: 6, dvdFields: 4,
		dvdHDPalette: 256 * 3, dvdHDAlpha: 256, dvdHDArea: 6, dvdHDFields: 8,
	} {
		sizes[command] = size
	}
	return sizes
}()

// setProperty does a command that changes the description of the image.
//
// Parameters:
//   - image: the image.
//   - command: the command.
//   - data: its parameters.
func (d *dvdDecoder) setProperty(image *dvdImage, command byte, data []byte) {
	// digits reads four numbers with 4 bits. The last number comes first.
	digits := func(out []byte) {
		out[3], out[2], out[1], out[0] = data[0]>>4, data[0]&15, data[1]>>4, data[1]&15
	}
	// range12 reads two numbers with 12 bits.
	range12 := func(b []byte) (first, last int) { return int(b[0])<<4 | int(b[1]>>4), int(b[1]&15)<<8 | int(b[2]) }
	switch command {
	case dvdColors:
		digits(d.colors[:])
	case dvdAlpha:
		digits(d.alpha[:])
	case dvdArea, dvdHDArea:
		image.left, image.right = range12(data)
		image.top, image.bottom = range12(data[3:])
		image.manyColors = image.manyColors || command == dvdHDArea
	case dvdFields:
		image.fields = [2]int{int(binary.BigEndian.Uint16(data)), int(binary.BigEndian.Uint16(data[2:]))}
	case dvdHDFields:
		image.fields = [2]int{int(binary.BigEndian.Uint32(data)), int(binary.BigEndian.Uint32(data[4:]))}
	case dvdHDPalette:
		image.palette = data
	case dvdHDAlpha:
		for i, transparency := range data {
			d.alpha[i] = 0xFF - transparency
		}
	}
}

// draw decodes an image.
//
// Parameters:
//   - image: the description.
//   - data: the subtitle.
func (d *dvdDecoder) draw(image *dvdImage, data []byte) (avutil.SubtitleRegion, error) {
	region := avutil.SubtitleRegion{
		X: image.left, Y: image.top, Width: image.right - image.left + 1, Height: image.bottom - image.top + 1,
	}
	region.Linesize = region.Width
	region.Pixels = make([]byte, region.Width*region.Height)
	for field, start := range image.fields {
		if !drawDVDField(&region, field, data[start:], image.manyColors) {
			return region, invalid("the rows of an image")
		}
	}
	if !image.manyColors {
		region.Palette = d.fewColors()
	} else if image.palette == nil {
		return region, invalid("the palette of an image is missing")
	} else {
		region.Palette = make([]uint32, len(d.alpha))
		for i, alpha := range d.alpha {
			c := image.palette[3*i:]
			region.Palette[i] = uint32(alpha)<<24 | standardMatrix.toRGB(c[0], c[2], c[1])
		}
	}
	return region, nil
}

// drawDVDField decodes one half of the rows. The result is false if the data is not correct.
//
// Parameters:
//   - region: the image.
//   - field: 0 for the even rows, or 1 for the odd rows.
//   - data: the runs.
//   - manyColors: refer to [dvdImage].
func drawDVDField(region *avutil.SubtitleRegion, field int, data []byte, manyColors bool) bool {
	readRun := readShortRun
	if manyColors {
		readRun = readLongRun
	}
	r := bitio.NewReader(data)
	for y := field; y < region.Height; y += 2 {
		for row := region.Pixels[y*region.Linesize:][:region.Width]; len(row) > 0; {
			if r.Left() < 0 {
				return false
			}
			length, color := readRun(&r)
			if length == toEnd {
				length = len(row)
			}
			if length > len(row) {
				return false
			}
			fill(row[:length], color)
			row = row[length:]
		}
		r.Align()
	}
	return true
}

// toEnd is the length of a run that continues until the end of the row.
const toEnd = math.MaxInt

// readShortRun reads a run for an image with 4 colors. The code has 4, 8, 12 or 16 bits.
//
// Parameters:
//   - r: the reader.
func readShortRun(r *bitio.Reader) (length int, color byte) {
	code := uint32(0)
	for least := uint32(1); code < least && least <= 0x40; least <<= 2 {
		code = code<<4 | r.Bits(4)
	}
	if code < 4 {
		return toEnd, byte(code)
	}
	return int(code >> 2), byte(code & 3)
}

// readLongRun reads a run for an image with 256 colors.
//
// Parameters:
//   - r: the reader.
func readLongRun(r *bitio.Reader) (length int, color byte) {
	hasLength := r.Flag()
	if r.Flag() {
		color = byte(r.Bits(8))
	} else {
		color = byte(r.Bits(2))
	}
	switch {
	case !hasLength:
		return 1, color
	case !r.Flag():
		return int(r.Bits(3)) + 2, color
	}
	if length = int(r.Bits(7)); length == 0 {
		return toEnd, color
	}
	return length + 9, color
}

// fewColors returns the colors of an image with 4 colors. If there is no palette, each color becomes a shade of gray.
func (d *dvdDecoder) fewColors() []uint32 {
	colors := make([]uint32, len(d.colors))
	if d.palette != nil {
		for i, number := range d.colors {
			colors[i] = uint32(d.alpha[i])*17<<24 | d.palette[number]&0xFFFFFF
		}
		return colors
	}
	shades := map[byte]uint32{} // The shade for each number of a color that a player can see.
	for i, number := range d.colors {
		if d.alpha[i] != 0 {
			shades[number] = 0
		}
	}
	levels := [...][]uint32{nil, {0xFF}, {0, 0xFF}, {0, 0x80, 0xFF}, {0, 0x55, 0xAA, 0xFF}}[len(shades)]
	next := 0
	clear(shades)
	for i, number := range d.colors {
		if d.alpha[i] == 0 {
			continue
		}
		shade, known := shades[number]
		if !known {
			shade = 0xFF * levels[next] >> 8
			shades[number] = shade
			next++
		}
		colors[i] = uint32(d.alpha[i])*17<<24 | shade*0x010101
	}
	return colors
}

// crop removes the transparent rows and columns at the sides of an image. The result is false if the player shows nothing.
//
// Parameters:
//   - region: the image.
func crop(region *avutil.SubtitleRegion) bool {
	var isVisible [256]bool
	for i, color := range region.Palette {
		isVisible[i] = color>>24 != 0
	}
	left, right, top, bottom := region.Width, -1, -1, -1
	for y := range region.Height {
		row := region.Pixels[y*region.Linesize:][:region.Width]
		first := 0
		for first < len(row) && !isVisible[row[first]] {
			first++
		}
		if first == len(row) {
			continue
		}
		last := len(row) - 1
		for !isVisible[row[last]] {
			last--
		}
		if left, right, bottom = min(left, first), max(right, last), y; top < 0 {
			top = y
		}
	}
	if top < 0 {
		return false
	}
	width, height := right-left+1, bottom-top+1
	pixels := make([]byte, 0, width*height)
	for y := range height {
		pixels = append(pixels, region.Pixels[(top+y)*region.Linesize+left:][:width]...)
	}
	region.X, region.Y = region.X+left, region.Y+top
	region.Width, region.Height, region.Linesize, region.Pixels = width, height, width, pixels
	return true
}
