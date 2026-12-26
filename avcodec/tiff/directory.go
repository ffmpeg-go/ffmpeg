// This file reads the directories of TIFF files. A directory is a list of tags, which describe a picture.
// Copyright (c) 2006 Konstantin Shishkov
// case TIFF_COPYRIGHT:
// ADD_METADATA(count, "copyright", NULL);
// Copyright (c) 2013 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/tiff.c and libavcodec/tiff_common.c in FFmpeg 9.1.

package tiff

import (
	"bytes"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the tags for all TIFF files.
const (
	tagSubfile        = 0xFE
	tagWidth          = 0x100
	tagHeight         = 0x101
	tagDepth          = 0x102
	tagCompression    = 0x103
	tagPhotometric    = 0x106
	tagFillOrder      = 0x10A
	tagStripOffsets   = 0x111
	tagSamples        = 0x115
	tagRowsPerStrip   = 0x116
	tagStripSizes     = 0x117
	tagResolutionX    = 0x11A
	tagResolutionY    = 0x11B
	tagPlanar         = 0x11C
	tagResponseCurve  = 0x123
	tagGroup3Options  = 0x124
	tagGroup4Options  = 0x125
	tagPageNumber     = 0x129
	tagPredictor      = 0x13D
	tagPalette        = 0x140
	tagTileWidth      = 0x142
	tagTileHeight     = 0x143
	tagTileOffsets    = 0x144
	tagTileSizes      = 0x145
	tagSubdirectories = 0x14A
	tagSubsampling    = 0x212
	tagSensorSize     = 0x828D
	tagSensorPattern  = 0x828E
	tagICCProfile     = 0x8773
	tagExif           = 0x8769
	tagGPS            = 0x8825
	tagInteroperation = 0xA005
)

// textTags gives the names in the metadata for the tags that the decoder only copies.
var textTags = map[uint16]string{
	0x10D: "document_name", 0x10E: "description", 0x10F: "make", 0x110: "model", 0x11D: "page_name", 0x131: "software",
	0x132: "date", 0x13B: "artist", 0x13C: "computer", 0x8298: "copyright",
	0x830E: "ModelPixelScaleTag", 0x8480: "ModelTransformationTag", 0x8482: "ModelTiepointTag",
}

// compression is the method that compresses the pixels.
type compression uint32

// These are the methods.
const (
	compressionNone         compression = 1
	compressionFax          compression = 2
	compressionGroup3       compression = 3
	compressionGroup4       compression = 4
	compressionLZW          compression = 5
	compressionOldJPEG      compression = 6
	compressionJPEG         compression = 7
	compressionAdobeDeflate compression = 8
	compressionPackBits     compression = 0x8005
	compressionDeflate      compression = 0x80B2
	compressionLZMA         compression = 0x886D
)

// photometric is the meaning of the pixels.
type photometric int64

// These are the meanings.
const (
	photometricNone       photometric = -1
	photometricWhiteFirst photometric = 0 // Zero is white.
	photometricBlackFirst photometric = 1 // Zero is black.
	photometricRGB        photometric = 2
	photometricPalette    photometric = 3
	photometricAlpha      photometric = 4
	photometricInk        photometric = 5 // Cyan, magenta, yellow and black.
	photometricYUV        photometric = 6
	photometricLab        photometric = 8
	photometricICCLab     photometric = 9
	photometricITULab     photometric = 10
	photometricSensor     photometric = 32803
	photometricLogL       photometric = 32844
	photometricLogLuv     photometric = 32845
	photometricLinear     photometric = 34892
)

// list is the position of numbers in the file. If there is only one number, the directory contains it.
type list struct {
	position int
	kind     exif.Type
	value    int
}

// layout has the tags with the structure of the picture. A directory keeps the values of the directory before it.
type layout struct {
	width, height          int
	palette                *[256]uint32
	isPlanar               bool
	subsampling            [2]int
	faxOptions             uint32
	predictor              uint32
	resolution             [4]uint32 // The horizontal and the vertical resolution. Each one is a fraction.
	strips, rows           int       // The number of strips, and the number of rows in a strip.
	offsets, sizes         list      // For the strips.
	tileOffsets, tileSizes int       // The positions of the lists.
	tileWidth, tileHeight  int
	subdirectory           uint32
	pattern                [4]byte // The colors of four pixels of a sensor.
	colorMatrix            [3][3]float32
}

// properties has the tags that each directory starts again.
type properties struct {
	isThumbnail bool
	bits, count uint32 // The number of bits in all samples of a pixel, and the number of samples.
	photometric photometric
	compression compression
	isReversed  bool // The first pixel is in the lowest bits of a byte.
	isBayer     bool // A pixel of a sensor has only one color.
	isTiled     bool
	page        int
	last        uint16 // The last tag. The tags must be in ascending order.
	keys        []geoKey
	sensorValues
}

// directory reads the tags of a file.
type directory struct {
	data     bitio.Bytes
	isLittle bool
	layout
	properties
	isSensor  bool // The file is a DNG file.
	hasMatrix bool // A tag gives the color matrix.
	sensor    sensor

	metadata avutil.Dict
	sideData []avutil.FrameData
	aspect   avutil.Rational // The denominator is zero if the file has no aspect ratio.
}

// tag is the header of one tag.
type tag struct {
	tag      uint16
	kind     exif.Type
	count    int
	position int // The position of the values.

	// The value, if there is only one. The divisor is 1 if it is not a fraction. As in FFmpeg, the position in the file is then after
	// an integer or a fraction.
	value, divisor uint32
}

// valueSizes gives the number of bytes in a value of each type.
var valueSizes = [...]int{
	exif.Byte: 1, exif.Text: 1, exif.Short: 2, exif.Long: 4, exif.Rational: 8, exif.SignedByte: 1, exif.Undefined: 1,
	exif.SignedShort: 2, exif.SignedLong: 4, exif.SignedRational: 8, exif.Float: 4, exif.Double: 8, exif.Subdirectory: 4,
}

// readHeader reads the start of the file. It returns the position of the first directory.
func (d *directory) readHeader() (uint32, error) {
	switch string(d.data.Next(2)) {
	case "II":
		d.isLittle = true
	case "MM":
	default:
		return 0, picture.Invalid("header of the file")
	}
	if d.short() != 42 || d.data.Left() < 4 {
		return 0, picture.Invalid("header of the file")
	}
	return d.long(), nil
}

// short reads a number with 16 bits.
func (d *directory) short() uint16 {
	if d.isLittle {
		return d.data.Little16()
	}
	return d.data.Big16()
}

// long reads a number with 32 bits.
func (d *directory) long() uint32 {
	if d.isLittle {
		return d.data.Little32()
	}
	return d.data.Big32()
}

// double reads a floating-point number.
func (d *directory) double() float64 {
	if d.isLittle {
		return math.Float64frombits(d.data.Little64())
	}
	return math.Float64frombits(d.data.Big64())
}

// integer reads an integer. The result has only ones for the types that are not unsigned integers.
//
// Parameters:
//   - kind: the type.
func (d *directory) integer(kind exif.Type) uint32 {
	switch kind {
	case exif.Byte:
		return uint32(d.data.Byte())
	case exif.Short:
		return uint32(d.short())
	case exif.Long:
		return d.long()
	}
	return math.MaxUint32
}

// fraction reads two numbers. A divisor that is zero becomes 1.
func (d *directory) fraction() (value, divisor uint32) {
	value, divisor = d.long(), d.long()
	if divisor == 0 {
		divisor = 1
	}
	return value, divisor
}

// real reads a fraction as a floating-point number.
func (d *directory) real() float32 {
	value, divisor := d.fraction()
	return float32(value) / float32(divisor)
}

// signedReal reads a fraction with signs as a floating-point number.
func (d *directory) signedReal() float32 {
	value, divisor := d.fraction()
	return float32(int32(value)) / float32(int32(divisor))
}

// read reads a directory. It returns the position of the next directory, or zero.
//
// Parameters:
//   - position: the position of the directory.
func (d *directory) read(position uint32) (next uint32, err error) {
	d.properties = properties{bits: 1, count: 1, photometric: photometricNone, compression: compressionNone, sensorValues: newSensorValues()}
	d.offsets.position, d.sizes.position = 0, 0
	d.data.Seek(int(position))
	count := int(d.short())
	if d.data.Left() < 12*count {
		return 0, picture.Invalid("number of tags")
	}
	for range count {
		end := d.data.Position() + 12
		if t, isCorrect := d.readTag(); isCorrect {
			if t.tag <= d.last {
				return 0, picture.Invalid("order of the tags")
			}
			if t.tag != tagStripSizes { // Some files have this tag before the positions of the strips.
				d.last = t.tag
			}
			if err := d.use(&t); err != nil {
				return 0, err
			}
			if d.bits > 128 {
				return 0, picture.Invalid("number of bits in a pixel")
			}
		}
		d.data.Seek(end)
	}
	return d.long(), nil
}

// readTag reads the header of a tag and goes to its values, or to the end of a single value. The result is false if the type is unknown.
func (d *directory) readTag() (t tag, isCorrect bool) {
	t = tag{tag: d.short(), kind: exif.Type(d.short()), count: int(d.long()), divisor: 1}
	if t.kind < exif.Byte || int(t.kind) >= len(valueSizes) {
		return t, false
	}
	isDirectory := t.tag == tagExif || t.tag == tagGPS || t.tag == tagInteroperation
	if isDirectory || t.count > 4 || t.kind != exif.Text && t.count*valueSizes[t.kind] > 4 {
		d.data.Seek(int(d.long()))
	}
	if t.position = d.data.Position(); t.count == 1 {
		switch t.kind {
		case exif.Rational:
			t.value, t.divisor = d.fraction()
		case exif.Text:
		default:
			t.value = d.integer(t.kind)
		}
	}
	return t, true
}

// use changes the properties of the picture.
//
// Parameters:
//   - t: the tag.
func (d *directory) use(t *tag) error {
	if name, isText := textTags[t.tag]; isText {
		// As in FFmpeg, the picture is correct if its metadata is not correct.
		_ = d.addMetadata(t, t.count, name, "")
		return nil
	}
	if t.tag >= firstSensorTag || t.tag == tagResponseCurve || t.tag == tagSensorSize || t.tag == tagSensorPattern {
		return d.useSensor(t)
	}
	switch t.tag {
	case tagSubfile:
		d.isThumbnail = t.value != 0
	case tagWidth:
		return t.size(&d.width)
	case tagHeight:
		return t.size(&d.height)
	case tagTileWidth:
		return t.size(&d.tileWidth)
	case tagTileHeight:
		return t.size(&d.tileHeight)
	case tagDepth:
		return d.readDepth(t)
	case tagSamples:
		if t.value < 1 || t.value > 5 {
			return picture.Invalid("number of samples in a pixel")
		}
		if d.count == 1 {
			d.bits *= t.value
		}
		d.count = t.value
	case tagCompression:
		d.compression, d.predictor = compression(t.value), 0
		return d.compression.check()
	case tagPhotometric:
		d.photometric = photometric(t.value)
		return d.photometric.check()
	case tagFillOrder:
		d.isReversed = t.value == 2
	case tagRowsPerStrip:
		if d.rows = d.height; t.value != 0 {
			d.rows = min(d.rows, int(t.value))
		}
	case tagStripOffsets:
		if err := d.readList(&d.offsets, t); err != nil {
			return err
		}
		if d.strips = t.count; d.strips == int(d.count) {
			d.rows = d.height
		}
	case tagStripSizes:
		d.strips = t.count
		return d.readList(&d.sizes, t)
	case tagTileOffsets:
		d.tileOffsets, d.isTiled = t.position, true
	case tagTileSizes:
		d.tileSizes = t.position
	case tagResolutionX:
		d.setResolution(d.resolution[:2], t)
	case tagResolutionY:
		d.setResolution(d.resolution[2:], t)
	case tagPredictor:
		if t.value > math.MaxInt32 {
			return picture.Invalid("predictor")
		}
		d.predictor = t.value
	case tagSubdirectories:
		if t.count > 0 { // Only the first one is necessary.
			if d.subdirectory = t.value; t.count > 1 {
				d.subdirectory = d.long()
			}
		}
	case tagPalette:
		if err := d.readPalette(t); err != nil {
			return err
		}
		d.isPlanar = t.value == 2 // As in FFmpeg. Usually, the palette has more than one value, and this is false.
	case tagPlanar:
		d.isPlanar = t.value == 2
	case tagSubsampling:
		if t.count != 2 {
			return picture.Invalid("chroma subsampling")
		}
		for i := range d.subsampling {
			if d.subsampling[i] = int(int32(d.integer(t.kind))); d.subsampling[i] <= 0 {
				d.subsampling[i] = 1
				return picture.Invalid("chroma subsampling")
			}
		}
	case tagGroup3Options, tagGroup4Options:
		if t.tag == tagGroup3Options && d.compression == compressionGroup3 || t.tag == tagGroup4Options && d.compression == compressionGroup4 {
			if t.value > math.MaxInt32 {
				return picture.Invalid("options of the fax compression")
			}
			d.faxOptions = t.value
		}
	case tagPageNumber:
		if d.addMetadata(t, t.count, "page_number", " / ") == nil {
			d.data.Skip(-2 * t.count)
			d.page = int(d.short())
		}
	case tagICCProfile:
		if d.data.Seek(t.position); d.data.Left() < t.count {
			return picture.Invalid("size of the color profile")
		}
		d.sideData = append(d.sideData, avcodec.FrameICCProfile{Data: string(d.data.Next(t.count))})
	case tagKeyDirectory:
		return d.readKeys(t)
	case tagDoubleValues:
		return d.readDoubles(t)
	case tagTextValues:
		return d.readTexts(t)
	}
	return nil
}

// size stores the value of a tag that gives a width or a height.
//
// Parameters:
//   - dst: the destination.
func (t *tag) size(dst *int) error {
	if t.value > math.MaxInt32 {
		return picture.Invalid("size of the picture")
	}
	*dst = int(t.value)
	return nil
}

// readDepth reads the number of bits in each sample of a pixel.
//
// Parameters:
//   - t: the tag.
func (d *directory) readDepth(t *tag) error {
	if t.count < 1 || t.count > 5 {
		return picture.Invalid("number of samples in a pixel")
	}
	d.count = uint32(t.count)
	if d.bits = t.value; t.count == 1 {
		return nil
	}
	if t.kind != exif.Byte && t.kind != exif.Short && t.kind != exif.Long || d.data.Left() < valueSizes[t.kind]*t.count {
		return picture.Invalid("number of bits in a sample")
	}
	for d.bits = 0; t.count > 0; t.count-- {
		d.bits += d.integer(t.kind)
	}
	return nil
}

// check returns an error if the decoder does not support a method.
func (c compression) check() error {
	switch c {
	case compressionNone, compressionFax, compressionGroup3, compressionGroup4, compressionLZW, compressionOldJPEG, compressionJPEG,
		compressionAdobeDeflate, compressionPackBits, compressionDeflate:
		return nil
	case compressionLZMA:
		return picture.Unsupported("LZMA compression")
	}
	return picture.Invalid("compression")
}

// check returns an error if the decoder does not support this meaning of the pixels.
func (p photometric) check() error {
	switch p {
	case photometricWhiteFirst, photometricBlackFirst, photometricRGB, photometricPalette, photometricInk, photometricYUV,
		photometricSensor, photometricLinear:
		return nil
	case photometricAlpha, photometricLab, photometricICCLab, photometricITULab, photometricLogL, photometricLogLuv:
		return picture.Unsupported("color model")
	}
	return picture.Invalid("color model")
}

// readList finds the positions or the sizes of the strips.
//
// Parameters:
//   - l: the result.
//   - t: the tag.
func (d *directory) readList(l *list, t *tag) error {
	l.kind = t.kind
	if t.count != 1 {
		l.position = t.position
		return nil
	}
	l.position = 0
	return t.size(&l.value)
}

// setResolution sets one half of the resolution, and calculates the aspect ratio of the pixels.
//
// Parameters:
//   - fraction: the half.
//   - t: the tag.
func (d *directory) setResolution(fraction []uint32, t *tag) {
	fraction[0], fraction[1] = t.value, t.divisor
	r := d.resolution
	if r[0] == 0 || r[1] == 0 || r[2] == 0 || r[3] == 0 {
		return
	}
	num, den := uint64(r[2])*uint64(r[1]), uint64(r[0])*uint64(r[3])
	if num > math.MaxInt64 || den > math.MaxInt64 {
		num >>= 1
		den >>= 1
	}
	if d.aspect, _ = avutil.Reduce(int64(num), int64(den), math.MaxInt32); d.aspect.Den == 0 {
		d.aspect = avutil.Rational{Num: 0, Den: 1}
	}
}

// readPalette reads the colors. All red values come first, and then all green and all blue values.
//
// Parameters:
//   - t: the tag.
func (d *directory) readPalette(t *tag) error {
	count, size := t.count/3, valueSizes[t.kind]
	if count > 256 || d.data.Left() < 3*count*size || size > 4 || t.kind == exif.Text {
		return picture.Invalid("palette")
	}
	if d.palette == nil {
		d.palette = new([256]uint32)
	}
	shift := 8 * (size - 1) // Only the highest 8 bits of a value are necessary.
	for i := range d.palette[:count] {
		d.palette[i] = 0xFF
	}
	for range 3 {
		for i := range d.palette[:count] {
			d.palette[i] = d.palette[i]<<8 | d.integer(t.kind)>>shift
		}
	}
	return nil
}

// cText returns the text before the first zero.
//
// Parameters:
//   - data: the text.
func cText(data []byte) string {
	text, _, _ := bytes.Cut(data, []byte{0})
	return string(text)
}

// addMetadata adds the values of a tag to the metadata as text.
//
// Parameters:
//   - t: the tag.
//   - count: the number of values to read.
//   - name: the name in the metadata.
//   - separator: the text between two numbers. If it is empty, the numbers are in columns.
func (d *directory) addMetadata(t *tag, count int, name, separator string) error {
	var columns int
	var next func() string
	switch t.kind {
	case exif.Double:
		columns, next = 4, func() string { return avutil.Format("%.15g", d.double()) }
	case exif.Short:
		columns, next = 8, func() string { return avutil.Format("%5d", d.short()) }
	case exif.Text:
		if d.data.Left() < count {
			return avutil.ErrInvalidData
		}
		d.metadata.Set(name, cText(d.data.Next(count)))
		return nil
	default:
		return avutil.ErrInvalidData
	}
	if count == 0 || d.data.Left() < count*valueSizes[t.kind] {
		return avutil.ErrInvalidData
	}
	var text strings.Builder
	for i := range count {
		switch {
		case separator != "" && i > 0:
			text.WriteString(separator)
		case separator == "" && i%columns != 0:
			text.WriteString(", ")
		case separator == "" && columns < count:
			text.WriteString("\n")
		}
		text.WriteString(next())
	}
	d.metadata.Set(name, text.String())
	return nil
}
