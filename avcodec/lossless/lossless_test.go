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

package lossless

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples of random packets with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, nil) }

// stream makes correct streams from random numbers.
type stream struct {
	random bitio.Reader
	w      bitio.Writer
}

// newStream starts a stream.
func newStream() *stream {
	return &stream{random: bitio.NewReader(testmedia.Noise(1 << 20)), w: bitio.NewWriter(nil)}
}

// residual writes Golomb-Rice codes of random numbers.
//
// Parameters:
//   - count: the number of codes.
//   - k: the parameter of the codes.
func (s *stream) residual(count, k int) {
	for range count {
		s.w.Golomb(s.random.Bits(k)*(1+s.random.Bits(1)*s.random.Bits(1)), k)
	}
}

// fileHeader returns the header of a WAVE file or of an AIFF file with a chunk that a decoder must skip.
//
// Parameters:
//   - kind: "WAVE", "AIFF" or "AIFC".
//   - channels, bits: the format of the samples.
func fileHeader(kind string, channels, bits int) []byte {
	if kind == "WAVE" {
		header := []byte("RIFF\x00\x00\x00\x00WAVEskip\x02\x00\x00\x00abfmt \x10\x00\x00\x00\x01\x00")
		header = binary.LittleEndian.AppendUint16(header, uint16(channels))
		header = binary.LittleEndian.AppendUint32(header, 32000)
		return append(header, 0, 0, 0, 0, 0, 0, byte(bits), 0)
	}
	header := []byte("FORM\x00\x00\x00\x00" + kind + "skip\x00\x00\x00\x03abc\x00COMM\x00\x00\x00\x12\x00\x01\x00\x00\x00\x00\x00")
	return append(header, byte(bits), 0x40, 0x0e, 0xac, 0x44, 0, 0, 0, 0, 0, 0)
}

// shortenStream returns a Shorten stream.
//
// Parameters:
//   - version, format, channels: the values for the header.
//   - file: the header of the initial file.
//   - blocks: the number of blocks for each channel.
func shortenStream(version, format, channels int, file []byte, blocks int) []byte {
	s := newStream()
	number := func(v uint32, k int) {
		if version > 0 {
			k = 5
			s.w.Golomb(uint32(k), shortenNumber)
		}
		s.w.Golomb(v, k)
	}
	s.w.Bits(32, 0x616A6B67)
	s.w.Bits(8, uint32(version))
	number(uint32(format), 4)
	number(uint32(channels), 0)
	block := 256
	if version > 0 {
		block = 200
		for _, v := range []uint32{uint32(block), 8, uint32(2 * version), 1} {
			number(v, 0)
		}
		s.w.Bits(8, 0)
	}
	s.w.Golomb(shortenVerbatim, 2)
	s.w.Golomb(uint32(len(file)), 5)
	for _, v := range file {
		s.w.Golomb(uint32(v), 8)
	}
	last := 7
	if version > 0 {
		last = shortenZero
	}
	for i := range blocks {
		switch i {
		case 20:
			s.w.Golomb(shortenShift, 2)
			s.w.Golomb(2, 2)
		case 30:
			s.w.Golomb(shortenVerbatim, 2)
			s.w.Golomb(2, 5)
			s.residual(2, 8)
		case 40:
			block = 120
			s.w.Golomb(shortenSize, 2)
			number(uint32(block), 8)
		case 50:
			s.w.Golomb(shortenShift, 2)
			s.w.Golomb(32, 2)
		case 55:
			s.w.Golomb(shortenShift, 2)
			s.w.Golomb(0, 2)
		}
		for range channels {
			command := []int{0, 1, 2, shortenFixed3, shortenLPC, shortenZero}[int(s.random.Bits(8))%6]
			if command == shortenZero && last != shortenZero {
				command = 1
			}
			s.w.Golomb(uint32(command), 2)
			if command == shortenZero {
				continue
			}
			k := 2 + int(s.random.Bits(2))
			if version == 0 {
				s.w.Golomb(uint32(k+1), 3)
			} else {
				s.w.Golomb(uint32(k), 3)
			}
			if command == shortenLPC {
				order := int(s.random.Bits(2))
				s.w.Golomb(uint32(order), 2)
				s.residual(order, shortenCoefficient+1)
			}
			s.residual(block, k+1)
		}
	}
	s.w.Golomb(shortenQuit, 2)
	s.w.Align()
	return s.w.Bytes()
}

