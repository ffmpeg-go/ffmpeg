// Copyright (c) 2006 Konstantin Shishkov
// case TIFF_COPYRIGHT:
// ADD_METADATA(count, "copyright", NULL);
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

// Ported to Go from libavcodec/tiff.c in FFmpeg 9.1.

// Package tiff decodes TIFF pictures and DNG pictures from camera sensors.
package tiff

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
	"github.com/avsuite-go/ffmpeg/internal/lzw"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "tiff", LongName: "TIFF image", Options: []string{"subimage", "thumbnail", "page"}},
		func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
			return &reader{
				Base:          picture.NewBase(stream),
				usesDirectory: options.Bool("subimage", false),
				usesThumbnail: options.Bool("thumbnail", false),
				page:          options.Int("page", 0, 0, math.MaxUint16),
				jpeg:          mjpeg.NewSensorReader(),
			}, nil
		})
}

// reader decodes the pictures.
type reader struct {
	picture.Base
	usesDirectory bool // The decoder shows a picture from a subdirectory.
	usesThumbnail bool // The decoder shows the small copy of the picture.
	page          int  // The number of the page, starting with 1, or zero.

	tags     directory
	isYUV    bool // Refer to [reader.unpackYUV].
	isGray12 bool // The file has two pixels in three bytes.
	isPacked bool // The file has more than one index into the palette in a byte.

	lzw                      lzw.Decoder
	inflate                  inflate.Decoder
	jpeg                     *mjpeg.SensorReader
	inflated, reversed, line []byte
}

// Close implements [avcodec.Closer].
func (r *reader) Close() { r.jpeg.Close() }

// ReadPicture implements [picture.Reader].
func (r *reader) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d := &r.tags
	*d = directory{data: bitio.NewBytes(packet.Data), aspect: r.Stream.SampleAspect}
	d.subsampling = [2]int{1, 1}
	position, err := d.readHeader()
	if err != nil {
		return nil, err
	}
	if isComplete, err := r.findDirectory(position, len(packet.Data)); err != nil || !isComplete {
		return nil, err
	}
	d.addKeys()
	if d.isSensor {
		if err := d.prepareSensor(); err != nil {
			return nil, err
		}
	}
	hasStrips, err := d.checkPosition()
	if err != nil {
		return nil, err
	}
	f, err := r.newFrame()
	if err != nil {
		return nil, err
	}
	if err := r.readPixels(f, hasStrips); err != nil {
		f.Release()
		return nil, err
	}
	if d.isSensor && d.isTiled {
		return f, nil // As in FFmpeg, there is no EXIF metadata.
	}
	properties, err := exif.Parse(packet.Data, exif.TIFF)
	if err != nil {
		properties = &exif.Directory{} // As in FFmpeg, the picture is correct if these properties are not correct.
	}
	properties.AttachTo(f)
	return f, nil
}

// findDirectory reads the directories until it finds the one with the picture for the user. The result is false if there is none.
//
// Parameters:
//   - position: the position of the first directory.
//   - size: the size of the file.
func (r *reader) findDirectory(position uint32, size int) (found bool, err error) {
	d := &r.tags
	for last := uint32(0); ; {
		if int(position)+14 > size {
			return false, picture.Invalid("position of a directory")
		}
		next, err := d.read(position)
		if err != nil {
			return false, err
		}
		if r.usesThumbnail && !d.isThumbnail {
			return false, nil
		}
		switch {
		case r.page != 0 && d.page+1 < r.page:
			position = next
		case d.subdirectory != 0 && (r.usesDirectory || !r.usesThumbnail && d.isThumbnail):
			position = d.subdirectory
		default:
			return true, nil
		}
		if position <= last { // A directory can refer to itself.
			return false, picture.Invalid("position of the next directory")
		}
		last, d.subdirectory = position, 0
	}
}

// checkPosition makes sure that the file has either strips or tiles. The result is true if it has strips.
func (d *directory) checkPosition() (hasStrips bool, err error) {
	if !d.isTiled && d.offsets.position == 0 && d.offsets.value == 0 {
		return false, picture.Invalid("the file has no pixels")
	}
	hasStrips = d.strips != 0 || d.rows != 0 || d.offsets != list{} || d.sizes != list{}
	hasTiles := d.isTiled || d.tileSizes != 0 || d.tileOffsets != 0 || d.tileWidth != 0 || d.tileHeight != 0
	if hasTiles && hasStrips && !(d.isTiled && d.isSensor) {
		return false, picture.Invalid("the file has strips and tiles")
	}
	return hasStrips, nil
}

// layoutKey selects a pixel format.
type layoutKey struct {
	bits, count uint32
	isPlanar    bool
}

