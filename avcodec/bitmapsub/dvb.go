// DVB subtitle decoder
// Copyright (c) 2005 Ian Caulfield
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

// Ported to Go from libavcodec/dvbsubdec.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// dvbName and dvbLongName are the names of the decoder and the encoder.
const dvbName, dvbLongName = "dvbsub", "DVB subtitles"

func init() {
	const (
		endOption, paletteOption, streamOption = "compute_edt", "compute_clut", "dvb_substream"

		mostStreams = 64
	)
	registerDecoder(dvbName, dvbLongName, avcodec.DVBSubtitle, func(f format, options *avutil.Options) (packetReader, error) {
		d := &dvbDecoder{
			format: f, endFromNext: options.Bool(endOption, false),
			makePalette: options.NamedInt(paletteOption, paletteIfMissing, paletteOnce, paletteAlways,
				map[string]int{"auto": paletteIfMissing, "true": paletteAlways, "false": paletteNever}),
			pages: [2]int{allPages, allPages}, version: -1, screenVersion: -1, lastStart: avutil.NoTimestamp, content: newDVBContent(),
		}
		const entrySize = 5 // The numbers of two pages, and the type.
		if number, data := options.Int(streamOption, -1, -1, mostStreams-1), f.stream.Extradata; number >= 0 &&
			(len(data) == 4 || len(data) >= entrySize && len(data)%entrySize == 0) {
			if len(data) > entrySize*number+2 {
				data = data[entrySize*number:]
			}
			d.pages = [2]int{int(binary.BigEndian.Uint16(data)), int(binary.BigEndian.Uint16(data[2:]))}
		}
		return d, nil
	}, endOption, paletteOption, streamOption)
}

// allPages is the number of a page that selects all pages.
const allPages = -1

// These are the values of the option that makes a palette from the shape of the text.
const (
	paletteOnce      = -2 // The first image gives the palette for all images of a region.
	paletteIfMissing = -1
	paletteNever     = 0
	paletteAlways    = 1
)

// These are the types of the segments.
const (
	dvbPage    = 0x10
	dvbRegion  = 0x11
	dvbPalette = 0x12
	dvbObject  = 0x13
	dvbScreen  = 0x14
	dvbEnd     = 0x80
)

const (
	dvbMark       = 0x0F // The first byte of a segment.
	dvbHeaderSize = 6    // The mark, the type, the page and the size.
)

// dvbColors contains the colors of a stream. Each depth has its own colors.
type dvbColors struct {
	version int
	two     [4]uint32
	four    [16]uint32
	eight   [256]uint32
}

// ofDepth returns the colors for a number of bits in each pixel.
//
// Parameters:
//   - depth: 2, 4 or 8.
func (c *dvbColors) ofDepth(depth int) []uint32 {
	switch depth {
	case 2:
		return c.two[:]
	case 8:
		return c.eight[:]
	}
	return c.four[:]
}

// usualDVBColors contains the colors of a stream that has no palette.
var usualDVBColors = makeUsualDVBColors()

// makeUsualDVBColors calculates the colors. The bits of a number select the parts of the color.
func makeUsualDVBColors() *dvbColors {
	// color returns a color with the parts of the light that the bits select. The lowest bit is for red.
	color := func(number int, light, alpha uint32) uint32 {
		return alpha<<24 | uint32(number&1)*light<<16 | uint32(number>>1&1)*light<<8 | uint32(number>>2&1)*light
	}
	c := &dvbColors{version: -1, two: [4]uint32{0, 0xFFFFFFFF, 0xFF000000, 0xFF7F7F7F}}
	for i := range c.four[1:] {
		i++
		light := uint32(255)
		if i >= 8 {
			light = 127
		}
		c.four[i] = color(i, light, 255)
	}
	for i := range c.eight[1:] {
		i++
		small, large := i, i>>4 // The bits for a small part and for a large part of the light.
		switch {
		case i < 8:
			c.eight[i] = color(i, 255, 63)
		case i&0x88 == 0x00:
			c.eight[i] = color(small, 85, 255) + color(large, 170, 0)
		case i&0x88 == 0x08:
			c.eight[i] = color(small, 85, 127) + color(large, 170, 0)
		case i&0x88 == 0x80:
			c.eight[i] = 0x7F7F7F + color(small, 43, 255) + color(large, 85, 0)
		default:
			c.eight[i] = color(small, 43, 255) + color(large, 85, 0)
		}
	}
	return c
}

