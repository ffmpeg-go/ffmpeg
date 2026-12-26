// a filter that changes the format of stereoscopic video
// Copyright (c) 2010 Gordon Schmidt <gordon.schmidt <at> s2000.tu-chemnitz.de>
// Copyright (c) 2013-2015 Paul B Mahol
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_stereo3d.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// stereoKind is the method that puts the pictures for the two eyes in one video.
type stereoKind int

const (
	stereoColors       stereoKind = iota // The red, green and blue components come from different eyes.
	stereoMono                           // Only one eye.
	stereoRows                           // The rows alternate.
	stereoBeside                         // One picture is at the side of the other one.
	stereoBesideHalf                     // The same, with half of the width for each picture.
	stereoStacked                        // One picture is above the other one.
	stereoStackedHalf                    // The same, with half of the height for each picture.
	stereoFrames                         // The frames alternate.
	stereoCheckerboard                   // The pixels alternate in the rows and in the columns.
	stereoColumns                        // The columns alternate.
	stereoHDMI                           // The same as stereoStacked, with an empty area between the pictures.
)

// stereoLayout is a kind and the order of the two eyes.
type stereoLayout struct {
	kind   stereoKind
	right  bool // The right eye is the first one, or the only one.
	colors int  // The index in [stereoMatrices].
}

// stereoInputs are the formats for the option in. The numbers are the same as in FFmpeg.
var stereoInputs = map[string]int{
	"irl": 16, "irr": 17, "sbsl": 18, "sbsr": 19, "sbs2l": 20, "sbs2r": 21, "abl": 22, "tbl": 22, "abr": 23, "tbr": 23,
	"ab2l": 24, "tb2l": 24, "ab2r": 25, "tb2r": 25, "al": 26, "ar": 27, "icl": 30, "icr": 31,
}

// stereoOutputs are the additional formats for the option out.
var stereoOutputs = map[string]int{
	"arcg": 0, "arch": 1, "arcc": 2, "arcd": 3, "agmg": 4, "agmh": 5, "agmc": 6, "agmd": 7, "aybg": 8, "aybh": 9, "aybc": 10, "aybd": 11,
	"arbg": 12, "argg": 13, "ml": 14, "mr": 15, "chl": 28, "chr": 29, "hdmi": 32,
}

// newStereoLayout returns the layout for a number.
//
// Parameters:
//   - number: a number from [stereoInputs] or [stereoOutputs].
func newStereoLayout(number int) stereoLayout {
	const firstMono = 14
	if number < firstMono {
		return stereoLayout{colors: number}
	}
	return stereoLayout{kind: stereoMono + stereoKind(number-firstMono)/2, right: number&1 != 0}
}

// The factors for a component of the output: red, green and blue of the left eye, and then of the right eye.
type stereoFactors [6]int32

var (
	leftGray  = stereoFactors{19595, 38470, 7471}
	rightGray = stereoFactors{3: 19595, 4: 38470, 5: 7471}
)

// oneStereoColor returns the factors that copy one component.
//
// Parameters:
//   - component: the index of the component.
func oneStereoColor(component int) (f stereoFactors) {
	f[component] = 65536
	return f
}

// stereoMatrices has the factors for the red, the green and the blue component of the output.
var stereoMatrices = [][3]stereoFactors{
	{leftGray, rightGray, rightGray},
	{leftGray, oneStereoColor(4), oneStereoColor(5)},
	{oneStereoColor(0), oneStereoColor(4), oneStereoColor(5)},
	{{29884, 32768, 11534, -2818, -5767, -131}, {-2621, -2490, -1049, 24773, 48103, -1180}, {-983, -1376, -328, -4719, -7406, 80347}},
	{rightGray, leftGray, rightGray},
	{oneStereoColor(3), leftGray, oneStereoColor(5)},
	{oneStereoColor(3), oneStereoColor(1), oneStereoColor(5)},
	{{-4063, -10354, -2556, 34669, 46203, 1573}, {18612, 43778, 9372, -1049, -983, -4260}, {-983, -1769, 1376, 590, 4915, 61407}},
	{rightGray, rightGray, leftGray},
	{oneStereoColor(3), oneStereoColor(4), leftGray},
	{oneStereoColor(3), oneStereoColor(4), oneStereoColor(2)},
	{{69599, -13435, 19595, -1048, -8061, -1114}, {-1704, 59507, 4456, 393, 4063, -1114}, {-2490, -11338, 1442, 6160, 12124, 59703}},
	{leftGray, {}, rightGray},
	{leftGray, rightGray, {}},
}

