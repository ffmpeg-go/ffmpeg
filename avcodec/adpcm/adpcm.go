// ADPCM decoders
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

// Package adpcm contains the ADPCM decoders and encoders. Most of them are for the files of games.
//
// Refer to the package internal/adpcm for the parts that the codecs have in common. The module gpl has the other decoders.
package adpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	adpcm.Register(imaFormats)
	adpcm.Register(eaFormats)
	adpcm.Register([]adpcm.Format{
		{
			Name: "adpcm_4xm", LongName: "ADPCM 4X Movie", Planar: adpcm.Always,
			Count: adpcm.Halves(4), Decode: decode4XM,
		},
		{
			Name: "adpcm_afc", LongName: "ADPCM Nintendo Gamecube AFC", MaxChannels: 6, Planar: adpcm.Always,
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / (9 * d.Channels()) * 16 },
			Decode: decodeAFC,
		},
		{
			Name: "adpcm_agm", LongName: "ADPCM AmuseGraphics Movie", Count: adpcm.Halves(4), Decode: decodeAGM,
		},
		{
			Name: "adpcm_aica", LongName: "ADPCM Yamaha AICA", Planar: adpcm.Always,
			Count: adpcm.Halves(0), Decode: adpcm.Blocks(nil, 0, false, expandYamaha),
		},
		{
			Name: "adpcm_argo", LongName: "ADPCM Argonaut Games", Planar: adpcm.Always,
			Check: func(p *avcodec.Parameters) error {
				return check(p.BitsPerCodedSample == 4 && p.BlockAlign == 17*p.Layout.Channels)
			},
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / d.Stream.BlockAlign * argoSamples },
			Decode: decodeArgo,
		},
		{
			Name: "adpcm_ct", LongName: "ADPCM Creative Technology",
			Reset: func(d *adpcm.Decoder) { d.States[0].Step, d.States[1].Step = lowestStepCT, lowestStepCT },
			Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, expandCT),
		},
		{
			Name: "adpcm_dtk", LongName: "ADPCM Nintendo Gamecube DTK", MinChannels: 2, Planar: adpcm.Always,
			Count: countPlayStation, Decode: decodeDTK,
		},
		{
			Name: "adpcm_ms", LongName: "ADPCM Microsoft", MaxChannels: 6,
			Planar: func(d *adpcm.Decoder) bool { return d.Channels() > 2 },
			Count:  adpcm.AlignedHalves(6), Decode: decodeMS,
		},
		{
			Name: "adpcm_mtaf", LongName: "ADPCM MTAF", MinChannels: 2, MaxChannels: 8, Planar: adpcm.Always,
			Check: func(p *avcodec.Parameters) error { return check(p.Layout.Channels%2 == 0) },
			Count: adpcm.AlignedHalves(8), Decode: decodeMTAF,
		},
		{
			Name: "adpcm_psx", LongName: "ADPCM Playstation", MaxChannels: 8, Planar: adpcm.Always,
			Check: func(p *avcodec.Parameters) error { return check(p.BlockAlign%(16*p.Layout.Channels) == 0) },
			Count: countPlayStation, Decode: decodePlayStation,
		},
		{
			Name: "adpcm_rhetorex", LongName: "ADPCM Rhetorex", MaxChannels: 1,
			Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, expandRhetorex),
		},
		{
			Name: "adpcm_sanyo", LongName: "ADPCM Sanyo", Planar: adpcm.Always,
			Check: func(p *avcodec.Parameters) error {
				return check(p.BitsPerCodedSample >= 3 && p.BitsPerCodedSample <= 5)
			},
			Count: func(d *adpcm.Decoder, data []byte) int {
				if len(d.Stream.Extradata) != 2 {
					return 0
				}
				return int(binary.LittleEndian.Uint16(d.Stream.Extradata))
			},
			Decode: decodeSanyo,
		},
		{
			Name: "adpcm_sbpro_2", LongName: "ADPCM Sound Blaster Pro 2-bit", Count: countSoundBlaster(4), Decode: decodeSoundBlaster(4),
		},
		{
			Name: "adpcm_sbpro_3", LongName: "ADPCM Sound Blaster Pro 2.6-bit", Count: countSoundBlaster(3), Decode: decodeSoundBlaster(3),
		},
		{
			Name: "adpcm_sbpro_4", LongName: "ADPCM Sound Blaster Pro 4-bit", Count: countSoundBlaster(2), Decode: decodeSoundBlaster(2),
		},
		{
			Name: "adpcm_swf", LongName: "ADPCM Shockwave Flash", Count: countSWF, Decode: decodeSWF,
		},
		{
			Name: "adpcm_thp", LongName: "ADPCM Nintendo THP", MaxChannels: 14, Planar: adpcm.Always,
			Count: countTHP((*adpcm.Reader).BE32), Decode: decodeTHP((*adpcm.Reader).BE16),
		},
		{
			Name: "adpcm_thp_le", LongName: "ADPCM Nintendo THP (little-endian)", MaxChannels: 14, Planar: adpcm.Always,
			Count: countTHP((*adpcm.Reader).LE32), Decode: decodeTHP((*adpcm.Reader).LE16),
		},
		{
			Name: "adpcm_xa", LongName: "ADPCM CDROM XA", Planar: adpcm.Always,
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / 128 * 224 / d.Channels() },
			Decode: decodeXA,
		},
		{
			Name: "adpcm_xmd", LongName: "ADPCM Konami XMD", Planar: adpcm.Always,
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / (21 * d.Channels()) * 32 },
			Decode: decodeXMD,
		},
		{
			Name: "adpcm_yamaha", LongName: "ADPCM Yamaha",
			Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, false, expandYamaha),
		},
		{
			Name: "adpcm_zork", LongName: "ADPCM Zork",
			Check:  func(p *avcodec.Parameters) error { return check(p.BitsPerCodedSample == 8) },
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / d.Channels() },
			Decode: adpcm.Bytes(expandZork),
		},
	})
}

