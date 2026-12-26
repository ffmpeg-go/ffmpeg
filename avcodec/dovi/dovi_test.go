// Tests of the metadata of Dolby Vision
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

package dovi_test

import (
	"bytes"
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dovi"
	"github.com/avsuite-go/ffmpeg/internal/dovitest"
)

// ignore is the function for the messages of a reader that a test does not examine.
func ignore(string) {}

// TestCopy writes random metadata and reads it again, for each profile and for each packing.
func TestCopy(t *testing.T) {
	for _, profile := range []uint8{4, 5, 7, 8, 10} {
		sizes := map[int]int{}
		for _, packing := range []int{dovi.PackingNone, dovi.PackingLimited, dovi.PackingExtended} {
			t.Run(fmt.Sprint(profile, packing), func(t *testing.T) {
				config := avcodec.DolbyVision{Profile: profile, MetadataPacking: uint8(packing)}
				g, w := dovitest.NewGenerator(uint64(profile), config), dovi.NewWriter(config)
				r := dovi.NewReader(config, func(text string) { t.Error(text) })
				for i := range 300 {
					want := g.Next()
					rpu, err := w.Write(want, !dovitest.IsKey(i))
					if err != nil {
						t.Fatal(err)
					}
					sizes[packing] += len(rpu)
					got, err := r.Read(dovi.Pack(rpu, profile))
					if err != nil {
						t.Fatal(i, err)
					}
					sortBlocks(want)
					sortBlocks(got)
					if got.Header != want.Header || got.Mapping != want.Mapping || got.Color != want.Color || !reflect.DeepEqual(got.Blocks, want.Blocks) {
						t.Fatalf("picture %d:\n%+v\nwant\n%+v", i, got, want)
					}
				}
			})
		}
		if sizes[dovi.PackingNone] <= sizes[dovi.PackingLimited] || sizes[dovi.PackingLimited] <= sizes[dovi.PackingExtended] {
			t.Error("a better packing does not make the metadata smaller:", sizes)
		}
	}
}

// sortBlocks puts the blocks of a picture in the order of their types. An RPU has a different order than the generator.
//
// Parameters:
//   - m: the metadata of the picture.
func sortBlocks(m *dovi.Metadata) {
	m.Blocks = slices.SortedStableFunc(slices.Values(m.Blocks), func(a, b dovi.Block) int { return cmp.Compare(a.Number(), b.Number()) })
}

// TestDamaged reads RPUs that have errors. The reader must continue with the next RPU that has all its parts.
func TestDamaged(t *testing.T) {
	for _, profile := range []uint8{0, 7, 10} {
		config := avcodec.DolbyVision{Profile: profile, MetadataPacking: dovi.PackingExtended}
		made := config
		if profile == 0 {
			made.Profile = 8
		}
		list := dovitest.Stream(t, 1, made, 200)
		random := rand.New(rand.NewPCG(2, 0))
		r := dovi.NewReader(config, ignore)
		w := dovi.NewWriter(made)
		failures := 0
		for range 20 {
			for i, rpu := range list {
				rpu = bytes.Clone(rpu)
				if i > 0 {
					for range random.IntN(4) {
						rpu[random.IntN(len(rpu))] ^= 1 << random.IntN(8)
					}
					rpu = rpu[:len(rpu)-random.IntN(2)*random.IntN(len(rpu))]
				}
				m, err := r.Read(rpu)
				switch {
				case err != nil:
					failures++
					if i == 0 {
						t.Fatal(err)
					}
				case m != nil:
					w.Write(m, i > 0) // It can fail, because the metadata has errors.
				}
			}
		}
		if failures == 0 {
			t.Error("the reader found no error")
		}
	}
}

// TestUnknownType gives an RPU of a different type to a reader. It must keep the metadata before it.
func TestUnknownType(t *testing.T) {
	config := avcodec.DolbyVision{Profile: 8}
	messages := 0
	r := dovi.NewReader(config, func(string) { messages++ })
	rpu := dovitest.Stream(t, 3, config, 1)[0]
	rpu[1] ^= 0x80
	if m, err := r.Read(rpu); m != nil || err != nil || messages != 1 {
		t.Error("got", m, err, messages, "messages")
	}
	rpu[1] ^= 0x80
	if m, err := r.Read(rpu); m == nil || err != nil {
		t.Error("got", m, err)
	}
}

// BenchmarkRead measures the reader.
func BenchmarkRead(b *testing.B) {
	config := avcodec.DolbyVision{Profile: 8, MetadataPacking: dovi.PackingLimited}
	list := dovitest.Stream(b, 1, config, 120)
	r := dovi.NewReader(config, ignore)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := r.Read(list[i%len(list)]); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWrite measures the writer.
func BenchmarkWrite(b *testing.B) {
	config := avcodec.DolbyVision{Profile: 8, MetadataPacking: dovi.PackingLimited}
	g, w := dovitest.NewGenerator(1, config), dovi.NewWriter(config)
	var list []*dovi.Metadata
	for range 120 {
		list = append(list, g.Next())
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := w.Write(list[i%len(list)], !dovitest.IsKey(i%len(list))); err != nil {
			b.Fatal(err)
		}
	}
}

// FuzzRead reads two RPUs that the fuzzer makes, and writes their metadata again.
func FuzzRead(f *testing.F) {
	for _, profile := range []uint8{7, 8, 10} {
		list := dovitest.Stream(f, 1, avcodec.DolbyVision{Profile: profile, MetadataPacking: dovi.PackingExtended}, 2)
		f.Add(profile, list[0], list[1])
	}
	f.Fuzz(func(t *testing.T, profile uint8, first, second []byte) {
		config := avcodec.DolbyVision{Profile: profile, MetadataPacking: dovi.PackingExtended}
		r, w := dovi.NewReader(config, ignore), dovi.NewWriter(config)
		for _, rpu := range [][]byte{first, second} {
			if m, _ := r.Read(rpu); m != nil {
				w.Write(m, true) // It can fail, because the metadata has errors.
			}
		}
	})
}
