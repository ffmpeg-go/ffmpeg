// a filter that changes the projection of a spherical video
// Copyright (c) 2019 Eugene Lyapustin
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

// Ported to Go from libavfilter/vf_v360.c and libavfilter/v360.h in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "v360", Description: "Convert 360 projection of video.", Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		Commands: avfilter.Except("input", "output", "interp", "w", "h", "in_stereo", "out_stereo", "in_forder", "out_forder", "in_frot", "out_frot", "in_trans", "out_trans", "alpha_mask"),
		Options: []string{
			"input", "output", "interp", "w", "h", "in_stereo", "out_stereo", "in_forder", "out_forder", "in_frot", "out_frot", "in_pad", "out_pad",
			"fin_pad", "fout_pad", "yaw", "pitch", "roll", "rorder", "h_fov", "v_fov", "d_fov", "h_flip", "v_flip", "d_flip", "ih_flip", "iv_flip",
			"in_trans", "out_trans", "ih_fov", "iv_fov", "id_fov", "h_offset", "v_offset", "alpha_mask", "reset_rot",
		},
		New: newSphereConverter,
	})
}

// sphereConverter changes the projection of a spherical video. For each pixel of the output, it calculates the direction in space, turns
// the direction, and finds the position in the input. These calculations do not depend on the frame. Thus the filter does them only
// at the start, and keeps the positions of the pixels and their factors.
type sphereConverter struct {
	pixels.FormatFilter
	input, output             sphereSide
	inputStereo, outputStereo int
	inputTurned, outputTurned bool // The rows of the picture are the columns of the projection.
	inputFlipX, inputFlipY    bool
	width, height             int // The size from the options, or 0.
	inputDiagonal             float32
	outputDiagonal            float32
	rotation                  [2]quaternion // The rotation and its inverse.
	offsetX, offsetY          float32
	mirror                    vector
	interpolation             *sphereInterpolation
	showMask                  bool
	inputOffset, outputOffset [2]int // The position of the picture for the second eye.
	outputWidth, outputHeight int    // The size of the picture for one eye.
	maps                      []*pixelMap
	mask                      []bool // Tells for each pixel if the two projections contain it.
}

// These are the layouts for the two eyes in the filter v360.
const (
	eyesSingle = iota
	eyesHorizontal
	eyesVertical
)

// newSphereConverter returns the filter v360.
//
// Parameters:
//   - c: the context of the filter.
//   - o: the options.
func newSphereConverter(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	names := map[string]int{}
	for i, p := range projections {
		for _, name := range strings.Fields(p.names) {
			names[name] = i
		}
	}
	stereo := map[string]int{"2d": eyesSingle, "sbs": eyesHorizontal, "tb": eyesVertical}
	angle := func(name string, low, high float64) float32 { return float32(o.Float(name, 0, low, high)) }
	side := func(name, prefix string, usual int, field string) sphereSide {
		return sphereSide{
			projection: &projections[o.NamedInt(name, usual, 0, len(projections)-1, names)],
			fieldX:     angle(field+"h_fov", 0, 360), fieldY: angle(field+"v_fov", 0, 360),
			margin: angle(prefix+"_pad", 0, .1), pixels: o.Int("f"+prefix+"_pad", 0, 0, 100),
		}
	}
	s := &sphereConverter{
		FormatFilter: pixels.NewFormatFilter(c, blurFormats),
		input:        side("input", "in", 0, "i"), output: side("output", "out", 1, ""),
		inputStereo: o.NamedInt("in_stereo", 0, 0, 2, stereo), outputStereo: o.NamedInt("out_stereo", 0, 0, 2, stereo),
		inputTurned: o.Bool("in_trans", false), outputTurned: o.Bool("out_trans", false),
		inputFlipX: o.Bool("ih_flip", false), inputFlipY: o.Bool("iv_flip", false),
		width: o.Int("w", 0, 0, math.MaxInt16), height: o.Int("h", 0, 0, math.MaxInt16),
		inputDiagonal: angle("id_fov", 0, 360), outputDiagonal: angle("d_fov", 0, 360),
		offsetX: angle("h_offset", -1, 1), offsetY: angle("v_offset", -1, 1), showMask: o.Bool("alpha_mask", false),
		interpolation: &sphereInterpolations[o.NamedInt("interp", 1, 0, len(sphereInterpolations)-1, map[string]int{
			"near": 0, "nearest": 0, "line": 1, "linear": 1, "lagrange9": 2, "cube": 3, "cubic": 3, "lanc": 4, "lanczos": 4,
			"sp16": 5, "spline16": 5, "gauss": 6, "gaussian": 6, "mitchell": 7,
		})],
	}
	o.Int("reset_rot", 0, -1, 1) // This option has an effect only for commands.
	if s.showMask {
		var alpha []string
		for _, name := range strings.Fields(s.Formats) {
			if strings.HasPrefix(name, "yuva") || strings.HasPrefix(name, "gbrap") {
				alpha = append(alpha, name)
			}
		}
		s.Formats = strings.Join(alpha, " ")
	}
	for i, name := range []string{"h_flip", "v_flip", "d_flip"} {
		s.mirror[i] = 1
		if o.Bool(name, false) {
			s.mirror[i] = -1
		}
	}
	s.setRotation(o.String("rorder", "ypr"), [3]float32{angle("yaw", -180, 180), angle("pitch", -180, 180), angle("roll", -180, 180)})

	var err error
	for _, side := range []struct {
		*sphereSide
		prefix string
	}{{&s.input, "in"}, {&s.output, "out"}} {
		order, rotations := o.String(side.prefix+"_forder", "rludfb"), o.String(side.prefix+"_frot", "000000")
		if side.columns > 0 {
			if side.cube, err = parseCubeLayout(order, rotations); err != nil {
				return nil, err
			}
		}
	}
	if s.input.fromSphere == nil {
		return nil, errors.New("this projection is not possible for the input")
	}
	return s, nil
}