// check returns an error if the format of a stream is not correct.
//
// Parameters:
//   - isCorrect: true if the format is correct.
func check(isCorrect bool) error {
	if !isCorrect {
		return adpcm.ErrPacket
	}
	return nil
}

// decode4XM reads a packet of a 4X Movie file. All predictors are before the indexes.
func decode4XM(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c := range out {
		d.States[c].Predictor = in.LE16()
	}
	readIndex := adpcm.Header(func(in *adpcm.Reader, s *adpcm.State) { s.Index = in.LE16() })
	if err := readIndex.Read(d, in); err != nil {
		return err
	}
	adpcm.ReadBlocks(d, in, out, 0, false, adpcm.ExpandIMA4)
	return nil
}

// decodeAGM reads a packet of an AmuseGraphics Movie file.
func decodeAGM(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c := range out {
		d.States[c].Predictor = in.LE16()
	}
	for c := range out {
		d.States[c].Step = in.LE16()
	}
	adpcm.Alternate(d, in, out, false, expandAGM)
	return nil
}

// agmScales gives the new size of a step for each code, in units of 1/64.
var agmScales = [8]int{0x39, 0x39, 0x39, 0x39, 0x4d, 0x66, 0x80, 0x99}

// expandAGM is the [adpcm.Expander] for AmuseGraphics Movie files.
func expandAGM(s *adpcm.State, code int) int16 {
	size := code & 7
	difference := (2*size + 1) * s.Step
	if difference < 0 {
		difference += 7
	}
	if difference >>= 3; code&8 != 0 {
		difference = -difference
	}
	s.Predictor = min(max(s.Predictor+difference, -32767), 32767)
	step := s.Step * agmScales[size]
	if step < 0 {
		step += 63
	}
	s.Step = min(max(step>>6, lowestStepYamaha), highestStepYamaha)
	return int16(s.Predictor)
}

// These are the limits for the size of a step in the Yamaha codecs.
const lowestStepYamaha, highestStepYamaha = 127, 24576

// expandYamaha is the [adpcm.Expander] for the Yamaha codecs.
func expandYamaha(s *adpcm.State, code int) int16 {
	if s.Step == 0 {
		s.Predictor, s.Step = 0, lowestStepYamaha
	}
	s.Predictor = adpcm.Clip16(s.Predictor + s.Step*int(adpcm.YamahaDifferences[code&15])/8)
	s.Step = min(max(s.Step*int(adpcm.YamahaScales[code&15])>>8, lowestStepYamaha), highestStepYamaha)
	return int16(s.Predictor)
}

// lowestStepCT is the lowest size of a step for [expandCT].
const lowestStepCT = 511