func init() {
	outputs := map[string]int{}
	for _, names := range []map[string]int{stereoInputs, stereoOutputs} {
		for name, number := range names {
			outputs[name] = number
		}
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "stereo3d", Description: "Convert video stereoscopic 3D view.", Options: []string{"in", "out"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &stereoConverter{
				in: newStereoLayout(o.NamedInt("in", 18, 16, 32, stereoInputs)), out: newStereoLayout(o.NamedInt("out", 3, 0, 32, outputs)),
			}
			formats := "rgb24 bgr24 "
			if s.out.kind != stereoColors {
				formats += "rgb48be bgr48be rgb48 bgr48 rgba64be bgra64be rgba64 bgra64 rgba bgra argb abgr rgb0 bgr0 0rgb 0bgr gbrp " +
					"gbrp9be gbrp9 gbrp10be gbrp10 gbrp12be gbrp12 gbrp14be gbrp14 gbrp16be gbrp16 " +
					"yuv410p yuv411p yuv420p yuva420p yuv422p yuva422p yuv440p yuv444p yuva444p yuvj411p yuvj420p yuvj422p yuvj440p yuvj444p " +
					"yuv420p9 yuva420p9 yuv420p9be yuva420p9be yuv422p9 yuva422p9 yuv422p9be yuva422p9be yuv444p9 yuva444p9 yuv444p9be yuva444p9be " +
					"yuv420p10 yuva420p10 yuv420p10be yuva420p10be yuv422p10 yuva422p10 yuv422p10be yuva422p10be yuv444p10 yuva444p10 yuv444p10be " +
					"yuva444p10be yuv420p12be yuv420p12 yuv422p12be yuv422p12 yuv444p12be yuv444p12 yuv420p14be yuv420p14 yuv422p14be yuv422p14 " +
					"yuv444p14be yuv444p14 yuv420p16 yuva420p16 yuv420p16be yuva420p16be yuv422p16 yuva422p16 yuv422p16be yuva422p16be yuv444p16 " +
					"yuva444p16 yuv444p16be yuva444p16be"
			}
			s.FormatFilter = pixels.NewFormatFilter(c, formats)
			return s, nil
		},
	})
}

// eyeView tells where the pixels for one eye are in a picture.
type eyeView struct {
	left, top int // The position in the picture in pixels.
	first     int // The number of rows before the first one, for each plane.
	column    int // The number of pixels before the first one, for each plane.
	rows      int // The distance between the rows. The value 0 has the same effect as 1.
	columns   int // The distance between the pixels. The value 0 has the same effect as 1.
}

// eyeViews has the views of the left and the right eye.
type eyeViews [2]eyeView

// stereoConverter changes the positions of the pictures for the two eyes.
type stereoConverter struct {
	pixels.FormatFilter
	in, out       stereoLayout
	width, height int // The size of the picture for one eye.
	gap           int // The number of rows between the two pictures.
	aspect        avutil.Rational
	input, output eyeViews
	held          *avutil.Frame    // The last frame, if the frames alternate in the input or in the output.
	factors       [3]stereoFactors // The factors for the bytes of a pixel, if the output has [stereoColors].
}

// views returns the positions of the pictures in a layout.
//
// Parameters:
//   - layout: the layout.
func (s *stereoConverter) views(layout stereoLayout) (v eyeViews) {
	second := eyeView{}
	switch layout.kind {
	case stereoBeside, stereoBesideHalf:
		second.left = s.width
	case stereoStacked, stereoStackedHalf:
		second.top = s.height
	case stereoHDMI:
		second.top = s.height + s.gap
	case stereoRows:
		v[0].rows, second.rows, second.first = 2, 2, 1
	case stereoColumns:
		v[0].columns, second.columns, second.column = 2, 2, 1
	}
	v[1] = second
	if layout.right {
		v[0], v[1] = v[1], v[0]
	}
	return v
}

