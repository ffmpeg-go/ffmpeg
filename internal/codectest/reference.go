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

// Package codectest contains functions that encode and decode in the tests of the codecs.
package codectest

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// Summary decodes packets and describes the result in one line: the format of the samples, the number of frames, the number of
// samples for each channel, the number of errors, and a checksum of all samples. The program testdata/decode.c writes the same
// line with the C version.
//
// Parameters:
//   - tb: the test.
//   - decoder: the name of the decoder.
//   - stream: the format of the stream.
//   - packets: the packets. They can contain errors.
//   - options: the options of the decoder. The map can be nil.
func Summary(tb testing.TB, decoder string, stream *avcodec.Parameters, packets [][]byte, options map[string]string) string {
	tb.Helper()
	descriptor, err := avcodec.DecoderByName(decoder)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := descriptor.New(stream, avutil.NewOptions(options))
	if err != nil {
		return "open error"
	}
	defer avcodec.Close(d)
	hash, format, frames, samples, failures := fnv.New64a(), avutil.SampleNone, 0, 0, 0
	add := func(f *avutil.Frame) error {
		planes, step := f.SampleFormat.Planes(f.Layout.Channels)
		for p := range planes {
			hash.Write(f.Data[p][:f.Samples*step*f.SampleFormat.Size()])
		}
		format = f.SampleFormat
		frames, samples = frames+1, samples+f.Samples
		return nil
	}
	decode := func(p *avcodec.Packet) {
		if d.Decode(p, add) != nil {
			failures++
		}
	}
	for i, data := range packets {
		decode(&avcodec.Packet{Data: slices.Clone(data), PTS: int64(i), DTS: int64(i)})
	}
	decode(nil)
	if format == avutil.SampleNone {
		format = d.Parameters().SampleFormat
	}
	return fmt.Sprintf("%s %d %d %d %016x", format, frames, samples, failures, hash.Sum64())
}

// CheckSummary compares the result of [Summary] with the expected one. If the variable DECODE_REFERENCE contains the path of the
// program from testdata/decode.c, it also runs that program and compares its result.
//
// Parameters:
//   - t: the test.
//   - want: the expected result.
//   - others: refer to [Summary].
func CheckSummary(t *testing.T, want, decoder string, stream *avcodec.Parameters, packets [][]byte, options map[string]string) {
	t.Helper()
	if got := Summary(t, decoder, stream, packets, options); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	program := os.Getenv("DECODE_REFERENCE")
	if program == "" {
		return
	}
	if stream.Tag != 0 {
		options = maps.Clone(options)
		options["tag"] = strconv.Itoa(int(stream.Tag))
	}
	var records []byte
	for _, p := range packets {
		records = append(binary.LittleEndian.AppendUint32(records, uint32(len(p))), p...)
	}
	checkReference(t, want, program, records, options,
		decoder, strconv.Itoa(stream.Layout.Channels), strconv.Itoa(stream.BitsPerCodedSample), strconv.Itoa(stream.BlockAlign),
		strconv.Itoa(stream.SampleRate), hex.EncodeToString(stream.Extradata))
}

// checkReference runs a program with the C version and compares its output with the expected one.
//
// Parameters:
//   - t: the test.
//   - want: the expected output.
//   - program: the path of the program.
//   - input: the contents of the input file.
//   - options: the options of the codec.
//   - arguments: the arguments before the names of the files.
func checkReference(t *testing.T, want, program string, input []byte, options map[string]string, arguments ...string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, input, 0o600); err != nil {
		t.Fatal(err)
	}
	arguments = append(arguments, file, "-")
	for name, value := range options {
		arguments = append(arguments, name, value)
	}
	output, err := exec.Command(program, arguments...).Output()
	if err != nil {
		t.Fatal(err)
	}
	if reference := strings.TrimSpace(string(output)); reference != want {
		t.Errorf("the C version gives\n%s\nwant\n%s", reference, want)
	}
}

// EncodeSummary encodes samples and describes the result in one line: the number of samples in a frame, the size of a block, the
// bits for each sample, the bit rate, the number of samples before the sound, the number and the size of the packets, and a
// checksum of the header of the stream and all packets. The program testdata/encode.c writes the same line with the C version.
//
// Parameters:
//   - tb: the test.
//   - encoder: the name of the encoder.
//   - format: the format of the samples.
//   - samples: the samples. The channels alternate.
//   - options: the options of the encoder. The map can be nil.
func EncodeSummary(tb testing.TB, encoder string, format avcodec.Parameters, samples []byte, options map[string]string) string {
	tb.Helper()
	packets := Encode(tb, encoder, &format, options, planes(&format, samples)...)
	hash, total := fnv.New64a(), 0
	hash.Write(format.Extradata)
	for i := range packets {
		hash.Write(packets[i].Data)
		total += len(packets[i].Data)
	}
	return fmt.Sprintf("%d %d %d %d %d %d %d %016x", format.FrameSize, format.BlockAlign, format.BitsPerCodedSample, format.BitRate,
		format.InitialPadding, len(packets), total, hash.Sum64())
}