// dvbPlacement puts an object into a region.
type dvbPlacement struct {
	region *dvbImage
	object uint16
	x, y   int
}

// dvbImage is a region. It contains the pixels of its objects.
type dvbImage struct {
	width, height int
	depth         int // The number of bits in each pixel.
	palette       byte
	pixels        []byte
	isDrawn       bool // An object changed the pixels.
	placements    []*dvbPlacement
	shades        []uint32 // The palette from the shape of the text.
	hasShades     bool     // The palette is for the present pixels.
}

// dvbPosition is the position of a region on the screen.
type dvbPosition struct {
	region byte
	x, y   int
}

// dvbContent contains the items that a page can use. A new page can remove them.
type dvbContent struct {
	regions  map[byte]*dvbImage
	palettes map[byte]*dvbColors
	objects  map[uint16][]*dvbPlacement // The positions of each object. The last one comes first.
}

// newDVBContent returns an empty content.
func newDVBContent() dvbContent {
	return dvbContent{map[byte]*dvbImage{}, map[byte]*dvbColors{}, map[uint16][]*dvbPlacement{}}
}

// dvbDecoder is the decoder for DVB subtitles.
type dvbDecoder struct {
	format
	endFromNext bool // A subtitle ends when the next one starts. If it is false, the page has a duration.
	makePalette int
	pages       [2]int // The numbers of the pages to show.

	content       dvbContent
	version       int // The version of the page.
	duration      uint32
	positions     []dvbPosition
	screenVersion int // The version of the description of the screen.
	left, top     int // The position of the page on the screen.
	lastStart     int64
}

// read implements [packetReader]. As in C, a segment that is not correct ends the packet, but it is not an error.
func (d *dvbDecoder) read(p *avcodec.Packet, start int64) (subtitle *avutil.Frame, err error) {
	data := p.Data
	if len(data) <= dvbHeaderSize || data[0] != dvbMark {
		return nil, invalid("a packet without a segment")
	}
	// show makes the subtitle. A packet has one subtitle.
	show := func() {
		if subtitle == nil || len(subtitle.Subtitle.Regions) == 0 {
			if s := d.show(start); s != nil {
				subtitle = &avutil.Frame{PTS: start, Subtitle: s}
			}
		}
	}
	found := map[byte]bool{}
	padded := withPadding(data)
	isCorrect := true
	for position := 0; isCorrect && len(data)-position >= dvbHeaderSize && data[position] == dvbMark; {
		header := data[position:]
		kind, page, size := header[1], int(binary.BigEndian.Uint16(header[2:])), int(binary.BigEndian.Uint16(header[4:]))
		position += dvbHeaderSize
		if len(data)-position < size {
			return nil, invalid("a segment with %d bytes", size)
		}
		if page == d.pages[0] || page == d.pages[1] || slices.Contains(d.pages[:], allPages) {
			found[kind] = true
			segment := padded[position:]
			switch kind {
			case dvbPage:
				isCorrect = d.readPage(segment, size, show)
			case dvbRegion:
				isCorrect = d.readRegion(segment, size)
			case dvbPalette:
				d.readPalette(segment, size)
			case dvbObject:
				isCorrect = d.readObject(segment, size)
			case dvbScreen:
				isCorrect = d.readScreen(segment, size)
			case dvbEnd:
				if !d.endFromNext {
					show()
				}
			}
		}
		position += size
	}
	if isCorrect && found[dvbPage] && found[dvbRegion] && found[dvbObject] {
		if !found[dvbScreen] && d.stream.Width == 0 && d.stream.Height == 0 {
			d.stream.Width, d.stream.Height = 720, 576 // The usual size from the standard.
		}
		if !found[dvbEnd] && !d.endFromNext {
			show()
		}
	}
	if d.endFromNext {
		if subtitle != nil {
			subtitle.PTS = d.lastStart
		}
		d.lastStart = start
	}
	return subtitle, nil
}