// unchanged tells if the output has the same pixels as the input. FFmpeg does not change icl to icr.
func (s *stereoConverter) unchanged() bool {
	return s.in == s.out || s.in.kind == stereoColumns && s.out.kind == stereoColumns && s.out.right
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *stereoConverter) ConfigureOutput(out *avfilter.Link) error {
	in := s.Context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	s.width, s.height, s.aspect = in.Width, in.Height, in.SampleAspect
	rate, timeBase := in.FrameRate, in.TimeBase
	switch s.in.kind {
	case stereoBeside, stereoBesideHalf, stereoColumns:
		if in.Width&1 != 0 {
			return errors.New("the width must be even")
		}
		s.width /= 2
	case stereoRows, stereoStacked, stereoStackedHalf:
		if in.Height&1 != 0 || d.PlaneHeight(1, in.Height)&1 != 0 {
			return errors.New("the height of each plane must be even")
		}
		if s.in.kind != stereoRows || s.out.kind != stereoCheckerboard {
			s.height /= 2
		}
	case stereoFrames:
		rate.Den *= 2
		timeBase.Num *= 2
	default:
		return errors.New("the input cannot have this format")
	}
	width, height := s.width, s.height
	switch s.out.kind {
	case stereoBeside, stereoBesideHalf, stereoCheckerboard, stereoColumns:
		width *= 2
	case stereoStacked, stereoStackedHalf, stereoRows:
		height *= 2
	case stereoHDMI:
		if height != 720 && height != 1080 {
			return errors.New("the height must be 720 or 1080")
		}
		s.gap = height / 24
		height = 2*height + s.gap
	case stereoFrames:
		rate.Num *= 2
		timeBase.Den *= 2
	case stereoColors:
		for i, factors := range stereoMatrices[s.out.colors] {
			s.factors[d.Component[i].Offset] = factors
		}
	}
	switch s.in.kind {
	case stereoBesideHalf:
		s.aspect.Num *= 2
	case stereoStackedHalf:
		s.aspect.Den *= 2
	}
	switch s.out.kind {
	case stereoBesideHalf:
		s.aspect.Den *= 2
	case stereoStackedHalf:
		s.aspect.Num *= 2
	}
	out.Width, out.Height, out.FrameRate, out.TimeBase, out.SampleAspect = width, height, rate, timeBase, s.aspect

	// Some combinations have the wrong order of the eyes in FFmpeg. The port must have the same result.
	source, target := s.in, s.out
	switch s.in.kind {
	case stereoColumns:
		switch s.out.kind {
		case stereoColors, stereoMono, stereoCheckerboard, stereoColumns:
		case stereoFrames:
			target.right = false
		default:
			source.right = false
		}
	case stereoRows:
		if s.out.kind == stereoMono {
			source.right = false
		}
	}
	s.out.right = target.right
	s.input, s.output = s.views(source), s.views(target)
	return nil
}