// planes puts samples in the planes of a frame.
//
// Parameters:
//   - format: the format of the samples.
//   - samples: the samples. The channels alternate.
func planes(format *avcodec.Parameters, samples []byte) [][]byte {
	count, _ := format.SampleFormat.Planes(format.Layout.Channels)
	if count == 1 {
		return [][]byte{samples}
	}
	result, size := make([][]byte, count), format.SampleFormat.Size()
	for i := 0; i < len(samples); i += size {
		c := i / size % count
		result[c] = append(result[c], samples[i:i+size]...)
	}
	return result
}

// CheckEncodeSummary compares the result of [EncodeSummary] with the expected one. If the variable ENCODE_REFERENCE contains the
// path of the program from testdata/encode.c, it also runs that program and compares its result.
//
// Parameters:
//   - t: the test.
//   - want: the expected result.
//   - others: refer to [EncodeSummary].
func CheckEncodeSummary(t *testing.T, want, encoder string, format avcodec.Parameters, samples []byte, options map[string]string) {
	t.Helper()
	if got := EncodeSummary(t, encoder, format, samples, options); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if program := os.Getenv("ENCODE_REFERENCE"); program != "" {
		checkReference(t, want, program, samples, options, encoder, format.SampleFormat.String(),
			strconv.Itoa(format.Layout.Channels), strconv.Itoa(format.SampleRate))
	}
}

// CheckEncodeList calls [CheckEncodeSummary] for each line of a list. A line has the encoder, the number of channels, the
// sample rate, the number of samples for each channel, and options such as trellis=3. The result follows after " = ".
//
// Parameters:
//   - t: the test.
//   - list: the list.
func CheckEncodeList(t *testing.T, list string) {
	for line := range strings.Lines(list) {
		arguments, want, _ := strings.Cut(strings.TrimSpace(line), " = ")
		t.Run(strings.ReplaceAll(arguments, " ", "_"), func(t *testing.T) {
			c := parseEncoderCase(t, arguments)
			CheckEncodeSummary(t, want, c.encoder, c.format, c.samples, c.options)
		})
	}
}

// encoderCase is a line of the list for [CheckEncodeList].
type encoderCase struct {
	encoder string
	format  avcodec.Parameters
	samples []byte
	options map[string]string
}

// parseEncoderCase reads a line of the list for [CheckEncodeList].
//
// Parameters:
//   - tb: the test.
//   - arguments: the line without the result.
func parseEncoderCase(tb testing.TB, arguments string) encoderCase {
	tb.Helper()
	fields := strings.Fields(arguments)
	d, err := avcodec.EncoderByName(fields[0])
	if err != nil {
		tb.Fatal(err)
	}
	var channels, rate, count int
	if n, err := fmt.Sscan(strings.Join(fields[1:], " "), &channels, &rate, &count); n != 3 {
		tb.Fatalf("%q: %v", arguments, err)
	}
	return encoderCase{
		encoder: d.Name,
		format: avcodec.Parameters{
			Type: avcodec.Audio, SampleRate: rate, SampleFormat: d.SampleFormats[0], Layout: avutil.DefaultLayout(channels),
		},
		samples: testmedia.Audio(rate, channels)[:2*count*channels],
		options: parseOptions(fields[4:]),
	}
}

// noisePackets returns packets with random codes. The codes of each second packet are small.
//
// Parameters:
//   - p: the format of the stream.
//   - count: the number of packets.
//   - size: the number of bytes in a packet.
//   - correct: changes the header of a block so that the decoder accepts it.
func noisePackets(p *avcodec.Parameters, count, size int, correct func(p *avcodec.Parameters, block []byte)) (list [][]byte) {
	noise := testmedia.Noise(count * size)
	for i := range count {
		data := noise[i*size:][:size]
		if i%2 == 1 {
			for j := range data {
				data[j] &= 0xBB
			}
		}
		block := size
		if p.BlockAlign > 0 {
			block = p.BlockAlign
		}
		for start := 0; start+block <= size; start += block {
			if correct != nil {
				correct(p, data[start:start+block])
			}
		}
		list = append(list, data)
	}
	return list
}

// CheckList calls [CheckSummary] for each line of a list, with random packets. A line has the decoder, the number of channels, the
// bits for each sample, the size of a block or zero, the header of the stream as hexadecimal digits or "-", the size of a packet,
// and options such as bits_per_codeword=7. The option rate=8000 is the sample rate, which is usually 44100. The option
// tag=2 is the code of the codec in the file. The result follows after " = ".
//
// Parameters:
//   - t: the test.
//   - list: the list.
//   - correct: changes the header of a block so that the decoder accepts it.
func CheckList(t *testing.T, list string, correct func(p *avcodec.Parameters, block []byte)) {
	for line := range strings.Lines(list) {
		c := parseCase(t, line)
		p := &c.stream
		t.Run(fmt.Sprintf("%s_%d_%d_%d", c.decoder, p.Layout.Channels, p.BitsPerCodedSample, c.size), func(t *testing.T) {
			CheckSummary(t, c.want, c.decoder, p, noisePackets(p, 40, c.size, correct), c.options)
		})
	}
}

