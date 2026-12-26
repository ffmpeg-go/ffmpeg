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

package swscale

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// newFrame allocates a video frame.
//
// Parameters:
//   - tb: the current test.
//   - f: the pixel format.
//   - width, height: the size.
func newFrame(tb testing.TB, f avutil.PixelFormat, width, height int) *avutil.Frame {
	tb.Helper()
	frame := &avutil.Frame{PixelFormat: f, Width: width, Height: height}
	if err := frame.AllocateImage(); err != nil {
		tb.Fatal(err)
	}
	return frame
}

// transfer copies between a frame and an image that has no padding.
//
// Parameters:
//   - frame: the frame.
//   - image: the image.
//   - load: true to change the frame, and false to change the image.
func transfer(frame *avutil.Frame, image []byte, load bool) {
	f := describe(frame.PixelFormat)
	sizes, _ := avutil.ImageLinesizes(f.PixelFormat, frame.Width)
	for i := range f.Planes() {
		_, shift := f.planeShifts(i)
		for y := range ceilShift(frame.Height, shift) {
			row := frame.Data[i][y*frame.Linesize[i]:][:sizes[i]]
			if load {
				copy(row, image)
			} else {
				copy(image, row)
			}
			image = image[sizes[i]:]
		}
	}
	if f.isPalette() {
		if load {
			copy(frame.Data[1], image[:1024])
		} else {
			copy(image, frame.Data[1][:1024])
		}
	}
}

// conversion is a test of one output.
type conversion struct {
	to            string
	width, height int
	options       string // The options of the filter scale, such as flags=bicubic.
}

// optionNames changes the options of the filter scale to the options of this package.
var optionNames = strings.NewReplacer("flags=", "sws_flags=", "in_h", "src_h", "in_v", "src_v", "out_h", "dst_h", "out_v", "dst_v")

// parseOptions reads the options of a [conversion]. It panics if they are not correct.
//
// Parameters:
//   - text: the options.
func parseOptions(text string) Options {
	values := map[string]string{}
	for option := range strings.SplitSeq(optionNames.Replace(text), ":") {
		name, value, _ := strings.Cut(option, "=")
		if !strings.Contains(name, "_color_matrix") && !strings.Contains(name, "_range") &&
			!strings.Contains(name, "_primaries") && !strings.Contains(name, "_transfer") && name != "interl" {
			values[name] = value
		}
	}
	set := avutil.NewOptions(values)
	options := ParseOptions(set)
	if set.Err() != nil {
		panic(set.Err())
	}
	return options
}

// setColors sets the properties of the frames that the options of a [conversion] give, as the filter scale does.
//
// Parameters:
//   - src, dst: the frames.
//   - text: the options.
func setColors(src, dst *avutil.Frame, text string) {
	spaces := map[string]avutil.ColorSpace{
		"bt709": avutil.SpaceBT709, "bt601": avutil.SpaceSMPTE170M, "smpte240m": avutil.SpaceSMPTE240M,
		"fcc": avutil.SpaceFCC, "bt2020": avutil.SpaceBT2020NCL,
	}
	ranges := map[string]avutil.ColorRange{"full": avutil.RangeFull, "limited": avutil.RangeLimited}
	for option := range strings.SplitSeq(text, ":") {
		switch name, value, _ := strings.Cut(option, "="); name {
		case "in_color_matrix":
			src.Color.Space = spaces[value]
		case "out_color_matrix":
			dst.Color.Space = spaces[value]
		case "in_range":
			src.Color.Range = ranges[value]
		case "out_range":
			dst.Color.Range = ranges[value]
		case "in_primaries", "out_primaries":
			frame := map[string]*avutil.Frame{"in_primaries": src, "out_primaries": dst}[name]
			for frame.Color.Primaries = 0; frame.Color.Primaries.String() != value && frame.Color.Primaries < 255; frame.Color.Primaries++ {
			}
		case "in_transfer", "out_transfer":
			frame := map[string]*avutil.Frame{"in_transfer": src, "out_transfer": dst}[name]
			for frame.Color.Transfer = 0; frame.Color.Transfer.String() != value && frame.Color.Transfer < 255; frame.Color.Transfer++ {
			}
		case "interl":
			src.Interlaced, dst.Interlaced = true, true
		}
	}
}

