// Bink Audio decoder
// Copyright (c) 2007-2011 Peter Ross (pross@xvid.org)
// Copyright (c) 2009 Daniel Verkamp (daniel@drv.nu)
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

// Ported to Go from libavcodec/binkaudio.c in FFmpeg 9.1.

// Package binkaudio decodes Bink Audio, the sound of Bink video files. The codec quantizes the coefficients of a cosine transform
// or of a Fourier transform. The Fourier version transforms the samples of the two channels as one signal.
package binkaudio

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	cosineChannels = 6                                 // The maximum number of channels for the cosine version.
	maxOverlap     = 256                               // The maximum number of samples that two frames have in common.
	maxBands       = len(audiodsp.CriticalFrequencies) // The maximum number of bands.
	sizeField      = 4                                 // The number of bytes before the bits of a packet.
)

// runLengths contains the number of groups of 8 coefficients that have the same width, for each code.
var runLengths = [16]int{2, 3, 4, 5, 6, 8, 9, 10, 11, 12, 13, 14, 15, 16, 32, 64}

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "binkaudio_rdft", LongName: "Bink Audio (RDFT)", New: factory(false)},
		audiodec.Codec{Name: "binkaudio_dct", LongName: "Bink Audio (DCT)", New: factory(true)},
	)
}

// decoder decodes the two versions of Bink Audio.
type decoder struct {
	audiodec.Base
	cosine       bool // The transform is a cosine transform.
	isB          bool // The file has the version 'b'. The first coefficients are floating-point numbers of the usual type.
	isTwo        bool // The file has the version 2. The signs come after the coefficients of a run.
	signals      int  // The number of signals: the number of channels, or one for the Fourier version.
	length       int  // The number of samples of a signal in a frame.
	overlap      int  // The number of samples that two frames have in common.
	started      bool // There is a frame before the present one.
	root         float32
	factors      [96]float32       // The quantization factor for each code.
	bands        [maxBands + 1]int // The end of each band.
	bandCount    int
	transform    *tx.Transform[float32]
	coefficients []float32
	outputs      [][]float32
	previous     [cosineChannels][maxOverlap]float32
}

// factory returns the function that makes a decoder.
//
// Parameters:
//   - cosine: true for the cosine version.
func factory(cosine bool) func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		return newDecoder(stream, cosine)
	}
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - cosine: true for the cosine version.
func newDecoder(stream *avcodec.Parameters, cosine bool) (*decoder, error) {
	channels, rate, format, limit := stream.Layout.Channels, stream.SampleRate, avutil.SampleFloatPlanar, cosineChannels
	if !cosine {
		format, limit = avutil.SampleFloat, 2
	}
	if channels < 1 || channels > limit {
		return nil, audiodec.ErrChannels
	}
	if rate <= 0 || rate > math.MaxInt32/channels {
		return nil, audiodec.ErrHeader
	}
	d := &decoder{Base: audiodec.NewBase(stream, format), cosine: cosine, signals: channels}
	d.Stream.Layout = avutil.DefaultLayout(channels)
	header := stream.Extradata
	d.isB = len(header) >= 4 && header[3] == 'b'
	d.isTwo = len(header) >= 1 && header[0] == '2'
	switch {
	case rate < 22050:
		d.length = 512
	case rate < 44100:
		d.length = 1024
	default:
		d.length = 2048
	}
	if !cosine {
		d.signals = 1
		rate *= channels
		if !d.isB {
			d.length *= channels
		}
	}
	d.overlap = d.length / 16
	d.setScale()
	d.setBands((rate + 1) / 2)
	return d, d.setMemory()
}

// setScale calculates the quantization factors.
func (d *decoder) setScale() {
	numerator := 2.0
	if d.cosine {
		numerator = float64(d.length)
	}
	d.root = float32(numerator / (math.Sqrt(float64(d.length)) * 32768))
	for i := range d.factors {
		d.factors[i] = libm.Exp32(float32(i)*0.15289164787221953823) * d.root
	}
}

// setBands calculates the ends of the bands.
//
// Parameters:
//   - limit: the highest frequency of the signal, in Hz.
func (d *decoder) setBands(limit int) {
	d.bands[0] = 2
	for _, frequency := range audiodsp.CriticalFrequencies[:maxBands-1] {
		if limit <= frequency {
			break
		}
		d.bandCount++
		d.bands[d.bandCount] = frequency * d.length / limit &^ 1
	}
	d.bandCount++
	d.bands[d.bandCount] = d.length
}

// setMemory makes the transform and the memory for the signals.
func (d *decoder) setMemory() (err error) {
	if d.cosine {
		d.transform, err = tx.New[float32](tx.DCT, d.length/2, true, 1/float64(d.length), 0)
	} else {
		d.transform, err = tx.New[float32](tx.RDFT, d.length, true, 0.5, 0)
	}
	d.coefficients = make([]float32, d.length+2)
	for range d.signals {
		d.outputs = append(d.outputs, make([]float32, d.length))
	}
	return err
}

// Flush implements [avcodec.Decoder].
func (d *decoder) Flush() { d.started = false }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	if len(packet.Data) < sizeField {
		return audiodec.ErrPacket
	}
	r := bitio.NewLittleReader(packet.Data[sizeField:])
	pts := packet.PTS
	for {
		complete, err := d.frame(&r)
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		d.output()
		if err := d.Send(emit, pts, packet.Duration); err != nil {
			return err
		}
		if r.Left() == 0 {
			return nil
		}
		pts = avutil.NoTimestamp
	}
}

