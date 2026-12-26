// Shorten decoder
// Copyright (c) 2005 Jeff Muizelaar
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

// Ported to Go from libavcodec/shorten.c in FFmpeg 9.1.

package lossless

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// The sample formats of Shorten that have a decoder.
const (
	shortenU8          = 2
	shortenS16Big      = 3
	shortenS16Little   = 5
	shortenChannels    = 8
	shortenBlock       = 65535
	shortenPacket      = 8192 // The maximum size of the data for the header.
	shortenHeader      = 16384
	shortenShortest    = 44 // The size of the shortest header of a WAVE file.
	shortenNumber      = 2  // The parameter of the code for the parameter of a number.
	shortenTaps        = 1024
	shortenMeans       = 32768
	shortenCoefficient = 5 // The number of fraction bits of a prediction coefficient.
)

// The commands of Shorten. The first four are the fixed predictors. The number of the command is the order of the predictor.
const (
	shortenFixed3   = 3
	shortenQuit     = 4
	shortenSize     = 5
	shortenShift    = 6
	shortenLPC      = 7
	shortenZero     = 8
	shortenVerbatim = 9
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "shorten", LongName: "Shorten", ChannelsFromData: true, New: newShorten})
}

// shorten is the decoder for Shorten. The stream is a list of commands. A command for a block of samples has the predictor and
// the residual of a channel.
type shorten struct {
	audiodec.Base
	reservoir audiodec.Reservoir

	version    int
	format     int
	isSwapped  bool // The samples have the opposite byte order.
	isStarted  bool // The decoder has the header.
	isFinished bool // The stream had the command to quit.
	block      int  // The number of samples in a block.
	shift      int  // The number of low bits that are zero in all samples.
	history    int  // The number of samples that the predictor can use.
	means      int  // The number of blocks for the mean value, or zero if the mean value does not change.
	channels   []shortenChannel
	taps       []int32
}

// shortenChannel is the state of a channel.
type shortenChannel struct {
	samples []int32 // The history and the block.
	means   []int32 // The mean values of the last blocks.
}

// newShorten creates a decoder for Shorten.
//
// Parameters:
//   - stream: the format of the stream.
func newShorten(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	return &shorten{
		Base: audiodec.NewBase(stream, avutil.SampleNone), reservoir: audiodec.Reservoir{Size: shortenPacket, Keep: true},
	}, nil
}

// Decode implements [avcodec.Decoder].
func (d *shorten) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.reservoir.Decode(&d.Base, packet, emit, func(data []byte, start int) (int, error) {
		r := bitio.NewReader(data)
		r.Skip(start)
		if !d.isStarted {
			if err := d.readHeader(&r); err != nil {
				return 0, err
			}
			if !d.reservoir.IsEnd {
				d.reservoir.Size = max(shortenPacket, d.block*len(d.channels)*8)
				return r.Position(), nil
			}
		}
		if d.isFinished {
			return 8 * len(data), nil
		}
		err := d.frame(&r)
		return r.Position(), err
	})
}

// shortenGolomb reads an unsigned Golomb-Rice code. The result is -1 at the end of the data.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func shortenGolomb(r *bitio.Reader, k int) int { return int(int32(r.Golomb(k, math.MaxInt32, 0))) }

// number reads a number. Since version 1, the parameter of the code comes before the number. The result is -1 if it is incorrect.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code in version 0.
func (d *shorten) number(r *bitio.Reader, k int) int {
	if d.version != 0 {
		if k = shortenGolomb(r, shortenNumber); k < 0 || k > 31 {
			return -1
		}
	}
	return shortenGolomb(r, k)
}