// Close implements [avfilter.Closer].
func (s *stereoConverter) Close() {
	if s.held != nil {
		s.held.Release()
		s.held = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *stereoConverter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	link := s.Context.Outputs[0]
	if s.unchanged() {
		return link.Push(frame)
	}
	if s.in.kind != stereoFrames && s.out.kind != stereoFrames {
		if s.out.kind == stereoMono {
			return s.send(frame, s.out.right, frame.PTS)
		}
		return s.combine(frame, frame, frame)
	}
	if s.held == nil {
		s.held = frame
		return nil
	}
	held := s.held
	if s.in.kind != stereoFrames {
		s.held = frame
		return s.separate(held, frame)
	}
	s.held = nil
	left, right := held, frame
	if s.in.right {
		left, right = frame, held
	}
	switch s.out.kind {
	case stereoFrames:
		held.PTS, frame.PTS = frame.PTS, held.PTS
		if err := link.Push(frame); err != nil {
			held.Release()
			return err
		}
		return link.Push(held)
	case stereoMono:
		if s.out.right {
			left, right = right, left
		}
		right.Release()
		left.PTS /= 2
		return link.Push(left)
	}
	frame.PTS = held.PTS / 2
	defer held.Release()
	return s.combine(frame, left, right)
}

// separate sends the pictures for the two eyes in two frames.
//
// Parameters:
//   - held: the frame. The function releases it.
//   - next: the frame after it.
func (s *stereoConverter) separate(held, next *avutil.Frame) error {
	source := held
	if s.in.kind == stereoColumns {
		// FFmpeg uses the wrong frame here.
		source = next.Share()
		source.PTS = held.PTS
		held.Release()
	}
	first, second := 2*source.PTS, source.PTS+next.PTS
	if err := s.send(source.Share(), s.out.right, first); err != nil {
		source.Release()
		return err
	}
	return s.send(source, !s.out.right, second)
}

// send sends the picture for one eye.
//
// Parameters:
//   - frame: the frame with the two pictures. The function releases it.
//   - right: selects the right eye.
//   - pts: the time of the output.
func (s *stereoConverter) send(frame *avutil.Frame, right bool, pts int64) error {
	view := s.input[0]
	if right {
		view = s.input[1]
	}
	out := frame
	if view.columns == 0 {
		for p := range frame.PixelFormat.Descriptor().Planes() {
			area := newEyePlane(frame, view, p)
			frame.Data[p], frame.Linesize[p] = area.data, area.stride
		}
		frame.Width, frame.Height = s.width, s.height
	} else {
		defer frame.Release()
		var err error
		if out, err = s.Context.Outputs[0].NewVideoFrame(); err != nil {
			return err
		}
		out.CopyProperties(frame)
		s.copy(out, eyeView{}, frame, view)
	}
	out.PTS, out.SampleAspect = pts, s.aspect
	return s.Context.Outputs[0].Push(out)
}

// combine sends a frame with the pictures for the two eyes.
//
// Parameters:
//   - frame: supplies the properties of the output. The function releases it.
//   - left, right: the frames with the pictures. They can be the same frame.
func (s *stereoConverter) combine(frame, left, right *avutil.Frame) error {
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		out.SampleAspect = s.aspect
		if s.out.kind == stereoColors {
			s.mix(out, left, right)
			return
		}
		for eye, src := range []*avutil.Frame{left, right} {
			if s.out.kind != stereoCheckerboard {
				s.copy(out, s.output[eye], src, s.input[eye])
				continue
			}
			first := eye
			if s.out.right {
				first ^= 1
			}
			for row := range 2 {
				from := s.input[eye]
				if from.rows == 0 {
					from.first, from.rows = row, 2 // Each second row starts with the other eye.
				}
				s.copyRows(out, eyeView{first: row, rows: 2, column: first ^ row, columns: 2}, src, from, 2)
			}
		}
		if s.gap > 0 {
			s.clearGap(out)
		}
	})
}

// clearGap clears the rows between the two pictures.
//
// Parameters:
//   - out: the picture.
func (s *stereoConverter) clearGap(out *avutil.Frame) {
	d := out.PixelFormat.Descriptor()
	for p, plane := range pixels.PlaneRows(out) {
		shift := 0
		if p == 1 || p == 2 {
			shift = d.ChromaShiftY
		}
		for y := s.height >> shift; y < (s.height+s.gap)>>shift; y++ {
			clear(plane.Row(y))
		}
	}
}

// eyePlane is the part of a plane that has the picture for one eye.
type eyePlane struct {
	data   []byte // The bytes from the first pixel.
	width  int    // The number of bytes from the first pixel to the end of the row.
	stride int    // The distance between two rows.
	size   int    // The number of bytes in a pixel.
	step   int    // The distance between two pixels in bytes.
}

// newEyePlane finds the pixels.
//
// Parameters:
//   - frame: the frame.
//   - view: the position of the picture.
//   - plane: the index of the plane.
func newEyePlane(frame *avutil.Frame, view eyeView, plane int) eyePlane {
	d := frame.PixelFormat.Descriptor()
	shiftX, shiftY := 0, 0
	if plane == 1 || plane == 2 {
		shiftX, shiftY = d.ChromaShiftX, d.ChromaShiftY
	}
	stride, size := frame.Linesize[plane], d.PixelSteps()[plane]
	left := (view.left*size+1<<shiftX-1)>>shiftX + view.column*size
	top := (view.top+1<<shiftY-1)>>shiftY + view.first
	widths, _ := avutil.ImageLinesizes(frame.PixelFormat, frame.Width)
	return eyePlane{
		data: frame.Data[plane][top*stride+left:], width: widths[plane] - left, stride: stride * max(view.rows, 1), size: size,
		step: size * max(view.columns, 1),
	}
}

