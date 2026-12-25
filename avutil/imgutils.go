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

// Ported to Go from libavutil/imgutils.c in FFmpeg 9.1.

package avutil

import (
	"encoding/binary"
	"fmt"
	"math"
)

// paletteSize is the number of bytes in a palette.
const paletteSize = 256 * 4

// PlaneHeight returns the number of rows in a plane.
//
// Parameters:
//   - plane: the index of the plane.
//   - height: the height of the image.
func (d *PixelDescriptor) PlaneHeight(plane, height int) int {
	if plane == 1 || plane == 2 {
		return ceilShift(height, d.ChromaShiftY)
	}
	return height
}

// ceilShift returns v / (1<<shift) and rounds up.
func ceilShift(v, shift int) int { return (v + 1<<shift - 1) >> shift }

// CheckImageSize makes sure that an image is not empty and is not too large for FFmpeg.
//
// Parameters:
//   - width, height: the size in pixels.
func CheckImageSize(width, height int) error {
	if width > 0 && height > 0 && width <= math.MaxInt32 && height <= math.MaxInt32 {
		if stride := 8*int64(width) + 128*8; stride < math.MaxInt32 && stride*(int64(height)+128) < math.MaxInt32 {
			return nil
		}
	}
	return fmt.Errorf("picture size %dx%d is invalid", width, height)
}

// ImageLinesizes returns the number of bytes in one row of each plane, without padding.
//
// Parameters:
//   - f: the pixel format.
//   - width: the width of the image.
func ImageLinesizes(f PixelFormat, width int) ([4]int, error) {
	d := f.Descriptor()
	if d.Components == 0 || d.Flags&PixelHardware != 0 {
		return [4]int{}, fmt.Errorf("pixel format %s has no image data", f)
	}
	// In each plane, the component with the largest step gives the size.
	var step, component [4]int
	for c, info := range d.Component {
		if info.Step > step[info.Plane] {
			step[info.Plane], component[info.Plane] = info.Step, c
		}
	}
	var linesizes [4]int
	for p := range linesizes {
		w := width
		if component[p] == 1 || component[p] == 2 {
			w = ceilShift(width, d.ChromaShiftX)
		}
		linesizes[p] = step[p] * w
		if d.Flags&PixelBitstream != 0 {
			linesizes[p] = (linesizes[p] + 7) >> 3
		}
	}
	return linesizes, nil
}

// ImagePlaneSizes returns the number of bytes in each plane. The palette is the second plane.
//
// Parameters:
//   - f: the pixel format.
//   - height: the height of the image.
//   - linesizes: the number of bytes in one row of each plane.
func ImagePlaneSizes(f PixelFormat, height int, linesizes [4]int) [4]int {
	d := f.Descriptor()
	sizes := [4]int{linesizes[0] * height}
	if d.Flags&PixelPalette != 0 {
		sizes[1] = paletteSize
		return sizes
	}
	for p := 1; p < d.Planes(); p++ {
		sizes[p] = linesizes[p] * d.PlaneHeight(p, height)
	}
	return sizes
}

// ImageSize returns the number of bytes in an image that has no padding between the rows.
//
// Parameters:
//   - f: the pixel format.
//   - width, height: the size in pixels.
func ImageSize(f PixelFormat, width, height int) (int, error) {
	if err := CheckImageSize(width, height); err != nil {
		return 0, err
	}
	linesizes, err := ImageLinesizes(f, width)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, size := range ImagePlaneSizes(f, height, linesizes) {
		total += size
	}
	if total > math.MaxInt32 {
		return 0, fmt.Errorf("picture size %dx%d is too large for %s", width, height, f)
	}
	return total, nil
}

// SetImage makes the planes of a frame from an image that has no padding between the rows. It does not copy
// the pixels. Set the pixel format, the width and the height of the frame first.
//
// Parameters:
//   - image: the pixels. A plane that is not complete stays empty.
func (f *Frame) SetImage(image []byte) error {
	if err := CheckImageSize(f.Width, f.Height); err != nil {
		return err
	}
	linesizes, err := ImageLinesizes(f.PixelFormat, f.Width)
	if err != nil {
		return err
	}
	f.Linesize = linesizes
	f.Data = f.Data[:0]
	for _, size := range ImagePlaneSizes(f.PixelFormat, f.Height, linesizes) {
		if size == 0 {
			break
		}
		if size > len(image) {
			size = 0
		}
		f.Data = append(f.Data, image[:size])
		image = image[size:]
	}
	return nil
}

// CopyImage writes the pixels of a frame without padding between the rows.
//
// Parameters:
//   - dst: the destination. Its size must be at least the result of [ImageSize].
func (f *Frame) CopyImage(dst []byte) error {
	rowSizes, err := ImageLinesizes(f.PixelFormat, f.Width)
	if err != nil {
		return err
	}
	d := f.PixelFormat.Descriptor()
	for p := range d.Planes() {
		rows, src := d.PlaneHeight(p, f.Height), f.Data[p]
		if f.Linesize[p] == rowSizes[p] {
			dst = dst[copy(dst, src[:rows*rowSizes[p]]):]
			continue
		}
		for y := range rows {
			dst = dst[copy(dst, src[y*f.Linesize[p]:][:rowSizes[p]]):]
		}
	}
	if d.Flags&PixelPalette != 0 {
		// The palette has the byte order of the machine in a frame, and is little-endian in a file.
		for i := 0; i < paletteSize; i += 4 {
			binary.LittleEndian.PutUint32(dst[i:], binary.NativeEndian.Uint32(f.Data[1][i:]))
		}
	}
	return nil
}
