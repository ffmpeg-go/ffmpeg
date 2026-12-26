// Tests of the protocols and the addresses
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

package avformat

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestSplitAddress divides addresses and joins the parts again.
func TestSplitAddress(t *testing.T) {
	for _, test := range []struct {
		text string
		want Address
	}{
		{"tcp://host:80", Address{"tcp", "", "host", 80, ""}},
		{"http://a:b@c@[::1]:8080/p?q=1#f", Address{"http", "a:b@c", "::1", 8080, "/p?q=1#f"}},
		{"udp://239.0.0.1:1234?ttl=2", Address{"udp", "", "239.0.0.1", 1234, "?ttl=2"}},
		{"rtsp://host/a:1@b", Address{"rtsp", "", "host", -1, "/a:1@b"}},
		{"udp://:1234", Address{"udp", "", "", 1234, ""}},
	} {
		got := SplitAddress(test.text)
		if got != test.want {
			t.Errorf("%s: got %+v", test.text, got)
		}
		if text := got.String(); text != test.text {
			t.Errorf("%s: String gives %s", test.text, text)
		}
	}
	a := SplitAddress("http://us%3Aer:pa%40ss@h/")
	if name, password, found := a.Credentials(); name != "us:er" || password != "pa@ss" || !found {
		t.Errorf("got the credentials %q, %q, %t", name, password, found)
	}
}

// TestResolveAddress uses the examples in testdata/addresses.txt. They are the results of the test "url" of FFmpeg.
func TestResolveAddress(t *testing.T) {
	data, err := os.ReadFile("testdata/addresses.txt")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		given, want, _ := strings.Cut(strings.TrimSpace(line), "=>")
		base, relative, _ := strings.Cut(given, " ")
		base, relative, want = strings.TrimPrefix(base, "(null)"), strings.TrimSpace(relative), strings.TrimSpace(want)
		if onWindows && strings.ContainsAny(line, `\:`) && !strings.HasPrefix(base, "http://") || onWindows && strings.HasSuffix(relative, "file") {
			continue // The examples are for systems without drives.
		}
		if got := ResolveAddress(base, relative); got != want {
			t.Errorf("%s with %s: got %s, want %s", base, relative, got, want)
		}
	}
}

// TestAccess checks the lists of protocols and the options in an address.
func TestAccess(t *testing.T) {
	var got struct {
		allowed, text string
		number        int
	}
	read := func(o *avutil.Options) { got.text, got.number = o.String("text", ""), o.Int("number", 1, 0, 9) }
	RegisterProtocol(&Protocol{
		Name: "accesstest", Options: OptionNames(read), Allowed: "one,two",
		Open: func(address string, a *Access) (Resource, error) {
			got.allowed = a.Allowed
			return nowhere{}, a.ReadOptions(address, read)
		},
	})
	options := map[string]string{"text": "a", "number": "2", "other": "x"}
	a := Access{Options: options}
	if _, err := a.Open("accesstest://h?number=3&unknown=1&text=b%20c"); err != nil || got.allowed != "one,two" || got.text != "b c" || got.number != 3 {
		t.Errorf("got %+v and error %v", got, err)
	}
	if _, err := a.Open("accesstest://h?number=10"); err == nil {
		t.Error("a number that is too large gives no error")
	}
	for _, limited := range []Access{
		{Allowed: "file"}, {Blocked: "file,accesstest"},
		{Options: map[string]string{"protocol_whitelist": "file"}}, {Options: map[string]string{"protocol_blacklist": "accesstest"}},
	} {
		if _, err := limited.Open("accesstest:"); err == nil || !strings.Contains(err.Error(), "list") {
			t.Errorf("%+v: got the error %v", limited, err)
		}
	}
	if !IsProtocolOption("number") || !IsProtocolOption("rw_timeout") || IsProtocolOption("other") {
		t.Error("IsProtocolOption is not correct")
	}
}

// packetRecorder keeps the size of each packet.
type packetRecorder struct {
	testmedia.Memory
	sizes []int
}

// MaxPacketSize implements [PacketResource].
func (*packetRecorder) MaxPacketSize() int { return 100 }

// Write implements [Resource].
func (r *packetRecorder) Write(p []byte) (int, error) {
	r.sizes = append(r.sizes, len(p))
	return r.Memory.Write(p)
}

// TestPacketWriter checks that a writer fills each packet before it sends the packet.
func TestPacketWriter(t *testing.T) {
	r := &packetRecorder{Memory: testmedia.Memory{Pipe: true}}
	w := NewWriter(r)
	data := testmedia.Noise(330)
	w.Write(data[:30])
	w.Write(data[30:280])
	w.Write(data[280:])
	if err := w.Flush(); err != nil || !bytes.Equal(r.Data, data) {
		t.Fatalf("the data is not correct, error %v", err)
	}
	if len(r.sizes) != 4 || r.sizes[0] != 100 || r.sizes[2] != 100 || r.sizes[3] != 30 {
		t.Errorf("the packets have the sizes %v", r.sizes)
	}
}

// slowSeeker counts the seek operations.
type slowSeeker struct {
	testmedia.Memory
	seeks int
}

// ShortSeek implements [ShortSeeker].
func (*slowSeeker) ShortSeek() int64 { return 100_000 }

// Seek implements [Resource].
func (s *slowSeeker) Seek(offset int64, whence int) (int64, error) {
	s.seeks++
	return s.Memory.Seek(offset, whence)
}

// TestShortSeek checks that a reader does not use a slow seek operation for a short distance.
func TestShortSeek(t *testing.T) {
	data := testmedia.Noise(1 << 20)
	s := &slowSeeker{Memory: testmedia.Memory{Data: data}}
	r := NewReader(s)
	for _, test := range []struct {
		position int64
		seeks    int
	}{{90_000, 0}, {180_000, 0}, {500_000, 1}, {10, 2}} {
		if err := r.SeekTo(test.position); err != nil || s.seeks != test.seeks {
			t.Errorf("position %d: %d seek operations, error %v", test.position, s.seeks, err)
		}
		if got := r.Peek(8); !bytes.Equal(got, data[test.position:][:8]) {
			t.Errorf("position %d: the data is not correct", test.position)
		}
	}
}
