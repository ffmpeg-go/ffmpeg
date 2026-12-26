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

package rv60

import (
	_ "embed"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has small files of the original encoder.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoder with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoder.
func BenchmarkPictures(b *testing.B) { picturetest.Benchmark(b, archive, "rv60/large.avi") }

// newRandomStream returns pictures with correct headers and random units. Almost all random numbers are correct data.
//
// Parameters:
//   - seed: the seed of the random numbers.
func newRandomStream(seed uint64) *codectest.Clip {
	random := rand.New(rand.NewPCG(seed, 60))
	width, height := 4+4*random.IntN(50), 4+4*random.IntN(50)
	clip := codectest.NewClip("rv60", "RV60", width, height)
	references := 0
	for i := range 10 {
		// The types are the numbers in the data: 0 for I, 1 for P and 2 for B.
		kind := uint32(random.IntN(3))
		if i == 0 {
			kind = 0
		} else if references < 2 {
			kind = min(kind, 1)
		}
		var w bitio.Writer
		w.Bits(8, 0xc0)
		w.Bits(2, kind)
		w.Bits(6, uint32(2+random.IntN(28)))
		w.Bits(3, 0)
		w.Bits(2, uint32(random.IntN(4)))
		w.Bits(3, 0)
		w.Bits(24, uint32(40*i))
		w.Bits(11, uint32(width/4-1))
		w.Bits(11, uint32(height/4))
		w.Bits(1, 0)
		if kind != 0 {
			w.Bits(1, 0)
			w.Bits(1, uint32(random.IntN(min(references, 2)))) // The P-picture has two references.
		}
		w.Bits(2, 0)
		switch random.IntN(3) { // The type of the quantizer changes.
		case 0:
			w.Bits(1, 0)
		case 1:
			w.Bits(2, 2)
		case 2:
			w.Bits(2, 3)
		}
		if random.IntN(4) == 0 { // There is no loop filter.
			w.Bits(1, 0)
		} else {
			w.Bits(2, uint32(2+random.IntN(2)))
		}
		w.Bits(1, 0)
		if kind != 2 {
			references++
		}

		rows := (height + unitSize - 1) / unitSize
		const sizeBits = 20
		size := (width + unitSize - 1) / unitSize * 8192
		w.Bits(5, sizeBits-1)
		for range rows {
			w.Bits(1, 0)
		}
		w.Bits(sizeBits, uint32(size))
		for range rows - 1 {
			w.Bits(sizeBits, 0) // The slices have the same size.
		}
		packet := append(make([]byte, 9), w.Bytes()...)
		for range rows * size {
			packet = append(packet, byte(random.Uint32()))
		}
		clip.Packets = append(clip.Packets, packet)
	}
	return clip
}

// randomSummaries has the results of the C version for the first streams.
var randomSummaries = []string{
	"yuv420p 72x96 10 d0d34207",
	"yuv420p 40x84 10 7e1f3087",
	"yuv420p 60x28 10 4c984574",
	"yuv420p 192x172 10 5766792a",
	"yuv420p 100x200 10 58bac9be",
	"yuv420p 72x128 10 444744c8",
}

// TestRandom compares the pictures of random streams with those of the C version.
func TestRandom(t *testing.T) {
	for seed, want := range randomSummaries {
		if got := newRandomStream(uint64(seed)).Summary(t); got != want {
			t.Errorf("stream %d: got %q, want %q", seed, got, want)
		}
	}
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			newRandomStream(seed).Compare(t, "-cpuflags", "0")
		})
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { newRandomStream(0).CheckDiscard(t) }