// quaternion describes a rotation in space.
type quaternion [4]float32

// times returns the product of two quaternions, which is the first rotation after the second one.
//
// Parameters:
//   - b: the second quaternion.
func (a quaternion) times(b quaternion) quaternion {
	return quaternion{
		float32(a[0]*b[0]) - float32(a[1]*b[1]) - float32(a[2]*b[2]) - float32(a[3]*b[3]),
		float32(a[1]*b[0]) + float32(a[0]*b[1]) + float32(a[2]*b[3]) - float32(a[3]*b[2]),
		float32(a[2]*b[0]) + float32(a[0]*b[2]) + float32(a[3]*b[1]) - float32(a[1]*b[3]),
		float32(a[3]*b[0]) + float32(a[0]*b[3]) + float32(a[1]*b[2]) - float32(a[2]*b[1]),
	}
}

// setRotation calculates the rotation.
//
// Parameters:
//   - order: the letters y, p and r for the angles in the order of the rotations.
//   - angles: the angles yaw, pitch and roll in degrees.
func (s *sphereConverter) setRotation(order string, angles [3]float32) {
	axes := [3]int{0, 1, 2}
	if len(order) < 3 || strings.Trim(order[:3], "yprYPR") != "" {
		s.Context.Log("The option rorder must have three of the letters y, p and r. The filter uses the usual order.")
	} else {
		for i := range axes {
			axes[i] = strings.IndexByte("ypr", order[i]|0x20)
		}
	}
	positions := [3]int{2, 1, 3} // The part of the quaternion for each axis.
	total := quaternion{1}
	for _, axis := range axes {
		half := float32(float32(float64(float64(angles[axis])*math.Pi)/180) * .5)
		turn := quaternion{libm.Cos32(half)}
		turn[positions[axis]] = libm.Sin32(half)
		total = total.times(turn)
	}
	s.rotation = [2]quaternion{total, {total[0], -total[1], -total[2], -total[3]}}
}

