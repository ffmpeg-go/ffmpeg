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

package tiff

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/jpeg"
	"maps"
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// byteOrder is the sequence of the bytes in the numbers of a file.
type byteOrder interface {
	binary.ByteOrder
	binary.AppendByteOrder
}

// file writes a TIFF file.
type file struct {
	order byteOrder
	data  []byte
	tags  []fileTag
}

// fileTag is a tag with its values.
type fileTag struct {
	tag    uint16
	kind   exif.Type
	count  int
	values []byte
}

// newFile starts a file.
//
// Parameters:
//   - order: the sequence of the bytes.
func newFile(order byteOrder) *file {
	f := &file{order: order, data: []byte("MM")}
	if order == byteOrder(binary.LittleEndian) {
		f.data = []byte("II")
	}
	f.data = order.AppendUint16(f.data, 42)
	f.data = append(f.data, 0, 0, 0, 0)
	return f
}

// add adds a tag with integers. For a fraction, each value has two integers.
//
// Parameters:
//   - tag, kind: the tag and the type of the values.
//   - values: the values.
func (f *file) add(tag uint16, kind exif.Type, values ...int) {
	t := fileTag{tag: tag, kind: kind, count: len(values)}
	for _, v := range values {
		switch kind {
		case exif.Byte:
			t.values = append(t.values, byte(v))
		case exif.Short:
			t.values = f.order.AppendUint16(t.values, uint16(v))
		default:
			t.values = f.order.AppendUint32(t.values, uint32(v))
		}
	}
	if kind == exif.Rational || kind == exif.SignedRational {
		t.count /= 2
	}
	f.tags = append(f.tags, t)
}

// addBytes adds a tag with values that are bytes already.
//
// Parameters:
//   - tag, kind: the tag and the type of the values.
//   - values: the values.
func (f *file) addBytes(tag uint16, kind exif.Type, values []byte) {
	f.tags = append(f.tags, fileTag{tag, kind, len(values) / valueSizes[kind], values})
}

// block adds data to the file and returns its position.
//
// Parameters:
//   - data: the data.
func (f *file) block(data []byte) int {
	at := len(f.data)
	f.data = append(f.data, data...)
	return at
}

// directory writes the tags and returns the position of the directory. The next directory starts with no tags. There is no next directory before a call of [file.link].
func (f *file) directory() int {
	slices.SortStableFunc(f.tags, func(a, b fileTag) int { return cmp.Compare(a.tag, b.tag) })
	list := f.order.AppendUint16(nil, uint16(len(f.tags)))
	for _, t := range f.tags {
		list = f.order.AppendUint16(list, t.tag)
		list = f.order.AppendUint16(list, uint16(t.kind))
		list = f.order.AppendUint32(list, uint32(t.count))
		if len(t.values) > 4 {
			list = f.order.AppendUint32(list, uint32(f.block(t.values)))
		} else {
			list = append(list, t.values...)
			list = append(list, make([]byte, 4-len(t.values))...)
		}
	}
	f.tags = nil
	return f.block(append(list, 0, 0, 0, 0))
}

// link connects a directory with the next one.
//
// Parameters:
//   - end: the position after the first directory.
//   - next: the position of the next directory.
func (f *file) link(end, next int) { f.order.PutUint32(f.data[end-4:], uint32(next)) }

// finish writes the last directory, and returns the file.
func (f *file) finish() []byte { return f.start(f.directory()) }

// start sets the position of the first directory, and returns the file.
//
// Parameters:
//   - first: the position.
func (f *file) start(first int) []byte {
	f.order.PutUint32(f.data[4:], uint32(first))
	return f.data
}

// noise returns random bytes. Some of them occur more than one time.
//
// Parameters:
//   - random: gives the random numbers.
//   - size: the number of bytes.
func noise(random *rand.Rand, size int) []byte {
	data := make([]byte, size)
	for i := 0; i < size; {
		v := byte(random.Uint32())
		for end := i + 1 + max(random.IntN(12)-6, 0); i < min(end, size); i++ {
			data[i] = v
		}
	}
	return data
}

