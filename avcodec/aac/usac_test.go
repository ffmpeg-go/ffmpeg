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

package aac

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// usacCase describes a synthetic stream of USAC.
type usacCase struct {
	name          string
	rate          int // The output sample rate.
	mode          int // The number that gives the length of the frames: 0 for 768 samples, 1 for 1024 and 3 for replication.
	channelConfig int // Zero if the configuration contains the positions of the loudspeakers.
	elements      []usacElement
}

// usacCases contains at least one stream for each tool.
var usacCases = []usacCase{
	{"single", 48000, 1, 1, []usacElement{{kind: usacSingle, hasNoise: true}}},
	{"pair", 44100, 1, 2, []usacElement{{kind: usacPair, hasNoise: true}}},
	{"pair 768", 32000, 0, 2, []usacElement{{kind: usacPair, hasNoise: true}}},
	{"unusual rate", 40000, 1, 0, []usacElement{{kind: usacPair}, {kind: usacSingle, hasNoise: true}}},
	{"5.1", 48000, 1, 6, []usacElement{
		{kind: usacExtension, isFragmented: true}, {kind: usacSingle}, {kind: usacPair, hasNoise: true}, {kind: usacPair},
		{kind: usacExtension, size: 21}, {kind: usacLow},
	}},
	{"replicated single", 44100, 3, 1, []usacElement{{kind: usacSingle, hasNoise: true}}},
	{"replicated pair", 48000, 3, 2, []usacElement{{kind: usacPair, hasNoise: true}}},
	{"surround", 48000, 3, 2, []usacElement{{kind: usacPair, hasNoise: true, stereo: stereoParametric}}},
	{"surround residual", 48000, 3, 2, []usacElement{{kind: usacPair, stereo: stereoResidual}}},
	{"surround residual pair", 44100, 3, 2, []usacElement{{kind: usacPair, stereo: stereoResidualPair}}},
}

// usacStream writes correct streams with random contents.
type usacStream struct {
	*syntheticStream
	usacCase
	readers     [][2]spectrumReader // The state of each channel.
	replicators []replicationStream // The state of each element.
	isKey       bool
	count       int // The number of frames.
}

// open starts a stream.
//
// Parameters:
//   - first, second: the start values of the random numbers.
func (c usacCase) open(first, second uint64) *usacStream {
	rate := c.rate
	if c.mode == 3 {
		rate /= 2
	}
	s := &usacStream{
		syntheticStream: &syntheticStream{
			Rand: rand.New(rand.NewPCG(first, second)), object: mpeg4audio.USAC, rateIndex: nearestRate(rate), isShort: c.mode == 0,
		},
		usacCase: c, readers: make([][2]spectrumReader, len(c.elements)), replicators: make([]replicationStream, len(c.elements)),
	}
	for i := range s.replicators {
		s.replicators[i].math = floatReplication{}
		s.replicators[i].turnOff()
	}
	s.elements = append([]usacElement(nil), c.elements...) // The configuration changes the elements.
	return s
}

// copyBits writes the first bits of a slice.
//
// Parameters:
//   - data: the slice.
//   - count: the number of bits.
func (s *usacStream) copyBits(data []byte, count int) {
	r := bitio.NewReader(data)
	for ; count > 0; count -= 16 {
		s.w.Bits(min(count, 16), r.Bits(min(count, 16)))
	}
}

// fit writes random data that is correct. It tries random numbers until a function of the decoder accepts the data, and then
// writes only the bits that the function used.
//
// Parameters:
//   - size: the largest number of bytes.
//   - read: reads the data. Its result is false if the data is not correct.
func (s *usacStream) fit(size int, read func(r *bitio.Reader) bool) {
	data := make([]byte, size+8) // The reader stops 8 bits after the end.
	for {
		for i := range data {
			data[i] = byte(s.Uint32())
		}
		if r := bitio.NewReader(data); read(&r) && limitedPosition(&r) <= 8*size {
			s.copyBits(data, limitedPosition(&r))
			return
		}
	}
}

