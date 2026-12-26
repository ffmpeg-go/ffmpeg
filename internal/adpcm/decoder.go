// ADPCM decoder
// Copyright (c) 2001-2003 The FFmpeg project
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

// Ported to Go from libavcodec/adpcm.c in FFmpeg 9.1.

package adpcm

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var (
	errFilter   = fmt.Errorf("unknown ADPCM filter: %w", avutil.ErrInvalidData)
	errChannels = errors.New("invalid number of channels")

	// ErrIndex is the error for a step that is not in the table.
	ErrIndex = fmt.Errorf("the ADPCM step index is too high: %w", avutil.ErrInvalidData)
	// ErrPacket is the error for a packet or a stream with an incorrect size or format.
	ErrPacket = fmt.Errorf("incorrect size or format of ADPCM data: %w", avutil.ErrInvalidData)
)

// Tracks contains the samples of each channel.
type Tracks [][]int16

// From returns the samples that start at a position.
//
// Parameters:
//   - n: the position in each channel.
func (t Tracks) From(n int) Tracks {
	rest := make(Tracks, len(t))
	for c := range t {
		rest[c] = t[c][min(n, len(t[c])):]
	}
	return rest
}

// Put writes a sample at a position of the interleaved sequence of all channels. It ignores a position after the end.
//
// Parameters:
//   - k: the position.
//   - sample: the sample.
func (t Tracks) Put(k int, sample int16) {
	if track := t[k%len(t)]; k/len(t) < len(track) {
		track[k/len(t)] = sample
	}
}

// Format describes a decoder.
type Format struct {
	Name     string     // The name of the decoder.
	ID       avcodec.ID // The codec. If it is empty, it is the same as the name.
	LongName string

	MinChannels, MaxChannels int // The usual values are 1 and 2. A value of zero selects them.

	// Planar tells if a frame has a plane for each channel. If it is nil, the samples of the channels alternate.
	Planar func(d *Decoder) bool

	// Check examines the format of a stream. It can be nil.
	Check func(p *avcodec.Parameters) error

	// Reset prepares the state at the start of a stream and after a seek. At that time, all fields have the value zero. It can
	// be nil.
	Reset func(d *Decoder)

	// Count returns the number of samples for each channel in a packet. A number below one shows an error in the packet.
	Count func(d *Decoder, data []byte) int

	// Decode reads the packet and writes the samples.
	Decode func(d *Decoder, in *Reader, out Tracks) error
}

// Always is a function for [Format.Planar].
func Always(*Decoder) bool { return true }

// Register adds a decoder to the list of FFmpeg components.
//
// Parameters:
//   - formats: the decoders.
func Register(formats []Format) {
	for i := range formats {
		f := &formats[i]
		f.MinChannels = max(f.MinChannels, 1)
		if f.ID == "" {
			f.ID = avcodec.ID(f.Name)
		}
		if f.MaxChannels == 0 {
			f.MaxChannels = 2
		}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
			Descriptor: avcodec.Descriptor{Name: f.Name, LongName: f.LongName, ID: f.ID, Type: avcodec.Audio},
			New:        f.newDecoder,
		})
	}
}

// Decoder converts packets to frames.
type Decoder struct {
	Stream avcodec.Parameters // The format of the stream.

	States   []State // One state for each channel. There are at least two.
	Extra    int     // A value for the use of the format.
	HasState bool    // The decoder already has the state from a packet. Only some formats use it.

	format *Format
	frame  avutil.Frame
	tracks Tracks
	mixed  []int16 // Memory for the samples before the decoder joins the channels.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func (f *Format) newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	channels := stream.Layout.Channels
	if channels < f.MinChannels || channels > f.MaxChannels {
		return nil, errChannels
	}
	if f.Check != nil {
		if err := f.Check(stream); err != nil {
			return nil, err
		}
	}
	d := &Decoder{Stream: *stream, States: make([]State, max(channels, 2)), format: f, tracks: make(Tracks, channels)}
	d.Flush()
	d.Stream.SampleFormat = avutil.SampleS16
	if f.Planar != nil && f.Planar(d) {
		d.Stream.SampleFormat = avutil.SampleS16Planar
	}
	return d, nil
}