// makeSource makes a picture with the C program and returns the path of the file.
//
// Parameters:
//   - t: the current test.
//   - format: the pixel format.
//   - width, height: the size.
func makeSource(t *testing.T, format string, width, height int) string {
	path := filepath.Join(t.TempDir(), "source")
	if f, err := avutil.ParsePixelFormat(format); err == nil && inputOnly[f] {
		// The C program cannot write these formats.
		size, err := avutil.ImageSize(f, width, height)
		if err != nil {
			t.Fatal(err)
		}
		image := make([]byte, size)
		random := rand.New(rand.NewPCG(1, 2))
		for i := range image {
			image[i] = byte(random.Uint32())
		}
		if err := os.WriteFile(path, image, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	via := ""
	if strings.HasPrefix(format, "gbr") || strings.HasPrefix(format, "ya") {
		via = "format=rgba64le,"
	}
	reftest.FFmpeg(t, "-cpuflags", "0", "-f", "lavfi", "-i", fmt.Sprintf(
		"testsrc2=s=%dx%d,format=rgba,geq=r='r(X,Y)':g='g(X,Y)':b='b(X,Y)':a='128+127*sin(X/9+Y/7)',%sscale=flags=accurate_rnd+bitexact", width, height, via),
		"-frames:v", "1", "-pix_fmt", format, "-f", "rawvideo", path)
	return path
}

// compareAll converts a picture with this package and with the C program.
//
// Parameters:
//   - t: the current test.
//   - from: the pixel format of the source.
//   - width, height: the size of the source.
//   - conversions: the outputs.
func compareAll(t *testing.T, from string, width, height int, conversions []conversion) {
	t.Helper()
	if len(conversions) == 0 {
		return
	}
	path := makeSource(t, from, width, height)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sourceFormat, _ := avutil.ParsePixelFormat(from)
	src := newFrame(t, sourceFormat, width, height)
	transfer(src, data, true)

	args := []string{"-cpuflags", "0", "-filter_threads", "1", "-f", "rawvideo", "-pixel_format", from, "-video_size", fmt.Sprintf("%dx%d", width, height), "-i", path}
	dir := t.TempDir()
	for i, c := range conversions {
		args = append(args, "-map", "0", "-vf", fmt.Sprintf("scale=%d:%d:%s,format=%s", c.width, c.height, c.options, c.to),
			"-f", "rawvideo", filepath.Join(dir, fmt.Sprint(i)))
	}
	reftest.FFmpeg(t, args...)
	for i, c := range conversions {
		want, err := os.ReadFile(filepath.Join(dir, fmt.Sprint(i)))
		if err != nil {
			t.Fatal(err)
		}
		t.Run(fmt.Sprintf("%s/%s/%dx%d-%dx%d/%s", from, c.to, width, height, c.width, c.height, c.options), func(t *testing.T) {
			options := parseOptions(c.options)
			to, _ := avutil.ParsePixelFormat(c.to)
			dst := newFrame(t, to, c.width, c.height)
			src := *src
			if sourceFormat.Descriptor().ForcedFullRange() {
				dst.Color.Range = avutil.RangeFull // The filter scale keeps the range.
			}
			setColors(&src, dst, c.options)
			if err := New(options).Scale(dst, &src); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(want))
			transfer(dst, got, false)
			if from != c.to && strings.HasPrefix(from, "gbr") && strings.HasPrefix(c.to, "gbr") && width == c.width {
				// FFmpeg writes only a half of the last row for some formats.
				ignoreLastRow(to, c.width, c.height, got, want)
			}
			if strings.Contains(c.options, "intent=") {
				alignWords(got, want)
			}
			if !bytes.Equal(got, want) {
				t.Error(difference(to, c.width, c.height, got, want))
			}
		})
	}
}

// ignoreLastRow makes the last row of each plane equal in two images.
//
// Parameters: refer to [difference].
func ignoreLastRow(f avutil.PixelFormat, width, height int, got, want []byte) {
	sizes, _ := avutil.ImageLinesizes(f, width)
	at := 0
	for plane, size := range avutil.ImagePlaneSizes(f, height, sizes) {
		at += size
		copy(want[at-sizes[plane]:at], got[at-sizes[plane]:at])
	}
}

// difference describes the first difference between two images.
//
// Parameters:
//   - f: the pixel format.
//   - width, height: the size.
//   - got, want: the images.
func difference(f avutil.PixelFormat, width, height int, got, want []byte) string {
	sizes, _ := avutil.ImageLinesizes(f, width)
	planes := avutil.ImagePlaneSizes(f, height, sizes)
	count := 0
	for i := range got {
		if got[i] != want[i] {
			count++
		}
	}
	at := 0
	for plane, size := range planes {
		for i := range size {
			if got[at+i] != want[at+i] {
				return fmt.Sprintf("%d of %d bytes are different, first at plane %d, row %d, byte %d: got %d, want %d",
					count, len(got), plane, i/sizes[plane], i%sizes[plane], got[at+i:at+i+min(8, size-i)], want[at+i:at+i+min(8, size-i)])
			}
		}
		at += size
	}
	return "no difference"
}

// names returns the sorted names of formats.
//
// Parameters:
//   - sets: the sets of formats.
func names(sets ...map[avutil.PixelFormat]bool) []string {
	var list []string
	for _, set := range sets {
		for _, f := range slices.Sorted(maps.Keys(set)) {
			list = append(list, f.String())
		}
	}
	return list
}

// exact makes the C program use the same rounding on each machine.
const exact = "flags=bicubic+accurate_rnd+bitexact"

func TestOutputFormats(t *testing.T) {
	for _, from := range []string{"yuv420p", "yuva444p16le", "rgb24"} {
		var list []conversion
		for _, to := range names(bothWays, outputOnly) {
			list = append(list, conversion{to, 70, 40, exact})
		}
		compareAll(t, from, 96, 64, list)
	}
}

func TestInputFormats(t *testing.T) {
	for _, from := range names(bothWays, inputOnly) {
		compareAll(t, from, 96, 64, []conversion{
			{"yuv420p", 70, 40, exact}, {"rgba", 70, 40, exact}, {"yuva444p16le", 100, 80, exact},
		})
	}
}

// TestVerticalModes uses sizes that make FFmpeg select its special functions for one and two rows.
func TestVerticalModes(t *testing.T) {
	const bilinear = "flags=bilinear+accurate_rnd+bitexact"
	for _, from := range []string{"yuv420p", "yuva420p16le", "yuva444p", "rgba", "ya8", "yuva444p12le"} {
		var list []conversion
		for _, to := range names(bothWays, outputOnly) {
			f, _ := avutil.ParsePixelFormat(to)
			if describe(f).isPlanar() && describe(f).isYUV() {
				continue
			}
			list = append(list,
				conversion{to, 70, 64, bilinear},  // One row of luma.
				conversion{to, 96, 100, bilinear}, // Two rows.
				conversion{to, 71, 101, bilinear},
			)
		}
		compareAll(t, from, 96, 64, list)
	}
}

func TestAlgorithms(t *testing.T) {
	sizes := [][2]int{{33, 27}, {250, 170}, {96, 17}, {9, 64}, {97, 65}, {1, 1}}
	for _, from := range []string{"yuv420p", "rgb24", "yuv422p10le"} {
		var list []conversion
		for _, flags := range []string{
			"flags=fast_bilinear", "flags=bilinear", "flags=bicubic", "flags=experimental", "flags=neighbor", "flags=area",
			"flags=bicublin", "flags=gauss", "flags=sinc", "flags=lanczos", "flags=spline", "flags=lanczos+accurate_rnd",
			"flags=bicubic:param0=0.33:param1=0.33", "flags=lanczos:param0=5", "flags=gauss:param0=1.5",
			"flags=experimental:param0=0.5", "flags=bicubic+full_chroma_int+full_chroma_inp",
		} {
			for _, size := range sizes {
				for _, to := range []string{"yuv420p", "rgb24", "bgr565le", "yuv410p", "gbrp16le"} {
					list = append(list, conversion{to, size[0], size[1], flags})
				}
			}
		}
		for part := range slices.Chunk(list, 170) {
			compareAll(t, from, 96, 64, part)
		}
	}
}

func TestOptions(t *testing.T) {
	var list []conversion
	for _, options := range []string{
		"flags=bicubic:sws_dither=none", "flags=bicubic:sws_dither=bayer", "flags=bicubic:sws_dither=ed",
		"flags=bicubic:sws_dither=a_dither", "flags=bicubic:sws_dither=x_dither", "flags=bicubic+error_diffusion",
	} {
		for _, to := range []string{"rgb8", "bgr8", "rgb4_byte", "bgr4_byte", "rgb4", "monob", "monow", "rgb565le", "rgb444be"} {
			list = append(list, conversion{to, 70, 40, options}, conversion{to, 77, 41, options + "+full_chroma_int"})
		}
	}
	for i, c := range list {
		if strings.Contains(c.options, "dither=") {
			list[i].options = strings.Replace(c.options, "+full_chroma_int", "", 1)
		}
	}
	for _, options := range []string{
		"flags=bicubic:gamma=1", "flags=bicubic:in_h_chr_pos=0:in_v_chr_pos=0", "flags=bicubic:out_h_chr_pos=0:out_v_chr_pos=256",
		"flags=bicubic:alphablend=uniform_color", "flags=bicubic:alphablend=checkerboard",
		"flags=bicubic:scaler=lanczos", "flags=bicubic:scaler=area:scaler_sub=point",
	} {
		for _, to := range []string{"yuv420p", "rgb24", "bgra", "yuv422p10le", "gray", "nv12", "rgba64le", "bgr24"} {
			list = append(list, conversion{to, 70, 40, options}, conversion{to, 200, 141, options})
		}
	}
	for _, from := range []string{"yuv420p", "yuva420p", "rgba", "bgra64be", "yuva422p10be", "ya8"} {
		compareAll(t, from, 96, 64, list)
	}
}

// hasDirect tells if a conversion without a change of the size does not use a [scaler].
//
// Parameters:
//   - from, to: the names of the formats.
//   - width, height: the size.
//   - text: the options.
func hasDirect(from, to string, width, height int, text string) bool {
	src, _ := avutil.ParsePixelFormat(from)
	dst, _ := avutil.ParsePixelFormat(to)
	options := parseOptions(text)
	c, err := newPipeline(newDescription(&avutil.Frame{PixelFormat: src, Width: width, Height: height}, 0),
		newDescription(&avutil.Frame{PixelFormat: dst, Width: width, Height: height}, 0), options)
	if err != nil {
		return false
	}
	for _, s := range c.stages {
		if strings.HasPrefix(fmt.Sprintf("%T", s.step), "*swscale.scaler") {
			return false
		}
	}
	return true
}

// TestSameSize compares the conversions that do not change the size.
func TestSameSize(t *testing.T) {
	for _, from := range names(bothWays, inputOnly) {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			var list []conversion
			for _, to := range names(bothWays, outputOnly) {
				for _, flags := range []string{"flags=bicubic", exact, "flags=neighbor", "flags=bicubic:sws_dither=none"} {
					if hasDirect(from, to, 96, 64, flags) {
						list = append(list, conversion{to, 96, 64, flags})
					}
				}
			}
			compareAll(t, from, 96, 64, list)
		})
	}
}

