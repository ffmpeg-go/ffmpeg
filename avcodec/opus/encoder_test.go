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

package opus

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoderTests contains the tests for the encoder. FFmpeg 9.1 makes the same packets with the option "-cpuflags 0".
var encoderTests = []struct {
	channels int
	bitRate  string // The option b, or nothing for the default bit rate.
	delay    string // The option opus_delay, or nothing for the default delay.
	packets  int
	checksum uint32
}{
	{2, "", "", 104, 0xf526f857}, {1, "", "", 104, 0x204ea269}, {2, "24000", "60", 107, 0x2daa16ed},
	{1, "6000", "360", 104, 0xbecd85a4}, {2, "510000", "2.5", 902, 0x387c5079}, {2, "", "5", 451, 0xc9ae0ced},
	{1, "96000", "10", 226, 0xc5c93f5f},
}

// encoderInput returns the parameters and the samples for the encoder. The samples are tones, silence, clicks and noise.
//
// Parameters:
//   - channels: the number of channels.
func encoderInput(channels int) (*avcodec.Parameters, [][]byte) {
	samples := avutil.View[int16](testmedia.Audio(SampleRate, channels))
	planes := make([][]byte, channels)
	// Use a short part of each second. The parts have different contents.
	const part = SampleRate / 4
	for second := range 6 {
		for i, v := range samples[(second*SampleRate+SampleRate/2)*channels:][:part*channels] {
			plane := &planes[i%channels]
			*plane = binary.LittleEndian.AppendUint32(*plane, math.Float32bits(float32(v)/(1<<15)))
		}
		silence := make([]byte, 4*(part/2+second))
		if second%2 == 1 {
			binary.LittleEndian.PutUint32(silence[len(silence)/3&^3:], math.Float32bits(0.9))
		}
		for c := range planes {
			planes[c] = append(planes[c], silence...)
		}
	}
	return &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: SampleRate, Layout: avutil.DefaultLayout(channels)}, planes
}

// encoderOptions returns the options for the encoder.
//
// Parameters:
//   - bitRate, delay: the values of the options b and opus_delay, or nothing.
func encoderOptions(bitRate, delay string) map[string]string {
	options := map[string]string{"strict": "experimental"}
	for name, value := range map[string]string{"b": bitRate, "opus_delay": delay} {
		if value != "" {
			options[name] = value
		}
	}
	return options
}

// energyOf returns the sum of the squares of all samples.
//
// Parameters:
//   - planes: the samples of each channel.
func energyOf(planes [][]byte) (sum float64) {
	for _, plane := range planes {
		for _, v := range avutil.View[float32](plane) {
			sum += float64(v) * float64(v)
		}
	}
	return sum
}

// TestEncode compares the packets with those of FFmpeg, and decodes them.
func TestEncode(t *testing.T) {
	for _, test := range encoderTests {
		format, planes := encoderInput(test.channels)
		packets := codectest.Encode(t, "opus", format, encoderOptions(test.bitRate, test.delay), planes...)
		checksum, end := crc32.ChecksumIEEE(format.Extradata), int64(-encoderPadding)
		for i, p := range packets {
			checksum = crc32.Update(checksum, crc32.IEEETable, p.Data)
			if p.PTS != end {
				t.Errorf("%+v: packet %d has the time %d, not %d", test, i, p.PTS, end)
			}
			end += p.Duration
		}
		if samples := int64(len(planes[0]) / 4); end != samples {
			t.Errorf("%+v: the packets end at %d, not %d", test, end, samples)
		}
		if len(packets) != test.packets || checksum != test.checksum {
			t.Errorf("%+v: %d packets with the checksum %#x", test, len(packets), checksum)
		}
		if ratio := energyOf(codectest.Decode(t, format, packets)) / energyOf(planes); ratio < 0.5 || ratio > 1.5 {
			t.Errorf("%+v: the decoded samples have %.2f times the energy", test, ratio)
		}
	}
}