// readPage reads the positions of the regions. The result is false if the segment is not correct.
//
// Parameters:
//   - data: the data from the start of the segment to the end of the packet.
//   - size: the size of the segment.
//   - show: makes the subtitle from the last page.
func (d *dvbDecoder) readPage(data []byte, size int, show func()) bool {
	const headerSize, entrySize = 2, 6
	if size < 1 {
		return false
	}
	version, state := int(data[1]>>4), data[1]>>2&3
	if version == d.version {
		return true
	}
	d.version, d.duration = version, uint32(data[0])
	if d.endFromNext {
		show()
	}
	if state == 1 || state == 2 { // The page does not use the items before it.
		d.content = newDVBContent()
	}
	d.positions = nil
	for i := headerSize; i+entrySize <= size; i += entrySize {
		entry := data[i:]
		if slices.ContainsFunc(d.positions, func(p dvbPosition) bool { return p.region == entry[0] }) {
			break
		}
		d.positions = append(d.positions,
			dvbPosition{entry[0], int(binary.BigEndian.Uint16(entry[2:])), int(binary.BigEndian.Uint16(entry[4:]))})
	}
	return true
}

// readScreen reads the size of the screen. The result is false if the segment is not correct.
//
// Parameters:
//   - data, size: refer to [dvbDecoder.readPage].
func (d *dvbDecoder) readScreen(data []byte, size int) bool {
	const smallest, withWindow, hasWindow = 5, 13, 0x08
	if size < smallest {
		return false
	}
	version := int(data[0] >> 4)
	if version == d.screenVersion {
		return true
	}
	d.screenVersion, d.left, d.top = version, 0, 0
	if d.stream.Width == 0 || d.stream.Height == 0 {
		if d.setSize(int(binary.BigEndian.Uint16(data[1:]))+1, int(binary.BigEndian.Uint16(data[3:]))+1) != nil {
			return false
		}
	}
	if data[0]&hasWindow != 0 {
		if size < withWindow {
			return false
		}
		d.left, d.top = int(binary.BigEndian.Uint16(data[5:])), int(binary.BigEndian.Uint16(data[9:]))
	}
	return true
}

// readPalette changes the colors of a palette.
//
// Parameters:
//   - data, size: refer to [dvbDecoder.readPage].
func (d *dvbDecoder) readPalette(data []byte, size int) {
	const headerSize, smallestEntry, isLong = 2, 4, 1
	id, version := data[0], int(data[1]>>4)
	palette := d.content.palettes[id]
	if palette == nil {
		palette = new(*usualDVBColors)
		d.content.palettes[id] = palette
	}
	if palette.version == version {
		return
	}
	palette.version = version
	for i := headerSize; i+smallestEntry < size; {
		number, depths := data[i], data[i+1]
		var y, cr, cb, transparency byte
		if c := data[i+2:]; depths&isLong != 0 {
			y, cr, cb, transparency = c[0], c[1], c[2], c[3]
			i += 6
		} else {
			y, cr, cb, transparency = c[0]&0xFC, (c[0]&3<<2|c[1]>>6)<<4, c[1]<<2&0xF0, c[1]<<6
			i += 4
		}
		if y == 0 {
			transparency = 0xFF
		}
		color := uint32(0xFF-transparency)<<24 | standardMatrix.toRGB(y, cb, cr)
		switch {
		case depths&0x80 != 0 && number < 4:
			palette.two[number] = color
		case depths&0x40 != 0 && number < 16:
			palette.four[number] = color
		case depths&0x20 != 0:
			palette.eight[number] = color
		}
	}
}

// readRegion reads the description of a region. The result is false if the segment is not correct.
//
// Parameters:
//   - data, size: refer to [dvbDecoder.readPage].
func (d *dvbDecoder) readRegion(data []byte, size int) bool {
	const headerSize, entrySize, mostPixels = 10, 6, 320 * 1024 * 8 / 2
	if size < headerSize {
		return false
	}
	region := d.content.regions[data[0]]
	if region == nil {
		region = new(dvbImage)
		d.content.regions[data[0]] = region
	}
	mustFill := data[1]>>3&1 != 0
	region.width, region.height = int(binary.BigEndian.Uint16(data[2:])), int(binary.BigEndian.Uint16(data[4:]))
	pixels := region.width * region.height
	if pixels > mostPixels || avutil.CheckImageSize(region.width, region.height) != nil {
		region.width, region.height = 0, 0
		return false
	}
	if pixels != len(region.pixels) {
		region.pixels, region.isDrawn, mustFill = make([]byte, pixels), false, true
	}
	region.palette = data[7]
	var background byte
	switch region.depth = 1 << (data[6] >> 2 & 7); region.depth {
	case 2:
		background = data[9] >> 2 & 3
	case 8:
		background = data[8]
	default:
		region.depth, background = 4, data[9]>>4
	}
	if mustFill {
		fill(region.pixels, background)
	}
	d.content.removePlacements(region)
	return d.readPlacements(region, data[headerSize:], size-headerSize)
}

