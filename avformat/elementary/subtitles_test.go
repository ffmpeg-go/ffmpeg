// Tests of the files with subtitles for DVB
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

package elementary_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// TestSubtitles finds the format of files with subtitles and reads them.
func TestSubtitles(t *testing.T) {
	var page []byte
	for kind := byte(0x10); kind < 0x14; kind++ {
		page = append(page, 0x0F, kind, 0, 1, 0, 3, 1, 2, 3)
	}
	line := append([]byte{2, 0x2C}, make([]byte, 44)...)
	for _, c := range []struct {
		codec avcodec.ID
		data  []byte
	}{
		{avcodec.DVBSubtitle, bytes.Repeat(page, 20)},
		{avcodec.DVBTeletext, append([]byte{0x10}, bytes.Repeat(line, 4*184-1)[:4*184-45-1]...)},
	} {
		in, packets := formattest.Read(t, "", c.data, nil)
		var got []byte
		for _, p := range packets {
			got = append(got, p.Data...)
		}
		if in.Streams[0].ID != c.codec || !bytes.Equal(got, c.data) {
			t.Errorf("got the codec %s and %d bytes, want %s and %d bytes", in.Streams[0].ID, len(got), c.codec, len(c.data))
		}
		formattest.Damage(t, "", c.data, nil)
	}
}

// TestSUP finds the format of a file from a Blu-ray disc, and writes it again.
func TestSUP(t *testing.T) {
	data, err := os.ReadFile("../../avcodec/bitmapsub/testdata/pictures.sup")
	if err != nil {
		t.Fatal(err)
	}
	in, packets := formattest.Read(t, "", data, nil)
	if in.Streams[0].ID != avcodec.PGSSubtitle || len(packets) != 22 {
		t.Errorf("got the codec %s and %d packets", in.Streams[0].ID, len(packets))
	}
	if got := formattest.Write(t, "sup", formattest.Copy(in, packets, nil)); !bytes.Equal(got, data) {
		t.Errorf("got %d different bytes, want %d", len(got), len(data))
	}
	formattest.Damage(t, "sup", data, nil)
}
