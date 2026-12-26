// Tests for the messages of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestNumbers examines the examples of table 4 in the transport specification, and the limits of each size.
func TestNumbers(t *testing.T) {
	for _, test := range []struct {
		data  string
		value uint64
	}{
		{"\x25", 37}, {"\x80\x25", 37}, {"\xbb\xbd", 15293}, {"\xed\x7f\x3e\x7d", 226442877}, {"\xfa\xa1\xa0\xe4\x03\xd8", 2893212287960},
		{"\xfc\x89\x98\xab\xc6\x6b\xc0", 151288809941952}, {"\xfe\xfa\x31\x8f\xa8\xe3\xca\x11", 70423237261249041},
		{strings.Repeat("\xff", 9), math.MaxUint64},
	} {
		if got, err := readNumber(strings.NewReader(test.data)); got != test.value || err != nil {
			t.Errorf("%x: got %d and %v, want %d", test.data, got, err, test.value)
		}
		f := fields{data: []byte(test.data)}
		if got := f.number(); got != test.value || f.err != nil || len(f.data) != 0 {
			t.Errorf("%x: a message has %d and %v, want %d", test.data, got, f.err, test.value)
		}
		if _, err := readNumber(strings.NewReader(test.data[:len(test.data)-1])); err == nil {
			t.Errorf("%x: no error for a number that is not complete", test.data)
		}
	}
	for size := 1; size <= largestNumber; size++ {
		largest := uint64(math.MaxUint64)
		if size < largestNumber {
			largest = 1<<(7*size) - 1
		}
		for _, value := range []uint64{largest, largest>>7 + 1} {
			data := appendNumber(nil, value)
			if got, err := readNumber(bytes.NewReader(data)); len(data) != size || got != value || err != nil {
				t.Errorf("%d: got %d and %v from %x, want %d bytes", value, got, err, data, size)
			}
		}
	}
}

// TestNames examines the names of tracks in addresses.
func TestNames(t *testing.T) {
	for text, want := range map[string]trackName{
		"customer-live--catalog": {[]string{"customer", "live"}, "catalog"},
		"--catalog":              {nil, "catalog"},
		"a.2db.2f--.00x_":        {[]string{"a-b/"}, "\x00x_"},
	} {
		got, err := parseTrackName(text)
		if err != nil || !got.equal(&want) || got.String() != text {
			t.Errorf("%s: got %q and %v, want %q", text, got, err, want)
		}
	}
	for _, text := range []string{"", "a", "a--", "a--b.4", "a--b.zz", "a-.zz--b", "-a--b", strings.Repeat("a-", 32) + "a--b", "--" + strings.Repeat("a", longestName+1)} {
		if got, err := parseTrackName(text); err == nil {
			t.Errorf("%.40s: got %.40q without an error", text, got.name)
		}
	}
}

// TestAddresses examines the addresses of sessions.
func TestAddresses(t *testing.T) {
	for text, want := range map[string]struct {
		host, path, track, token string
		carrier                  carrierKind
	}{
		"moqt://host":                            {host: "host:443", path: "/", track: "--catalog"},
		"moqt://host:4443/live?a=b":              {host: "host:4443", path: "/live?a=b", track: "--catalog"},
		"moqt://a:b@host/x":                      {host: "host:443", path: "/x", track: "--catalog", token: "Basic YTpi"},
		"moqt://host/x#msf:a-b--c&connection=wt": {host: "host:443", path: "/x", track: "a-b--c", carrier: webTransport},
		"moqt://host#msf:a--c&cat=eHl6":          {host: "host:443", path: "/", track: "a--c", token: "xyz"},
	} {
		o := new(connectionOptions)
		a, err := parseAddress(text, o)
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		if a.HostPort() != want.host || a.path != want.path || a.track.String() != want.track || o.token != want.token || o.carrier != want.carrier {
			t.Errorf("%s: got %s, %s, %s, %q and %d", text, a.HostPort(), a.path, &a.track, o.token, o.carrier)
		}
	}
	for _, text := range []string{"moqt://host#x", "moqt://host#msf:a", "moqt://host#msf:--a&cat=%"} {
		if _, err := parseAddress(text, new(connectionOptions)); err == nil {
			t.Errorf("%s: no error", text)
		}
	}
}

