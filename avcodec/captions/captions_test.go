// Tests for the decoder of digital captions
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

package captions

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// testBase is the time base of the test packets.
var testBase = avutil.Rational{Num: 1, Den: 1000}

// writer makes caption packets from the commands of a service.
type writer struct{ number int }

// packet returns a packet with one block. The block must have fewer than 32 bytes.
//
// Parameters:
//   - at: the time in milliseconds.
//   - service: the number of the service.
//   - commands: the commands.
func (w *writer) packet(at int64, service int, commands string) *avcodec.Packet {
	block := []byte{byte(service<<5 | len(commands))}
	if service >= 7 {
		block = []byte{byte(7<<5 | len(commands)), byte(service)}
	}
	block = append(block, commands...)
	if len(block)%2 == 0 {
		block = append(block, 0) // The size of a packet, with the byte for its number, is even.
	}
	data := []byte{0xFC, 0x94, 0x20, 0xFF, byte(w.number<<6 | (len(block)+1)/2), block[0]} // An analog caption is first.
	for pair := range slices.Chunk(block[1:], 2) {
		data = append(data, 0xFE, pair[0], pair[1])
	}
	w.number = (w.number + 1) % 4
	return &avcodec.Packet{Data: append(data, 0xFA, 0, 0), PTS: at, TimeBase: testBase}
}

// define returns the command that makes a window.
//
// Parameters:
//   - number: the number of the window.
//   - visible: true if the window is visible.
//   - anchor: the point to which the position refers.
//   - x, y: the position on the grid.
//   - rows: the number of rows.
func define(number int, visible bool, anchor, x, y, rows int) string {
	flags := byte(0x18)
	if visible {
		flags |= 0x20
	}
	return string([]byte{byte(0x98 + number), flags, byte(y), byte(x), byte(anchor<<4 | rows - 1), 31, 0x11})
}

// decode decodes digital captions. Refer to [decodeStream].
func decode(t testing.TB, options []string, packets ...*avcodec.Packet) (events []string) {
	t.Helper()
	return decodeStream(t, &avcodec.Parameters{ID: "eia_608"}, options, packets...)
}

