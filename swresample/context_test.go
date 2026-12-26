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

package swresample

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// contextTest is a conversion that the port and the C version of FFmpeg do with the same input.
type contextTest struct {
	in, out Format
	options string // The options of the filter aresample, such as "filter_size=16:cutoff=0.8".
}

// String returns the name of the test.
func (c contextTest) String() string {
	return fmt.Sprintf("%s_%d_%s-%s_%d_%s_%s", c.in.Sample, c.in.Rate, c.in.Layout, c.out.Sample, c.out.Rate, c.out.Layout, c.options)
}

// rawNames gives the FFmpeg file format for each packed sample format.
var rawNames = map[avutil.SampleFormat]string{
	avutil.SampleU8: "u8", avutil.SampleS16: "s16le", avutil.SampleS32: "s32le",
	avutil.SampleFloat: "f32le", avutil.SampleDouble: "f64le",
}

// testSignal makes audio with tones, noise and samples at the limits.
//
// Parameters:
//   - f: the format.
//   - count: the number of samples in each channel.
func testSignal(f Format, count int) []byte {
	random := rand.New(rand.NewPCG(7, 7))
	var b []byte
	for i := range count {
		for c := range f.Layout.Channels {
			v := 0.6*math.Sin(float64(i*(c+3))*0.021) + 0.25*(random.Float64()*2-1)
			if i%997 < 20 {
				v = math.Copysign(0.999, v)
			}
			switch f.Sample {
			case avutil.SampleU8:
				b = append(b, byte(128+v*127))
			case avutil.SampleS16:
				b = binary.NativeEndian.AppendUint16(b, uint16(int16(v*32767)))
			case avutil.SampleS32:
				b = binary.NativeEndian.AppendUint32(b, uint32(int32(v*math.MaxInt32)))
			case avutil.SampleFloat:
				b = binary.NativeEndian.AppendUint32(b, math.Float32bits(float32(v)))
			case avutil.SampleDouble:
				b = binary.NativeEndian.AppendUint64(b, math.Float64bits(v))
			}
		}
	}
	return b
}

// convertAll sends audio through a context in frames of 1024 samples and returns the output.
//
// Parameters:
//   - t: the test.
//   - c: the conversion. Its formats are packed.
//   - signal: the input.
func convertAll(t testing.TB, c contextTest, signal []byte) []byte {
	t.Helper()
	values := map[string]string{}
	for pair := range strings.SplitSeq(c.options, ":") {
		if name, value, ok := strings.Cut(pair, "="); ok {
			values[name] = value
		}
	}
	o := avutil.NewOptions(values)
	options := ParseOptions(o)
	if err := o.Err(); err != nil {
		t.Fatal(err)
	}
	context, err := New(c.out, c.in, avutil.Rational{Num: 1, Den: c.in.Rate}, options)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	var frame avutil.Frame
	defer frame.Release()
	size := c.in.Layout.Channels * c.in.Sample.Size()
	pts := int64(0)
	for len(signal) > 0 {
		n := min(len(signal), 1024*size)
		src := avutil.Frame{
			Data: [][]byte{signal[:n]}, SampleFormat: c.in.Sample, SampleRate: c.in.Rate, Layout: c.in.Layout,
			Samples: n / size, PTS: pts,
		}
		if err := context.Convert(&frame, &src); err != nil {
			t.Fatal(err)
		}
		out = append(out, frame.Data[0]...)
		signal = signal[n:]
		pts += int64(src.Samples)
	}
	if err := context.Convert(&frame, nil); err != nil {
		t.Fatal(err)
	}
	return append(out, frame.Data[0]...)
}

// layout returns the layout with a name.
func layout(name string) avutil.ChannelLayout {
	l, err := avutil.ParseLayout(name)
	if err != nil {
		panic(err)
	}
	return l
}

