// QDMC compatible decoder
//
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavcodec/qdmc.c in FFmpeg 9.1.

package qdesign

import (
	"encoding/binary"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const (
	parts1        = 32 // The number of transforms in a frame.
	labelSize1    = 6  // The number of bytes for the label and the checksum.
	label1        = "QMC\x01"
	checksumSeed1 = 226
	toneGroups1   = 5    // The number of durations of a tone.
	mostTones1    = 8192 // The largest number of tones in a group. The decoder ignores the other tones.
	curveSize1    = 256
	largestCode1  = 64
	noiseTimes1   = parts1 / 2
)

// tables1 contains the codes of version 1.
type tables1 struct {
	noise, lengths, amplitudes, frequencies, amplitudeChanges, phaseChanges *codeTable
}

// codes1 returns the codes of version 1. The first call makes them.
var codes1 = sync.OnceValue(func() *tables1 {
	return &tables1{
		newCodes(noiseCodes[:], 12), newCodes(lengthCodes[:], 10), newCodes(amplitudeCodes[:], 12), newCodes(frequencyCodes[:], 12),
		newCodes(amplitudeChangeCodes[:], 8), newCodes(phaseCodes[:], 6),
	}
})

// tone1 is a tone of version 1.
type tone1 struct {
	channel, phase uint8
	start          uint8 // The part of the frame in which the tone starts.
	frequency      int16
	amplitude      int16
}

// decoder1 decodes version 1.
type decoder1 struct {
	audiodec.Base
	header
	codes     *tables1
	transform *tx.Transform[float32]
	bits      source
	partSize  int // The number of samples for each channel in a part of a frame.

	nodes     []int // The limits of the noise bands. Each band overlaps the two bands next to it.
	noise     [2][19][noiseTimes1 + 1]uint8
	curves    [19][curveSize1]float32 // The volume of the frequencies in each noise band.
	volumes   [curveSize1]float32     // The volume of the noise for each frequency.
	random    uint32
	tones     [toneGroups1][]tone1
	nextTones [toneGroups1]int
	envelopes [toneGroups1 - 1][31]float32 // The volume of a tone for each part of its duration.

	// spectra contains the spectra of the parts of two frames. A tone can continue in the next frame.
	spectra [2][]tx.Complex[float32]
	second  bool // The spectra of the present frame are in the second half.
	in, out [512]tx.Complex[float32]
	overlap [2][curveSize1]float32
}

// newDecoder1 makes a decoder for version 1.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder1(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	h, err := readHeader(stream.Extradata, "QDMC")
	if err != nil {
		return nil, err
	}
	if h.blockSize < labelSize1 {
		return nil, audiodec.ErrHeader
	}
	d := &decoder1{Base: h.base(stream), header: h, codes: codes1()}
	rate := 0 // A bit rate that is usual for the sample rate.
	switch {
	case h.sampleRate >= 32000:
		rate, d.partSize = 28000, 256
	case h.sampleRate >= 16000:
		rate, d.partSize = 20000, 128
	default:
		rate, d.partSize = 16000, 64
	}
	rate += rate * (h.channels - 1) / 2
	selector := min(int(float64(h.bitRate)*3/float64(rate)+0.5), len(noiseSelectors)-1)
	d.setNoiseBands(noiseSelectors[selector])
	if d.transform, err = tx.New[float32](tx.FFT, 2*h.spectrumSize, true, 1, 0); err != nil {
		return nil, err
	}
	for i := range d.envelopes {
		n := 1 << (toneGroups1 - i)
		for j := range n - 1 {
			d.envelopes[i][j] = sines[(j+1)*(quarter*2)/n]
		}
	}
	for i := range d.spectra {
		d.spectra[i] = make([]tx.Complex[float32], 2*d.frameSize())
	}
	return d, nil
}

// frameSize returns the number of samples for each channel in a frame.
func (d *decoder1) frameSize() int { return parts1 * d.partSize }

// setNoiseBands selects the noise bands. The volume of a band increases to its middle, and then decreases.
//
// Parameters:
//   - index: the index in noiseCounts.
func (d *decoder1) setNoiseBands(index int) {
	d.nodes = noiseNodes[21*index:][:noiseCounts[index]+2]
	for i := range noiseCounts[index] {
		start, middle, end := d.nodes[i], d.nodes[i+1], d.nodes[i+2]
		for j := start; j < middle; j++ {
			d.curves[i][j-start] = float32(j-start) / float32(middle-start)
		}
		for j := middle; j < end; j++ {
			d.curves[i][j-start] = float32(end-j) / float32(end-middle)
		}
	}
}