// readHeader reads the header of the stream and the header of the initial file.
//
// Parameters:
//   - r: the data.
func (d *shorten) readHeader(r *bitio.Reader) error {
	if r.Bits(32) != 0x616A6B67 { // "ajkg"
		return fmt.Errorf("%w: there is no Shorten signature", audiodec.ErrHeader)
	}
	d.version = int(r.Bits(8))
	d.format = d.number(r, 4)
	channels := d.number(r, 0)
	if channels <= 0 || channels > shortenChannels {
		return audiodec.ErrChannels
	}
	if d.Channels() != channels {
		d.Stream.Layout = avutil.ChannelLayout{Channels: channels}
	}
	d.block = 256
	taps, means := 0, 1
	if d.version > 0 {
		d.block = d.number(r, 8)
		taps = d.number(r, 2)
		d.means = d.number(r, 0)
		means = max(means, d.means)
		skip := d.number(r, 1)
		if d.block <= 0 || d.block > shortenBlock || taps < 0 || taps > shortenTaps || d.means < 0 || d.means > shortenMeans ||
			skip < 0 || skip > max(r.Left(), 0)/8 {
			return audiodec.ErrHeader
		}
		r.Skip(8 * skip)
	}
	if len(d.Stream.Extradata) == 0 {
		if err := d.readFile(r); err != nil {
			return err
		}
	}
	mean := int32(0)
	switch d.format {
	case shortenU8:
		d.Stream.SampleFormat, mean = avutil.SampleU8Planar, 0x80
	case shortenS16Big, shortenS16Little:
		d.Stream.SampleFormat = avutil.SampleS16Planar
	default:
		return fmt.Errorf("%w: sample format %d", avutil.ErrUnsupported, d.format)
	}
	d.history = max(shortenFixed3, taps)
	d.taps = make([]int32, d.history)
	d.channels = make([]shortenChannel, channels)
	for i := range d.channels {
		d.channels[i] = shortenChannel{make([]int32, d.history+d.block), make([]int32, means)}
		for j := range d.channels[i].means {
			d.channels[i].means[j] = mean
		}
	}
	d.isStarted = true
	return nil
}

// readFile reads the header of the initial file. The header is in a command.
//
// Parameters:
//   - r: the data.
func (d *shorten) readFile(r *bitio.Reader) error {
	if shortenGolomb(r, 2) != shortenVerbatim {
		return audiodec.ErrHeader
	}
	size := shortenGolomb(r, 5)
	if size >= shortenHeader || size < shortenShortest {
		return audiodec.ErrHeader
	}
	header := make([]byte, size)
	for i := range header {
		header[i] = byte(shortenGolomb(r, 8))
	}
	file := bitio.NewBytes(header)
	depth := 0
	switch string(file.Next(4)) {
	case "RIFF":
		depth = d.readWave(&file)
	case "FORM":
		depth = d.readAIFF(&file)
	default:
		return audiodec.ErrHeader
	}
	if d.Stream.BitsPerCodedSample = depth; depth != 8 && depth != 16 {
		return audiodec.ErrHeader
	}
	return nil
}

// readWave reads the header of a WAVE file. It returns the number of bits in a sample, or zero if the header is incorrect.
//
// Parameters:
//   - file: the header, after the first four bytes.
func (d *shorten) readWave(file *bitio.Bytes) int {
	file.Skip(4)
	if string(file.Next(4)) != "WAVE" || !findChunk(file, "fmt ", binary.LittleEndian, 16) {
		return 0
	}
	if size := int32(file.Little32()); size < 16 {
		return 0
	}
	if format := file.Little16(); format != 1 {
		return 0
	}
	file.Skip(2)
	d.Stream.SampleRate = int(int32(file.Little32()))
	file.Skip(6)
	return int(file.Little16())
}

// readAIFF reads the header of an AIFF file. It returns the number of bits in a sample, or zero if the header is incorrect.
//
// Parameters:
//   - file: the header, after the first four bytes.
func (d *shorten) readAIFF(file *bitio.Bytes) int {
	file.Skip(4)
	kind := string(file.Next(4))
	if kind != "AIFF" && kind != "AIFC" || !findChunk(file, "COMM", binary.BigEndian, 18) {
		return 0
	}
	if size := int32(file.Big32()); size < 18 {
		return 0
	}
	file.Skip(6)
	depth := int(file.Big16())
	d.isSwapped = kind == "AIFC"
	// The sample rate is a floating point number with 80 bits.
	exponent := int(file.Big16()) - 16383 - 63
	fraction := file.Big64()
	switch {
	case exponent < -63 || exponent > 63:
		return 0
	case exponent >= 0:
		fraction <<= exponent
	default:
		fraction = (fraction + 1<<(-exponent-1)) >> -exponent
	}
	d.Stream.SampleRate = int(int32(fraction))
	return depth
}

