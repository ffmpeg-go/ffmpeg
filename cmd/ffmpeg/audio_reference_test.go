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

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
)

// writeAudio makes the input files for the comparisons of audio codecs: sound.wav (stereo) and many.wav (6 channels).
//
// Parameters:
//   - t: the test.
//   - input: the directory.
func writeAudio(t *testing.T, input string) {
	t.Helper()
	write(t, input, "sound.wav", testmedia.WAVE(44100, 2, testmedia.Audio(44100, 2)))
	write(t, input, "many.wav", testmedia.WAVE(48000, 6, testmedia.Audio(48000, 6)[:1_200_000]))
}

// decodeAll returns the comparisons that read a file: they decode it, and they copy its packets.
//
// Parameters:
//   - file: the name of the file.
//   - format: the format for the copy.
func decodeAll(file, format string) []comparison {
	return []comparison{
		{args: "-i " + file + " -bitexact -f framecrc -", plain: true},
		{args: "-i " + file + " -c copy -bitexact -f framecrc -"},
		{args: "-i " + file + " -c copy -f " + format + " OUT/file", out: "file"},
	}
}

// TestFLACAgainstFFmpeg compares the FLAC encoder with many options, and the decoder.
func TestFLACAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, options := range []string{
		"", "-compression_level 0", "-compression_level 2", "-compression_level 8", "-compression_level 11 -t 1",
		"-lpc_type cholesky", "-lpc_type none", "-ch_mode mid_side", "-exact_rice_parameters 1",
		"-compression_level 3 -multi_dim_quant 1 -t 1", "-prediction_order_method 8level", "-frame_size 1000",
		"-sample_fmt s32", "-metadata title=text -metadata album_artist=name",
	} {
		all = append(all, comparison{args: "-i sound.wav " + options + " OUT/a.flac", out: "a.flac", plain: true})
	}
	all = append(all,
		comparison{args: "-i many.wav OUT/a.flac", out: "a.flac", plain: true},
		comparison{args: "-i sound.wav -c:a flac -bitexact -f framehash -", plain: true},
		comparison{args: "-i sound.wav -c:a flac -bitexact -f streamhash -", plain: true},
	)
	for name, options := range map[string]string{"stereo.flac": "", "wide.flac": "-sample_fmt s32", "exact.flac": "-frame_size 500 -t 1"} {
		arguments := append([]string{"-i", filepath.Join(input, "sound.wav")}, strings.Fields(options)...)
		reftest.FFmpeg(t, append(arguments, filepath.Join(input, name))...)
		all = append(all, decodeAll(name, "flac")...)
	}
	reftest.FFmpeg(t, "-i", filepath.Join(input, "many.wav"), filepath.Join(input, "many.flac"))
	all = append(all, decodeAll("many.flac", "flac")...)
	compareAll(t, input, all)
}