// compress compresses the rows of a strip.
//
// Parameters:
//   - method: the method.
//   - rows: the rows.
//   - size: the number of bytes in a row.
func compress(method compression, rows []byte, size int) []byte {
	switch method {
	case compressionDeflate, compressionAdobeDeflate:
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		w.Write(rows)
		w.Close()
		return b.Bytes()
	case compressionLZW: // The table never has more than the codes with 9 bits.
		w := bitio.NewWriter(nil)
		for i, v := range rows {
			if i%100 == 0 {
				w.Bits(9, 256)
			}
			w.Bits(9, uint32(v))
		}
		w.Bits(9, 257)
		return w.Bytes()
	case compressionPackBits:
		var out []byte
		for row := range slices.Chunk(rows, size) {
			for len(row) > 0 {
				run := 1
				for run < min(len(row), 128) && row[run] == row[0] {
					run++
				}
				if run > 1 {
					out = append(out, byte(1-run), row[0])
				} else {
					run = min(len(row), 5)
					out = append(append(out, byte(run-1)), row[:run]...)
				}
				row = row[run:]
			}
		}
		return append(out, 0x80) // The last byte has no meaning.
	}
	return rows
}

// strips adds the pixels to the file and the tags with their position.
//
// Parameters:
//   - random: gives the pixels.
//   - method: the compression.
//   - planes: the number of planes.
//   - size: the number of bytes in a row of the data.
//   - height: the height of the picture.
//   - group: the number of rows of the picture that are in one row of the data.
func (f *file) strips(random *rand.Rand, method compression, planes, size, height, group int) {
	perStrip := (1 + random.IntN(height)) * group
	if random.IntN(3) == 0 {
		perStrip = (height + group - 1) / group * group
	}
	isReversed := random.IntN(5) == 0
	var offsets, sizes []int
	for range planes {
		for y := 0; y < height; y += perStrip {
			rows := (min(perStrip, height-y) + group - 1) / group
			data := noise(random, rows*size)
			data = compress(method, data, size)
			if isReversed {
				data = slices.Clone(data)
				for i, v := range data {
					data[i] = bits.Reverse8(v)
				}
			}
			offsets = append(offsets, f.block(data))
			sizes = append(sizes, len(data))
		}
	}
	if isReversed {
		f.add(tagFillOrder, exif.Short, 2)
	}
	f.add(tagRowsPerStrip, exif.Long, min(perStrip, height))
	f.add(tagStripOffsets, exif.Long, offsets...)
	f.add(tagStripSizes, exif.Long, sizes...)
}

// usualMethods are the methods that are possible for all types of pixels.
var usualMethods = []compression{
	compressionNone, compressionLZW, compressionDeflate, compressionAdobeDeflate, compressionPackBits, compressionJPEG,
}

// newUsual returns a file with gray pixels, with colors or with a palette.
//
// Parameters:
//   - format: selects the type of the pixels.
//   - random: gives the random numbers.
func newUsual(format, random *rand.Rand) []byte {
	keys := make([]layoutKey, 0, len(pixelFormats))
	for key := range pixelFormats {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b layoutKey) int {
		return cmp.Or(cmp.Compare(a.bits, b.bits), cmp.Compare(a.count, b.count), cmp.Compare(btoi(a.isPlanar), btoi(b.isPlanar)))
	})
	key := keys[format.IntN(len(keys))]
	var order byteOrder = binary.LittleEndian
	if format.IntN(2) == 0 {
		order = binary.BigEndian
	}
	color := photometric(format.IntN(2))
	hasPalette := false
	switch {
	case key.count == 5 || key.count == 4 && format.IntN(2) == 0:
		color = photometricInk
	case key.count >= 3:
		color = photometricRGB
	case key.bits <= 8 && format.IntN(2) == 0:
		color, hasPalette = photometricPalette, true
	}
	method := usualMethods[format.IntN(len(usualMethods))]
	if key.bits == 12 && (method == compressionDeflate || method == compressionAdobeDeflate) {
		method = compressionLZW // FFmpeg does not decode this.
	}
	predictor := 1 + format.IntN(3)

	f := newFile(order)
	width, height := 1+random.IntN(40), 1+random.IntN(30)
	planes, size := 1, (width*int(key.bits)+7)/8
	if key.isPlanar {
		planes = int(key.count)
		size /= planes
		f.add(tagPlanar, exif.Short, 2)
	}
	f.add(tagWidth, exif.Short, width)
	f.add(tagHeight, exif.Long, height)
	if key.count == 1 || random.IntN(2) == 0 {
		f.add(tagDepth, exif.Short, int(key.bits/key.count))
		f.add(tagSamples, exif.Short, int(key.count))
	} else {
		f.add(tagDepth, exif.Short, slices.Repeat([]int{int(key.bits / key.count)}, int(key.count))...)
	}
	f.add(tagCompression, exif.Short, int(method))
	f.add(tagPhotometric, exif.Short, int(color))
	f.add(tagPredictor, exif.Short, predictor)
	f.add(tagResolutionX, exif.Rational, 1+random.IntN(9), 2)
	f.add(tagResolutionY, exif.Rational, 1+random.IntN(9), 3)
	if hasPalette {
		colors := make([]int, 3<<key.bits)
		for i := range colors {
			colors[i] = random.IntN(1 << 16)
		}
		f.add(tagPalette, exif.Short, colors...)
	}
	f.addTexts(random)
	f.strips(random, method, planes, size, height, 1)
	return f.finish()
}

