// Tests for the audio formats of RealMedia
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

package rm

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestReorderSipr changes the order of the blocks two times. The second change must cancel the first one.
func TestReorderSipr(t *testing.T) {
	want := testmedia.Noise(960)
	got := bytes.Clone(want)
	ReorderSipr(got, len(got))
	if bytes.Equal(got, want) {
		t.Error("the order did not change")
	}
	ReorderSipr(got, len(got))
	if !bytes.Equal(got, want) {
		t.Error("the second change does not restore the data")
	}
}
