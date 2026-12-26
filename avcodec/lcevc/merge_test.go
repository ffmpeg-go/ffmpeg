// Tests for the merger of LCEVC packets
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

package lcevc_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/lcevc"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestMerger makes sure that each base packet gets the last enhancement packet that is not later.
func TestMerger(t *testing.T) {
	record := []byte{1, 0, 0, 0, 0xC0} // Each unit has a size of 4 bytes.
	merger := lcevc.NewMerger(record, avutil.Rational{Num: 1, Den: 50}, avutil.Rational{Num: 1, Den: 25})
	var got []string
	emit := func(p *avcodec.Packet) error {
		data := p.SideData.Get(avcodec.SideLCEVC)
		got = append(got, string(p.Data)+string(bytes.TrimPrefix(data, []byte{0, 0, 0, 1})))
		return nil
	}
	check := func(want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("the packets are %q and not %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("packet %d is %q and not %q", i, got[i], want[i])
			}
		}
	}
	add := func(isBase bool, time int64, data string) {
		t.Helper()
		p, f := &avcodec.Packet{PTS: time, Data: []byte(data)}, merger.AddBase
		if !isBase {
			f = merger.AddEnhancement
		}
		if err := f(p, emit); err != nil {
			t.Fatal(err)
		}
	}
	for time, name := range []string{"a", "b", "c", "d", "e"} {
		add(true, int64(time), name)
	}
	check()
	add(false, 1, "\x00\x00\x00\x01B")
	check("a", "b", "cB") // The merger does not know yet if a later enhancement packet applies to the packet d.
	add(false, 2, "\x00\x00\x00\x09D")
	check("a", "b", "cB", "dB", "e") // The size of the last unit is not correct.
	add(true, 5, "f")
	if err := merger.End(emit); err != nil {
		t.Fatal(err)
	}
	check("a", "b", "cB", "dB", "e", "f")
}
