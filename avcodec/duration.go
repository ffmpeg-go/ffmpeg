// The number of samples in audio packets
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/utils.c in FFmpeg 9.1.

package avcodec

import (
	"math"
	"strings"
)

// exactBits gives the size of a sample in the codecs that have a constant size.
var exactBits = map[int]string{
	1: "dfpwm",
	4: "8svx_exp 8svx_fib adpcm_argo adpcm_ct adpcm_ima_alp adpcm_ima_amv adpcm_ima_apc adpcm_ima_apm adpcm_ima_ea_sead " +
		"adpcm_ima_magix adpcm_ima_oki adpcm_ima_ws adpcm_ima_ssi adpcm_g722 adpcm_yamaha adpcm_aica adpcm_rhetorex",
	8: "dsd_lsbf dsd_msbf dsd_lsbf_planar dsd_msbf_planar pcm_alaw pcm_mulaw pcm_vidc pcm_s8 pcm_s8_planar pcm_sga pcm_u8 " +
		"sdx2_dpcm cbd2_dpcm derf_dpcm wady_dpcm adpcm_circus",
	16: "pcm_s16be pcm_s16be_planar pcm_s16le pcm_s16le_planar pcm_u16be pcm_u16le",
	24: "pcm_s24daud pcm_s24be pcm_s24le pcm_s24le_planar pcm_u24be pcm_u24le",
	32: "pcm_s32be pcm_s32le pcm_s32le_planar pcm_u32be pcm_u32le pcm_f32be pcm_f32le pcm_f24le pcm_f16le",
	64: "pcm_f64be pcm_f64le pcm_s64be pcm_s64le",
}

// nominalBits gives the usual size of a sample in codecs whose packets also have other data.
var nominalBits = map[int]string{
	2: "adpcm_ima_citrix adpcm_sbpro_2 g728",
	3: "adpcm_sbpro_3",
	4: "adpcm_sbpro_4 adpcm_ima_wav adpcm_ima_xbox adpcm_ima_qt adpcm_swf adpcm_ms",
}

// packetSamples gives the number of samples in a packet for the codecs in which it is constant.
var packetSamples = map[int64]string{
	32: "adpcm_adx", 64: "adpcm_ima_qt", 128: "adpcm_ea_xas", 160: "amr_nb evrc gsm qcelp ra_288", 320: "amr_wb gsm_ms",
	384: "mp1", 512: "atrac1", 1024: "ftr", 1152: "mp2 musepack7", 1536: "ac3", 2048: "atrac3p",
}

// blockCodec tells how many samples the packets of a codec have, if each block has a constant number of bytes.
type blockCodec struct {
	bytes, samples int64
}

// blockCodecs lists the codecs with small blocks.
var blockCodecs = map[ID]blockCodec{
	"truespeech": {32, 240}, "nellymoser": {64, 256}, "ra_144": {20, 160}, "aptx": {4, 4}, "aptx_hd": {6, 4},
}

// The tables by codec.
var (
	exactBitsOf     = invert(exactBits)
	nominalBitsOf   = invert(nominalBits)
	packetSamplesOf = invert(packetSamples)
)

// invert makes a table that gives the number for each codec.
//
// Parameters:
//   - table: the codecs for each number, with a space between them.
func invert[N int | int64](table map[N]string) map[ID]N {
	result := map[ID]N{}
	for number, names := range table {
		for name := range strings.FieldsSeq(names) {
			result[ID(name)] = number
		}
	}
	return result
}

// ExactBitsPerSample returns the size of a sample of one channel in the encoded data. The result is zero if the size is
// not constant.
func (id ID) ExactBitsPerSample() int { return exactBitsOf[id] }

// BitsPerSample returns the size of a sample of one channel in the encoded data. The result is zero if it is not known.
// For some codecs, a packet can also have other data. Thus do not use the result to calculate the number of samples.
func (id ID) BitsPerSample() int {
	if bits := nominalBitsOf[id]; bits != 0 {
		return bits
	}
	return exactBitsOf[id]
}

// SamplesIn returns the number of samples of each channel in a packet. The result is zero if it is not known.
//
// Parameters:
//   - size: the number of bytes in the packet.
func (p *Parameters) SamplesIn(size int) int64 {
	samples := p.samplesIn(int64(size))
	if samples < 0 || samples > math.MaxInt32 {
		return 0
	}
	return samples
}

// samplesIn is [Parameters.SamplesIn] without the limits of the result.
//
// Parameters:
//   - size: the number of bytes in the packet.
func (p *Parameters) samplesIn(size int64) int64 {
	channels, block, rate := int64(p.Layout.Channels), int64(p.BlockAlign), int64(p.SampleRate)
	if bits := int64(p.ID.ExactBitsPerSample()); bits > 0 && channels > 0 && size > 0 && channels < 32768 {
		return size * 8 / (bits * channels)
	}
	if samples := packetSamplesOf[p.ID]; samples != 0 {
		return samples
	}
	if p.ID == "atrac3" || p.ID == "atrac9" {
		blocks := int64(1)
		if block > 0 {
			blocks = max(size/block, 1)
		}
		return 1024 * blocks
	}
	if samples := p.samplesFromFormat(rate, block); samples != 0 {
		return samples
	}
	if size > 0 {
		if b, found := blockCodecs[p.ID]; found {
			return size / b.bytes * b.samples
		}
		if bits := int64(p.BitsPerCodedSample); bits > 0 && (p.ID == "adpcm_g726" || p.ID == "adpcm_g726le") {
			return size * 8 / bits
		}
		if channels > 0 && channels < math.MaxInt32/16 {
			if samples, known := p.samplesFromSize(size, channels, block); known {
				return samples
			}
		}
	}
	if p.FrameSize > 1 && size > 0 {
		return int64(p.FrameSize)
	}
	if p.BitRate > 0 && size > 0 && rate > 0 && block > 1 && (p.ID == "wmav1" || p.ID == "wmav2") {
		return size * 8 * rate / p.BitRate // These codecs have a constant bit rate.
	}
	return 0
}