// expandCT is the [adpcm.Expander] for the codec of Creative Technology.
func expandCT(s *adpcm.State, code int) int16 {
	difference := (2*(code&7) + 1) * s.Step >> 3
	if code&8 != 0 {
		difference = -difference
	}
	s.Predictor = adpcm.Clip16(s.Predictor*254>>8 + difference)
	s.Step = min(max(int(adpcm.Adaptation[code&7])*s.Step>>8, lowestStepCT), 32767)
	return int16(s.Predictor)
}

// These are the limits for the size of a step in the Microsoft codec.
const lowestStepMS, highestStepMS = 16, (1<<31 - 1) / 768

// expandMS is the [adpcm.Expander] for the Microsoft codec.
func expandMS(s *adpcm.State, code int) int16 {
	predictor := (s.Sample1*s.Coeff1 + s.Sample2*s.Coeff2) / 64
	s.Sample2, s.Sample1 = s.Sample1, adpcm.Clip16(predictor+adpcm.SignExtend(code, 4)*s.Step)
	s.Step = min(max(int(adpcm.Adaptation[code&15])*s.Step>>8, lowestStepMS), highestStepMS)
	return int16(s.Sample1)
}

// decodeMS reads a block of the Microsoft codec. If there are more than two channels, their data is not mixed.
func decodeMS(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	// setCoefficients reads the number of the prediction.
	setCoefficients := func(s *adpcm.State) error {
		number := in.Byte()
		if number >= len(adpcm.AdaptCoeff1) {
			return adpcm.ErrIndex
		}
		s.Coeff1, s.Coeff2 = adpcm.AdaptCoeff1[number], adpcm.AdaptCoeff2[number]
		return nil
	}
	if len(out) > 2 {
		for c, track := range out {
			s := &d.States[c]
			if err := setCoefficients(s); err != nil {
				return err
			}
			s.Step, s.Sample1, s.Sample2 = in.LE16(), in.LE16(), in.LE16()
			track[0], track[1] = int16(s.Sample2), int16(s.Sample1)
			adpcm.Codes(in, s, track[2:], true, expandMS)
		}
		return nil
	}
	states := d.States[:len(out)]
	for c := range states {
		if err := setCoefficients(&states[c]); err != nil {
			return err
		}
	}
	for c := range states {
		states[c].Step = in.LE16()
	}
	for c := range states {
		states[c].Sample1 = in.LE16()
	}
	for c := range states {
		states[c].Sample2 = in.LE16()
		out[c][0], out[c][1] = int16(states[c].Sample2), int16(states[c].Sample1)
	}
	adpcm.Alternate(d, in, out.From(2), true, expandMS)
	return nil
}

// changesSWF gives the change of the step index for 2 to 5 bits. The second index is the code without its sign.
var changesSWF = [4][16]int8{
	{-1, 2}, {-1, -1, 2, 4}, {-1, -1, -1, -1, 2, 4, 6, 8}, {-1, -1, -1, -1, -1, -1, -1, -1, 1, 2, 4, 6, 8, 10, 13, 16},
}

// decodeSWF reads a packet of a Flash file. A code can have 2 to 5 bits.
func decodeSWF(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const samplesInBlock = 4095
	r := bitio.NewReader(in.Data)
	size := int(r.Bits(2)) + 2
	changes := &changesSWF[size-2]
	header, codes, n := headerBitsSWF*len(out), size*len(out), 0
	for r.Left() >= header {
		for c := range out {
			s := &d.States[c]
			s.Predictor, s.Index = int(r.Signed(16)), int(r.Bits(6))
			out[c][n] = int16(s.Predictor)
		}
		n++
		for count := 0; r.Left() >= codes && count < samplesInBlock; count++ {
			for c := range out {
				s := &d.States[c]
				out[c][n] = expandBits(s, int(r.Bits(size)), size, changes)
			}
			n++
		}
	}
	in.End()
	return nil
}

// headerBitsSWF is the number of bits at the start of a block for each channel.
const headerBitsSWF = 22

// countSWF returns the number of samples in a packet of a Flash file.
func countSWF(d *adpcm.Decoder, data []byte) int {
	channels, bits := d.Channels(), len(data)*8-2
	codes, header := (int(data[0]>>6)+2)*channels, headerBitsSWF*channels
	block := header + codes*4095
	samples := bits / block * 4096
	if rest := bits % block; rest >= header {
		samples += 1 + (rest-header)/codes
	}
	return samples
}
