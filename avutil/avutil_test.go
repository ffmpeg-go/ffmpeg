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

package avutil

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// TestRescale checks each rounding mode, and products that do not fit in 64 bits.
func TestRescale(t *testing.T) {
	for _, c := range []struct {
		a, b, c  int64
		rounding Rounding
		want     int64
	}{
		{3, 1, 2, RoundNearest, 2},
		{-3, 1, 2, RoundNearest, -2},
		{5, 1, 4, RoundNearest, 1},
		{math.MaxInt64 / 2, 3, 3, RoundNearest, math.MaxInt64 / 2},
		{1 << 60, 1 << 40, 1 << 50, RoundNearest, 1 << 50},
	} {
		if got := Rescale(c.a, c.b, c.c, c.rounding); got != c.want {
			t.Errorf("Rescale(%d, %d, %d, %d) = %d, want %d", c.a, c.b, c.c, c.rounding, got, c.want)
		}
	}
	if got := RescaleTime(NoTimestamp, Microseconds, Rational{1, 25}); got != NoTimestamp {
		t.Errorf("an unknown time changed to %d", got)
	}
}

// TestCompareTimes compares times whose products need more than 64 bits.
func TestCompareTimes(t *testing.T) {
	const largest, smallest = math.MaxInt64, math.MinInt64 + 1
	seconds, thirds := Rational{1, 1}, Rational{1, 3}
	for _, c := range []struct {
		a     int64
		aBase Rational
		b     int64
		bBase Rational
		want  int
	}{
		{1, seconds, 3, thirds, 0}, {-1, seconds, -3, thirds, 0}, {1, seconds, 4, thirds, -1}, {-1, seconds, -4, thirds, 1},
		{0, seconds, -1, thirds, 1}, {largest, seconds, largest, thirds, 1}, {smallest, seconds, smallest, thirds, -1},
		{smallest, thirds, largest, seconds, -1}, {largest, thirds, largest / 3, seconds, 1},
	} {
		if got := CompareTimes(c.a, c.aBase, c.b, c.bBase); got != c.want {
			t.Errorf("CompareTimes(%d, %v, %d, %v) = %d, want %d", c.a, c.aBase, c.b, c.bBase, got, c.want)
		}
		if got := CompareTimes(c.b, c.bBase, c.a, c.aBase); got != -c.want {
			t.Errorf("CompareTimes(%d, %v, %d, %v) = %d, want %d", c.b, c.bBase, c.a, c.aBase, got, -c.want)
		}
	}
}

// TestParse checks the text of image sizes, frame rates and times.
func TestParse(t *testing.T) {
	size := func(s string) (any, error) {
		w, h, err := ParseImageSize(s)
		return [2]int{w, h}, err
	}
	rate := func(s string) (any, error) { return ParseFrameRate(s) }
	duration := func(s string) (any, error) { return ParseDuration(s) }
	for _, c := range []struct {
		parse func(string) (any, error)
		text  string
		want  any // Nil if the text is bad.
	}{
		{size, "cif", [2]int{352, 288}},
		{size, "640x480", [2]int{640, 480}},
		{size, "640", nil},
		{size, "0x4", nil},
		{size, "4x4x4", nil},
		{size, "", nil},
		{rate, "25", Rational{25, 1}},
		{rate, "ntsc", Rational{30000, 1001}},
		{rate, "30000/1001", Rational{30000, 1001}},
		{rate, "x", nil},
		{duration, "1.5", int64(1500000)},
		{duration, "-0.25", int64(-250000)},
		{duration, "01:02:03.5", int64(3723500000)},
		{duration, "20ms", int64(20000)},
		{duration, "7us", int64(7)},
		{duration, "1:60", nil},
		{duration, "1.x", nil},
		{duration, "99999999999999999999", nil},
		{duration, "", nil},
	} {
		got, err := c.parse(c.text)
		if (err != nil) != (c.want == nil) || err == nil && got != c.want {
			t.Errorf("%q: got %v and error %v, want %v", c.text, got, err, c.want)
		}
	}
}

// TestDict checks the order of the tags, the case of the keys and the change of names.
func TestDict(t *testing.T) {
	// text joins the tags.
	text := func(d *Dict) string {
		var b strings.Builder
		for key, value := range d.All() {
			fmt.Fprintf(&b, "%s=%s ", key, value)
		}
		return b.String()
	}
	var d, other Dict
	for _, key := range []string{"a", "b", "c"} {
		d.Set(key, "1")
	}
	d.Set("A", "2")
	if got := text(&d); got != "c=1 b=1 A=2 " {
		t.Errorf("after Set: %s", got)
	}
	other.Set("a", "3")
	other.Set("d", "4")
	d.Merge(&other)
	d.Delete("B")
	if got := text(&d); got != "c=1 d=4 A=2 " {
		t.Errorf("after Merge and Delete: %s", got)
	}
	if _, found := d.GetExact("a"); found {
		t.Error("GetExact ignored the case of the key")
	}
	names := []TagName{{"INAM", "a"}, {"ICMT", "c"}}
	d.ToNative(names)
	if got := text(&d); got != "ICMT=1 d=4 INAM=2 " {
		t.Errorf("after ToNative: %s", got)
	}
	d.ToGeneric(names)
	if got := text(&d); got != "c=1 d=4 a=2 " {
		t.Errorf("after ToGeneric: %s", got)
	}
}

