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
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Recording is an audio stream without a container. The program testdata/record.c makes it from a file.
type Recording struct {
	Decoder string // The name of the decoder.
	Stream  avcodec.Parameters
	Options map[string]string // The options of the decoder.
	Packets [][]byte
}

// ParseRecording reads a file from testdata/record.c.
//
// Parameters:
//   - file: the contents of the file.
func ParseRecording(file []byte) (*Recording, error) {
	line, data, _ := bytes.Cut(file, []byte("\n"))
	r := &Recording{Stream: avcodec.Parameters{Type: avcodec.Audio}}
	p := &r.Stream
	var header string
	n, err := fmt.Sscan(string(line), &r.Decoder, &p.Layout.Channels, &p.Layout.Mask, &p.SampleRate, &p.BitsPerCodedSample,
		&p.BlockAlign, &p.BitRate, &p.Tag, &header)
	if err != nil {
		return nil, fmt.Errorf("value %d of the first line: %w", n, err)
	}
	if p.Extradata, err = hex.DecodeString(strings.TrimPrefix(header, "-")); err != nil {
		return nil, err
	}
	r.Options = parseOptions(strings.Fields(string(line))[n:])
	d, err := avcodec.DecoderByName(r.Decoder)
	if err != nil {
		return nil, err
	}
	p.ID = d.ID
	for len(data) >= 4 {
		size := int(binary.LittleEndian.Uint32(data))
		if data = data[4:]; size > len(data) {
			return nil, fmt.Errorf("the packet %d is not complete", len(r.Packets))
		}
		r.Packets, data = append(r.Packets, data[:size:size]), data[size:]
	}
	return r, nil
}

// Decode decodes the stream. It returns the samples of all channels in turn, and one line that describes them. The program
// testdata/record.c writes the same line.
//
// Parameters:
//   - tb: the test.
func (r *Recording) Decode(tb testing.TB) (samples []byte, summary string) {
	tb.Helper()
	descriptor, err := avcodec.DecoderByName(r.Decoder)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := avcodec.OpenDecoder(descriptor, &r.Stream, avutil.Rational{}, avutil.NewOptions(r.Options))
	if err != nil {
		tb.Log(err)
		return nil, "open error"
	}
	defer avcodec.Close(d)
	frames, count, failures, channels, rate, format := 0, 0, 0, 0, 0, avutil.SampleNone
	add := func(f *avutil.Frame) error {
		format, channels, rate = f.SampleFormat, f.Layout.Channels, f.SampleRate
		planes, step := format.Planes(channels)
		size := format.Size() * step
		for i := range f.Samples {
			for p := range planes {
				samples = append(samples, f.Data[p][i*size:][:size]...)
			}
		}
		frames, count = frames+1, count+f.Samples
		return nil
	}
	decode := func(p *avcodec.Packet) {
		if err := d.Decode(p, add); err != nil {
			if failures++; failures < 5 {
				tb.Log(err)
			}
		}
	}
	for i, data := range r.Packets {
		decode(&avcodec.Packet{Data: slices.Clone(data), PTS: int64(i), DTS: int64(i)})
	}
	decode(nil)
	hash := fnv.New64a()
	hash.Write(samples)
	return samples, fmt.Sprintf("%s %d %d %d %d %d %016x", format, channels, rate, frames, count, failures, hash.Sum64())
}

// CheckRecordings decodes all recorded streams in a directory and compares the samples with those of the C version. If the
// samples are different, it shows the position of the first difference and the largest one.
//
// Parameters:
//   - t: the test.
//   - directory: the directory with the files from testdata/record.c.
func CheckRecordings(t *testing.T, directory string) {
	files, err := filepath.Glob(filepath.Join(directory, "*.stream"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no streams in %s: %v", directory, err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(file, ".stream")
		t.Run(filepath.Base(name), func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			line, err := os.ReadFile(name + ".sum")
			if err != nil {
				t.Fatal(err)
			}
			r, err := ParseRecording(data)
			if err != nil {
				t.Skip(err)
			}
			got, summary := r.Decode(t)
			if want := strings.TrimSpace(string(line)); summary != want {
				t.Errorf("got  %s\nwant %s", summary, want)
				if samples, err := os.ReadFile(name + ".raw"); err == nil {
					showDifference(t, summary, got, samples)
				}
			}
		})
	}
}

