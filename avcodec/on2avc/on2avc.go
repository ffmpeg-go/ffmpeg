// On2 Audio for Video Codec decoder
//
// Copyright (c) 2013 Konstantin Shishkov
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

// Ported to Go from libavcodec/on2avc.c in FFmpeg 9.1.

// Package on2avc contains the decoder for On2 AVC, the audio format in the files of the VP7 video codec.
//
// The format is similar to AAC, but it has other codes, other windows, and three types of frames with a wavelet transform.
package on2avc

import (
	_ "embed"
	"encoding/binary"
	"math"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	mostChannels = 2
	frameSize    = 1024 // The number of samples in a frame.
	halfSize     = frameSize / 2
	shortSize    = frameSize / 8 // The number of coefficients in a short transform.
	shortHalf    = shortSize / 2
	flatSize     = (frameSize - shortSize) / 2 // The number of samples between a short window and the end of a long transform.
	mostBands    = 112
	mostWindows  = 8
	scaleBits    = 7
	scaleOffset  = 60 // The table of codes contains the changes of the volume plus this number.
	vlcBits      = 9
	firstPairs   = 9     // The first codebook with two coefficients in a code. The codebooks before it have four.
	escapeBook   = 15    // The codebook with codes for large coefficients.
	escapeValue  = 16    // The value that shows that a large coefficient follows.
	tagSingle    = 0x500 // The code in the file for streams that have one frame in each packet.
)

// window is the type of a frame.
type window int

const (
	windowLong window = iota
	windowLongStop
	windowLongStart
	windowShort        // There are 8 short transforms.
	windowWavelet      // There is a wavelet transform.
	windowWaveletFirst // The first half has a wavelet transform.
	windowWaveletLast  // The second half has a wavelet transform.
	windowFlat         // This is a long transform with short windows at both ends.
	windowTypes
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "on2avc", LongName: "On2 Audio for Video Codec", New: newDecoder})
}

// These tables contain the first coefficient of each band for all types of frames.
var (
	bands40 = [windowTypes][]int{
		longBands, longBands, longBands, shortBands, waveletBands40, waveletFirstBands40, waveletLastBands40, longBands,
	}
	bands44 = [windowTypes][]int{
		longBands, longBands, longBands, shortBands, waveletBands44, waveletFirstBands44, waveletLastBands44, longBands,
	}
)

//go:embed tables.bin
var tableData []byte

// tables contains the tables that all decoders use.
type tables struct {
	longWindows [2][frameSize]float32 // The first window is for stereo streams with 32000 Hz or more.
	shortWindow [shortSize]float32
	books       [escapeBook + 1]*bitio.VLC // The codes for the coefficients. There is no codebook 0.
	scaleCodes  *bitio.VLC
	scales      [1 << scaleBits]float32
	powers      [256]float32 // The numbers from -128 to 127 to the power of 1.5, with their sign.
}

