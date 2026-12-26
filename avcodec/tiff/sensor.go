// This file converts the values of camera sensors in DNG files, which are a type of TIFF files.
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

package tiff

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the tags of DNG files.
const (
	firstSensorTag   = tagVersion
	tagVersion       = 0xC612
	tagLinearization = 0xC618
	tagBlackLevel    = 0xC61A
	tagWhiteLevel    = 0xC61D
	tagColorMatrix1  = 0xC621
	tagColorMatrix2  = 0xC622
	tagCalibration1  = 0xC623
	tagCalibration2  = 0xC624
	tagAnalogBalance = 0xC627
	tagWhitePoint    = 0xC629
	tagTimeCodes     = 0xC763
	tagFrameRate     = 0xC764
	tagStop          = 0xC772
	tagReelName      = 0xC789
	tagCameraLabel   = 0xC7A1
)

// sensorValues has the tags that describe a sensor.
type sensorValues struct {
	balance     [3]float32
	white       [3]float32 // The color of white in relation to the standard illuminant D65.
	calibration [3][3]float32
	black       [4]float32 // For each of the four pixels in the pattern.
	whiteLevel  uint32
	linear      []uint16 // Changes the values of the file to linear values. It is nil if there is no change.
}

// newSensorValues returns the values for a file without these tags.
func newSensorValues() sensorValues {
	return sensorValues{balance: [3]float32{1, 1, 1}, white: [3]float32{1, 1, 1}, calibration: [3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}}
}

// useSensor changes the properties of the sensor.
//
// Parameters:
//   - t: the tag.
func (d *directory) useSensor(t *tag) error {
	switch t.tag {
	case tagVersion:
		d.isSensor = d.isSensor || t.count == 4
	case tagTimeCodes, tagFrameRate, tagStop, tagReelName, tagCameraLabel:
		d.isSensor = true
	case tagResponseCurve, tagLinearization:
		if t.count < 1 || t.count > 1<<16 {
			return picture.Invalid("size of the table with linear values")
		}
		d.linear = make([]uint16, 1<<16)
		for i := range d.linear {
			if d.linear[i] = uint16(i); i < t.count {
				d.linear[i] = uint16(d.integer(t.kind))
			}
		}
		d.whiteLevel = uint32(d.linear[t.count-1])
	case tagBlackLevel:
		return d.readBlack(t)
	case tagWhiteLevel:
		d.whiteLevel = t.value
	case tagSensorSize:
		if t.count != 2 || d.integer(t.kind) != 2 && d.integer(t.kind) != 2 {
			return picture.Invalid("size of the pattern")
		}
	case tagSensorPattern:
		d.isBayer = true
		for i := range d.pattern {
			d.pattern[i] = byte(d.integer(t.kind))
		}
	case tagAnalogBalance:
		if t.kind == exif.Rational {
			for i := range d.balance {
				d.balance[i] = d.real()
			}
		}
	case tagWhitePoint:
		if t.kind == exif.Rational {
			x, y := d.real(), d.real()
			d.white = [3]float32{x / 0.950456, y, (1 - x - y) / 1.088754}
		}
	case tagColorMatrix1, tagColorMatrix2:
		d.readMatrix(&d.colorMatrix)
		d.hasMatrix = true
	case tagCalibration1, tagCalibration2:
		d.readMatrix(&d.calibration)
	}
	return nil
}

// readMatrix reads the 9 numbers of a matrix.
//
// Parameters:
//   - m: the result.
func (d *directory) readMatrix(m *[3][3]float32) {
	for i := range m {
		for j := range m[i] {
			m[i][j] = d.signedReal()
		}
	}
}

