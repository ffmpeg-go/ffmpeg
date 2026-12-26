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

// Package x264test runs the C version of FFmpeg with the C version of x264, so that tests can compare the port with it.
package x264test

import (
	"os"
	"os/exec"
	"testing"
)

// EnvFFmpeg is the environment variable that holds the path of the C ffmpeg program with x264.
const EnvFFmpeg = "X264_REFERENCE"

// Command prepares the C program. The function skips the test if X264_REFERENCE is not set.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - args: the arguments for ffmpeg. The function adds the arguments that make the output quiet.
func Command(tb testing.TB, args ...string) *exec.Cmd {
	tb.Helper()
	program := os.Getenv(EnvFFmpeg)
	if program == "" {
		tb.Skipf("%s is not set. Run \"make x264-reference\" to build the C version.", EnvFFmpeg)
	}
	return exec.CommandContext(tb.Context(), program, append([]string{"-nostdin", "-hide_banner", "-loglevel", "error"}, args...)...)
}
