// Windows Media Audio Voice decoder
//
// Copyright (c) 2009 Ronald S. Bultje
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

// Ported to Go from libavcodec/wmavoice.c in FFmpeg 9.1.

// Package wmavoice contains the decoder for Windows Media Audio Voice, a speech codec with 8000 to 22050 samples in a second.
//
// The codec is of the CELP type. Its unit is a superframe with three frames of 160 samples. A frame has from one to eight blocks. A
// superframe can start in one packet and end in the next one. A filter after the synthesis removes noise.
package wmavoice

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	frameSize      = 160
	frames         = 3 // The number of frames in a superframe.
	superframeSize = frames * frameSize
	mostOrder      = 16
	mostHistory    = 416
	cacheSize      = 256
	pi             = math.Pi
)

const id = avcodec.ID("wmavoice")

func init() {
	audiodec.Register(audiodec.Codec{Name: string(id), LongName: "Windows Media Audio Voice", New: newDecoder})
}

var errData = fmt.Errorf("invalid WMA Voice data: %w", avutil.ErrInvalidData)

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	synthesizer
	blockAlign int
	countBits  int // The number of bits that tell the size of the end of a superframe.

	superframes int // The number of superframes that start in the packet, together with those that are not decoded yet.
	skip        int // The number of bits in the first byte that are part of the last superframe.

	// The start of a superframe that ends in the next packet.
	cache       bitio.Writer
	cachedBits  int
	cacheMemory [cacheSize + 8]byte
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	const (
		headerSize   = 46
		flagsStart   = 18
		mostAlign    = 1 << 22
		mostStrength = 11
	)
	if len(stream.Extradata) != headerSize {
		return nil, fmt.Errorf("the WMA Voice header has %d bytes: %w", len(stream.Extradata), avutil.ErrInvalidData)
	}
	if stream.BlockAlign <= 0 || stream.BlockAlign > mostAlign {
		return nil, fmt.Errorf("invalid block alignment %d: %w", stream.BlockAlign, avutil.ErrInvalidData)
	}
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat), blockAlign: stream.BlockAlign}
	d.Stream.Layout = avutil.Mono
	d.countBits = 3 + bits.Len(uint(stream.BlockAlign-1))

	flags := binary.LittleEndian.Uint32(stream.Extradata[flagsStart:])
	strength := int(flags >> 2 & 15)
	if strength > mostStrength {
		return nil, fmt.Errorf("invalid strength %d of the noise filter: %w", strength, avutil.ErrInvalidData)
	}
	d.spectrum = newSpectrum(flags&0x1000 != 0, flags&0x2000 != 0, flags&0x4000 != 0)
	if err := d.readModes(stream.Extradata[flagsStart+4:]); err != nil {
		return nil, err
	}
	var err error
	if d.lags, err = newLagCode(stream.SampleRate); err != nil {
		return nil, err
	}
	d.lastLag = 40
	if flags&1 != 0 {
		if d.filter, err = newPostfilter(d.spectrum.order, &d.lags); err != nil {
			return nil, err
		}
		d.filter.strength = strength
		d.filter.hasTilt = flags&0x40 != 0
		d.filter.removesLow = flags>>7&15 > 8
	}
	return d, nil
}

// Flush removes the data from before a jump.
func (d *decoder) Flush() {
	d.cachedBits, d.skip = 0, 0
	d.reset()
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, d.packet)
	}
	d.superframes = 0
	if d.cachedBits == 0 || d.cachedSuperframe() != nil {
		return nil
	}
	return d.Send(emit, avutil.NoTimestamp, 0)
}

// cachedSuperframe decodes the superframe in the cache and makes the cache empty. Refer to [decoder.superframe].
func (d *decoder) cachedSuperframe() error {
	r, end := bitio.NewReader(d.cache.Bytes()), d.cachedBits
	d.cachedBits = 0
	return d.superframe(&r, end)
}

// store adds bits to the cache.
//
// Parameters:
//   - r: the bits.
//   - count: the number of bits. If there is not sufficient space or data, the function does nothing.
func (d *decoder) store(r bitio.Reader, count int) {
	if count > r.Left() || d.cachedBits+count > 8*cacheSize {
		return
	}
	d.cachedBits += count
	for ; count > 0; count -= 32 {
		n := min(count, 32)
		d.cache.Bits(n, r.Bits(n))
	}
}

// packet implements [audiodec.FrameFunc]. It decodes one superframe.
func (d *decoder) packet(data []byte) (int, error) {
	// A packet can contain some blocks with the correct size.
	all := 8 * len(data)
	data = data[:(len(data)-1)%d.blockAlign+1]
	r := bitio.NewReader(data)
	if len(data) == d.blockAlign {
		rest, err := d.readHeader(&r)
		if err != nil {
			return 0, err
		}
		if d.cachedBits > 0 {
			start := r.Position()
			rest = min(rest, all-start)
			d.store(r, rest)
			if d.cachedSuperframe() == nil {
				return d.finish(start + rest), nil
			}
			// FFmpeg counts the bits before the next full byte two times.
			if rest <= r.Left() {
				rest += 2 * min(rest, r.Left()&7)
			}
		}
		r.Skip(rest)
	} else {
		r.Skip(d.skip)
	}
	d.cachedBits, d.skip = 0, 0

	d.superframes--
	switch {
	case d.superframes > 0:
		if err := d.superframe(&r, 8*len(data)); err != nil {
			return 0, err
		}
		return d.finish(r.Position()), nil
	case d.superframes != -1 && r.Left() > 0:
		d.cache = bitio.NewWriter(d.cacheMemory[:])
		d.store(r, r.Left())
	}
	return len(data), nil
}

// finish keeps the position after a superframe. It returns the number of full bytes.
//
// Parameters:
//   - position: the number of bits before the next superframe.
func (d *decoder) finish(position int) int {
	d.skip = position & 7
	return position >> 3
}

// readHeader reads the header of a block. It returns the number of bits that are part of the last superframe.
//
// Parameters:
//   - r: the data.
func (d *decoder) readHeader(r *bitio.Reader) (rest int, err error) {
	const continues = 63
	r.Skip(4) // The number of the packet.
	d.hasResiduals = r.Flag()
	count := 0
	for {
		if r.Left() < 6+d.countBits {
			return 0, errData
		}
		n := int(r.Bits(6))
		if count += n; n != continues {
			break
		}
	}
	d.superframes = count
	return int(r.Bits(d.countBits)), nil
}

// superframe decodes a superframe and makes a frame with its samples.
//
// Parameters:
//   - r: the data.
//   - end: the number of bits in the data.
func (d *decoder) superframe(r *bitio.Reader, end int) error {
	count, err := d.synthesize(r, end)
	if err != nil {
		return err
	}
	copy(audiodec.Planes[float32](d.NewFrame(count))[0], d.samples[:])
	return nil
}
