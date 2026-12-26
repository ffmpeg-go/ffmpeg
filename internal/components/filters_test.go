// Tests for all bitstream filters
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

package components_test

import (
	"bytes"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// requiredOptions gives the options that a filter cannot operate without.
var requiredOptions = map[string]map[string]string{
	"jpegapp": {"sidecar": "00000006FFE100046162" + "00000000" + "00000006FFE000046162"},
}

// filterAll gives packets to a filter. It does not examine the errors, because the packets are not correct.
//
// Parameters:
//   - d: the filter.
//   - codec: the codec of the packets.
//   - extradata: the global header.
//   - packets: the packets.
func filterAll(d *avcodec.BitstreamFilterDescriptor, codec avcodec.ID, extradata []byte, packets [][]byte) {
	format := &avcodec.BitstreamFormat{TimeBase: avutil.Rational{Num: 1, Den: 1000}}
	format.ID, format.Extradata, format.Width, format.Height, format.SampleRate = codec, extradata, 64, 48, 8000
	format.Layout = avutil.DefaultLayout(2)
	f, err := avcodec.NewBitstreamFilter(d.Name, format, requiredOptions[d.Name])
	if err != nil {
		return
	}
	emit := func(*avcodec.Packet) error { return nil }
	for i, data := range packets {
		_ = f.Filter(&avcodec.Packet{Data: data, Key: i%2 == 0, PTS: int64(i), DTS: int64(i), Duration: 1}, emit)
	}
	_ = f.Filter(nil, emit)
	avcodec.FlushFilter(f)
}

// TestFiltersWithDamagedPackets gives random packets to all filters. A filter must not stop the program, and it must not
// change the bytes of a packet, because other parts of the program can use the same bytes.
func TestFiltersWithDamagedPackets(t *testing.T) {
	// These bytes are frequent at the start of a packet or of a part of it.
	starts := [][]byte{
		{0xFF, 0xD8, 0xFF, 0xE0, 0, 4}, {0xFF, 0xD8, 0xFF, 0xDB}, {0xFF, 0xDA, 0, 2}, {0, 0, 1, 0xB6}, {0, 0, 1, 0xB2, 'p', 0}, {0, 0, 1, 0x67},
		{0, 0, 1}, {0, 0, 0, 1}, {0, 0, 0, 4}, {4, 0, 0, 0x0D}, {0, 0, 0, 0x0D}, {8, 0, 0, 0xCF}, {0, 0, 0, 40, 'i', 'c', 'p', 'f', 0, 28}, {0x90, 0, 0, 0x40}, {},
	}
	random := rand.New(rand.NewPCG(1, 2))
	noise := func(most int) []byte {
		data := []byte{}
		for range 1 + random.IntN(3) {
			data = append(data, starts[random.IntN(len(starts))]...)
			for range random.IntN(most) {
				data = append(data, byte(random.Uint32()>>(8*random.IntN(4)))) // Small values are more frequent.
			}
		}
		return data
	}
	for d := range avcodec.BitstreamFilters() {
		t.Run(d.Name, func(t *testing.T) {
			codecs := d.Codecs
			if len(codecs) == 0 {
				codecs = []avcodec.ID{avcodec.H264, "pcm_s16le"}
			}
			for i := range 200 * len(codecs) {
				var packets, copies [][]byte
				for range 6 {
					packets = append(packets, noise([]int{8, 100, 700}[i%3]))
					copies = append(copies, slices.Clone(packets[len(packets)-1]))
				}
				filterAll(d, codecs[i%len(codecs)], noise(60), packets)
				if !slices.EqualFunc(packets, copies, bytes.Equal) {
					t.Fatalf("the filter changed the bytes of a packet with the codec %s", codecs[i%len(codecs)])
				}
			}
		})
	}
}

// FuzzFilters gives packets that the fuzzer makes to all filters.
func FuzzFilters(f *testing.F) {
	f.Add(uint8(0), uint8(0), []byte{1, 2}, []byte{0, 0, 1, 0xB6, 0, 0, 1, 0xB6}, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 4})
	filters := slices.Collect(avcodec.BitstreamFilters())
	f.Fuzz(func(t *testing.T, filter, codec uint8, extradata, first, second []byte) {
		d := filters[int(filter)%len(filters)]
		id := avcodec.H264
		if len(d.Codecs) > 0 {
			id = d.Codecs[int(codec)%len(d.Codecs)]
		}
		filterAll(d, id, extradata, [][]byte{first, second, first})
	})
}