// leavesPixels tells if FFmpeg does not write all pixels, or writes incorrect pixels, when the width or the height is odd.
//
// Parameters:
//   - src, dst: the formats.
func leavesPixels(src, dst format) bool {
	return dst.isMono() || src.isBayer() || highPairs.has(src, dst) || joinedPairs.has(src, dst) ||
		src.isPlanarRGB() && dst.isPlanarRGB() ||
		(src.inHighBits() || dst.inHighBits()) && src.isPlanar() && src.depth() > dst.depth()
}

// TestOddSize uses sizes that are not divisible by the groups of pixels in the conversions.
func TestOddSize(t *testing.T) {
	const flags = "flags=bicubic"
	for _, from := range names(bothWays, inputOnly) {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			for _, size := range [][2]int{{39, 34}, {47, 33}} {
				var list []conversion
				for _, to := range names(bothWays, outputOnly) {
					src, _ := avutil.ParsePixelFormat(from)
					dst, _ := avutil.ParsePixelFormat(to)
					if !leavesPixels(describe(src), describe(dst)) && hasDirect(from, to, size[0], size[1], flags) {
						list = append(list, conversion{to, size[0], size[1], flags})
					}
				}
				compareAll(t, from, size[0], size[1], list)
			}
		})
	}
}

// TestColors compares the matrices and the ranges.
func TestColors(t *testing.T) {
	var list []conversion
	for _, colors := range []string{
		"in_color_matrix=bt709", "in_color_matrix=bt709:out_color_matrix=bt601", "in_color_matrix=bt2020:out_color_matrix=bt709",
		"in_color_matrix=smpte240m:in_range=full:out_range=limited", "in_range=full:out_range=full", "in_range=limited:out_range=full",
		"out_color_matrix=fcc:out_range=full", "in_color_matrix=bt601:out_color_matrix=bt709:in_range=full:out_range=limited",
	} {
		for _, to := range []string{"yuv420p", "yuv444p10le", "rgb24", "gray", "gbrp10le", "nv12", "yuv422p16le", "rgb565le"} {
			for _, flags := range []string{exact, "flags=bicubic"} {
				list = append(list, conversion{to, 96, 64, flags + ":" + colors}, conversion{to, 120, 50, flags + ":" + colors})
			}
		}
	}
	for _, from := range []string{"yuv420p", "yuv444p10le", "rgb24", "gray", "yuva422p16le", "bgr24", "p010le"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			compareAll(t, from, 96, 64, list)
		})
	}
}