// config returns the configuration of the stream. It also selects the options of the elements.
func (s *usacStream) config() []byte {
	s.w = bitio.NewWriter(nil)
	s.w.Bits(5, 31)
	s.w.Bits(6, uint32(mpeg4audio.USAC-32))
	s.w.Bits(4, uint32(s.rateIndex))
	s.w.Bits(4, uint32(s.usacCase.channelConfig))
	number := usacRateInStream
	for i, rate := range usacRates {
		if rate == s.rate {
			number = i
		}
	}
	if s.w.Bits(5, uint32(number)); number == usacRateInStream {
		s.w.Bits(24, uint32(s.rate))
	}
	s.w.Bits(3, uint32(s.mode))
	if s.w.Bits(5, uint32(s.usacCase.channelConfig)); s.usacCase.channelConfig == 0 {
		s.w.Bits(5, uint32(s.channels()))
		s.noise(5 * s.channels())
	}
	s.w.Bits(4, uint32(len(s.elements)-1))
	for i := range s.elements {
		e := &s.elements[i]
		s.w.Bits(2, uint32(e.kind))
		switch e.kind {
		case usacSingle, usacPair:
			s.audioConfig(e)
		case usacExtension:
			s.extensionConfig(e)
		}
	}
	s.w.Bits(1, 1)
	s.w.Bits(2, 1) // There are two extensions: a number of the stream and the loudness.
	s.w.Bits(4, extensionStream)
	s.w.Bits(4, 2)
	s.noise(16)
	s.w.Bits(4, extensionLoudness)
	s.w.Bits(4, 0) // FFmpeg ignores this size.
	s.loudness()
	s.w.Align()
	return s.w.Bytes()
}

// channels returns the number of channels in the output.
func (s *usacStream) channels() int {
	count := 0
	for _, e := range s.elements {
		count += [...]int{usacSingle: 1, usacPair: 2, usacLow: 1, usacExtension: 0}[e.kind]
	}
	return count
}

// audioConfig writes the description of an element with one or two channels.
//
// Parameters:
//   - e: the element.
func (s *usacStream) audioConfig(e *usacElement) {
	s.w.Bits(1, 0)
	s.put(e.hasNoise)
	if s.mode != 3 {
		return
	}
	s.w.Bits(3, 0)
	h := replicationHeaders[s.IntN(len(replicationHeaders))]
	e.hasReplication, e.header.spectrum.start, e.header.spectrum.stop = true, int(h[0]), int(h[1])
	s.w.Bits(4, h[0])
	s.w.Bits(4, h[1])
	s.fit(2, func(r *bitio.Reader) bool {
		e.header.readOptions(r)
		return true
	})
	if e.kind != usacPair {
		return
	}
	if s.w.Bits(2, uint32(e.stereo)); e.stereo != stereoUsual {
		s.fit(4, func(r *bitio.Reader) (isCorrect bool) {
			var err error
			e.surround, err = readSurroundConfig(r, e.stereo >= stereoResidual)
			return err == nil
		})
	}
}

// extensionConfig writes the description of an extension.
//
// Parameters:
//   - e: the element.
func (s *usacStream) extensionConfig(e *usacElement) {
	host := s.w
	s.w = bitio.NewWriter(nil)
	s.fit(1000, func(r *bitio.Reader) bool {
		skipDynamicRange(r)
		return true
	})
	used := s.w.Len()
	s.w.Align()
	data := s.w.Bytes()
	s.w = host
	s.w.Bits(4, extensionDynamicRange)
	// The size has a second part of 8 bits and a third part of 16 bits.
	size := len(data)
	s.w.Bits(4, uint32(min(size, 15)))
	if size >= 15 {
		s.w.Bits(8, uint32(min(size-15, 255)))
	}
	if size >= 15+255 {
		s.w.Bits(16, uint32(size-15-255))
	}
	if s.w.Bits(1, uint32(min(e.size, 1))); e.size > 0 {
		s.w.Bits(8, uint32(e.size-1))
	}
	s.put(e.isFragmented)
	s.copyBits(data, used)
	s.noise(8*size - used)
}

