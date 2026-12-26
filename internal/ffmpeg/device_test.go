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
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/hardwaretest"
)

// deviceTest is a conversion that uses a device.
type deviceTest struct {
	name          string
	width         int // Zero means 48.
	input, output string
	inverted      bool // The output is the input with inverted bits. If it is false, the output is the input.
	uploads       int32
	downloads     int32
	maps          int32
	message       string // A part of the messages, or empty.
	wantError     bool
	noOutput      bool // The output has no pixels.
	repeat        int  // The number of times that the output contains the input. Zero means one time.
}

const deviceFrames = 5

// TestDevices examines the results and the number of copies between the program and a device.
func TestDevices(t *testing.T) {
	const n = deviceFrames
	const toDevice = "-hwaccel memory -hwaccel_output_format vulkan"
	for _, test := range []deviceTest{
		{name: "decoder", input: "-hwaccel memory", uploads: n, downloads: n},
		{name: "decoder with format", input: "-hwaccel memory -hwaccel_output_format yuv420p", uploads: n, downloads: n},
		{name: "decoder to encoder", input: toDevice, output: "-c:v rawvideo_memory", uploads: n},
		{name: "decoder to filter to encoder", input: toDevice, output: "-vf invert_memory -c:v rawvideo_memory", inverted: true, uploads: n},
		{name: "usual filters", input: toDevice, output: "-vf null,setpts=PTS+1,fps=25,split[a][b];[b]nullsink;[a]invert_memory -c:v rawvideo_memory", inverted: true, uploads: n},
		{name: "complex graph", input: toDevice, output: "-filter_complex [0:v]invert_memory[x];[x]null[y] -map [y] -c:v rawvideo_memory", inverted: true, uploads: n},
		{name: "null output", input: toDevice, output: "-c:v wrapped_avframe -f null", uploads: n, noOutput: true},
		{name: "loop", input: toDevice + " -stream_loop 1", output: "-vf invert_memory -c:v rawvideo_memory", inverted: true, repeat: 2, uploads: 2 * n, message: "Reconfiguring"},
		{name: "named device", input: "-init_hw_device memory=a -init_hw_device memory=b " + toDevice + " -hwaccel_device a", output: "-c:v rawvideo_memory", uploads: n},
		{name: "limited pool", input: "-init_hw_device memory=a:,limited=1 " + toDevice, output: "-vf invert_memory -c:v rawvideo_memory", inverted: true, uploads: n},
		{name: "automatic", input: "-hwaccel auto", uploads: n, downloads: n, message: "Using auto hwaccel type memory with new device memory0"},
		{name: "automatic without device", input: "-hwaccel auto -hwaccel_device missing", message: "Auto hwaccel disabled"},
		{name: "unsupported stream", width: hardwaretest.UnsupportedWidth, input: "-hwaccel memory", message: "in this program does it"},
		{name: "unsupported packet", width: hardwaretest.ChangingWidth, input: "-hwaccel memory", uploads: 2, downloads: 2, message: "in this program does it"},
		{name: "unsupported packet in device", width: hardwaretest.ChangingWidth, input: toDevice,
			output: "-filter_hw_device memory0 -init_hw_device memory -vf hwupload,invert_memory,hwdownload,format=yuv420p", inverted: true, uploads: 5, downloads: 5},
		{name: "different hardware format", input: "-hwaccel memory -hwaccel_output_format cuda", output: "-c:v rawvideo_memory",
			uploads: n, message: "Requested hwaccel output format 'cuda' not available"},
		{name: "upload and download", input: "-init_hw_device memory", output: "-vf hwupload,invert_memory,hwdownload,format=yuv420p", inverted: true, uploads: n, downloads: n},
		{name: "upload with conversion", input: "-init_hw_device memory", output: "-vf hwupload=extra_hw_frames=4,hwdownload,format=nv12,format=nv12", wantError: true, message: "cannot download frames as nv12"},
		{name: "upload to encoder", input: "-init_hw_device memory", output: "-vf hwupload -c:v rawvideo_memory", uploads: n},
		{name: "second upload", input: "-init_hw_device memory " + toDevice, output: "-vf hwupload -c:v rawvideo_memory", uploads: n},
		{name: "derived upload", input: "-init_hw_device memory", output: "-vf hwupload=derive_device=mirror,invert_memory,hwdownload,format=yuv420p", inverted: true, uploads: n, downloads: n},
		{name: "derived device", input: "-init_hw_device memory=a -init_hw_device mirror=b@a -filter_hw_device b",
			output: "-vf hwupload,invert_memory,hwdownload,format=yuv420p", inverted: true, uploads: n, downloads: n},
		{name: "map to program", input: toDevice, output: "-vf hwmap,format=yuv420p", uploads: n, maps: n},
		{name: "map to program and back", input: toDevice, output: "-vf invert_memory,hwmap=mode=read+write,format=yuv420p,hwmap,format=vulkan -c:v rawvideo_memory",
			inverted: true, uploads: n, maps: n},
		{name: "map from program", input: "-init_hw_device memory", output: "-vf hwmap,format=vulkan,invert_memory -c:v rawvideo_memory", inverted: true, uploads: n},
		{name: "map from filter", input: "-init_hw_device memory", output: "-vf hflip,hwmap,format=vulkan,invert_memory,hwdownload,format=yuv420p,hflip", inverted: true, downloads: n, maps: n},
		{name: "map to other device", input: toDevice, output: "-vf hwmap=derive_device=mirror,format=opencl,invert_memory,hwdownload,format=yuv420p",
			inverted: true, uploads: n, downloads: n, maps: 2 * n}, // The filter also writes to mapped frames.
		{name: "map to other device and back", input: toDevice,
			output:   "-vf hwmap=derive_device=mirror,format=opencl,hwmap=derive_device=memory,format=vulkan,invert_memory -c:v rawvideo_memory",
			inverted: true, uploads: n, maps: n},
		{name: "reverse map", input: toDevice, output: "-vf invert_memory,format=vulkan,hwmap=derive_device=mirror:reverse=1,format=opencl,hwdownload,format=yuv420p",
			inverted: true, uploads: n, downloads: n, maps: n},

		{name: "unknown type", input: "-hwaccel cuda", wantError: true, message: `hwaccel cuda: device type "cuda" is not in this program`},
		{name: "missing device", input: "-hwaccel memory -hwaccel_device missing", wantError: true, message: "no such device"},
		{name: "wrong device", input: "-init_hw_device memory=a -init_hw_device mirror=b@a -hwaccel memory -hwaccel_device b", wantError: true, message: "is not usable with hwaccel memory"},
		{name: "no device for upload", output: "-vf hwupload", wantError: true, message: "device reference is required"},
		{name: "no device for encoder", output: "-c:v rawvideo_memory", wantError: true, message: "must be in a memory device"},
		{name: "device frames for usual encoder", input: toDevice, output: "-c:v rawvideo", wantError: true, message: "hwdownload"},
		{name: "device frames for usual filter", input: toDevice, output: "-vf hflip", wantError: true, message: "vulkan"},
		{name: "unknown device", input: "-init_hw_device memory -filter_hw_device other", wantError: true, message: "invalid filter device other"},
		{name: "device name", input: "-init_hw_device memory=a -init_hw_device memory=a", wantError: true, message: "named device already exists"},
		{name: "source name", input: "-init_hw_device mirror@a", wantError: true, message: "invalid source device name"},
		{name: "device options", input: "-init_hw_device memory:x,y", wantError: true, message: "failed to parse options"},
	} {
		t.Run(test.name, test.run)
	}
}

