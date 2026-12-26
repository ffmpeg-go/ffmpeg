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

package vorbis

import (
	"errors"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// openSynthetic returns a stream with random contents and its parameters.
//
// Parameters:
//   - seed: the start value of the random numbers.
//   - channels: the number of channels.
//   - short, long: the exponents of the sizes of the blocks.
func openSynthetic(seed uint64, channels, short, long int) (*syntheticStream, *avcodec.Parameters) {
	s := &syntheticStream{Rand: rand.New(rand.NewPCG(seed, 1)), channels: channels, short: short, long: long}
	return s, &avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.Vorbis, Extradata: s.extradata()}
}

// syntheticCases contains the streams of the test, and the checksums of their samples from FFmpeg.
var syntheticCases = []struct {
	channels, short, long int
	checksum              uint32
}{
	{1, 6, 6, 0x6efceb32}, {1, 7, 11, 0xf8649fa7}, {2, 8, 11, 0xc9013a95}, {2, 6, 13, 0x30bfc2cc}, {3, 8, 10, 0x8fe654d9}, {6, 9, 9, 0x57a444ec}, {8, 7, 8, 0x9040ddf4}, {10, 7, 10, 0xb8c78440},
}

// syntheticPackets returns the parameters and the packets of a synthetic stream. In the middle, a second stream starts.
//
// Parameters:
//   - number: the position in syntheticCases.
func syntheticPackets(number int) (*avcodec.Parameters, [][]byte) {
	test := syntheticCases[number]
	s, format := openSynthetic(uint64(number), test.channels, test.short, test.long)
	var packets [][]byte
	for range 30 {
		packets = append(packets, s.packet())
	}
	next, nextFormat := openSynthetic(uint64(number)+100, 1+number%3, 7, 10)
	headers, _ := xiph.Split(nextFormat.Extradata, HeaderSize)
	packets = append(packets, headers[:]...)
	for range 5 {
		packets = append(packets, next.packet())
	}
	return format, packets
}

