// The marker segments of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the markers.
const (
	markerCodestream   = 0xFF4F
	markerCapabilities = 0xFF50
	markerSize         = 0xFF51
	markerCoding       = 0xFF52
	markerCodingOne    = 0xFF53 // The coding parameters of one component.
	markerPartSizes    = 0xFF55
	markerPacketSizes  = 0xFF58
	markerQuantizer    = 0xFF5C
	markerQuantizerOne = 0xFF5D // The quantizer of one component.
	markerRegion       = 0xFF5E
	markerOrder        = 0xFF5F
	markerHeaders      = 0xFF60 // The packet headers of all tiles.
	markerTileHeaders  = 0xFF61 // The packet headers of one tile.
	markerRegistration = 0xFF63
	markerTile         = 0xFF90
	markerData         = 0xFF93
	markerEnd          = 0xFFD9
)

const mostComponents = 4

// The parameters are for the picture or for a tile. A tile starts with a copy of those of the picture.
type parameters struct {
	codings       [mostComponents]coding
	quantizers    [mostComponents]quantizer
	hasCoding     [mostComponents]bool // The component has its own coding parameters.
	hasQuantizer  [mostComponents]bool
	order         []progression
	isOrderCopied bool // The first progression of the tile replaces order.
}

// A scale is the subsampling of a component.
type scale struct{ x, y int }

// capabilities has the properties of a codestream for part 15 of the standard.
type capabilities struct {
	isFast     bool  // The codestream has blocks for part 15.
	blocks     uint8 // Refer to blocksFast.
	hasRegions bool
	isMixed    bool // The tiles can have different parameters.
	isLossy    bool
}

// blocksFast is the value of [capabilities] for a codestream that has only blocks for part 15.
const blocksFast = 0

// A codestream has the contents of one picture.
type codestream struct {
	parameters
	capabilities
	size           int // The number of bytes in the packet.
	data           bitio.Bytes
	image          area // The size of the picture is that of this area.
	tileX, tileY   int  // The position of the first tile.
	tileWidth      int
	tileHeight     int
	columns, rows  int // The number of tiles.
	scales         [mostComponents]scale
	depths         [mostComponents]int
	depth          int // The largest number of bits.
	componentCount int
	regionShifts   [mostComponents]int
	tiles          []tile
	current        int  // The current tile, or -1.
	hasHeaders     bool // All packet headers are in the main header.
	headerData     []byte
	headers        bitio.Bytes

	// These values come from the boxes around the codestream.
	colorSpace uint32
	hasPalette bool
	channels   [mostComponents]int // The color of each component, from 1, or 0 for the opacity. It is negative if not known.
	aspect     avutil.Rational
}