// readBlack reads the values of black pixels.
//
// Parameters:
//   - t: the tag.
func (d *directory) readBlack(t *tag) error {
	if t.count > len(d.black) {
		return picture.Invalid("number of values for black")
	}
	d.black[0] = float32(t.value) / float32(t.divisor)
	for i := range t.count {
		switch {
		case t.count == 1:
		case t.kind == exif.Rational:
			d.black[i] = d.real()
		case t.kind == exif.SignedRational:
			d.black[i] = d.signedReal()
		default:
			d.black[i] = float32(d.integer(t.kind))
		}
	}
	for i := max(t.count, 1); i < len(d.black) && t.count > 0; i++ {
		d.black[i] = d.black[t.count-1]
	}
	return nil
}

// fromXYZ converts the color model XYZ to red, green and blue with the primaries of BT.709.
var fromXYZ = [3][3]float32{
	{0.412453, 0.357580, 0.180423},
	{0.212671, 0.715160, 0.072169},
	{0.019334, 0.119193, 0.950227},
}

// whiteBalance returns the factor for each color. The smallest factor is 1.
func (d *directory) whiteBalance() [3]float32 {
	balance := [3]float32{1, 1, 1}
	calibration := d.calibration
	for i := range calibration {
		for j := range calibration[i] {
			calibration[i][j] *= d.balance[i]
		}
	}
	for c := range balance {
		if !d.hasMatrix {
			if v := calibration[c][c]; v != 0 {
				balance[c] /= v
			}
			continue
		}
		var camera [3]float64
		for i := range camera {
			for j := range 3 {
				camera[i] += float64(calibration[c][j] * d.colorMatrix[j][i] * d.white[i])
			}
		}
		sum := 0.0
		for i := range 3 {
			color := 0.0
			for j := range 3 {
				color += float64(camera[j] * float64(fromXYZ[j][i]))
			}
			sum += color
		}
		if sum == 0 {
			sum = 1
		}
		balance[c] = float32(1 / sum)
	}
	smallest := float32(math.MaxFloat32)
	for _, v := range balance {
		if v < smallest { // Unlike the function min, this ignores a result that is not a number.
			smallest = v
		}
	}
	for c := range balance {
		balance[c] /= smallest
	}
	return balance
}

// sensor converts the values of a file to values from 0 to 65535 with a white balance.
type sensor struct {
	linear []uint16 // Refer to [sensorValues].
	black  [4]float32
	scale  [4]float32 // For each of the four pixels in the pattern.
}

// prepareSensor makes the converter, and examines the properties of the sensor.
func (d *directory) prepareSensor() error {
	if d.bits%d.count != 0 {
		return picture.Invalid("number of bits in a sample")
	}
	depth := d.bits / d.count
	if depth < 8 || depth > 32 {
		return picture.Invalid("number of bits in a sample")
	}
	if d.whiteLevel == 0 {
		d.whiteLevel = uint32(uint64(1)<<depth - 1)
	}
	if float32(d.whiteLevel) <= d.black[0] {
		return picture.Invalid("values for black and white")
	}
	if d.isPlanar {
		return picture.Unsupported("separate colors in a DNG file")
	}
	d.sensor.linear, d.sensor.black = d.linear, d.black
	balance := d.whiteBalance()
	for i := range d.sensor.scale {
		color := i
		if d.isBayer {
			color = int(d.pattern[i])
		}
		factor := float32(1)
		if color < len(balance) {
			factor = balance[color]
		}
		d.sensor.scale[i] = factor * 65535 / (float32(d.whiteLevel) - d.black[i])
	}
	return nil
}

// convert converts one value.
//
// Parameters:
//   - v: the value.
//   - i: the number of the pixel in the pattern.
func (s *sensor) convert(v uint16, i int) uint16 {
	if s.linear != nil {
		v = s.linear[v]
	}
	scaled := math.RoundToEven(float64((float32(v) - s.black[i]) * s.scale[i]))
	if !(scaled >= math.MinInt64 && scaled < math.MaxInt64) {
		return 0
	}
	return uint16(min(max(int32(int64(scaled)), 0), math.MaxUint16)) // As in FFmpeg, a large value loses its high bits.
}