// TestShorten decodes Shorten streams with all commands.
func TestShorten(t *testing.T) {
	for _, test := range []struct {
		version, format, channels int
		file                      []byte
		want                      string
	}{
		{0, shortenU8, 1, fileHeader("WAVE", 1, 8), "u8p 200 29440 0 a9155040cfcfd421"},
		{0, shortenS16Little, 1, fileHeader("WAVE", 1, 16), "s16p 200 29440 0 00cb356144a348a8"},
		{1, shortenS16Big, 2, fileHeader("AIFF", 2, 16), "s16p 200 27200 0 b3059ba3a832c97c"},
		{2, shortenS16Big, 2, fileHeader("AIFC", 2, 16), "s16p 200 27200 0 dc23616803cc4dab"},
		{2, shortenU8, 3, fileHeader("WAVE", 3, 8), "u8p 200 27200 0 fcafb45e59623188"},
		{3, shortenS16Little, 1, fileHeader("WAVE", 1, 16), "s16p 200 27200 0 03a64e11eccc3f16"},
	} {
		t.Run(fmt.Sprint(test.version, test.format, test.channels, len(test.file)), func(t *testing.T) {
			data := shortenStream(test.version, test.format, test.channels, test.file, 200)
			stream := &avcodec.Parameters{Type: avcodec.Audio, SampleRate: 8000, Layout: avutil.DefaultLayout(2)}
			codectest.CheckSummary(t, test.want, "shorten", stream, slices.Collect(slices.Chunk(data, 1111)), map[string]string{})
		})
	}
}

// TestShortenErrors examines that streams with an incorrect header give an error for each packet.
func TestShortenErrors(t *testing.T) {
	header := fileHeader("WAVE", 1, 16)
	for i, data := range [][]byte{
		testmedia.Noise(10000),
		shortenStream(3, 7, 1, header, 100),
		shortenStream(3, shortenU8, 9, header, 100),
		shortenStream(3, shortenU8, 1, fileHeader("WAVE", 1, 24), 100),
		shortenStream(3, shortenU8, 1, header[:shortenShortest-1], 100),
		shortenStream(3, shortenU8, 1, make([]byte, 50), 100),
		shortenStream(3, shortenU8, 1, append(header[:12:12], make([]byte, 50)...), 100),
		shortenStream(3, shortenU8, 1, fileHeader("AIFX", 1, 24), 100),
	} {
		d, err := newShorten(&avcodec.Parameters{Layout: avutil.Mono}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			err := d.Decode(&avcodec.Packet{Data: data}, func(*avutil.Frame) error { return nil })
			if err == nil {
				t.Errorf("stream %d: there is no error", i)
			}
		}
	}
}

// wavarcStream returns a WavArc stream.
//
// Parameters:
//   - tag: the method.
//   - channels, depth: the format of the samples.
//   - blocks: the number of frames.
func wavarcStream(tag string, channels, depth, blocks int) []byte {
	s := newStream()
	method := wavarcMethods[tag]
	block := method.block
	command := func(c wavarcCommand) {
		s.w.Golomb(uint32(slices.IndexFunc(method.types, func(kind wavarcType) bool { return kind.command == c })), 1)
	}
	for i := range blocks {
		switch i {
		case 25:
			command(wavarcSetShift)
			s.w.Golomb(2, 2)
		case 35:
			block = 200
			if method.history == 4 {
				command(wavarcSetShortSize)
				s.w.Bits(8, uint32(block))
			} else {
				command(wavarcSetSize)
				s.w.Golomb(uint32(block), 8)
			}
		}
		for channel := range channels {
			number := int(s.random.Bits(8)) % len(method.types)
			kind := method.types[number]
			for kind.command > wavarcFill {
				number = int(s.random.Bits(8)) % len(method.types)
				kind = method.types[number]
			}
			s.w.Golomb(uint32(number), 1)
			k := 1 + int(s.random.Bits(2))
			if kind.isRice {
				s.w.Golomb(uint32(k-1), depth/8)
			}
			if kind.hasTaps {
				order := int(s.random.Bits(5))
				s.w.Golomb(uint32(order), 2)
				s.residual(order, 2)
			}
			if kind.isRice {
				s.residual(block, k)
			}
			if kind.command == wavarcFill {
				s.w.Bits(depth, s.random.Bits(depth))
			}
			if kind.isCoded {
				s.coded(block)
			}
			if channels == 2 && channel == 0 {
				s.w.Bits(1, s.random.Bits(1))
			}
		}
	}
	command(wavarcEnd)
	s.w.Align()
	return s.w.Bytes()
}