// readHeaders reads all marker segments and finds the data of the tiles.
func (d *decoder) readHeaders() error {
	target, inTile := &d.parameters, false
	for d.data.Left() >= 2 {
		marker := d.data.Big16()
		start := d.data.Position()
		switch {
		case marker >= 0xFF30 && marker <= 0xFF3F:
			continue
		case marker == markerData:
			if err := d.addPart(); err != nil {
				return err
			}
			continue
		case marker == markerEnd:
			return nil
		}
		size := int(d.data.Big16())
		if size < 2 || d.data.Left() < size-2 {
			return nil // The end marker is missing.
		}
		if marker != markerSize && d.componentCount == 0 && marker == markerCapabilities {
			return picture.Invalid("sequence of the markers")
		}
		if inTile && d.isFast && !d.isMixed && slices.Contains([]uint16{
			markerCoding, markerCodingOne, markerQuantizer, markerQuantizerOne, markerRegion, markerOrder,
		}, marker) {
			return picture.Invalid("marker in a tile")
		}
		var err error
		switch marker {
		case markerSize:
			err = d.readSize()
		case markerCapabilities:
			err = d.readCapabilities()
		case markerCoding:
			err = d.readCoding(target)
		case markerCodingOne:
			err = d.readCodingOne(target)
		case markerQuantizer:
			err = d.readQuantizer(target, size)
		case markerQuantizerOne:
			err = d.readQuantizerOne(target, size)
		case markerRegion:
			err = d.readRegion()
		case markerOrder:
			err = d.readOrder(target, size)
		case markerTile:
			if !inTile {
				inTile = true
				d.headers = bitio.NewBytes(d.headerData)
			}
			if err = d.readTile(size); err == nil {
				target = &d.tiles[d.current].parameters
			}
		case markerHeaders:
			if inTile {
				return picture.Invalid("marker in a tile")
			}
			if err = d.readHeaderData(&d.headerData, size); err == nil {
				d.hasHeaders = true
			}
		case markerTileHeaders:
			if d.hasHeaders || d.isFast && !d.isMixed || d.current < 0 || d.tiles[d.current].part != 0 {
				return picture.Invalid("position of the packet headers")
			}
			t := &d.tiles[d.current]
			t.hasHeaders = true
			err = d.readHeaderData(&t.headerData, size)
		case markerPartSizes:
			err = d.skipPartSizes(size)
		case markerPacketSizes:
			if size < 4 || d.data.Next(size - 2)[size-3]&0x80 != 0 {
				err = picture.Invalid("list of packet sizes")
			}
		case markerRegistration:
			if d.componentCount*4 != size-2 {
				err = picture.Invalid("registration of the components")
			}
			d.data.Skip(size - 2)
		default:
			d.data.Skip(size - 2)
		}
		if err != nil {
			return err
		}
		if d.data.Position()-start != size {
			return picture.Invalid("size of a marker segment")
		}
	}
	return nil
}

// readSize reads the size of the picture and of the tiles, and the properties of the components.
func (d *decoder) readSize() error {
	const leastSize = 36
	if d.componentCount != 0 || d.data.Left() < leastSize {
		return picture.Invalid("marker segment for the size")
	}
	next := func() int { return int(int32(d.data.Big32())) }
	profile := d.data.Big16()
	d.image.right, d.image.bottom, d.image.left, d.image.top = next(), next(), next(), next()
	d.tileWidth, d.tileHeight, d.tileX, d.tileY = next(), next(), next(), next()
	count := int(d.data.Big16())
	if avutil.CheckImageSize(d.image.right, d.image.bottom) != nil {
		return picture.Unsupported("size")
	}
	if count == 0 || count > mostComponents {
		return picture.Unsupported("number of components")
	}
	if d.tileX < 0 || d.tileY < 0 || d.image.left < d.tileX || d.image.top < d.tileY ||
		d.tileWidth+d.tileX <= d.image.left || d.tileHeight+d.tileY <= d.image.top || d.tileWidth <= 0 || d.tileHeight <= 0 {
		return picture.Invalid("position of the tiles")
	}
	if d.image.width() <= 0 || d.image.height() <= 0 {
		return picture.Invalid("position of the picture")
	}
	if d.reduction != 0 && (d.image.left != 0 || d.image.top != 0) {
		return picture.Unsupported("option lowres with this position of the picture")
	}
	if d.data.Left() < 3*count {
		return picture.Invalid("number of components")
	}
	d.componentCount = count
	if err := d.completeChannels(); err != nil {
		return err
	}
	var scales uint32 // The base-2 logarithms of the subsampling, with four bits for each color.
	for i := range count {
		v, x, y := d.data.Byte(), int(d.data.Byte()), int(d.data.Byte())
		d.depths[i] = int(v&0x7F) + 1 // Bit 7 is for samples with a sign. FFmpeg ignores it.
		d.depth = max(d.depth, d.depths[i])
		if x == 0 || x == 3 || x > 4 || y == 0 || y == 3 || y > 4 {
			return picture.Invalid("subsampling")
		}
		d.scales[i] = scale{x, y}
		scales |= uint32(y>>1|x>>1<<2) << (4 * d.plane(i))
	}
	d.columns, d.rows = divideUp(d.image.right-d.tileX, d.tileWidth), divideUp(d.image.bottom-d.tileY, d.tileHeight)
	const leastTile = 14 // The size of the two markers.
	if d.columns*d.rows*leastTile > d.size {
		return picture.Invalid("number of tiles")
	}
	d.tiles = make([]tile, d.columns*d.rows)

	width, height := shiftUp(d.image.width(), d.reduction), shiftUp(d.image.height(), d.reduction)
	shown := scale{4, 4}
	for _, s := range d.scales[:count] {
		shown = scale{min(shown.x, s.x), min(shown.y, s.y)}
	}
	if err := d.SetSize(divideUp(width, shown.x), divideUp(height, shown.y)); err != nil {
		return err
	}
	if !d.selectFormat(profile, scales) {
		return picture.Unsupported("pixel format")
	}
	d.Stream.BitsPerRawSample, d.Stream.Profile = d.depth, avcodec.KnownGrade(int(profile))
	return nil
}

