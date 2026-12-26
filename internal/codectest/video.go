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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// AppendImage adds the visible rows of all planes to data. The raw video of FFmpeg has the same order.
//
// Parameters:
//   - data: the memory that the function extends.
//   - f: the image.
func AppendImage(data []byte, f *avutil.Frame) []byte {
	descriptor := f.PixelFormat.Descriptor()
	sizes, err := avutil.ImageLinesizes(f.PixelFormat, f.Width)
	if err != nil {
		panic(err) // A decoder gives only images with a correct size.
	}
	for plane := range descriptor.Planes() {
		for y := range descriptor.PlaneHeight(plane, f.Height) {
			data = append(data, f.Data[plane][y*f.Linesize[plane]:][:sizes[plane]]...)
		}
	}
	return data
}

// ivfSignature is at the start of each IVF file.
const ivfSignature = "DKIF"

// packetsOf divides a stream into packets.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream without a container, or an IVF file.
func packetsOf(tb testing.TB, id avcodec.ID, data []byte) (packets [][]byte) {
	tb.Helper()
	const header, packetHeader = 32, 12
	if !bytes.HasPrefix(data, []byte(ivfSignature)) || len(data) < header {
		return Parse(tb, id, data, 4096)
	}
	for data = data[header:]; len(data) > packetHeader; {
		size := min(uint64(binary.LittleEndian.Uint32(data)), uint64(len(data)-packetHeader))
		data = data[packetHeader:]
		packets, data = append(packets, data[:size:size]), data[size:]
	}
	return packets
}

// AppendIVF adds packets to an IVF file. Codecs without a format for raw streams use such files.
//
// Parameters:
//   - file: the file, or nil to start a new file.
//   - tag: the four characters of the codec.
//   - packets: the packets.
func AppendIVF(file []byte, tag string, packets ...[]byte) []byte {
	order := binary.LittleEndian
	if len(file) == 0 {
		file = order.AppendUint16(append(file, ivfSignature...), 0)
		file = append(order.AppendUint16(file, 32), tag...)
		file = order.AppendUint32(file, 16|16<<16) // The decoder gets the correct size from the stream.
		file = append(order.AppendUint32(order.AppendUint32(file, 25), 1), make([]byte, 8)...)
	}
	for _, p := range packets {
		file = order.AppendUint32(file, uint32(len(p)))
		file = append(order.AppendUint64(file, 0), p...)
	}
	return file
}

// DecodeVideo decodes a stream.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream without a container, or an IVF file.
//   - emit: the function that gets each frame.
//
// The result is the number of packets that the decoder could not decode.
func DecodeVideo(tb testing.TB, id avcodec.ID, data []byte, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	return decodeVideo(tb, id, data, avcodec.Packet{}, emit)
}

