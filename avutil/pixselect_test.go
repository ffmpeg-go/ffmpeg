// tests of the selection of a pixel format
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

// Ported to Go from libavutil/tests/pixfmt_best.c in FFmpeg 9.1.

package avutil

import (
	"strings"
	"testing"
)

// TestBestPixelFormat is the test fate-pixfmt_best of FFmpeg. In each group, the candidates are first. Then each
// pair has a source and the format that must be the result.
func TestBestPixelFormat(t *testing.T) {
	parse := func(name string) PixelFormat {
		f, err := ParsePixelFormat(name)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, group := range []struct{ candidates, pairs string }{
		{
			"monow gray gray10 gray16 yuv420p yuv420p10 yuv420p16 yuv422p yuv422p10 yuv422p16 yuv444p yuv444p10 yuv444p16 rgb565 rgb24 rgb48 vdpau vaapi",
			`monob monow
			nv12 yuv420p
			p010 yuv420p10
			p012 yuv420p16
			p016 yuv420p16
			p210 yuv422p10
			p212 yuv422p16
			p216 yuv422p16
			p410 yuv444p10
			p412 yuv444p16
			p416 yuv444p16
			nv16 yuv422p
			nv20 yuv422p10
			nv24 yuv444p
			yuyv422 yuv422p
			uyvy422 yuv422p
			vyu444 yuv444p
			bgr565 rgb565
			bgr24 rgb24
			gbrp rgb24
			0rgb rgb24
			gbrp16 rgb48
			vuyx yuv444p
			ya8 gray
			ya16 gray16
			yuva420p yuv420p
			yuva422p yuv422p
			yuva444p yuv444p
			vuya yuv444p
			ayuv yuv444p
			uyva yuv444p
			ayuv64 yuv444p16
			rgba rgb24
			abgr rgb24
			gbrap rgb24
			rgba64 rgb48
			bgra64 rgb48
			gbrap16 rgb48
			gray12 gray16
			yuv410p yuv420p
			yuv411p yuv422p
			uyyvyy411 yuv422p
			yuv440p yuv444p
			yuv440p10 yuv444p10
			yuv440p12 yuv444p16
			yuv420p9 yuv420p10
			yuv420p12 yuv420p16
			yuv444p9 yuv444p10
			yuv444p12 yuv444p16
			bgr4 rgb565
			rgb444 rgb565
			rgb555 rgb565
			gbrp10 rgb48
			gbrap10 rgb48
			gbrap12 rgb48
			gray10be gray10
			gray10le gray10
			gray16be gray16
			gray16le gray16
			yuv422p10be yuv422p10
			yuv422p10le yuv422p10
			yuv444p16be yuv444p16
			yuv444p16le yuv444p16
			rgb565be rgb565
			rgb565le rgb565
			rgb48be rgb48
			rgb48le rgb48
			dxva2_vld vdpau`,
		},
		{
			"p016 p012 p010 p216 p210 nv16 p416 p410 nv24 nv12",
			`yuv420p nv12
			yuv420p10 p010
			yuv420p12 p012
			yuv420p16 p016
			yuv420p9 p010
			yuv422p nv16
			yuv422p10 p210
			yuv422p12 p216
			yuv422p16 p216
			yuv444p nv24
			yuv444p10 p410
			yuv444p12 p416
			yuv444p16 p416`,
		},
		{
			"xv48 xv36 xv30 vuyx y216 y212 y210 yuyv422",
			`yuv444p vuyx
			yuv444p10 xv30
			yuv444p12 xv36
			yuv444p16 xv48
			yuv422p yuyv422
			yuv422p10 y210
			yuv422p12 y212
			yuv422p16 y216`,
		},
		{
			"yuv411p yuv420p yuv422p yuv444p",
			`yuv410p yuv420p`,
		},
		{
			"yuv420p14 yuv422p14 yuv444p16",
			`yuv420p16 yuv444p16
			yuv422p16 yuv444p16`,
		},
	} {
		var candidates []PixelFormat
		pairs := strings.Fields(group.pairs)
		for name := range strings.FieldsSeq(group.candidates) {
			candidates = append(candidates, parse(name))
			pairs = append(pairs, name, name)
		}
		for i := 0; i < len(pairs); i += 2 {
			if got := BestPixelFormat(candidates, parse(pairs[i]), false); got != parse(pairs[i+1]) {
				t.Errorf("%s: got %s, want %s", pairs[i], got, pairs[i+1])
			}
		}
	}
}