// decodeStream returns a line for each event: the start, the duration and the text.
//
// Parameters:
//   - t: the test.
//   - stream: the format of the stream.
//   - options: the options of the decoder, in pairs. The option "decoder" is the name of the decoder.
//   - packets: the packets.
func decodeStream(t testing.TB, stream *avcodec.Parameters, options []string, packets ...*avcodec.Packet) (events []string) {
	t.Helper()
	values := map[string]string{"bitexact": "1"}
	for pair := range slices.Chunk(options, 2) {
		values[pair[0]] = pair[1]
	}
	name, given := values["decoder"]
	delete(values, "decoder")
	if !given {
		name = map[avcodec.ID]string{"eia_608": "cea708", avcodec.DVBTeletext: "teletext", "scte_18": "scte_18"}[stream.ID]
	}
	found, err := avcodec.DecoderByName(name)
	if err != nil {
		t.Fatal(err)
	}
	d, err := found.New(stream, avutil.NewOptions(values))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(packets, nil) {
		err := d.Decode(p, func(f *avutil.Frame) error {
			for _, r := range f.Subtitle.Regions {
				text := strings.SplitN(r.Event, ",", 9)[8]
				events = append(events, fmt.Sprintf("%d+%d %s", f.PTS/1000, f.Subtitle.End, text))
			}
			return nil
		})
		if err != nil {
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

// TestPopOn examines captions that a service prepares in an invisible window.
func TestPopOn(t *testing.T) {
	var w writer
	check(t, decode(t, nil,
		w.packet(1000, 1, define(0, false, 7, 105, 75, 2)+"Hello {you}\r"),
		w.packet(1500, 1, "\x90\x05\x80\x7F \x10\x25"), // Italic text.
		w.packet(2000, 1, "\x89\x01"),
		w.packet(5000, 1, "\x8A\x01"),
	), `2002+3000 {\an2\pos(192,259)}Hello \{{}you}\N{\i1}♪ …`)
}

// rollUpPackets returns the packets of a program that writes in a visible window with two rows.
func rollUpPackets() []*avcodec.Packet {
	var w writer
	return []*avcodec.Packet{
		w.packet(0, 1, define(1, true, 6, 0, 75, 2)+"\x92\x01\x00"),
		w.packet(1000, 1, "one "), w.packet(1500, 1, "two\x03"), w.packet(2000, 1, "\rthree "), w.packet(2500, 1, "four\x03"),
		w.packet(3000, 1, "\rfive\x03"), w.packet(4000, 1, "\x8F"),
	}
}

// TestRollUp examines words that a service adds to a visible window.
func TestRollUp(t *testing.T) {
	check(t, decode(t, nil, rollUpPackets()...),
		`1002+1000 {\an1\pos(38,259)}one two`,
		`2003+999 {\an1\pos(38,259)}one two\Nthree four`,
		`3003+999 {\an1\pos(38,259)}three four\Nfive`)
	if n := len(decode(t, []string{"real_time", "1"}, rollUpPackets()...)); n != 5 {
		t.Errorf("the decoder made %d subtitles in real time, not 5", n)
	}
}

// TestServices examines the selection of a service.
func TestServices(t *testing.T) {
	var w writer
	packets := []*avcodec.Packet{
		w.packet(0, 1, define(0, true, 0, 0, 0, 1)+"English\x03"),
		w.packet(0, 9, define(0, true, 0, 0, 0, 1)+"Espa\xF1ol\x03"),
		w.packet(1000, 1, "\x8C\xFF"), w.packet(1000, 9, "\x8C\xFF"),
	}
	check(t, decode(t, nil, packets...), `3+998 {\an7\pos(38,29)}English`)
	check(t, decode(t, []string{"service", "9"}, packets...), `3+998 {\an7\pos(38,29)}Español`)
}

// TestDelay examines a command that stops a service for some time.
func TestDelay(t *testing.T) {
	var w writer
	check(t, decode(t, nil,
		w.packet(0, 1, define(0, true, 0, 0, 0, 1)+"A\x03\x8D\x0A"), // The delay is one second.
		w.packet(500, 1, "B\x03"),
		w.packet(3000, 1, "\x8C\xFF"),
	), `3+2999 {\an7\pos(38,29)}AB`)
}

// TestMissingPacket examines a program that does not have one of its packets.
func TestMissingPacket(t *testing.T) {
	var w writer
	first := w.packet(0, 1, define(0, true, 0, 0, 0, 1)+"A\x03")
	w.number = 2
	check(t, decode(t, nil, first, w.packet(1000, 1, "B\x03"), w.packet(2000, 1, "C\x03"), w.packet(3000, 1, "\x88\x01")),
		`3+2999 {\an7\pos(38,29)}AC`)
}

// TestDirections examines the movement of the text in all directions.
func TestDirections(t *testing.T) {
	for scroll := leftToRight; scroll <= bottomToTop; scroll++ {
		for print := leftToRight; print <= bottomToTop; print++ {
			w := newWindow()
			w.defined, w.visible, w.rows, w.columns = true, true, 2, 3
			w.style = windowStyle{print, scroll}
			for range 200 {
				w.write('x')
				w.newLine()
			}
			w.backward()
			if w.text() == "" {
				t.Errorf("no text for the directions %d and %d", print, scroll)
			}
		}
	}
}

// FuzzDecoder gives damaged packets to the decoder.
func FuzzDecoder(f *testing.F) {
	for _, p := range rollUpPackets() {
		f.Add(p.Data, true)
	}
	f.Add([]byte("\xFC\x94\x25\xFC\x94\x25\xFC\x94\xAD\xFC\xC8\xE5\xFC\x91\x37\xFC\x92\xA1\xFC\x94\x2C\xFC\x94\x2F"), false)
	f.Fuzz(func(t *testing.T, data []byte, isService bool) {
		if !isService {
			for _, name := range []string{"cea708", "cc_dec"} {
				decode(t, []string{"decoder", name}, &avcodec.Packet{Data: data, TimeBase: testBase})
			}
			return
		}
		var w writer
		var packets []*avcodec.Packet
		for block := range slices.Chunk(data, 31) {
			packets = append(packets, w.packet(int64(len(packets))*100, 1, string(block)))
		}
		decode(t, nil, packets...)
	})
}

// BenchmarkDecoder measures the decoder with words in a visible window.
func BenchmarkDecoder(b *testing.B) {
	packets, size := rollUpPackets(), 0
	for _, p := range packets {
		size += len(p.Data)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		decode(b, nil, packets...)
	}
}

// alertData returns an alert with text in two languages.
func alertData() []byte {
	english := "eng\x01\x00\x00\x05Storm"
	spanish := "spa\x02\x00\x3F\x04\x00\xA1\x00T\x00\x00\x07ormenta"
	text := "\x02" + english + spanish
	return []byte("\x00\x00\x01EAS\x03TOR\x02No\x1E\x00\x00\x00\x00\x00\x1E\x00\x0B" + "\x00\x00\x00\x00\x00\x00\x00\x00" +
		string([]byte{0, byte(len(text))}) + text)
}

// TestAlert examines an emergency alert.
func TestAlert(t *testing.T) {
	stream := &avcodec.Parameters{ID: "scte_18"}
	p := &avcodec.Packet{Data: alertData(), PTS: 5000, TimeBase: testBase}
	want := fmt.Sprintf("%d+30000 Storm\\N¡Tormenta", avutil.NoTimestamp/1000) // The time of the packet applies.
	check(t, decodeStream(t, stream, nil, p), want)
	for size := range p.Data {
		if _, ok := ReadAlert(p.Data[:size]); ok {
			t.Errorf("the decoder accepts an alert with %d bytes", size)
		}
	}
}

// FuzzAlert gives damaged data to the function that reads alerts.
func FuzzAlert(f *testing.F) {
	f.Add(alertData())
	f.Fuzz(func(_ *testing.T, data []byte) { ReadAlert(data) })
}

// BenchmarkAnalog measures the decoder for captions in line 21 with a program that scrolls.
func BenchmarkAnalog(b *testing.B) {
	line := []byte("\xFC\x94\xAD\xFC\x94\xAD\xFC\x94\x70\xFC\x94\x70" + strings.Repeat("\xFC\xC8\xE5", 12))
	packets := []*avcodec.Packet{{Data: []byte("\xFC\x94\x25"), TimeBase: testBase}}
	for i := range 100 {
		packets = append(packets, &avcodec.Packet{Data: line, PTS: int64(i+1) * 1000, TimeBase: testBase})
	}
	b.SetBytes(int64(100 * len(line)))
	b.ReportAllocs()
	for b.Loop() {
		decode(b, []string{"decoder", "cc_dec"}, packets...)
	}
}
