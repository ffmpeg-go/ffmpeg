// Electronic Arts ADPCM decoders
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
)

// eaFormats lists the codecs of Electronic Arts.
var eaFormats = []adpcm.Format{
	{Name: "adpcm_ea", LongName: "ADPCM Electronic Arts", Count: countEA, Decode: decodeEA},
	{
		Name: "adpcm_ea_maxis_xa", LongName: "ADPCM Electronic Arts Maxis CDROM XA",
		Count:  func(d *adpcm.Decoder, data []byte) int { return (len(data) - d.Channels()) / d.Channels() * 2 },
		Decode: decodeMaxis,
	},
	{
		Name: "adpcm_ea_r1", LongName: "ADPCM Electronic Arts R1", MaxChannels: 6, Planar: adpcm.Always,
		Count: countRevision((*adpcm.Reader).LE32, 9), Decode: decodeRevision((*adpcm.Reader).LE32, true),
	},
	{
		Name: "adpcm_ea_r2", LongName: "ADPCM Electronic Arts R2", MaxChannels: 6, Planar: adpcm.Always,
		Count: countRevision((*adpcm.Reader).LE32, 5), Decode: decodeRevision((*adpcm.Reader).LE32, false),
	},
	{
		Name: "adpcm_ea_r3", LongName: "ADPCM Electronic Arts R3", MaxChannels: 6, Planar: adpcm.Always,
		Count: countRevision((*adpcm.Reader).BE32, 5), Decode: decodeRevision((*adpcm.Reader).BE32, false),
	},
	{
		Name: "adpcm_ea_xas", LongName: "ADPCM Electronic Arts XAS", MaxChannels: 6, Planar: adpcm.Always,
		Count: func(d *adpcm.Decoder, data []byte) int {
			if len(data) < 76*d.Channels() {
				return 0
			}
			return 4 * samplesXAS
		},
		Decode: decodeXAS,
	},
	{
		Name: "adpcm_ima_ea_eacs", LongName: "ADPCM IMA Electronic Arts EACS", Count: countEACS, Decode: decodeEACS,
	},
	{
		Name: "adpcm_ima_ea_sead", LongName: "ADPCM IMA Electronic Arts SEAD",
		Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, adpcm.ExpandIMA6),
	},
}

// eaCoefficients gives the factors for the last two samples. Only the first four rows are for correct streams.
var eaCoefficients = [16][2]int{
	{0, 0}, {240, 0}, {460, -208}, {392, -220}, {0, 0}, {0, 1}, {-208, 3}, {-220, 4},
	{0, 7}, {1, 8}, {3, 10}, {4, 11}, {7, 0}, {8, -1}, {10, -3}, {11, -4},
}

// samplesEA is the number of samples in a block of an Electronic Arts file.
const samplesEA = 28

// wholeBlocks returns the number of samples from the header of a packet, without an incomplete block.
//
// Parameters:
//   - count: the number of samples from the header.
//   - available: the highest number of samples that the packet can have.
func wholeBlocks(count uint32, available int) int {
	samples := int(int32(count))
	if samples -= samples % samplesEA; samples > available {
		return 0
	}
	return samples
}

// expandEA converts a code to a sample.
//
// Parameters:
//   - s: the state of the channel. The fields for the factors must be set.
//   - code: the code of 4 bits.
//   - shift: the number of bits to move the code.
//   - rounding: the number to add before the division.
func expandEA(s *adpcm.State, code, shift, rounding int) int16 {
	sample := adpcm.SignExtend(code, 4)<<shift + s.Sample1*s.Coeff1 + s.Sample2*s.Coeff2 + rounding
	s.Sample2, s.Sample1 = s.Sample1, adpcm.Clip16(sample>>8)
	return int16(s.Sample1)
}

// setCoefficients selects the factors of a channel.
//
// Parameters:
//   - s: the state of the channel.
//   - row: the row in the table.
func setCoefficients(s *adpcm.State, row int) {
	s.Coeff1, s.Coeff2 = eaCoefficients[row][0], eaCoefficients[row][1]
}

// These numbers are for the calculation of [expandEA].
const highestShiftEA, halfEA = 20, 128

// countEA returns the number of samples in a packet of the first codec.
func countEA(d *adpcm.Decoder, data []byte) int {
	in := adpcm.Reader{Data: data}
	return wholeBlocks(in.LE32(), (len(data)-12)/(15*d.Channels())*samplesEA)
}

// decodeEA reads a packet of the first codec. It has a header of 12 bytes, and then blocks of 15 bytes for each channel.
func decodeEA(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	in.Skip(4)
	states := d.States[:len(out)]
	for c := range 2 {
		d.States[c].Sample1, d.States[c].Sample2 = in.LE16(), in.LE16()
	}
	for start := 0; start < len(out[0]); start += samplesEA {
		header := in.Byte()
		setCoefficients(&states[0], header>>4)
		if len(states) == 2 {
			setCoefficients(&states[1], header&15)
			header = in.Byte()
			for n := start; n < start+samplesEA; n++ {
				codes := in.Byte()
				out[0][n] = expandEA(&states[0], codes>>4, highestShiftEA-header>>4, halfEA)
				out[1][n] = expandEA(&states[1], codes, highestShiftEA-header&15, halfEA)
			}
			continue
		}
		adpcm.Codes(in, &states[0], out[0][start:][:samplesEA], true, func(s *adpcm.State, code int) int16 {
			return expandEA(s, code, highestShiftEA-header&15, halfEA)
		})
	}
	in.Skip(4 - len(out)) // The bytes at the end are zero.
	return nil
}