// TestDecodeSynthetic compares the samples of random streams with those of FFmpeg.
func TestDecodeSynthetic(t *testing.T) {
	for i, test := range syntheticCases {
		format, packets := syntheticPackets(i)
		kind, err := avcodec.FindDecoder(avcodec.Vorbis)
		if err != nil {
			t.Fatal(err)
		}
		d, err := avcodec.OpenDecoder(kind, format, avutil.Rational{Num: 1, Den: 48000}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		var samples []byte
		for _, p := range packets {
			err := d.Decode(&avcodec.Packet{Data: p}, func(f *avutil.Frame) error {
				for _, plane := range f.Data {
					values := avutil.View[float32](plane)[:f.Samples]
					for i := range values {
						values[i] += 0 // The sign of a zero is not important.
					}
					samples = append(samples, plane[:4*f.Samples]...)
				}
				return nil
			})
			if err != nil && !errors.Is(err, avutil.ErrInvalidData) { // FFmpeg also rejects some of the packets.
				t.Fatalf("%+v: %v", test, err)
			}
		}
		if sum := crc32.ChecksumIEEE(samples); sum != test.checksum {
			t.Errorf("%+v: the checksum is %#x", test, sum)
		}
	}
}

// TestDecodeStart makes sure that the decoder marks the samples of the first frame, also after a flush.
func TestDecodeStart(t *testing.T) {
	s, format := openSynthetic(1, 2, 8, 10)
	created, err := newDecoder(format, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	d := created.(*decoder)
	for i := range 6 {
		if i == 3 {
			d.Flush()
		}
		samples := 0
		if err := d.Decode(&avcodec.Packet{Data: s.packet()}, func(f *avutil.Frame) error { samples = f.Samples; return nil }); err != nil {
			t.Fatal(err)
		}
		want := 0
		if i%3 == 0 {
			want = samples
		}
		if delay := d.TakeDelay(); delay != want {
			t.Errorf("packet %d: the delay is %d, not %d", i, delay, want)
		}
	}
	if got := d.Parameters().Layout.String(); got != "stereo" {
		t.Errorf("the layout is %s", got)
	}
}

// TestDecodeErrors changes bytes of correct streams. The decoder must not stop the program.
func TestDecodeErrors(t *testing.T) {
	for i := range uint64(300) {
		s, format := openSynthetic(i%10, 1+int(i%4), 6, 8)
		for range s.IntN(4) {
			format.Extradata[s.IntN(len(format.Extradata))] ^= 1 << s.IntN(8)
		}
		d, err := newDecoder(format, avutil.NewOptions(nil))
		for range 10 {
			if err != nil && !errors.Is(err, avutil.ErrInvalidData) {
				t.Fatal(err)
			}
			if d == nil {
				break
			}
			err = d.Decode(&avcodec.Packet{Data: s.packet()}, func(*avutil.Frame) error { return nil })
		}
	}
	d := &decoder{}
	if err := d.Decode(&avcodec.Packet{Data: []byte{0, 1}}, nil); err == nil {
		t.Error("got no error for a packet before the headers")
	}
}

// TestAssignCodes examines lengths that are correct and lengths that are not.
func TestAssignCodes(t *testing.T) {
	for _, test := range []struct {
		lengths []uint8
		codes   []uint32 // It is nil for an error.
	}{
		{[]uint8{2, 4, 4, 4, 4, 2, 3, 3}, []uint32{0, 2, 10, 6, 14, 1, 3, 7}},
		{[]uint8{0, 5, 0}, []uint32{0, 0, 0}}, // One code can stay alone.
		{[]uint8{0, 0}, []uint32{0, 0}},
		{[]uint8{1, 1, 1}, nil},
		{[]uint8{1, 2}, nil},
	} {
		codes, err := assignCodes(test.lengths)
		if (err != nil) != (test.codes == nil) || err == nil && !slices.Equal(codes, test.codes) {
			t.Errorf("%v: got %v, %v", test.lengths, codes, err)
		}
	}
}

// TestUncouple compares all versions of the function.
func TestUncouple(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for n := range 100 {
		first, second := make([]float32, n), make([]float32, n)
		for i := range first {
			first[i], second[i] = float32(r.IntN(5)-2), float32(r.NormFloat64())
		}
		wantFirst, wantSecond := slices.Clone(first), slices.Clone(second)
		uncouplePlain(wantFirst, wantSecond)
		for name, f := range uncouple.All() {
			a, b := slices.Clone(first), slices.Clone(second)
			if f(a, b); !slices.Equal(a, wantFirst) || !slices.Equal(b, wantSecond) {
				t.Fatalf("%s, %d values: got %v and %v, want %v and %v", name, n, a, b, wantFirst, wantSecond)
			}
		}
	}
}

// TestWindow makes sure that the squares of the two halves of a window have the sum 1.
func TestWindow(t *testing.T) {
	window := newWindow(256)
	for i, v := range window {
		w := window[len(window)-1-i]
		if sum := float64(v)*float64(v) + float64(w)*float64(w); math.Abs(sum-1) > 1e-6 {
			t.Errorf("the sum at %d is %g", i, sum)
		}
	}
}

// FuzzDecoder gives incorrect packets to the decoder.
func FuzzDecoder(f *testing.F) {
	for i := range uint64(4) {
		s, format := openSynthetic(i, 1+int(i), 6, 7)
		f.Add(format.Extradata, s.packet())
	}
	f.Fuzz(func(t *testing.T, extradata, packet []byte) {
		d, err := newDecoder(&avcodec.Parameters{Extradata: extradata}, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		for range 2 {
			d.Decode(&avcodec.Packet{Data: packet}, func(*avutil.Frame) error { return nil })
		}
	})
}

// BenchmarkDecode measures the decoder with random data.
func BenchmarkDecode(b *testing.B) {
	s, format := openSynthetic(3, 2, 8, 11)
	d, err := newDecoder(format, avutil.NewOptions(nil))
	if err != nil {
		b.Fatal(err)
	}
	var packets []avcodec.Packet
	for range 100 {
		packets = append(packets, avcodec.Packet{Data: s.packet()})
	}
	for b.Loop() {
		for i := range packets {
			d.Decode(&packets[i], func(*avutil.Frame) error { return nil }) // The decoder rejects some of the packets.
		}
	}
}