// removePlacements removes the objects from a region.
//
// Parameters:
//   - region: the region.
func (c *dvbContent) removePlacements(region *dvbImage) {
	for _, p := range region.placements {
		// The object exists as long as it has a position.
		rest := slices.DeleteFunc(c.objects[p.object], func(other *dvbPlacement) bool { return other == p })
		if c.objects[p.object] = rest; len(rest) == 0 {
			delete(c.objects, p.object)
		}
	}
	region.placements = nil
}

// readPlacements reads the positions of the objects in a region. The result is false if an object is not in the region.
//
// Parameters:
//   - region: the region.
//   - data: the data from the first position to the end of the packet.
//   - size: the size of the positions.
func (d *dvbDecoder) readPlacements(region *dvbImage, data []byte, size int) bool {
	const entrySize, colorsSize = 6, 2
	for i := 0; i+entrySize <= size; {
		entry := data[i:]
		p := &dvbPlacement{region: region, object: binary.BigEndian.Uint16(entry)}
		position, kind := binary.BigEndian.Uint16(entry[2:]), entry[2]>>6
		p.x, p.y = int(position&0xFFF), int(binary.BigEndian.Uint16(entry[4:])&0xFFF)
		if p.x >= region.width || p.y >= region.height {
			if _, exists := d.content.objects[p.object]; !exists {
				d.content.objects[p.object] = nil
			}
			return false
		}
		if i += entrySize; (kind == 1 || kind == 2) && i+colorsSize <= size {
			i += colorsSize // The colors for text, which the decoder does not support.
		}
		region.placements = append(region.placements, p)
		d.content.objects[p.object] = slices.Insert(d.content.objects[p.object], 0, p)
	}
	return true
}

// show makes a subtitle from the regions. The result is nil if there is no subtitle.
//
// Parameters:
//   - start: the time of the packet in microseconds.
func (d *dvbDecoder) show(start int64) *avutil.Subtitle {
	s := &avutil.Subtitle{End: d.duration * 1000}
	if d.endFromNext {
		if d.lastStart == avutil.NoTimestamp {
			return nil
		}
		s.End = uint32(avutil.RescaleTime(start-d.lastStart, avutil.Microseconds, avutil.Rational{Num: 1, Den: 1000}) - 1)
	}
	for _, p := range slices.Backward(d.positions) { // As in C, the last region comes first.
		region := d.content.regions[p.region]
		if region == nil || !region.isDrawn {
			continue
		}
		if region.pixels == nil { // The description of the region is not correct.
			s.Regions = nil
			break
		}
		palette := d.content.palettes[region.palette]
		isUsual := palette == nil
		if isUsual {
			palette = usualDVBColors
		}
		colors := palette.ofDepth(region.depth)
		if isUsual && d.makePalette < 0 || d.makePalette == paletteAlways {
			if !region.hasShades {
				region.findShades()
			}
			colors = region.shades[:len(colors)]
		}
		s.Regions = append(s.Regions, avutil.SubtitleRegion{
			X: d.left + p.x, Y: d.top + p.y, Width: region.width, Height: region.height, Linesize: region.width,
			Pixels: slices.Clone(region.pixels), Palette: slices.Clone(colors),
		})
	}
	return s
}

// findShades makes a palette from the shape of the text, and keeps it. The number of a color has no information about the color. Thus the
// function starts with the color at the sides of the region, which is transparent. The next color is always the one that touches
// the colors before it most frequently. It is more visible.
func (r *dvbImage) findShades() {
	const colors = 256
	var pixels [colors]int                  // The number of pixels of a color that touch a different color.
	touches := new([colors + 1][colors]int) // The first index is the number of the neighbor plus one, or zero outside the region.
	at := func(x, y int) int {
		if x < 0 || y < 0 || x >= r.width || y >= r.height {
			return 0
		}
		return int(r.pixels[y*r.width+x]) + 1
	}
	for y := range r.height {
		for x := range r.width {
			color := at(x, y)
			isAtEdge := false
			for _, neighbor := range [4]int{at(x-1, y), at(x+1, y), at(x, y-1), at(x, y+1)} {
				if neighbor != color {
					touches[neighbor][color-1]++
					isAtEdge = true
				}
			}
			if isAtEdge {
				pixels[color-1]++
			}
		}
	}

	scores := touches[0] // The number of times that a color touches the outside or one of the colors in the list.
	var order []int
	var isInList [colors]bool
	for len(order) < colors {
		best, bestScore := 0, int32(0)
		for color, score := range scores {
			if score > 0 && !isInList[color] {
				if relative := int32(1024 * score / pixels[color]); relative > bestScore {
					best, bestScore = color, relative
				}
			}
		}
		if bestScore == 0 {
			break
		}
		order, isInList[best] = append(order, best), true
		for color, count := range touches[best+1] {
			scores[color] += count
		}
	}
	if r.hasShades = true; r.shades == nil {
		r.shades = make([]uint32, colors)
	}
	for i, color := range order {
		value := uint32(i * 255 / max(len(order)-1, 1))
		r.shades[color] = value<<24 | value/2<<16 | value<<8 | value/2
	}
}