// messages returns one message of each type.
func messages() []*message {
	track := trackName{[]string{"live", "one"}, "video"}
	options := []parameter{
		{kind: 0x02, value: 5000}, {kind: tokenParameter, data: []byte("token")}, {kind: largestObjectParameter, value: 7, more: 300},
		{kind: pausedParameter, value: 1}, fromCurrentGroup, {kind: 0x22, value: 2},
		{kind: fillParameter, inner: []parameter{{kind: 0x20, value: 128}, {kind: filterParameter, list: []uint64{4, 1, 2, 3, 4}}}},
		{kind: 0x34, data: appendNamespace(nil, []string{"x"})},
	}
	details := properties{{kind: 2, value: 1 << 40}, {kind: timescaleProperty, value: 90000}, {kind: videoConfigProperty, data: []byte{1, 2}}}
	var list []*message
	for kind, layout := range layouts {
		m := &message{kind: kind}
		for _, p := range layout {
			switch p {
			case requestPart:
				m.request = 6
			case namespacePart:
				m.track.namespace = track.namespace
			case namePart:
				m.track.name = track.name
			case aliasPart:
				m.alias = 1 << 20
			case parametersPart:
				m.parameters = options
			case propertiesPart:
				m.properties = details
			case codePart:
				m.code = 0x10
			case countPart:
				m.count = 1 << 30
			case reasonPart:
				m.reason = "reason"
			case addressPart:
				m.address = "moqt://other"
			}
		}
		list = append(list, m)
	}
	slices.SortFunc(list, func(a, b *message) int { return int(a.kind) - int(b.kind) })
	return list
}

// TestMessages writes and reads each type of message, and reads damaged messages.
func TestMessages(t *testing.T) {
	for _, m := range messages() {
		data := m.appendTo(nil)
		got, err := readMessage(bytes.NewReader(data))
		if err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("message %#x: got %+v and %v, want %+v", m.kind, got, err, m)
		}
		for size := range data {
			if _, err := readMessage(bytes.NewReader(data[:size])); err == nil || err == io.EOF && size > 0 {
				t.Errorf("message %#x with %d bytes: got the error %v", m.kind, size, err)
			}
		}
	}
	body := func(kind messageKind, data string) string {
		return string(appendBytes(appendNumber(nil, uint64(kind)), data))
	}
	for data, code := range map[string]closeCode{
		"\x7f\x00":                                                               unexpectedMessage,
		"\x02\xff" + strings.Repeat("\xff", 8):                                   fieldTooLong,
		body(requestUpdate, "\x01"):                                              malformedMessage,
		body(requestUpdate, "\x01\x00\x00"):                                      malformedMessage,
		body(requestUpdate, "\x01\x01\x7f"):                                      badParameter,
		body(requestUpdate, "\x01\x01\x21\x09"):                                  badParameter,
		body(requestUpdate, "\x01\x01\x23\x01\x23\x00"):                          badParameter,
		body(requestUpdate, "\x01\x02\x02\x00"+strings.Repeat("\xff", 9)+"\x00"): deltaOverflow,
		body(subscribe, "\x00\x21"):                                              badNamespace,
		body(subscribe, "\x00\x01\x00"):                                          badNamespace,
		body(setup, "\x01\xff"+strings.Repeat("\xff", 8)):                        fieldTooLong,
		body(setup, "\x02\x01"+strings.Repeat("\xff", 9)):                        deltaOverflow,
	} {
		_, err := readMessage(strings.NewReader(data))
		if problem, ok := errors.AsType[*sessionError](err); !ok || problem.code != code {
			t.Errorf("%x: got the error %v, want the code %#x", data, err, code)
		}
	}
}

// readAll reads all objects of a stream.
//
// Parameters:
//   - r: reads the objects.
func readAll(r objectReader) (list []*object, err error) {
	for {
		o, err := r.next()
		if err == io.EOF {
			return list, nil
		}
		if err != nil {
			return list, err
		}
		list = append(list, o)
	}
}

// describeObjects returns the positions and the contents of objects.
//
// Parameters:
//   - list: the objects.
func describeObjects(list []*object) (text []string) {
	for _, o := range list {
		contents := "status " + string(rune('0'+o.status))
		if o.packet != nil {
			contents = string(o.packet.Data)
		}
		text = append(text, strings.Join([]string{string(rune('0' + o.group)), string(rune('0' + o.number)), contents}, ":"))
	}
	return text
}

// TestObjects reads streams with objects.
func TestObjects(t *testing.T) {
	large := strings.Repeat("large", 1<<18)
	for name, test := range map[string]struct {
		reader func(byteReader) objectReader
		data   string
		want   []string // It is nil if the data is not correct.
	}{
		"subgroup":         {newSubgroup(0x10), "\x00\x01a\x00\x01b\x02\x01c\x00\x00\x03", []string{"5:0:a", "5:1:b", "5:4:c", "5:5:status 3"}},
		"properties":       {newSubgroup(0x11), "\x03\x02\x10\x07\x01a\x00\x00\x00\x04", []string{"5:3:a", "5:4:status 4"}},
		"empty object":     {newSubgroup(0x10), "\x00\x00\x00", []string{"5:0:"}},
		"cut object":       {newSubgroup(0x10), "\x00\x05a", nil},
		"cut properties":   {newSubgroup(0x11), "\x00\x05a", nil},
		"large object":     {newSubgroup(0x10), "\x00" + string(appendBytes(nil, large)), []string{"5:0:" + large}},
		"cut large object": {newSubgroup(0x10), "\x00\xe4\xff\xff\xffa", nil},
		"wrong status":     {newSubgroup(0x10), "\x00\x00\x07", nil},
		"large number":     {newSubgroup(0x10), "\x00\x01a" + strings.Repeat("\xff", 9) + "\x01a", nil},
		"fetch": {newFetch, "\x1c\x02\x00\x80\x01a" + "\x00\x01b" + "\x80\x80" + "\x0c\x00\x01\x01c" + "\x04\x01\x01d" + "\x80\x8c\x00\x05" + "\x80\x81",
			[]string{"2:0:a", "2:1:b", "2:2:status 3", "3:1:c", "3:4:d", "3:;:status 4"}},
		"fetch without a start": {newFetch, "\x00\x01a", nil},
		"fetch with an end":     {newFetch, "\x80\x80", nil},
	} {
		got, err := readAll(test.reader(strings.NewReader(test.data)))
		if text := describeObjects(got); (err != nil) != (test.want == nil) || err == nil && !slices.Equal(text, test.want) {
			t.Errorf("%s: got %q and %v, want %q", name, text, err, test.want)
		}
	}
}