// newTables makes the tables. Only the first call does this.
var newTables = sync.OnceValue(func() *tables {
	t := &tables{scaleCodes: bitio.MustVLC(vlcBits, bitio.CodesFromLengths(scaleLengths, scaleSymbols))}
	data := tableData
	for _, list := range [][]float32{t.longWindows[0][:], t.longWindows[1][:], t.shortWindow[:]} {
		for i := range list {
			list[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
		}
		data = data[4*len(list):]
	}
	for i, count := range [...]int{41, 41, 313, 313, 1201, 1201, 3281, 3281, 121, 121, 225, 441, 625, 729, 1089} {
		lengths, symbols := make([]int8, count), make([]uint16, count)
		for j := range count {
			lengths[j], symbols[j] = int8(data[3*j]), binary.LittleEndian.Uint16(data[3*j+1:])
		}
		t.books[i+1] = bitio.MustVLC(vlcBits, bitio.CodesFromLengths(lengths, symbols))
		data = data[3*count:]
	}
	for i := range t.scales {
		// The small number prevents results that are exactly between two values.
		if v := libm.Exp10(float64(i) * 0.1); i < 20 {
			t.scales[i] = float32(math.Ceil(float64(v*16)-0.01) / 32)
		} else {
			t.scales[i] = float32(math.Ceil(float64(v*0.5) - 0.01))
		}
	}
	for i := range t.powers {
		t.powers[i] = power(i - len(t.powers)/2)
	}
	return t
})

// power returns a number to the power of 1.5, with the sign of the number.
//
// Parameters:
//   - v: the number.
func power(v int) float32 { return float32(v) * float32(math.Sqrt(float64(float32(max(v, -v))))) }

// channel is the state of one channel.
type channel struct {
	coefficients [frameSize]float32
	last         [halfSize]float32 // The samples that the next frame needs.
}

// decoder decodes the packets of a stream.
type decoder struct {
	audiodec.Base
	*tables
	bandLists  *[windowTypes][]int
	longWindow []float32
	transforms struct{ long, half, short *tx.Transform[float32] }

	window, lastWindow window
	bands              []int             // The first coefficient of each band, and the number of coefficients.
	windows            int               // The number of transforms in a frame.
	hasScales          [mostWindows]bool // The transform has its own volumes. The others use the volumes of the transform before.
	isJoint            [mostBands]bool   // The band contains the sum and the difference of the channels.
	bandBooks          [mostBands]uint8
	bandScales         [mostBands]float32
	channels           [mostChannels]channel
	output             [frameSize]float32 // The output of the transforms.
	overlap            [shortSize]float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	const highRate, wideRate = 40000, 32000
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), tables: newTables(), bandLists: &bands40}
	channels := d.Channels()
	if channels < 1 || channels > mostChannels {
		return nil, audiodec.ErrChannels
	}
	d.Stream.Layout = avutil.DefaultLayout(channels)
	if stream.SampleRate > highRate {
		d.bandLists = &bands44
	}
	d.longWindow = d.longWindows[0][:]
	if stream.SampleRate < wideRate || channels == 1 {
		d.longWindow = d.longWindows[1][:]
	}
	for _, t := range []struct {
		transform **tx.Transform[float32]
		size      int
	}{{&d.transforms.long, frameSize}, {&d.transforms.half, halfSize}, {&d.transforms.short, shortSize}} {
		var err error
		if *t.transform, err = tx.New[float32](tx.MDCT, t.size, true, 1/float64(t.size*32768), 0); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decode))
}

// decode decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decode(data []byte) error {
	const headerSize = 2
	if d.Stream.Tag == tagSingle {
		return d.decodeFrame(data, audiodec.Planes[float32](d.NewFrame(frameSize)), 0)
	}
	var frames [][]byte
	for len(data) > headerSize {
		size := int(binary.LittleEndian.Uint16(data))
		if data = data[headerSize:]; size == 0 || size > len(data) {
			return audiodec.ErrPacket
		}
		frames = append(frames, data[:size])
		data = data[size:]
	}
	if len(frames) == 0 {
		return audiodec.ErrPacket
	}
	planes := audiodec.Planes[float32](d.NewFrame(frameSize * len(frames)))
	for i, frame := range frames {
		if err := d.decodeFrame(frame, planes, i*frameSize); err != nil {
			return err
		}
	}
	return nil
}

// decodeFrame decodes a frame.
//
// Parameters:
//   - data: the frame.
//   - planes: the samples of each channel.
//   - start: the position of the first sample.
func (d *decoder) decodeFrame(data []byte, planes [][]float32, start int) error {
	r := bitio.NewReader(data)
	if r.Flag() { // This bit is for an extension of the format.
		d.Discard()
		return audiodec.ErrPacket
	}
	d.readWindow(&r)
	isJoint := d.readJoint(&r)
	for c := range planes {
		if !d.readChannel(&r, &d.channels[c].coefficients) {
			d.Discard()
			return audiodec.ErrPacket
		}
	}
	if isJoint && len(planes) == mostChannels {
		d.separate(d.channels[0].coefficients[:], d.channels[1].coefficients[:])
	}
	for c := range planes {
		d.synthesize(&d.channels[c], planes[c][start:][:frameSize])
	}
	return nil
}

// readWindow reads the type of a frame.
//
// Parameters:
//   - r: the bits.
func (d *decoder) readWindow(r *bitio.Reader) {
	d.lastWindow, d.window = d.window, window(r.Bits(3))
	d.bands, d.windows = d.bandLists[d.window], 1
	if d.window == windowShort {
		d.windows = mostWindows
	}
	d.hasScales[0] = true
	for i := 1; i < d.windows; i++ {
		d.hasScales[i] = !r.Flag()
	}
}