// completeChannels examines the colors of the components. If the file does not have them, the components have the usual sequence.
func (d *decoder) completeChannels() error {
	channels := d.channels[:d.componentCount]
	if slices.Min(channels) < 0 {
		for i := range channels {
			channels[i] = i + 1
		}
		if len(channels)%2 == 0 {
			channels[len(channels)-1] = 0
		}
	}
	used := 0
	for _, c := range channels {
		used |= 1 << c
	}
	if used != [...]int{2, 3, 14, 15}[len(channels)-1] {
		return picture.Invalid("colors of the components")
	}
	return nil
}

// plane returns the number of the plane for a component.
//
// Parameters:
//   - i: the component.
func (d *decoder) plane(i int) int {
	if d.channels[i] == 0 {
		return d.componentCount - 1
	}
	return d.channels[i] - 1
}

// readCapabilities reads the properties of a codestream with other parts of the standard.
func (d *decoder) readCapabilities() error {
	const fast = 14 // The index of the value for part 15.
	if d.data.Left() < 6 {
		return picture.Invalid("capabilities")
	}
	parts, value := d.data.Big32(), uint16(0)
	for i := range 32 {
		if parts>>(31-i)&1 != 0 {
			if v := d.data.Big16(); i == fast {
				value = v
			}
		}
	}
	d.isFast = parts>>(31-fast)&1 != 0
	if !d.isFast {
		return nil
	}
	const mostPlanes = 20 // The code for 31 bit planes.
	if d.blocks = uint8(value >> 14); d.blocks == 2 || value>>13&1 != 0 || value&31 > mostPlanes {
		return picture.Unsupported("capabilities")
	}
	d.hasRegions, d.isMixed, d.isLossy = value>>12&1 != 0, value>>11&1 != 0, value>>5&1 != 0
	return nil
}

// readCodingValues reads the coding parameters that are the same for a picture and for a component.
//
// Parameters:
//   - c: the parameters to change.
func (d *decoder) readCodingValues(c *coding) error {
	if d.data.Left() < 5 {
		return picture.Invalid("coding parameters")
	}
	if c.levels = int(d.data.Byte()) + 1; c.levels > mostLevels {
		return picture.Invalid("number of resolution levels")
	}
	if c.levels <= d.reduction {
		d.reduction = c.levels - 1 // The next picture can use this value.
		return picture.Unsupported("value of the option lowres")
	}
	c.shown = c.levels - d.reduction
	c.blockWidth, c.blockHeight = d.data.Byte()&15+2, d.data.Byte()&15+2
	if c.blockWidth > 10 || c.blockHeight > 10 || c.blockWidth+c.blockHeight > 12 {
		return picture.Invalid("size of the code blocks")
	}
	c.style, c.wavelet = d.data.Byte(), d.data.Byte()
	if c.wavelet == waveletFloat && d.isExact {
		c.wavelet = waveletFixed
	}
	for i := range c.levels {
		c.precinctWidths[i], c.precinctHeights[i] = 15, 15
		if c.flags&hasPrecincts != 0 {
			v := d.data.Byte()
			c.precinctWidths[i], c.precinctHeights[i] = v&15, v>>4
			if i > 0 && (v&15 == 0 || v>>4 == 0) {
				return picture.Invalid("size of the precincts")
			}
		}
	}
	c.isSet = true
	return nil
}