// loudness writes the loudness of the sound.
func (s *usacStream) loudness() {
	entry := func() {
		s.w.Bits(6+7, 0)
		if s.flag(0.5) {
			s.noise(12)
		}
		if s.flag(0.5) {
			s.noise(12 + 4 + 2)
		}
		s.w.Bits(4, 3)
		s.w.Bits(4, 7)
		s.noise(5 + 4 + 2)
		s.w.Bits(4, 8)
		s.noise(2 + 4 + 2)
		s.w.Bits(4, 1)
		s.w.Bits(8, uint32(100+s.IntN(60)))
		s.noise(4 + 2)
	}
	s.w.Bits(6, 1) // One entry is for the album.
	s.w.Bits(6, 1)
	entry()
	entry()
	s.w.Bits(1, 1)
	s.w.Bits(4, 5) // An unknown extension with 9 bits.
	s.w.Bits(4, 0)
	s.w.Bits(4, 8)
	s.noise(9)
	s.w.Bits(4, 0)
}

// frames returns the frames of the stream.
//
// Parameters:
//   - count: the number of frames.
func (s *usacStream) frames(count int) [][]byte {
	var frames [][]byte
	for range count {
		s.w = bitio.NewWriter(nil)
		s.nextSequence()
		s.isKey = s.count == 0 || s.IntN(8) == 0
		s.count++
		s.put(s.isKey)
		for i := range s.elements {
			if e := &s.elements[i]; e.kind == usacExtension {
				s.fit(2000, func(r *bitio.Reader) bool {
					next := *e
					next.skipData(r)
					if limitedPosition(r) > 2000*8 {
						return false
					}
					*e = next
					return true
				})
			} else {
				s.element(i, e)
			}
		}
		s.w.Bits(8, 0) // FFmpeg needs some bits after the last coefficients.
		s.w.Align()
		frame := s.w.Bytes()
		if s.isDamaged && s.IntN(2) == 0 {
			frame[s.IntN(len(frame))] ^= 1 << s.IntN(8)
		}
		frames = append(frames, frame)
	}
	return frames
}

// element writes the data of an element with audio.
//
// Parameters:
//   - index: the number of the element.
//   - e: the element.
func (s *usacStream) element(index int, e *usacElement) {
	coded, replicated := 1, 1
	if s.w.Bits(1, 0); e.kind == usacPair {
		s.w.Bits(1, 0)
		if e.stereo != stereoParametric {
			coded = 2
		}
		if e.stereo == stereoUsual || e.stereo == stereoResidualPair {
			replicated = 2
		}
	}
	if coded == 2 {
		s.pair(index, e)
	} else {
		s.usacChannel(index, 0, e, nil, s.flag(0.4))
	}
	if e.hasReplication {
		s.fit(400, func(r *bitio.Reader) bool {
			next := s.replicators[index]
			err := next.readUSAC(r, &e.header, replicated == 2, s.isKey, s.rate)
			if err != nil || !next.isStarted {
				return false
			}
			s.replicators[index] = next
			return true
		})
	}
	if e.stereo != stereoUsual {
		s.fit(1000, func(r *bitio.Reader) bool { return e.surround.skip(r, s.isKey) == nil })
	}
}

