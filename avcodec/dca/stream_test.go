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

package dca

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// testStream makes the packets of a stream.
type testStream struct {
	name   string
	frames func(count int) [][]byte
}

// testStreams has all types of DTS streams that the tests can make. The checksums in the tests have the same names.
var testStreams = []testStream{
	{"stereo", func(n int) [][]byte { return coreFrames(n, avutil.Stereo, map[string]string{"b": "768000"}) }},
	{"5.1", func(n int) [][]byte { return coreFrames(n, encoderLayouts[4], map[string]string{"b": "1536000"}) }},
	{"predictors", func(n int) [][]byte {
		return coreFrames(n, avutil.Stereo, map[string]string{"b": "384000", "dca_adpcm": "1"})
	}},
	{"express stereo", func(n int) [][]byte { return expressFrames(n, 1<<1, expressNoLimit) }},
	{"express 5.1", func(n int) [][]byte { return expressFrames(n, 1|1<<1|1<<2|1<<3, expressNoLimit|expressHasLow) }},
	{"express narrow", func(n int) [][]byte { return expressFrames(n, 1<<1, expressLimitHalf) }},
	{"express with mix", func(n int) [][]byte { return expressFrames(n, 1|1<<1|1<<2, expressNoLimit|expressHasStereo) }},
	{"lossless stereo", func(n int) [][]byte { return losslessStream{rate: 12, masks: []speakerMask{maskStereo}}.frames(n) }},
	{"lossless 192 kHz", func(n int) [][]byte { return losslessStream{rate: 14, masks: []speakerMask{maskStereo}}.frames(n) }},
	{"lossless 7.1", func(n int) [][]byte {
		masks := []speakerMask{mask51, 1<<rearLeft | 1<<rearRight}
		return losslessStream{rate: 13, masks: masks, hasMix: true, hasLowBits: true}.frames(n)
	}},
	{"core and lossless", func(n int) [][]byte {
		packets := losslessStream{rate: 12, masks: []speakerMask{maskStereo}, hasResidue: true}.frames(n)
		for i, core := range coreFrames(n, avutil.Stereo, map[string]string{"b": "768000"}) {
			packets[i] = append(core, packets[i]...)
		}
		return packets
	}},
}

// testSignal returns samples for all channels: tones, noise and a silent part.
//
// Parameters:
//   - channels: the number of channels.
//   - first: the number of the first sample.
//   - r: the source of the noise.
func testSignal(channels, first int, r *rand.Rand) []int32 {
	samples := make([]int32, channels*encoderSamples)
	for i := range samples {
		n, c := first+i/channels, i%channels
		v := 0.4*math.Sin(float64(n*(c+1))*0.03) + 0.1*math.Sin(float64(n)*float64(n)*1e-5)
		if n/700%4 == 1 {
			v += 0.4 * (r.Float64() - 0.5)
		}
		if n/1300%5 == 4 {
			v = 0
		}
		samples[i] = int32(math.Round(v*(1<<23))) << 8 // The result does not depend on the last bits of the functions.
	}
	return samples
}