// samplesFromFormat calculates the number of samples in a packet from only the format of the stream. The result is zero if
// this is not possible.
//
// Parameters:
//   - rate: the sample rate.
//   - block: the size of a block.
func (p *Parameters) samplesFromFormat(rate, block int64) int64 {
	if rate > 0 {
		switch p.ID {
		case "tta":
			return 256 * rate / 245
		case "dst":
			return 588 * rate / 44100
		case "binkaudio_dct":
			if rate/22050 > 22 {
				return -1
			}
			return 480 << (rate / 22050)
		case MP3:
			if rate <= 24000 {
				return 576
			}
			return 1152
		}
	}
	switch p.ID {
	case "sipr":
		return map[int64]int64{20: 160, 19: 144, 29: 288, 37: 480}[block]
	case "ilbc":
		return map[int64]int64{38: 160, 50: 240}[block]
	}
	return 0
}

// samplesFromSize calculates the number of samples in a packet of a codec with a constant bit rate.
//
// Parameters:
//   - size: the number of bytes in the packet.
//   - channels: the number of channels.
//   - block: the size of a block, or zero.
func (p *Parameters) samplesFromSize(size, channels, block int64) (samples int64, known bool) {
	switch p.ID {
	case "fastaudio":
		return size / (40 * channels) * 256, true
	case "adpcm_ima_moflex":
		return (size - 4*channels) / (128 * channels) * 256, true
	case "adpcm_afc":
		return size / (9 * channels) * 16, true
	case "adpcm_n64":
		return size / (9 * channels) * 16, true
	case "adpcm_psx", "adpcm_dtk":
		return size / (16 * channels) * 28, true
	case "adpcm_psxc":
		return (size - 1) / channels * 2, true
	case "adpcm_4xm", "adpcm_ima_acorn", "adpcm_ima_dat4", "adpcm_ima_iss", "adpcm_ima_pda":
		return (size - 4*channels) * 2 / channels, true
	case "adpcm_ima_smjpeg":
		return (size - 4) * 2 / channels, true
	case "adpcm_ima_amv":
		return (size - 8) * 2, true
	case "adpcm_thp", "adpcm_thp_le":
		if p.Extradata != nil {
			return size * 14 / (8 * channels), true
		}
	case "adpcm_xa":
		return size / 128 * 224 / channels, true
	case "interplay_dpcm":
		return (size - 6 - channels) / channels, true
	case "roq_dpcm":
		return (size - 8) / channels, true
	case "xan_dpcm":
		return (size - 2*channels) / channels, true
	case "mace3":
		return 3 * size / channels, true
	case "mace6":
		return 6 * size / channels, true
	case "pcm_lxf":
		return 2 * (size / (5 * channels)), true
	case "iac", "imc":
		return 4 * size / channels, true
	case "sol_dpcm":
		if p.Tag == 3 {
			return size / channels, true
		} else if p.Tag != 0 {
			return size * 2 / channels, true
		}
	}
	bits := int64(p.BitsPerCodedSample)
	if block > 0 {
		if samples, known := p.samplesFromBlocks(size/block, channels, block, bits); known && samples != 0 {
			return samples, true
		}
	}
	if bits > 0 {
		switch p.ID {
		case "pcm_dvd":
			if bits < 4 || size < 3 {
				return 0, true
			}
			return 2 * ((size - 3) / (bits * 2 / 8 * channels)), true
		case "pcm_bluray":
			if bits < 4 || size < 4 {
				return 0, true
			}
			return (size - 4) / ((channels + channels&1) * bits / 8), true
		case "s302m":
			return 2 * (size / ((bits + 4) / 4)) / channels, true
		}
	}
	return 0, false
}

// samplesFromBlocks calculates the number of samples in blocks of an ADPCM codec.
//
// Parameters:
//   - blocks: the number of blocks.
//   - channels: the number of channels.
//   - block: the size of a block.
//   - bits: the size of an encoded sample.
func (p *Parameters) samplesFromBlocks(blocks, channels, block, bits int64) (samples int64, known bool) {
	switch p.ID {
	case "adpcm_ima_xbox":
		if bits != 4 {
			return -1, true
		}
		return blocks * ((block - 4*channels) / (bits * channels) * 8), true
	case "adpcm_ima_wav":
		if bits < 2 || bits > 5 {
			return -1, true
		}
		return blocks * (1 + (block-4*channels)/(bits*channels)*8), true
	case "adpcm_ima_dk3":
		return blocks * ((block - 16) * 2 / 3 * 4 / channels), true
	case "adpcm_ima_dk4":
		return blocks * (1 + (block-4*channels)*2/channels), true
	case "adpcm_ima_rad":
		return blocks * ((block - 4*channels) * 2 / channels), true
	case "adpcm_ms":
		return blocks * (2 + (block-7*channels)*2/channels), true
	case "adpcm_mtaf":
		return blocks * (block - 16) * 2 / channels, true
	case "adpcm_xmd":
		return blocks * 32, true
	case "adpcm_ima_citrix":
		if bits != 2 || channels > 2 || block < 4*channels || channels == 2 && block%8 != 0 {
			return -1, true
		}
		return blocks * (1 + (block/channels-4)*4), true
	}
	return 0, false
}
