// Tests for the AV1 files without a container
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
	"encoding/binary"
	"os"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// temporalUnits makes the packets of a stream. The headers are random, but correct.
//
// Parameters:
//   - tb: the current test or benchmark.
func temporalUnits(tb testing.TB) (packets [][]byte) {
	for _, units := range cbstest.AV1(tb, 3, 5) {
		packets = append(packets, cbs.Concatenate(units))
	}
	return packets
}

// appendSized adds a part with its size to a slice.
//
// Parameters:
//   - dst: the slice.
//   - part: the part.
func appendSized(dst, part []byte) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(part))), part...)
}

// annexB changes temporal units to the form with sizes. Each temporal unit has one frame unit.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - packets: the temporal units.
func annexB(tb testing.TB, packets [][]byte) (file []byte) {
	tb.Helper()
	for _, packet := range packets {
		var frame []byte
		for u, err := range av1.Units(packet) {
			if err != nil {
				tb.Fatal(err)
			}
			const hasSize = 2
			frame = appendSized(frame, append([]byte{u.Data[0] &^ hasSize}, u.Payload...))
		}
		file = appendSized(file, appendSized(nil, frame))
	}
	return file
}

// TestAV1 reads the two forms of AV1 files. The decoder cannot decode the random frames, thus the properties come from the parser.
// The pixel format is then not known, as in FFmpeg with libdav1d.
func TestAV1(t *testing.T) {
	units := temporalUnits(t)
	for name, file := range map[string][]byte{"obu": slices.Concat(units...), "av1": annexB(t, units)} {
		in, packets := formattest.Read(t, "", file, nil)
		s := in.Streams[0]
		if in.Format.Name != name || s.Width == 0 || !s.Profile.Known() || len(packets) != len(units) {
			t.Fatalf("%s: got %d packets with the format %s and %+v", name, len(packets), in.Format.Name, s.Parameters)
		}
		for i, p := range packets {
			if !bytes.Equal(p.Data, units[i]) {
				t.Errorf("%s: packet %d has the time %d and the data % x", name, i, p.PTS, p.Data)
			}
		}
		if err := in.Seek(s, 0, 0); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		formattest.Damage(t, name, file, nil)
	}
}

// TestAV1Properties finds the size and the pixel format of a stream in the two forms. The decoder finds them, thus the stream must
// have correct pictures.
func TestAV1Properties(t *testing.T) {
	data, err := os.ReadFile("../../avcodec/dav1d/testdata/hdr.ivf")
	if err != nil {
		t.Fatal(err)
	}
	var units [][]byte
	_, packets := formattest.Read(t, "", data, nil)
	for _, p := range packets {
		units = append(units, p.Data)
	}
	for name, file := range map[string][]byte{"obu": slices.Concat(units...), "av1": annexB(t, units)} {
		in, _ := formattest.Read(t, "", file, nil)
		s := in.Streams[0]
		if in.Format.Name != name || s.Width != 176 || s.Height != 144 || s.PixelFormat != avutil.PixelFormatYUV420P10LE {
			t.Errorf("%s: got the format %s, %dx%d and %v", name, in.Format.Name, s.Width, s.Height, s.PixelFormat)
		}
	}
}

// FuzzAV1 reads AV1 files that the fuzzer makes.
func FuzzAV1(f *testing.F) {
	formattest.Fuzz(f, "av1", nil, annexB(f, temporalUnits(f)))
}