// row returns the bytes from the first pixel of a row to the end of the row.
//
// Parameters:
//   - y: the index of the row.
func (e *eyePlane) row(y int) []byte { return e.data[y*e.stride:][:e.width] }

// copy copies the picture for one eye.
//
// Parameters:
//   - out, to: the output and the position of the picture in it.
//   - in, from: the input and the position of the picture in it.
func (s *stereoConverter) copy(out *avutil.Frame, to eyeView, in *avutil.Frame, from eyeView) {
	s.copyRows(out, to, in, from, 1)
}

// copyRows copies a part of the rows of a picture. Refer to [stereoConverter.copy].
//
// Parameters:
//   - divisor: the number of parts. The views must select the rows of the part.
func (s *stereoConverter) copyRows(out *avutil.Frame, to eyeView, in *avutil.Frame, from eyeView, divisor int) {
	d := in.PixelFormat.Descriptor()
	widths, _ := avutil.ImageLinesizes(in.PixelFormat, s.width)
	for p := range d.Planes() {
		dst, src := newEyePlane(out, to, p), newEyePlane(in, from, p)
		height := d.PlaneHeight(p, s.height)
		for y := range (height - to.first*(divisor-1) + divisor - 1) / divisor {
			copyPixels(dst.row(y), src.row(y), dst.step, src.step, dst.size, widths[p])
		}
	}
}

// copyPixels copies the pixels of a row. If the source is too short, the last pixel fills the remaining part.
//
// Parameters:
//   - dst, src: the bytes from the first pixel to the end of the row.
//   - dstStep, srcStep: the distances between two pixels in bytes.
//   - size: the number of bytes in a pixel.
//   - width: the number of bytes in all pixels.
func copyPixels(dst, src []byte, dstStep, srcStep, size, width int) {
	count := min(width/size, (len(dst)-size+dstStep)/dstStep)
	safe := min(count, (len(src)-size+srcStep)/srcStep)
	switch {
	case dstStep == size && srcStep == size:
		copy(dst, src[:safe*size])
	case size == 1:
		copyUnits[[1]byte](dst, src, dstStep, srcStep, safe)
	case size == 2:
		copyUnits[[2]byte](dst, src, dstStep, srcStep, safe)
	case size == 3:
		copyUnits[[3]byte](dst, src, dstStep, srcStep, safe)
	case size == 4:
		copyUnits[[4]byte](dst, src, dstStep, srcStep, safe)
	case size == 6:
		copyUnits[[6]byte](dst, src, dstStep, srcStep, safe)
	default:
		copyUnits[[8]byte](dst, src, dstStep, srcStep, safe)
	}
	for ; safe > 0 && safe < count; safe++ {
		copy(dst[safe*dstStep:][:size], dst[(safe-1)*dstStep:])
	}
}

// copyUnits copies pixels with a constant size. Refer to [copyPixels].
//
// Parameters:
//   - count: the number of pixels. All of them must be in the two slices.
func copyUnits[T [1]byte | [2]byte | [3]byte | [4]byte | [6]byte | [8]byte](dst, src []byte, dstStep, srcStep, count int) {
	for i := range count {
		*(*T)(unsafe.Pointer(&dst[i*dstStep])) = *(*T)(unsafe.Pointer(&src[i*srcStep]))
	}
}

// mix calculates the colors of the output from the colors for the two eyes.
//
// Parameters:
//   - out: the output.
//   - left, right: the frames with the pictures.
func (s *stereoConverter) mix(out, left, right *avutil.Frame) {
	dst := pixels.PlaneRows(out)[0]
	first, second := newEyePlane(left, s.input[0], 0), newEyePlane(right, s.input[1], 0)
	factors := s.factors
	for y := range s.height {
		row, a, b := dst.Row(y), first.row(y), second.row(y)
		for x := range s.width {
			// As in FFmpeg, the factors for red are for the first byte also if this byte is blue.
			p, q, pixel := a[x*first.step:][:3], b[x*second.step:][:3], row[3*x:][:3]
			for i := range pixel {
				f := &factors[i]
				sum := int32(p[0])*f[0] + int32(p[1])*f[1] + int32(p[2])*f[2] + int32(q[0])*f[3] + int32(q[1])*f[4] + int32(q[2])*f[5]
				pixel[i] = pixels.ClipUint8(int(sum >> 16))
			}
		}
	}
}