// turn changes the direction as the options specify.
//
// Parameters:
//   - v: the direction.
func (s *sphereConverter) turn(v vector) vector {
	if sum := v[0] + v[1] + v[2]; sum-sum != 0 { // Infinity, or not a number.
		v = vector{0, 0, 1}
	}
	v[0] += s.offsetX
	v[1] += s.offsetY
	v = v.normalize()
	q := s.rotation[0].times(quaternion{0, v[0], v[1], v[2]}).times(s.rotation[1])
	v = vector{q[1], q[2], q[3]}.normalize()
	return vector{float32(v[0] * s.mirror[0]), float32(v[1] * s.mirror[1]), float32(v[2] * s.mirror[2])}
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *sphereConverter) ConfigureOutput(out *avfilter.Link) error {
	in := s.Context.Inputs[0]
	width, height := in.Width, in.Height
	switch s.inputStereo {
	case eyesHorizontal:
		width /= 2
		s.inputOffset = [2]int{width, 0}
	case eyesVertical:
		height /= 2
		s.inputOffset = [2]int{0, height}
	}
	s.input.setFields(s.inputDiagonal, float32(width), float32(height))
	if err := checkPlane(&s.input, out, width, height, s.inputTurned); err != nil {
		return fmt.Errorf("input: %w", err)
	}
	inputWidth, inputHeight := width, height
	width, height, err := s.outputSize(s.input.horizontal.toWhole(float32(width)), s.input.vertical.toWhole(float32(height)))
	if err != nil {
		return err
	}
	s.output.setFields(s.outputDiagonal, float32(width), float32(height))
	if err := checkPlane(&s.output, out, width, height, s.outputTurned); err != nil {
		return fmt.Errorf("output: %w", err)
	}
	s.outputWidth, s.outputHeight = width, height
	out.Width, out.Height = width, height
	switch s.outputStereo {
	case eyesHorizontal:
		out.Width *= 2
		s.outputOffset = [2]int{width, 0}
	case eyesVertical:
		out.Height *= 2
		s.outputOffset = [2]int{0, height}
	}
	d := out.PixelFormat.Descriptor()
	s.maps, s.mask = nil, nil
	for plane := range 2 {
		if plane == 1 && d.ChromaShiftX == 0 && d.ChromaShiftY == 0 {
			break
		}
		s.maps = append(s.maps, s.makeMap(d.PlaneWidth(plane, inputWidth), d.PlaneHeight(plane, inputHeight), d.PlaneWidth(plane, width), d.PlaneHeight(plane, height)))
	}
	return nil
}

// outputSize returns the size of the output for one eye.
//
// Parameters:
//   - width, height: the size of an equirectangular picture with the resolution of the input.
func (s *sphereConverter) outputSize(width, height float32) (int, int, error) {
	const limit = math.MaxInt16
	flat := s.output.projection == &projections[flatProjection] && s.outputDiagonal == 0 && s.output.fieldX > 0 && s.output.fieldY > 0
	tangent := functionOf(libm.Tan32, 360, 360)
	w, h := float32(s.width), float32(s.height)
	switch {
	case s.width > 0 && s.height > 0:
	case flat && s.width > 0:
		h = float32(w / tangent(s.output.fieldX) * tangent(s.output.fieldY))
	case flat && s.height > 0:
		w = float32(h / tangent(s.output.fieldY) * tangent(s.output.fieldX))
	case s.width > 0 || s.height > 0:
		return 0, 0, errors.New("the options w and h must have a value")
	default:
		w, h = s.output.horizontal.fromWhole(width), s.output.vertical.fromWhole(height)
		if s.inputTurned != s.outputTurned {
			w, h = h, w
		}
	}
	if !(w >= 1 && w <= limit && h >= 1 && h <= limit) {
		return 0, 0, fmt.Errorf("the size %gx%g of the output is not possible", w, h)
	}
	return int(math.RoundToEven(float64(w))), int(math.RoundToEven(float64(h))), nil
}

// checkPlane returns an error if a projection is not possible for a size.
//
// Parameters:
//   - side: the projection.
//   - link: the link with the pixel format.
//   - width, height: the size of the picture.
//   - turned: true if the rows of the picture are the columns of the projection.
func checkPlane(side *sphereSide, link *avfilter.Link, width, height int, turned bool) error {
	d := link.PixelFormat.Descriptor()
	planeWidth, planeHeight := d.PlaneWidth(1, width), d.PlaneHeight(1, height)
	if turned {
		planeWidth, planeHeight = planeHeight, planeWidth
	}
	if planeWidth < max(side.minWidth, 1) || planeHeight < max(side.minHeight, 1) || max(width, height) > math.MaxInt16 {
		return fmt.Errorf("the size %dx%d is not possible for the projection %s", width, height, strings.Fields(side.names)[0])
	}
	return nil
}

// pixelMap has the pixels of the input and their factors for each pixel of the output. Usually, the pixels are a square of the input
// plane, and the map has only the position of its first pixel. This makes the map much smaller, which is important for the speed.
// The map has a list of pixels for the other positions, for example near the borders.
type pixelMap struct {
	size      int     // The width of the square.
	stride    int     // The distance between two rows, for which the positions are correct.
	positions []int32 // The first pixel of each square, or a negative number for a list. The number -1 is the first list.
	lists     []int32 // The positions of the pixels in the lists.
	factors   []int16 // The factors, multiplied by 16384. If the squares have only one pixel, there are no factors.
}

// add adds the pixels for one position.
//
// Parameters:
//   - pixels: the positions in the input plane.
func (m *pixelMap) add(pixels []int32) {
	for i, position := range pixels {
		if position != pixels[0]+int32(i/m.size*m.stride+i%m.size) {
			m.lists = append(m.lists, pixels...)
			m.positions = append(m.positions, -int32(len(m.lists)/len(pixels)))
			return
		}
	}
	m.positions = append(m.positions, pixels[0])
}