// readObject draws an object into the regions that use it. The result is false if the segment is not correct.
//
// Parameters:
//   - data, size: refer to [dvbDecoder.readPage].
func (d *dvbDecoder) readObject(data []byte, size int) bool {
	const headerSize, pixelsHeaderSize = 3, 7
	if size < headerSize {
		return false
	}
	placements, exists := d.content.objects[binary.BigEndian.Uint16(data)]
	if method := data[2] >> 2 & 3; !exists || method != 0 || size < pixelsHeaderSize { // The decoder supports only runs of pixels.
		return false
	}
	even, odd := int(binary.BigEndian.Uint16(data[3:])), int(binary.BigEndian.Uint16(data[5:]))
	if pixelsHeaderSize+even+odd > size {
		return false
	}
	keepsColor1 := data[2]>>1&1 != 0
	data = data[pixelsHeaderSize:]
	fields := [2][]byte{data, data[even:]}
	sizes := [2]int{even, odd}
	if odd == 0 { // The two halves of the rows are equal.
		fields[1], sizes[1] = data, even
	}
	for _, p := range placements {
		for field := range fields {
			if p.draw(field, fields[field], sizes[field], keepsColor1) && d.makePalette != paletteOnce {
				p.region.hasShades = false
			}
		}
	}
	return true
}

// These are the types of the blocks in an object. The names tell the number of bits in the pixels.
const (
	dvbPixels2  = 0x10
	dvbPixels4  = 0x11
	dvbPixels8  = 0x12
	dvbMap2To4  = 0x20
	dvbMap2To8  = 0x21
	dvbMap4To8  = 0x22
	dvbEndOfRow = 0xF0
)

// draw decodes one half of the rows of an object. The result is false if the decoder stopped before the end of the data.
//
// Parameters:
//   - field: 0 for the even rows, or 1 for the odd rows.
//   - data: the data from the first block to the end of the packet.
//   - size: the size of the blocks.
//   - keepsColor1: the pixels with the color 1 do not change the region.
func (p *dvbPlacement) draw(field int, data []byte, size int, keepsColor1 bool) bool {
	region := p.region
	region.isDrawn = true
	// The maps convert pixels to a larger number of bits.
	map2To4, map2To8 := []byte{0, 7, 8, 15}, []byte{0, 0x77, 0x88, 0xFF}
	map4To8 := make([]byte, 16)
	for i := range map4To8 {
		map4To8[i] = byte(i * 0x11)
	}
	x, y := p.x, p.y+field
	for i := 0; i < size; {
		block := data[i]
		if block != dvbEndOfRow && x >= region.width || y >= region.height {
			return false
		}
		i++
		var codes dvbCodes
		var colors []byte // The map for the pixels, or nil.
		switch block {
		case dvbPixels2:
			codes = twoBitCodes{}
			switch region.depth {
			case 4:
				colors = map2To4
			case 8:
				colors = map2To8
			}
		case dvbPixels4:
			if region.depth < 4 {
				return false
			}
			if codes = (fourBitCodes{}); region.depth == 8 {
				colors = map4To8
			}
		case dvbPixels8:
			if region.depth < 8 {
				return false
			}
			codes = eightBitCodes{}
		case dvbMap2To4:
			map2To4 = []byte{data[i] >> 4, data[i] & 15, data[i+1] >> 4, data[i+1] & 15}
			i += 2
		case dvbMap2To8:
			i += copy(map2To8, data[i:])
		case dvbMap4To8:
			i += copy(map4To8, data[i:])
		case dvbEndOfRow:
			x = p.x
			y += 2
		}
		if codes != nil {
			row := dvbRow{pixels: region.pixels[y*region.width:][:region.width], position: x, next: x, colors: colors, keepsColor1: keepsColor1}
			i += row.read(codes, data[i:], max(size-i, 0))
			x = row.next
		}
	}
	return true
}