// findChunk finds a chunk in the header of a file. The file is then after the name of the chunk.
//
// Parameters:
//   - file: the header.
//   - name: the name of the chunk.
//   - order: the byte order of the sizes. Chunks have an even size if the byte order is big-endian.
//   - least: the minimum size of the chunk.
func findChunk(file *bitio.Bytes, name string, order binary.ByteOrder, least int) bool {
	for file.Left() >= 4 {
		if string(file.Next(4)) == name {
			return true
		}
		if file.Left() < 4 {
			break
		}
		size := int(int32(order.Uint32(file.Next(4))))
		if size < 0 {
			break
		}
		if order == binary.BigEndian {
			size += size & 1
		}
		if file.Left() < size+least {
			break
		}
		file.Skip(size)
	}
	return false
}

// frame does the commands until there is a block for each channel. It makes no frame if the data ends before.
//
// Parameters:
//   - r: the data.
func (d *shorten) frame(r *bitio.Reader) error {
	for channel := 0; channel < len(d.channels); {
		if r.Left() < 5 {
			return nil
		}
		switch command := shortenGolomb(r, 2); command {
		case shortenVerbatim:
			size := shortenGolomb(r, 5)
			if size < 0 || size > r.Left() {
				return audiodec.ErrPacket
			}
			for range size {
				shortenGolomb(r, 8)
			}
		case shortenShift:
			d.shift = shortenGolomb(r, 2)
			if d.shift < 0 || d.shift > 32 {
				return audiodec.ErrPacket
			}
		case shortenSize:
			size := d.number(r, bits.Len(uint(d.block))-1)
			if size <= 0 || size > d.block {
				return audiodec.ErrPacket
			}
			d.block = size
		case shortenQuit:
			d.isFinished = true
			return nil
		case shortenLPC, shortenZero, 0, 1, 2, shortenFixed3:
			if err := d.readBlock(r, command, &d.channels[channel]); err != nil {
				return err
			}
			channel++
		default:
			return nil
		}
	}
	d.output()
	return nil
}

// readBlock reads a block of a channel.
//
// Parameters:
//   - r: the data.
//   - command: the command, which gives the predictor.
//   - c: the channel.
func (d *shorten) readBlock(r *bitio.Reader, command int, c *shortenChannel) error {
	k := 0
	if command != shortenZero {
		k = shortenGolomb(r, 3)
		if d.version == 0 {
			k-- // Version 0 had a different definition of the signed codes.
		}
		if k < 0 || k > 30 {
			return audiodec.ErrPacket
		}
	}
	samples := c.samples[:d.history+d.block]
	block := samples[d.history:]
	switch mean := d.mean(c); command {
	case shortenZero:
		clear(block)
	case shortenLPC:
		order := shortenGolomb(r, 2)
		if order < 0 || order > d.history {
			return audiodec.ErrPacket
		}
		taps := d.taps[:order]
		for i := range taps {
			taps[order-1-i] = shortenSigned(r, shortenCoefficient)
		}
		shortenResidual(r, block, k)
		d.predict(samples, taps, mean)
	default:
		shortenResidual(r, block, k)
		predictFixed(samples[d.history-shortenFixed3:], command, mean)
	}
	d.updateMeans(c, block)
	copy(samples[:d.history], samples[d.block:])
	switch d.shift {
	case 0:
	case 32:
		clear(block)
	default:
		for i := range block {
			block[i] <<= d.shift
		}
	}
	return nil
}