// coreFrames encodes frames.
//
// Parameters:
//   - count: the number of frames.
//   - layout: the layout of the channels.
//   - options: the options of the encoder.
func coreFrames(count int, layout avutil.ChannelLayout, options map[string]string) (packets [][]byte) {
	parameters := avcodec.Parameters{SampleRate: 48000, SampleFormat: avutil.SampleS32, Layout: layout}
	e, err := newEncoder(&parameters, avutil.NewOptions(options))
	if err != nil {
		panic(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for i := range count {
		f := &avutil.Frame{
			SampleFormat: avutil.SampleS32, SampleRate: 48000, Layout: layout, Samples: encoderSamples,
			Data: [][]byte{avutil.Bytes(testSignal(layout.Channels, i*encoderSamples, r))},
		}
		err := e.Encode(f, func(p *avcodec.Packet) error {
			packets = append(packets, slices.Clone(p.Data))
			return nil
		})
		if err != nil {
			panic(err)
		}
	}
	return packets
}

// addSubstream puts a component into an extension substream.
//
// Parameters:
//   - component: the data.
//   - kind: the code of the component.
//   - rate: the code of the sample rate.
//   - channels: the number of channels.
func addSubstream(component []byte, kind uint32, rate, channels int) []byte {
	const headerSize = 32
	component = append(component, make([]byte, -len(component)&3)...) // A frame has a multiple of 4 bytes.
	w := bitio.NewWriter(nil)
	w.Bits(32, syncSubstream)
	w.Bits(8+2, 0)
	w.Flag(true) // The sizes have 20 bits.
	w.Bits(12, headerSize-1)
	w.Bits(20, uint32(headerSize+len(component)-1))
	w.Flag(true)  // The constant values are present.
	w.Bits(5, 0)  // The clock and the duration.
	w.Flag(false) // No time.
	w.Bits(3+3, 0)
	w.Bits(1, 0)  // No active asset.
	w.Flag(false) // No mixes.
	w.Bits(20, uint32(len(component)-1))

	w.Bits(9, 16-1) // The size of the description.
	w.Bits(3, 0)
	w.Bits(3, 0) // No type, language or text.
	w.Bits(5, 24-1)
	w.Bits(4, uint32(rate))
	w.Bits(8, uint32(channels-1))
	w.Flag(true) // Each channel is for one speaker.
	if channels > 2 {
		w.Flag(false)
	}
	if channels > 6 {
		w.Flag(false)
	}
	w.Flag(false) // No mask.
	w.Bits(3, 0)
	w.Bits(2, 0) // No range and no level of the dialog.
	w.Bits(2, kind)
	if kind == 2 {
		w.Bits(14, uint32(len(component)-1))
		w.Flag(false)
	} else {
		w.Bits(20, uint32(len(component)-1))
		w.Flag(false)
		w.Bits(3, 0)
	}
	header := append(w.Bytes(), make([]byte, headerSize)...)[:headerSize]
	return append(header, component...)
}

// expressFrames makes frames of DTS Express with random contents. All bits have a meaning for the decoder.
//
// Parameters:
//   - count: the number of frames.
//   - mask: the speakers.
//   - flags: the flags of the header.
func expressFrames(count, mask, flags int) (packets [][]byte) {
	r := rand.New(rand.NewPCG(uint64(mask), uint64(flags)))
	for i := range count {
		var frame []byte
		add := func(id, size int) {
			frame = append(frame, byte(id|chunkSizes), byte(size>>8), byte(size))
			for range size {
				frame = append(frame, byte(r.IntN(256)))
			}
			// These are empty chunks. FFmpeg can read a small number of bits after the end of a chunk, and they must be zero.
			frame = append(frame, make([]byte, 8)...)
		}
		add(chunkLow, 35+i%2*17) // This selects 16 or 24 bits for the first sample.
		add(chunkScales, 5)
		for group := range toneGroups {
			add(chunkToneGroup+group, 20)
		}
		for pair := range 3 {
			add(chunkGrid+pair, 150)
			add(chunkFineGrid+pair, 150)
			add(chunkSamples1+pair, 200)
			add(chunkSamples2+pair, 500)
		}
		const rate48, bitRate = 12, 192000
		data := []byte{
			syncExpress >> 24, syncExpress >> 16 & 0xFF, syncExpress >> 8 & 0xFF, syncExpress & 0xFF, expressHeaderInit,
			rate48, byte(mask), byte(mask >> 8), 0, 8, byte(flags), bitRate >> 16 * 0x11, bitRate & 0xFF, bitRate >> 8 & 0xFF,
			bitRate & 0xFF, bitRate >> 8 & 0xFF, chunkFrameNoSum | chunkSizes, byte(len(frame) >> 8), byte(len(frame)),
		}
		packets = append(packets, addSubstream(append(data, frame...), 2, rate48, CountChannels(uint32(mask))))
	}
	return packets
}

// losslessStream describes a lossless stream with random contents.
type losslessStream struct {
	rate       int           // The code of the sample rate.
	masks      []speakerMask // The speakers of each group.
	hasMix     bool          // The first group contains a mix of the second one.
	hasLowBits bool
	hasResidue bool // The samples are the difference to the core.
}

// frames makes the packets.
//
// Parameters:
//   - count: the number of frames.
func (s losslessStream) frames(count int) (packets [][]byte) {
	const segmentsBits, sizeBits, maskBits, lowBytes = 1, 20, 16, 300
	r := rand.New(rand.NewPCG(uint64(s.rate), uint64(len(s.masks))))
	bands, segmentBits := 1, 8
	if substreamRates[s.rate] > 96000 {
		bands = 2
	}
	if substreamRates[s.rate] > 48000 {
		segmentBits = 9
	}
	for range count {
		var groups []byte
		channels := 0
		for i, mask := range s.masks {
			w := bitio.NewWriter(nil)
			channels += s.writeGroup(&w, r, i, mask, channels, bands)
			groups = append(groups, append(w.Bytes(), make([]byte, groupSize)...)[:groupSize]...)
		}

		segments := bitio.NewWriter(nil)
		var data []byte
		for band := range bands {
			for segment := range 1 << segmentsBits {
				for _, mask := range s.masks {
					size := mask.count()<<segmentBits*3/2 + 200
					if s.hasLowBits && band == 0 {
						size += lowBytes
					}
					segments.Bits(sizeBits, uint32(size-1))
					start := segmentStart(r, segment == 0)
					data = append(data, start...)
					for range size - len(start) {
						data = append(data, byte(r.IntN(256)))
					}
				}
			}
		}
		segments.Align()
		segments.Bits(16, 0)

		const headerSize = 18
		data = append(data, make([]byte, -(headerSize+len(groups)+len(segments.Bytes())+len(data))&3)...)
		total := headerSize + len(groups) + len(segments.Bytes()) + len(data)
		w := bitio.NewWriter(nil)
		w.Bits(32, syncLossless)
		w.Bits(4, 0)
		w.Bits(8, headerSize-1)
		w.Bits(5, sizeBits-1)
		w.Bits(sizeBits, uint32(total-1))
		w.Bits(4, uint32(len(s.masks)-1))
		w.Bits(4, segmentsBits)
		w.Bits(4, uint32(segmentBits))
		w.Bits(5, sizeBits-1)
		w.Bits(2, 0)
		w.Flag(s.hasLowBits)
		w.Bits(5, maskBits-1)
		if s.hasLowBits {
			w.Bits(4, 0)
		}
		frame := append(w.Bytes(), make([]byte, headerSize)...)[:headerSize]
		frame = slices.Concat(frame, groups, segments.Bytes(), data)
		packets = append(packets, addSubstream(frame, 1, s.rate, channels))
	}
	return packets
}

// groupSize is the number of bytes for the properties of a group of channels.
const groupSize = 256

// segmentStart returns the first bytes of a segment. They select the same small codes for all channels.
//
// Parameters:
//   - r: the source of the random values.
//   - isFirst: true for the first segment of a frequency band.
func segmentStart(r *rand.Rand, isFirst bool) []byte {
	w := bitio.NewWriter(nil)
	if !isFirst {
		w.Flag(false)
	}
	w.Flag(true)
	w.Bits(1, r.Uint32())
	if isFirst {
		w.Bits(5, uint32(4+r.IntN(5)))
	}
	w.Bits(5, uint32(4+r.IntN(5)))
	return w.Bytes()
}

// writeGroup writes the properties of a group of channels. The result is the number of channels.
//
// Parameters:
//   - w: the output.
//   - r: the source of the random values.
//   - index: the number of the group.
//   - mask: the speakers.
//   - before: the number of channels in the groups before it.
//   - bands: the number of frequency bands.
func (s losslessStream) writeGroup(w *bitio.Writer, r *rand.Rand, index int, mask speakerMask, before, bands int) int {
	channels := mask.count()
	w.Bits(10, groupSize-1)
	w.Bits(4, uint32(channels-1))
	if s.hasResidue {
		w.Bits(channels, 0)
	} else {
		w.Bits(channels, 1<<channels-1)
	}
	w.Bits(5, 24-1)
	w.Bits(5, 24-1)
	w.Bits(4, uint32(s.rate))
	w.Bits(4, 0)
	w.Flag(index == 0)
	hasLevels := s.hasMix && index > 0
	w.Flag(hasLevels)
	if hasLevels {
		w.Flag(true) // The other group contains the mix.
	}
	w.Flag(true) // The group is part of the hierarchy.
	if hasLevels {
		for range before {
			w.Bits(9, 1<<8|uint32(150+r.IntN(90)))
			for range channels {
				w.Bits(9, uint32(r.IntN(2)<<8|r.IntN(200)))
			}
		}
	}
	w.Flag(true)
	w.Bits(16, uint32(mask))
	if bands > 1 {
		w.Flag(false) // There are no more bands.
	}
	for band := range bands {
		w.Flag(true) // There are pairs of channels.
		width := bits.Len(uint(channels - 1))
		for i := range channels {
			w.Bits(width, uint32(channels-1-i))
		}
		for range channels / 2 {
			w.Flag(true)
			w.Bits(7, uint32(r.IntN(128)))
		}
		orders := make([]int, channels)
		for i := range orders {
			orders[i] = r.IntN(3) * 4
			w.Bits(4, uint32(orders[i]))
		}
		for _, order := range orders {
			if order == 0 {
				w.Bits(2, uint32(r.IntN(4)))
			}
		}
		for _, order := range orders {
			for range order {
				w.Bits(8, uint32(r.IntN(120)))
			}
		}
		if band > 0 {
			w.Bits(2, 0) // No low bits and no removed bits.
			if s.hasMix {
				w.Bits(1, 0)
			}
		} else if s.hasLowBits {
			w.Bits(20, 300)
			for range channels {
				w.Bits(4, 2)
			}
			for range channels {
				w.Bits(4, uint32(r.IntN(3)))
			}
		}
	}
	return channels
}
