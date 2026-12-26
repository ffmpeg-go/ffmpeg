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

// Package formattest contains the functions that the tests of the file formats have in common.
package formattest

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// File is the contents of a file for a test.
type File struct {
	Setup   func(out *avformat.Output) // Adds the streams and the metadata.
	Packets []avcodec.Packet           // The times are in the time base that the function Setup gives.
	Options map[string]string          // The options of the muxer.
}

// Write makes a file. The file does not depend on the version of the program.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the format.
//   - f: the contents.
func Write(tb testing.TB, format string, f File) []byte {
	tb.Helper()
	descriptor, err := avformat.MuxerByName(format)
	if err != nil {
		tb.Fatal(err)
	}
	file := &testmedia.Memory{}
	out := avformat.NewOutput(file, descriptor)
	out.BitExact = true
	f.Setup(out)
	var bases []avutil.Rational
	for _, s := range out.Streams {
		bases = append(bases, s.TimeBase)
	}
	if err := out.WriteHeader(f.Options); err != nil {
		tb.Fatal(err)
	}
	for _, p := range f.Packets {
		shared := p.Share() // The output releases the packet.
		shared.Rescale(bases[p.Stream], out.Streams[p.Stream].TimeBase)
		if err := out.WritePacket(shared); err != nil {
			tb.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		tb.Fatal(err)
	}
	return file.Data
}

// Read opens a file and reads all its packets.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the format, or empty to find it from the data.
//   - data: the file.
//   - options: the options of the demuxer. The map can be nil.
func Read(tb testing.TB, format string, data []byte, options map[string]string) (*avformat.Input, []*avcodec.Packet) {
	tb.Helper()
	return ReadUntil(tb, format, data, options, io.EOF)
}

// ReadUntil opens a file and reads its packets until an error occurs. Some demuxers of FFmpeg report an error at the end of a
// correct file.
//
// Parameters:
//   - tb, format, data, options: refer to [Read].
//   - end: the correct error.
func ReadUntil(tb testing.TB, format string, data []byte, options map[string]string, end error) (*avformat.Input, []*avcodec.Packet) {
	tb.Helper()
	in, err := open(format, &testmedia.Memory{Data: data}, options)
	if err != nil {
		tb.Fatal(err)
	}
	packets, err := readAll(in, -1)
	if !errors.Is(err, end) {
		tb.Fatal(err)
	}
	return in, packets
}

// Copy returns a file with the same streams and packets as an input.
//
// Parameters:
//   - in: the input.
//   - packets: the packets of the input.
//   - options: the options of the muxer.
func Copy(in *avformat.Input, packets []*avcodec.Packet, options map[string]string) File {
	f := File{Options: options, Setup: func(out *avformat.Output) {
		for _, s := range in.Streams {
			copied := out.AddStream(s.Parameters, s.TimeBase)
			copied.AverageRate, copied.Disposition = s.AverageRate, s.Disposition
			copied.Metadata.Merge(&s.Metadata)
		}
	}}
	for _, p := range packets {
		f.Packets = append(f.Packets, *p)
	}
	return f
}

// Load returns the contents of a file in the directory testdata.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file.
func Load(tb testing.TB, name string) []byte {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

// CheckReference reads a file in the directory testdata and compares the results with those of FFmpeg. They are in a file
// with the same name and the extension ".txt". Refer to [Describe].
//
// Parameters:
//   - t: the test.
//   - format: the name of the format, or empty to find it from the data.
//   - name: the name of the file.
func CheckReference(t *testing.T, format, name string) {
	t.Helper()
	CheckReferenceUntil(t, format, name, io.EOF)
}

// CheckReferenceUntil does the same as [CheckReference] for a file that ends with a different error.
//
// Parameters:
//   - t, format, name: refer to [CheckReference].
//   - end: refer to [ReadUntil].
func CheckReferenceUntil(t *testing.T, format, name string, end error) {
	t.Helper()
	got := Describe(ReadUntil(t, format, Load(t, name), nil, end))
	if want := string(Load(t, name+".txt")); got != want {
		t.Errorf("%s: got\n%swant\n%s", name, got, want)
	}
}

// CheckFiles does the same as [CheckReference] for some files. It also reads the files with errors in them.
//
// Parameters:
//   - t: the test.
//   - format: the name of the format, or empty to find it from the data.
//   - names: the names of the files.
func CheckFiles(t *testing.T, format string, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			CheckReference(t, format, name)
			Damage(t, format, Load(t, name), nil)
		})
	}
}