// pair writes the data of two channels.
//
// Parameters: refer to element.
func (s *usacStream) pair(index int, e *usacElement) {
	hasShaping, isCommon := s.flag(0.4), s.flag(0.8)
	var layouts [2]*syntheticLayout
	if isCommon {
		first := s.window()
		second := first
		if !s.flag(0.7) {
			second.bands = s.bands(&second)
		}
		layouts = [2]*syntheticLayout{&first, &second}
		bands, groups := max(first.bands, second.bands), len(first.groupLengths)
		switch mode := usacStereo(s.number(2, 4)); {
		case mode == stereoSelected:
			s.noise(bands * groups)
		case mode == stereoPredicted && e.stereo == stereoUsual:
			l := layout{sequence: first.sequence, groups: groups}
			s.fit(1000, func(r *bitio.Reader) bool {
				new(stereoPredictor).read(r, &l, bands, 1, s.isKey)
				return true
			})
		}
	}
	hasFilters := [2]bool{}
	if hasShaping {
		if isCommon && s.flag(0.4) {
			s.noise(1)
			s.shaping(layouts[0])
		} else {
			s.noise(1)
			switch s.IntN(3) {
			case 0:
				s.w.Bits(1, 1)
				hasFilters = [2]bool{true, true}
			default:
				s.w.Bits(1, 0)
				hasFilters[1] = s.flag(0.5)
				hasFilters[0] = !hasFilters[1]
			}
		}
	}
	for i, l := range layouts {
		s.usacChannel(index, i, e, l, hasFilters[i])
	}
}

// window writes the windows, the number of bands and the groups of a channel.
func (s *usacStream) window() syntheticLayout {
	l := syntheticLayout{sequence: s.sequence, groupLengths: []int{1}}
	s.w.Bits(2, uint32(l.sequence))
	s.noise(1)
	tables := [2]*bandLayout{&layout1024, &layout768}
	if l.sequence == eightShort {
		tables = [2]*bandLayout{&layout128, &layout96}
	}
	table := tables[0]
	if s.isShort {
		table = tables[1]
	}
	l.starts = table.starts[s.rateIndex]
	l.bands = s.bands(&l)
	if l.sequence == eightShort {
		for range 7 {
			if s.flag(0.5) {
				l.groupLengths[len(l.groupLengths)-1]++
			} else {
				l.groupLengths = append(l.groupLengths, 1)
			}
		}
	}
	return l
}

// bands writes the number of bands and returns it.
//
// Parameters:
//   - l: the layout.
func (s *usacStream) bands(l *syntheticLayout) int {
	if l.sequence == eightShort {
		return s.number(4, len(l.starts))
	}
	return s.number(6, len(l.starts))
}

// usacChannel writes one channel.
//
// Parameters:
//   - index: the number of the element.
//   - number: the number of the channel in the element.
//   - e: the element.
//   - l: the layout from the pair, or nil.
//   - hasFilters: true if the channel has temporal noise shaping.
func (s *usacStream) usacChannel(index, number int, e *usacElement, l *syntheticLayout, hasFilters bool) {
	gain := 110 + s.IntN(20)
	s.w.Bits(8, uint32(gain))
	if e.hasNoise {
		s.noise(3 + 5)
	}
	if l == nil {
		window := s.window()
		l = &window
	}
	for i := range len(l.groupLengths) * l.bands {
		if i == 0 {
			continue
		}
		step := s.IntN(9) - 4
		if s.isWild && s.IntN(4) == 0 {
			step = s.IntN(121) - 60
		}
		next := min(max(gain+step, 60), 150)
		if s.isWild {
			next = min(max(gain+step, 0), 200)
		}
		s.scale(next - gain)
		gain = next
	}
	if hasFilters {
		s.shaping(l)
	}
	isReset := s.isKey || s.flag(0.1)
	s.spectrum(&s.readers[index][number], l, isReset)
	if l.sequence != eightShort || !s.flag(0.1) {
		if l.sequence != eightShort {
			s.w.Bits(1, 0)
		}
		return
	}
	s.noise(7)
	size := 64
	if s.isShort {
		size = 48
	}
	for range size / 8 {
		ones := s.IntN(8)
		s.w.Bits(ones+1, 1<<(ones+1)-2)
		s.noise([]int{0, 8, 12, 16, 12 + 8, 16 + 8, 12 + 16, 16 + 16}[ones])
	}
}

