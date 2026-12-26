// ADPCM decoders for games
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
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// afcCoefficients gives the factors for the last two samples in AFC audio.
var afcCoefficients = [16][2]int{
	{0, 0}, {2048, 0}, {0, 2048}, {1024, 1024}, {4096, -2048}, {3584, -1536}, {3072, -1024}, {4608, -2560},
	{4200, -2248}, {4800, -2300}, {5120, -3072}, {2048, -2048}, {1024, -1024}, {-1024, 1024}, {-1024, 0}, {-2048, 0},
}

// expandPredicted reads samples that use the last two samples for the prediction. The high bits of a byte are first.
//
// Parameters:
//   - in: the packet.
//   - s: the state of the channel.
//   - out: the memory for the samples.
//   - factors: the factors for the last two samples, multiplied by 2048.
//   - shift: the number of bits to move a code.
func expandPredicted(in *adpcm.Reader, s *adpcm.State, out []int16, factors [2]int, shift int) {
	code := 0
	for n := range out {
		if code <<= 4; n&1 == 0 {
			code = in.Byte()
		}
		prediction := (s.Sample1*factors[0] + s.Sample2*factors[1]) >> 11
		s.Sample2, s.Sample1 = s.Sample1, adpcm.Clip16(prediction+adpcm.SignExtend(code>>4, 4)<<shift)
		out[n] = int16(s.Sample1)
	}
}

// decodeAFC reads a packet with groups of 9 bytes for 16 samples.
func decodeAFC(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const samples = 16
	groups, blocks := len(out[0])/samples, 1
	distance := samples // The distance between two blocks.
	if x := d.Stream.Extradata; len(x) == 1 && x[0] != 0 {
		groups, blocks = int(x[0])/samples, len(out[0])/int(x[0])
	}
	for block := range blocks {
		for c, track := range out {
			for group := range groups {
				header := in.Byte()
				start := block*distance + group*samples
				if start+samples > len(track) {
					break
				}
				expandPredicted(in, &d.States[c], track[start:][:samples], afcCoefficients[header&15], header>>4)
			}
		}
	}
	in.End()
	return nil
}

// These are the sizes of a frame of THP audio.
const frameSizeTHP, samplesTHP = 8, 14

// countTHP returns the function that calculates the number of samples in a THP packet.
//
// Parameters:
//   - read32: reads a number with the byte order of the format.
func countTHP(read32 func(*adpcm.Reader) uint32) func(*adpcm.Decoder, []byte) int {
	return func(d *adpcm.Decoder, data []byte) int {
		channels := d.Channels()
		if len(d.Stream.Extradata) > 0 {
			return len(data) * samplesTHP / (frameSizeTHP * channels)
		}
		in := adpcm.Reader{Data: data, Position: min(4, len(data))}
		count := int(int32(read32(&in)))
		size := (len(data) - (8 + 36*channels)) / channels
		available := size / frameSizeTHP * samplesTHP
		if rest := size % frameSizeTHP; rest > 1 {
			available += (rest - 1) * 2
		}
		if count > available {
			return 0
		}
		return count
	}
}

// decodeTHP returns the function that reads a THP packet. The factors are in the packet or in the header of the file.
//
// Parameters:
//   - read16: reads a number with the byte order of the format.
func decodeTHP(read16 func(*adpcm.Reader) int) adpcm.Decoding {
	return func(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
		table, isInFile := in, len(d.Stream.Extradata) > 0
		if isInFile {
			table = &adpcm.Reader{Data: d.Stream.Extradata}
			if table.Left() < 32*len(out) {
				return adpcm.ErrPacket
			}
		} else {
			in.Skip(8)
		}
		var factors [14][8][2]int
		for c := range out {
			for i := range factors[c] {
				factors[c][i] = [2]int{read16(table), read16(table)}
			}
		}
		if !isInFile {
			for c := range out {
				first, second := read16(in), read16(in)
				if s := &d.States[c]; !d.HasState {
					s.Sample1, s.Sample2 = first, second
				}
			}
			d.HasState = true
		}
		for c, track := range out {
			for start := 0; start < len(track); start += samplesTHP {
				header := in.Byte()
				expandPredicted(in, &d.States[c], track[start:min(start+samplesTHP, len(track))], factors[c][header>>4&7], header&15)
			}
		}
		return nil
	}
}

// countPlayStation returns the number of samples in blocks of 16 bytes.
func countPlayStation(d *adpcm.Decoder, data []byte) int {
	return len(data) / (16 * d.Channels()) * samplesPlayStation
}