// TestEncodeShort encodes less audio than one packet contains. The packet must tell how many samples are not audio.
func TestEncodeShort(t *testing.T) {
	format, planes := encoderInput(2)
	const samples = 48
	for i := range planes {
		planes[i] = planes[i][:4*samples]
	}
	packets := codectest.Encode(t, "opus", format, encoderOptions("", ""), planes...)
	if len(packets) != 1 {
		t.Fatalf("got %d packets", len(packets))
	}
	p, size := packets[0], shortBlock<<3
	if p.Duration != encoderPadding+samples || p.SkipStart != encoderPadding || p.SkipEnd != size-encoderPadding-samples {
		t.Errorf("got the duration %d, and %d and %d samples without audio", p.Duration, p.SkipStart, p.SkipEnd)
	}
}

// TestEncoderErrors opens the encoder with parameters that it must reject.
func TestEncoderErrors(t *testing.T) {
	kind, err := avcodec.FindEncoder("opus")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		rate, channels int
		options        map[string]string
	}{
		{SampleRate, 2, nil}, {44100, 2, encoderOptions("", "")}, {SampleRate, 6, encoderOptions("", "")},
		{SampleRate, 2, encoderOptions("x", "")}, {SampleRate, 2, encoderOptions("", "1")}, {SampleRate, 2, encoderOptions("", "361")},
	} {
		format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: test.rate, Layout: avutil.DefaultLayout(test.channels)}
		if _, err := avcodec.OpenEncoder(kind, format, avutil.Rational{Num: 1, Den: test.rate}, avutil.NewOptions(test.options)); err == nil {
			t.Errorf("%+v: no error", test)
		}
	}
}

// codeRandom writes or reads random numbers with all methods of a coder.
//
// Parameters:
//   - c: the coder.
//   - laplace: the function that writes or reads a number with a Laplace distribution.
//   - seed: the seed for the numbers. A reader must use the seed of the writer.
//   - check: the function gets each number, and the number that the coder gives.
func codeRandom(c coder, laplace func(value int, zero uint32, decay int) int, seed uint64, check func(want, got int)) {
	random := rand.New(rand.NewPCG(seed, 0))
	for range 300 {
		switch value := random.IntN(10); random.IntN(7) {
		case 0:
			isSet := value == 0
			if c.flag(isSet, 1+value) != isSet {
				check(1, 0)
			}
		case 1:
			value = random.IntN(3)
			check(value, c.symbol(value, celtModelTapset))
		case 2:
			size := random.Uint32()>>random.IntN(30) + 2
			number := random.Uint32N(size)
			check(int(number), int(c.uniform(number, size)))
		case 3:
			count := 1 + random.IntN(20)
			number := random.Uint32N(1 << count)
			check(int(number), int(c.raw(number, count)))
		case 4:
			half := value/2 + 1
			check(value%(2*half+1), c.step(value%(2*half+1), half))
		case 5:
			steps := 2 * (1 + random.IntN(100))
			value = random.IntN(steps + 1)
			check(value, c.triangle(value, steps))
		case 6:
			// The writer can make this number smaller. It tells the reader by means of the function laplace.
			laplace(random.IntN(61)-30, uint32(1+random.IntN(200))<<7, (1+random.IntN(180))<<6)
		}
	}
}

// TestRangeCoder writes random numbers and reads them again.
func TestRangeCoder(t *testing.T) {
	for seed := range uint64(200) {
		var e rangeEncoder
		e.reset()
		var numbers []int // The numbers with a Laplace distribution.
		codeRandom(&e, func(value int, zero uint32, decay int) int {
			numbers = append(numbers, e.laplace(value, zero, decay))
			return 0
		}, seed, func(int, int) {})
		data := make([]byte, (e.tell()+7)/8)
		e.finish(data)

		d := newRangeDecoder(data, len(data))
		d.startRaw(len(data))
		check := func(want, got int) {
			if want != got {
				t.Fatalf("seed %d: got %d, want %d", seed, got, want)
			}
		}
		codeRandom(&d, func(_ int, zero uint32, decay int) int {
			check(numbers[0], d.laplace(zero, decay))
			numbers = numbers[1:]
			return 0
		}, seed, check)
		if d.tellFraction() != e.tellFraction() {
			t.Errorf("seed %d: the reader is at %d, the writer at %d", seed, d.tellFraction(), e.tellFraction())
		}
	}
}