// TestInterlaced compares the conversion of interlaced frames.
func TestInterlaced(t *testing.T) {
	var list []conversion
	for _, to := range []string{"yuv420p", "yuv422p", "rgb24", "nv12", "yuv410p"} {
		list = append(list, conversion{to, 96, 64, "interl=1:" + exact}, conversion{to, 80, 104, "interl=1:" + exact})
	}
	for _, from := range []string{"yuv420p", "yuv422p10le", "rgb24", "pal8"} {
		compareAll(t, from, 96, 64, list)
	}
}

// TestInterlacedHeight uses a height that does not give the bottom field sufficient chroma rows.
func TestInterlacedHeight(t *testing.T) {
	src := &avutil.Frame{PixelFormat: avutil.PixelFormatYUV410P, Width: 16, Height: 100, Interlaced: true}
	dst := &avutil.Frame{PixelFormat: avutil.PixelFormatYUV420P, Width: 16, Height: 100, Interlaced: true}
	for _, frame := range []*avutil.Frame{src, dst} {
		if err := frame.AllocateImage(); err != nil {
			t.Fatal(err)
		}
	}
	if err := New(DefaultOptions()).Scale(dst, src); err == nil {
		t.Fatal("the conversion must fail")
	}
}

// TestThreads makes sure that the number of workers does not change the output.
func TestThreads(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	for _, from := range names(bothWays, inputOnly) {
		f, _ := avutil.ParsePixelFormat(from)
		src := newFrame(t, f, 50, 46)
		if !describe(f).isFloat() {
			for _, plane := range src.Data {
				for i := range plane {
					plane[i] = byte(random.Uint32())
				}
			}
		}
		for _, to := range []string{"yuv420p", "yuv410p", "rgb24", "rgb565le", "rgb8", "monob", "gbrap16le", "p010le", "yuv444p9be"} {
			for _, height := range []int{46, 70} {
				var want []byte
				for _, threads := range []int{1, 5} {
					out, _ := avutil.ParsePixelFormat(to)
					dst := newFrame(t, out, 50, height)
					options := DefaultOptions()
					options.Threads = threads
					if err := New(options).Scale(dst, src); err != nil {
						t.Fatalf("%s to %s: %v", from, to, err)
					}
					size, _ := avutil.ImageSize(out, 50, height)
					got := make([]byte, size)
					transfer(dst, got, false)
					if want == nil {
						want = got
					} else if !bytes.Equal(got, want) {
						t.Errorf("%s to %s, height %d: %s", from, to, height, difference(out, 50, height, got, want))
					}
				}
			}
		}
	}
}
