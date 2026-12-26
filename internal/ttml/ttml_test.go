// Tests of the times in TTML documents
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

package ttml_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/internal/ttml"
)

// parse reads a document with a body.
//
// Parameters:
//   - t: the test.
//   - attributes: the attributes of the root.
//   - body: the body.
func parse(t testing.TB, attributes, body string) *ttml.Document {
	t.Helper()
	d, err := ttml.Parse([]byte(`<tt xmlns="http://www.w3.org/ns/ttml" xmlns:ttp="http://www.w3.org/ns/ttml#parameter" ` + attributes + `>` + body + `</tt>`))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestTimes reads times in all formats.
func TestTimes(t *testing.T) {
	const second = time.Second
	for _, test := range []struct {
		attributes, begin string
		want              time.Duration
	}{
		{"", "01:02:03", 3723 * second},
		{"", "00:00:01.25", 1250 * time.Millisecond},
		{"", "00:00:01:15", 1500 * time.Millisecond},
		{`ttp:frameRate="25"`, "00:00:01:05", 1200 * time.Millisecond},
		{`ttp:frameRate="25" ttp:subFrameRate="2"`, "00:00:01:05.1", 1220 * time.Millisecond},
		{`ttp:frameRate="24" ttp:frameRateMultiplier="1000 1001"`, "24f", 1001 * time.Millisecond},
		{`ttp:frameRate="25"`, "25t", second},
		{`ttp:tickRate="10000000"`, "15000000t", 1500 * time.Millisecond},
		{"", "1.5h", 5400 * second},
		{"", "2m", 120 * second},
		{"", "250ms", 250 * time.Millisecond},
		{"", "7", 7 * second},
		{"", "x", 0},
		{"", "-3s", 0},
		{"", "1e300s", 0},
	} {
		points := parse(t, test.attributes, `<body><div><p begin="`+test.begin+`">x</p></div></body>`).Points()
		if !slices.Equal(points, []time.Duration{test.want, ttml.Forever}) {
			t.Errorf("%s: got %v, want %v", test.begin, points, test.want)
		}
	}
}

// TestSnapshots examines the times of elements that contain other elements.
func TestSnapshots(t *testing.T) {
	for _, test := range []struct{ body, want string }{
		{`<body begin="10s"><div begin="1s" end="5s"><p begin="1s">a</p><p end="2s">b</p></div></body>`, "11: b, 12: ab, 13: a, 15:"},
		{`<body timeContainer="seq"><div dur="2s"><p>a</p></div><div dur="1s"><p>b</p></div></body>`, "0: a, 2: b, 3:"},
		{`<body><div><p begin="1s" end="9s" dur="2s">a</p></div></body>`, "1: a, 3:"},
		{`<body><div><p begin="3s" end="2s">a</p><p begin="1s" end="2s"> </p></div></body>`, ""},
		{`<body><div><p begin="3s" end="4s">a</p><p begin="1s" end="2s">b</p></div></body>`, "1: b, 2:, 3: a, 4:"},
		{`<body><div><p begin="1s" end="2s"><span begin="500ms">a</span><metadata>y</metadata></p></div></body>`, "1.5: a, 2:"},
	} {
		d := parse(t, "", test.body)
		var parts []string
		for _, point := range d.Points() {
			part := fmt.Sprintf("%g:", point.Seconds())
			if body := d.Snapshot(point); body != nil {
				text := string(d.WriteChildren(body))
				for _, tag := range []string{"div", "p", "span"} { // The tags must have no attributes.
					text = strings.NewReplacer("<"+tag+">", "", "</"+tag+">", "", "<"+tag+"/>", "").Replace(text)
				}
				part += " " + text
			}
			parts = append(parts, part)
		}
		if got := strings.Join(parts, ", "); strings.ReplaceAll(got, ` xmlns="http://www.w3.org/ns/ttml"`, "") != test.want {
			t.Errorf("%s: got %s, want %s", test.body, got, test.want)
		}
	}
}

// BenchmarkSnapshots divides documents with many subtitles into parts. The time for each subtitle must not depend on their number.
func BenchmarkSnapshots(b *testing.B) {
	for _, count := range []int{100, 10000} {
		var body strings.Builder
		for i := range count {
			fmt.Fprintf(&body, `\n<p begin="%ds" end="%d.5s">Text <span>number</span> %d</p>`, i, i, i)
		}
		text := body.String()
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				d := parse(b, "", "<body><div>"+text+"</div></body>")
				for _, point := range d.Points() {
					if part := d.Snapshot(point); part != nil {
						d.Part(part, point, point+1)
					}
				}
			}
		})
	}
}
