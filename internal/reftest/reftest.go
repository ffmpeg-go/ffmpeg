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

// Package reftest runs the C version of FFmpeg, so that tests can compare the port with it.
package reftest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// EnvFFmpeg is the environment variable that holds the path of the C ffmpeg program.
const EnvFFmpeg = "FFMPEG_REFERENCE"

// Command prepares the C ffmpeg program. The caller can set the directory and the input before it runs the
// program. The function skips the test if FFMPEG_REFERENCE is not set.
//
// The ARM assembly code of FFmpeg rounds a float sample that is exactly between two integers up. Its C code and
// its x86 assembly code select the even integer, and the port does that on all machines. Thus the tests on ARM
// use only the C code. The tests without vector code also use only the C code, because the resampler then adds the
// samples in a different order.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - args: the arguments for ffmpeg. The function adds the arguments that make the output quiet.
func Command(tb testing.TB, args ...string) *exec.Cmd {
	tb.Helper()
	program := reference(tb)
	general := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
	if !UsesAssembly() {
		general = append(general, "-cpuflags", "0")
	}
	return exec.CommandContext(tb.Context(), program, append(general, args...)...)
}

// UsesAssembly tells if [Command] permits the assembly code of the C ffmpeg program. A test can skip a filter if the C code of the
// filter is incorrect.
func UsesAssembly() bool {
	return runtime.GOARCH != "arm64" && strings.Contains(runtime.Version(), "simd") // The version contains the experiments of the build.
}

// Probe prepares the C ffprobe program, which is in the same directory. Refer to [Command].
//
// Parameters:
//   - tb: the current test or benchmark.
//   - args: the arguments for ffprobe.
func Probe(tb testing.TB, args ...string) *exec.Cmd {
	tb.Helper()
	program := filepath.Join(filepath.Dir(reference(tb)), "ffprobe")
	return exec.CommandContext(tb.Context(), program, append([]string{"-loglevel", "error"}, args...)...)
}

// reference returns the path of the C ffmpeg program. The function skips the test if there is none.
//
// Parameters:
//   - tb: the current test or benchmark.
func reference(tb testing.TB) string {
	tb.Helper()
	program := os.Getenv(EnvFFmpeg)
	if program == "" {
		tb.Skipf("%s is not set. Run \"make reference\" to build the C version.", EnvFFmpeg)
	}
	return program
}

// FFmpeg runs the C ffmpeg program and returns its standard output.
//
// It skips the test if FFMPEG_REFERENCE is not set, and stops the test if the program fails.
// Thus a bad path in CI cannot hide a test.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - args: refer to [Command].
func FFmpeg(tb testing.TB, args ...string) []byte {
	tb.Helper()
	var stderr bytes.Buffer
	cmd := Command(tb, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("%s: %v\n%s", cmd, err, stderr.Bytes())
	}
	return out
}