// addTexts adds tags that become metadata.
//
// Parameters:
//   - random: gives the values.
func (f *file) addTexts(random *rand.Rand) {
	f.addBytes(0x10E, exif.Text, []byte("a description")[:1+random.IntN(13)])
	f.add(tagPageNumber, exif.Short, random.IntN(9), 9)
	doubles := func(count int) (values []byte) {
		for range count {
			value := []float64{random.NormFloat64(), float64(random.IntN(1000)), math.Inf(1), random.ExpFloat64() * 1e-9}[random.IntN(4)]
			values = f.order.AppendUint64(values, math.Float64bits(value))
		}
		return values
	}
	f.addBytes(0x8482, exif.Double, doubles(6))
	const texts = "first|second|third|"
	const keys, numbers = 12, 9
	directory := []int{1, 1, random.IntN(3), keys}
	names := geoNames()
	for i := range keys {
		location := []int{0, 0, tagDoubleValues, tagTextValues}[random.IntN(4)]
		known := slices.Sorted(maps.Keys(names[-location]))
		key, count, offset := known[random.IntN(len(known))]+i/11, 1, random.IntN(1<<15)
		switch location {
		case 0:
			if values := slices.Sorted(maps.Keys(names[key])); len(values) > 0 && random.IntN(4) != 0 {
				offset = values[random.IntN(len(values))]
			}
		case tagDoubleValues:
			count, offset = random.IntN(4), random.IntN(numbers)
		case tagTextValues:
			count, offset = random.IntN(7), random.IntN(len(texts)-3)
		}
		directory = append(directory, key, location, count, offset)
	}
	f.add(tagKeyDirectory, exif.Short, directory...)
	f.addBytes(tagDoubleValues, exif.Double, doubles(numbers))
	f.addBytes(tagTextValues, exif.Text, []byte(texts))
}

// btoi returns 1 for true and 0 for false.
//
// Parameters:
//   - v: the value.
func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

