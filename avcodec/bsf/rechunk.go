// Bitstream filter pcm_rechunk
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

// Ported to Go from libavcodec/bsf/pcm_rechunk.c in FFmpeg 9.1.

package bsf

import (
	"bytes"
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "pcm_rechunk", New: newRechunk, Options: []string{"nb_out_samples", "n", "pad", "p", "frame_rate", "r"},
		Codecs: []avcodec.ID{
			"pcm_alaw", "pcm_f16le", "pcm_f24le", "pcm_f32be", "pcm_f32le", "pcm_f64be", "pcm_f64le", "pcm_mulaw", "pcm_s16be",
			"pcm_s16le", "pcm_s24be", "pcm_s24daud", "pcm_s24le", "pcm_s32be", "pcm_s32le", "pcm_s64be", "pcm_s64le", "pcm_s8",
			"pcm_sga", "pcm_u8", "pcm_vidc",
		},
	})
}

// silences gives the byte for silence in the codecs where it is not zero.
var silences = map[avcodec.ID]byte{"pcm_alaw": 0xD5, "pcm_mulaw": 0xFF, "pcm_vidc": 0xFF, "pcm_u8": 0x80}

// rechunk makes packets with a given number of samples from packets of any size.
type rechunk struct {
	in, out avutil.Rational // The time bases.
	rate    avutil.Rational // The number of packets in a second. It is zero if all packets have the size count.
	count   int64           // The number of samples in a packet.
	size    int             // The number of bytes in the samples of all channels.
	pad     bool
	silence byte

	number int64           // The number of packets that the filter sent.
	part   *avcodec.Packet // The packet that is not complete. It can be nil.
}

// newRechunk makes the filter pcm_rechunk.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newRechunk(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	const usualCount = 1024
	f := &rechunk{in: format.TimeBase, silence: silences[format.ID]}
	f.count = int64(options.Int("n", options.Int("nb_out_samples", usualCount, 1, math.MaxInt32), 1, math.MaxInt32))
	f.pad = options.Bool("p", options.Bool("pad", true))
	f.rate = avutil.Option(options, "r", avutil.Option(options, "frame_rate", avutil.Rational{Den: 1}, avutil.ParseRational), avutil.ParseRational)

	bits, channels := format.ID.BitsPerSample(), format.Layout.Channels
	if channels <= 0 || format.SampleRate <= 0 || channels > math.MaxInt32/bits {
		return nil, errors.New("the stream has no sample rate or no channels")
	}
	f.size = channels * bits / 8
	f.out = avutil.Rational{Num: 1, Den: format.SampleRate}
	format.TimeBase = f.out
	least := f.count
	if f.rate.Num != 0 {
		least = avutil.Rescale(1, int64(f.out.Den)*int64(f.rate.Den), int64(f.rate.Num), avutil.RoundDown)
	}
	if least <= 0 || least > int64(math.MaxInt32/f.size-1) {
		return nil, errors.New("the number of samples in a packet is not possible")
	}
	return f, nil
}

// next returns the number of samples in the next packet.
func (f *rechunk) next() int64 {
	if f.rate.Num == 0 {
		return f.count
	}
	// The number is not constant if a packet with an equal duration does not contain an integer number of samples.
	total := func(packets int64) int64 {
		return avutil.Rescale(packets, int64(f.out.Den)*int64(f.rate.Den), int64(f.rate.Num), avutil.RoundNearest)
	}
	return total(f.number+1) - total(f.number)
}

// Flush implements [avcodec.Flusher].
func (f *rechunk) Flush() { f.part, f.number = nil, 0 }

// Filter implements [avcodec.BitstreamFilter].
func (f *rechunk) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return f.finish(emit)
	}
	p.Rescale(f.in, f.out)
	for len(p.Data) > 0 {
		size := int(f.next()) * f.size
		if f.part == nil && len(p.Data) >= size {
			// The packet contains all samples. Thus a copy is not necessary.
			out := p.Share()
			out.Data = p.Data[:size:size]
			f.drain(p, size)
			if err := f.send(out, emit); err != nil {
				return err
			}
			continue
		}
		if f.part == nil {
			f.part = p.Share()
			f.part.SetBuffer(nil, make([]byte, 0, size))
		}
		used := min(len(p.Data), size-len(f.part.Data))
		f.part.Data = append(f.part.Data, p.Data[:used]...)
		f.drain(p, used)
		if len(f.part.Data) == size {
			if err := f.sendPart(emit); err != nil {
				return err
			}
		}
	}
	return nil
}

// drain removes samples from the start of a packet.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes in the samples.
func (f *rechunk) drain(p *avcodec.Packet, size int) {
	p.Data = p.Data[size:]
	p.Shift(int64(size / f.size))
}

// finish sends the last packet. The filter adds silence if the option for it is set.
//
// Parameters:
//   - emit: gets the packet.
func (f *rechunk) finish(emit func(*avcodec.Packet) error) error {
	if f.part == nil {
		return nil
	}
	if missing := int(f.next())*f.size - len(f.part.Data); f.pad && missing > 0 {
		f.part.Data = append(f.part.Data, bytes.Repeat([]byte{f.silence}, missing)...)
	}
	return f.sendPart(emit)
}

// sendPart sends the packet that the filter kept.
//
// Parameters:
//   - emit: gets the packet.
func (f *rechunk) sendPart(emit func(*avcodec.Packet) error) error {
	p := f.part
	f.part = nil
	return f.send(p, emit)
}

// send sets the duration of a packet and sends it.
//
// Parameters:
//   - p: the packet. The function releases it.
//   - emit: gets the packet.
func (f *rechunk) send(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	defer p.Release()
	p.Duration = int64(len(p.Data) / f.size)
	f.number++
	return emit(p)
}
