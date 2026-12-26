// Tests of the HTTP protocol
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

package crypto

import (
	"bytes"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

const (
	key = "00112233445566778899aabbccddeeff"
	iv  = "0102030405060708090a0b0c0d0e0f10"
)

// create writes an encrypted file and returns its path.
//
// Parameters:
//   - t: the current test.
//   - data: the contents.
//   - block: the size of the write operations.
func create(t testing.TB, data []byte, block int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	a := avformat.Access{Direction: avformat.ForWriting, Options: map[string]string{"key": key, "encryption_iv": iv}}
	w, err := a.Open("crypto:" + path)
	if err != nil {
		t.Fatal(err)
	}
	for len(data) > 0 {
		n, err := w.Write(data[:min(block, len(data))])
		if err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// openFile opens an encrypted file.
//
// Parameters:
//   - t: the current test.
//   - path: the path.
func openFile(t testing.TB, path string) avformat.Resource {
	t.Helper()
	a := avformat.Access{Options: map[string]string{"decryption_key": key, "iv": iv}}
	r, err := a.Open("crypto+file:" + path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// TestFile writes and reads files of different sizes, and goes to different positions.
func TestFile(t *testing.T) {
	for _, size := range []int{0, 1, 15, 16, 17, 32, bufferSize - 1, 3 * bufferSize, 100_000} {
		data := testmedia.Noise(size)
		r := openFile(t, create(t, data, 1000))
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
			t.Errorf("size %d: got %d bytes and the error %v", size, len(got), err)
		}
		for _, position := range []int{size / 2, 0, size - size%16, min(size, 16)} {
			at, err := r.Seek(int64(position), io.SeekStart)
			got, readErr := io.ReadAll(r)
			if err != nil || readErr != nil || at != int64(position) || !bytes.Equal(got, data[position:]) {
				t.Errorf("size %d: after a seek to %d, got %d bytes at %d and the errors %v, %v", size, position, len(got), at, err, readErr)
			}
		}
	}
}

// TestIncorrect opens files without the necessary options.
func TestIncorrect(t *testing.T) {
	for _, options := range []map[string]string{nil, {"key": key}, {"key": "00", "iv": iv}, {"key": "x", "iv": iv}} {
		path := filepath.Join(t.TempDir(), "file")
		for _, direction := range []avformat.Direction{avformat.ForReading, avformat.ForWriting} {
			if _, err := (&avformat.Access{Direction: direction, Options: options}).Open("crypto:" + path); err == nil {
				t.Errorf("no error for the options %v", options)
			}
		}
		if _, err := os.Stat(path); err == nil {
			t.Error("the program made a file")
		}
	}
}

// TestAgainstFFmpeg compares an encrypted file with the file of the C program.
func TestAgainstFFmpeg(t *testing.T) {
	data := testmedia.Noise(9999)
	path, out := filepath.Join(t.TempDir(), "in"), filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reftest.FFmpeg(t, "-f", "u8", "-i", path, "-f", "u8", "-c:a", "copy", "-key", key, "-iv", iv, "crypto:"+out)
	want, _ := os.ReadFile(out)
	if got, _ := os.ReadFile(create(t, data, 100)); !bytes.Equal(got, want) {
		t.Errorf("got %d bytes, want %d different bytes", len(got), len(want))
	}
}

// BenchmarkReader decrypts a file.
func BenchmarkReader(b *testing.B) {
	data := testmedia.Noise(1 << 20)
	k, _ := hex.DecodeString(key)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		r, err := NewReader(avformat.NewMemoryResource(data), k, k)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.CopyBuffer(io.Discard, onlyReader{r}, make([]byte, 32<<10)); err != nil {
			b.Fatal(err)
		}
	}
}
