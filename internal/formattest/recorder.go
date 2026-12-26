// An output format that shows its packets as text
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

package formattest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Recorder is a format that writes one line of text for the header, for each packet and for the trailer. It shows what a muxer such
// as "tee" sends to the format inside it. The name of the format and its extension is "record".
type Recorder struct {
	failures atomic.Int64 // The number of packets that the format rejects from now on.
}

// Register adds the format. Call it one time, before the tests.
func (r *Recorder) Register() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "record", LongName: "Text", Extensions: []string{"record"}, Options: []string{"label"}},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264,
		New: func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
			return &recording{r, out, options.String("label", "header")}, options.Err()
		},
	})
}

// Fail makes the format reject the subsequent packets.
//
// Parameters:
//   - count: the number of packets.
func (r *Recorder) Fail(count int) { r.failures.Store(int64(count)) }

// recording is the muxer of [Recorder].
type recording struct {
	recorder *Recorder
	out      *avformat.Output
	label    string
}

// WriteHeader implements [avformat.Muxer].
func (r *recording) WriteHeader() error {
	r.out.Writer.WriteString(r.label)
	for _, s := range r.out.Streams {
		r.out.Writer.WriteString(" " + string(s.ID))
	}
	r.out.Writer.WriteString("\n")
	return nil
}

// WritePacket implements [avformat.Muxer].
func (r *recording) WritePacket(p *avcodec.Packet) error {
	if r.recorder.failures.Add(-1) >= 0 {
		return &os.PathError{Op: "write", Path: r.out.Address, Err: errors.New("the test rejects the packet")}
	}
	key := ""
	if p.Key {
		key = " key"
	}
	r.out.Writer.WriteString(fmt.Sprintf("%d %d %s%s\n", p.Stream, p.DTS, p.Data, key))
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (r *recording) WriteTrailer() error {
	r.out.Writer.WriteString("trailer\n")
	return nil
}

// FrameRate is the number of frames in a second in each stream from [StartStreams].
const FrameRate = 25

// StartStreams starts an output with streams that are not real, and writes the header.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the muxer.
//   - address: the address of the output.
//   - options: the options of the muxer.
//   - ids: the codecs of the streams, H.264 or AAC.
func StartStreams(tb testing.TB, format, address string, options map[string]string, ids ...avcodec.ID) (*avformat.Output, error) {
	tb.Helper()
	muxer, err := avformat.MuxerByName(format)
	if err != nil {
		tb.Fatal(err)
	}
	out := avformat.NewOutput(nil, muxer)
	out.Address, out.BitExact, out.Warn = address, true, func(text string) { tb.Log(text) }
	for _, id := range ids {
		s := avcodec.Parameters{
			Type: avcodec.Audio, ID: id, SampleRate: 48000, Layout: avutil.DefaultLayout(2), FrameSize: 1920,
			Extradata: []byte{0x11, 0x90}, BitRate: 64_000,
		}
		if id == avcodec.H264 {
			// The configuration has short parameter sets for the profile 66.
			s = avcodec.Parameters{
				Type: avcodec.Video, ID: id, Width: 64, Height: 48, BitRate: 100_000,
				Extradata: []byte{1, 66, 0, 30, 0xFF, 0xE1, 0, 4, 0x67, 66, 0, 30, 1, 0, 2, 0x68, 0xCE},
			}
		}
		out.AddStream(s, avutil.Rational{Num: 1, Den: FrameRate})
	}
	return out, out.WriteHeader(options)
}

// WriteStreams writes frames to all streams, and completes the output. A video stream has a key frame every second.
//
// Parameters:
//   - out: the output from [StartStreams].
//   - count: the number of frames in each stream.
//   - each: the function calls it before each frame with its number. It can be nil.
func WriteStreams(out *avformat.Output, count int, each func(frame int)) error {
	for frame := range count {
		if each != nil {
			each(frame)
		}
		for i, s := range out.Streams {
			time := int64(frame)
			p := avcodec.Packet{Stream: i, PTS: time, DTS: time, Duration: 1, Data: []byte("frame")}
			p.Key = s.Type != avcodec.Video || frame%FrameRate == 0
			p.Rescale(avutil.Rational{Num: 1, Den: FrameRate}, s.TimeBase)
			if err := out.WritePacket(&p); err != nil {
				return errors.Join(err, out.Close())
			}
		}
	}
	return out.Close()
}

// ListFiles returns the paths and the sizes of the files in a directory.
//
// Parameters:
//   - tb: the test.
//   - directory: the directory.
func ListFiles(tb testing.TB, directory string) string {
	tb.Helper()
	var list strings.Builder
	err := filepath.Walk(directory, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			name, _ := filepath.Rel(directory, path)
			fmt.Fprintf(&list, "%s %d\n", filepath.ToSlash(name), info.Size())
		}
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
	return list.String()
}
