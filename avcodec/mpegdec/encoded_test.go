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
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegenc" // The encoders.
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// encodedKind describes streams of an encoder of this module. Some streams of each kind have damaged packets.
//
// Parameters:
//   - encoder: the name of the encoder.
//   - tag: the code of the codec in the file.
//   - options: the options of the encoder.
//   - want: the summaries of the first streams.
func encodedKind(encoder, tag string, options map[string]string, want ...string) streamKind {
	return streamKind{encoder, func(seed uint64, pictures int) *codectest.Clip {
		return encodeRandom(seed, encoder, tag, options, pictures)
	}, want}
}

// encodeRandom encodes random pictures.
//
// Parameters:
//   - seed: the start of the random numbers. The packets of the streams with an odd number are damaged.
//   - encoder, tag, options: refer to encodedKind.
//   - pictures: the number of pictures.
func encodeRandom(seed uint64, encoder, tag string, options map[string]string, pictures int) *codectest.Clip {
	random := rand.New(rand.NewPCG(seed, 5))
	width, height := 33+random.IntN(100), 33+random.IntN(100)
	switch encoder {
	case "h261":
		if width, height = 176, 144; seed&2 != 0 {
			width, height = 352, 288
		}
	case "wmv1", "wmv2":
		width, height = width&^1, height&^1
	case "rv10":
		width, height = width&^15, height&^15
	case "rv20":
		width, height = width&^3, height&^3
	}
	descriptor, err := avcodec.EncoderByName(encoder)
	check(err)
	format := &avcodec.Parameters{
		Width: width, Height: height, PixelFormat: avutil.PixelFormatYUV420P, FrameRate: avutil.Rational{Num: 25, Den: 1}, BitRate: 40000 << random.IntN(6),
	}
	values := map[string]string{"g": "5", "threads": "1"}
	for name, value := range options {
		values[name] = value
	}
	e, err := avcodec.OpenEncoder(descriptor, format, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(values))
	check(err)
	defer avcodec.Close(e)

	clip := codectest.NewClip(descriptor.ID, tag, width, height)
	switch descriptor.ID {
	case avcodec.RV10:
		clip.Extradata = []byte{0, 0, 0, 0, 0x10, 0, 0, 0}
	case avcodec.RV20:
		clip.Extradata = []byte{0, 0, 0, 0, 0x20, 0x10, 0x30, 1}
	default:
		clip.Extradata = e.Parameters().Extradata
	}
	keep := func(p *avcodec.Packet) error {
		var data []byte
		if descriptor.ID == avcodec.RV10 || descriptor.ID == avcodec.RV20 {
			data = append(data, 0, 1, 0, 0, 0, 0, 0, 0, 0) // The table with one slice, which the demuxer makes.
		}
		data = append(data, p.Data...)
		for range int(seed&1) * random.IntN(3) {
			data[random.IntN(len(data))] = byte(random.Uint32())
		}
		clip.Packets = append(clip.Packets, data)
		return nil
	}
	noise := random.IntN(60)
	for i := range pictures {
		f := &avutil.Frame{Width: width, Height: height, PixelFormat: avutil.PixelFormatYUV420P, PTS: int64(i)}
		check(f.AllocateImage())
		paint(f, i, noise, random)
		check(e.Encode(f, keep))
		f.Release()
	}
	check(e.Encode(nil, keep))
	return clip
}

// paint draws a picture that moves.
//
// Parameters:
//   - f: the picture.
//   - time: the number of the picture.
//   - noise: the largest random value for a sample.
//   - random: the source of the random numbers.
func paint(f *avutil.Frame, time, noise int, random *rand.Rand) {
	for plane, data := range f.Data[:3] {
		width, height := f.Width, f.Height
		if plane > 0 {
			width, height = (width+1)/2, (height+1)/2
		}
		for y := range height {
			for x := range width {
				v := (x + time*3) * (y + time) / (8 + 4*plane) & 255
				if x > width/2 {
					v = max(v, 128) // The right half has large areas with one color.
				}
				data[y*f.Linesize[plane]+x] = uint8(min(v+random.IntN(noise+1), 255))
			}
		}
	}
}

// check stops the test after an error in the preparation of a stream.
//
// Parameters:
//   - err: the error, or nil.
func check(err error) {
	if err != nil {
		panic(err)
	}
}

// noiseKind describes streams that have random data after a correct header. No encoder uses all features of these formats.
//
// Parameters:
//   - id, tag: the codec, and its code in the file.
//   - begin: makes the stream, and returns a function that writes the header of a picture.
//   - want: the summaries of the first streams.
func noiseKind(id avcodec.ID, tag string, begin func(*rand.Rand, *codectest.Clip) func(w *bitio.Writer, i int), want ...string) streamKind {
	return streamKind{"noise " + string(id), func(seed uint64, pictures int) *codectest.Clip {
		random := rand.New(rand.NewPCG(seed, 6))
		clip := codectest.NewClip(id, tag, 17+random.IntN(100), 17+random.IntN(100))
		writeHeader := begin(random, clip)
		for i := range pictures {
			w := bitio.NewWriter(nil)
			writeHeader(&w, i)
			for range 50 + random.IntN(300) {
				w.Bits(8, random.Uint32()&random.Uint32()&255)
			}
			clip.Packets = append(clip.Packets, w.Bytes())
		}
		return clip
	}, want}
}

// beginMicrosoft1 is for version 1 of Microsoft MPEG-4. Refer to noiseKind.
func beginMicrosoft1(random *rand.Rand, clip *codectest.Clip) func(w *bitio.Writer, i int) {
	return func(w *bitio.Writer, i int) {
		w.Bits(32, 0x100)
		w.Bits(5, uint32(i))
		w.Bits(2, uint32(min(i, 1)))
		w.Bits(5, 1+random.Uint32()%31)
		if i == 0 {
			w.Bits(5, uint32(clip.Height+15)/16) // The rows of a slice.
		}
	}
}

// beginWMV8 is for Windows Media Video 8. Refer to noiseKind.
func beginWMV8(random *rand.Rand, clip *codectest.Clip) func(w *bitio.Writer, i int) {
	slices := 1 + random.Uint32()&1
	clip.Extradata = []byte{0, 0, byte(random.Uint32()&^3 | slices>>1), byte(slices << 7)}
	return func(w *bitio.Writer, i int) {
		if isIntra := i%4 == 0; isIntra {
			w.Bits(8, 0)
		} else {
			w.Bits(1, 1)
		}
		w.Bits(5, 1+random.Uint32()%31)
	}
}
