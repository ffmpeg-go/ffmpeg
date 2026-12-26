// Tests of the command with network connections
// Copyright (c) 2026 The ffmpeg-go authors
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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/ffmpeg-go/ffmpeg/internal/nettest"
	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
)

// program prepares the port or the C program. Refer to [port].
type program func(tb testing.TB, args ...string) *exec.Cmd

// connect starts the program that waits, then the program that sends or connects, and checks that the two succeed.
//
// Parameters:
//   - t: the current test.
//   - first: the program that waits for a connection or for packets.
//   - second: the other program.
func connect(t *testing.T, first, second *exec.Cmd) {
	t.Helper()
	var firstLog, secondLog bytes.Buffer
	first.Stderr, second.Stderr = &firstLog, &secondLog
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // The C program does not tell when it is ready.
	secondErr := second.Run()
	if secondErr != nil {
		first.Process.Kill() // Without a connection, it waits for all time.
	}
	if err := first.Wait(); err != nil || secondErr != nil {
		t.Errorf("%v: %v\n%s\n%v: %v\n%s", first.Args, err, firstLog.Bytes(), second.Args, secondErr, secondLog.Bytes())
	}
}

// TestNetworkAgainstFFmpeg sends media from the port to the C program, and from the C program to the port.
func TestNetworkAgainstFFmpeg(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "in.wav", testmedia.WAVE(48000, 2, testmedia.Audio(48000, 2)))
	source := filepath.Join(dir, "in.ts")
	reftest.FFmpeg(t, "-i", filepath.Join(dir, "in.wav"), "-t", "1.5", "-c:a", "mp2", source)
	want := reftest.FFmpeg(t, "-i", source, "-c", "copy", "-f", "framemd5", "-")
	send := func(p program, options []string, address string) *exec.Cmd {
		args := []string{"-re", "-readrate_initial_burst", "0.5", "-i", source, "-c", "copy", "-f", "mpegts"}
		return p(t, append(append(args, options...), address)...)
	}
	receive := func(p program, options []string, address, out string) *exec.Cmd {
		return p(t, append(slices.Clone(options), "-i", address, "-c", "copy", "-f", "framemd5", out)...)
	}
	listen := []string{"-listen", "1"}
	for _, test := range []struct {
		name            string
		network, format string   // The format of the address has a verb for the port.
		waiting         []string // The options of the program that starts first.
		senderWaits     bool
	}{
		{"TCP server receives", "tcp", "tcp://127.0.0.1:%d", listen, false},
		{"TCP server sends", "tcp", "tcp://127.0.0.1:%d", listen, true},
		{"UDP", "udp", "udp://127.0.0.1:%d", []string{"-timeout", "2000000"}, false},
		{"HTTP server receives", "tcp", "http://127.0.0.1:%d/a", listen, false},
		{"HTTP server sends", "tcp", "http://127.0.0.1:%d/a", listen, true},
	} {
		for direction, programs := range map[string][2]program{"from the port": {port, reftest.Command}, "to the port": {reftest.Command, port}} {
			t.Run(test.name+" "+direction, func(t *testing.T) {
				t.Parallel()
				address := fmt.Sprintf(test.format, nettest.Port(t, test.network))
				out := filepath.Join(t.TempDir(), "out")
				if test.senderWaits {
					connect(t, send(programs[0], test.waiting, address), receive(programs[1], nil, address, out))
				} else {
					connect(t, receive(programs[1], test.waiting, address, out), send(programs[0], nil, address))
				}
				got, err := os.ReadFile(out)
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("the packets are different, error %v:\n%s\nwant:\n%s", err, got, want)
				}
			})
		}
	}
}

// TestInterrupt stops a conversion that waits for a connection and a conversion that writes a file. The file must be
// complete.
func TestInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a program on Windows cannot send this signal")
	}
	stop := func(args ...string) {
		t.Helper()
		var log bytes.Buffer
		cmd := port(t, args...)
		cmd.Stderr = &log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(700 * time.Millisecond)
		cmd.Process.Signal(syscall.SIGTERM)
		var exit *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != exitInterrupted || log.Len() > 0 {
			t.Errorf("%v: got %v and the messages %s", args, err, log.Bytes())
		}
	}
	dir := t.TempDir()
	stop("-i", fmt.Sprintf("tcp://127.0.0.1:%d?listen=1", nettest.Port(t, "tcp")), "-f", "null", "-")

	write(t, dir, "in.wav", testmedia.WAVE(8000, 1, testmedia.Audio(8000, 1)))
	out := filepath.Join(dir, "out.mp4")
	stop("-re", "-stream_loop", "-1", "-i", filepath.Join(dir, "in.wav"), "-c:a", "aac", out)
	mustRun(t, dir, "-xerror -i out.mp4 -f null -") // An MP4 file without its last part has no index.
}