// newYUV returns a file with luma and chroma. The parameters are the same as for [newUsual].
func newYUV(format, random *rand.Rand) []byte {
	sizes := [][2]int{{1, 1}, {2, 1}, {4, 1}, {1, 2}, {2, 2}, {4, 4}}[format.IntN(6)]
	method := []compression{compressionNone, compressionLZW, compressionPackBits, compressionJPEG}[format.IntN(4)]
	f := newFile(binary.LittleEndian)
	width, height := 1+random.IntN(40), 1+random.IntN(30)
	if random.IntN(2) == 0 {
		width, height = width*4, height*4
	}
	f.add(tagWidth, exif.Short, width)
	f.add(tagHeight, exif.Short, height)
	f.add(tagDepth, exif.Short, 8, 8, 8)
	f.add(tagCompression, exif.Short, int(method))
	f.add(tagPhotometric, exif.Short, int(photometricYUV))
	f.add(tagSubsampling, exif.Short, sizes[0], sizes[1])
	size := ((width-1)/sizes[0] + 1) * (sizes[0]*sizes[1] + 2)
	perStrip := (1 + random.IntN(height)) * sizes[1]
	var offsets, counts []int
	for y := 0; y < height; y += perStrip {
		rows := (min(perStrip, height-y) + sizes[1] - 1) / sizes[1]
		data := compress(method, noise(random, rows*size), size)
		offsets = append(offsets, f.block(data))
		counts = append(counts, len(data))
	}
	if perStrip >= height { // The decoder needs a multiple of the subsampling.
		perStrip = height
		if height%sizes[1] != 0 {
			return newYUV(format, random)
		}
	}
	f.add(tagRowsPerStrip, exif.Short, perStrip)
	f.add(tagStripOffsets, exif.Long, offsets...)
	f.add(tagStripSizes, exif.Long, counts...)
	return f.finish()
}

// newSensor returns a file from a camera sensor. The parameters are the same as for [newUsual].
func newSensor(format, random *rand.Rand) []byte {
	isDNG, hasJPEG := format.IntN(4) != 0, format.IntN(2) == 0
	depth := []int{8, 10, 12, 14, 16}[format.IntN(5)]
	pattern := [][]int{{0, 1, 1, 2}, {2, 1, 1, 0}, {1, 2, 0, 1}, {1, 0, 2, 1}}[format.IntN(4)]
	var order byteOrder = binary.LittleEndian
	if format.IntN(4) == 0 {
		order = binary.BigEndian
	}
	f := newFile(order)
	width, height := 2+2*random.IntN(20), 2+2*random.IntN(15)
	f.add(tagSubfile, exif.Long, 0)
	f.add(tagWidth, exif.Short, width)
	f.add(tagHeight, exif.Short, height)
	f.add(tagDepth, exif.Short, depth)
	f.add(tagPhotometric, exif.Short, int(photometricSensor))
	f.add(tagSensorSize, exif.Short, 2, 2)
	f.add(tagSensorPattern, exif.Byte, pattern...)
	fractions := func(count, least, most int) (values []int) {
		for range count {
			divisor := 1 + random.IntN(100)
			values = append(values, divisor*least+random.IntN(divisor*(most-least)), divisor)
		}
		return values
	}
	if isDNG {
		f.add(tagVersion, exif.Byte, 1, 4, 0, 0)
		if random.IntN(2) == 0 {
			f.add(tagColorMatrix1, exif.SignedRational, fractions(9, -1, 2)...)
			f.add(tagWhitePoint, exif.Rational, fractions(2, 0, 1)...)
		}
		if random.IntN(2) == 0 {
			f.add(tagCalibration1, exif.SignedRational, fractions(9, -1, 2)...)
			f.add(tagAnalogBalance, exif.Rational, fractions(3, 1, 3)...)
		}
		switch random.IntN(4) {
		case 0:
			f.add(tagBlackLevel, exif.Rational, fractions(4, 1, 20)...)
		case 1:
			f.add(tagBlackLevel, exif.Short, random.IntN(40), random.IntN(40))
		case 2:
			f.add(tagBlackLevel, exif.Long, random.IntN(40))
		}
	}
	if random.IntN(2) == 0 {
		f.add(tagWhiteLevel, exif.Short, 200+random.IntN(1<<depth-200))
	}
	if random.IntN(3) == 0 {
		table := make([]int, 100+random.IntN(1000))
		for i := range table {
			table[i] = min(i*(2+random.IntN(8)), 65535)
		}
		f.add(tagLinearization, exif.Short, table...)
	}
	if !isDNG || !hasJPEG {
		f.add(tagCompression, exif.Short, int(compressionNone))
		f.strips(random, compressionNone, 1, (width*depth+7)/8, height, 1)
		return f.finish()
	}
	f.add(tagCompression, exif.Short, int(compressionJPEG))
	tileWidth, tileHeight := width, height
	isTiled := random.IntN(4) != 0
	if isTiled {
		tileWidth, tileHeight = 2+2*random.IntN(width), 2+2*random.IntN(height)
	}
	var offsets, sizes []int
	for y := 0; y < height; y += tileHeight {
		for x := 0; x < width; x += tileWidth {
			var data []byte
			switch {
			case depth == 8:
				data = newGray(random, tileWidth, tileHeight)
			case random.IntN(3) == 0: // Each row of the JPEG picture has two rows. The part must have the correct size.
				data = newLossless(random, 1, 2*min(tileWidth, width-x), min(tileHeight, height-y)/2, depth)
			default:
				data = newLossless(random, 2, tileWidth/2, tileHeight, depth)
			}
			offsets = append(offsets, f.block(data))
			sizes = append(sizes, len(data))
		}
	}
	if isTiled {
		f.add(tagTileWidth, exif.Short, tileWidth)
		f.add(tagTileHeight, exif.Short, tileHeight)
		f.add(tagTileOffsets, exif.Long, append(offsets, 0)...) // With only one tile, the decoder needs a list too.
		f.add(tagTileSizes, exif.Long, append(sizes, 0)...)
	} else {
		f.add(tagRowsPerStrip, exif.Short, height)
		f.add(tagStripOffsets, exif.Long, offsets...)
		f.add(tagStripSizes, exif.Long, sizes...)
	}
	return f.finish()
}