// readJoint reads which bands contain the sum and the difference of the channels. It returns false if there are no such bands.
//
// Parameters:
//   - r: the bits.
func (d *decoder) readJoint(r *bitio.Reader) bool {
	if !r.Flag() {
		return false
	}
	count := len(d.bands) - 1
	for w := range d.windows {
		start := w * count
		if !d.hasScales[w] {
			copy(d.isJoint[start:][:count], d.isJoint[start-count:])
			continue
		}
		for i := range count {
			d.isJoint[start+i] = r.Flag()
		}
	}
	return true
}

// readBooks reads the index of the codebook for each band. It returns false if the data has an error.
//
// Parameters:
//   - r: the bits.
func (d *decoder) readBooks(r *bitio.Reader) bool {
	bits := 5
	if d.window == windowShort {
		bits = 3
	}
	books := d.bandBooks[:(len(d.bands)-1)*d.windows]
	for len(books) > 0 {
		book, count := uint8(r.Bits(4)), 1
		for {
			n := int(r.Bits(bits))
			if count += n; count > len(books) {
				return false
			}
			if n != 1<<bits-1 {
				break
			}
		}
		for i := range count {
			books[i] = book
		}
		books = books[count:]
	}
	return true
}

// readScales reads the volume of each band. It returns false if the data has an error.
//
// Parameters:
//   - r: the bits.
func (d *decoder) readScales(r *bitio.Reader) bool {
	count := len(d.bands) - 1
	scale, isFirst := 0, true
	for w := range d.windows {
		start := w * count
		if !d.hasScales[w] {
			copy(d.bandScales[start:][:count], d.bandScales[start-count:])
			continue
		}
		end := w + 1 // The end of the windows that use these volumes.
		for end < d.windows && !d.hasScales[end] {
			end++
		}
		for i := range count {
			isSilent := true
			for j := w; j < end && isSilent; j++ {
				isSilent = d.bandBooks[j*count+i] == 0
			}
			if isSilent {
				d.bandScales[start+i] = 0
				continue
			}
			if isFirst {
				scale, isFirst = int(r.Bits(scaleBits)), false
			} else {
				scale += int(r.VLC(d.scaleCodes)) - scaleOffset
			}
			if scale < 0 || scale >= len(d.scales) {
				return false
			}
			d.bandScales[start+i] = d.scales[scale]
		}
	}
	return true
}

// readChannel reads the coefficients of a channel. It returns false if the data has an error.
//
// Parameters:
//   - r: the bits.
//   - coefficients: the function writes the coefficients here.
func (d *decoder) readChannel(r *bitio.Reader, coefficients *[frameSize]float32) bool {
	if !d.readBooks(r) || !d.readScales(r) {
		return false
	}
	clear(coefficients[:])
	dst, count := coefficients[:], len(d.bands)-1
	for w := range d.windows {
		for i := range count {
			size := d.bands[i+1] - d.bands[i]
			book, scale := d.bandBooks[w*count+i], d.bandScales[w*count+i]
			switch {
			case book == 0:
			case book < firstPairs:
				d.readQuads(r, dst[:size], d.books[book], scale)
			default:
				d.readPairs(r, dst[:size], d.books[book], scale, book == escapeBook)
			}
			dst = dst[size:]
		}
	}
	return true
}

// readQuads reads the coefficients of a band. There is one code for four coefficients.
//
// Parameters:
//   - r: the bits.
//   - dst: the function writes the coefficients here.
//   - book: the codes.
//   - scale: the volume.
func (d *decoder) readQuads(r *bitio.Reader, dst []float32, book *bitio.VLC, scale float32) {
	middle := len(d.powers) / 2
	for ; len(dst) >= 4; dst = dst[4:] {
		code := r.VLC(book)
		for i := range 4 {
			dst[i] = d.powers[middle+int(int16(code<<(4*i))>>12)] * scale
		}
	}
}

