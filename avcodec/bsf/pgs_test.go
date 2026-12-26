// Tests for the filter of PGS subtitles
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

package bsf

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// TestPGS puts segments together.
func TestPGS(t *testing.T) {
	start := append([]byte{0x16, 0, 8, 0, 0, 0, 0, 0, 0, 0, 0x80}, 0x17, 0, 0)
	next := append([]byte{0x16, 0, 8, 0, 0, 0, 0, 0, 0, 0, 0}, 0x17, 0, 0)
	object, end := []byte{0x15, 0, 2, 1, 2}, []byte{0x80, 0, 0}
	type packet struct {
		data         []byte
		time         int64
		key, corrupt bool
	}
	for _, c := range []struct {
		name string
		in   [][]byte
		want []packet
	}{
		{"one segment in each packet", [][]byte{start, object, end}, []packet{{bytes.Join([][]byte{start, object, end}, nil), 0, true, false}}},
		{"two sets in one packet", [][]byte{bytes.Join([][]byte{start, end, next, end}, nil)},
			[]packet{{append(bytes.Clone(start), end...), 0, true, false}, {append(bytes.Clone(next), end...), 0, false, false}}},
		{"no end", [][]byte{next, object}, []packet{{append(bytes.Clone(next), object...), 0, false, true}}},
		{"damaged", [][]byte{start, {0x15, 9, 9}, append(bytes.Clone(next), end...)},
			[]packet{{append(bytes.Clone(start), 0x15, 9, 9), 0, true, true}, {append(bytes.Clone(next), end...), 2, false, false}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			format := &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.PGSSubtitle}}
			f, err := avcodec.NewBitstreamFilter("pgs_frame_merge", format, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []packet
			emit := func(p *avcodec.Packet) error {
				got = append(got, packet{bytes.Clone(p.Data), p.PTS, p.Key, p.Corrupt})
				return nil
			}
			for i, data := range c.in {
				if err := f.Filter(&avcodec.Packet{Data: data, PTS: int64(i), Key: true}, emit); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Filter(nil, emit); err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d packets, want %d", len(got), len(c.want))
			}
			for i, want := range c.want {
				if g := got[i]; !bytes.Equal(g.data, want.data) || g.time != want.time || g.key != want.key || g.corrupt != want.corrupt {
					t.Errorf("packet %d: got %+v, want %+v", i, g, want)
				}
			}
		})
	}
}