// newGray returns a usual JPEG picture with random gray pixels.
//
// Parameters:
//   - random: gives the pixels.
//   - width, height: the size.
func newGray(random *rand.Rand, width, height int) []byte {
	picture := image.NewGray(image.Rect(0, 0, width, height))
	copy(picture.Pix, noise(random, len(picture.Pix)))
	var b bytes.Buffer
	if err := jpeg.Encode(&b, picture, nil); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// newLossless returns a lossless JPEG picture with random samples.
//
// Parameters:
//   - random: gives the samples.
//   - count: the number of components.
//   - width, height: the size of a component.
//   - depth: the number of bits in a sample.
func newLossless(random *rand.Rand, count, width, height, depth int) []byte {
	big := binary.BigEndian
	segment := func(marker byte, data []byte) []byte {
		return append(big.AppendUint16([]byte{0xFF, marker}, uint16(len(data)+2)), data...)
	}
	out := []byte{0xFF, 0xD8}
	const categories = 16 // Each category of differences has a code with 5 bits.
	table := make([]byte, 17+categories)
	table[5] = categories
	for i := range categories {
		table[17+i] = byte(i)
	}
	out = append(out, segment(0xC4, table)...)
	header := big.AppendUint16([]byte{byte(depth)}, uint16(height))
	header = append(big.AppendUint16(header, uint16(width)), byte(count))
	scan := []byte{byte(count)}
	for i := range count {
		header = append(header, byte(i), 0x11, 0)
		scan = append(scan, byte(i), 0)
	}
	out = append(out, segment(0xC3, header)...)
	out = append(out, segment(0xDA, append(scan, 1, 0, 0))...) // The predictor is the sample on the left.
	w := bitio.NewWriter(nil)
	above := slices.Repeat([]int{1 << (depth - 1)}, count) // The first samples of the previous row.
	for range height {
		left := slices.Clone(above)
		for x := range width {
			for i := range left {
				v := random.IntN(1 << depth)
				if random.IntN(3) != 0 {
					v = min(max(left[i]+random.IntN(9)-4, 0), 1<<depth-1)
				}
				difference := int(int16(v - left[i]))
				if difference == math.MinInt16 { // FFmpeg reads a different number of bits for this value.
					v ^= 1
					difference = int(int16(v - left[i]))
				}
				size := bits.Len(uint(max(difference, -difference)))
				w.Bits(5, uint32(size))
				if difference < 0 {
					difference--
				}
				w.Bits(size, uint32(difference)&(1<<size-1))
				if left[i] = v; x == 0 {
					above[i] = v
				}
			}
		}
	}
	out = append(out, bytes.ReplaceAll(w.Bytes(), []byte{0xFF}, []byte{0xFF, 0})...)
	return append(out, 0xFF, 0xD9)
}
