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

package inflate_test

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// texts returns data with different properties.
func texts() [][]byte {
	random := rand.New(rand.NewPCG(1, 2))
	noise := make([]byte, 70000)
	small := make([]byte, 100000)
	repeated := make([]byte, 300000)
	for i := range noise {
		noise[i] = byte(random.Uint32())
	}
	for i := range small {
		small[i] = byte(random.ExpFloat64() * 9)
	}
	for i := range repeated {
		if random.IntN(50) != 0 && i > 33000 {
			repeated[i] = repeated[i-32768+i>>14]
		} else {
			repeated[i] = byte(random.Uint32() & 63)
		}
	}
	return [][]byte{nil, {1}, bytes.Repeat([]byte{7}, 1000), noise, small, repeated}
}

// compress makes a stream.
func compress(tb testing.TB, data []byte, level int, format inflate.Format) []byte {
	var out bytes.Buffer
	var w interface {
		io.WriteCloser
		Flush() error
	}
	var err error
	if format == inflate.Zlib {
		w, err = zlib.NewWriterLevel(&out, level)
	} else {
		w, err = flate.NewWriter(&out, level)
	}
	if err != nil {
		tb.Fatal(err)
	}
	for part := range chunks(data, 40000) {
		w.Write(part)
		w.Flush()
	}
	w.Close()
	return out.Bytes()
}

// chunks divides data into parts.
func chunks(data []byte, size int) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(data) > 0 {
			n := min(size, len(data))
			if !yield(data[:n]) {
				return
			}
			data = data[n:]
		}
	}
}

// TestDecode decompresses streams with different sizes of the input and the output.
func TestDecode(t *testing.T) {
	d := new(inflate.Decoder)
	for i, want := range texts() {
		for _, level := range []int{flate.HuffmanOnly, flate.NoCompression, flate.BestSpeed, flate.BestCompression} {
			for _, format := range []inflate.Format{inflate.Zlib, inflate.Raw} {
				src := compress(t, want, level, format)
				for _, sizes := range [][2]int{{1 << 20, 1 << 20}, {1, 1 << 20}, {1 << 20, 1}, {7, 300}, {3000, 777}} {
					d.Reset(format)
					got, err := decode(d, src, sizes[0], sizes[1])
					if err != io.EOF || !bytes.Equal(got, want) {
						t.Fatalf("data %d, level %d, format %d, sizes %v: %d bytes, %v", i, level, format, sizes, len(got), err)
					}
				}
			}
		}
	}
}

// decode decompresses a stream in parts.
//
// Parameters:
//   - d: the decoder.
//   - src: the stream.
//   - inSize, outSize: the sizes of the parts.
func decode(d *inflate.Decoder, src []byte, inSize, outSize int) (got []byte, err error) {
	part := make([]byte, outSize)
	for in := range chunks(src, inSize) {
		for {
			n, read, err := d.Decode(part, in)
			got, in = append(got, part[:n]...), in[read:]
			if err != nil {
				return got, err
			}
			if n < outSize {
				break
			}
		}
	}
	return got, nil
}

// FuzzDecode compares the decoder with the package compress/flate, and different sizes of the parts with each other.
func FuzzDecode(f *testing.F) {
	for _, text := range texts() {
		f.Add(compress(f, text[:min(len(text), 3000)], flate.BestCompression, inflate.Raw), uint16(9))
	}
	f.Fuzz(func(t *testing.T, src []byte, size uint16) {
		const limit = 1 << 17
		want, wantErr := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(src)), limit))
		if len(want) == limit {
			return
		}
		d := new(inflate.Decoder)
		d.Reset(inflate.Raw)
		got, err := decode(d, src, len(src)+1, limit)
		if (err == io.EOF) != (wantErr == nil) { // The packages can find an error at different positions.
			t.Fatalf("got the error %v, want %v", err, wantErr)
		}
		if err == io.EOF && !bytes.Equal(got, want) || !bytes.HasPrefix(got, want) && !bytes.HasPrefix(want, got) {
			t.Fatal("the output is different")
		}
		d.Reset(inflate.Raw)
		parts, partsErr := decode(d, src, int(size)+1, int(size>>8)+1)
		if !bytes.Equal(parts, got) || partsErr != err {
			t.Fatalf("got %d bytes and %v in parts, want %d bytes and %v", len(parts), partsErr, len(got), err)
		}
	})
}

// BenchmarkDecode compares the speed with the package compress/zlib.
func BenchmarkDecode(b *testing.B) {
	for i, name := range []string{"noise", "small", "repeated"} {
		text := texts()[3+i]
		src := compress(b, text, flate.DefaultCompression, inflate.Zlib)
		b.Run(name+"/port", func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			d, dst := new(inflate.Decoder), make([]byte, len(text))
			for b.Loop() {
				d.Reset(inflate.Zlib)
				if n, _, err := d.Decode(dst, src); n != len(dst) || err != io.EOF {
					b.Fatal(n, err)
				}
			}
		})
		b.Run(name+"/standard", func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			dst := make([]byte, len(text))
			r, _ := zlib.NewReader(bytes.NewReader(src))
			for b.Loop() {
				r.(zlib.Resetter).Reset(bytes.NewReader(src), nil)
				if _, err := io.ReadFull(r, dst); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestShortOutput decompresses to outputs of all small sizes. A step of the fast loop must not write after the end of the output.
func TestShortOutput(t *testing.T) {
	var text []byte
	for i := range 60 {
		text = append(append(text, byte(i), byte(i*4)), bytes.Repeat([]byte{byte(64 + i)}, 259+i%3)...)
	}
	var packed bytes.Buffer
	w := zlib.NewWriter(&packed)
	w.Write(text)
	w.Close()
	for size := 1; size < 600; size++ {
		var d inflate.Decoder
		d.Reset(inflate.Zlib)
		var got []byte
		block := make([]byte, size)
		for source := packed.Bytes(); ; {
			written, read, err := d.Decode(block, source)
			got, source = append(got, block[:written]...), source[read:]
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("size %d: %v", size, err)
			}
		}
		if !bytes.Equal(got, text) {
			t.Fatalf("size %d: incorrect data", size)
		}
	}
}