// TestSearchPulses finds vectors for random spectra. The vectors must have the correct number of pulses and the index of each
// vector must give the same vector again.
func TestSearchPulses(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		x, pulses := make([]float32, 2+random.IntN(30)), 1+random.IntN(6)
		for i := range x {
			if random.IntN(3) > 0 {
				x[i] = float32(random.NormFloat64())
			}
		}
		y := make([]int32, len(x))
		length := new(pulseSearch).find(x, y, pulses)
		count, square := 0, 0
		for _, v := range y {
			count += int(max(v, -v))
			square += int(v * v)
		}
		if count != pulses || length != float32(square) {
			t.Fatalf("%v: %v has %d pulses, not %d. The square of the length is %v", x, y, count, pulses, length)
		}
		got := make([]int32, len(y))
		vectorAt(got, pulses, indexOf(y))
		for i, v := range got {
			if v != y[i] {
				t.Fatalf("the index of %v gives %v", y, got)
			}
		}
	}
}

// BenchmarkEncode measures the encoder.
func BenchmarkEncode(b *testing.B) {
	format, planes := encoderInput(2)
	b.SetBytes(int64(len(planes[0]) * len(planes)))
	for b.Loop() {
		codectest.Encode(b, "opus", format, encoderOptions("", ""), planes...)
	}
}

// BenchmarkSearchPulses measures the search of a vector.
func BenchmarkSearchPulses(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	x, y := make([]float32, 32), make([]int32, 32)
	for i := range x {
		x[i] = float32(random.NormFloat64())
	}
	search := new(pulseSearch)
	for b.Loop() {
		search.find(x, y, 12)
	}
}

// TestBestPulse compares the versions of [bestPulsePlain].
func TestBestPulse(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	for i := range 3000 {
		y, step := make([]int32, 1+random.IntN(maxBandSize)), int32(1-2*(i&1))
		var search pulseSearch
		product, square := float32(0), int32(0)
		for x := range y {
			search.sizes[x] = float32(random.IntN(20)) / 16 // Many values are equal.
			y[x] = int32(random.IntN(4))
			square += y[x] * y[x]
			product += float32(float32(y[x]) * search.sizes[x])
		}
		search.start(y, step)
		want := bestPulsePlain(&search, len(y), product, float32(square+1))
		for name, f := range bestPulse.All() {
			if got := f(&search, len(y), product, float32(square+1)); got != want {
				t.Fatalf("%s: the position is %d, and not %d", name, got, want)
			}
		}
	}
}

// BenchmarkBestPulse measures the versions of [bestPulsePlain].
func BenchmarkBestPulse(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	y := make([]int32, 32)
	var search pulseSearch
	for i := range y {
		search.sizes[i] = random.Float32()
	}
	search.start(y, 1)
	for name, f := range bestPulse.All() {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				f(&search, len(y), 1, 3)
			}
		})
	}
}

// TestRoundPulses compares the versions of [roundPulsesPlain].
func TestRoundPulses(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 8))
	for size := range maxBandSize {
		var search pulseSearch
		for i := range size {
			search.sizes[i] = float32(random.IntN(64)) / 16
		}
		want, got := make([]int32, size), make([]int32, size)
		square, count := roundPulsesPlain(&search, want, 2)
		products := search.temporary
		for name, f := range roundPulses.All() {
			search.temporary = [len(products)]float32{}
			s, c := f(&search, got, 2)
			if s != square || c != count || !slices.Equal(got, want) || products != search.temporary {
				t.Fatalf("%s: the results are different for %d values", name, size)
			}
		}
	}
}
