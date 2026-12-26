// TwinVQ decoder
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavcodec/twinvq.c, libavcodec/twinvq.h and libavcodec/twinvqdec.c in FFmpeg 9.1.

// Package twinvq contains the decoders for TwinVQ (VQF files) and Voxware MetaSound.
//
// A frame has one, some or many transforms. The coefficients of all transforms are together in one list, which is divided into
// short vectors. Each vector is the sum of the vectors from two codebooks. Three functions of the frequency then multiply the
// coefficients: a volume, an envelope from a codebook, and an envelope from linear prediction. A frame with one transform also
// has peaks with equal distances for the tone of a voice.
package twinvq

import (
	_ "embed"
	"math"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	mostChannels  = 2
	mostParts     = 16   // The largest number of transforms in a frame.
	mostOrder     = 20   // The largest number of line spectral frequencies.
	mostSize      = 2048 // The largest number of samples in a frame.
	mostFrames    = 2    // The largest number of frames in a packet.
	mostBands     = 40   // The largest number of values in an envelope.
	mostVectors   = 512  // The largest number of vectors in a frame.
	mostShape     = 60   // The largest number of coefficients in the peaks of a channel.
	bookSize      = 64   // The number of vectors in a codebook.
	pairBits      = 14   // The number of bits for a vector from two codebooks. Some vectors have fewer bits.
	windowBits    = 4
	windows       = 9
	volumeBits    = 8
	partGainBits  = 5
	volumeCurve   = 100 // The curve of the logarithmic scale for the volume.
	peakCurve     = 200 // The curve of the logarithmic scale for the volume of the peaks.
	pairScale     = 10000
	silentPackets = 2 // The decoder does not return the sound of the first packets.
)

// kind is the kind of a frame.
type kind int

const (
	short  kind = iota // There are many short transforms.
	medium             // There are 2 or 4 transforms.
	long               // There is one transform.
	peaks              // This is not a kind of a frame, but the peaks of a long frame. They also have vectors.
)

// These tables give the kind of the frame, and the kind of the window at its start, for each type of window.
var (
	windowFrames = [windows]kind{long, long, short, long, medium, long, long, medium, medium}
	windowStarts = [windows]kind{long, long, short, short, short, medium, long, medium, medium}
)

// frameMode contains the parameters for one kind of frame.
type frameMode struct {
	parts         int      // The number of transforms.
	widths        []uint16 // The number of coefficients for each value of the envelope.
	envelopeParts int      // The number of vectors for an envelope.
	envelopeBits  int      // The number of bits for each of these vectors.
	envelopes     int      // The position of the codebook for the envelopes.
	vectorSize    int      // The number of coefficients in a vector of the two codebooks.
	vectors       [2]int   // The positions of the two codebooks.
}

// mode contains the parameters for a sample rate and a bit rate.
type mode struct {
	channels   int
	kilohertz  int
	rate       int // The number of kilobits per second for each channel.
	size       int // The number of samples in a frame.
	order      int // The number of line spectral frequencies.
	pairBits   [3]int
	pairParts  int // The number of parts of the second vector of the line spectral frequencies.
	pairs      int // The position of the codebooks for the line spectral frequencies.
	periodBits int
	gainBits   int
	shapeBits  int
	shapeSize  int // The number of coefficients in the peaks.
	shapes     int // The position of the codebook for the peaks.
	peakWidth  int // The factor to calculate the width of a peak.
	frames     [3]frameMode
}

//go:embed codebooks.bin
var codebookData string

// codebooks returns the contents of all codebooks. The first call reads them.
var codebooks = sync.OnceValue(func() []int16 {
	list := make([]int16, len(codebookData)/2)
	for i := range list {
		list[i] = int16(codebookData[2*i]) | int16(codebookData[2*i+1])<<8
	}
	return list
})

// frame contains the parameters of a frame.
type frame struct {
	window      int
	kind        kind
	vectors     [2 * mostVectors]uint8
	peakVectors [2 * mostShape]uint8
	volumes     [mostChannels]uint8
	gains       [mostChannels][mostParts]uint8
	envelopes   [mostChannels][mostParts][4]uint8
	hasLast     [mostChannels][mostParts]bool // The envelope depends on the last envelope.
	pairWeights [mostChannels]int
	pairs       [mostChannels]int
	pairChanges [mostChannels][4]int
	periods     [mostChannels]int
	peakVolumes [mostChannels]int
}