// Parameters returns the format of the frames.
func (d *Decoder) Parameters() *avcodec.Parameters { return &d.Stream }

// Channels returns the number of channels.
func (d *Decoder) Channels() int { return len(d.tracks) }

// Flush implements [avcodec.Flusher].
func (d *Decoder) Flush() {
	clear(d.States)
	d.Extra, d.HasState = 0, false
	if d.format.Reset != nil {
		d.format.Reset(d)
	}
}

// Decode makes frames from one packet. Usually a packet has one frame, but some files have several in a packet.
func (d *Decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	pts := packet.PTS
	for data := packet.Data; len(data) > 0; {
		used, err := d.decodeFrame(data)
		if err != nil {
			return err
		}
		d.frame.PTS, d.frame.Duration = pts, packet.Duration
		err = emit(&d.frame)
		d.frame.Release()
		if err != nil {
			return err
		}
		data, pts = data[used:], avutil.NoTimestamp
	}
	return nil
}

// decodeFrame reads one frame. It returns the number of bytes that the frame uses.
//
// Parameters:
//   - data: the bytes that follow in the packet.
func (d *Decoder) decodeFrame(data []byte) (used int, err error) {
	count := d.format.Count(d, data)
	if count <= 0 {
		return 0, ErrPacket
	}
	f, channels := &d.frame, len(d.tracks)
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples, f.Key = d.Stream.SampleFormat, d.Stream.SampleRate, d.Stream.Layout, count, true
	f.AllocateAudio()
	isMixed := !d.Stream.SampleFormat.Planar() && channels > 1
	if isMixed && len(d.mixed) < count*channels {
		d.mixed = make([]int16, count*channels)
	}
	for c := range d.tracks {
		if isMixed {
			d.tracks[c] = d.mixed[c*count:][:count:count]
		} else {
			d.tracks[c] = avutil.View[int16](f.Data[c])
		}
		clear(d.tracks[c]) // Some packets do not have all samples.
	}
	in := Reader{Data: data}
	if err = d.format.Decode(d, &in, d.tracks); err == nil && in.Position == 0 {
		err = ErrPacket
	}
	if err != nil {
		f.Release()
		return 0, err
	}
	if isMixed {
		join(avutil.View[int16](f.Data[0]), d.tracks)
	}
	return in.Position, nil
}

// join puts the samples of all channels in one plane.
//
// Parameters:
//   - dst: the plane.
//   - tracks: the samples of each channel.
func join(dst []int16, tracks Tracks) {
	if len(tracks) == 2 {
		left, right := tracks[0], tracks[1]
		dst, right = dst[:2*len(left)], right[:len(left)]
		for i, sample := range left {
			dst[2*i] = sample
			dst[2*i+1] = right[i]
		}
		return
	}
	for c, track := range tracks {
		for i, sample := range track {
			dst[i*len(tracks)+c] = sample
		}
	}
}

// Reader reads the bytes of a packet. After the end, all bytes are zero.
type Reader struct {
	Data     []byte
	Position int
}

// Left returns the number of bytes that are not read yet.
func (r *Reader) Left() int { return len(r.Data) - r.Position }

// Skip ignores bytes.
//
// Parameters:
//   - n: the number of bytes. If it is negative, the reader goes back.
func (r *Reader) Skip(n int) { r.Position += min(n, r.Left()) }

// Seek goes to a position.
//
// Parameters:
//   - position: the position. The reader limits it to the size of the packet.
func (r *Reader) Seek(position int) { r.Position = min(max(position, 0), len(r.Data)) }

// End goes to the end of the packet.
func (r *Reader) End() { r.Position = len(r.Data) }

