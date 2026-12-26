// Tests for the superframes of VP9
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

package vpx

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the first bytes of frames: a visible frame, a hidden frame, and a hidden frame with the profile 3.
const (
	visible, notShown, notShown3 = 0x86, 0x84, 0xB2
)

// filter sends packets through a filter and returns the results.
//
// Parameters:
//   - t: the test.
//   - name: the name of the filter.
//   - packets: the contents of the packets. The times are 0, 1, 2 and so on.
func filter(t *testing.T, name string, packets ...[]byte) (result [][]byte, times []int64, err error) {
	f, err := avcodec.NewBitstreamFilter(name, &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.VP9}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, data := range packets {
		err = f.Filter(&avcodec.Packet{Data: data, PTS: int64(i)}, func(p *avcodec.Packet) error {
			result, times = append(result, bytes.Clone(p.Data)), append(times, p.PTS)
			return nil
		})
		if err != nil {
			return result, times, err
		}
	}
	return result, times, f.Filter(nil, nil)
}

// TestSuperframes combines frames and divides them again.
func TestSuperframes(t *testing.T) {
	hidden := append([]byte{notShown}, make([]byte, 299)...)
	short, shown := []byte{notShown3, 7}, []byte{visible, 1, 2}
	got, times, err := filter(t, "vp9_superframe", shown, hidden, short, shown, shown)
	if err != nil || len(got) != 3 || times[1] != 3 {
		t.Fatalf("got %d packets, the times %d and %v", len(got), times, err)
	}
	index := []byte{0xCA, 0x2C, 1, 2, 0, 3, 0, 0xCA}
	if !bytes.Equal(got[1], bytes.Join([][]byte{hidden, short, shown, index}, nil)) {
		t.Errorf("the superframe is % x", got[1])
	}
	frames, times, err := filter(t, "vp9_superframe_split", got...)
	if err != nil || !bytes.Equal(bytes.Join(frames, nil), bytes.Join([][]byte{shown, hidden, short, shown, shown}, nil)) {
		t.Errorf("got % x and %v", frames, err)
	}
	if len(times) != 5 || times[1] != avutil.NoTimestamp || times[3] != 1 {
		t.Errorf("the times are %d", times)
	}
	if again, _, err := filter(t, "vp9_superframe", got[1]); err != nil || !bytes.Equal(again[0], got[1]) {
		t.Errorf("a superframe changes: %v", err)
	}
}

// TestIncorrectSuperframes examines the errors.
func TestIncorrectSuperframes(t *testing.T) {
	hidden := []byte{notShown, 1}
	super := []byte{notShown, visible, 0xC1, 1, 1, 0xC1}
	for _, packets := range [][][]byte{{hidden, super}, {hidden, {}}, {hidden, hidden, hidden, hidden, hidden, hidden, hidden, hidden}} {
		if _, _, err := filter(t, "vp9_superframe", packets...); err == nil {
			t.Errorf("% x: there is no error", packets)
		}
	}
	for _, index := range [][]byte{{0xC1, 1, 0, 0xC1}, {0xC1, 1, 9, 0xC1}} {
		if _, _, err := filter(t, "vp9_superframe_split", append([]byte{notShown, visible}, index...)); err == nil {
			t.Errorf("% x: there is no error", index)
		}
	}
}
