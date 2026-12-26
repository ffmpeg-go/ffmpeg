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

// Package adpcm contains the ADPCM decoders that FFmpeg builds only with --enable-gpl.
package adpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
)

func init() {
	adpcm.Register([]adpcm.Format{
		{
			Name: "adpcm_circus", LongName: "ADPCM Circus",
			Count:  func(d *adpcm.Decoder, data []byte) int { return len(data) / d.Channels() },
			Decode: adpcm.Bytes(expandCircus),
		},
		{
			Name: "adpcm_ima_escape", LongName: "ADPCM IMA Acorn Escape",
			Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, adpcm.ExpandWhole),
		},
		{Name: "adpcm_ima_hvqm2", LongName: "ADPCM IMA HVQM2", Count: countHVQM2, Decode: decodeHVQM2},
		{Name: "adpcm_ima_hvqm4", LongName: "ADPCM IMA HVQM4", Count: countHVQM4, Decode: decodeHVQM4},
		{
			Name: "adpcm_ima_magix", LongName: "ADPCM IMA Magix",
			Count: func(d *adpcm.Decoder, data []byte) int {
				if d.Channels() == 1 {
					return 0 // FFmpeg does not support this, because it has no file with one channel.
				}
				return adpcm.AlignedHalves(4)(d, data)
			},
			Decode: adpcm.Blocks(adpcm.PredictorIndex, 4, false, adpcm.ExpandIMA),
		},
		{
			Name: "adpcm_ima_pda", LongName: "ADPCM IMA PlayDate",
			Count: adpcm.AlignedHalves(4), Decode: adpcm.Alternating(adpcm.PredictorByte, true, adpcm.ExpandQT),
		},
		{
			Name: "adpcm_n64", LongName: "ADPCM Silicon Graphics N64", MaxChannels: 1, Planar: adpcm.Always,
			Count:  func(_ *adpcm.Decoder, data []byte) int { return len(data) / blockSizeN64 * samplesN64 },
			Decode: decodeN64,
		},
		{
			Name: "adpcm_psxc", LongName: "ADPCM Playstation C", MaxChannels: 8, Planar: adpcm.Always,
			Check: func(p *avcodec.Parameters) error {
				if p.BlockAlign <= 0 || p.BlockAlign%p.Layout.Channels != 0 {
					return adpcm.ErrPacket
				}
				return nil
			},
			Count:  func(d *adpcm.Decoder, data []byte) int { return (len(data) - 1) / d.Channels() * 2 },
			Decode: decodePlayStationC,
		},
	})
}

// expandCircus is the [adpcm.Expander] for Circus files. A code has 8 bits.
func expandCircus(s *adpcm.State, code int) int16 {
	code = adpcm.SignExtend(code, 8)
	s.Predictor = adpcm.Clip16(s.Predictor + code<<s.Step)
	const highest = 8
	switch code {
	case 0:
		s.Step = max(s.Step-1, 0)
	case 127, -128:
		s.Step = min(s.Step+1, highest)
	}
	return int16(s.Predictor)
}

// combinedHeader reads a predictor of 9 bits and an index of 7 bits. An index that is too high becomes the highest one.
//
// Parameters:
//   - in: the packet.
//   - s: the state of the channel.
func combinedHeader(in *adpcm.Reader, s *adpcm.State) {
	header := in.BE16()
	s.Predictor, s.Index = header&^0x7F, min(header&0x7F, adpcm.LastIndex)
}

// headerSizeHVQM is the size of the header of a packet.
const headerSizeHVQM = 6

// countHVQM2 returns the number of samples from the header of a packet.
func countHVQM2(_ *adpcm.Decoder, data []byte) int {
	if len(data) < 8 {
		return 0
	}
	return int(binary.BigEndian.Uint16(data[4:]))
}

// decodeHVQM2 reads a packet of an HVQM2 file. The number of samples in the header is for all channels together. As in FFmpeg,
// a stereo frame thus has silence at its end.
func decodeHVQM2(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	hasState := in.BE16() == 0
	in.Skip(4)
	k, end := 0, len(out[0])
	if hasState {
		for c := range out {
			combinedHeader(in, &d.States[c])
			out.Put(k, int16(d.States[c].Predictor))
			k++
		}
	}
	left, right := &d.States[0], &d.States[len(out)-1]
	for ; k < end; k += 2 {
		codes := in.Byte()
		out.Put(k, adpcm.ExpandQT(right, codes>>4))
		if k+1 < end {
			out.Put(k+1, adpcm.ExpandQT(left, codes&15))
		}
	}
	in.End()
	return nil
}