// decodeMaxis reads a packet of a Maxis game. It has a header with one byte for each channel.
func decodeMaxis(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	var shifts [2]int
	for c := range out {
		header := in.Byte()
		setCoefficients(&d.States[c], header>>4)
		shifts[c] = highestShiftEA - header&15
	}
	for n := 0; n+1 < len(out[0]); n += 2 {
		for c, track := range out {
			codes := in.Byte()
			track[n] = expandEA(&d.States[c], codes>>4, shifts[c], halfEA)
			track[n+1] = expandEA(&d.States[c], codes, shifts[c], halfEA)
		}
	}
	in.End()
	return nil
}

// countRevision returns the function that calculates the number of samples in a packet of the codecs R1 to R3.
//
// Parameters:
//   - read32: reads a number with the byte order of the format.
//   - header: the number of bytes in the header of each channel.
func countRevision(read32 func(*adpcm.Reader) uint32, header int) func(*adpcm.Decoder, []byte) int {
	return func(d *adpcm.Decoder, data []byte) int {
		in, channels := adpcm.Reader{Data: data}, d.Channels()
		available := (len(data) - (4 + header*channels)) * 2 / channels
		return wholeBlocks(read32(&in), available-available%samplesEA)
	}
}

// decodeRevision returns the function that reads a packet of the codecs R1 to R3. The header has the position of each channel.
// The order of the channels is:
//   - 2 channels: left, right.
//   - 4 channels: left, rear left, right, rear right.
//   - 6 channels: left, center, right, rear left, rear right, low frequencies.
//
// Parameters:
//   - read32: reads a number with the byte order of the format.
//   - hasSamples: true if the data of a channel starts with the last two samples.
func decodeRevision(read32 func(*adpcm.Reader) uint32, hasSamples bool) adpcm.Decoding {
	const uncompressed = 0xEE
	return func(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
		in.Skip(4)
		var positions [6]int
		for c := range out {
			positions[c] = int(int32(read32(in) + uint32(len(out)+1)*4))
		}
		for c, track := range out {
			in.Seek(positions[c])
			s := &d.States[c]
			if hasSamples {
				s.Sample1, s.Sample2 = in.LE16(), in.LE16()
			}
			for ; len(track) > 0; track = track[samplesEA:] {
				header := in.Byte()
				if header == uncompressed {
					s.Sample1, s.Sample2 = in.BE16(), in.BE16()
					for n := range samplesEA {
						track[n] = int16(in.BE16())
					}
					continue
				}
				setCoefficients(s, header>>4)
				adpcm.Codes(in, s, track[:samplesEA], true, func(s *adpcm.State, code int) int16 {
					return expandEA(s, code, highestShiftEA-header&15, 0)
				})
			}
		}
		in.End()
		return nil
	}
}

// samplesXAS is the number of samples in a row of an XAS block.
const samplesXAS = 32

// decodeXAS reads one block of each channel. A block has four rows of 32 samples, and the bytes of the rows alternate.
func decodeXAS(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for _, track := range out {
		var rows [4]adpcm.State
		var shifts [4]int
		for i := range rows {
			s := &rows[i]
			first, second := in.LE16(), in.LE16()
			setCoefficients(s, first&15)
			shifts[i] = highestShiftEA - second&15
			s.Sample2, s.Sample1 = first&^15, second&^15
			track[i*samplesXAS], track[i*samplesXAS+1] = int16(s.Sample2), int16(s.Sample1)
		}
		for n := 2; n < samplesXAS; n += 2 {
			for i := range rows {
				codes := in.Byte()
				pair := track[i*samplesXAS+n:][:2]
				pair[0] = expandEA(&rows[i], codes>>4, shifts[i], halfEA)
				pair[1] = expandEA(&rows[i], codes, shifts[i], halfEA)
			}
		}
	}
	return nil
}

// countEACS returns the number of samples in an EACS packet.
func countEACS(d *adpcm.Decoder, data []byte) int {
	in, channels := adpcm.Reader{Data: data}, d.Channels()
	count := int(int32(in.LE32()))
	if count > (len(data)-(4+8*channels))*2/channels {
		return 0
	}
	return count
}

// decodeEACS reads an EACS packet. All indexes are before the predictors.
func decodeEACS(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	in.Skip(4)
	readIndex := adpcm.Header(func(in *adpcm.Reader, s *adpcm.State) { s.Index = int(int16(in.LE32())) })
	if err := readIndex.Read(d, in); err != nil {
		return err
	}
	const limit = 1 << 16
	for c := range out {
		s := &d.States[c]
		if s.Predictor = int(int32(in.LE32())); max(s.Predictor, -s.Predictor) > limit {
			return adpcm.ErrPacket
		}
	}
	adpcm.Alternate(d, in, out, true, adpcm.ExpandIMA)
	return nil
}
