// Tests of the tee muxer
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

package tee

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// recorder is the format of the outputs.
var recorder formattest.Recorder

func init() { recorder.Register() }

// TestOutputs writes video and audio to some outputs.
func TestOutputs(t *testing.T) {
	const (
		video = "0 0 frame key\n"
		both  = video + "1 0 frame key\n"
	)
	for description, want := range map[string]map[string]string{
		"a.record|b.record":                       {"a": "header h264 aac\n" + both, "b": "header h264 aac\n" + both},
		"[select=a:label=x]a.record|b.record":     {"a": "x aac\n" + video, "b": "header h264 aac\n" + both},
		`[select=\'v,a\':f=record]a.record`:       {"a": "header h264 aac\n" + both},
		"[use_fifo=1:select=v]a.record":           {"a": "header h264\n" + video},
		"[onfail=ignore]none/a.record | b.record": {"b": "header h264 aac\n" + both},
	} {
		t.Chdir(t.TempDir())
		out, err := formattest.StartStreams(t, "tee", description, nil, avcodec.H264, avcodec.AAC)
		if err != nil {
			t.Errorf("%s: %v", description, err)
			continue
		}
		if err := formattest.WriteStreams(out, 1, nil); err != nil {
			t.Errorf("%s: %v", description, err)
		}
		for name, text := range want {
			if got, _ := os.ReadFile(name + ".record"); string(got) != text+"trailer\n" {
				t.Errorf("%s: got %q in %s, want %q", description, got, name, text)
			}
		}
	}
}

// TestFailure rejects a packet. The other outputs must continue if the user wants this.
func TestFailure(t *testing.T) {
	for _, test := range []struct {
		description string
		success     bool
	}{{"a.record|b.record", false}, {"[onfail=ignore]a.record|b.record", true}, {"[onfail=ignore]a.record", false}} {
		t.Chdir(t.TempDir())
		out, err := formattest.StartStreams(t, "tee", test.description, nil, avcodec.H264)
		if err != nil {
			t.Fatal(err)
		}
		recorder.Fail(1)
		err = formattest.WriteStreams(out, 3, nil)
		recorder.Fail(0)
		if (err == nil) != test.success {
			t.Errorf("%s: got the error %v", test.description, err)
		}
		if got, _ := os.ReadFile("b.record"); test.success && strings.Count(string(got), "frame") != 3 {
			t.Errorf("%s: got %q", test.description, got)
		}
	}
}

// TestIncorrectDescriptions examines descriptions that are not correct.
func TestIncorrectDescriptions(t *testing.T) {
	directory := t.TempDir()
	for _, options := range []string{
		"[f=record", "[f=]", "[unknown=1]", "[select=q]", "[bsfs=unknown]", "[bsfsx=null]", "[onfail=maybe]", "[use_fifo=2]",
	} {
		description := options + filepath.Join(directory, "a.record")
		if _, err := formattest.StartStreams(t, "tee", description, nil, avcodec.H264); err == nil {
			t.Errorf("%s: got no error", description)
		}
	}
}