// readCoding reads the coding parameters of all components that do not have their own ones.
//
// Parameters:
//   - target: the parameters of the picture or of the tile.
func (d *decoder) readCoding(target *parameters) error {
	if d.data.Left() < 5 {
		return picture.Invalid("coding parameters")
	}
	c := coding{flags: d.data.Byte(), order: d.data.Byte(), layers: uint8(d.data.Big16()), mixesColors: d.data.Byte() != 0}
	if c.mixesColors && d.componentCount < 3 {
		return picture.Invalid("color transform")
	}
	if err := d.readCodingValues(&c); err != nil {
		return err
	}
	for i, hasOwn := range target.hasCoding[:d.componentCount] {
		if !hasOwn {
			target.codings[i] = c
		}
	}
	return nil
}

// readComponent reads the number of a component.
func (d *decoder) readComponent() (int, error) {
	if d.data.Left() < 1 || int(d.data.PeekByte()) >= d.componentCount {
		return 0, picture.Invalid("number of a component")
	}
	return int(d.data.Byte()), nil
}

// readCodingOne reads the coding parameters of one component.
//
// Parameters:
//   - target: the parameters of the picture or of the tile.
func (d *decoder) readCodingOne(target *parameters) error {
	i, err := d.readComponent()
	if err != nil {
		return err
	}
	c := &target.codings[i]
	c.flags = c.flags&(hasPacketStarts|hasHeaderEnds) | d.data.Byte()
	target.hasCoding[i] = true
	return d.readCodingValues(c)
}

// readRegion reads the number of bits that the values in a region of interest have in addition to the other values.
func (d *decoder) readRegion() error {
	const mostShift = 30
	i, style, shift := int(d.data.Byte()), d.data.Byte(), int(d.data.Byte())
	if style != 0 || i >= d.componentCount || shift > mostShift || d.isFast && !d.hasRegions {
		return picture.Invalid("region of interest")
	}
	if d.current < 0 {
		d.regionShifts[i] = shift
		return nil
	}
	t := &d.tiles[d.current]
	if t.part != 0 {
		return picture.Invalid("region of interest")
	}
	t.components[i].shift = shift
	return nil
}

// readSteps reads the values of a quantizer.
//
// Parameters:
//   - q: the quantizer.
//   - size: the size of the marker segment, without the number of the component.
func (d *decoder) readSteps(q *quantizer, size int) error {
	const least = 3 // The size of a segment without values.
	if d.data.Left() < 1 {
		return picture.Invalid("quantizer")
	}
	v := d.data.Byte()
	q.guardBits, q.style = int(v>>5), v&31
	count, width := size-least, 1
	if q.style != stepsNone {
		width = 2
		count >>= 1
	}
	if q.style == stepsDerived {
		count = 1
	}
	if count > mostBands || d.data.Left() < count*width {
		return picture.Invalid("quantizer")
	}
	for i := range count {
		if q.style == stepsNone {
			q.exponents[i] = d.data.Byte() >> 3
		} else {
			v := d.data.Big16()
			q.exponents[i], q.mantissas[i] = uint8(v>>11), v&0x7FF
		}
	}
	if q.style == stepsDerived {
		for i := 1; i < mostBands; i++ {
			q.exponents[i], q.mantissas[i] = uint8(max(0, int(q.exponents[0])-(i-1)/3)), q.mantissas[0]
		}
	}
	return nil
}

// readQuantizer reads the quantizer of all components that do not have their own one.
//
// Parameters:
//   - target: the parameters of the picture or of the tile.
//   - size: the size of the marker segment.
func (d *decoder) readQuantizer(target *parameters, size int) error {
	var q quantizer
	if err := d.readSteps(&q, size); err != nil {
		return err
	}
	for i, hasOwn := range target.hasQuantizer[:d.componentCount] {
		if !hasOwn {
			target.quantizers[i] = q
		}
	}
	return nil
}

// readQuantizerOne reads the quantizer of one component. The parameters are the same as for readQuantizer.
func (d *decoder) readQuantizerOne(target *parameters, size int) error {
	i, err := d.readComponent()
	if err != nil {
		return err
	}
	target.hasQuantizer[i] = true
	return d.readSteps(&target.quantizers[i], size-1)
}