// layout tells how the coefficients are divided into vectors.
type layout struct {
	count      int       // The number of vectors.
	bits       [2][2]int // The number of bits for the two codebooks, for the first vectors and for the other vectors.
	changeBits int       // The number of the first vectors.
	sizes      [2]int    // The number of coefficients in a vector, for the first vectors and for the other vectors.
	changeSize int
	positions  []int16 // The position of each coefficient in the spectrum.
}

// source reads bits. The two codecs have different orders of the bits.
type source interface {
	Bits(n int) uint32
	Flag() bool
	Skip(n int)
}

// variant contains the differences between the two codecs.
type variant interface {
	// mostPeakVolume returns the largest volume of the peaks.
	//
	// Parameters:
	//   - channels: the number of channels.
	mostPeakVolume(channels int) float32

	// extraBits returns the number of bits after the type of the window. Frames of the kind short do not have these bits.
	//
	// Parameters:
	//   - m: the mode.
	extraBits(m *mode) int

	// read reads the parameters of all frames in a packet.
	//
	// Parameters:
	//   - d: the decoder.
	//   - data: the packet.
	read(d *decoder, data []byte) error

	// envelope calculates a value of an envelope.
	//
	// Parameters:
	//   - v: the value from the codebook.
	//   - last: the value of the last envelope.
	//   - weight: the weight of the last value.
	//   - isMono: the stream has one channel.
	//   - hasLast: the envelope depends on the last value.
	envelope(v int16, last, weight float32, isMono, hasLast bool) (value, next float32)

	// peaks calculates the width and the volume of the peaks, and a function that returns the position of a peak.
	//
	// Parameters:
	//   - d: the decoder.
	//   - period: the code for the distance between the peaks.
	//   - volume: the code for the volume.
	peaks(d *decoder, period, volume int) (width int, factor float32, position func(i int) int)
}

// decoder decodes the packets of a stream.
type decoder struct {
	audiodec.Base
	codec       variant
	mode        *mode
	books       []int16
	frames      []frame // The frames of a packet.
	layouts     [4]layout
	transforms  [3]*tx.Transform[float32]
	windows     [3][]float32
	cosines     [3][]float32
	peakVolumes []float32
	packets     int // The number of packets, but not more than silentPackets.

	lastPairs     [mostChannels][mostOrder]float32
	lastEnvelopes [3][mostChannels][mostBands]float32
	spectrum      []float32
	current       []float32 // The output of the transforms.
	last          []float32 // The output of the transforms of the last frame.
	position      int       // The number of samples of a frame that are complete.
	envelope      [mostSize]float32
	block         [mostSize]float32
	shapes        [mostChannels * mostShape]float32
	pairs         [mostOrder]float32
}

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "twinvq", LongName: "VQF TwinVQ", New: newTwinVQ, ChannelsFromData: true},
		audiodec.Codec{Name: "metasound", LongName: "Voxware MetaSound", New: newMetaSound, ChannelsFromData: true},
	)
}