// samplesPlayStation is the number of samples in a block of a PlayStation file.
const samplesPlayStation = 28

// decodePlayStation reads a PlayStation packet. Each channel has a number of blocks, and then the next channel follows.
func decodePlayStation(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	size := max(d.Stream.BlockAlign, 16*len(out))
	samples := samplesPlayStation * size / (16 * len(out))
	for start := 0; start+samples <= len(out[0]); start += samples {
		for c, track := range out {
			for block := start; block < start+samples; block += samplesPlayStation {
				if err := adpcm.ExpandPlayStation(in, &d.States[c], track[block:][:samplesPlayStation], true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// decodeDTK reads blocks of 32 bytes. The low bits of a byte are for the left channel. The samples of the state have 6 more bits
// than the samples of the frame.
func decodeDTK(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c, track := range out {
		s := &d.States[c]
		in.Seek(0)
		for ; len(track) > 0; track = track[samplesPlayStation:] {
			in.Skip(c)
			header := in.Byte()
			in.Skip(3 - c)
			var factors [2]int
			if filter := header >> 4; filter < 4 {
				factors = adpcm.XACoefficients[filter]
			}
			for n := range samplesPlayStation {
				prediction := (s.Sample1*factors[0] + s.Sample2*factors[1] + 32) >> 6
				prediction = min(max(prediction, -1<<21), 1<<21-1)
				code := adpcm.SignExtend(in.Byte()>>(4*c), 4)
				sample := code<<12>>(header&15)<<6 + prediction
				track[n] = int16(adpcm.Clip16(sample >> 6))
				s.Sample2, s.Sample1 = s.Sample1, sample
			}
		}
	}
	return nil
}

// decodeXA reads the sound groups of a CD-ROM XA file. A group has 128 bytes: 16 bytes for the headers, and 28 samples for
// each of 8 units. In stereo files, the units alternate between the channels.
func decodeXA(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const samples, units, size = 28, 8, 128
	channels := len(out)
	for start := 0; in.Left() >= size; start += samples * units / channels {
		group := in.Take(size)
		for unit := range units {
			c := unit % channels
			s, header := &d.States[c], int(group[4+unit])
			filter, shift := header>>4, 12-header&15
			if shift < 0 && unit%2 == 1 || filter >= len(adpcm.XACoefficients) {
				filter = 0
			}
			shift = max(shift, 0)
			factors := adpcm.XACoefficients[filter]
			track := out[c][start+unit/channels*samples:][:samples]
			for n := range track {
				code := int(group[16+unit/2+4*n]) >> (4 * (unit % 2))
				sample := adpcm.SignExtend(code, 4)<<shift + (s.Sample1*factors[0]+s.Sample2*factors[1]+32)>>6
				s.Sample2, s.Sample1 = s.Sample1, adpcm.Clip16(sample)
				track[n] = int16(s.Sample1)
			}
		}
	}
	in.End()
	return nil
}

// decodeXMD reads blocks of 21 bytes. Each block has 32 samples of one channel. The samples are not limited to 16 bits.
func decodeXMD(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const samples = 32
	for start := 0; start < len(out[0]); start += samples {
		for _, track := range out {
			block := track[start:][:samples]
			block[0], block[1] = int16(in.LE16()), int16(in.LE16())
			scale := in.LE16() & 0xFFFF
			for n := 2; n < samples; n += 2 {
				code := in.Byte()
				for i, code := range [...]int{code & 15, code >> 4} {
					prediction := (int(block[n+i-1])*3667 - int(block[n+i-2])*1642) >> 11
					block[n+i] = int16(adpcm.SignExtend(code, 4)*scale + prediction)
				}
			}
		}
	}
	in.End()
	return nil
}

// mtafSteps gives the difference for each code without its sign.
var mtafSteps = [32][8]int16{
	{1, 5, 9, 13, 16, 20, 24, 28},
	{2, 6, 11, 15, 20, 24, 29, 33},
	{2, 7, 13, 18, 23, 28, 34, 39},
	{3, 9, 15, 21, 28, 34, 40, 46},
	{3, 11, 18, 26, 33, 41, 48, 56},
	{4, 13, 22, 31, 40, 49, 58, 67},
	{5, 16, 26, 37, 48, 59, 69, 80},
	{6, 19, 31, 44, 57, 70, 82, 95},
	{7, 22, 38, 53, 68, 83, 99, 114},
	{9, 27, 45, 63, 81, 99, 117, 135},
	{10, 32, 53, 75, 96, 118, 139, 161},
	{12, 38, 64, 90, 115, 141, 167, 193},
	{15, 45, 76, 106, 137, 167, 198, 228},
	{18, 54, 91, 127, 164, 200, 237, 273},
	{21, 65, 108, 152, 195, 239, 282, 326},
	{25, 77, 129, 181, 232, 284, 336, 388},
	{30, 92, 153, 215, 276, 338, 399, 461},
	{36, 109, 183, 256, 329, 402, 476, 549},
	{43, 130, 218, 305, 392, 479, 567, 654},
	{52, 156, 260, 364, 468, 572, 676, 780},
	{62, 186, 310, 434, 558, 682, 806, 930},
	{73, 221, 368, 516, 663, 811, 958, 1106},
	{87, 263, 439, 615, 790, 966, 1142, 1318},
	{104, 314, 523, 733, 942, 1152, 1361, 1571},
	{124, 374, 623, 873, 1122, 1372, 1621, 1871},
	{148, 445, 743, 1040, 1337, 1634, 1932, 2229},
	{177, 531, 885, 1239, 1593, 1947, 2301, 2655},
	{210, 632, 1053, 1475, 1896, 2318, 2739, 3161},
	{251, 753, 1255, 1757, 2260, 2762, 3264, 3766},
	{299, 897, 1495, 2093, 2692, 3290, 3888, 4486},
	{356, 1068, 1781, 2493, 3206, 3918, 4631, 5343},
	{424, 1273, 2121, 2970, 3819, 4668, 5516, 6365},
}

// expandMTAF is the [adpcm.Expander] for MTAF files.
func expandMTAF(s *adpcm.State, code int) int16 {
	difference := int(mtafSteps[s.Step][code&7])
	if code&8 != 0 {
		difference = -difference
	}
	s.Predictor = adpcm.Clip16(s.Predictor + difference)
	s.Step = min(max(s.Step+int(adpcm.IndexChanges[code&15]), 0), len(mtafSteps)-1)
	return int16(s.Predictor)
}

// decodeMTAF reads a packet with pairs of channels. Each pair has a header of 16 bytes.
func decodeMTAF(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c := 0; c < len(out); c += 2 {
		left, right := &d.States[c], &d.States[c+1]
		in.Skip(4)
		left.Step, right.Step = in.LE16()&31, in.LE16()&31
		left.Predictor = in.LE16()
		in.Skip(2)
		right.Predictor = in.LE16()
		in.Skip(2)
		adpcm.Codes(in, left, out[c], false, expandMTAF)
		adpcm.Codes(in, right, out[c+1], false, expandMTAF)
	}
	return nil
}

// These tables are for [expandRhetorex]. The last row of the first one is not for correct streams.
var (
	rhetorexSteps = [16][8]int16{
		{40, 130, 232, 350, 493, 673, 927, 1382},
		{60, 195, 348, 526, 740, 1010, 1391, 2074},
		{85, 277, 494, 745, 1048, 1431, 1971, 2938},
		{121, 391, 697, 1052, 1480, 2021, 2782, 4148},
		{176, 570, 1017, 1535, 2158, 2947, 4058, 6050},
		{257, 831, 1482, 2236, 3145, 4295, 5913, 8815},
		{373, 1206, 2151, 3245, 4564, 6232, 8579, 12791},
		{534, 1728, 3082, 4649, 6538, 8928, 12290, 18323},
		{782, 2527, 4507, 6798, 9560, 13055, 17971, 26793},
		{1115, 3603, 6426, 9692, 13631, 18614, 25623, 32767},
		{1620, 5233, 9334, 14078, 19799, 27036, 32767, 32767},
		{2361, 7630, 13608, 20526, 28866, 32767, 32767, 32767},
		{3447, 11136, 19860, 29955, 32767, 32767, 32767, 32767},
		{4865, 15717, 28031, 32767, 32767, 32767, 32767, 32767},
		{6888, 22255, 32767, 32767, 32767, 32767, 32767, 32767},
		{-10336, 32144, 5984, -24288, 4752, 24112, 24688, -26336},
	}
	rhetorexIndex = [8]int{
		-83, -55, -27, 163, 374, 677, 1864, 3408}
)

// expandRhetorex is the [adpcm.Expander] for the codec of Rhetorex. The factors for the prediction change with each sample.
func expandRhetorex(s *adpcm.State, code int) int16 {
	size := code & 7
	difference := int(rhetorexSteps[s.Index>>11&15][size])
	if code&8 != 0 {
		difference = -difference
	}
	sample := adpcm.Clip16(s.Predictor + difference)
	// adapt changes a factor.
	adapt := func(factor, last, offset int) int {
		v := 32768*factor + difference>>1*last
		return adpcm.Clip16((v - v>>7&^0xFF + offset) >> 15)
	}
	s.Coeff1 = adapt(s.Coeff1, s.Sample2, 0)
	s.Coeff2 = adapt(s.Coeff2, s.Sample1, 1<<23)
	s.Predictor = adpcm.Clip16((s.Coeff1*s.Sample1 + s.Coeff2*sample) >> 15)
	s.Sample2, s.Sample1 = s.Sample1, sample
	index := int(int32(64512*s.Index + 65536*rhetorexIndex[size]))
	s.Index = int(int16(max(index, -index) >> 16))
	return int16(sample)
}

// argoSamples is the number of samples in a block of an Argonaut Games file.
const argoSamples = 32

// decodeArgo reads blocks that contain 17 bytes for each channel. The first byte has the shift and the type of the prediction.
func decodeArgo(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for start := 0; start < len(out[0]); start += argoSamples {
		for c, track := range out {
			header := in.Byte()
			adpcm.Codes(in, &d.States[c], track[start:][:argoSamples], true, func(s *adpcm.State, code int) int16 {
				return adpcm.ExpandArgo(s, code, header>>4+2, header&4 != 0)
			})
		}
	}
	return nil
}

// sanyoSteps describes how the Sanyo codecs use a code. A code without its sign selects the row.
type sanyoSteps struct {
	add      func(step int) int // The difference.
	next     func(step int) int // The new size of the step.
	negative func(step int) int // The difference if the code is negative. Nil if it is the same.
}

// times returns a function that multiplies the size of a step by a number of halves.
//
// Parameters:
//   - halves: the number.
func times(halves int) func(int) int { return func(step int) int { return halves * step >> 1 } }

// quarters returns a function that multiplies the size of a step by a number of quarters.
//
// Parameters:
//   - count: the number.
func quarters(count int) func(int) int { return func(step int) int { return count * step >> 2 } }

// sanyo3 and sanyo4 are the tables for codes of 3 and 4 bits.
var (
	sanyo3 = []sanyoSteps{
		{add: times(0), next: quarters(3)},
		{add: times(2), next: func(step int) int { return (4*step - step>>1) >> 2 }},
		{add: times(4), next: func(step int) int { return (step>>1 + 2*step) >> 1 }},
		{add: func(step int) int { return 4*step - step>>1 }, next: times(4)},
		{add: times(11), next: times(6)},
	}
	sanyo4 = []sanyoSteps{
		{add: times(0), next: quarters(3)},
		{add: times(2), next: quarters(3)},
		{add: times(4), next: times(2)},
		{add: times(6), next: times(2)},
		{add: times(8), next: times(2)},
		{add: times(11), next: func(step int) int { return step + step>>2 }},
		{add: times(15), next: times(4)},
		{add: times(21), next: func(step int) int { return step>>1 + 2*step }, negative: times(19)},
		{add: times(25), next: times(10)},
	}
)

// nextStepSanyo5 returns the new size of the step for a code of 5 bits.
//
// Parameters:
//   - step: the size of the step.
//   - size: the code without its sign.
func nextStepSanyo5(step, size int) int {
	switch size {
	case 0:
		return step + step>>2 - step>>1
	case 1, 2, 3:
		return step + step>>3 - step>>2
	case 4, 5:
		return step + step>>4 - step>>3
	case 6:
		return step
	case 7:
		return step + step>>3
	case 8:
		return step + step>>2
	case 9:
		return step + step>>1
	case 10:
		return 2*step - step>>3
	case 11:
		return 2*step + step>>3
	case 12:
		return 2*step + step>>1 - step>>3
	case 13:
		return 3*step - step>>2
	case 14:
		return 3 * step
	}
	return 7 * step >> 1
}

// decodeSanyo reads a packet of a Sanyo recorder. A code has 3 to 5 bits.
func decodeSanyo(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c := range out {
		d.States[c].Predictor, d.States[c].Step = in.LE16(), in.LE16()
	}
	size := d.Stream.BitsPerCodedSample
	highestStep := [...]int{7281, 2621, 1024}[size-3]
	sign := 1 << (size - 1)
	r := bitio.NewLittleReader(in.Data[in.Position:])
	for n := range out[0] {
		for c, track := range out {
			s, code := &d.States[c], int(r.Bits(size))
			isNegative := code&sign != 0
			if isNegative {
				code = 2*sign - code // The magnitude.
			}
			difference, next := 0, 0
			if size == 5 {
				difference, next = code*s.Step, nextStepSanyo5(s.Step, code)
			} else {
				table := sanyo3
				if size == 4 {
					table = sanyo4
				}
				row := &table[code]
				difference, next = row.add(s.Step), row.next(s.Step)
				if isNegative && row.negative != nil {
					difference = row.negative(s.Step)
				}
			}
			if isNegative {
				difference = -difference
			}
			s.Predictor, s.Step = adpcm.Clip16(s.Predictor+difference), min(max(next, 1), highestStep)
			track[n] = int16(s.Predictor)
		}
	}
	r.Align()
	in.Skip(r.Position() / 8)
	return nil
}

// countSoundBlaster returns the function that calculates the number of samples in a Sound Blaster Pro packet. The first packet
// starts with one sample of 8 bits for each channel.
//
// Parameters:
//   - samplesPerByte: the number of codes in a byte.
func countSoundBlaster(samplesPerByte int) func(*adpcm.Decoder, []byte) int {
	return func(d *adpcm.Decoder, data []byte) int {
		size, channels, first := len(data), d.Channels(), 0
		if !d.HasState {
			if size < channels {
				return 0
			}
			first, size = 1, size-channels
		}
		return first + size*samplesPerByte/channels
	}
}

// decodeSoundBlaster returns the function that reads a Sound Blaster Pro packet.
//
// Parameters:
//   - samplesPerByte: the number of codes in a byte.
func decodeSoundBlaster(samplesPerByte int) adpcm.Decoding {
	return func(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
		channels, k := len(out), 0
		if !d.HasState {
			for ; k < channels; k++ {
				out.Put(k, int16(128*(in.Byte()-128)))
			}
			d.HasState = true
		}
		left, right := &d.States[0], &d.States[channels-1]
		for rest := channels*len(out[0]) - k; rest >= samplesPerByte; rest -= samplesPerByte {
			code := in.Byte()
			switch samplesPerByte {
			case 2:
				out.Put(k, expandSoundBlaster(left, code>>4, 4, 0))
				out.Put(k+1, expandSoundBlaster(right, code&15, 4, 0))
			case 3: // FFmpeg uses one state for the two channels.
				out.Put(k, expandSoundBlaster(left, code>>5, 3, 0))
				out.Put(k+1, expandSoundBlaster(left, code>>2&7, 3, 0))
				out.Put(k+2, expandSoundBlaster(left, code&3, 2, 0))
			case 4:
				out.Put(k, expandSoundBlaster(left, code>>6, 2, 2))
				out.Put(k+1, expandSoundBlaster(right, code>>4&3, 2, 2))
				out.Put(k+2, expandSoundBlaster(left, code>>2&3, 2, 2))
				out.Put(k+3, expandSoundBlaster(right, code&3, 2, 2))
			}
			k += samplesPerByte
		}
		return nil
	}
}

// expandSoundBlaster converts a code to a sample.
//
// Parameters:
//   - s: the state of the channel.
//   - code: the code.
//   - size: the number of bits.
//   - shift: the number of bits to move the difference.
func expandSoundBlaster(s *adpcm.State, code, size, shift int) int16 {
	sign := 1 << (size - 1)
	magnitude := code & (sign - 1)
	difference := magnitude << (7 + s.Step + shift)
	if code&sign != 0 {
		difference = -difference
	}
	s.Predictor = min(max(s.Predictor+difference, -16384), 16256)
	if magnitude >= 2*size-3 && s.Step < 3 {
		s.Step++
	} else if magnitude == 0 && s.Step > 0 {
		s.Step--
	}
	return int16(s.Predictor)
}

// zorkChanges gives the change of the step index for [expandZork].
var zorkChanges = [8]int8{-1, -1, -1, 1, 4, 7, 10, 12}

// expandZork is the [adpcm.Expander] for the game Zork. A code has 8 bits.
func expandZork(s *adpcm.State, code int) int16 {
	step, difference := int(adpcm.Steps[s.Index]), 0
	for bit := range 7 {
		if code&(0x40>>bit) != 0 {
			difference += step >> bit
		}
	}
	if code&0x80 != 0 {
		difference = -difference
	}
	s.Predictor = adpcm.Clip16(s.Predictor + difference)
	s.Index = min(max(s.Index+int(zorkChanges[code>>4&7]), 0), adpcm.LastIndex)
	return int16(s.Predictor)
}
