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

package avcodec

import (
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// recorder is an encoder and a decoder for tests. A packet of the encoder contains the samples of one frame.
type recorder struct {
	parameters Parameters
	log        []string
}

// Parameters implements [Encoder] and [Decoder].
func (r *recorder) Parameters() *Parameters { return &r.parameters }

// Encode implements [Encoder].
func (r *recorder) Encode(f *avutil.Frame, emit func(*Packet) error) error {
	if f == nil {
		r.log = append(r.log, "end")
		return nil
	}
	r.log = append(r.log, fmt.Sprint(f.PTS, avutil.View[int16](f.Data[0]), f.Padding))
	var p Packet
	p.SetTimes(f)
	return emit(&p)
}

// Decode implements [Decoder]. Each packet is a frame with 4 samples.
func (r *recorder) Decode(p *Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		return nil
	}
	f := &avutil.Frame{SampleFormat: avutil.SampleS16, SampleRate: 1000, Layout: avutil.DefaultLayout(1), Samples: 4, PTS: p.PTS}
	f.AllocateAudio()
	for i := range 4 {
		avutil.View[int16](f.Data[0])[i] = int16(p.PTS) + int16(i)
	}
	defer f.Release()
	return emit(f)
}

// TestOpenEncoder sends frames of different sizes to an encoder that needs 4 samples in each frame.
func TestOpenEncoder(t *testing.T) {
	for _, small := range []bool{true, false} {
		r := &recorder{parameters: Parameters{FrameSize: 4, SampleRate: 1000, SampleFormat: avutil.SampleS16Planar, Layout: avutil.DefaultLayout(1)}}
		d := &EncoderDescriptor{
			Descriptor: Descriptor{Type: Audio}, SmallLastFrame: small,
			New: func(*Parameters, *avutil.Options) (Encoder, error) { return r, nil },
		}
		// The time base has 2 units for each sample.
		e, err := OpenEncoder(d, &r.parameters, avutil.Rational{Num: 1, Den: 2000}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		var times []int64
		emit := func(p *Packet) error { times = append(times, p.PTS, p.Duration); return nil }
		next := 0
		for _, size := range []int{3, 2, 9, 4} {
			f := &avutil.Frame{SampleFormat: avutil.SampleS16Planar, SampleRate: 1000, Layout: avutil.DefaultLayout(1), Samples: size, PTS: int64(next * 2)}
			f.AllocateAudio()
			for i := range size {
				avutil.View[int16](f.Data[0])[i] = int16(next)
				next++
			}
			if err := e.Encode(f, emit); err != nil {
				t.Fatal(err)
			}
			f.Release()
		}
		if err := e.Encode(nil, emit); err != nil {
			t.Fatal(err)
		}
		last, duration := "16 [16 17] 0", int64(4)
		if !small {
			last, duration = "16 [16 17 0 0] 2", 8
		}
		want := []string{"0 [0 1 2 3] 0", "4 [4 5 6 7] 0", "8 [8 9 10 11] 0", "12 [12 13 14 15] 0", last, "end"}
		if !slices.Equal(r.log, want) {
			t.Errorf("small %t: got %q, want %q", small, r.log, want)
		}
		if want := []int64{0, 8, 8, 8, 16, 8, 24, 8, 32, duration}; !slices.Equal(times, want) {
			t.Errorf("small %t: the times are %v, want %v", small, times, want)
		}
	}
}

// TestOpenDecoder removes samples from the start and the end.
func TestOpenDecoder(t *testing.T) {
	d := &DecoderDescriptor{
		Descriptor: Descriptor{Type: Audio}, New: func(*Parameters, *avutil.Options) (Decoder, error) { return &recorder{}, nil },
	}
	decoder, err := OpenDecoder(d, nil, avutil.Rational{Num: 1, Den: 1000}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range []Packet{{SkipStart: 5}, {PTS: 4}, {PTS: 8, SkipStart: 1, SkipEnd: 1}, {PTS: 12, SkipEnd: 4}, {PTS: 16, SkipEnd: 9}, {PTS: 20, Discard: true, SkipStart: 6}, {PTS: 24}} {
		if err := decoder.Decode(&p, func(f *avutil.Frame) error {
			got = append(got, fmt.Sprint(f.PTS, avutil.View[int16](f.Data[0]), f.Duration, f.Removed))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"5 [5 6 7] 3 1", "9 [9 10] 2 1", "16 [16 17 18 19] 0 0", "26 [26 27] 2 2"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestFrameTimes calculates the times for an encoder with a delay of 5 samples and packets of 4 samples.
func TestFrameTimes(t *testing.T) {
	q := NewFrameTimes(5)
	q.Add(&avutil.Frame{PTS: 0, Samples: 4})
	q.Add(&avutil.Frame{PTS: 4, Samples: 4, Padding: 1})
	var got []string
	for range 4 {
		var p Packet
		q.Remove(&p, 4)
		got = append(got, fmt.Sprint(p.PTS, p.Duration, p.SkipStart, p.SkipEnd))
	}
	if want := []string{"-5 4 4 0", "-1 4 1 0", "3 4 0 0", "4 0 0 4"}; !slices.Equal(got, want) || !q.Empty() {
		t.Errorf("got %q, want %q", got, want)
	}
}
