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

package webp

import (
	_ "embed"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has small files with the two types of compression, and animations.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoders with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoders.
func BenchmarkPictures(b *testing.B) {
	picturetest.Benchmark(b, archive, "webp/lossless.webp", "webp_anim/mixed.avi")
}

// newStills returns pictures with random contents. All pictures of a stream have the same type, because the C version converts the
// other types.
//
// Parameters:
//   - seed: the seed of the random numbers.
func newStills(seed uint64) *codectest.Clip {
	random := rand.New(rand.NewPCG(seed, 1))
	clip := codectest.NewClip("webp", "WEBP", 16, 16)
	for range 10 {
		chunks, _, _ := newPicture(random, int(seed%kinds))
		clip.Packets = append(clip.Packets, newChunk("RIFF", []byte("WEBP"), chunks))
	}
	return clip
}

// newRandomAnimation returns an animation with random parts. If the seed is a multiple of 3, the format of the canvas can change.
//
// Parameters:
//   - seed: the seed of the random numbers.
func newRandomAnimation(seed uint64) *codectest.Clip {
	const size = 52 // The parts are smaller.
	random := rand.New(rand.NewPCG(seed, 2))
	clip := codectest.NewClip("webp_anim", "WEBP", size, size)
	clip.Extradata = []byte{byte(random.Uint32()), byte(random.Uint32()), byte(random.Uint32()), byte(random.Uint32())}
	clip.HasIndex = true
	for i := range 10 {
		kind := random.IntN(kinds)
		if seed%3 == 1 {
			kind = max(kind, kindLossy)
		} else if seed%3 == 2 && i == 0 {
			kind = kindLossless
		}
		chunks, width, height := newPicture(random, kind)
		x, y := random.IntN((size-width)/2+1), random.IntN((size-height)/2+1)
		header := []byte{byte(x), 0, 0, byte(y), 0, 0, byte(width - 1), 0, 0, byte(height - 1), 0, 0, 40, 0, 0, byte(random.IntN(4))}
		clip.Packets = append(clip.Packets, append(header, chunks...))
	}
	return clip
}

// randomSummaries has the results of the C version for the first streams. There are pictures and an animation for each number.
var randomSummaries = [][2]string{
	{"argb 39x50 10 e7e353f5", "argb 52x52 10 12bb45ea"},
	{"yuv420p 37x26 10 cac52d10", "yuva420p 52x52 10 d4d8fb4c"},
	{"yuva420p 15x30 10 a943308d", "argb 52x52 10 c93fbdbd"},
	{"argb 20x43 10 a378391f", "argb 52x52 10 30c71422"},
	{"yuv420p 40x36 10 57489468", "yuva420p 52x52 10 7f478cf6"},
	{"yuva420p 24x21 10 d5eb66ef", "argb 52x52 10 304c11ce"},
}

// TestRandom compares random pictures and animations with those of the C version.
func TestRandom(t *testing.T) {
	for seed, want := range randomSummaries {
		for i, clip := range []*codectest.Clip{newStills(uint64(seed)), newRandomAnimation(uint64(seed))} {
			if got := clip.Summary(t); got != want[i] {
				t.Errorf("stream %d: got %q, want %q", seed, got, want[i])
			}
		}
	}
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			newStills(seed).Compare(t, "-c:v", "webp", "-cpuflags", "0")
			if seed%3 != 0 { // The C version cannot write raw video with two formats.
				newRandomAnimation(seed).Compare(t, "-c:v", "webp_anim", "-cpuflags", "0")
			}
		})
	}
}

// TestDiscard makes sure that the decoders obey the property Discard.
func TestDiscard(t *testing.T) {
	newStills(0).CheckDiscard(t)
	newRandomAnimation(0).CheckDiscard(t)
}

// TestProperties makes sure that the first chunk of each type gives the properties of the picture.
func TestProperties(t *testing.T) {
	picture, _, _ := newPicture(rand.New(rand.NewPCG(0, 3)), kindLossless)
	clip := codectest.NewClip("webp", "WEBP", 0, 0)
	clip.Packets = [][]byte{newChunk("RIFF", []byte("WEBP"),
		newChunk("VP8X", []byte{0x2C, 0, 0, 0, 1, 0, 0, 1, 0, 0}),
		newChunk("ICCP", []byte("first ")), newChunk("ICCP", []byte("second")),
		picture,
		newChunk("EXIF", []byte("II*\x00\x08\x00\x00\x00\x01\x00\x10\x01\x02\x00\x03\x00\x00\x00cam\x00\x00\x00\x00\x00")),
		newChunk("XMP ", []byte("text\x00rest")), newChunk("????", []byte{1}),
	)}
	failed := clip.Decode(t, func(f *avutil.Frame) error {
		profile, found := avutil.FindFrameData[avcodec.FrameICCProfile](f.SideData)
		if !found || profile.Data != "first " {
			t.Errorf("the ICC profile is %q", profile.Data)
		}
		for key, want := range map[string]string{"xmp": "text", "Model": "cam"} {
			if got, _ := f.Metadata.Get(key); got != want {
				t.Errorf("%s is %q, want %q", key, got, want)
			}
		}
		return nil
	})
	if failed != 0 {
		t.Error("the decoder shows an error")
	}
}

// TestErrors makes sure that the decoders do not show pictures for incorrect files.
func TestErrors(t *testing.T) {
	file := func(chunks ...[]byte) []byte { return newChunk("RIFF", append([][]byte{[]byte("WEBP")}, chunks...)...) }
	size := newChunk("VP8X", make([]byte, 10))
	lossless := func(bits ...uint32) []byte { // The bits come after a header with the size 1x1.
		w := bitio.NewLittleWriter(nil)
		w.Bits(8, 0x2F)
		w.Bits(32, 0)
		for _, v := range bits {
			w.Bits(4, v)
		}
		return file(newChunk("VP8L", w.Bytes()))
	}
	for name, packet := range map[string][]byte{
		"tag":                  []byte("RIFX\x04\x00\x00\x00WEBP"),
		"no pixels":            file(size),
		"two sizes":            file(size, size),
		"large size":           file(newChunk("VP8X", []byte{0, 0, 0, 0, 255, 255, 255, 255, 255, 255})),
		"chunk size":           file([]byte("ABCD\xff\xff\xff\xff\x00")),
		"empty alpha":          file(newChunk("ALPH")),
		"signature":            file(newChunk("VP8L", make([]byte, 10))),
		"version":              file(newChunk("VP8L", []byte{0x2F, 0, 0, 0, 0xF0})),
		"cache":                lossless(0b0010),
		"code without symbols": lossless(0, 0, 0, 0, 0, 0, 0, 0, 0),
		"second transform":     lossless(0b0101, 0b0101),
		"not a key frame":      file(newChunk("VP8 ", []byte{0x11, 0, 0, 0, 0, 0})),
	} {
		clip := codectest.NewClip("webp", "WEBP", 0, 0)
		clip.Packets = [][]byte{packet}
		failed := clip.Decode(t, func(*avutil.Frame) error {
			t.Errorf("%s: the decoder shows a picture", name)
			return nil
		})
		if failed != 1 {
			t.Errorf("%s: there is no error", name)
		}
	}
}
