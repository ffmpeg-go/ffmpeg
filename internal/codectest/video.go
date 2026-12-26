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
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// AppendImage adds the visible rows of all planes to data, and the palette if there is one. The raw video of FFmpeg has the same order.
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
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		const paletteSize = 1024
		data = append(data, f.Data[1][:paletteSize]...)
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
	if !bytes.HasPrefix(data, []byte(ivfSignature)) {
		return Parse(tb, id, data, 4096)
	}
	for data = data[min(header, len(data)):]; len(data) > packetHeader; {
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
	return newClip(tb, id, data).Decode(tb, emit)
}

// newClip returns a stream without a container, or the contents of an IVF file.
//
// Parameters: refer to DecodeVideo.
func newClip(tb testing.TB, id avcodec.ID, data []byte) *Clip {
	tb.Helper()
	clip := &Clip{Parameters: avcodec.Parameters{Type: avcodec.Video, ID: id}, Packets: packetsOf(tb, id, data)}
	if bytes.HasPrefix(data, []byte(ivfSignature)) && len(data) > 16 { // Some codecs do not have the size in the stream.
		clip.Width, clip.Height = int(binary.LittleEndian.Uint16(data[12:])), int(binary.LittleEndian.Uint16(data[14:]))
	}
	return clip
}

// CheckDiscard is [Clip.CheckDiscard] for a stream without a container, or an IVF file.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream.
func CheckDiscard(tb testing.TB, id avcodec.ID, data []byte) {
	tb.Helper()
	newClip(tb, id, data).CheckDiscard(tb)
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
	return summary(func(emit func(*avutil.Frame) error) { DecodeVideo(tb, id, data, emit) })
}

// summary makes the description of [VideoSummary].
//
// Parameters:
//   - decode: calls a function for each frame.
func summary(decode func(emit func(*avutil.Frame) error)) string {
	var (
		format string
		image  []byte
		frames int
		sum    uint32
	)
	decode(func(f *avutil.Frame) error {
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
	format := string(id) // The format of a stream without a container usually has the same name.
	switch {
	case bytes.HasPrefix(data, []byte(ivfSignature)):
		format = "ivf"
	case id == avcodec.MPEG1Video || id == avcodec.MPEG2Video:
		format = "mpegvideo"
	}
	compare(t, format, data, arguments, func(emit func(*avutil.Frame) error) { DecodeVideo(t, id, data, emit) })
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