// findMode returns the mode for a stream. It returns nil if there is no such mode.
//
// Parameters:
//   - list: the modes.
//   - channels: the number of channels.
//   - kilohertz: the sample rate.
//   - rate: the number of kilobits per second for each channel.
func findMode(list []mode, channels, kilohertz, rate int) *mode {
	i := slices.IndexFunc(list, func(m mode) bool {
		return (m.channels == 0 || m.channels == channels) && m.kilohertz == kilohertz && m.rate == rate
	})
	if i < 0 {
		return nil
	}
	return &list[i]
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - v: the codec.
//   - m: the mode.
//   - before: the number of bits that a packet has before the first frame.
//   - most: the largest number of frames in a packet.
func newDecoder(stream avcodec.Parameters, v variant, m *mode, before, most int) (*decoder, error) {
	bitsInFrame := int(stream.BitRate)*m.size/stream.SampleRate + before
	if stream.BlockAlign == 0 {
		stream.BlockAlign = (bitsInFrame + 7) >> 3
	}
	count := stream.BlockAlign * 8 / bitsInFrame
	if count <= 0 || count > most {
		return nil, audiodec.ErrHeader
	}
	d := &decoder{Base: audiodec.NewBase(&stream, avutil.SampleFloatPlanar), codec: v, mode: m, books: codebooks()}
	channels := d.Channels()
	d.frames = make([]frame, count)
	d.spectrum = make([]float32, 2*m.size*channels)
	d.current = make([]float32, 2*m.size*channels)
	d.last = make([]float32, 2*m.size*channels)
	norm := float32(2)
	if channels == 2 {
		norm = 1
	}
	for i := range m.frames {
		size := m.size / m.frames[i].parts
		factor := float32(-math.Sqrt(float64(norm/float32(size))) / (1 << 15))
		var err error
		if d.transforms[i], err = tx.New[float32](tx.MDCT, size, true, float64(factor), 0); err != nil {
			return nil, err
		}
		d.cosines[i] = cosines(size)
		if kind(i) == short {
			size /= 2
		}
		d.windows[i] = make([]float32, size)
		audiodsp.SineWindow(d.windows[i])
	}
	d.peakVolumes = newVolumes(v.mostPeakVolume(channels), peakCurve, 1.0/(1<<13), 1<<m.gainBits)
	d.newLayouts(v.extraBits(m))
	// FFmpeg sets only the first three values.
	copy(d.lastEnvelopes[0][0][:], []float32{0.1, 0.1, 0.1})
	return d, nil
}

// cosines returns the cosines of the frequencies in the first half of a transform. The second half of the table contains the same
// values in the opposite order.
//
// Parameters:
//   - size: the number of coefficients in the transform.
func cosines(size int) []float32 {
	list := make([]float32, size)
	step := 2 * math.Pi / float64(4*size)
	for i := range size/2 + 1 {
		list[i] = float32(libm.Cos(float64(2*i+1) * step))
	}
	for i := 1; i < size/2; i++ {
		list[size-i] = list[i]
	}
	return list
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decode)
}

// decode decodes a block.
//
// Parameters: refer to [audiodec.FrameFunc].
func (d *decoder) decode(data []byte) (used int, err error) {
	size := d.Stream.BlockAlign
	if len(data) < size {
		return 0, audiodec.ErrPacket
	}
	if err := d.codec.read(d, data); err != nil {
		return 0, err
	}
	var planes [][]float32
	isSilent := d.packets < silentPackets
	if !isSilent {
		planes = audiodec.Planes[float32](d.NewFrame(d.mode.size * len(d.frames)))
	}
	for i := range d.frames {
		f := &d.frames[i]
		d.decodeSpectrum(f)
		last := d.last[d.position:]
		for c := range d.Channels() {
			start := 2 * c * d.mode.size
			d.synthesize(f, d.spectrum[c*d.mode.size:], last[start:], d.current[start:])
		}
		if !isSilent {
			d.write(planes, i, last)
		}
		d.current, d.last = d.last, d.current
	}
	if isSilent {
		d.packets++
		return len(data), nil
	}
	if len(data) == size+1 { // Some VQF files have one more byte.
		size++
	}
	return size, nil
}

// write writes the samples of a frame.
//
// Parameters:
//   - planes: the output.
//   - index: the index of the frame in the packet.
//   - last: the samples of the last frame that are not in the output.
func (d *decoder) write(planes [][]float32, index int, last []float32) {
	size := d.mode.size
	for c := range planes {
		planes[c] = planes[c][index*size:][:size]
		start := 2 * c * size
		n := copy(planes[c], last[start:][:size-d.position])
		copy(planes[c][n:], d.current[start:])
	}
	if len(planes) == 2 {
		audiodsp.Butterfly.Best(planes[0], planes[1])
	}
}

// synthesize calculates the transforms of a channel.
//
// Parameters:
//   - f: the frame.
//   - src: the coefficients.
//   - last: the samples of the last frame after the samples that were in the output.
//   - dst: the function writes the samples here.
func (d *decoder) synthesize(f *frame, src, last, dst []float32) {
	parts := d.mode.frames[f.kind].parts
	size := d.mode.size / parts // The number of coefficients in a transform.
	last = last[(d.mode.size-size)/2:]
	for i := range parts {
		window := f.window
		if f.kind == medium && (i > 0 || window != 4) && (i < parts-1 || window != 7) {
			window = 8
		}
		w := d.windows[windowStarts[window]]
		if i == 0 {
			d.position = (d.mode.size + len(d.windows[windowStarts[f.window]])) / 2
		}
		block := d.block[i*size:][:size]
		d.transforms[f.kind].Real(block, src[i*size:][:size], 1)
		half := len(w) / 2
		audiodsp.Overlap.Best(dst[:len(w)], last[(size-len(w))/2:][:half], block[:half], w)
		dst = dst[len(w):]
		copy(dst, block[half:])
		if f.kind == medium {
			dst = dst[(size-len(w))/2:]
		} else {
			dst = dst[size-len(w):]
		}
		last = block[size/2:]
	}
}