// Flush implements [avcodec.Flusher].
func (d *decoder1) Flush() {
	clear(d.spectra[0])
	clear(d.spectra[1])
	d.overlap = [2][curveSize1]float32{}
	d.second = false
}

// Decode implements [avcodec.Decoder].
func (d *decoder1) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decode)
}

// decode decodes one frame.
//
// Parameters: refer to [audiodec.FrameFunc].
func (d *decoder1) decode(data []byte) (used int, err error) {
	if len(data) < d.blockSize {
		return 0, audiodec.ErrPacket
	}
	d.bits = newSource(data, d.blockSize)
	d.bits.Skip(8 * labelSize1)
	for i := range d.tones {
		d.tones[i], d.nextTones[i] = d.tones[i][:0], 0
	}
	if !hasLabel(data[:d.blockSize]) || !d.readNoise() || !d.readTones() {
		d.Flush()
		return 0, audiodec.ErrPacket
	}
	d.second = !d.second
	samples := audiodec.Planes[int16](d.NewFrame(d.frameSize()))[0]
	for part := range parts1 {
		for channel := range d.channels {
			d.addNoise(channel, part)
		}
		d.addTones(part)
		for channel := range d.channels {
			d.synthesize(samples[channel:], channel, part)
		}
		samples = samples[d.channels*d.partSize:]
	}
	return d.blockSize, nil
}

// hasLabel examines the label and the checksum of a frame.
//
// Parameters:
//   - data: the frame.
func hasLabel(data []byte) bool {
	sum := uint16(checksumSeed1)
	for _, v := range data[labelSize1:] {
		sum += uint16(v)
	}
	return string(data[:4]) == label1 && binary.LittleEndian.Uint16(data[4:]) == sum
}

// code reads a code. The result is negative if there is no more data.
//
// Parameters:
//   - table: the codes.
func (d *decoder1) code(table *codeTable) int {
	if d.bits.left() < 1 {
		return -1
	}
	return d.bits.code(table)
}

// longCode reads a code for a number that can be large. The result is negative if the data is not correct.
//
// Parameters:
//   - table: the codes.
func (d *decoder1) longCode(table *codeTable) int {
	v := d.code(table)
	if v < 0 || v > largestCode1 {
		return -1
	}
	return d.bits.long(v)
}

// noiseChange reads the difference of two noise levels.
func (d *decoder1) noiseChange() (change int, ok bool) {
	v := d.code(d.codes.noise)
	if v&1 != 0 {
		return (v + 1) / 2, v >= 0
	}
	return -v / 2, v >= 0
}

// readNoise reads the volume of the noise for all bands.
func (d *decoder1) readNoise() bool {
	for channel := range d.channels {
		for band := range len(d.nodes) - 2 {
			if !d.readNoiseBand(&d.noise[channel][band]) {
				return false
			}
		}
	}
	return true
}

// readNoiseBand reads the volume of the noise for one band. The packet contains some of the levels, and the others are between
// them.
//
// Parameters:
//   - levels: the function writes the levels here.
func (d *decoder1) readNoiseBand(levels *[noiseTimes1 + 1]uint8) bool {
	last, ok := d.noiseChange()
	if !ok {
		return false
	}
	levels[0] = uint8(last - 1)
	for i := 0; i < noiseTimes1-1; {
		n := d.longCode(d.codes.lengths) + 1
		change, ok := d.noiseChange()
		if n < 1 || !ok || i+n >= noiseTimes1 {
			return false
		}
		for k := 1; k <= n; k++ {
			levels[i+k] = uint8(last + k*change/n - 1)
		}
		last += change
		i += n
	}
	return true
}

// readTones reads the tones for each duration.
func (d *decoder1) readTones() bool {
	r := &d.bits
	for group := range d.tones {
		size := d.frameSize() >> (group + 1)
		shift := toneGroups1 - 1 - group
		start, position := 0, 0
		for frequency := 0; ; {
			change := d.longCode(d.codes.frequencies)
			if change < 0 {
				return false
			}
			for frequency += 1 + change; frequency >= size-1; start += 1 << shift {
				frequency -= size - 2
				position += size
			}
			if position >= d.frameSize() {
				break
			}
			mode := 0
			if d.channels > 1 {
				mode = r.bits(2)
			}
			amplitude := d.code(d.codes.amplitudes)
			if amplitude < 0 {
				return false
			}
			t := tone1{uint8(mode & 1), uint8(r.bits(3)), uint8(start), int16(frequency), int16(amplitude)}
			isAudible := frequency>>shift+1 < d.partSize
			if isAudible {
				d.keepTone(group, t)
			}
			if mode < 2 {
				continue
			}
			// The other channel has the same tone.
			change, phase := d.code(d.codes.amplitudeChanges), d.code(d.codes.phaseChanges)
			if change < 0 || phase < 0 {
				return false
			}
			if isAudible {
				d.keepTone(group, tone1{t.channel ^ 1, t.phase - uint8(phase), t.start, t.frequency, int16(amplitude - change)})
			}
		}
	}
	return true
}