// contextTests returns the conversions for [TestAgainstFFmpeg].
func contextTests() []contextTest {
	const s16, s32, flt, dbl, u8 = avutil.SampleS16, avutil.SampleS32, avutil.SampleFloat, avutil.SampleDouble, avutil.SampleU8
	mono, stereo := avutil.Mono, avutil.Stereo
	var all []contextTest
	add := func(in, out Format, options ...string) {
		all = append(all, contextTest{in, out, strings.Join(options, ":")})
	}
	rates := []int{2626, 8000, 44100, 48000, 96000}
	for _, format := range []avutil.SampleFormat{s16, s32, flt, dbl} {
		for _, in := range rates {
			for _, out := range rates {
				if in == out {
					continue
				}
				// These are the conversions of the FATE tests with the prefix swr-resample.
				internal := "internal_sample_fmt=" + format.String() + "p"
				add(Format{format, in, stereo}, Format{format, out, stereo}, internal, "exact_rational=0:linear_interp=0")
				add(Format{format, in, mono}, Format{format, out, mono}, internal, "exact_rational=0:linear_interp=1")
			}
		}
	}
	in, out := Format{flt, 44100, stereo}, Format{s16, 48000, stereo}
	for _, options := range []string{
		"filter_type=cubic", "filter_type=blackman_nuttall", "kaiser_beta=5", "filter_size=0", "filter_size=1", "filter_size=7",
		"filter_size=64:phase_shift=6", "cutoff=0.5", "phase_shift=2", "phase_shift=2:linear_interp=0", "flags=res",
		"filter_type=cubic:cutoff=1",
	} {
		add(in, out, options)
		add(out, in, options)
		add(Format{s16, 48000, mono}, Format{s16, 16000, mono}, options)
		add(Format{s16, 44100, mono}, Format{s16, 44100, mono}, options)
	}
	for _, method := range []string{
		"rectangular", "triangular", "triangular_hp", "lipshitz", "shibata", "low_shibata", "high_shibata", "f_weighted",
		"modified_e_weighted", "improved_e_weighted",
	} {
		for _, rate := range []int{44100, 48000, 8000} {
			for _, format := range []avutil.SampleFormat{s16, flt, dbl, s32} {
				add(Format{format, rate, stereo}, Format{u8, rate, stereo}, "dither_method="+method)
				if format != s16 {
					add(Format{format, rate, stereo}, Format{s16, rate, stereo}, "dither_method="+method)
				}
			}
			add(Format{s32, rate, mono}, Format{s16, 32000, mono}, "dither_method="+method)
			add(Format{s32, rate, mono}, Format{s16, rate, mono}, "tsf=s32p:dither_scale=1.7:dither_method="+method)
			if strings.HasSuffix(method, "ular") || method == "triangular_hp" {
				add(Format{s32, rate, mono}, Format{s32, rate, mono}, "tsf=s32p:output_sample_bits=20:dither_method="+method)
			}
		}
	}
	layouts := strings.Fields("mono stereo 2.1 3.0 3.0(back) 4.0 quad quad(side) 5.0 5.1 5.1(side) 6.1 6.1(front) 7.0 7.1 " +
		"7.1(wide) octagonal 5.1.4 5.1.2(back) 7.1.4 7.1.6 cube downmix 9.1.6 22.2 7.2.3")
	for i, from := range layouts {
		for j, to := range layouts {
			if i == j || from == "downmix" && to != "stereo" || to == "downmix" && from != "stereo" {
				continue
			}
			format := []avutil.SampleFormat{s16, flt, dbl}[(i+j)%3]
			options := []string{
				"", "matrix_encoding=dolby", "matrix_encoding=dplii", "clev=0.3:slev=0.4:lfe_mix_level=0.5",
				"rematrix_volume=0.7", "rematrix_volume=-0.8", "rematrix_maxval=0.5",
			}[(3*i+j)%7]
			add(Format{format, 48000, layout(from)}, Format{format, 48000, layout(to)}, options)
			if (i+j)%5 == 0 {
				add(Format{format, 48000, layout(from)}, Format{s16, 44100, layout(to)}, options)
			}
		}
	}
	add(Format{s16, 48000, stereo}, Format{s16, 48000, stereo}, "rmvol=2.5")
	add(Format{s16, 48000, stereo}, Format{u8, 48000, mono}, "rmvol=2.5:dither_method=triangular")
	add(Format{s32, 48000, stereo}, Format{s32, 48000, mono}, "tsf=s32p")
	for _, options := range []string{"async=1", "async=1000", "async=1:first_pts=0", "async=1:first_pts=5000", "min_comp=0.01:async=10"} {
		add(in, out, options)
		add(in, in, options)
	}
	return all
}

// TestAgainstFFmpeg compares the output of each conversion with the C version, without assembly code.
func TestAgainstFFmpeg(t *testing.T) {
	// Only the plain functions add floating-point numbers in the same order as the C code.
	usePlain(t, float32Arithmetic.products)
	usePlain(t, float64Arithmetic.products)
	compareWithFFmpeg(t, contextTests(), "-cpuflags", "0")
}