// spectrum writes the coefficients of a channel.
//
// Parameters:
//   - state: the state of the channel.
//   - l: the layout.
//   - isReset: true if the coefficients do not depend on the last frame.
func (s *usacStream) spectrum(state *spectrumReader, l *syntheticLayout, isReset bool) {
	windows, length := 1, 1024
	if s.isShort {
		length = 768
	}
	if l.sequence == eightShort {
		windows, length = 8, length/8
	}
	// read returns the state after all transforms, the coefficients and the position after them.
	read := func(r bitio.Reader) (next spectrumReader, spectrum [1024]float32, position int, err error) {
		next = *state
		for w := range windows {
			if err = next.read(&r, spectrum[w*length:], int(l.starts[l.bands]), length, isReset && w == 0); err != nil {
				break
			}
		}
		return next, spectrum, limitedPosition(&r), err
	}
	const size = 1 << 13
	data := make([]byte, size+8)
	for {
		for i := range data {
			data[i] = byte(s.Uint32())
		}
		next, spectrum, position, err := read(bitio.NewReader(data))
		if err != nil || position > 8*size {
			continue
		}
		// The decoder also uses some bits after the end. Their value must not have an effect.
		isCorrect := true
		for _, tail := range [2]byte{0, 0xFF} {
			w := s.w
			s.w = bitio.NewWriter(nil)
			s.copyBits(data, position)
			for range 4 {
				s.w.Bits(8, uint32(tail))
			}
			s.w.Align()
			next2, spectrum2, position2, err := read(bitio.NewReader(s.w.Bytes()))
			s.w = w
			isCorrect = isCorrect && err == nil && next2 == next && spectrum2 == spectrum && position2 == position
		}
		if isCorrect {
			s.copyBits(data, position)
			*state = next
			return
		}
	}
}

// TestUSAC compares the output for synthetic streams with that of the C version.
func TestUSAC(t *testing.T) {
	for _, tt := range usacCases {
		for seed := range uint64(4) { // Two seeds have large gains, and two seeds have damaged frames.
			t.Run(fmt.Sprint(tt.name, " ", seed), func(t *testing.T) {
				s := tt.open(8, seed)
				s.isWild, s.isDamaged = seed&1 != 0, seed&2 != 0
				const count = 30
				stream := &avcodec.Parameters{ID: avcodec.AAC, Type: avcodec.Audio, SampleRate: tt.rate, Extradata: s.config()}
				stream.Layout = avutil.DefaultLayout(s.channels())
				frames := s.frames(count)
				options := map[string]string{"target_level": "-24"}
				got := decodeAll(t, openDecoder(t, "aac", stream.Extradata, options), frames, s.isDamaged)
				size := map[int]int{0: 768, 1: 1024, 3: 2048}[tt.mode]
				if want := 4 * size * s.channels() * count; len(got) != want && !s.isDamaged {
					t.Errorf("got %d bytes, want %d", len(got), want)
				}
				file := formattest.Write(t, "matroska", formattest.File{
					Setup:   func(out *avformat.Output) { out.AddStream(*stream, avutil.Rational{Num: 1, Den: tt.rate}) },
					Packets: formattest.Packets(0, len(frames), int64(size), func(i int) ([]byte, bool) { return frames[i], true }),
				})
				path := filepath.Join(t.TempDir(), "in")
				if err := os.WriteFile(path, file, 0o666); err != nil {
					t.Fatal(err)
				}
				want := reftest.FFmpeg(t, "-cpuflags", "0", "-target_level", "-24", "-i", path, "-max_error_rate", "1", "-f", "f32le", "-")
				if tt.mode == 0 && len(got) == len(want) {
					// FFmpeg does not calculate the windows for 768 samples, and thus the samples in an overlap are zero. This
					// program has the correct windows. Only the other samples are the same.
					for i := 0; i < len(want); i += 4 {
						if binary.LittleEndian.Uint32(want[i:])<<1 == 0 {
							copy(got[i:i+4], want[i:])
						}
					}
				}
				compareOutput(t, got, want, true)
			})
		}
	}
}
