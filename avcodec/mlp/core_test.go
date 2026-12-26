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

package mlp

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// TestCoreFilter adds substreams to an access unit and then removes the last one.
func TestCoreFilter(t *testing.T) {
	file, err := os.ReadFile("testdata/truehd_s16_stereo.stream")
	if err != nil {
		t.Fatal(err)
	}
	recording, err := codectest.ParseRecording(file)
	if err != nil {
		t.Fatal(err)
	}
	unit := recording.Packets[0]
	const start = 4 + headerSize // The position of the header of the first substream.
	body := unit[start+2:]
	extra := []byte("the other substreams")
	build := func(count int) []byte {
		p := bytes.Clone(unit[:start])
		h := p[4:]
		h[16] = h[16]&0xF | byte(count)<<4
		binary.BigEndian.PutUint16(h[26:], 0)
		binary.BigEndian.PutUint16(h[26:], headerSum(h))
		size := len(body)
		p = append(p, unit[start]&0xF0|byte(size/2>>8), byte(size/2))
		for i := 1; i < count; i++ {
			size += len(extra)
			p = append(p, byte(size/2>>8), byte(size/2))
		}
		headers := p[start:]
		p = append(p, body...)
		p = append(p, bytes.Repeat(extra, count-1)...)
		binary.BigEndian.PutUint16(p, uint16(len(p)/2))
		p[0] |= (parity(p[:4], headers) ^ 0xF) << 4
		return p
	}
	filter := new(coreFilter)
	for _, count := range []int{1, coreSubstreams, maxSubstreams} {
		input := build(count)
		if _, err := parseHeader(input[4:]); err != nil {
			t.Fatal(err)
		}
		p := &avcodec.Packet{Data: input}
		if err := filter.change(p); err != nil {
			t.Fatal(err)
		}
		// The filter does not change an access unit without a substream for Dolby Atmos.
		if want := build(min(count, coreSubstreams)); !bytes.Equal(p.Data, want) {
			t.Errorf("%d substreams: got\n%x\nwant\n%x", count, p.Data, want)
		}
	}
	if filter.change(&avcodec.Packet{Data: unit[:10]}) == nil {
		t.Error("no error for an incomplete access unit")
	}
}
