// Vorbis I decoder
// Author: Denes Balatoni ( dbalatoni programozo hu )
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

// Ported to Go from libavcodec/vorbisdec.c in FFmpeg 9.1.

package vorbis

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "vorbis", LongName: longName, ID: avcodec.Vorbis, Type: avcodec.Audio},
		New:        newDecoder,
	})
}

// decoder converts packets to frames.
type decoder struct {
	parameters avcodec.Parameters
	frame      avutil.Frame
	format     *format
	setup      *setup // It is nil until the decoder gets the setup header.

	previous  int  // The size of the block before this one: 0 for short, 1 for long, or -1 if there is no such block.
	isStarted bool // The decoder made a frame after the start or after a flush.
	delay     int  // The number of samples to remove from the next frame.

	// These fields are for one packet.
	reader  bitio.LittleReader
	samples [][]float32 // The samples of each channel. Before the transform, they are the residues.
	silent  []bool      // The channels without samples.
	skipped []bool      // The residues to ignore in a submap.
}

// format contains the data of the first header, and the buffers that depend on it.
type format struct {
	channels   int
	sampleRate int
	sizes      [2]int // The number of samples in a short block and in a long block.
	windows    [2][]float32
	transforms [2]*tx.Transform[float32]

	floors   [][]float32 // The floor of each channel. After that, the coefficients.
	residues []float32   // The residues of all channels. After that, the samples.
	saved    [][]float32 // The second half of the last block of each channel.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream. The extradata must contain the three headers.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{parameters: *stream}
	d.parameters.SampleFormat = avutil.SampleFloatPlanar
	headers, err := xiph.Split(stream.Extradata, HeaderSize)
	if err != nil {
		return nil, err
	}
	if err := checkHeader(headers[0], Identification, 7); err != nil {
		return nil, err
	}
	if err := checkHeader(headers[2], Setup, 7); err != nil {
		return nil, err
	}
	if err := d.start(headers[0]); err != nil {
		return nil, err
	}
	d.setup, err = newSetup(headers[2], d.format)
	return d, err
}

// start uses the first header of a stream.
//
// Parameters:
//   - header: the header.
func (d *decoder) start(header []byte) error {
	d.format, d.setup = nil, nil
	f, err := newFormat(header)
	if err != nil {
		return err
	}
	d.format, d.previous = f, -1
	d.samples, d.silent, d.skipped = make([][]float32, f.channels), make([]bool, f.channels), make([]bool, f.channels)
	d.parameters.SampleRate, d.parameters.Layout = f.sampleRate, Layout(f.channels)
	return nil
}

// newFormat reads the first header.
//
// Parameters:
//   - header: the header.
func newFormat(header []byte) (*format, error) {
	incorrect := fmt.Errorf("the first Vorbis header is not correct: %w", avutil.ErrInvalidData)
	r := bitio.NewLittleReader(header)
	if r.Skip(7 * 8); string(header[1:7]) != "vorbis" {
		return nil, incorrect
	}
	r.Skip(32) // The version.
	f := &format{channels: int(r.Bits(8)), sampleRate: int(r.Bits(32))}
	r.Skip(3 * 32) // The bit rates.
	short, long := r.Bits(4), r.Bits(4)
	if f.channels == 0 || f.sampleRate == 0 || short < 6 || long < short || long > 13 || !r.Flag() {
		return nil, incorrect
	}
	f.sizes = [2]int{1 << short, 1 << long}
	for i, size := range f.sizes {
		var err error
		f.windows[i] = newWindow(size)
		if f.transforms[i], err = tx.New[float32](tx.MDCT, size/2, true, -1, 0); err != nil {
			return nil, err
		}
	}
	f.residues = make([]float32, f.channels*f.sizes[1]/2)
	for range f.channels {
		f.floors = append(f.floors, make([]float32, f.sizes[1]/2))
		f.saved = append(f.saved, make([]float32, f.sizes[1]/4))
	}
	return f, nil
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// TakeDelay implements [avcodec.DelayFinder].
func (d *decoder) TakeDelay() int {
	delay := d.delay
	d.delay = 0
	return delay
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	if d.format != nil {
		for _, saved := range d.format.saved {
			clear(saved)
		}
	}
	d.previous, d.isStarted = -1, false
}

// Decode makes a frame from one packet. A packet can also contain a header, because a new stream can follow the first one.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil
	}
	data := packet.Data
	if len(data) > 7 {
		switch kindOf(data[0]) {
		case Identification:
			return d.start(data)
		case Comment:
			return nil
		case Setup:
			if d.format != nil && d.setup == nil {
				var err error
				d.setup, err = newSetup(data, d.format)
				return err
			}
		}
	}
	if d.setup == nil {
		return fmt.Errorf("a Vorbis packet has no headers before it: %w", avutil.ErrInvalidData)
	}
	d.reader = bitio.NewLittleReader(data)
	size, err := d.decodeBlock()
	if err != nil {
		return err
	}

	frame := &d.frame
	defer frame.Release()
	p := &d.parameters
	frame.SampleFormat, frame.SampleRate, frame.Layout = p.SampleFormat, p.SampleRate, p.Layout
	frame.PTS, frame.Duration, frame.Key = packet.PTS, packet.Duration, true
	frame.Samples = (d.format.sizes[size] + d.format.sizes[d.previous]) / 4
	frame.AllocateAudio()
	for i, plane := range frame.Data {
		channel := i
		if len(frame.Data) <= len(ChannelOrder) {
			channel = int(ChannelOrder[len(frame.Data)-1][i])
		}
		d.join(avutil.View[float32](plane), channel, size)
	}
	d.previous = size
	if !d.isStarted {
		// The first block has no block before it. Thus its samples are not correct.
		d.isStarted, d.delay = true, frame.Samples
	}
	return emit(frame)
}

