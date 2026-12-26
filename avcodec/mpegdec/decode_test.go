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

package mpegdec

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// streamKind describes a kind of random streams.
type streamKind struct {
	name string
	make func(seed uint64, pictures int) *codectest.Clip
	want []string // The summaries of the first streams.
}

// mpeg4Kind describes the streams of an encoder of MPEG-4.
//
// Parameters:
//   - tag: the code of the codec in the file.
//   - encoder: the name of the encoder in the stream.
//   - want: the summaries of the first streams.
func mpeg4Kind(tag, encoder string, want ...string) streamKind {
	return streamKind{"MPEG-4 " + tag + " " + encoder, func(seed uint64, pictures int) *codectest.Clip {
		return randomMPEG4(seed, tag, encoder, pictures)
	}, want}
}

// kinds has the kinds of the random streams.
var kinds = []streamKind{
	mpeg4Kind("FMP4", "Lavc63.1.100", "yuv420p 116x111 12 9e684910", "yuv420p 46x18 12 0e0c5966", "yuv420p 26x103 12 00dd537d"),
	mpeg4Kind("FMP4", "Lavc0.18.40"),
	mpeg4Kind("XVID", "XviD0001", "yuv420p 116x111 12 e7f8e8a3", "yuv420p 46x18 12 e2461cef", "yuv420p 26x103 12 49498695"),
	mpeg4Kind("XVIX", "XviD0050"),
	mpeg4Kind("DIVX", "DivX501b999p"),
	mpeg4Kind("DX50", "DivX503b1393p"),
	mpeg4Kind("UMP4", "none"),
	noiseKind("msmpeg4v1", "MPG4", beginMicrosoft1, "yuv420p 30x81 12 8c598188", "yuv420p 93x81 12 66773bdc", "yuv420p 78x52 12 72aad22f"),
	encodedKind("h261", "H261", map[string]string{"flags": "+loop"}, "yuv420p 176x144 12 3c3986e3", "yuv420p 176x144 12 cdb13d9c", "yuv420p 352x288 12 9cebb71a"),
	encodedKind("msmpeg4v2", "MP42", nil, "yuv420p 43x104 12 6a426d78", "yuv420p 86x112 12 8dc073d0", "yuv420p 51x34 12 e496de03"),
	encodedKind("msmpeg4", "DIV3", nil, "yuv420p 43x104 12 8bf98dc8", "yuv420p 86x112 12 089ac3da", "yuv420p 51x34 12 e073a703"),
	encodedKind("rv10", "RV10", nil, "yuv420p 32x96 12 9776e8e3", "yuv420p 80x112 8 0c7c0ad7", "yuv420p 48x32 12 b8036a28"),
	encodedKind("rv20", "RV20", nil, "yuv420p 40x104 12 ae904f0f", "yuv420p 84x112 4 dd4474c7", "yuv420p 48x32 12 084bdb20"),
	realKind(avcodec.RV10, "yuv420p 104x88 11 42a0f8bc", "yuv420p 32x24 12 aa56fd75", "yuv420p 28x96 12 0b317d07"),
	realKind(avcodec.RV20, "yuv420p 104x88 9 3aabb94a", "yuv420p 32x24 12 7ec46b7e", "yuv420p 28x96 10 71c5c858"),
	noiseKind(avcodec.WMV2, "WMV2", beginWMV8, "yuv420p 30x81 12 8830d9d1", "yuv420p 93x81 12 39e624b0", "yuv420p 78x52 12 e3b2fcad"),
	encodedKind("wmv1", "WMV1", nil, "yuv420p 42x104 12 5774b3be", "yuv420p 86x112 12 02c99c19", "yuv420p 50x34 12 7e169b24"),
	encodedKind("wmv2", "WMV2", nil, "yuv420p 42x104 12 4e1e655a", "yuv420p 86x112 12 6f53c0e4", "yuv420p 50x34 12 50e591a7"),
}

// randomPictures is the number of pictures in a random stream.
const randomPictures = 12

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	for _, kind := range kinds {
		for seed, want := range kind.want {
			if got := kind.make(uint64(seed), randomPictures).Summary(t); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", kind.name, seed, got, want)
			}
		}
		for seed := range uint64(40) {
			t.Run(fmt.Sprint(kind.name, "/", seed), func(t *testing.T) {
				t.Parallel()
				clip, arguments := kind.make(seed, randomPictures), []string{"-cpuflags", "0", "-max_error_rate", "1"}
				if hasOldMemory(kind.name, seed, clip) {
					return
				}
				if clip.ID == avcodec.RV10 || clip.ID == avcodec.RV20 {
					arguments = append(arguments, "-c:v", string(clip.ID)) // An AVI file has no code for these codecs.
				}
				clip.Compare(t, arguments...)
			})
		}
	}
}

// hasOldMemory tells if FFmpeg shows the old contents of the memory in the lost parts of a picture. These are random.
//
// Parameters:
//   - kind: the name of the kind of stream.
//   - seed: the number of the stream.
//   - clip: the stream.
func hasOldMemory(kind string, seed uint64, clip *codectest.Clip) bool {
	const directed = 1 << 4 // The stream has J-pictures.
	switch kind {
	case "h261":
		return seed&1 != 0
	case "noise wmv2":
		return clip.Extradata[2]&directed != 0
	}
	return false
}

// TestDiscard makes sure that the decoders obey the property Discard.
func TestDiscard(t *testing.T) {
	for _, kind := range kinds {
		kind.make(4, randomPictures).CheckDiscard(t)
	}
}

// FuzzDecode decodes damaged streams. The decoders must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for i, kind := range kinds {
		for seed := range uint64(4) {
			clip := kind.make(seed, 3)
			f.Add(uint8(i), clip.Extradata, clip.Packets[0], clip.Packets[1], clip.Packets[2])
		}
	}
	f.Fuzz(func(t *testing.T, index uint8, extradata, first, second, third []byte) {
		clip := kinds[int(index)%len(kinds)].make(0, 1)
		clip.Extradata, clip.Packets = extradata, [][]byte{first, second, third, first}
		descriptor, err := avcodec.FindDecoder(clip.Parameters.ID)
		if err != nil {
			t.Fatal(err)
		}
		decoder, err := descriptor.New(&clip.Parameters, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		defer avcodec.Close(decoder)
		for _, data := range clip.Packets {
			_ = decoder.Decode(&avcodec.Packet{Data: data}, ignore)
		}
		_ = decoder.Decode(nil, ignore)
	})
}

// BenchmarkDecode measures the speed of the decoders.
func BenchmarkDecode(b *testing.B) {
	for _, kind := range kinds {
		if len(kind.want) == 0 {
			continue
		}
		clip := kind.make(1, randomPictures)
		b.Run(kind.name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				clip.Decode(b, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}

// ignore releases a frame.
//
// Parameters:
//   - f: the frame.
func ignore(f *avutil.Frame) error {
	f.Release()
	return nil
}
