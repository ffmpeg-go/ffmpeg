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

package amf

import (
	"reflect"
	"testing"
)

// TestParse checks that the reader finds the values that the writer makes.
func TestParse(t *testing.T) {
	var b Buffer
	b.String("connect")
	b.Number(1.5)
	b.Object()
	b.Key("app")
	b.String("live")
	b.Key("audio")
	b.Bool(true)
	b.Key("inner")
	b.MixedArray(1)
	b.Key("none")
	b.Null()
	b.End()
	b.End()
	b.Array(2)
	b.Number(-1)
	b.Bool(false)
	got, err := Parse(b)
	object := Members{{"app", "live"}, {"audio", true}, {"inner", Members{{"none", nil}}}}
	if want := []any{"connect", 1.5, object, []any{-1.0, false}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v and %v, want %v", got, err, want)
	}
	if text := object.Text("app"); text != "live" || object.Text("audio") != "" || object.Get("other") != nil {
		t.Errorf("the members are not correct: %q", text)
	}
	for size := 1; size < len(b); size++ {
		Parse(b[:size]) // It must not fail with a panic.
	}
}

// FuzzParse reads data that the fuzzer makes.
func FuzzParse(f *testing.F) {
	f.Add([]byte{MixedArray, 0, 0, 0, 1, 0, 1, 'a', Array, 0, 0, 0, 1, Null, 0, 0, ObjectEnd, LongString, 0, 0, 0, 1, 'b'})
	f.Fuzz(func(t *testing.T, data []byte) { Parse(data) })
}