// decodeSpectrum calculates the coefficients of a frame.
//
// Parameters:
//   - f: the frame.
func (d *decoder) decodeSpectrum(f *frame) {
	channels, mode := d.Channels(), &d.mode.frames[f.kind]
	size := d.mode.size / mode.parts
	l := &d.layouts[f.kind]
	readVectors(d.spectrum, f.vectors[:], l, d.books[mode.vectors[0]:], d.books[mode.vectors[1]:], mode.vectorSize)
	if f.kind == long {
		l := &d.layouts[peaks]
		n := (l.count + d.mode.shapeSize*channels - 1) / l.count
		books := d.books[d.mode.shapes:]
		readVectors(d.shapes[:], f.peakVectors[:], l, books, books[n*bookSize:], n)
	}
	for c := range channels {
		spectrum := d.spectrum[c*d.mode.size:]
		for i := range mode.parts {
			d.readEnvelope(f, c, i)
			part := spectrum[i*size:][:size]
			audiodsp.Multiply.Best(part, d.envelope[:size])
		}
		if f.kind == long {
			d.addPeaks(spectrum, d.shapes[c*d.mode.shapeSize:][:d.mode.shapeSize], f.periods[c], f.peakVolumes[c])
		}
		pairs := d.readPairs(f, c)
		d.predict(d.envelope[:size], pairs, f.kind)
		for i := range mode.parts {
			audiodsp.Multiply.Best(spectrum[i*size:][:size], d.envelope[:size])
		}
	}
}

// readVectors adds the vectors of two codebooks.
//
// Parameters:
//   - dst: the function writes the sums here.
//   - codes: the indexes of the vectors.
//   - l: the layout of the vectors.
//   - first, second: the codebooks.
//   - size: the number of values in a vector of the codebooks.
func readVectors(dst []float32, codes []uint8, l *layout, first, second []int16, size int) {
	// vector returns a vector and its sign.
	vector := func(book []int16, code uint8, bits, n int) (values []int16, sign int32) {
		sign = 1
		if bits == 7 {
			sign -= int32(code>>6&1) * 2
			code &= bookSize - 1
		}
		return book[int(code)*size:][:n], sign
	}
	positions := l.positions
	for i := range l.count {
		bits, n := &l.bits[0], l.sizes[0]
		if i >= l.changeBits {
			bits = &l.bits[1]
		}
		if i >= l.changeSize {
			n = l.sizes[1]
		}
		a, signA := vector(first, codes[2*i], bits[0], n)
		b, signB := vector(second, codes[2*i+1], bits[1], n)
		for j, p := range positions[:n] {
			dst[p] = float32(signA*int32(a[j]) + signB*int32(b[j]))
		}
		positions = positions[n:]
	}
}

// exponential converts a value from the logarithmic mu-law scale.
//
// Parameters:
//   - v: the value.
//   - most: the largest value.
//   - curve: the curve of the scale.
func exponential(v, most, curve float32) float32 {
	v = min(max(v/most, -1), 1)
	sign := float32(1)
	if v < 0 {
		sign = -1
	}
	power := libm.Exp(libm.Log(float64(1+curve))*math.Abs(float64(v))) - 1
	return float32(float64(most*sign) * power / float64(curve))
}

// newVolumes returns the volumes for all codes.
//
// Parameters:
//   - most: the largest volume before the function multiplies it by the scale.
//   - curve: the curve of the logarithmic scale.
//   - scale: a power of two.
//   - count: the number of codes.
func newVolumes(most, curve float32, scale float64, count int) []float32 {
	list, step := make([]float32, count), most/float32(count-1)
	for i := range list {
		list[i] = float32(float64(exponential(float32(step*float32(i))+float32(step*0.5), most, curve)) * scale)
	}
	return list
}

// These functions return the volumes for the codes in a frame. The first call calculates them.
var (
	longVolumes  = sync.OnceValue(func() []float32 { return newVolumes(13000, volumeCurve, 1.0/(1<<13), 1<<volumeBits) })
	shortVolumes = sync.OnceValue(func() []float32 { return newVolumes(13000, volumeCurve, 1.0/(1<<23), 1<<volumeBits) })
	partGains    = sync.OnceValue(func() []float32 { return newVolumes(4500, volumeCurve, 1, 1<<partGainBits) })
)