// dvbRow is a row of a region to which a decoder adds pixels.
type dvbRow struct {
	pixels      []byte
	position    int // The position of the next pixel to change.
	next        int // The position after the pixels that the decoder read. As in C, it is larger after pixels that keep their color.
	colors      []byte
	keepsColor1 bool
}

// add adds pixels.
//
// Parameters:
//   - color: the color before its conversion.
//   - length: the number of pixels.
func (r *dvbRow) add(color byte, length int) {
	if r.keepsColor1 && color == 1 {
		r.next += length
		return
	}
	if r.colors != nil {
		color = r.colors[color]
	}
	length = max(min(length, len(r.pixels)-r.next), 0)
	fill(r.pixels[r.position:][:length], color)
	r.position += length
	r.next += length
}

// read decodes a block of runs, and returns the number of bytes in it.
//
// Parameters:
//   - codes: the type of the runs.
//   - data: the data from the first run to the end of the packet.
//   - size: the largest number of bytes in the runs.
func (r *dvbRow) read(codes dvbCodes, data []byte, size int) int {
	in := bitio.NewReader(data)
	for in.Position() < size*8 && r.next < len(r.pixels) {
		color, length, ok := codes.next(&in)
		if !ok {
			return (in.Position() + 7) / 8
		}
		r.add(color, length)
	}
	codes.skipEnd(&in)
	return (in.Position() + 7) / 8
}

// dvbCodes is a type of runs.
type dvbCodes interface {
	// next reads a run. The result ok is false at the end of the runs.
	next(r *bitio.Reader) (color byte, length int, ok bool)
	// skipEnd reads the end of the runs after a full row.
	skipEnd(r *bitio.Reader)
}

// twoBitCodes are runs for pixels with 2 bits.
type twoBitCodes struct{}

// next implements [dvbCodes].
func (twoBitCodes) next(r *bitio.Reader) (color byte, length int, ok bool) {
	if color = byte(r.Bits(2)); color != 0 {
		return color, 1, true
	}
	if r.Flag() {
		length = int(r.Bits(3)) + 3
		return byte(r.Bits(2)), length, true
	}
	if r.Flag() {
		return 0, 1, true
	}
	switch r.Bits(2) {
	case 1:
		return 0, 2, true
	case 2:
		length = int(r.Bits(4)) + 12
	case 3:
		length = int(r.Bits(8)) + 29
	default:
		return 0, 0, false
	}
	return byte(r.Bits(2)), length, true
}

// skipEnd implements [dvbCodes].
func (twoBitCodes) skipEnd(r *bitio.Reader) { r.Skip(6) }

// fourBitCodes are runs for pixels with 4 bits.
type fourBitCodes struct{}

// next implements [dvbCodes].
func (fourBitCodes) next(r *bitio.Reader) (color byte, length int, ok bool) {
	if color = byte(r.Bits(4)); color != 0 {
		return color, 1, true
	}
	if !r.Flag() {
		if length = int(r.Bits(3)); length != 0 {
			length += 2
		}
		return 0, length, length != 0
	}
	if !r.Flag() {
		length = int(r.Bits(2)) + 4
		return byte(r.Bits(4)), length, true
	}
	switch code := int(r.Bits(2)); code {
	case 2:
		length = int(r.Bits(4)) + 9
	case 3:
		length = int(r.Bits(8)) + 25
	default:
		return 0, code + 1, true
	}
	return byte(r.Bits(4)), length, true
}

// skipEnd implements [dvbCodes].
func (fourBitCodes) skipEnd(r *bitio.Reader) { r.Skip(8) }

// eightBitCodes are runs for pixels with 8 bits.
type eightBitCodes struct{}

// next implements [dvbCodes].
func (eightBitCodes) next(r *bitio.Reader) (color byte, length int, ok bool) {
	if color = byte(r.Bits(8)); color != 0 {
		return color, 1, true
	}
	hasColor := r.Flag()
	if length = int(r.Bits(7)); hasColor {
		color = byte(r.Bits(8))
	}
	return color, length, hasColor || length != 0
}

// skipEnd implements [dvbCodes]. The old encoder of FFmpeg wrote only one zero byte.
func (eightBitCodes) skipEnd(r *bitio.Reader) {
	r.Skip(8)
	if r.Peek(8) == 0 {
		r.Skip(8)
	}
}