// TestOptions checks good values, bad values and names that are not known.
func TestOptions(t *testing.T) {
	names := map[string]Rounding{"first": 1, "second": 2}
	o := NewOptions(map[string]string{"int": "5", "bool": "on", "choice": "second", "number": "1"})
	if o.Int("int", 1, 0, 9) != 5 || !o.Bool("bool", false) || Choice(o, "choice", 0, names) != 2 ||
		Choice(o, "number", 0, names) != 1 || o.Int("missing", 7, 0, 9) != 7 || o.Err() != nil {
		t.Errorf("good options are not correct: %v", o.Err())
	}
	o = NewOptions(map[string]string{"yes": "1", "no": "off", "auto": "auto"})
	if o.AutoBool("yes") != 1 || o.AutoBool("no") != 0 || o.AutoBool("auto") != -1 || o.AutoBool("missing") != -1 || o.Err() != nil {
		t.Errorf("the options with an automatic value are not correct: %v", o.Err())
	}
	o = NewOptions(map[string]string{"int": "10", "bool": "?", "choice": "third", "other": ""})
	o.Int("int", 1, 0, 9)
	o.Bool("bool", false)
	Choice(o, "choice", 0, names)
	if err := o.Err(); err == nil || strings.Count(err.Error(), "\n") != 3 {
		t.Errorf("want 4 errors, got: %v", err)
	}
}

// TestBuffer checks the count of the references.
func TestBuffer(t *testing.T) {
	b := NewBuffer(100)
	if len(b.Data) != 100 {
		t.Errorf("got %d bytes, want 100", len(b.Data))
	}
	b.Retain()
	b.Release()
	b.Release()
	defer func() {
		if recover() == nil {
			t.Error("there is no panic after too many releases")
		}
	}()
	b.Release()
}

// TestTrim checks that packed and planar frames lose the same samples.
func TestTrim(t *testing.T) {
	for _, format := range []SampleFormat{SampleS16, SampleS16Planar} {
		f := Frame{SampleFormat: format, SampleRate: 10, Layout: Stereo, Samples: 4, PTS: 5, Duration: 4}
		f.AllocateAudio()
		for _, plane := range f.Data {
			for i := range plane {
				plane[i] = byte(i)
			}
		}
		size := len(f.Data[0]) / 4
		f.Trim(1, 2, Rational{1, 10})
		if f.Samples != 2 || f.PTS != 6 || f.Duration != 2 || len(f.Data[0]) != 2*size || f.Data[0][0] != byte(size) {
			t.Errorf("%s: got %d samples at %d: %v", format, f.Samples, f.PTS, f.Data)
		}
		f.Release()
	}
}

// TestImageSizes checks the memory size of formats with different arrangements.
func TestImageSizes(t *testing.T) {
	for name, want := range map[string]int{
		"yuv420p": 35 + 2*4*3, "rgb24": 105, "pal8": 35 + 1024, "monow": 5, "nv12": 35 + 8*3, "yuv420p10le": 2 * (35 + 2*4*3),
	} {
		f, err := ParsePixelFormat(name)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ImageSize(f, 7, 5); got != want || err != nil {
			t.Errorf("%s: got %d bytes and error %v, want %d", name, got, err, want)
		}
	}
	if _, err := ImageSize(PixelFormatYUV420P, 1<<20, 1<<20); err == nil {
		t.Error("a very large image is permitted")
	}
}

// TestLayouts checks the text of layouts that are not in the table of standard layouts.
func TestLayouts(t *testing.T) {
	for text, want := range map[string]string{"FL+FR": "stereo", "FL+LFE": "2 channels (FL+LFE)", "0x3": "stereo", "3c": "2.1", "3C": "3 channels", "2 channels (FL+LFE)": "2 channels (FL+LFE)",
		"FR+FL": "2 channels (FR+FL)", "ambisonic 1+stereo": "ambisonic 1+stereo", "UNK+UNK": "2 channels",
		"ambisonic 1+FR+FL+UNK+USR60": "ambisonic 1+4 channels (FR+FL+UNK+USR60)", "AMBI1+AMBI0": "2 channels (AMBI1+AMBI0)",
		"FL+UNSD": "2 channels (FL+UNSD)"} {
		l, err := ParseLayout(text)
		if err != nil || l.String() != want {
			t.Errorf("%s: got %q and error %v, want %q", text, l, err, want)
		}
	}
	for _, text := range []string{"3 channels (FL+LFE)", "2 channels (FL+LFE", "x channels (FL+LFE)", "2 channels (FL+LFE).", "ambisonic x", "ambisonic 32", "ambisonic 1+AMBI4", "FL+XX"} {
		if l, err := ParseLayout(text); err == nil {
			t.Errorf("%s: got %v, not an error", text, l)
		}
	}
}