// frame decodes a frame. It returns false if the packet does not contain all channels.
//
// Parameters:
//   - r: the packet.
func (d *decoder) frame(r *bitio.LittleReader) (complete bool, err error) {
	for first := 0; first < d.signals; first += 2 {
		if first > 0 && r.Left() == 0 {
			return false, nil
		}
		if err := d.pair(r, d.outputs[first:min(first+2, d.signals)], d.previous[first:]); err != nil {
			return false, err
		}
		r.Skip(-r.Position() & 31)
	}
	return true, nil
}

// output copies the signals to a frame. The end of each signal is only for the next frame.
func (d *decoder) output() {
	size := d.length - d.overlap
	if d.cosine {
		for i, out := range audiodec.Planes[float32](d.NewFrame(size)) {
			copy(out, d.outputs[i])
		}
	} else {
		copy(avutil.View[float32](d.NewFrame(size / d.Channels()).Data[0]), d.outputs[0])
	}
}

// pair decodes one or two signals.
//
// Parameters:
//   - r: the packet.
//   - outputs: the output for each signal.
//   - previous: the end of the last frame for each signal.
func (d *decoder) pair(r *bitio.LittleReader, outputs [][]float32, previous [][maxOverlap]float32) error {
	if d.cosine {
		r.Skip(2)
	}
	for _, out := range outputs {
		if err := d.readCoefficients(r, d.coefficients); err != nil {
			return err
		}
		c := d.coefficients
		if d.cosine {
			c[0] *= 2
		} else {
			for i := 3; i < d.length; i += 2 {
				c[i] = -c[i]
			}
			c[d.length], c[d.length+1], c[1] = c[1], 0, 0
		}
		d.transform.Real(out, c, 1)
	}
	count := float32(d.overlap * len(outputs))
	for i, out := range outputs {
		old := previous[i][:d.overlap]
		if d.started {
			for j, v := range old {
				weight := float32(i + j*len(outputs))
				out[j] = (float32(v*(count-weight)) + float32(out[j]*weight)) / count
			}
		}
		copy(old, out[d.length-d.overlap:])
	}
	d.started = true
	return nil
}

// firstCoefficient reads one of the first two coefficients.
//
// Parameters:
//   - r: the packet.
func (d *decoder) firstCoefficient(r *bitio.LittleReader) float32 {
	if d.isB {
		return math.Float32frombits(r.Bits(32)) * d.root
	}
	exponent := int(r.Bits(5)) - 23
	v := float32(math.Ldexp(float64(r.Bits(23)), exponent))
	if r.Flag() {
		v = -v
	}
	return v * d.root
}

// readCoefficients reads the coefficients of a signal. They come in runs whose numbers have the same width.
//
// Parameters:
//   - r: the packet.
//   - c: the output.
func (d *decoder) readCoefficients(r *bitio.LittleReader, c []float32) error {
	firstBits, codeBits := 58, 8
	if d.isB {
		firstBits = 64
	}
	if d.isTwo {
		codeBits = 7
	}
	if r.Left() < firstBits {
		return audiodec.ErrPacket
	}
	c[0], c[1] = d.firstCoefficient(r), d.firstCoefficient(r)
	if r.Left() < d.bandCount*codeBits {
		return audiodec.ErrPacket
	}
	var factors [maxBands]float32
	for i := range d.bandCount {
		factors[i] = d.factors[min(int(r.Bits(codeBits)), len(d.factors)-1)]
	}
	band, factor := 0, factors[0]
	for i := 2; i < d.length; {
		run := c[i:min(i+d.runLength(r), d.length)]
		width := int(r.Bits(4))
		if width == 0 {
			clear(run)
			i += len(run)
			for ; d.bands[band] < i; band++ {
				factor = factors[band]
			}
			continue
		}
		if d.isTwo {
			for j := range run {
				run[j] = float32(r.Bits(width))
			}
		}
		for len(run) > 0 {
			if d.bands[band] == i {
				factor = factors[band]
				band++
			}
			part := run
			if end := d.bands[band]; end > i {
				part = run[:min(end-i, len(run))]
			}
			if d.isTwo {
				scaleCoefficients(r, part, factor)
			} else {
				readRun(r, part, width, factor)
			}
			run = run[len(part):]
			i += len(part)
		}
	}
	return nil
}

// scaleCoefficients applies the factor and the signs. Only the coefficients that are not zero have a sign bit.
//
// Parameters:
//   - r: the packet.
//   - c: the coefficients.
//   - factor: the quantization factor.
func scaleCoefficients(r *bitio.LittleReader, c []float32, factor float32) {
	for i, v := range c {
		if v != 0 {
			if v *= factor; r.Flag() {
				v = -v
			}
			c[i] = v
		}
	}
}

// readRun reads coefficients. A sign bit follows each coefficient that is not zero.
//
// Parameters:
//   - r: the packet.
//   - c: the output.
//   - width: the number of bits in a coefficient, from 1 to 15.
//   - factor: the quantization factor.
func readRun(r *bitio.LittleReader, c []float32, width int, factor float32) {
	mask := uint32(1)<<width - 1
	for i := range c {
		code := r.Peek(16)
		size := code & mask
		hasSign := (size + mask) >> width // This is 1 if the coefficient is not zero. A condition here is slower.
		r.Skip(width + int(hasSign))
		sign := code >> width & hasSign << 31
		c[i] = math.Float32frombits(math.Float32bits(float32(size)*factor) | sign)
	}
}

// runLength reads the number of coefficients in a run.
//
// Parameters:
//   - r: the packet.
func (d *decoder) runLength(r *bitio.LittleReader) int {
	switch {
	case d.isB:
		return 16
	case r.Flag():
		return 8 * runLengths[r.Bits(4)]
	}
	return 8
}