// TestAgainstAssembly compares the vector functions with the assembly code of FFmpeg.
func TestAgainstAssembly(t *testing.T) {
	name := ""
	for name = range float32Arithmetic.products.All() {
	}
	if name != "fma3" {
		t.Skip("this build or processor does not have the functions that agree with the assembly code")
	}
	var tests []contextTest
	for _, format := range []avutil.SampleFormat{avutil.SampleFloat, avutil.SampleDouble} {
		for _, rates := range [][2]int{{44100, 48000}, {48000, 44100}, {48000, 8000}, {8000, 44100}} {
			for _, options := range []string{"", "filter_size=5", "linear_interp=1:exact_rational=0:phase_shift=4"} {
				if strings.HasPrefix(options, "linear") && rates[1] < rates[0] {
					// The assembly code uses one coefficient too many if the length is not a multiple of 8.
					// Then it can read samples after the end of the input.
					continue
				}
				in, out := Format{format, rates[0], avutil.Stereo}, Format{format, rates[1], avutil.Stereo}
				tests = append(tests, contextTest{in, out, options})
			}
		}
	}
	compareWithFFmpeg(t, tests)
}

// usePlain selects the plain version of a function until the test ends.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
func usePlain[F any](t *testing.T, table *kernel.Table[F]) {
	best := table.Best
	t.Cleanup(func() { table.Best = best })
	for _, plain := range table.All() {
		table.Best = plain
		return
	}
}