// wavarcParameters returns the format of a WavArc stream.
//
// Parameters:
//   - tag, channels, depth: refer to [wavarcStream].
func wavarcParameters(tag string, channels, depth int) *avcodec.Parameters {
	header := append([]byte("0123456789012345RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00"), byte(channels), 0)
	header = binary.LittleEndian.AppendUint32(header, 44100)
	return &avcodec.Parameters{
		Type: avcodec.Audio, SampleRate: 8000, Tag: binary.LittleEndian.Uint32([]byte(tag)), Layout: avutil.Stereo,
		Extradata: append(header, 0, 0, 0, 0, 0, 0, byte(depth), 0),
	}
}

// coded writes a block with arithmetic codes. All symbols have the same probability, thus random bits are correct.
//
// Parameters:
//   - count: the number of symbols.
func (s *stream) coded(count int) {
	size := 8*3 + 8*4 + 8 + 16 + 2*count
	s.w.Bits(12, uint32(size))
	s.w.Bits(8, 126)
	s.w.Bits(8, 129)
	for range 4 {
		s.w.Bits(8, 40)
	}
	s.w.Bits(8, 0)
	for range 16 + 2*count {
		s.w.Bits(1, s.random.Bits(1))
	}
	s.w.Bits(8, 0)
}

// TestWavArc decodes WavArc streams with all block types.
func TestWavArc(t *testing.T) {
	for _, test := range []struct {
		tag             string
		channels, depth int
		want            string
	}{
		{"0CPY", 2, 16, "s16p 8 5000 1 92c25628aeab00ab"},
		{"0CPY", 1, 8, "u8p 32 20001 0 55c2acfb5cb3b5cf"},
		{"1DIF", 1, 8, "u8p 100 21960 0 d67b4ec726e26823"},
		{"1DIF", 2, 16, "s16p 100 21960 0 9c67a79b2749d3f3"},
		{"2SLP", 1, 16, "s16p 100 32950 0 276193278aa8a240"},
		{"3NLP", 2, 8, "u8p 100 32950 0 a42b7d3dca88fa41"},
		{"4ALP", 2, 16, "s16p 100 32950 0 0502655f793c0321"},
		{"5ELP", 1, 8, "u8p 100 32950 0 49410a88b8b4fa37"},
		{"5ELP", 2, 16, "s16p 100 32950 0 e3e85758f1e4d1be"},
	} {
		t.Run(fmt.Sprint(test.tag, test.channels), func(t *testing.T) {
			data := testmedia.Noise(20001)
			if test.tag != "0CPY" {
				data = wavarcStream(test.tag, test.channels, test.depth, 100)
			}
			packets := slices.Collect(slices.Chunk(data, 1111))
			codectest.CheckSummary(t, test.want, "wavarc", wavarcParameters(test.tag, test.channels, test.depth), packets,
				map[string]string{})
		})
	}
}

// osqHeaderFor returns the header of an OSQ file.
//
// Parameters:
//   - channels, depth: the format of the samples.
//   - samples: the number of samples in each channel.
func osqHeaderFor(channels, depth, samples int) []byte {
	header := make([]byte, osqHeader)
	header[0], header[2], header[3] = 1, byte(depth), byte(channels)
	binary.LittleEndian.PutUint32(header[4:], 48000)
	binary.LittleEndian.PutUint16(header[8:], 300)
	binary.LittleEndian.PutUint64(header[16:], uint64(samples))
	return header
}