// run converts a file and examines the result.
func (test deviceTest) run(t *testing.T) {
	width := test.width
	if width == 0 {
		width = 48
	}
	size := width * 32 * 3 / 2
	random := rand.New(rand.NewPCG(1, 2))
	input := make([]byte, deviceFrames*size)
	for i := range input {
		input[i] = byte(random.Uint32())
	}
	dir := t.TempDir()
	write(t, dir, "in.yuv", input)
	arguments := fmt.Sprintf("-y %s -f rawvideo -s %dx32 -pix_fmt yuv420p -i %s", test.input, width, filepath.Join(dir, "in.yuv"))
	path := filepath.Join(dir, "out.yuv")
	if !strings.Contains(test.output, "-f null") {
		test.output += " -f rawvideo"
	}
	hardwaretest.Reset()
	var messages bytes.Buffer
	code := run(append(strings.Fields(arguments+" "+test.output), path), &messages, &messages)
	if err := hardwaretest.Leaks(); err != nil {
		t.Error(err)
	}
	if (code != exitOK) != test.wantError {
		t.Fatalf("the exit code is %d\n%s", code, &messages)
	}
	if !strings.Contains(messages.String(), test.message) {
		t.Errorf("the messages do not have the text %q\n%s", test.message, &messages)
	}
	if test.wantError {
		return
	}
	s := &hardwaretest.Statistics
	if u, d, m := s.Uploads.Load(), s.Downloads.Load(), s.Maps.Load(); u != test.uploads || d != test.downloads || m != test.maps {
		t.Errorf("%d uploads, %d downloads and %d maps instead of %d, %d and %d", u, d, m, test.uploads, test.downloads, test.maps)
	}
	if test.noOutput {
		return
	}
	if test.inverted {
		for i, v := range input {
			input[i] = ^v
		}
	}
	input = bytes.Repeat(input, max(test.repeat, 1))
	if output, err := os.ReadFile(path); err != nil || !bytes.Equal(output, input) {
		t.Errorf("the output of %d bytes is not correct: %v", len(output), err)
	}
}