// row converts pixels of one row.
//
// Parameters:
//   - dst, src: the pixels. They can be the same memory.
//   - line: 0 for an even row, and 1 for an odd row.
func (s *sensor) row(dst, src []uint16, line int) {
	for x, v := range src {
		dst[x] = s.convert(v, 2*line+x&1)
	}
}

// smallRow is [sensor.row] for values with 8 bits.
//
// Parameters: refer to sensor.row.
func (s *sensor) smallRow(dst, src []uint8, line int) {
	for x, v := range src {
		dst[x] = uint8(s.convert(uint16(v), 2*line+x&1) >> 8)
	}
}

// readJPEG decodes a part of the picture that is a JPEG picture.
//
// Parameters:
//   - f: the frame.
//   - data: the JPEG picture.
//   - left, top, width, height: the position and the size of the part.
func (r *reader) readJPEG(f *avutil.Frame, data []byte, left, top, width, height int) error {
	if len(data) == 0 {
		return picture.Invalid("size of a JPEG picture")
	}
	part, err := r.jpeg.Read(data)
	if err != nil {
		return err
	}
	defer part.Release()
	isWide := r.tags.bits > 8
	format := avutil.PixelFormatGRAY8
	if isWide {
		format = avutil.PixelFormatGRAY16LE
	}
	switch {
	case part.PixelFormat == avutil.PixelFormatGRAY16LE && part.Width == 2*width && part.Height == height/2:
		if !isWide {
			return picture.Unsupported("two rows with 8 bits in a row of a JPEG picture")
		}
		for y := range height &^ 1 { // Each row of the JPEG picture has two rows.
			src := avutil.View[uint16](picture.Row(part, 0, y>>1))[y&1*width:]
			r.tags.sensor.row(avutil.View[uint16](picture.Row(f, 0, top+y))[left:], src[:width], y&1)
		}
		return nil
	case part.PixelFormat != format || part.Width < width || part.Height < height:
		return picture.Invalid("size of a JPEG picture")
	}
	for y := range height {
		if dst, src := picture.Row(f, 0, top+y), picture.Row(part, 0, y); isWide {
			r.tags.sensor.row(avutil.View[uint16](dst)[left:], avutil.View[uint16](src)[:width], y&1)
		} else {
			r.tags.sensor.smallRow(dst[left:], src[:width], y&1)
		}
	}
	return nil
}

// readTiles decodes a picture that consists of JPEG pictures.
//
// Parameters:
//   - f: the frame.
func (r *reader) readTiles(f *avutil.Frame) error {
	d := &r.tags
	if d.compression != compressionJPEG && d.compression != compressionOldJPEG || !d.isBayer {
		return picture.Unsupported("type of the tiles in a DNG file")
	}
	if d.tileWidth <= 0 || d.tileHeight <= 0 {
		return picture.Invalid("size of a tile")
	}
	index := 0
	for top := 0; top < d.height; top += d.tileHeight {
		for left := 0; left < d.width; left += d.tileWidth {
			d.data.Seek(d.tileOffsets + 4*index)
			offset := d.long()
			d.data.Seek(d.tileSizes + 4*index)
			size := int(d.long())
			index++
			if d.data.Seek(int(offset)); size > d.data.Left() {
				return picture.Invalid("size of a tile")
			}
			width, height := min(d.tileWidth, d.width-left), min(d.tileHeight, d.height-top)
			if err := r.readJPEG(f, d.data.Next(size), left, top, width, height); err != nil {
				return err
			}
		}
	}
	return nil
}

// scaleSensor converts a picture from a sensor with 16 bits that is not in a DNG file.
//
// Parameters:
//   - f: the frame.
func (d *directory) scaleSensor(f *avutil.Frame) {
	for y := range d.height {
		row := avutil.View[uint16](picture.Row(f, 0, y))[:d.width]
		for x, v := range row {
			row[x] = uint16(min(float32(v)/float32(d.whiteLevel)*65535, 65535))
		}
	}
}