// compareWithFFmpeg compares the output of the port and of the C version.
//
// Parameters:
//   - t: the test.
//   - tests: the conversions.
//   - arguments: more arguments for the C version.
func compareWithFFmpeg(t *testing.T, tests []contextTest, arguments ...string) {
	const count = 3 * 1024
	dir := t.TempDir()
	inputs := map[Format]string{}
	for i, c := range tests {
		signal := testSignal(c.in, count)
		if inputs[c.in] == "" {
			inputs[c.in] = filepath.Join(dir, fmt.Sprint(i))
			if err := os.WriteFile(inputs[c.in], signal, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(c.String(), func(t *testing.T) {
			t.Parallel()
			filter := fmt.Sprintf("aresample=%d:osf=%s:ochl=%s", c.out.Rate, c.out.Sample, c.out.Layout)
			if c.options != "" {
				filter += ":" + c.options
			}
			want := reftest.FFmpeg(t, append(slices.Clone(arguments), "-f", rawNames[c.in.Sample], "-ar", fmt.Sprint(c.in.Rate),
				"-ch_layout", c.in.Layout.String(), "-i", inputs[c.in], "-af", filter, "-f", rawNames[c.out.Sample], "-")...)
			compareSamples(t, c.out.Sample, convertAll(t, c, signal), want)
		})
	}
}

// TestProducts compares all versions of the functions that apply the filter.
func TestProducts(t *testing.T) {
	testProducts(t, &int16Arithmetic, 0)
	testProducts(t, &int32Arithmetic, 0)
	testProducts(t, &float32Arithmetic, 1e-6)
	testProducts(t, &float64Arithmetic, 1e-15)
}

// testProducts is [TestProducts] for one type.
//
// Parameters:
//   - t: the test.
//   - a: the operations for the type.
//   - tolerance: the largest permitted difference.
func testProducts[T sample](t *testing.T, a *arithmetic[T], tolerance float64) {
	random := rand.New(rand.NewPCG(1, 2))
	for length := 1; length < 70; length++ {
		src, filter := make([]T, length), make([]T, 2*((length+7)&^7))
		stride := len(filter) / 2
		for i := range src {
			// The largest samples find overflows.
			src[i] = a.clip(math.Copysign(float64(a.coefficient(1, 1)), random.Float64()-0.5))
			filter[i] = a.coefficient(random.Float64()-0.5, 2)
			filter[stride+i] = a.coefficient(random.Float64()-0.5, 2)
		}
		var common, linear T
		for name, p := range a.products.All() {
			c, l := p.common(src, filter[:stride]), p.linear(src, filter[:stride], filter[stride:], 3, 7)
			if name == "plain" {
				common, linear = c, l
			}
			if math.Abs(float64(c)-float64(common)) > tolerance*float64(length) || math.Abs(float64(l)-float64(linear)) > tolerance*float64(length) {
				t.Errorf("%s, %s, length %d: got %v and %v, want %v and %v", a.format, name, length, c, l, common, linear)
			}
		}
	}
}

// TestShaped32 checks noise shaping for 32-bit output. The C version has an overflow here that inverts the
// sound.
func TestShaped32(t *testing.T) {
	f := Format{avutil.SampleS32, 44100, avutil.Mono}
	signal := testSignal(f, 5000)
	out := convertAll(t, contextTest{f, f, "tsf=s32p:output_sample_bits=20:dither_method=lipshitz"}, signal)
	for i := 0; i < len(out); i += 4 {
		if in, got := value(f.Sample, signal[i:i+4]), value(f.Sample, out[i:i+4]); math.Abs(in-got) > 1e-4 {
			t.Fatalf("sample %d: got %g, want approximately %g", i/4, got, in)
		}
		if n := avutil.View[int32](append(bytes.Clone(out[i:i+4]), 0, 0, 0, 0))[0]; n&(1<<12-1) != 0 {
			t.Fatalf("sample %d uses more than 20 bits: %#x", i/4, n)
		}
	}
}

// TestSynchronize checks that the context fills gaps in the timestamps and removes overlaps.
func TestSynchronize(t *testing.T) {
	f := Format{avutil.SampleS16, 1000, avutil.Mono}
	o := DefaultOptions()
	o.Async = 1
	c, err := New(f, f, avutil.Rational{Num: 1, Den: 1000}, o)
	if err != nil {
		t.Fatal(err)
	}
	var frame avutil.Frame
	defer frame.Release()
	total := 0
	for _, pts := range []int64{0, 100, 500, 550} { // A gap of 300 samples, and then an overlap of 50 samples.
		src := avutil.Frame{Data: [][]byte{make([]byte, 200)}, SampleFormat: f.Sample, SampleRate: 1000, Layout: f.Layout, Samples: 100, PTS: pts}
		if err := c.Convert(&frame, &src); err != nil {
			t.Fatal(err)
		}
		if frame.PTS != int64(total) {
			t.Errorf("got timestamp %d after %d samples", frame.PTS, total)
		}
		total += frame.Samples
	}
	if err := c.Convert(&frame, nil); err != nil {
		t.Fatal(err)
	}
	if total += frame.Samples; total < 650 || total > 700 {
		t.Errorf("got %d samples, want approximately 650", total)
	}
}

// compareSamples makes sure that two signals are the same.
//
// Parameters:
//   - t: the test.
//   - format: the packed sample format.
//   - got, want: the signals.
func compareSamples(t *testing.T, format avutil.SampleFormat, got, want []byte) {
	t.Helper()
	if bytes.Equal(got, want) {
		return
	}
	// The last bit of a sine can be different from the C library.
	tolerance := 0.0
	if format == avutil.SampleDouble {
		tolerance = 1e-15
	}
	size, different, first, worst := format.Size(), 0, -1, 0.0
	for i := 0; i+size <= min(len(got), len(want)); i += size {
		if g, w := got[i:i+size], want[i:i+size]; !bytes.Equal(g, w) {
			difference := math.Abs(value(format, g) - value(format, w))
			if difference <= tolerance {
				continue
			}
			if first < 0 {
				first = i / size
			}
			different++
			worst = max(worst, difference)
		}
	}
	if different == 0 && len(got) == len(want) {
		return
	}
	t.Errorf("got %d samples, want %d; %d are different, the first is %d, the largest difference is %g",
		len(got)/size, len(want)/size, different, first, worst)
}

// value returns a sample as a number from -1 to 1.
//
// Parameters:
//   - format: the packed sample format.
//   - b: the bytes of the sample.
func value(format avutil.SampleFormat, b []byte) float64 {
	b = append(bytes.Clone(b), make([]byte, 8)...) // Align the memory.
	switch format {
	case avutil.SampleU8:
		return float64(b[0])/128 - 1
	case avutil.SampleS16:
		return float64(avutil.View[int16](b)[0]) / (1 << 15)
	case avutil.SampleS32:
		return float64(avutil.View[int32](b)[0]) / (1 << 31)
	case avutil.SampleFloat:
		return float64(avutil.View[float32](b)[0])
	default:
		return avutil.View[float64](b)[0]
	}
}

// BenchmarkContext measures the conversion of one second of stereo audio.
func BenchmarkContext(b *testing.B) {
	in := Format{avutil.SampleS16, 44100, avutil.Stereo}
	surround := Format{avutil.SampleFloat, 48000, layout("5.1")}
	for _, c := range []contextTest{
		{in, Format{avutil.SampleS16, 48000, avutil.Stereo}, ""},
		{in, Format{avutil.SampleS16, 48000, avutil.Stereo}, "tsf=s16p"},
		{in, Format{avutil.SampleS16, 48000, avutil.Stereo}, "tsf=s32p"},
		{in, Format{avutil.SampleS16, 48000, avutil.Stereo}, "tsf=dblp"},
		{in, Format{avutil.SampleS16, 48000, avutil.Stereo}, "exact_rational=0"},
		{surround, Format{avutil.SampleFloat, 48000, avutil.Stereo}, ""},
		{surround, Format{avutil.SampleS16, 48000, avutil.Stereo}, "dither_method=triangular"},
	} {
		signal := testSignal(c.in, c.in.Rate)
		b.Run(c.String(), func(b *testing.B) {
			for b.Loop() {
				convertAll(b, c, signal)
			}
		})
	}
}
