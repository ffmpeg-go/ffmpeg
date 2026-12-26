// Tests of the fifo muxer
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

package fifo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// recorder is the format of the output.
var recorder formattest.Recorder

func init() { recorder.Register() }

// record writes 2 seconds of video, and returns the text from the recorder.
//
// Parameters:
//   - t: the test.
//   - options: the options of the muxer.
//   - each: refer to [formattest.WriteStreams].
func record(t *testing.T, options map[string]string, each func(out *avformat.Output, frame int)) (string, error) {
	t.Helper()
	address := filepath.Join(t.TempDir(), "o.record")
	out, err := formattest.StartStreams(t, "fifo", address, options, avcodec.H264)
	if err != nil {
		t.Fatal(err)
	}
	err = formattest.WriteStreams(out, 2*formattest.FrameRate, func(frame int) {
		if each != nil {
			each(out, frame)
		}
	})
	data, _ := os.ReadFile(address)
	return string(data), err
}

// TestQueue examines that all packets arrive in the correct order, also with a small queue and with a delay.
func TestQueue(t *testing.T) {
	for _, options := range []map[string]string{
		{}, {"queue_size": "1", "format_opts": "label=header"}, {"timeshift": "0.05", "fifo_format": "record"},
	} {
		got, err := record(t, options, nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(got, "\n")
		if len(lines) != 2*formattest.FrameRate+3 || lines[0] != "header h264" || lines[2] != "0 1 frame" || lines[51] != "trailer" {
			t.Errorf("%v: got\n%s", options, got)
		}
	}
}

// TestRecovery rejects some packets. The muxer must start the output again.
func TestRecovery(t *testing.T) {
	reject := func(_ *avformat.Output, frame int) {
		if frame == 10 {
			recorder.Fail(3)
		}
	}
	got, err := record(t, map[string]string{"attempt_recovery": "1", "recovery_wait_time": "0.01"}, reject)
	if err != nil {
		t.Fatal(err)
	}
	// The new file has all packets from the rejected one.
	if lines := strings.Split(got, "\n"); len(lines) < 42 || lines[0] != "header h264" || lines[len(lines)-3] != "0 49 frame" {
		t.Errorf("got\n%s", got)
	}

	recorder.Fail(0)
	_, err = record(t, map[string]string{
		"attempt_recovery": "1", "recovery_wait_time": "0", "max_recovery_attempts": "2",
	}, reject)
	if err == nil || !strings.Contains(err.Error(), "maximal number") {
		t.Errorf("got the error %v", err)
	}

	recorder.Fail(0)
	if _, err = record(t, nil, reject); err == nil {
		t.Error("got no error without a recovery")
	}
	recorder.Fail(0)
}

// TestOverflow writes packets faster than the output takes them. The muxer must lose packets, and continue with a key frame.
func TestOverflow(t *testing.T) {
	got, err := record(t, map[string]string{
		"queue_size": "3", "drop_pkts_on_overflow": "1", "restart_with_keyframe": "1", "timeshift": "0.2",
	}, func(_ *avformat.Output, frame int) {
		if frame == 20 {
			time.Sleep(300 * time.Millisecond)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) >= 2*formattest.FrameRate || lines[len(lines)-1] != "trailer" {
		t.Errorf("got %d lines:\n%s", len(lines), got)
	}
}

// TestIncorrectOptions examines options that are not possible.
func TestIncorrectOptions(t *testing.T) {
	for _, options := range []map[string]string{{"recovery_wait_streamtime": "1"}, {"queue_size": "0"}} {
		if _, err := formattest.StartStreams(t, "fifo", "o.record", options, avcodec.H264); err == nil {
			t.Errorf("%v: got no error", options)
		}
	}
}