// pixelFormats gives the pixel formats for little-endian and for big-endian files.
var pixelFormats = map[layoutKey][2]avutil.PixelFormat{
	{1, 1, false}:   {avutil.PixelFormatMONOBLACK, avutil.PixelFormatMONOBLACK},
	{2, 1, false}:   {avutil.PixelFormatPAL8, avutil.PixelFormatPAL8},
	{4, 1, false}:   {avutil.PixelFormatPAL8, avutil.PixelFormatPAL8},
	{8, 1, false}:   {avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY8},
	{12, 1, false}:  {avutil.PixelFormatGRAY12LE, avutil.PixelFormatGRAY12LE},
	{16, 1, false}:  {avutil.PixelFormatGRAY16LE, avutil.PixelFormatGRAY16BE},
	{16, 2, false}:  {avutil.PixelFormatYA8, avutil.PixelFormatYA8},
	{24, 3, false}:  {avutil.PixelFormatRGB24, avutil.PixelFormatRGB24},
	{32, 2, false}:  {avutil.PixelFormatYA16LE, avutil.PixelFormatYA16BE},
	{32, 4, false}:  {avutil.PixelFormatRGBA, avutil.PixelFormatRGBA},
	{40, 5, false}:  {avutil.PixelFormatRGBA, avutil.PixelFormatRGBA},
	{48, 3, false}:  {avutil.PixelFormatRGB48LE, avutil.PixelFormatRGB48BE},
	{64, 4, false}:  {avutil.PixelFormatRGBA64LE, avutil.PixelFormatRGBA64BE},
	{96, 3, false}:  {avutil.PixelFormatRGBF32LE, avutil.PixelFormatRGBF32BE},
	{128, 4, false}: {avutil.PixelFormatRGBAF32LE, avutil.PixelFormatRGBAF32BE},
	{24, 3, true}:   {avutil.PixelFormatGBRP, avutil.PixelFormatGBRP},
	{32, 4, true}:   {avutil.PixelFormatGBRAP, avutil.PixelFormatGBRAP},
	{48, 3, true}:   {avutil.PixelFormatGBRP16LE, avutil.PixelFormatGBRP16BE},
	{64, 4, true}:   {avutil.PixelFormatGBRAP16LE, avutil.PixelFormatGBRAP16BE},
	{96, 3, true}:   {avutil.PixelFormatGBRPF32LE, avutil.PixelFormatGBRPF32BE},
	{128, 4, true}:  {avutil.PixelFormatGBRAPF32LE, avutil.PixelFormatGBRAPF32BE},
}

// bayerFormats gives the pixel formats with 8 and with 16 bits for a pattern of colors.
var bayerFormats = map[[4]byte][2]avutil.PixelFormat{
	{0, 1, 1, 2}: {avutil.PixelFormatBAYERRGGB8, avutil.PixelFormatBAYERRGGB16LE},
	{2, 1, 1, 0}: {avutil.PixelFormatBAYERBGGR8, avutil.PixelFormatBAYERBGGR16LE},
	{1, 2, 0, 1}: {avutil.PixelFormatBAYERGBRG8, avutil.PixelFormatBAYERGBRG16LE},
	{1, 0, 2, 1}: {avutil.PixelFormatBAYERGRBG8, avutil.PixelFormatBAYERGRBG16LE},
}

// subsampledFormats gives the pixel formats for the chroma subsampling.
var subsampledFormats = map[[2]int]avutil.PixelFormat{
	{1, 1}: avutil.PixelFormatYUV444P, {2, 1}: avutil.PixelFormatYUV422P, {4, 1}: avutil.PixelFormatYUV411P,
	{1, 2}: avutil.PixelFormatYUV440P, {2, 2}: avutil.PixelFormatYUV420P, {4, 4}: avutil.PixelFormatYUV410P,
}

// pixelFormat returns the pixel format of the file.
func (d *directory) pixelFormat() (avutil.PixelFormat, error) {
	unsupported := picture.Unsupported("type of the pixels")
	if d.isBayer {
		formats, found := bayerFormats[d.pattern]
		if d.count != 1 || d.isPlanar || !found || d.photometric == photometricYUV {
			return 0, unsupported
		}
		switch d.bits {
		case 8:
			return formats[0], nil
		case 10, 12, 14, 16:
			return formats[1], nil
		}
		return 0, unsupported
	}
	key := layoutKey{d.bits, d.count, d.isPlanar}
	if d.photometric == photometricYUV {
		format, found := subsampledFormats[d.subsampling]
		if key != (layoutKey{24, 3, false}) || !found {
			return 0, unsupported
		}
		return format, nil
	}
	formats, found := pixelFormats[key]
	if !found || d.bits == 40 && d.photometric != photometricInk {
		return 0, unsupported
	}
	switch {
	case d.bits <= 8 && d.count == 1 && d.palette != nil:
		return avutil.PixelFormatPAL8, nil
	case d.photometric == photometricInk && d.bits == 32 && d.count == 4 && !d.isPlanar:
		return avutil.PixelFormatRGB0, nil
	case d.isLittle:
		return formats[0], nil
	}
	return formats[1], nil
}