// volume returns the volume of a transform.
//
// Parameters:
//   - f: the frame.
//   - c: the index of the channel.
//   - i: the index of the transform.
func (f *frame) volume(c, i int) float32 {
	if f.kind == long {
		return longVolumes()[f.volumes[c]]
	}
	return shortVolumes()[f.volumes[c]] * partGains()[f.gains[c][i]]
}

// readEnvelope calculates the envelope from the codebook for a transform. It includes the volume.
//
// Parameters:
//   - f: the frame.
//   - c: the index of the channel.
//   - part: the index of the transform.
func (d *decoder) readEnvelope(f *frame, c, part int) {
	mode, history := &d.mode.frames[f.kind], &d.lastEnvelopes[f.kind][c]
	weight := [...]float32{0.4, 0.35, 0.28}[f.kind]
	size := len(mode.widths) / mode.envelopeParts
	volume, dst := f.volume(c, part), d.envelope[:]
	for i, width := range mode.widths {
		code := int(f.envelopes[c][part][i%mode.envelopeParts])
		v := d.books[mode.envelopes+code*size+i/mode.envelopeParts]
		var value float32
		value, history[i] = d.codec.envelope(v, history[i], weight, d.Channels() == 1, f.hasLast[c][part])
		value *= volume
		for j := range dst[:width] {
			dst[j] = value
		}
		dst = dst[width:]
	}
}

// addPeaks adds peaks with equal distances to a spectrum.
//
// Parameters:
//   - spectrum: the spectrum.
//   - shape: the coefficients of all peaks.
//   - period: the code for the distance.
//   - volume: the code for the volume.
func (d *decoder) addPeaks(spectrum, shape []float32, period, volume int) {
	width, factor, position := d.codec.peaks(d, period, volume)
	width = max(width, 1)
	// The first peak has its center at zero, thus only half of it is in the spectrum.
	start, n := 0, width/2
	for i := range max((len(shape)+width/2)/width, 1) + 1 {
		if i > 0 {
			start, n = position(i)-width/2, min(width, len(shape))
		}
		audiodsp.MulAdd.Best(spectrum[start:][:n], shape[:n], factor)
		shape = shape[n:]
	}
}

// separate moves line spectral frequencies so that they have a minimum distance.
//
// Parameters:
//   - pairs: the frequencies.
//   - distance: the distance.
func separate(pairs []float32, distance float32) {
	half := float32(distance * 0.5)
	for i := 1; i < len(pairs); i++ {
		if pairs[i]-pairs[i-1] < distance {
			mean := float32((pairs[i] + pairs[i-1]) * 0.5)
			pairs[i-1], pairs[i] = mean-half, mean+half
		}
	}
}

// readPairs calculates the line spectral frequencies of a channel.
//
// Parameters:
//   - f: the frame.
//   - c: the index of the channel.
func (d *decoder) readPairs(f *frame, c int) []float32 {
	const distance, smallDistance = 0.0001, 0.000095
	m := d.mode
	first := d.books[m.pairs:]
	second := first[m.order<<m.pairBits[1]:]
	weights := second[m.order<<m.pairBits[2]+f.pairWeights[c]*m.order:][:m.order]
	first = first[f.pairs[c]*m.order:][:m.order]
	rounding := [4]int{-2, 1, 1, 0}
	if m.pairParts == 4 {
		rounding = [4]int{-2, -2, -2, 0}
	}
	// value converts a number from a codebook.
	value := func(v int16) float32 { return float32(float64(v) / pairScale) }
	pairs, i := d.pairs[:m.order], 0
	for part := range m.pairParts {
		change := second[f.pairChanges[c][part]*m.order:]
		for end := ((part+1)*m.order + rounding[part]) / m.pairParts; i < end; i++ {
			pairs[i] = value(first[i]) + value(change[i])
		}
	}
	separate(pairs, distance)
	last := &d.lastPairs[c]
	for i, v := range pairs {
		w := value(weights[i])
		pairs[i] = float32(v*(1-w)) + float32(last[i]*w)
		last[i] = v
	}
	separate(pairs, distance)
	separate(pairs, smallDistance)
	slices.Sort(pairs)
	return pairs
}