// CheckCopy copies the packets and the metadata of files to new files. FFmpeg made the files, and the new files must be equal
// to them.
//
// Parameters:
//   - t: the test.
//   - format: the name of the format.
//   - options: the options of the muxer. The map can be nil.
//   - names: the names of the files in the directory testdata.
func CheckCopy(t *testing.T, format string, options map[string]string, names ...string) {
	t.Helper()
	for _, name := range names {
		want := Load(t, name)
		in, packets := Read(t, format, want, nil)
		f := Copy(in, packets, options)
		addStreams := f.Setup
		f.Setup = func(out *avformat.Output) {
			addStreams(out)
			out.Metadata.Merge(&in.Metadata)
		}
		if got := Write(t, format, f); !bytes.Equal(got, want) {
			t.Errorf("%s: got %d bytes, want %d equal bytes: %.200q", name, len(got), len(want), got)
		}
	}
}

// CheckRemux copies a file to a different file as "ffmpeg -i FILE -map 0 -c copy -bitexact" does it. Then it compares the
// checksum of the result.
//
// Parameters:
//   - t: the test.
//   - format: the name of the new format.
//   - options: the options of the muxer. The map can be nil.
//   - name: the name of the file in the directory testdata.
//   - want: the MD5 checksum of the file that FFmpeg makes.
func CheckRemux(t *testing.T, format string, options map[string]string, name, want string) {
	t.Helper()
	if got := remux(t, format, options, "", Load(t, name), nil); got != want {
		t.Errorf("%s: incorrect file with the checksum %s", name, got)
	}
}

// remux copies a file to a different format. It returns the MD5 checksum of the result.
//
// Parameters:
//   - t: the test.
//   - format: the name of the new format.
//   - options: the options of the muxer. The map can be nil.
//   - from: the name of the format of the file, or empty to find it from the data.
//   - data: the file.
//   - prepare: changes the input before the copy, or is nil.
func remux(t *testing.T, format string, options map[string]string, from string, data []byte, prepare func(*avformat.Input)) string {
	t.Helper()
	in, err := open(from, &testmedia.Memory{Data: data}, nil)
	if err != nil {
		t.Error(err)
		return ""
	}
	defer in.Close()
	packets, _ := readAll(in, -1) // Some files end with an error. The checksum shows if packets are missing.
	if prepare != nil {
		prepare(in)
	}
	f := Copy(in, packets, options)
	addStreams := f.Setup
	f.Setup = func(out *avformat.Output) {
		addStreams(out)
		out.Metadata.Merge(&in.Metadata)
		out.Metadata.Delete("creation_time")
		out.Metadata.Delete("encoder")
		out.Chapters = in.Chapters
		out.Duration = in.Duration()
		for i, s := range in.Streams {
			if s.Duration > 0 {
				out.Streams[i].Duration = s.Duration
			}
			out.Streams[i].SampleAspect = s.SampleAspect
			if s.Aspect.Num != 0 {
				out.Streams[i].SampleAspect = s.Aspect
			}
		}
	}
	sum := md5.Sum(Write(t, format, f))
	return hex.EncodeToString(sum[:])
}

// open opens a file.
//
// Parameters:
//   - format: refer to [Read].
//   - file: the file.
//   - options: refer to [Read].
func open(format string, file avformat.Resource, options map[string]string) (*avformat.Input, error) {
	o, err := inputOptions(format, options)
	if err != nil {
		return nil, err
	}
	return avformat.NewInput(file, "", o)
}

// inputOptions returns the options to open a file. They also permit the formats that are experimental.
//
// Parameters:
//   - format, options: refer to [Read].
func inputOptions(format string, options map[string]string) (o avformat.InputOptions, err error) {
	o.Private = map[string]string{"strict": "experimental"}
	maps.Copy(o.Private, options)
	if format != "" {
		o.Format, err = avformat.DemuxerByName(format)
	}
	return o, err
}

// readAll reads packets until an error occurs.
//
// Parameters:
//   - in: the file.
//   - most: the largest number of packets, or a negative number.
func readAll(in *avformat.Input, most int) (packets []*avcodec.Packet, err error) {
	for ; most != 0; most-- {
		p := &avcodec.Packet{}
		if err := in.ReadPacket(p); err != nil {
			return packets, err
		}
		packets = append(packets, p)
	}
	return packets, errors.New("the file has too many packets")
}