// shortenSigned reads a signed Golomb-Rice code.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func shortenSigned(r *bitio.Reader, k int) int32 {
	v := int32(shortenGolomb(r, k+1))
	return v>>1 ^ -(v & 1)
}

// shortenResidual reads the residual of a block. The numbers after the end of the data are zero.
//
// Parameters:
//   - r: the data.
//   - block: the function fills it.
//   - k: the parameter of the codes.
func shortenResidual(r *bitio.Reader, block []int32, k int) {
	clear(block)
	r.SignedGolombs(block, k+1, math.MaxInt32, 0)
}

// mean returns the mean value for the next block of a channel.
//
// Parameters:
//   - c: the channel.
func (d *shorten) mean(c *shortenChannel) int32 {
	switch {
	case d.version == 0:
		return 0
	case d.means == 0:
		return c.means[0]
	}
	sum := int32(0)
	if d.version >= 2 {
		sum = int32(d.means / 2)
	}
	for _, v := range c.means {
		sum += v
	}
	sum /= int32(d.means)
	if d.version >= 2 && d.shift != 0 {
		return sum >> (d.shift - 1) >> 1
	}
	return sum
}

// updateMeans adds the mean value of a block to the means of a channel.
//
// Parameters:
//   - c: the channel.
//   - block: the block.
func (d *shorten) updateMeans(c *shortenChannel, block []int32) {
	if d.means == 0 {
		return
	}
	sum := 0
	if d.version >= 2 {
		sum = len(block) / 2
	}
	for _, v := range block {
		sum += int(v)
	}
	sum /= len(block)
	if d.version >= 2 {
		if sum <<= d.shift; d.shift == 32 {
			sum = 0
		}
	}
	copy(c.means, c.means[1:])
	c.means[d.means-1] = int32(sum)
}

// predict adds the prediction to a block. The coefficients are in the stream.
//
// Parameters:
//   - samples: the history and the block.
//   - taps: the coefficients. The last one is for the previous sample.
//   - mean: the predictor uses the samples without this mean value.
func (d *shorten) predict(samples, taps []int32, mean int32) {
	offset := int32(0)
	switch {
	case len(taps) == 0:
		offset = mean
	case d.version > 1:
		offset = 1 << shortenCoefficient
	}
	for i := d.history - len(taps); i < d.history; i++ {
		samples[i] -= mean
	}
	for i := d.history; i < len(samples); i++ {
		samples[i] += (offset + audiodsp.Product.Best(taps, samples[i-len(taps):])) >> shortenCoefficient
	}
	if mean != 0 {
		block := samples[d.history:]
		for i := range block {
			block[i] += mean
		}
	}
}

// predictFixed adds the prediction of a fixed predictor to a block.
//
// Parameters:
//   - samples: the last three samples and the block.
//   - order: the order of the predictor, from 0 to 3.
//   - mean: the predictor of order zero adds it.
func predictFixed(samples []int32, order int, mean int32) {
	c, b, a := samples[0], samples[1], samples[2]
	block := samples[shortenFixed3:]
	for i, v := range block {
		switch order {
		case 0:
			v += mean
		case 1:
			v += a
		case 2:
			v += 2*a - b
		default:
			v += 3*(a-b) + c
		}
		c, b, a = b, a, v
		block[i] = v
	}
}

// output makes a frame from the blocks.
func (d *shorten) output() {
	f := d.NewFrame(d.block)
	for i := range d.channels {
		block := d.channels[i].samples[d.history:][:d.block]
		if d.format == shortenU8 {
			for j, v := range block {
				f.Data[i][j] = uint8(min(max(v, 0), math.MaxUint8))
			}
			continue
		}
		dst := avutil.View[int16](f.Data[i])
		for j, v := range block {
			dst[j] = int16(min(max(v, math.MinInt16), math.MaxInt16))
			if d.isSwapped {
				dst[j] = int16(bits.ReverseBytes16(uint16(dst[j])))
			}
		}
	}
}