// setStride calculates the positions for a different distance between two rows.
//
// Parameters:
//   - stride: the distance.
func (m *pixelMap) setStride(stride int) {
	if stride == m.stride {
		return
	}
	for _, list := range [][]int32{m.positions, m.lists} {
		for i, position := range list {
			if position >= 0 {
				list[i] = int32(int(position)/m.stride*stride + int(position)%m.stride)
			}
		}
	}
	m.stride = stride
}

// makeMap calculates the map for a plane. The map for the first plane also sets the mask.
//
// Parameters:
//   - inputWidth, inputHeight: the size of the input plane.
//   - width, height: the size of the output plane.
func (s *sphereConverter) makeMap(inputWidth, inputHeight, width, height int) *pixelMap {
	size := s.interpolation.size
	m := &pixelMap{size: size, stride: inputWidth, positions: make([]int32, 0, width*height)}
	if size > 1 {
		m.factors = make([]int16, 0, width*height*size*size)
	}
	first := s.maps == nil && s.showMask
	viewWidth, viewHeight, sourceWidth, sourceHeight := width, height, inputWidth, inputHeight
	if s.outputTurned {
		viewWidth, viewHeight = height, width
	}
	if s.inputTurned {
		sourceWidth, sourceHeight = inputHeight, inputWidth
	}
	for y := range height {
		for x := range width {
			column, row := x, y
			if s.outputTurned {
				column, row = y, x
			}
			v, exists := s.output.toSphere(&s.output, column, row, viewWidth, viewHeight)
			p := s.input.fromSphere(&s.input, s.turn(v), sourceWidth, sourceHeight)
			if first {
				s.mask = append(s.mask, exists && p.visible)
			}
			s.addPixels(m, p, sourceWidth, sourceHeight)
		}
	}
	return m
}

// addPixels adds the pixels and the factors for one position to a map.
//
// Parameters:
//   - m: the map.
//   - p: the position.
//   - width, height: the size of the input plane as the projection sees it.
func (s *sphereConverter) addPixels(m *pixelMap, p planePosition, width, height int) {
	left, top := floor(p.x), floor(p.y)
	restX, restY := p.x-left, p.y-top
	column, row, size := int(left)+s.interpolation.first, int(top)+s.interpolation.first, s.interpolation.size
	if size == 1 {
		column += int(math.RoundToEven(float64(restX)))
		row += int(math.RoundToEven(float64(restY)))
	}
	var pixels [16]int32
	for y := range size {
		for x := range size {
			i, j := 0, 0
			if !p.empty {
				i, j = s.input.pixel(&p, column+x, row+y, width, height)
			}
			columns, rows := width, height
			if s.inputTurned {
				i, j, columns, rows = j, i, height, width
			}
			if s.inputFlipX {
				i = columns - 1 - i
			}
			if s.inputFlipY {
				j = rows - 1 - j
			}
			pixels[y*size+x] = int32(j*m.stride + i)
		}
	}
	m.add(pixels[:size*size])
	if size == 1 {
		return
	}
	var factorsX, factorsY [4]float32
	s.interpolation.factors(&factorsX, restX)
	s.interpolation.factors(&factorsY, restY)
	for _, b := range factorsY[:size] {
		for _, a := range factorsX[:size] {
			m.factors = append(m.factors, int16(int(math.RoundToEven(float64(float32(float32(a*b)*16385))))))
		}
	}
}

// pixel returns the pixel for a position that can be outside its area.
//
// Parameters:
//   - p: the position that needs the pixel.
//   - x, y: the position in the area.
//   - width, height: the size of the plane.
func (s *sphereSide) pixel(p *planePosition, x, y, width, height int) (int, int) {
	a := &p.area
	outsideX, outsideY := x < 0 || x >= a.width, y < 0 || y >= a.height
	if !outsideX && !outsideY {
		return a.left + x, a.top + y
	}
	switch p.outside {
	case nearestInside:
		return a.left + min(max(x, 0), a.width-1), a.top + min(max(y, 0), a.height-1)
	case mirroredInside, oppositeInside:
		switch {
		case !outsideY:
			x = wrapIndex(x, width)
		case p.outside == mirroredInside:
			x = min(max(width-1-x, 0), width-1)
		default:
			x = wrapIndex(x+width/2, width)
		}
		if y < 0 {
			y = -y
		} else if y >= height {
			y = 2*height - 1 - y
		}
		return x, min(max(y, 0), height-1)
	}
	return s.otherFace(cubeSide(p.outside-otherFaceInside), p.area, x, y, width, height)
}