// osqStream returns an OSQ stream. The codes after the parameters of a block are random bits. The decoder finds where they end.
//
// Parameters:
//   - t: the test.
//   - header: the header of the file.
//   - blocks: the number of blocks.
func osqStream(t testing.TB, header []byte, blocks int) (data []byte) {
	decoder, err := newOSQ(&avcodec.Parameters{Extradata: header}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := decoder.(*osq)
	random := bitio.NewReader(testmedia.Noise(1 << 20))
	for i := range blocks {
		w := bitio.NewLittleWriter(nil)
		w.Bits(3, random.Bits(3))
		for range d.Channels() {
			predictor, coding := uint32(i%osqPredictors), random.Bits(2)
			for _, v := range [][2]uint32{{predictor, 5}, {coding, 3}, {3 + random.Bits(3), 4}} {
				w.Bits(1, 1)
				w.Bits(int(v[1]), v[0])
				if coding == 0 && v[1] == 3 {
					break
				}
			}
		}
		for range d.reservoir.Size / 4 {
			w.Bits(32, random.Bits(32))
		}
		block := w.Bytes()
		r := bitio.NewLittleReader(block)
		if err := d.readBlock(&r, d.block); err != nil {
			t.Fatal(err)
		}
		data = append(data, block[:(r.Position()+7)/8]...)
	}
	return data
}

// TestOSQ decodes OSQ streams with all predictors and codes.
func TestOSQ(t *testing.T) {
	for _, test := range []struct {
		channels, depth, samples int
		want                     string
	}{
		{1, 8, 40000, "u8p 90 27000 0 e1a276a05fd2e8f1"},
		{2, 16, 26900, "s16p 90 26900 0 fb6080b5f9eb80dc"},
		{2, 24, 40000, "s32p 90 27000 0 b63886fd38b32139"},
	} {
		t.Run(fmt.Sprint(test.depth), func(t *testing.T) {
			header := osqHeaderFor(test.channels, test.depth, test.samples)
			stream := &avcodec.Parameters{Type: avcodec.Audio, SampleRate: 8000, Layout: avutil.Stereo, Extradata: header}
			packets := slices.Collect(slices.Chunk(osqStream(t, header, 90), 1111))
			codectest.CheckSummary(t, test.want, "osq", stream, packets, map[string]string{})
		})
	}
}

// rkaParameters returns the format of an RKA stream. The sample rate is so high that a frame has only one segment.
//
// Parameters:
//   - channels, depth: the format of the samples.
//   - quality, flags: refer to [newRKA].
func rkaParameters(channels, depth, quality, flags int) *avcodec.Parameters {
	header := []byte("RKA7\x00\x00\x20\x00\x00\x00\x00\x00")
	return &avcodec.Parameters{
		Type: avcodec.Audio, SampleRate: 44100 * 16 / (channels * depth / 8), Layout: avutil.Stereo,
		Extradata: append(header, byte(channels), byte(depth), byte(quality), byte(flags)),
	}
}

// TestRKA decodes random data. There is sufficient data for full frames.
func TestRKA(t *testing.T) {
	for _, test := range []struct {
		channels, depth, quality, flags int
		want                            string
	}{
		{1, 8, 0, 0, "u8p 5 655360 1 77a47584391fa6bc"},
		{2, 8, 0, 1, "u8p 6 393216 0 ccc7a10b5aa38d26"}, {2, 16, 3, 1, "s16p 4 131072 2 c212beee8aaf0a4b"}, {2, 16, 8, 5, "s16p 4 131072 2 e01c11889ee1eb5a"}, {1, 16, 1, 4, "s16p 5 327680 1 1f0b04d9a322f26d"}, {2, 8, 12, 5, "u8p 4 262144 2 3a6f45f14ea92ef5"},
	} {
		t.Run(fmt.Sprint(test.channels, test.depth, test.quality), func(t *testing.T) {
			t.Parallel()
			packets := slices.Collect(slices.Chunk(testmedia.Noise(1200000), 200000))
			parameters := rkaParameters(test.channels, test.depth, test.quality, test.flags)
			codectest.CheckSummary(t, test.want, "rka", parameters, packets, map[string]string{})
		})
	}
}

// example is a stream for the fuzz test and for the benchmark.
type example struct {
	name, decoder string
	stream        *avcodec.Parameters
	data          []byte
}

// apacStream makes a stream for A-pac.
//
// Parameters:
//   - channels, depth: the format of the samples.
//   - blocks: the number of blocks of each channel.
func apacStream(channels, depth, blocks int) []byte {
	s, sizes, counts := newStream(), []int{depth, depth}, []int{apacBlock, apacBlock}
	for range blocks {
		// The channels have an equal number of samples.
		change, count := s.random.Bits(3), int(s.random.Bits(4))
		for c := range channels {
			if change == 7 {
				counts[c] = count
				s.w.Bits(7, 7<<4|uint32(count))
			}
			size := min(max(sizes[c]+int(s.random.Bits(2))-2, 0), 6)
			switch size - sizes[c] {
			case 0:
				s.w.Bits(1, 0)
			case 1, -1:
				s.w.Bits(3, 4|uint32(max(size-sizes[c], 0)))
			default:
				s.w.Bits(8, 6<<5|uint32(size))
			}
			sizes[c] = size
			for range counts[c] {
				s.w.Bits(size, s.random.Bits(size))
			}
		}
	}
	return s.w.Bytes()
}

// apacParameters returns the format of an A-pac stream.
//
// Parameters:
//   - channels, depth: the format of the samples.
func apacParameters(channels, depth int) *avcodec.Parameters {
	return &avcodec.Parameters{
		Type: avcodec.Audio, SampleRate: 44100, Layout: avutil.ChannelLayout{Channels: channels}, BitsPerCodedSample: depth,
	}
}

// TestAPAC decodes A-pac streams with all types of headers.
func TestAPAC(t *testing.T) {
	for _, test := range []struct {
		channels, depth int
		want            string
	}{{1, 16, "s16p 4 22494 0 8a221b684cb4b753"}, {2, 16, "s16p 9 21577 0 7025a9c90893f08f"}, {2, 8, "u8p 9 21577 0 0075bb8fe9944bd9"}} {
		t.Run(fmt.Sprint(test.channels, test.depth), func(t *testing.T) {
			packets := slices.Collect(slices.Chunk(apacStream(test.channels, test.depth, 3000), 777))
			codectest.CheckSummary(t, test.want, "apac", apacParameters(test.channels, test.depth), packets, map[string]string{})
		})
	}
}

// examples returns a stream for each decoder.
//
// Parameters:
//   - t: the test.
//   - blocks: the number of frames of each stream.
func examples(t testing.TB, blocks int) []example {
	header := osqHeaderFor(2, 16, 300*blocks)
	stereo := avcodec.Parameters{Layout: avutil.Stereo}
	withHeader := stereo
	withHeader.Extradata = header
	bonk := stereo
	bonk.Extradata = []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 12, 0, 3, 0, 2}
	return []example{
		{"shorten", "shorten", &stereo, shortenStream(2, shortenS16Little, 2, fileHeader("WAVE", 2, 16), blocks)},
		{"wavarc_1DIF", "wavarc", wavarcParameters("1DIF", 2, 16), wavarcStream("1DIF", 2, 16, blocks)},
		{"wavarc_2SLP", "wavarc", wavarcParameters("2SLP", 2, 16), wavarcStream("2SLP", 2, 16, blocks)},
		{"wavarc_5ELP", "wavarc", wavarcParameters("5ELP", 2, 8), wavarcStream("5ELP", 2, 8, blocks)},
		{"osq", "osq", &withHeader, osqStream(t, header, blocks)},
		{"rka", "rka", rkaParameters(2, 16, 0, 1), testmedia.Noise(2000 * blocks)},
		{"apac", "apac", apacParameters(2, 16), apacStream(2, 16, 10*blocks)},
		{"bonk", "bonk", &bonk, testmedia.Noise(16000)},
	}
}

// FuzzStreams examines that incorrect streams do not cause a panic.
func FuzzStreams(f *testing.F) {
	list := examples(f, 2)
	for i, e := range list {
		f.Add(uint8(i), e.data)
	}
	f.Fuzz(func(t *testing.T, i uint8, data []byte) {
		e := &list[int(i)%len(list)]
		codectest.Summary(t, e.decoder, e.stream, slices.Collect(slices.Chunk(data, 5000)), nil)
	})
}

// BenchmarkStreams measures the speed of the decoders.
func BenchmarkStreams(b *testing.B) {
	for _, e := range examples(b, 100) {
		b.Run(e.name, func(b *testing.B) {
			samples := 0
			for b.Loop() {
				descriptor, err := avcodec.DecoderByName(e.decoder)
				if err != nil {
					b.Fatal(err)
				}
				d, err := descriptor.New(e.stream, nil)
				if err != nil {
					b.Fatal(err)
				}
				count := func(f *avutil.Frame) error {
					samples += f.Samples * f.Layout.Channels
					return nil
				}
				for _, packet := range []*avcodec.Packet{{Data: e.data}, nil} {
					_ = d.Decode(packet, count) // The random stream for Bonk ends with an error.
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(samples), "ns/sample")
		})
	}
}