// newSubgroup returns a function that makes the reader for a stream with new objects of group 5.
//
// Parameters:
//   - kind: the type of the stream.
func newSubgroup(kind uint64) func(byteReader) objectReader {
	return func(r byteReader) objectReader {
		return &subgroupReader{byteReader: r, subgroupHeader: subgroupHeader{kind: kind, group: 5}}
	}
}

// newFetch makes the reader for a stream with older objects.
//
// Parameters:
//   - r: the stream.
func newFetch(r byteReader) objectReader { return &fetchReader{byteReader: r} }

// TestDatagrams reads packets with one object.
func TestDatagrams(t *testing.T) {
	for data, want := range map[string]struct {
		alias  uint64
		object string
		isLast bool
	}{
		"\x00\x03\x05\x02\x80abc":       {3, "5:2:abc", false},
		"\x0e\x03\x05abc":               {3, "5:0:abc", true},
		"\x09\x03\x05\x02\x02\x10\x01a": {3, "5:2:a", false},
		"\x28\x03\x05\x02\x03":          {3, "5:2:status 3", false},
	} {
		alias, o, isLast, err := parseDatagram([]byte(data))
		if err != nil || alias != want.alias || isLast != want.isLast || describeObjects([]*object{o})[0] != want.object {
			t.Errorf("%x: got %d, %+v, %v and %v", data, alias, o, isLast, err)
		}
	}
	for _, data := range []string{"", "\x10\x00\x00", "\x2a\x00\x00\x00\x03", "\x08\x00", "\x28\x00\x00\x00\x07", "\x09\x00\x00\x00\x05\x00"} {
		if _, _, _, err := parseDatagram([]byte(data)); err == nil {
			t.Errorf("%x: no error", data)
		}
	}
	if _, o, _, err := parseDatagram([]byte("\xf0\x13\x2b\x3e\x29\x00\x00")); o != nil || err != nil {
		t.Errorf("a packet without contents: got %+v and %v", o, err)
	}
}

// FuzzMessages reads damaged data with all readers.
func FuzzMessages(f *testing.F) {
	for _, m := range messages() {
		f.Add(m.appendTo(nil))
	}
	f.Add([]byte("\x1c\x02\x00\x80\x01a\x00\x01b\x80"))
	f.Add([]byte(`{"version":"draft-02","tracks":[{"name":"0","packaging":"loc","codec":"mp4a.40.2","samplerate":48000,"channelConfig":"2"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if m, err := readMessage(bytes.NewReader(data)); err == nil {
			again, err := readMessage(bytes.NewReader(m.appendTo(nil)))
			if err != nil || !reflect.DeepEqual(again, m) {
				t.Errorf("got %+v and %v, want %+v", again, err, m)
			}
		}
		for _, r := range []objectReader{newSubgroup(0x10)(bytes.NewReader(data)), newSubgroup(0x11)(bytes.NewReader(data)), newFetch(bytes.NewReader(data))} {
			list, _ := readAll(r)
			for _, o := range list {
				o.release()
			}
		}
		if _, o, _, _ := parseDatagram(data); o != nil {
			o.release()
		}
		if c, err := parseCatalog(data); err == nil {
			for _, track := range c.Tracks {
				if id, known := codecOf(track.Codec); known {
					header, _ := c.headerOf(track, nil)
					track.parameters(id, header)
				}
			}
		}
	})
}

// BenchmarkSubgroup reads the objects of a stream.
func BenchmarkSubgroup(b *testing.B) {
	const count, size = 60, 20_000
	var data []byte
	for i := range count {
		data = appendBytes(appendNumber(data, 0), appendNumber([]byte{timestampProperty}, uint64(i*3000)))
		data = appendBytes(data, testmedia.Noise(size))
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		r := &subgroupReader{byteReader: bufio.NewReader(bytes.NewReader(data)), subgroupHeader: subgroupHeader{kind: 0x11}}
		for {
			o, err := r.next()
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
			o.release()
		}
	}
}