// decodeBlock decodes a packet to the samples of each channel. The result is 1 for a long block and 0 for a short block.
func (d *decoder) decodeBlock() (int, error) {
	f, s, r := d.format, d.setup, &d.reader
	number := 0
	isAudio := !r.Flag()
	if len(s.modes) > 1 {
		number = int(r.Bits(widthOf(len(s.modes) - 1)))
	}
	if !isAudio || number >= len(s.modes) {
		return 0, fmt.Errorf("the start of a Vorbis packet is not correct: %w", avutil.ErrInvalidData)
	}
	size, m := s.modes[number].size, s.modes[number].mapping
	previous := d.previous
	if size == 1 {
		// These two bits are the sizes of the last block and of the next one. As FFmpeg, use the second bit for the first block.
		if flags := int(r.Bits(2)); previous < 0 {
			previous = flags >> 1
		}
	}
	length := f.sizes[size] / 2

	for i, dst := range f.floors {
		clear(dst[:length])
		isUsed, err := m.submaps[m.submapOf[i]].floor.decode(r, dst, size)
		if err != nil {
			return 0, err
		}
		d.silent[i] = !isUsed
	}
	for _, c := range slices.Backward(m.couplings) {
		if !d.silent[c.magnitude] || !d.silent[c.angle] {
			d.silent[c.magnitude], d.silent[c.angle] = false, false
		}
	}

	// The channels of one submap follow each other in this buffer.
	all := f.residues[:f.channels*length]
	clear(all)
	for i := range m.submaps {
		submap := &m.submaps[i]
		if submap.channels == 0 {
			continue
		}
		skipped := d.skipped[:0]
		for channel, skip := range d.silent {
			if int(m.submapOf[channel]) == i {
				skipped = append(skipped, skip)
			}
		}
		if err := submap.residue.decode(r, all[submap.first*length:], length, skipped); err != nil {
			return 0, err
		}
	}
	for channel, position := range m.positions {
		d.samples[channel] = all[position*length:][:length]
	}
	for _, c := range slices.Backward(m.couplings) {
		uncouple.Best(d.samples[c.magnitude], d.samples[c.angle])
	}
	for i, spectrum := range f.floors {
		if d.silent[i] {
			clear(d.samples[i])
			continue
		}
		audiodsp.Multiply.Best(spectrum[:length], d.samples[i])
		f.transforms[size].Real(d.samples[i], spectrum[:length], 1)
	}
	d.previous = max(previous, 0)
	return size, nil
}

// join adds the first half of the present block to the second half of the last one.
//
// Parameters:
//   - dst: the function fills it with samples.
//   - channel: the number of the channel in the stream.
//   - size: 1 if the present block is long, and 0 if it is short.
func (d *decoder) join(dst []float32, channel, size int) {
	f := d.format
	length, short, difference := f.sizes[size]/2, f.sizes[0]/4, (f.sizes[1]-f.sizes[0])/4
	block, saved := d.samples[channel], f.saved[channel]
	window := f.windows[size&d.previous]
	switch {
	case size == d.previous:
		audiodsp.Overlap.Best(dst[:length], saved, block, window)
	case size > d.previous:
		audiodsp.Overlap.Best(dst[:2*short], saved, block, window)
		copy(dst[2*short:], block[short:][:difference])
	default:
		copy(dst, saved[:difference])
		audiodsp.Overlap.Best(dst[difference:][:2*short], saved[difference:], block, window)
	}
	copy(saved, block[length/2:])
}
