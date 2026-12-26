// Tests for ancillary data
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

package smpte436_test

import (
	"bytes"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/smpte436"
)

// filter sends one packet through a filter. The result is nil if the filter drops the packet.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - name, codec: the name of the filter and the codec of the stream.
//   - data: the packet.
//   - options: the options of the filter.
func filter(tb testing.TB, name string, codec avcodec.ID, data []byte, options map[string]string) (result []byte, err error) {
	tb.Helper()
	f, err := avcodec.NewBitstreamFilter(
		name, &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: codec}}, options)
	if err != nil {
		return nil, err
	}
	err = f.Filter(&avcodec.Packet{Data: data}, func(p *avcodec.Packet) error {
		result = slices.Clone(p.Data)
		return nil
	})
	return result, err
}

// TestCaptions makes ancillary data from random captions, and reads the captions again.
func TestCaptions(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 0))
	for count := range 32 { // The field with the number of captions has five bits.
		captions := make([]byte, count*3)
		for i := range captions {
			captions[i] = byte(random.Uint32())
			if i%3 == 0 {
				captions[i] |= 0xF8 // These bits are reserved.
			}
		}
		data, err := filter(t, "eia608_to_smpte436m", "eia_608", captions, map[string]string{"line_number": "11"})
		if err != nil {
			t.Fatal(err)
		}
		for e, err := range smpte436.Entries(data) {
			if err != nil || e.Line != 11 || e.Wrapping != smpte436.VANCFrame || len(e.Payload)%4 != 0 {
				t.Errorf("%d captions: entry %+v, error %v", count, e, err)
			}
		}
		result, err := filter(t, "smpte436m_to_eia608", "smpte_436m_anc", data, nil)
		if err != nil || !bytes.Equal(result, captions) {
			t.Errorf("%d captions: the result is %x and not %x, error %v", count, result, captions, err)
		}
	}
}

// TestEntries makes sure that the reader finds all entries of a packet, and that it reports damaged packets.
func TestEntries(t *testing.T) {
	var data []byte
	for i := range 5 {
		e, err := smpte436.NewEntry(uint16(i), smpte436.HANCField1, smpte436.Color8, smpte436.Packet{Type: 1, Subtype: 2, Data: make([]byte, i)})
		if err != nil {
			t.Fatal(err)
		}
		if data, err = smpte436.Append(data, e); err != nil {
			t.Fatal(err)
		}
	}
	read := func(data []byte) (count int, err error) {
		for e, err := range smpte436.Entries(data) {
			if err != nil {
				return count, err
			}
			if p, err := e.Packet(); err != nil || int(e.Line) != count || len(p.Data) != count {
				t.Errorf("entry %d: %+v, error %v", count, e, err)
			}
			count++
		}
		return count, nil
	}
	if count, err := read(data); count != 5 || err != nil {
		t.Errorf("%d entries and not 5, error %v", count, err)
	}
	for size := range len(data) {
		if _, err := read(data[:size]); err == nil {
			t.Errorf("no error for a packet with %d of %d bytes", size, len(data))
		}
	}
	if _, err := smpte436.NewEntry(1, smpte436.VANCFrame, smpte436.Luma10, smpte436.Packet{}); err == nil {
		t.Error("no error for samples with 10 bits")
	}
}

// FuzzExtract sends data from the fuzzer to the filter that finds the captions.
func FuzzExtract(f *testing.F) {
	data, err := filter(f, "eia608_to_smpte436m", "eia_608", []byte{0xFC, 1, 2, 0xFD, 3, 4}, nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	f.Fuzz(func(t *testing.T, data []byte) {
		filter(t, "smpte436m_to_eia608", "smpte_436m_anc", data, nil) //nolint:errcheck // Only a panic is an error here.
	})
}
