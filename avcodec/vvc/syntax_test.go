// Tests of the coded headers of VVC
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

package vvc_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.VVC, slices.Concat(cbstest.VVC(t, seed, 10)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cbstest.CompareTrace(t, "vvc", cbstest.Join(t, avcodec.VVC, cbstest.VVC(t, seed, 10)))
		})
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	file := cbstest.Join(t, avcodec.VVC, cbstest.VVC(t, 4, 10))
	for _, description := range []string{
		"vvc_metadata", "vvc_metadata=aud=remove", "vvc_metadata=aud=remove,vvc_metadata=aud=insert",
		"filter_units=remove_types=23|24", "filter_units=pass_types=0-16",
	} {
		t.Run(description, func(t *testing.T) { cbstest.CompareFilter(t, "vvc", file, description) })
	}
}

// FuzzSyntax reads the units that the fuzzer makes. If the program can read a unit, it can also write the unit again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.VVC, cbstest.VVC(f, seed, 3)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.VVC, data) })
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.VVC, cbstest.Join(b, avcodec.VVC, cbstest.VVC(b, 1, 20)))
}

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.VVC, cbstest.Join(b, avcodec.VVC, cbstest.VVC(b, 1, 20)))
}