// wrapIndex returns the positive remainder of a division.
//
// Parameters:
//   - x: the dividend.
//   - size: the divisor.
func wrapIndex(x, size int) int {
	if x %= size; x < 0 {
		x += size
	}
	return x
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *sphereConverter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			convertSphere[uint16](s, out, frame)
		} else {
			convertSphere[uint8](s, out, frame)
		}
	})
}

// convertSphere makes a picture.
//
// Parameters:
//   - s: the filter.
//   - out: receives the picture.
//   - in: the input.
func convertSphere[T uint8 | uint16](s *sphereConverter, out, in *avutil.Frame) {
	d := in.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	bytes := (depth + 7) / 8
	for plane := range d.Planes() {
		m := s.maps[0]
		if plane == 1 || plane == 2 {
			m = s.maps[len(s.maps)-1]
		}
		stride, outStride := in.Linesize[plane]/bytes, out.Linesize[plane]/bytes
		m.setStride(stride)
		width, height := d.PlaneWidth(plane, s.outputWidth), d.PlaneHeight(plane, s.outputHeight)
		for eye := range min(s.outputStereo, 1) + 1 {
			src, dst := avutil.View[T](in.Data[plane]), avutil.View[T](out.Data[plane])
			if eye == 1 {
				src, dst = src[secondEye(d, plane, s.inputOffset, in, stride):], dst[secondEye(d, plane, s.outputOffset, out, outStride):]
			}
			for y := range height {
				row := dst[y*outStride:][:width]
				if s.mask != nil && plane == 3 {
					for x, visible := range s.mask[y*width:][:width] {
						row[x] = 0
						if visible {
							row[x] = T(int(1)<<depth - 1)
						}
					}
					continue
				}
				if m.size == 1 {
					for x, position := range m.positions[y*width:][:width] {
						row[x] = src[position]
					}
				} else {
					sphereRow(row, src, m, y*width)
				}
			}
		}
	}
}

// secondEye returns the position of the first pixel for the second eye in a plane.
//
// Parameters:
//   - d: the pixel format.
//   - plane: the plane.
//   - offset: the position in the picture. One of the two numbers is 0.
//   - frame: the frame.
//   - stride: the distance between two rows.
func secondEye(d *avutil.PixelDescriptor, plane int, offset [2]int, frame *avutil.Frame, stride int) int {
	x, y := d.PlaneWidth(plane, offset[0]), d.PlaneHeight(plane, offset[1])
	// If the size is odd, the pictures of a small plane have a common column or row.
	return min(y, d.PlaneHeight(plane, frame.Height)-y)*stride + min(x, d.PlaneWidth(plane, frame.Width)-x)
}

// sphereRow calculates a row.
//
// Parameters:
//   - dst: receives the row.
//   - src: the input plane.
//   - m: the map.
//   - start: the position of the first pixel in the map.
func sphereRow[T uint8 | uint16](dst, src []T, m *pixelMap, start int) {
	count, limit := m.size*m.size, int32(^T(0))
	positions, factors := m.positions[start:][:len(dst)], m.factors[start*count:][:len(dst)*count]
	for x, position := range positions {
		sum, factors := int32(0), factors[x*count:][:count]
		if position < 0 {
			for i, position := range m.lists[int(-1-position)*count:][:count] {
				sum += int32(factors[i]) * int32(src[position])
			}
		} else {
			square := src[position:]
			switch m.size {
			case 2:
				a, b, f := (*[2]T)(square), (*[2]T)(square[m.stride:]), (*[4]int16)(factors)
				sum = int32(a[0])*int32(f[0]) + int32(a[1])*int32(f[1]) + int32(b[0])*int32(f[2]) + int32(b[1])*int32(f[3])
			case 3:
				for y := range 3 {
					a, f := (*[3]T)(square[y*m.stride:]), (*[3]int16)(factors[y*3:])
					sum += int32(a[0])*int32(f[0]) + int32(a[1])*int32(f[1]) + int32(a[2])*int32(f[2])
				}
			case 4:
				for y := range 4 {
					a, f := (*[4]T)(square[y*m.stride:]), (*[4]int16)(factors[y*4:])
					sum += int32(a[0])*int32(f[0]) + int32(a[1])*int32(f[1]) + int32(a[2])*int32(f[2]) + int32(a[3])*int32(f[3])
				}
			}
		}
		dst[x] = T(min(max(sum>>14, 0), limit))
	}
}