// CheckDamaged reads a file that can have errors. The demuxer must not fail with a panic, and the file must have an end.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the format.
//   - data: the file.
//   - pipe: true if the demuxer cannot go to a different position.
func CheckDamaged(tb testing.TB, format string, data []byte, pipe bool) {
	tb.Helper()
	in, err := open(format, &testmedia.Memory{Data: data, Pipe: pipe}, nil)
	if err != nil {
		return
	}
	defer in.Close()
	most := len(data) + 1000
	if packets, _ := readAll(in, most); len(packets) == most {
		tb.Fatalf("a file of %d bytes gives %d packets", len(data), most)
	}
	if pipe {
		return
	}
	for _, time := range []int64{1_000_000, 0, 100_000} {
		if in.SeekTo(time) == nil {
			readAll(in, 10)
		}
	}
}

// Damage reads many copies of a file with errors at different positions.
//
// Parameters:
//   - t: the test.
//   - format: the name of the format.
//   - file: the correct file.
//   - repair: corrects the checksums, so that the demuxer reads the data with the errors. It can be nil.
func Damage(t *testing.T, format string, file []byte, repair func([]byte)) {
	damage(t, format, file, repair, 400)
}

// damage does the work of [Damage].
//
// Parameters:
//   - t: the test.
//   - format: the name of the format.
//   - file: the correct file.
//   - repair: corrects the checksums. It can be nil.
//   - copies: the number of copies.
func damage(t *testing.T, format string, file []byte, repair func([]byte), copies int) {
	random := rand.New(rand.NewPCG(1, 2))
	for i := range copies {
		data := append([]byte(nil), file...)
		for range 1 + i%4 {
			// Most errors must be in the headers, because they have the largest effect.
			at := random.IntN(len(data))
			if i%2 == 0 {
				at = random.IntN(min(len(data), 1000))
			}
			data[at] = byte(random.Uint32())
		}
		if i%5 == 0 {
			data = data[:random.IntN(len(data))]
		}
		if repair != nil && i%6 < 4 {
			repair(data)
		}
		CheckDamaged(t, format, data, i%3 == 0)
	}
}

// Fuzz reads files that the fuzzer makes.
//
// Parameters:
//   - f: the test.
//   - format: the name of the format.
//   - repair: corrects the checksums. It can be nil.
//   - files: correct files.
func Fuzz(f *testing.F, format string, repair func([]byte), files ...[]byte) {
	for _, file := range files {
		f.Add(file, false)
		f.Add(file, true)
	}
	f.Fuzz(func(t *testing.T, data []byte, pipe bool) {
		if repair != nil {
			data = append([]byte(nil), data...)
			repair(data)
		}
		CheckDamaged(t, format, data, pipe)
	})
}

// BenchmarkRead measures the speed of a demuxer.
//
// Parameters:
//   - b: the test.
//   - format: the name of the format.
//   - file: the file.
func BenchmarkRead(b *testing.B, format string, file []byte) {
	b.SetBytes(int64(len(file)))
	b.ReportAllocs()
	for b.Loop() {
		in, err := open(format, &testmedia.Memory{Data: file}, nil)
		if err != nil {
			b.Fatal(err)
		}
		var p avcodec.Packet
		for in.ReadPacket(&p) == nil {
			p.Release()
		}
	}
}

// BenchmarkWrite measures the speed of a muxer.
//
// Parameters:
//   - b: the test.
//   - format: the name of the format.
//   - f: the contents of the file.
func BenchmarkWrite(b *testing.B, format string, f File) {
	size := 0
	for _, p := range f.Packets {
		size += len(p.Data)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		Write(b, format, f)
	}
}

// Packets returns packets with different contents and equal durations.
//
// Parameters:
//   - stream: the number of the stream.
//   - count: the number of packets.
//   - duration: the duration of each packet in the time base of the stream.
//   - data: returns the contents of a packet. The second result is true if a decoder can start with the packet.
func Packets(stream, count int, duration int64, data func(i int) ([]byte, bool)) []avcodec.Packet {
	packets := make([]avcodec.Packet, count)
	for i := range packets {
		time := int64(i) * duration
		p := avcodec.Packet{Stream: stream, PTS: time, DTS: time, Duration: duration}
		p.Data, p.Key = data(i)
		packets[i] = p
	}
	return packets
}

// Next reads one packet. The test stops if there is no packet.
//
// Parameters:
//   - tb: the test.
//   - in: the input.
func Next(tb testing.TB, in *avformat.Input) *avcodec.Packet {
	tb.Helper()
	p := &avcodec.Packet{}
	if err := in.ReadPacket(p); err != nil {
		tb.Fatal(err)
	}
	return p
}