// TestTablesAgainstFFmpeg compares the names of the layouts and the pixel formats with the C version.
func TestTablesAgainstFFmpeg(t *testing.T) {
	// rows returns the words in each line after the title.
	rows := func(option, title string) [][]string {
		_, table, _ := bytes.Cut(reftest.FFmpeg(t, option), []byte(title))
		var all [][]string
		for lines := bufio.NewScanner(bytes.NewReader(table)); lines.Scan(); {
			if words := strings.Fields(lines.Text()); len(words) > 1 {
				all = append(all, words)
			}
		}
		if len(all) < 30 {
			t.Fatalf("%s has only %d rows", option, len(all))
		}
		return all
	}
	for _, row := range rows("-layouts", "DECOMPOSITION")[1:] {
		if row[0] == "NAME" {
			continue
		}
		l, err := ParseLayout(row[0])
		other, errOther := ParseLayout(row[1])
		if err != nil || errOther != nil || l != other || l.String() != row[0] {
			t.Errorf("%v: got %v and %v, %v, %v", row, l, other, err, errOther)
		}
	}
	for _, row := range rows("-pix_fmts", "-----") {
		f, err := ParsePixelFormat(row[1])
		if err != nil {
			t.Error(err)
			continue
		}
		d := f.Descriptor()
		if got := fmt.Sprint(d.Components, d.BitsPerPixel()); got != row[2]+" "+row[3] {
			t.Errorf("%s: got %s, want %s %s", f, got, row[2], row[3])
		}
	}
}

// TestTimecode compares timecodes with the values of FFmpeg.
func TestTimecode(t *testing.T) {
	ntsc := Rational{Num: 30000, Den: 1001}
	for _, test := range []struct {
		start string
		rate  Rational
		frame int
		want  string
	}{
		{"00:00:59;29", ntsc, 1, "00:01:00;02"},
		{"00:09:59;29", ntsc, 1, "00:10:00;00"},
		{"01:02:03:04", Rational{Num: 25, Den: 1}, 22, "01:02:04:01"},
		{"00:00:00:00", Rational{Num: 120, Den: 1}, 7, "00:00:00:007"},
	} {
		timecode, err := ParseTimecode(test.rate, test.start)
		if err != nil {
			t.Fatal(err)
		}
		if got := timecode.FramesPerSecond(); got != (test.rate.Num+test.rate.Den-1)/test.rate.Den {
			t.Errorf("%s: got %d frames each second", test.start, got)
		}
		if got := timecode.Text(test.frame); got != test.want {
			t.Errorf("%s + %d: got %s, want %s", test.start, test.frame, got, test.want)
		}
		var want [4]int
		for i, digits := range strings.FieldsFunc(test.want, func(r rune) bool { return r == ':' || r == ';' }) {
			want[i], _ = strconv.Atoi(digits)
		}
		var got [4]int
		if got[0], got[1], got[2], got[3] = timecode.Digits(test.frame); got != want {
			t.Errorf("%s + %d: got the digits %v, want %v", test.start, test.frame, got, want)
		}
	}
	if _, err := ParseTimecode(Rational{Num: 25, Den: 1}, "00:00:00;00"); err == nil {
		t.Error("a drop frame timecode with 25 frames per second must be an error")
	}
	if _, err := ParseTimecode(ntsc, "10:00"); err == nil {
		t.Error("an incomplete timecode must be an error")
	}
}

// TestReduce makes sure that only the numerator of a fraction has a sign, as in FFmpeg.
func TestReduce(t *testing.T) {
	const limit = math.MaxInt32
	for _, c := range []struct {
		num, den int64
		want     Rational
		exact    bool
	}{
		{6, 4, Rational{3, 2}, true}, {-6, 4, Rational{-3, 2}, true}, {6, -4, Rational{-3, 2}, true}, {-6, -4, Rational{3, 2}, true},
		{0, -5, Rational{0, 1}, true}, {math.MinInt64, 1, Rational{-limit, 1}, false}, {1 << 33, 3, Rational{limit, 1}, false},
	} {
		if got, exact := Reduce(c.num, c.den, limit); got != c.want || exact != c.exact {
			t.Errorf("Reduce(%d, %d) is %v, %t, want %v, %t", c.num, c.den, got, exact, c.want, c.exact)
		}
	}
}

// TestNearest examines the comparison of distances between fractions.
func TestNearest(t *testing.T) {
	rates := []Rational{{24, 1}, {25, 1}, {30000, 1001}, {30, 1}}
	for _, test := range []struct{ value, want Rational }{
		{Rational{1, 1}, rates[0]}, {Rational{49, 2}, rates[0]}, {Rational{25, 1}, rates[1]}, {Rational{2997, 100}, rates[2]}, {Rational{60, 1}, rates[3]},
	} {
		if got := test.value.Nearest(rates); got != test.want {
			t.Errorf("%v: got %v, want %v", test.value, got, test.want)
		}
	}
	if got := (Rational{49, 2}).CompareDistance(rates[0], rates[1]); got != 0 {
		t.Errorf("equal distances: got %d", got)
	}
}
