// The filter morpho, with vectors.
// Copyright (c) 2016 ReneBrals
// Copyright (c) 2021 Paul B Mahol
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

// Ported to Go from libavfilter/vf_morpho.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() {
	supported := vec.HasAVX2()
	lowerBytes.Add(vec.NameAVX2, lowerBytesAVX2, supported)
	lowerWords.Add(vec.NameAVX2, lowerWordsAVX2, supported)
	higherBytes.Add(vec.NameAVX2, higherBytesAVX2, supported)
	higherWords.Add(vec.NameAVX2, higherWordsAVX2, supported)
}

// lowerBytesAVX2 is a version of [chooseLower].
//
// Parameters: refer to [chooseFunction].
func lowerBytesAVX2(dst, a, b []uint8) {
	for ; len(dst) >= 32; dst, a, b = dst[32:], a[32:], b[32:] {
		vec.LoadUint8x32(a).Min(vec.LoadUint8x32(b)).Store(dst)
	}
	vec.ClearUpperHalves()
	chooseLower(dst, a, b)
}

// lowerWordsAVX2 is a version of [chooseLower].
//
// Parameters: refer to [chooseFunction].
func lowerWordsAVX2(dst, a, b []uint16) {
	for ; len(dst) >= 16; dst, a, b = dst[16:], a[16:], b[16:] {
		vec.LoadUint16x16(a).Min(vec.LoadUint16x16(b)).Store(dst)
	}
	vec.ClearUpperHalves()
	chooseLower(dst, a, b)
}

// higherBytesAVX2 is a version of [chooseHigher].
//
// Parameters: refer to [chooseFunction].
func higherBytesAVX2(dst, a, b []uint8) {
	for ; len(dst) >= 32; dst, a, b = dst[32:], a[32:], b[32:] {
		vec.LoadUint8x32(a).Max(vec.LoadUint8x32(b)).Store(dst)
	}
	vec.ClearUpperHalves()
	chooseHigher(dst, a, b)
}

// higherWordsAVX2 is a version of [chooseHigher].
//
// Parameters: refer to [chooseFunction].
func higherWordsAVX2(dst, a, b []uint16) {
	for ; len(dst) >= 16; dst, a, b = dst[16:], a[16:], b[16:] {
		vec.LoadUint16x16(a).Max(vec.LoadUint16x16(b)).Store(dst)
	}
	vec.ClearUpperHalves()
	chooseHigher(dst, a, b)
}