// decodeVideo is [DecodeVideo] for packets with properties.
//
// Parameters:
//   - tb, id, data, emit: refer to DecodeVideo.
//   - properties: the packet that gives the properties of all packets.
func decodeVideo(tb testing.TB, id avcodec.ID, data []byte, properties avcodec.Packet, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(id)
	if err != nil {
		tb.Fatal(err)
	}
	stream := avcodec.Parameters{Type: avcodec.Video, ID: id}
	if bytes.HasPrefix(data, []byte(ivfSignature)) && len(data) > 16 { // Some codecs do not have the size in the stream.
		stream.Width, stream.Height = int(binary.LittleEndian.Uint16(data[12:])), int(binary.LittleEndian.Uint16(data[14:]))
	}
	decoder, err := avcodec.OpenDecoder(descriptor, &stream, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	for _, p := range packetsOf(tb, id, data) {
		packet := properties
		packet.Data = p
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
//   - id: the codec.
//   - data: the stream.
func CheckDiscard(tb testing.TB, id avcodec.ID, data []byte) {
	tb.Helper()
	failed := decodeVideo(tb, id, data, avcodec.Packet{Discard: true}, func(f *avutil.Frame) error {
		tb.Error("the decoder shows a frame")
		return nil
	})
	if failed != 0 {
		tb.Errorf("%d packets failed", failed)
	}
}

// CheckRecord decodes a stream with the size before each unit and the parameter sets in a record. MP4 files have this form. The frames
// must be the same as those of the stream with start codes.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream with start codes.
//   - record: the record.
func CheckRecord(tb testing.TB, id avcodec.ID, data, record []byte) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(id)
	if err != nil {
		tb.Fatal(err)
	}
	decoder, err := descriptor.New(&avcodec.Parameters{ID: id, Extradata: record}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	var got, want []byte
	add := func(to *[]byte) func(f *avutil.Frame) error {
		return func(f *avutil.Frame) error {
			*to = AppendImage(*to, f)
			return nil
		}
	}
	for _, p := range Parse(tb, id, data, len(data)) {
		if err := decoder.Decode(&avcodec.Packet{Data: nal.AppendWithSizes(nil, p)}, add(&got)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := decoder.Decode(nil, add(&got)); err != nil {
		tb.Fatal(err)
	}
	if DecodeVideo(tb, id, data, add(&want)); !bytes.Equal(got, want) || len(got) == 0 {
		tb.Error("the frames are different")
	}
}

// VideoSummary decodes a stream and describes the result in one line: the pixel format and the size of the last frame, the
// number of frames, and the checksum of the samples.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream.
func VideoSummary(tb testing.TB, id avcodec.ID, data []byte) string {
	tb.Helper()
	var (
		format string
		image  []byte
		frames int
		sum    uint32
	)
	DecodeVideo(tb, id, data, func(f *avutil.Frame) error {
		format = fmt.Sprintf("%s %dx%d", f.PixelFormat, f.Width, f.Height)
		image = AppendImage(image[:0], f)
		sum = crc32.Update(sum, crc32.IEEETable, image)
		frames++
		return nil
	})
	return fmt.Sprintf("%s %d %08x", format, frames, sum)
}

// CompareVideo compares the samples of all frames with those of the C version. It skips the test if there is no C version.
//
// Parameters:
//   - t: the test.
//   - id: the codec.
//   - data: the stream without a container, or an IVF file.
//   - arguments: more arguments for the C version.
func CompareVideo(t *testing.T, id avcodec.ID, data []byte, arguments ...string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	format := string(id) // The format of a stream without a container usually has the same name.
	switch {
	case bytes.HasPrefix(data, []byte(ivfSignature)):
		format = "ivf"
	case id == avcodec.MPEG1Video || id == avcodec.MPEG2Video:
		format = "mpegvideo"
	}
	arguments = append(arguments, "-threads", "1", "-f", format, "-i", file, "-fps_mode", "passthrough", "-noautoscale")
	want := reftest.FFmpeg(t, append(arguments, "-f", "rawvideo", "-")...)
	var got []byte
	DecodeVideo(t, id, data, func(f *avutil.Frame) error {
		got = AppendImage(got, f)
		return nil
	})
	if bytes.Equal(got, want) {
		return
	}
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	t.Errorf("got %d bytes, want %d bytes; the first difference is at byte %d", len(got), len(want), at)
}

// CheckVideoList decodes the files of a directory and compares each result with a line of a list. A line has the name of the
// file and the result of [VideoSummary].
//
// Parameters:
//   - t: the test.
//   - id: the codec.
//   - directory: the directory with the files.
//   - list: the lines.
func CheckVideoList(t *testing.T, id avcodec.ID, directory, list string) {
	for line := range strings.Lines(list) {
		name, want, _ := strings.Cut(strings.TrimSpace(line), " ")
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil {
				t.Fatal(err)
			}
			if got := VideoSummary(t, id, data); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			t.Run("reference", func(t *testing.T) { CompareVideo(t, id, data) })
		})
	}
}