// showDifference describes the difference between two groups of samples.
//
// Parameters:
//   - t: the test.
//   - summary: the summary of the samples. It starts with the format and the number of channels.
//   - got, want: the samples.
func showDifference(t *testing.T, summary string, got, want []byte) {
	t.Helper()
	var name string
	var channels int
	if _, err := fmt.Sscan(summary, &name, &channels); err != nil || channels == 0 {
		return
	}
	format, err := avutil.ParseSampleFormat(name)
	if err != nil {
		return
	}
	format = format.Packed()
	size, different, first, largest := format.Size(), 0, -1, 0.0
	count := min(len(got), len(want)) / size
	for i := range count {
		a, b := got[i*size:][:size], want[i*size:][:size]
		if bytes.Equal(a, b) {
			continue
		}
		if first < 0 {
			first = i
			t.Logf("the first difference is at sample %d of channel %d: got %v, want %v", i/channels, i%channels, value(format, a), value(format, b))
		}
		different++
		largest = max(largest, math.Abs(value(format, a)-value(format, b)))
	}
	t.Logf("%d of %d samples are different, by %g at most", different, count, largest)
}

// value returns a sample as a number.
//
// Parameters:
//   - format: the format of the sample.
//   - data: the bytes of the sample.
func value(format avutil.SampleFormat, data []byte) float64 {
	switch format {
	case avutil.SampleU8:
		return float64(data[0])
	case avutil.SampleS16:
		return float64(int16(binary.LittleEndian.Uint16(data)))
	case avutil.SampleS32:
		return float64(int32(binary.LittleEndian.Uint32(data)))
	case avutil.SampleFloat:
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))
	default:
		return math.Float64frombits(binary.LittleEndian.Uint64(data))
	}
}

// readRecordings reads all recorded streams in a directory.
//
// Parameters:
//   - tb: the test.
//   - directory: refer to [CheckRecordings].
func readRecordings(tb testing.TB, directory string) (names []string, list []*Recording) {
	tb.Helper()
	files, err := filepath.Glob(filepath.Join(directory, "*.stream"))
	if err != nil || len(files) == 0 {
		tb.Fatalf("no streams in %s: %v", directory, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			tb.Fatal(err)
		}
		r, err := ParseRecording(data)
		if err != nil {
			tb.Fatal(err)
		}
		names, list = append(names, strings.TrimSuffix(filepath.Base(file), ".stream")), append(list, r)
	}
	return names, list
}

// FuzzRecordings gives changed packets and changed headers to the decoders of the recorded streams in a directory.
//
// Parameters:
//   - f: the test.
//   - directory: refer to [CheckRecordings].
func FuzzRecordings(f *testing.F, directory string) {
	_, list := readRecordings(f, directory)
	for i, r := range list {
		f.Add(byte(i), r.Stream.Extradata, r.Packets[0], r.Packets[len(r.Packets)-1])
	}
	f.Fuzz(func(t *testing.T, index byte, header, first, second []byte) {
		r := *list[int(index)%len(list)]
		r.Stream.Extradata, r.Packets = header, [][]byte{first, second, first}
		Summary(t, r.Decoder, &r.Stream, r.Packets, r.Options)
	})
}

// BenchmarkRecordings measures the speed of the decoders with the recorded streams in a directory.
//
// Parameters:
//   - b: the benchmark.
//   - directory: refer to [CheckRecordings].
func BenchmarkRecordings(b *testing.B, directory string) {
	names, list := readRecordings(b, directory)
	for i, r := range list {
		b.Run(names[i], func(b *testing.B) {
			descriptor, err := avcodec.DecoderByName(r.Decoder)
			if err != nil {
				b.Fatal(err)
			}
			d, err := descriptor.New(&r.Stream, avutil.NewOptions(r.Options))
			if err != nil {
				b.Fatal(err)
			}
			defer avcodec.Close(d)
			count := 0
			b.ReportAllocs()
			for b.Loop() {
				for _, data := range r.Packets {
					// CheckRecordings examines the errors. Here, they have no effect on the speed.
					_ = d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
						count += f.Samples * f.Layout.Channels
						return nil
					})
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(max(count, 1)), "ns/sample")
		})
	}
}

// CheckParser joins the packets of each recorded stream in a directory and compares the packets from the parser with them.
//
// Parameters:
//   - t: the test.
//   - directory: refer to [CheckRecordings].
func CheckParser(t *testing.T, directory string) {
	names, list := readRecordings(t, directory)
	for i, r := range list {
		data := bytes.Join(r.Packets, nil)
		for _, block := range []int{1, 7, 1000, len(data)} {
			got := Parse(t, r.Stream.ID, data, block)
			if !slices.EqualFunc(got, r.Packets, bytes.Equal) {
				t.Errorf("%s: the %d packets from blocks of %d bytes are different, want %d", names[i], len(got), block, len(r.Packets))
			}
		}
	}
}
