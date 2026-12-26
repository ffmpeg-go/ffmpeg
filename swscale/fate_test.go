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
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// compareText compares a text with a reference file of FFmpeg.
//
// Parameters:
//   - name: the name of the file.
//   - got: the text.
func compareText(t *testing.T, name, got string) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			t.Fatalf("line %d: got %q, want %q", i+1, a[i], b[i])
		}
	}
	if len(a) != len(b) {
		t.Fatalf("got %d lines, want %d", len(a), len(b))
	}
}

// TestFATEQueries is the FATE test sws-pixdesc-query. It examines the properties of all pixel formats.
func TestFATEQueries(t *testing.T) {
	aliases := map[string]string{"bgra": "rgb32", "abgr": "rgb32_1", "rgba": "bgr32", "argb": "bgr32_1"}
	var out strings.Builder
	for _, query := range []struct {
		name string
		is   func(f format) bool
	}{
		{"is16BPS", format.is16Bit}, {"isNBPS", format.is9To14Bit}, {"isBE", format.isBigEndian}, {"isYUV", format.isYUV},
		{"isPlanarYUV", format.isPlanarYUV}, {"isSemiPlanarYUV", format.isSemiPlanar}, {"isRGB", format.isRGB},
		{"Gray", format.isGray}, {"RGBinInt", format.isRGBInt}, {"BGRinInt", format.isBGRInt}, {"Bayer", format.isBayer},
		{"AnyRGB", format.isAnyRGB}, {"ALPHA", format.hasAlpha}, {"Packed", format.isPacked}, {"Planar", format.isPlanar},
		{"PackedRGB", format.isPackedRGB}, {"PlanarRGB", format.isPlanarRGB}, {"usePal", format.readsPalette},
		{"DataInHighBits", format.inHighBits}, {"SwappedChroma", format.swapsChroma},
	} {
		var names []string
		for _, f := range avutil.PixelFormats() {
			if query.is(describe(f)) {
				name := f.String()
				if alias, ok := aliases[name]; ok {
					name = alias
				}
				names = append(names, "  "+name+"\n")
			}
		}
		slices.Sort(names)
		fmt.Fprintf(&out, "%s:\n%s\n", query.name, strings.Join(names, ""))
	}
	compareText(t, "pixdesc-query.txt", out.String())
}

// randomFloats returns the random numbers from 0 to 1 that FFmpeg uses in its test.
//
// Parameters:
//   - count: the number of values.
func randomFloats(count int) []float32 {
	var state [64]uint32
	block := [16]byte{0: 1}
	for i := 8; i < 64; i += 4 {
		binary.LittleEndian.PutUint32(block[:], 1)
		block[4] = byte(i)
		block = md5.Sum(block[:])
		for k := range 4 {
			state[i+k] = binary.LittleEndian.Uint32(block[4*k:])
		}
	}
	out := make([]float32, count)
	for i := range out {
		state[i&63] = state[(i-24)&63] + state[(i-55)&63]
		out[i] = float32(state[i&63]) / float32(math.MaxUint32)
	}
	return out
}

// TestFATEFloat is the FATE test sws-floatimg-cmp. It converts a picture with random floating-point values to other formats
// and back, and measures the differences.
func TestFATEFloat(t *testing.T) {
	const width, height = 96, 96
	source := newFrame(t, avutil.PixelFormatGBRPF32LE, width, height)
	values := randomFloats(3 * width * height)
	eachRow := func(f *avutil.Frame, use func(row []float32, at int)) {
		for i := range 3 {
			for y := range height {
				use(avutil.View[float32](f.Data[i][y*f.Linesize[i]:][:4*width]), (i*height+y)*width)
			}
		}
	}
	eachRow(source, func(row []float32, at int) { copy(row, values[at:]) })
	options := DefaultOptions()
	options.Flags = Bilinear
	convert := func(src *avutil.Frame, to avutil.PixelFormat) *avutil.Frame {
		dst := newFrame(t, to, width, height)
		if err := New(options).Scale(dst, src); err != nil {
			t.Fatal(err)
		}
		return dst
	}
	var out strings.Builder
	for _, name := range strings.Fields("yuv444p16le yuv444p yuv444p9le yuv444p10le yuv444p12le yuv444p14le yuv444p10msble " +
		"yuv444p12msble rgb24 bgr24 rgba bgra argb abgr 0rgb 0bgr rgb0 bgr0 rgb48le bgr48le rgba64le bgra64le gbrp gbrap " +
		"gbrp9le gbrp10le gbrap10le gbrp10msble gbrp12msble gbrp12le gbrap12le gbrp14le gbrp16le gbrap16le") {
		f, err := avutil.ParsePixelFormat(name)
		if err != nil {
			t.Fatal(err)
		}
		result := convert(convert(source, f), source.PixelFormat)
		sum, lowest, highest := 0.0, float32(math.MaxFloat32), float32(0)
		eachRow(result, func(row []float32, at int) {
			for x, v := range row {
				d := float32(math.Abs(float64(v - values[at+x])))
				sum += float64(d)
				lowest, highest = min(lowest, d), max(highest, d)
			}
		})
		fmt.Fprintf(&out, "gbrpf32le -> %s -> gbrpf32le\navg diff: %f\nmin diff: %f\nmax diff: %f\n", name, sum/float64(len(values)), lowest, highest)
	}
	compareText(t, "floatimg-cmp.txt", out.String())
}
