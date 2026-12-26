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
	"encoding/binary"
	"io"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestReader goes to many positions in files and pipes, and compares the bytes with the contents of the file.
func TestReader(t *testing.T) {
	data := testmedia.Noise(6 * bufferSize)
	for _, pipe := range []bool{false, true} {
		r := NewReader(&testmedia.Memory{Data: data, Pipe: pipe})
		position := 0
		for _, step := range []int{0, 1, 10, -5, 4000, 100, bufferSize, -7, bufferSize + 1000, 2 * bufferSize} {
			position += step
			if err := r.Skip(int64(step)); err != nil {
				t.Fatalf("pipe %t: %v", pipe, err)
			}
			if got := r.Peek(20); !bytes.Equal(got, data[position:][:20]) {
				t.Fatalf("pipe %t: Peek gives incorrect bytes at %d", pipe, position)
			}
			if got := r.Uint32(binary.BigEndian); got != binary.BigEndian.Uint32(data[position:]) || r.Tell() != int64(position+4) {
				t.Fatalf("pipe %t: Uint32 gives an incorrect number at %d", pipe, position)
			}
			position += 4
		}
		if err := r.SeekTo(0); (err != nil) != pipe {
			t.Errorf("pipe %t: seek to the start gives error %v", pipe, err)
		}
	}
}

// TestReaderEnd checks the end of a file.
func TestReaderEnd(t *testing.T) {
	r := NewReader(&testmedia.Memory{Data: []byte("abc")})
	if got := string(r.Peek(10)); got != "abc" || r.EOF() {
		t.Errorf("Peek gives %q and EOF %t", got, r.EOF())
	}
	if got := r.Tag(); got != "abc\x00" || !r.EOF() {
		t.Errorf("Tag gives %q and EOF %t", got, r.EOF())
	}
	var packet avcodec.Packet
	if err := r.ReadPacket(&packet, 10); err != io.EOF {
		t.Errorf("ReadPacket gives %v", err)
	}
	if err := r.SeekTo(1); err != nil {
		t.Fatal(err)
	}
	if err := r.ReadPacket(&packet, 10); err != nil || string(packet.Data) != "bc" {
		t.Errorf("ReadPacket gives %q and error %v", packet.Data, err)
	}
	packet.Release()
}

// TestWriter changes bytes that are in the buffer and bytes that are already in the file.
func TestWriter(t *testing.T) {
	noise := testmedia.Noise(2 * fileBufferSize)
	for _, size := range []int{100, len(noise)} {
		file := &testmedia.Memory{}
		w := NewWriter(file)
		w.Write(noise[:size])
		w.SeekTo(10)
		w.WriteString("0123")
		w.SeekTo(int64(size))
		w.Uint16(0x4142)
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		want := append(bytes.Clone(noise[:size]), 'B', 'A')
		copy(want[10:], "0123")
		if !bytes.Equal(file.Data, want) {
			t.Errorf("%d bytes: the contents are not correct", size)
		}
	}
	w := NewWriter(&testmedia.Memory{Pipe: true})
	w.Write(noise)
	w.SeekTo(0)
	if w.Flush() == nil {
		t.Error("a pipe can go to its start")
	}
}

// TestAddresses checks which part of an address is the name of a protocol.
func TestAddresses(t *testing.T) {
	for address, want := range map[string]bool{"file": true, "C": false, "a b": false, "http+x": true, "": false} {
		if got := isProtocolName(address); got != want {
			t.Errorf("%q: got %t, want %t", address, got, want)
		}
	}
}

// TestKeep goes back to an earlier position of an input that is not seekable.
func TestKeep(t *testing.T) {
	data := make([]byte, 300_000)
	for i := range data {
		data[i] = byte(i * i >> 7)
	}
	r := NewReader(&testmedia.Memory{Data: data, Pipe: true})
	r.Skip(1000)
	r.Keep(200_000)
	for _, step := range []func(){
		func() { r.Read(make([]byte, 150_000)) },
		func() {
			for r.Tell() < 190_000 {
				r.Next(188)
			}
		},
		func() { r.Skip(180_000) },
		func() { r.Peek(250_000) },
	} {
		step()
		if err := r.SeekTo(1000); err != nil {
			t.Fatal(err)
		}
		if got := r.Peek(5000); !bytes.Equal(got, data[1000:6000]) {
			t.Fatal("the bytes at the start are not correct")
		}
	}
	if got := r.Next(len(data)); !bytes.Equal(got, data[1000:]) || !r.EOF() {
		t.Error("the bytes at the end are not correct")
	}
}
