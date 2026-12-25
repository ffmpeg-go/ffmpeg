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

package avcodec

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// TestDynamicHDR makes sure that the structures have the same size as in FFmpeg, and that messages with random contents do
// not change if the program reads and writes them.
func TestDynamicHDR(t *testing.T) {
	if size := binary.Size(HDR10Plus{}); size != 11304 {
		t.Errorf("the size of HDR10Plus is %d", size)
	}
	if size := binary.Size(HDR2094App5{}); size != 890 {
		t.Errorf("the size of HDR2094App5 is %d", size)
	}
	random := rand.New(rand.NewPCG(1, 2))
	correct := [2]int{}
	for range 20000 {
		data := make([]byte, 900)
		for i := range data {
			data[i] = byte(random.Uint32())
		}
		data[0] = 1
		if h, err := ParseHDR10Plus(data); err == nil {
			correct[0]++
			packed, err := h.Pack()
			if err != nil {
				t.Fatal(err)
			}
			// The last byte can have random bits that have no function.
			if n := len(packed) - 1; !bytes.Equal(packed[:n], data[:n]) {
				t.Fatalf("HDR10+: the message % x changed to % x", data[:n], packed)
			}
		}
		data[0], data[1] = data[0]&^3, data[1]&^0x3F
		if h, err := ParseHDR2094App5(data); err == nil && h.MinimumVersion < 3 {
			correct[1]++
			if packed, err := h.Pack(); err != nil || !bytes.Equal(packed, data[:len(packed)]) {
				t.Fatalf("SMPTE 2094-50: the message % x changed to % x, %v", data, packed, err)
			}
		}
		// A short message must give an error, not a panic.
		ParseHDR10Plus(data[:random.IntN(200)])
		ParseHDR2094App5(data[:random.IntN(200)])
	}
	if correct[0] == 0 || correct[1] == 0 {
		t.Errorf("too few correct messages: %v", correct)
	}
}