// keepTone adds a tone to the list of its group.
//
// Parameters:
//   - group: the index of the group.
//   - t: the tone.
func (d *decoder1) keepTone(group int, t tone1) {
	if len(d.tones[group]) < mostTones1 {
		d.tones[group] = append(d.tones[group], t)
	}
}

// partStart returns the position of the spectrum of a part.
//
// Parameters:
//   - part: the index of the part.
func (d *decoder1) partStart(part int) int {
	if d.second {
		part += parts1
	}
	return part * d.partSize
}

// addNoise adds the noise to the spectrum of a part.
//
// Parameters:
//   - channel: the index of the channel.
//   - part: the index of the part.
func (d *decoder1) addNoise(channel, part int) {
	volumes := d.volumes[:d.partSize]
	clear(volumes)
	for i := range len(d.nodes) - 2 {
		start, end := d.nodes[i], min(d.nodes[i+2], d.partSize)
		if start > d.partSize-1 {
			break
		}
		index := d.noise[channel][i][part/2]
		if index == 0 {
			continue
		}
		volume := 0.5 * amplitudes[index&0x3f]
		curve := d.curves[i][:]
		for j := range volumes[start:end] {
			volumes[start+j] += float32(volume * curve[j])
		}
	}
	// next returns a random number from -0.5 to 0.5.
	next := func() float32 {
		d.random = noiseFactor*d.random + noiseOffset
		return (float32(d.random&0x7fff) - 16384) * 0.000030517578
	}
	spectrum := d.spectra[channel][d.partStart(part):][:d.partSize]
	for i := 2; i < d.partSize-1; i++ {
		im := next() * volumes[i]
		re := next() * volumes[i]
		addTone(spectrum[i:], tx.Complex[float32]{Re: re, Im: im})
	}
}

// addTones adds the tones that start in a part to the spectra of all parts in which they sound.
//
// Parameters:
//   - part: the index of the part.
func (d *decoder1) addTones(part int) {
	for group, tones := range d.tones {
		i := d.nextTones[group]
		for ; i < len(tones) && part >= int(tones[i].start); i++ {
			d.addTone(&tones[i], group)
		}
		d.nextTones[group] = i
	}
}

// addTone adds a tone to the spectra.
//
// Parameters:
//   - t: the tone.
//   - group: the index of its group.
func (d *decoder1) addTone(t *tone1, group int) {
	shift := toneGroups1 - 1 - group
	spectra := d.spectra[int(t.channel)&(d.channels-1)]
	index := int(t.frequency) >> shift
	position := d.partStart(int(t.start)) + index
	amplitude := amplitudes[t.amplitude&0x3f]
	phase := int(t.phase) << 6
	// value returns the amplitude and the phase in one part.
	value := func(level float32) tx.Complex[float32] {
		return tx.Complex[float32]{Re: level * sines[(phase+quarter)%circle], Im: level * sines[phase%circle]}
	}
	if shift == 0 { // The tone is in one part only.
		addTone(spectra[position:], value(amplitude))
		return
	}
	phase += circle * 4 * d.partSize // Thus the phase is always positive.
	phase -= (2*index + 1) << 7
	for i := range 2<<shift - 1 {
		phase += (2*int(t.frequency) + 1) << (7 - shift)
		addTone(spectra[position:], value(amplitude*d.envelopes[group][i]))
		if position += d.partSize; position >= len(spectra) {
			position = index
		}
	}
}

// synthesize makes the samples of one channel in a part, and then clears its spectrum.
//
// Parameters:
//   - dst: the samples of all channels. The first one is that of the channel.
//   - channel: the index of the channel.
//   - part: the index of the part.
func (d *decoder1) synthesize(dst []int16, channel, part int) {
	spectrum := d.spectra[channel][d.partStart(part):][:d.partSize]
	copy(d.in[:], spectrum)
	clear(spectrum)
	d.transform.Complex(d.out[:], d.in[:], 1)
	overlap := d.overlap[channel][:d.partSize]
	for i := range overlap {
		v := min(max(overlap[i]+d.out[i].Re, -32768), 32767)
		dst[i*d.channels] = int16(v)
		overlap[i] = d.out[d.partSize+i].Re
	}
}