// decoderCase is a line of the list for [CheckList].
type decoderCase struct {
	decoder string
	stream  avcodec.Parameters
	size    int // The size of a packet.
	options map[string]string
	want    string
}

// parseCase reads a line of the list for [CheckList].
//
// Parameters:
//   - tb: the test.
//   - line: the line.
func parseCase(tb testing.TB, line string) (c decoderCase) {
	tb.Helper()
	arguments, want, _ := strings.Cut(strings.TrimSpace(line), " = ")
	c.stream, c.want = avcodec.Parameters{Type: avcodec.Audio, SampleRate: 44100}, want
	p := &c.stream
	var header string
	var channels int
	if n, err := fmt.Sscan(arguments, &c.decoder, &channels, &p.BitsPerCodedSample, &p.BlockAlign, &header, &c.size); n != 6 {
		tb.Fatalf("%q: %v", line, err)
	}
	d, err := avcodec.DecoderByName(c.decoder)
	if err != nil {
		tb.Fatal(err)
	}
	p.ID, p.Layout = d.ID, avutil.DefaultLayout(channels)
	p.Extradata, _ = hex.DecodeString(strings.TrimPrefix(header, "-"))
	c.options = parseOptions(strings.Fields(arguments)[6:])
	// number removes an option with a number and calls a function with this number.
	number := func(name string, set func(v int)) {
		if text, ok := c.options[name]; ok {
			delete(c.options, name)
			v, err := strconv.Atoi(text)
			if err != nil {
				tb.Fatalf("%q: %v", line, err)
			}
			set(v)
		}
	}
	number("rate", func(v int) { p.SampleRate = v })
	number("tag", func(v int) { p.Tag = uint32(v) })
	return c
}

// parseOptions reads options such as trellis=3.
//
// Parameters:
//   - fields: the options.
func parseOptions(fields []string) map[string]string {
	options := map[string]string{}
	for _, field := range fields {
		name, value, _ := strings.Cut(field, "=")
		options[name] = value
	}
	return options
}

// FuzzList gives random packets to the decoders of a list. The first byte of the data selects the line of the list. Each
// decoder gets the packet two times, because the first packet can change the state.
//
// Parameters:
//   - f: the test.
//   - list: refer to [CheckList].
func FuzzList(f *testing.F, list string) {
	var cases []decoderCase
	for line := range strings.Lines(list) {
		c := parseCase(f, line)
		f.Add(append([]byte{byte(len(cases))}, testmedia.Noise(min(c.size, 200))...))
		cases = append(cases, c)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1 {
			c := &cases[int(data[0])%len(cases)]
			Summary(t, c.decoder, &c.stream, [][]byte{data[1:], data[1:]}, c.options)
		}
	})
}

// BenchmarkDecoders measures the speed of each decoder of a list.
//
// Parameters:
//   - b: the benchmark.
//   - list, correct: refer to [CheckList].
func BenchmarkDecoders(b *testing.B, list string, correct func(p *avcodec.Parameters, block []byte)) {
	seen := map[string]bool{}
	for line := range strings.Lines(list) {
		c := parseCase(b, line)
		name := fmt.Sprintf("%s_%d_%d", c.decoder, c.stream.Layout.Channels, c.stream.BitsPerCodedSample)
		if seen[name] {
			continue
		}
		seen[name] = true
		b.Run(name, func(b *testing.B) {
			packets := noisePackets(&c.stream, 40, c.size, correct)
			d, err := avcodec.DecoderByName(c.decoder)
			if err != nil {
				b.Fatal(err)
			}
			decoder, err := d.New(&c.stream, avutil.NewOptions(c.options))
			if err != nil {
				b.Fatal(err)
			}
			defer avcodec.Close(decoder)
			count := 0
			b.ReportAllocs()
			for b.Loop() {
				for _, data := range packets {
					// Some of the packets can contain errors. They have an effect on the speed only if they are frequent.
					_ = decoder.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
						count += f.Samples * f.Layout.Channels
						return nil
					})
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(max(count, 1)), "ns/sample")
		})
	}
}

// BenchmarkEncoders measures the speed of each encoder of a list.
//
// Parameters:
//   - b: the benchmark.
//   - list: refer to [CheckEncodeList].
func BenchmarkEncoders(b *testing.B, list string) {
	for line := range strings.Lines(list) {
		arguments, _, _ := strings.Cut(strings.TrimSpace(line), " = ")
		b.Run(strings.ReplaceAll(arguments, " ", "_"), func(b *testing.B) {
			c := parseEncoderCase(b, arguments)
			total, data := 0, planes(&c.format, c.samples)
			b.ReportAllocs()
			for b.Loop() {
				format := c.format // The function changes it.
				Encode(b, c.encoder, &format, c.options, data...)
				total += len(c.samples) / 2
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(total), "ns/sample")
		})
	}
}