// These are the values for the type of an HVQM4 packet that has a state.
const combinedState, separateState = 1, 3

// countHVQM4 returns the number of samples in a packet.
func countHVQM4(d *adpcm.Decoder, data []byte) int {
	in, channels := adpcm.Reader{Data: data}, d.Channels()
	header := headerSizeHVQM
	switch in.BE16() {
	case combinedState:
		header += 2 * channels
	case separateState:
		header += 3 * channels
	}
	return (len(data) - header) * 2 / channels
}

// decodeHVQM4 reads a packet of an HVQM4 file.
func decodeHVQM4(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	kind := in.BE16()
	in.Skip(4)
	hasState := kind == combinedState || kind == separateState
	for c := range out {
		switch s := &d.States[c]; kind {
		case combinedState:
			combinedHeader(in, s)
		case separateState:
			s.Predictor, s.Index = in.BE16(), min(in.Byte(), adpcm.LastIndex)
		}
	}
	last := len(out) - 1
	k, samples := 0, len(out[0])
	if hasState {
		for c := range out {
			out.Put(k, int16(d.States[last-c].Predictor))
			k++
		}
		samples--
	}
	step := 2 / len(out) // The number of samples of each channel in a byte.
	for ; samples > 0; samples -= step {
		codes := in.Byte()
		out.Put(k, adpcm.ExpandQT(&d.States[last], codes&15))
		out.Put(k+1, adpcm.ExpandQT(&d.States[0], codes>>4))
		k += 2
	}
	in.End()
	return nil
}

// These are the sizes of a block of an N64 file.
const blockSizeN64, samplesN64 = 9, 16

// decodeN64 reads blocks that use a table of factors from the header of the file. The prediction uses the last two samples and
// the codes before the sample.
func decodeN64(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const group = samplesN64 / 2 // The factors are for groups of 8 samples.
	var table [16][2][group]int32
	if len(d.Stream.Extradata) > 0 {
		x := adpcm.Reader{Data: d.Stream.Extradata}
		version, order, entries := x.BE16(), x.BE16(), x.BE16()&0xFFFF
		if version != 1 || order != 2 || entries > group {
			return adpcm.ErrPacket
		}
		for e := range entries {
			for o := range table[e] {
				for i := range table[e][o] {
					table[e][o][i] = int32(x.BE16())
				}
			}
		}
	}
	s := &d.States[0]
	for track := out[0]; len(track) > 0; track = track[samplesN64:] {
		header := in.Byte()
		factors := &table[0] // FFmpeg always uses the first entry.
		for half := range 2 {
			var codes [group]int32
			for i := 0; i < group; i += 2 {
				pair := in.Byte()
				codes[i] = int32(adpcm.SignExtend(pair>>4, 4)) << (header >> 4)
				codes[i+1] = int32(adpcm.SignExtend(pair, 4)) << (header >> 4)
			}
			samples := track[half*group:][:group]
			for i := range samples {
				sum := factors[0][i]*int32(s.Sample2) + factors[1][i]*int32(s.Sample1) + codes[i]*2048
				for k := range i {
					sum += codes[i-1-k] * factors[1][k]
				}
				samples[i] = int16(adpcm.Clip16(int(sum / 2048)))
			}
			s.Sample2, s.Sample1 = int(samples[group-2]), int(samples[group-1])
		}
	}
	in.End()
	return nil
}

// decodePlayStationC reads blocks that have one byte before the codes of each channel.
func decodePlayStationC(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	size := d.Stream.BlockAlign
	samples := (size - 1) / len(out) * 2
	for block := range len(in.Data) / size {
		for c, track := range out {
			if err := adpcm.ExpandPlayStation(in, &d.States[c], track[block*samples:][:samples], false); err != nil {
				return err
			}
		}
	}
	return nil
}