// readPairs reads the coefficients of a band. There is one code for two coefficients.
//
// Parameters:
//   - hasEscape: the codebook has codes for large coefficients.
//   - others: refer to [decoder.readQuads].
func (d *decoder) readPairs(r *bitio.Reader, dst []float32, book *bitio.VLC, scale float32, hasEscape bool) {
	middle := len(d.powers) / 2
	for ; len(dst) >= 2; dst = dst[2:] {
		code := r.VLC(book)
		for i, v := range [2]int8{int8(code >> 8), int8(code)} {
			p := d.powers[middle+int(v)]
			if hasEscape && (v <= -escapeValue || v >= escapeValue) {
				large := readLarge(r)
				if v < 0 {
					large = -large
				}
				p = power(large)
			}
			dst[i] = p * scale
		}
	}
}

// readLarge reads a coefficient that is too large for the codebook.
//
// Parameters:
//   - r: the bits.
func readLarge(r *bitio.Reader) int {
	const fewest, most = 4, 30
	n := fewest
	for r.Flag() {
		if n++; n > most {
			n = most
			break
		}
	}
	return 1<<n + int(r.Bits(n))
}

// separate calculates the left channel and the right channel from the sum and the difference.
//
// Parameters:
//   - left, right: the coefficients of the channels.
func (d *decoder) separate(left, right []float32) {
	for i := range d.windows * (len(d.bands) - 1) {
		b := i % (len(d.bands) - 1)
		size := d.bands[b+1] - d.bands[b]
		if d.isJoint[i] {
			audiodsp.Butterfly.Best(left[:size], right[:size])
		}
		left, right = left[size:], right[size:]
	}
}

// transform changes the coefficients into samples, which are in the output of the decoder.
//
// The wavelet transforms are not complete: FFmpeg calculates them, but does not use the result. It uses the samples that are in
// the buffer from the transform before. The output here is the same as the output from FFmpeg.
//
// Parameters:
//   - src: the coefficients.
func (d *decoder) transform(src *[frameSize]float32) {
	out := &d.output
	switch d.window {
	case windowShort:
		for i := 0; i < frameSize; i += shortSize {
			d.transforms.short.Real(out[i:][:shortSize], src[i:][:shortSize], 1)
		}
	case windowWavelet:
	case windowWaveletFirst:
		d.transforms.half.Real(out[halfSize:], src[halfSize:], 1)
		slices.Reverse(out[halfSize:])
	case windowWaveletLast:
		d.transforms.half.Real(out[:halfSize], src[:halfSize], 1)
		slices.Reverse(out[:halfSize])
	default:
		d.transforms.long.Real(out[:], src[:], 1)
	}
}

// synthesize calculates the samples of a channel.
//
// Parameters:
//   - c: the channel.
//   - dst: the function writes the samples here.
func (d *decoder) synthesize(c *channel, dst []float32) {
	d.transform(&c.coefficients)
	out, last := d.output[:], c.last[:]
	// join writes the samples in which two short windows overlap.
	join := func(dst, last, next []float32) {
		audiodsp.Overlap.Best(dst[:shortSize], last[:shortHalf], next[:shortHalf], d.shortWindow[:])
	}

	isLongBefore := d.lastWindow == windowLong || d.lastWindow == windowLongStop
	if isLongBefore && (d.window == windowLong || d.window == windowLongStart) {
		audiodsp.Overlap.Best(dst, last, out[:halfSize], d.longWindow)
	} else {
		copy(dst, last[:flatSize])
		join(dst[flatSize:], last[flatSize:], out)
		if d.window == windowShort {
			for i := 1; i < 4; i++ {
				join(dst[flatSize+i*shortSize:], out[i*shortSize-shortHalf:], out[i*shortSize:])
			}
			join(d.overlap[:], out[4*shortSize-shortHalf:], out[4*shortSize:])
			copy(dst[flatSize+4*shortSize:], d.overlap[:shortHalf])
		} else {
			copy(dst[flatSize+shortSize:], out[shortHalf:halfSize])
		}
	}

	switch d.window {
	case windowShort:
		copy(last, d.overlap[shortHalf:])
		for i := 5; i < mostWindows; i++ {
			join(last[i*shortSize-flatSize-shortSize:], out[i*shortSize-shortHalf:], out[i*shortSize:])
		}
		copy(last[flatSize:], out[frameSize-shortHalf:])
	case windowLong, windowLongStop:
		copy(last, out[halfSize:])
	default:
		copy(last, out[halfSize:][:flatSize])
		copy(last[flatSize:], out[frameSize-shortHalf:])
	}
}
