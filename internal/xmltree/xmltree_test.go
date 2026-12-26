// Tests of the XML documents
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

package xmltree_test

import (
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

// TestWrite writes documents that the package read before.
func TestWrite(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{`<?xml version="1.0"?><!-- x --><a b="1 &lt; 2">x &amp; y<c/>&eacute;</a>`, `<a b="1 &lt; 2">x &amp; y<c/>é</a>`},
		{`<a xmlns="u" xmlns:p="v" p:b="1"><p:c/></a>`, `<a xmlns="u" xmlns:p="v" p:b="1"><p:c/></a>`},
		{`<a xmlns="u"><b xmlns="v"/></a>`, `<a xmlns="u" xmlns:ns="v"><ns:b/></a>`},
		{`<x:a xmlns:x="u"><x:b xmlns:x="v" x:c="1"/></x:a>`, `<x:a xmlns:x="u" xmlns:x1="v"><x1:b x1:c="1"/></x:a>`},
		{`<a xml:space="preserve"> </a>`, `<a xml:space="preserve"> </a>`},
		{`<a q:b="1"/>`, `<a xmlns:ns="q" ns:b="1"></a>`},
		{`<a>é</a>`, `<a>é</a>`},
		{"<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><a>\xE9</a>", `<a>é</a>`},
	} {
		d, err := xmltree.Parse([]byte(test.in))
		if err != nil {
			t.Fatalf("%s: %v", test.in, err)
		}
		if got := string(d.Write(d.Root)); got != test.want {
			t.Errorf("%s: got %s, want %s", test.in, got, test.want)
		}
	}
}

// TestErrors reads documents that are not correct. The result is the part before the error.
func TestErrors(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{``, ""},
		{`<a><b>x</b><c`, `<a><b>x</b></a>`},
		{`<a/><b/>`, `<a></a>`},
		{strings.Repeat("<a>", 101), strings.Repeat("<a>", 99) + "<a/>" + strings.Repeat("</a>", 99)},
	} {
		d, err := xmltree.Parse([]byte(test.in))
		if err == nil {
			t.Errorf("%.20s: got no error", test.in)
		}
		got := ""
		if d != nil {
			got = string(d.Write(d.Root))
		}
		if got != test.want {
			t.Errorf("%.20s: got %s, want %s", test.in, got, test.want)
		}
	}
}

// TestUTF16 reads documents in UTF-16 with both orders of the bytes.
func TestUTF16(t *testing.T) {
	const text = "\uFEFF<?xml version=\"1.0\" encoding=\"UTF-16\"?><a>Привет</a>"
	for _, high := range []int{0, 1} {
		var data []byte
		for _, unit := range utf16.Encode([]rune(text)) {
			pair := [2]byte{}
			pair[high], pair[1-high] = byte(unit>>8), byte(unit)
			data = append(data, pair[:]...)
		}
		for _, in := range [][]byte{data, data[2:]} { // The mark at the start is optional.
			d, err := xmltree.Parse(in)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(d.Write(d.Root)); got != "<a>Привет</a>" {
				t.Errorf("got %s", got)
			}
		}
	}
}