// Byte reads one byte.
func (r *Reader) Byte() int {
	if r.Position >= len(r.Data) {
		return 0
	}
	r.Position++
	return int(r.Data[r.Position-1])
}

// Take reads a number of bytes. If there are fewer bytes, the result is nil and the reader goes to the end.
//
// Parameters:
//   - n: the number of bytes.
func (r *Reader) Take(n int) []byte {
	if n > r.Left() {
		r.End()
		return nil
	}
	r.Position += n
	return r.Data[r.Position-n : r.Position]
}

// LE16 reads a signed 16-bit number with the low byte first.
func (r *Reader) LE16() int {
	if b := r.Take(2); b != nil {
		return int(int16(binary.LittleEndian.Uint16(b)))
	}
	return 0
}

// BE16 reads a signed 16-bit number with the high byte first.
func (r *Reader) BE16() int {
	if b := r.Take(2); b != nil {
		return int(int16(binary.BigEndian.Uint16(b)))
	}
	return 0
}

// LE32 reads a 32-bit number with the low byte first.
func (r *Reader) LE32() uint32 {
	if b := r.Take(4); b != nil {
		return binary.LittleEndian.Uint32(b)
	}
	return 0
}

// BE32 reads a 32-bit number with the high byte first.
func (r *Reader) BE32() uint32 {
	if b := r.Take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

// A Header reads the start of the state of one channel from a packet. It is nil for a format that has only codes in a packet.
// Then the state continues from the packet before.
type Header func(in *Reader, s *State)

// PredictorIndex is the [Header] with two 16-bit numbers.
func PredictorIndex(in *Reader, s *State) { s.Predictor, s.Index = in.LE16(), in.LE16() }

// IndexPredictor is [PredictorIndex] with the opposite order.
func IndexPredictor(in *Reader, s *State) { s.Index, s.Predictor = in.LE16(), in.LE16() }

// PredictorByte is the [Header] with a 16-bit number, a byte for the index, and a byte without a function.
func PredictorByte(in *Reader, s *State) {
	s.Predictor, s.Index = in.LE16(), in.Byte()
	in.Skip(1)
}

// Read reads the state of all channels.
//
// Parameters:
//   - d: the decoder.
//   - in: the packet.
func (h Header) Read(d *Decoder, in *Reader) error {
	if h == nil {
		return nil
	}
	for c := range d.tracks {
		s := &d.States[c]
		h(in, s)
		if uint(s.Index) > uint(LastIndex) {
			return ErrIndex
		}
	}
	return nil
}

// Codes converts codes of 4 bits to samples of one channel. If the number of samples is odd, it does not write the last one.
//
// Parameters:
//   - in: the packet.
//   - s: the state of the channel.
//   - out: the memory for the samples.
//   - highFirst: true if the high bits of a byte have the first code.
//   - expand: the function for one code.
func Codes(in *Reader, s *State, out []int16, highFirst bool, expand Expander) {
	first, second := order(highFirst)
	data := in.Data[in.Position:]
	data = data[:min(len(data), len(out)/2)]
	in.Position += len(data)
	for i, code := range data {
		pair := out[2*i:][:2]
		pair[0] = expand(s, int(code>>first&15))
		pair[1] = expand(s, int(code>>second&15))
	}
	if tail := out[2*len(data) : len(out)&^1]; len(tail) > 0 {
		for i := range tail { // The packet is too short.
			tail[i] = expand(s, 0)
		}
	}
}

// order returns the positions of the two codes in a byte.
//
// Parameters:
//   - highFirst: true if the high bits have the first code.
func order(highFirst bool) (first, second uint) {
	if highFirst {
		return 4, 0
	}
	return 0, 4
}

// A Decoding is a function for [Format.Decode].
type Decoding = func(d *Decoder, in *Reader, out Tracks) error

// Alternating returns the function for a format where the codes of the two channels alternate. Thus the first code in a byte is
// for the left channel. If there is only one channel, all codes are for it.
//
// Parameters:
//   - header: the header of each channel.
//   - highFirst: true if the high bits of a byte have the first code.
//   - expand: the function for one code.
func Alternating(header Header, highFirst bool, expand Expander) Decoding {
	return func(d *Decoder, in *Reader, out Tracks) error {
		if err := header.Read(d, in); err != nil {
			return err
		}
		Alternate(d, in, out, highFirst, expand)
		return nil
	}
}

// Alternate reads codes. Refer to [Alternating].
//
// Parameters:
//   - d: the decoder.
//   - in: the packet.
//   - out: the memory for the samples.
//   - highFirst, expand: refer to [Alternating].
func Alternate(d *Decoder, in *Reader, out Tracks, highFirst bool, expand Expander) {
	if len(out) == 1 {
		Codes(in, &d.States[0], out[0], highFirst, expand)
		return
	}
	first, second := order(highFirst)
	left, right := &d.States[0], &d.States[1]
	for i := range out[0] {
		code := in.Byte()
		out[0][i] = expand(left, code>>first&15)
		out[1][i] = expand(right, code>>second&15)
	}
}

// Blocks returns the function for a format where each channel has a number of bytes, and then the next channel follows.
//
// Parameters:
//   - header: the header of each channel. All headers are at the start of the packet.
//   - size: the number of bytes in a block. If it is zero, a block contains all samples of the channel.
//   - highFirst: true if the high bits of a byte have the first code.
//   - expand: the function for one code.
func Blocks(header Header, size int, highFirst bool, expand Expander) Decoding {
	return func(d *Decoder, in *Reader, out Tracks) error {
		if err := header.Read(d, in); err != nil {
			return err
		}
		ReadBlocks(d, in, out, size, highFirst, expand)
		return nil
	}
}

// ReadBlocks reads codes. Refer to [Blocks].
//
// Parameters:
//   - d: the decoder.
//   - in: the packet.
//   - out: the memory for the samples. If the last block is not complete, the function does not write its samples.
//   - size, highFirst, expand: refer to [Blocks].
func ReadBlocks(d *Decoder, in *Reader, out Tracks, size int, highFirst bool, expand Expander) {
	samples := 2 * size
	if size == 0 {
		samples = max(len(out[0])&^1, 1)
	}
	for start := 0; start+samples <= len(out[0]); start += samples {
		for c, track := range out {
			Codes(in, &d.States[c], track[start:][:samples], highFirst, expand)
		}
	}
}

// Bytes returns the function for a format with one byte for each sample. The samples of the channels alternate.
//
// Parameters:
//   - expand: the function for one code.
func Bytes(expand Expander) Decoding {
	return func(d *Decoder, in *Reader, out Tracks) error {
		for n := range out[0] {
			for c, track := range out {
				track[n] = expand(&d.States[c], in.Byte())
			}
		}
		return nil
	}
}

// Halves returns the function for [Format.Count] of a format with 4 bits for each sample.
//
// Parameters:
//   - header: the number of bytes in the header of each channel.
func Halves(header int) func(*Decoder, []byte) int {
	return func(d *Decoder, data []byte) int {
		channels := d.Channels()
		return (len(data) - header*channels) * 2 / channels
	}
}

// AlignedHalves is [Halves], but the packet can contain several blocks of the size [avcodec.Parameters.BlockAlign].
//
// Parameters:
//   - header: the number of bytes in the header of each channel.
func AlignedHalves(header int) func(*Decoder, []byte) int {
	count := Halves(header)
	return func(d *Decoder, data []byte) int { return count(d, d.Block(data)) }
}

// Block returns the first block of the data of a packet.
//
// Parameters:
//   - data: the data.
func (d *Decoder) Block(data []byte) []byte {
	if d.Stream.BlockAlign > 0 {
		data = data[:min(len(data), d.Stream.BlockAlign)]
	}
	return data
}