// readOrder reads the sequences of the packets. The parameters are the same as for readQuantizer.
func (d *decoder) readOrder(target *parameters, size int) error {
	const entrySize, most = 7, 32
	if d.data.Left() < 5 || size < 2+entrySize || (size-2)/entrySize > most {
		return picture.Invalid("sequence of the packets")
	}
	var order []progression
	for range (size - 2) / entrySize {
		p := progression{firstLevel: int(d.data.Byte()), firstComponent: int(d.data.Byte()), lastLayer: int(d.data.Big16())}
		p.lastLevel, p.lastComponent, p.order = int(d.data.Byte()), int(d.data.Byte()), d.data.Byte()
		if p.lastComponent == 0 || p.lastComponent > d.componentCount {
			p.lastComponent = d.componentCount
		}
		if p.firstLevel >= p.lastLevel || p.lastLevel > allLevels || p.firstComponent >= p.lastComponent || p.lastLayer == 0 {
			return picture.Invalid("sequence of the packets")
		}
		order = append(order, p)
	}
	if target.isOrderCopied {
		target.order, target.isOrderCopied = nil, false
	}
	if len(target.order)+len(order) > most {
		return picture.Invalid("sequence of the packets")
	}
	target.order = append(target.order, order...)
	return nil
}

// readTile reads the header of a part of a tile.
//
// Parameters:
//   - size: the size of the marker segment.
func (d *decoder) readTile(size int) error {
	if d.data.Left() < 8 {
		return picture.Invalid("tile header")
	}
	index, length, part := int(d.data.Big16()), int(d.data.Big32()), int(d.data.Byte())
	d.data.Skip(1) // The number of parts.
	if length == 0 {
		length = d.data.Left() + size
	}
	if index >= len(d.tiles) || length > d.data.Left()+size || part >= mostParts {
		return picture.Invalid("tile header")
	}
	d.current = index
	t := &d.tiles[index]
	if t.components == nil {
		t.components = make([]component, d.componentCount)
	}
	t.part = part
	t.parts[part].end = d.data.Position() + length - size - 2
	if part == 0 {
		t.codings, t.quantizers = d.codings, d.quantizers
		t.order, t.isOrderCopied = slices.Clip(d.order), true
	}
	return nil
}

// addPart keeps the position of the data in a part of a tile, and goes to its end.
func (d *decoder) addPart() error {
	if d.current < 0 {
		return picture.Invalid("sequence of the markers")
	}
	t := &d.tiles[d.current]
	p := &t.parts[t.part]
	size := p.end - d.data.Position()
	if size < 0 {
		return picture.Invalid("size of a tile")
	}
	if d.hasHeaders {
		headerSize := int(d.headers.Big32())
		if d.headers.Left() < headerSize {
			return picture.Invalid("size of the packet headers")
		}
		p.headers = bitio.NewBytes(d.headers.Next(headerSize))
	}
	if t.hasHeaders && t.part == 0 {
		t.headers = bitio.NewBytes(t.headerData)
	}
	p.data = bitio.NewBytes(d.data.Next(size))
	return nil
}

// skipPartSizes examines a list with the sizes of the tiles.
//
// Parameters:
//   - size: the size of the marker segment.
func (d *decoder) skipPartSizes(size int) error {
	d.data.Skip(1)
	style := int(d.data.Byte())
	indexSize, lengthSize := style>>4&3, 2+style>>6&1*2
	if indexSize == 3 {
		return picture.Invalid("list of tile sizes")
	}
	d.data.Skip(int(uint8((size-4)/(indexSize+lengthSize))) * (indexSize + lengthSize))
	return nil
}

// readHeaderData reads packet headers that are not in the packets.
//
// Parameters:
//   - headers: the function adds the bytes to this slice.
//   - size: the size of the marker segment.
func (d *decoder) readHeaderData(headers *[]byte, size int) error {
	if size < 3 {
		return picture.Invalid("packet headers")
	}
	d.data.Skip(1)
	*headers = append(*headers, d.data.Next(size-3)...)
	return nil
}
