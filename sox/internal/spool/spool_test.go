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

package spool

import (
	"slices"
	"testing"
)

// TestSpool compares a list in memory with a list that goes to a file.
func TestSpool(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var want []int32
	for i := range 1000 {
		want = append(want, int32(i*i))
	}
	for _, limit := range []int{0, 1, 10, 64, 999} {
		s := Spool{Limit: limit}
		for part := range slices.Chunk(want, 7) {
			if err := s.Append(part); err != nil {
				t.Fatal(err)
			}
		}
		if s.Len() != int64(len(want)) {
			t.Errorf("limit %d: the length is %d, want %d", limit, s.Len(), len(want))
		}
		for _, position := range []int{0, 1, 500, 990, 1000} {
			buffer := make([]int32, 400)
			n, err := s.Read(buffer, int64(position))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(buffer[:n], want[position:min(position+400, 1000)]) {
				t.Errorf("limit %d: the samples at position %d are not correct", limit, position)
			}
		}
		if err := s.Close(); err != nil || s.Len() != 0 {
			t.Errorf("limit %d: Close gives %v and leaves %d samples", limit, err, s.Len())
		}
	}
}
