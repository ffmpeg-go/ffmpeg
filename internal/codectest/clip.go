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

package codectest

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// Clip is a video stream that a test makes. The parameters can have a size, a tag and extradata.
type Clip struct {
	avcodec.Parameters
	Packets [][]byte
	// HasIndex tells the decoder that only the first packet is a key frame. If it is false, the C version gets key frames only.
	HasIndex bool
	// Options are the options of the decoder.
	Options map[string]string
}

// NewClip makes a stream without packets.
//
// Parameters:
//   - id: the codec.
//   - tag: the four characters of the codec in an AVI file.
//   - width, height: the size of the frames.
func NewClip(id avcodec.ID, tag string, width, height int) *Clip {
	return &Clip{Parameters: avcodec.Parameters{
		Type: avcodec.Video, ID: id, Tag: binary.LittleEndian.Uint32([]byte(tag)), Width: width, Height: height,
	}}
}

// AVI returns an AVI file with the stream, for the C version.
func (c *Clip) AVI() []byte {
	order := binary.LittleEndian
	words := func(values ...int) (data []byte) {
		for _, v := range values {
			data = order.AppendUint32(data, uint32(v))
		}
		return data
	}
	// chunk returns a part of the file, which has a name and a size.
	chunk := func(name string, parts ...[]byte) []byte {
		data := append([]byte(name), 0, 0, 0, 0)
		for _, p := range parts {
			data = append(data, p...)
		}
		order.PutUint32(data[4:], uint32(len(data)-8))
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		return data
	}
	const rate, planesAndBits = 25, 1 | 24<<16
	tag, count, size := int(c.Tag), len(c.Packets), c.Width|c.Height<<16
	header := chunk("avih", words(1e6/rate, 0, 0, 0, count, 0, 1, 0, c.Width, c.Height, 0, 0, 0, 0))
	stream := chunk("strh", []byte("vids"), words(tag, 0, 0, 0, 1, rate, 0, count, 0, -1, 0, 0, size))
	format := chunk("strf", words(40+len(c.Extradata), c.Width, c.Height, planesAndBits, tag, 0, 0, 0, 0, 0), c.Extradata)
	packets := [][]byte{[]byte("movi")}
	for _, p := range c.Packets {
		packets = append(packets, chunk("00dc", p))
	}
	var index []byte
	if c.HasIndex {
		const keyFrame = 0x10
		at := len(packets[0]) // The position of the packet in the list.
		for i, p := range packets[1:] {
			flags := 0
			if i == 0 {
				flags = keyFrame
			}
			index = append(index, "00dc"...)
			index = append(index, words(flags, at, len(c.Packets[i]))...)
			at += len(p)
		}
		index = chunk("idx1", index)
	}
	return chunk("RIFF", []byte("AVI "),
		chunk("LIST", []byte("hdrl"), header, chunk("LIST", []byte("strl"), stream, format)), chunk("LIST", packets...), index)
}

// Decode decodes the stream. Refer to [DecodeVideo].
//
// Parameters:
//   - tb: the test.
//   - emit: the function that gets each frame.
func (c *Clip) Decode(tb testing.TB, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	return c.decode(tb, avcodec.Packet{}, emit)
}

// decode is Decode for packets with properties.
//
// Parameters:
//   - tb, emit: refer to Decode.
//   - properties: the packet that gives the properties of all packets.
func (c *Clip) decode(tb testing.TB, properties avcodec.Packet, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(c.ID)
	if err != nil {
		tb.Fatal(err)
	}
	stream := c.Parameters
	decoder, err := avcodec.OpenDecoder(descriptor, &stream, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(c.Options))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	for i, p := range c.Packets {
		packet := properties
		packet.Data, packet.Key = p, c.HasIndex && i == 0
		if decoder.Decode(&packet, emit) != nil {
			failed++
		}
	}
	// Some decoders find an error only after the last packet.
	if err := decoder.Decode(nil, emit); errors.Is(err, avutil.ErrInvalidData) {
		failed++
	} else if err != nil {
		tb.Fatal(err)
	}
	return failed
}

// CheckDiscard makes sure that the user does not get the frames of packets with the property Discard.
//
// Parameters:
//   - tb: the test.
func (c *Clip) CheckDiscard(tb testing.TB) {
	tb.Helper()
	failed := c.decode(tb, avcodec.Packet{Discard: true}, func(f *avutil.Frame) error {
		tb.Error("the decoder shows a frame")
		return nil
	})
	if failed != 0 {
		tb.Errorf("%d packets failed", failed)
	}
}

// Summary describes the frames of the stream in one line. Refer to [VideoSummary].
//
// Parameters:
//   - tb: the test.
func (c *Clip) Summary(tb testing.TB) string {
	tb.Helper()
	return summary(func(emit func(*avutil.Frame) error) { c.Decode(tb, emit) })
}

// Compare compares the samples of all frames with those of the C version. It skips the test if there is no C version.
//
// Parameters:
//   - t: the test.
//   - arguments: more arguments for the C version.
func (c *Clip) Compare(t *testing.T, arguments ...string) {
	t.Helper()
	compare(t, "avi", c.AVI(), arguments, func(emit func(*avutil.Frame) error) { c.Decode(t, emit) })
}

// compare does the work of [Clip.Compare] and [CompareVideo].
//
// Parameters:
//   - t, arguments: refer to CompareVideo.
//   - format: the name of the container.
//   - data: the file.
//   - decode: calls a function for each frame.
func compare(t *testing.T, format string, data []byte, arguments []string, decode func(emit func(*avutil.Frame) error)) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	arguments = append(arguments, "-threads", "1", "-f", format, "-i", file, "-fps_mode", "passthrough", "-noautoscale")
	want := reftest.FFmpeg(t, append(arguments, "-f", "rawvideo", "-")...)
	var got []byte
	decode(func(f *avutil.Frame) error {
		got = AppendImage(got, f)
		return nil
	})
	if string(got) == string(want) {
		return
	}
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	t.Errorf("got %d bytes, want %d bytes; the first difference is at byte %d", len(got), len(want), at)
}
