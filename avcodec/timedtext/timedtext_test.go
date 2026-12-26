// Tests of the decoders for text subtitles with a layout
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

package timedtext_test

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	_ "github.com/avsuite-go/ffmpeg/avcodec/timedtext"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/subtest"
)

// milliseconds is the time base of the packets.
var milliseconds = avutil.Rational{Num: 1, Den: 1000}

// decode returns a line for each event: the start, the duration and the text. The duration is zero if it is that of the packet.
//
// Parameters:
//   - t: the test.
//   - id: the codec.
//   - extra: the extra data of the stream.
//   - packets: the packets.
func decode(t testing.TB, id avcodec.ID, extra []byte, packets ...*avcodec.Packet) (events []string) {
	t.Helper()
	found, err := avcodec.FindDecoder(id)
	if err != nil {
		t.Fatal(err)
	}
	d, err := found.New(&avcodec.Parameters{Type: avcodec.Subtitle, ID: id, Extradata: extra}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(packets, nil) {
		if err := d.Decode(p, func(f *avutil.Frame) error {
			s := f.Subtitle
			events = append(events, fmt.Sprintf("%d+%d %s", s.Start, max(s.End, s.Start)-s.Start, ass.ParseEvent(s.Regions[0].Event).Text))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return events
}

// check compares events with the correct events.
//
// Parameters:
//   - t: the test.
//   - got, want: the events.
func check(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// packet returns a packet.
//
// Parameters:
//   - start, duration: the times in milliseconds.
//   - data: the data.
func packet(start, duration int64, data string) *avcodec.Packet {
	return &avcodec.Packet{Data: []byte(data), PTS: start, DTS: start, Duration: duration, TimeBase: milliseconds}
}

// markup returns a TTML document.
//
// Parameters:
//   - attributes: the attributes of the root.
//   - head, body: the contents of these elements.
func markup(attributes, head, body string) string {
	return `<tt xmlns="http://www.w3.org/ns/ttml" xmlns:tts="http://www.w3.org/ns/ttml#styling" xmlns:ttp="http://www.w3.org/ns/ttml#parameter" ` +
		attributes + `><head>` + head + `</head><body><div>` + body + `</div></body></tt>`
}

// TestMarkupStyles examines the styles of TTML.
func TestMarkupStyles(t *testing.T) {
	const styles = `<styling><style xml:id="a" tts:color="red" tts:fontWeight="bold"/><style xml:id="b" style="a" tts:color="rgb(0,255,0)"/></styling>`
	for _, test := range []struct{ attributes, body, want string }{
		{"", `<p style="b">x</p>`, `{\b1\1c&H00FF00&}x`},
		{"", `<p style="a b">x <span style="a">y</span></p>`, `{\b1\1c&H00FF00&}x {\1c&H0000FF&}y`},
		{"", `<p tts:textDecoration="underline lineThrough">x<span tts:textDecoration="none">y</span></p>`, `{\u1\s1}x{\u0\s0}y`},
		{"", `<p tts:color="#FFFFFF80">x</p>`, `{\1a&H7F&}x`},
		{"", `<p tts:textOutline="blue 2px">x<span tts:textOutline="none">y</span></p>`, `{\3c&HFF0000&}x{\bord0}y`},
		{"", `<p tts:fontSize="50%">x<span tts:fontSize="200%">y</span></p>`, `{\fs8}x{\fs16}y`},
		{"", `<p tts:fontSize="1c">x</p>`, `{\fs22}x`},
		{`tts:extent="1920px 1080px"`, `<p tts:fontSize="54px">x</p>`, `{\fs17}x`},
		{"", `<p tts:fontFamily="'Times New Roman', serif">x</p>`, `{\fnTimes New Roman}x`},
		{"", `<p>x<span tts:display="none">y</span>z</p>`, `xz`},
		{"", `<p>x<span tts:visibility="hidden">y</span></p>`, `x{\1a&HFF&}y`},
		{"", `<p tts:direction="rtl">x</p>`, "\u2067x\u2069"},
		{"", "<p>  a \n b<br/> c </p>", `a b\Nc`},
		{"", "<p xml:space=\"preserve\">a  b\nc</p>", `a  b\Nc`},
		{"", `<p>{\b1}</p>`, "\\{{}\\\u2060b1}"},
		{"", `<p tts:textAlign="right">x</p>`, `{\an3}x`},
	} {
		check(t, decode(t, "ttml", nil, packet(0, 1000, markup(test.attributes, styles, test.body))), "0+0 "+test.want)
	}
}

// TestMarkupRegions examines the positions of the regions of TTML.
func TestMarkupRegions(t *testing.T) {
	for _, test := range []struct{ attributes, region, want string }{
		{"", ``, `{\an7}`},
		{"", `tts:displayAlign="after" tts:textAlign="center"`, ``},
		{"", `tts:origin="10% 20%" tts:extent="50% 40%" tts:displayAlign="center" tts:textAlign="right"`, `{\an6\pos(230,115)}`},
		{`ttp:cellResolution="40 20"`, `tts:origin="4c 10c"`, `{\an7\pos(38,144)}`},
		{`tts:extent="200px 100px"`, `tts:origin="50px 50px"`, `{\an7\pos(96,144)}`},
		{"", `tts:origin="50px 50px"`, `{\an7}`},
	} {
		head := `<layout><region xml:id="r" ` + test.region + `/></layout>`
		check(t, decode(t, "ttml", nil, packet(0, 0, markup(test.attributes, head, `<p region="r">x</p>`))), "0+0 "+test.want+"x")
	}
	check(t, decode(t, "ttml", nil, packet(0, 0, markup("", `<layout><region xml:id="r"/></layout>`, `<p>a</p><p region="r">b</p><p>c</p>`))),
		`0+0 a\Nc`, `0+0 {\an7}b`)
}

// TestMarkupTimes decodes documents that have more than one part, as in MP4 files.
func TestMarkupTimes(t *testing.T) {
	document := markup("", "", `<p begin="1s" end="2s">a</p><p begin="2s" end="4s">b</p>`)
	check(t, decode(t, "ttml", nil, packet(1000, 3000, document)), "0+1000 a", "1000+2000 b")
	check(t, decode(t, "ttml", nil, packet(1500, 1500, document)), "0+500 a", "500+1000 b")   // A part of the document.
	check(t, decode(t, "ttml", nil, packet(9000, 2500, document)), "0+1000 a", "1000+1500 b") // Another program changed the time.
	short := markup("", "", `<p begin="1s" end="2s">a</p>`)
	check(t, decode(t, "ttml", nil, packet(1000, 3000, short)), "0+1000 a") // The next text comes later.
	check(t, decode(t, "ttml", nil, packet(5000, 500, short)), "0+0 a")
}

// TestUniversal examines USF without a header and with incorrect values.
func TestUniversal(t *testing.T) {
	check(t, decode(t, "usf", nil, packet(0, 0, `<text>a<br/>b</text><image>x.png</image><text alignment="TopRight">c</text>`)),
		`0+0 a\Nb`, `0+0 {\an9}c`)
	header := `<USFSubtitles><styles><style name="Default"><fontstyle size="-20" color="#80FF0000" alpha="150" outline-color="red"/></style></styles></USFSubtitles>`
	check(t, decode(t, "usf", []byte(header), packet(0, 0, `<text style="none">a</text>`)), `0+0 {\fs20\1c&H0000FF&\1a&H80&}a`)
}

// broadcast returns a block of EBU STL.
//
// Parameters:
//   - row: the vertical position.
//   - side: the justification.
//   - text: the text.
func broadcast(row, side byte, text string) string {
	return string([]byte{3: 0xFF, 13: row, 14: side, 15: 0}) + text + strings.Repeat("\x8F", 112-len(text))
}

// TestBroadcast examines the codes of EBU STL.
func TestBroadcast(t *testing.T) {
	header := []byte(strings.Repeat(" ", 1024))
	for _, test := range []struct{ characters, block, want string }{
		{"00", broadcast(20, 2, "\x80a\x82b\x81c\x83d"), `{\i1}a{\u1}b{\i0}c{\u0}d`},
		{"00", broadcast(20, 2, "\x01a \x8A\x8Ab"), `{\1c&H0000FF&}a\N{\1c&HFFFFFF&}b`},
		{"00", broadcast(20, 3, "\xC2e\xC2\xC2"), `{\an3}é`},
		{"00", broadcast(1, 0, "{x}"), `{\an8}\{{}x}`},
		{"01", broadcast(20, 2, "\xBF\xE0"), "Пр"},
	} {
		copy(header[12:], test.characters)
		check(t, decode(t, "ebu_stl", header, packet(0, 0, test.block)), "0+0 "+test.want)
	}
}

// segment returns a segment of a Blu-ray disc.
//
// Parameters:
//   - kind: the type.
//   - parts: the contents.
func segment(kind byte, parts ...string) string {
	data := strings.Join(parts, "")
	return string(binary.BigEndian.AppendUint16([]byte{kind}, uint16(len(data)))) + data
}

// sized returns data with its size before it.
//
// Parameters:
//   - parts: the data.
func sized(parts ...string) string { return segment(0, parts...)[1:] }

// TestDisc examines HDMV TextST: the styles, the palettes and the items of a text.
func TestDisc(t *testing.T) {
	const (
		area      = "\x00\xC0\x03\x00\x06\x00\x00\xC8" // The region: x 192, y 768, width 1536, height 200.
		box       = "\x00\x00\x00\x00\x06\x00\x00\xC8"
		font      = "\x05\x36\x01\x02\x02" // Bold with an outline, 54 pixels, the colors 1 and 2, and a medium line.
		userStyle = "123456789012345"
		white     = "\x01\xEB\x80\x80\xFF"
		black     = "\x02\x10\x80\x80\xFF"
		red       = "\x03\x3F\xF0\x66\xFF"
	)
	style := "\x07" + area + "\x00\x00" + box + "\x01\x02\x03\x00\x00" + font
	styles := segment(0x81, "\x00\x00\x01\x01", style, userStyle, sized(white, black))
	// The times are 1 second and 3.5 seconds.
	const times = "\x00\x00\x01\x5F\x90\x00\x00\x04\xCE\x78"
	text := sized("\x1B\x01\x02Hi\x1B\x0A\x00\x1B\x03\x03\x02\x02\x01\x1B\x05\x01\x03\x1B\x01\x05there\x1B\x0B\x00\x1B\x01\x01!")
	first := segment(0x82, times, "\x80", sized(red), "\x01", "\x40\x07", text)
	want := `0+2500 {\an2\pos(192,258)}{\b1\fs17\bord2}Hi\N{\b0\i1\1c&H0001FF&\bord0}there{\b1\i0\1c&HFFFFFF&\bord2}!`
	check(t, decode(t, "hdmv_text_subtitle", []byte(styles), packet(0, 0, first)), want)
	check(t, decode(t, "hdmv_text_subtitle", nil, packet(0, 0, styles), packet(0, 0, first)), want)

	unknown := segment(0x82, times, "\x00", "\x01", "\x00\x09", sized("\x1B\x01\x01x"))
	check(t, decode(t, "hdmv_text_subtitle", nil, packet(0, 0, unknown)), "0+2500 x")
}

// codecs lists the codecs of the package.
var codecs = []avcodec.ID{"ttml", "usf", "ebu_stl", "hdmv_text_subtitle"}

// FuzzDecoders decodes random data. The decoders must not stop the program.
func FuzzDecoders(f *testing.F) {
	f.Add(byte(0), []byte{}, subtest.Load(f, "example.ttml"))
	f.Add(byte(1), []byte("<USFSubtitles/>"), []byte(`<text style="x" horizontal-margin="5%">a<i>b</i></text>`))
	f.Add(byte(2), subtest.Load(f, "example-ebu.stl")[:1024], []byte(broadcast(1, 1, "\x01a\x80b\x8Ac")))
	f.Add(byte(3), []byte{}, []byte(segment(0x82, "\x00\x00\x01\x5F\x90\x00\x00\x04\xCE\x78\x00\x01\x00\x09", sized("\x1B\x01\x01x"))))
	f.Fuzz(func(t *testing.T, number byte, extra, data []byte) {
		found, err := avcodec.FindDecoder(codecs[int(number)%len(codecs)])
		if err != nil {
			t.Fatal(err)
		}
		d, err := found.New(&avcodec.Parameters{Type: avcodec.Subtitle, ID: found.ID, Extradata: extra}, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		for _, p := range []*avcodec.Packet{packet(1000, 500, string(data)), nil} {
			d.Decode(p, func(*avutil.Frame) error { return nil })
		}
	})
}

// BenchmarkDecoders decodes one subtitle of each format.
func BenchmarkDecoders(b *testing.B) {
	broadcastHeader := subtest.Load(b, "example-ebu.stl")[:1024]
	for _, test := range []struct {
		id    avcodec.ID
		extra []byte
		data  string
	}{
		{"ttml", nil, string(subtest.Load(b, "example.ttml"))},
		{"usf", nil, `<text>Hello <i>big</i> world<br/>of <font color="#FF0000">colors</font></text>`},
		{"ebu_stl", broadcastHeader, broadcast(20, 2, "\x0B\x0BThe first line\x8A\x0B\x0B\x06and\x03the second")},
		{"hdmv_text_subtitle", nil, segment(0x82, "\x00\x00\x01\x5F\x90\x00\x00\x04\xCE\x78\x00\x01\x00\x09", sized("\x1B\x01\x05Hello"))},
	} {
		b.Run(string(test.id), func(b *testing.B) {
			b.SetBytes(int64(len(test.data)))
			for b.Loop() {
				decode(b, test.id, test.extra, packet(1000, 500, test.data))
			}
		})
	}
}