// newFrame makes the frame.
func (r *reader) newFrame() (*avutil.Frame, error) {
	d := &r.tags
	format, err := d.pixelFormat()
	if err != nil {
		return nil, err
	}
	r.Stream.PixelFormat, r.Stream.SampleAspect = format, d.aspect
	if err := r.SetSize(d.width, d.height); err != nil {
		return nil, err
	}
	f, err := r.NewFrame()
	if err != nil {
		return nil, err
	}
	r.isYUV = d.photometric == photometricYUV
	r.isGray12 = format == avutil.PixelFormatGRAY12LE
	r.isPacked = format == avutil.PixelFormatPAL8 && d.bits < 8
	if format == avutil.PixelFormatPAL8 {
		if palette := picture.Palette(f); d.palette != nil {
			copy(palette, d.palette[:])
		} else {
			for i := range uint32(1) << d.bits {
				palette[i] = picture.Opaque | i*255/(1<<d.bits-1)*0x010101
			}
		}
	}
	switch d.photometric {
	case photometricLinear, photometricSensor:
		f.Color.Transfer = avutil.TransferLinear
	case photometricBlackFirst:
		f.Color.Transfer = avutil.TransferGamma22
	}
	f.Metadata.Merge(&d.metadata)
	f.SideData = append(f.SideData, d.sideData...)
	return f, nil
}

// readPixels decodes the pixels.
//
// Parameters:
//   - f: the frame.
//   - hasStrips: true if the file has strips.
func (r *reader) readPixels(f *avutil.Frame, hasStrips bool) error {
	d := &r.tags
	if !d.isTiled || hasStrips {
		if d.strips == 1 && d.sizes.value == 0 {
			d.sizes.value = d.data.Position() + d.data.Left() - d.offsets.value
		}
		size := d.data.Position() + d.data.Left()
		if d.sizes.position >= size || d.offsets.position >= size {
			return picture.Invalid("position of the strips")
		}
		if d.rows <= 0 || d.rows%d.subsampling[1] != 0 {
			return picture.Invalid("number of rows in a strip")
		}
	}
	if d.isSensor && d.isTiled {
		return r.readTiles(f)
	}
	sizes, offsets := d.numbers(d.sizes), d.numbers(d.offsets)
	planes := 1
	if d.isPlanar {
		planes = int(d.count)
	}
	for i := range planes {
		t := &target{frame: f, plane: i, size: r.rowSize()}
		if d.isPlanar {
			t.plane = [4]int{2, 0, 1, 3}[i] // The planes of the frame are green, blue and red.
		}
		if d.bits == 40 {
			t.stride = t.size
			t.memory = make([]byte, t.stride*d.height)
		}
		rows, err := r.readPlane(t, sizes, offsets)
		if err != nil {
			return err
		}
		if err := r.predict(t, rows); err != nil {
			return err
		}
		switch d.photometric {
		case photometricWhiteFirst:
			d.invert(t)
		case photometricInk:
			d.convertInk(t)
		}
	}
	if d.isBayer && d.whiteLevel != 0 && d.bits == 16 && !d.isSensor {
		d.scaleSensor(f)
	}
	return nil
}

// rowSize returns the number of bytes in a row of a strip. If the chroma has fewer rows than the luma, a row of the strip has the
// pixels of more than one row of the picture.
func (r *reader) rowSize() int {
	d := &r.tags
	if r.isYUV {
		return ((d.width-1)/d.subsampling[0] + 1) * (d.subsampling[0]*d.subsampling[1] + 2)
	}
	size := (d.width*int(d.bits) + 7) >> 3
	if d.isPlanar {
		size /= int(d.count)
	}
	return size
}

// numbers returns a function that reads the next number of a list.
//
// Parameters:
//   - l: the list.
func (d *directory) numbers(l list) func() uint32 {
	if l.position == 0 {
		return func() uint32 { return uint32(l.value) }
	}
	return func() uint32 {
		d.data.Seek(l.position)
		value := d.integer(l.kind)
		l.position = d.data.Position()
		return value
	}
}

// readPlane decodes the strips of a plane. It returns the number of rows before the first strip with an error.
//
// Parameters:
//   - t: the destination.
//   - sizes, offsets: return the size and the position of the next strip.
func (r *reader) readPlane(t *target, sizes, offsets func() uint32) (rows int, err error) {
	d := &r.tags
	d.data.Seek(0)
	file := d.data.Rest()
	left := len(file)
	for y := 0; y < d.height; y += d.rows {
		size, start := int(sizes()), int(offsets())
		if start > len(file) || size > len(file)-start || size > left {
			return 0, picture.Invalid("size of a strip")
		}
		left -= size
		if err := r.readStrip(t, file[start:start+size], y, min(d.rows, d.height-y)); err != nil {
			return y, nil // As in FFmpeg, the decoder shows the picture.
		}
	}
	return d.height, nil
}
