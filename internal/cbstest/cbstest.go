// Tests for the readers and writers of coded headers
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

// Package cbstest makes streams for the tests of the package cbs. The elements of the units are random. The reader of a codec
// makes the elements from random bits, and its writer makes a correct unit from the elements. Thus a test needs no sample,
// and it finds each syntax element that the reader and the writer handle differently.
package cbstest

import (
	"bytes"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// Generator makes the units of one stream.
type Generator struct {
	Random *rand.Rand

	reader, writer cbs.Codec
}

// NewGenerator makes a generator. It always makes the same units.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - id: the codec.
//   - seed: a number that selects the stream.
func NewGenerator(tb testing.TB, id avcodec.ID, seed uint64) *Generator {
	tb.Helper()
	g := &Generator{Random: rand.New(rand.NewPCG(seed, 1))}
	for _, target := range []*cbs.Codec{&g.reader, &g.writer} {
		s, err := cbs.NewStream(id)
		if err != nil {
			tb.Fatal(err)
		}
		*target = s.Codec
	}
	return g
}

// Reset forgets all headers.
func (g *Generator) Reset() {
	g.reader.Reset()
	g.writer.Reset()
}

// save copies the state of a codec, and returns a function that restores it.
//
// Parameters:
//   - c: the codec.
func save(c cbs.Codec) (restore func()) {
	state := reflect.ValueOf(c).Elem()
	saved := reflect.New(state.Type()).Elem()
	saved.Set(state)
	return func() { state.Set(saved) }
}

// Unit makes a unit. It tries different random bits until the unit is correct.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - kind: the type of the unit.
//   - start: the first bytes, such as the header of the unit.
//   - size: the number of random bytes after them.
//   - prepare: can change the elements before the writer gets them. If the result is false, the generator does not use the
//     unit. The function can be nil.
func (g *Generator) Unit(tb testing.TB, kind int, start []byte, size int, prepare func(u *cbs.Unit) bool) cbs.Unit {
	tb.Helper()
	return g.AnyUnit(tb, kind, func() ([]byte, int) { return start, size }, prepare)
}

// AnyUnit is the same as [Generator.Unit], but the first bytes can also be random.
//
// Parameters:
//   - tb, kind, prepare: refer to [Generator.Unit].
//   - begin: returns the first bytes and the number of random bytes after them.
func (g *Generator) AnyUnit(tb testing.TB, kind int, begin func() (start []byte, size int), prepare func(u *cbs.Unit) bool) cbs.Unit {
	tb.Helper()
	const tries = 200000
	for range tries {
		start, size := begin()
		data := bytes.Clone(start)
		for range size {
			data = append(data, byte(g.Random.Uint32()))
		}
		if u, ok := g.convert(cbs.Unit{Type: kind, Data: data}, prepare); ok {
			return u
		}
	}
	tb.Fatalf("no random bits make a correct unit of type %d", kind)
	return cbs.Unit{}
}

// Write makes a unit from its elements.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - kind: the type of the unit.
//   - content: the elements.
func (g *Generator) Write(tb testing.TB, kind int, content any) cbs.Unit {
	tb.Helper()
	u := cbs.Unit{Type: kind, Content: content}
	if err := cbs.Try(func() { g.writer.Write(cbs.NewWriter(), &u) }); err != nil {
		tb.Fatalf("the elements of a unit of type %d are not correct: %v", kind, err)
	}
	result := cbs.Unit{Type: u.Type, Data: u.Data, Padding: u.Padding}
	if err := cbs.Try(func() { g.reader.Read(cbs.NewReader(u.Data), &result) }); err != nil {
		tb.Fatalf("the program cannot read its own unit of type %d: %v", kind, err)
	}
	return result
}

// number returns a random number.
//
// Parameters:
//   - low, high: the smallest and the largest possible number.
func (g *Generator) number(low, high int) int { return low + g.Random.IntN(high-low+1) }

// flag returns a random flag.
func (g *Generator) flag() bool { return g.Random.IntN(2) != 0 }

// bytes returns random bytes.
//
// Parameters:
//   - most: the largest number of bytes. The smallest number is 1.
func (g *Generator) bytes(most int) []byte {
	data := make([]byte, g.number(1, most))
	for i := range data {
		data[i] = byte(g.Random.Uint32())
	}
	return data
}

// start makes the first bits of a unit. The generator cannot make them, because random bits are rarely correct. The bits after
// them are random up to the end of a byte.
//
// Parameters:
//   - header: the header of the unit.
//   - write: writes the bits after the header.
func (g *Generator) start(header []byte, write func(w *cbs.Coder)) []byte {
	w := cbs.NewWriter()
	w.WriteBytes(header)
	write(w)
	for !w.Aligned() {
		w.WriteBits(1, uint32(g.Random.IntN(2)))
	}
	return w.Take()
}

// convert reads a unit of random bits and writes its elements again. The result ok is false if the elements are not correct.
//
// Parameters:
//   - u: the unit.
//   - prepare: refer to [Generator.Unit].
func (g *Generator) convert(u cbs.Unit, prepare func(u *cbs.Unit) bool) (result cbs.Unit, ok bool) {
	restoreReader, restoreWriter := save(g.reader), func() {}
	defer func() {
		if !ok {
			restoreReader()
			restoreWriter()
		}
	}()
	// The bits after the last element are usually not correct. The writer replaces them. Thus an error is not important.
	_ = cbs.Try(func() { g.reader.Read(cbs.NewReader(u.Data), &u) })
	if u.Content == nil {
		return u, false
	}
	shortenExtension(u.Content)
	if prepare != nil && !prepare(&u) {
		return u, false
	}
	restoreWriter = save(g.writer)
	if cbs.Try(func() { g.writer.Write(cbs.NewWriter(), &u) }) != nil {
		return u, false
	}
	restoreReader()
	result = cbs.Unit{Type: u.Type, Data: u.Data, Padding: u.Padding}
	err := cbs.Try(func() { g.reader.Read(cbs.NewReader(u.Data), &result) })
	return result, err == nil
}

// shortenExtension removes most of the bits after the last known element of a unit. They make the tests slow.
//
// Parameters:
//   - content: the elements of the unit.
func shortenExtension(content any) {
	const mostBytes = 5
	field := reflect.ValueOf(content).Elem().FieldByName("ExtensionData")
	if !field.IsValid() {
		return
	}
	if e, ok := field.Addr().Interface().(*h2645.ExtensionData); ok && len(e.Data) > mostBytes {
		e.Data, e.BitLength = e.Data[:mostBytes], mostBytes*8
	}
}

// CheckCopy reads units and writes them again. The result must be the same units.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - id: the codec.
//   - units: the units, with the results of a [Generator].
func CheckCopy(tb testing.TB, id avcodec.ID, units []cbs.Unit) {
	tb.Helper()
	reader, _ := cbs.NewStream(id)
	writer, _ := cbs.NewStream(id)
	for i, want := range units {
		u := cbs.Unit{Type: want.Type, Data: bytes.Clone(want.Data), Padding: want.Padding}
		if err := cbs.Try(func() { reader.Codec.Read(cbs.NewReader(u.Data), &u) }); err != nil {
			tb.Fatalf("unit %d of type %d: %v", i, u.Type, err)
		}
		if !reflect.DeepEqual(u.Content, want.Content) {
			tb.Fatalf("unit %d of type %d: got the elements\n%+v\nwant\n%+v", i, u.Type, u.Content, want.Content)
		}
		if err := cbs.Try(func() { writer.Codec.Write(cbs.NewWriter(), &u) }); err != nil {
			tb.Fatalf("unit %d of type %d: %v", i, u.Type, err)
		}
		if !bytes.Equal(u.Data, want.Data) || u.Padding != want.Padding {
			tb.Fatalf("unit %d of type %d: got % x, want % x", i, u.Type, u.Data, want.Data)
		}
	}
}

// CompareTrace compares the elements of a file with those that the filter trace_headers of FFmpeg shows. The packages of the
// demuxer and of the codec must be in the test.
//
// Parameters:
//   - t: the current test.
//   - format: the name of the demuxer.
//   - file: the contents of the file.
func CompareTrace(t *testing.T, format string, file []byte) {
	t.Helper()
	output := runFilter(t, format, file, "trace_headers", "-loglevel", "info", "-nostats").stderr.String()
	var want, got []string
	// The times of a packet do not come from the headers. Thus keep only its size.
	add := func(list *[]string, line string) {
		if strings.HasPrefix(line, "Packet: ") {
			line, _, _ = strings.Cut(line, ",")
		}
		*list = append(*list, line)
	}
	for line := range strings.Lines(output) {
		if _, text, found := strings.Cut(line, "] "); found && strings.HasPrefix(line, "[trace_headers") {
			add(&want, strings.TrimSuffix(text, "\n"))
		}
	}

	info := func(text string) { add(&got, strings.TrimPrefix(text, "[trace_headers] ")) }
	if _, err := filter(t, format, file, "trace_headers", info); err != nil {
		t.Fatal(err)
	}
	if len(want) == 0 {
		t.Fatalf("FFmpeg shows no elements:\n%s", output)
	}
	for i := range max(len(got), len(want)) {
		var gotLine, wantLine string
		if i < len(got) {
			gotLine = got[i]
		}
		if i < len(want) {
			wantLine = want[i]
		}
		if gotLine != wantLine {
			t.Fatalf("line %d:\ngot  %q\nwant %q\nafter %q", i, gotLine, wantLine, want[max(min(i, len(want))-1, 0)])
		}
	}
}

// CompareFilter compares the packets of a filter with those of FFmpeg.
//
// Parameters:
//   - t: the current test.
//   - format, file: refer to [CompareTrace].
//   - description: the filters.
func CompareFilter(t *testing.T, format string, file []byte, description string) {
	t.Helper()
	reference := runFilter(t, format, file, description)
	got, err := filter(t, format, file, description, nil)
	if err != nil {
		t.Fatalf("%s: %v", description, err)
	}
	if want := reference.stdout.Bytes(); !bytes.Equal(got, want) || len(want) == 0 {
		t.Fatalf("%s: got %d bytes, want %d. The messages of FFmpeg are\n%s", description, len(got), len(want), &reference.stderr)
	}
}

// output contains the output of a program.
type output struct{ stdout, stderr bytes.Buffer }

// runFilter sends the packets of a file through the filters of FFmpeg. The standard output is the data of the packets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - format, file: refer to [CompareTrace].
//   - description: the filters.
//   - options: more options for the program.
func runFilter(tb testing.TB, format string, file []byte, description string, options ...string) *output {
	tb.Helper()
	command := reftest.Command(tb, append(options, "-f", format, "-i", "pipe:0", "-map", "0", "-c", "copy", "-copyinkf", "-bsf:v", description, "-f", "data", "-")...)
	out := new(output)
	command.Stdin, command.Stdout, command.Stderr = bytes.NewReader(file), &out.stdout, &out.stderr
	if err := command.Run(); err != nil {
		tb.Logf("%s: %v", command, err) // FFmpeg cannot copy some streams, but it shows the elements.
	}
	return out
}

// filter sends the packets of a file through filters, and returns the data of the packets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - format, file: refer to [CompareTrace].
//   - description: the filters.
//   - info: gets the messages of the filters. It can be nil.
func filter(tb testing.TB, format string, file []byte, description string, info func(string)) (data []byte, err error) {
	tb.Helper()
	in, packets := formattest.Read(tb, format, file, nil)
	stream := avcodec.BitstreamFormat{Parameters: in.Streams[0].Parameters, TimeBase: in.Streams[0].TimeBase, Info: info}
	f, err := avcodec.ParseBitstreamFilters(description, &stream)
	if err != nil {
		return nil, err
	}
	add := func(p *avcodec.Packet) error {
		data = append(data, p.Data...)
		return nil
	}
	for _, p := range packets {
		if err := f.Filter(p, add); err != nil {
			return data, err
		}
	}
	return data, f.Filter(nil, add)
}

// CheckDamaged reads the units of data that can have any errors. If there is no error, the program must also write the
// units, and read the result again.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - id: the codec.
//   - data: the data.
func CheckDamaged(tb testing.TB, id avcodec.ID, data []byte) {
	tb.Helper()
	reader, _ := cbs.NewStream(id)
	units, err := reader.Read(data, false)
	if err != nil || len(units) == 0 {
		return
	}
	writer, _ := cbs.NewStream(id)
	copied, err := writer.Write(units)
	if err != nil {
		return // The data can have a header that a stream must not have at this position.
	}
	again, _ := cbs.NewStream(id)
	if _, err := again.Read(copied, false); err != nil {
		tb.Fatalf("the program cannot read its own packet: %v", err)
	}
}

// BenchmarkRead measures the speed of the reader.
//
// Parameters:
//   - b: the benchmark.
//   - id: the codec.
//   - data: the units.
func BenchmarkRead(b *testing.B, id avcodec.ID, data []byte) {
	s, _ := cbs.NewStream(id)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Read(data, false); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWrite measures the speed of the writer.
//
// Parameters:
//   - b: the benchmark.
//   - id: the codec.
//   - data: the units.
func BenchmarkWrite(b *testing.B, id avcodec.ID, data []byte) {
	reader, _ := cbs.NewStream(id)
	units, err := reader.Read(data, false)
	if err != nil {
		b.Fatal(err)
	}
	s, _ := cbs.NewStream(id)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Write(units); err != nil {
			b.Fatal(err)
		}
	}
}

// Join returns the file with packets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - id: the codec.
//   - packets: the units of the packets.
func Join(tb testing.TB, id avcodec.ID, packets [][]cbs.Unit) (file []byte) {
	tb.Helper()
	s, err := cbs.NewStream(id)
	if err != nil {
		tb.Fatal(err)
	}
	for _, units := range packets {
		data, err := s.Codec.Join(units)
		if err != nil {
			tb.Fatal(err)
		}
		file = append(file, data...)
	}
	return file
}
