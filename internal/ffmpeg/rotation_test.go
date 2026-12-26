// Comparison of the automatic rotation with FFmpeg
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

package ffmpeg

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// TestRotationAgainstFFmpeg compares the output for videos with a display matrix.
func TestRotationAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	in := func(name string) string { return filepath.Join(input, name) }
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc2=s=64x48:d=0.2", "-c", "rawvideo", "-pix_fmt", "yuyv422", in("plain.mov"))
	reftest.FFmpeg(t, "-display_rotation", "90", "-i", in("plain.mov"), "-c", "copy", in("turned.mov"))
	// The matrix of the H.264 stream starts after some frames. Thus the size of the picture changes.
	reftest.FFmpeg(t, "-i", "../../avcodec/h264/testdata/fields.h264", "-c", "copy",
		"-bsf", "h264_metadata=display_orientation=insert:rotate=90", in("turned.h264"))
	const movie = " -c rawvideo -bitexact -f mov -movflags frag_keyframe+empty_moov -"
	var all []comparison
	for _, options := range []string{
		"-display_rotation 90", "-display_rotation -90", "-display_rotation 180", "-display_rotation 30", "-display_rotation 1", "-display_hflip",
		"-display_vflip", "-display_rotation 90 -display_hflip", "-display_rotation -90 -display_vflip", "-display_rotation 180 -display_hflip",
		"-display_rotation 90 -noautorotate", "-autorotate -display_rotation 270",
	} {
		all = append(all, comparison{args: options + " -i plain.mov -f framecrc -"}, comparison{args: options + " -i plain.mov" + movie})
	}
	for _, arguments := range []string{
		"-i turned.mov -f framecrc -", "-i turned.mov" + movie, "-noautorotate -i turned.mov" + movie, "-i turned.mov -filter_complex hflip -f framecrc -",
		"-noautorotate -i turned.h264 -f framecrc -",
		"-i turned.h264 -sws_flags bicubic+accurate_rnd+bitexact -f framecrc -",
	} {
		all = append(all, comparison{args: arguments})
	}
	compareAll(t, input, all)
}

// TestRotationAngle examines the angle for some matrices.
func TestRotationAngle(t *testing.T) {
	for _, angle := range []float64{0, 1, 90, 180, 270, 359} {
		r := rotation{matrix: avcodec.NewRotation(angle)}
		if got := r.angle(); got != angle {
			t.Errorf("got %v degrees, want %v", got, angle)
		}
	}
	if r := (rotation{}); !math.IsNaN(r.angle()) {
		t.Errorf("got %v degrees for no matrix", r.angle())
	}
}
