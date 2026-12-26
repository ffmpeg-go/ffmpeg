// Metadata test
// Copyright (c) 2025 Romain Beauxis
//
// Permission is hereby granted, free of charge, to any person
// obtaining a copy of this software and associated documentation
// files (the "Software"), to deal in the Software without
// restriction, including without limitation the rights to use, copy,
// modify, merge, publish, distribute, sublicense, and/or sell copies
// of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be
// included in all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
// EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND
// NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT
// HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY,
// WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
// DEALINGS IN THE SOFTWARE.

// Ported to Go from tests/api/api-dump-stream-meta-test.c in FFmpeg 9.1.

// Command streammeta shows the packets, the frames and the changes of the metadata of a file with one stream. The FATE tests
// of FFmpeg use it.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// text returns the metadata in one line.
//
// Parameters:
//   - tags: the metadata.
func text(tags *avutil.Dict) string {
	escape := strings.NewReplacer("\\", "\\\\", "=", "\\=", ":", "\\:")
	var parts []string
	for key, value := range tags.All() {
		parts = append(parts, escape.Replace(key)+"="+escape.Replace(value))
	}
	if len(parts) == 0 {
		return "N/A"
	}
	return strings.Join(parts, ":")
}

// timeText returns a time, or a text if it is not known.
//
// Parameters:
//   - time: the time.
func timeText(time int64) string {
	if time == avutil.NoTimestamp {
		return "NOPTS"
	}
	return strconv.FormatInt(time, 10)
}

// dump writes the metadata of a file.
//
// Parameters:
//   - path: the name of the file.
func dump(path string) error {
	in, err := avformat.OpenInput(path, avformat.InputOptions{})
	if err != nil {
		return err
	}
	defer in.Close()
	if len(in.Streams) != 1 {
		return errors.New("the file must have one stream")
	}
	s := in.Streams[0]
	fmt.Printf("Stream ID: 0, codec name: %s, metadata: %s\n", s.ID, text(&s.Metadata))
	descriptor, err := avcodec.FindDecoder(s.ID)
	if err != nil {
		return err
	}
	decoder, err := avcodec.OpenDecoder(descriptor, &s.Parameters, avutil.Rational{}, avutil.NewOptions(nil))
	if err != nil {
		return err
	}
	defer avcodec.Close(decoder)
	for {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			return err
		}
		fmt.Printf("Stream ID: %d, packet PTS: %s, packet DTS: %s\n", p.Stream, timeText(p.PTS), timeText(p.DTS))
		if s.MetadataUpdated {
			fmt.Printf("Stream ID: %d, new metadata: %s\n", p.Stream, text(&s.Metadata))
			s.MetadataUpdated = false
		}
		err := decoder.Decode(&p, func(f *avutil.Frame) error {
			fmt.Printf("Stream ID: %d, frame PTS: %s, metadata: %s\n", p.Stream, timeText(f.PTS), text(&f.Metadata))
			return nil
		})
		p.Release()
		if err != nil {
			return err
		}
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "the command needs the name of a file")
		os.Exit(1)
	}
	if err := dump(os.Args[1]); err != io.EOF {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
