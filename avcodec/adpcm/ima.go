// IMA ADPCM decoders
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
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// imaFormats lists the codecs that use the tables of IMA ADPCM. They have different headers and a different order of codes.
var imaFormats = []adpcm.Format{
	{
		Name: "adpcm_ima_acorn", LongName: "ADPCM IMA Acorn Replay",
		Count: adpcm.Halves(4), Decode: adpcm.Alternating(adpcm.PredictorByte, false, adpcm.ExpandIMA),
	},
	{
		Name: "adpcm_ima_alp", LongName: "ADPCM IMA High Voltage Software ALP",
		Count: adpcm.Halves(0), Decode: adpcm.Blocks(nil, 1, true, adpcm.ExpandWhole),
	},
	{
		Name: "adpcm_ima_amv", LongName: "ADPCM IMA AMV", MaxChannels: 1, Count: countAMV, Decode: decodeAMV,
	},
	{
		Name: "adpcm_ima_apc", LongName: "ADPCM IMA CRYO APC", Reset: resetAPC,
		Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, adpcm.ExpandIMA),
	},
	{
		Name: "adpcm_ima_apm", LongName: "ADPCM IMA Ubisoft APM", Reset: resetAPM,
		Count: adpcm.Halves(0), Decode: adpcm.Blocks(nil, 1, true, adpcm.ExpandQT),
	},
	{
		Name: "adpcm_ima_citrix", ID: "adpcm_citrix", LongName: "ADPCM IMA Citrix",
		Check: func(p *avcodec.Parameters) error {
			channels := p.Layout.Channels
			return check(p.BitsPerCodedSample == 2 && p.BlockAlign >= 4*channels && (channels == 1 || p.BlockAlign%8 == 0))
		},
		Count: countCitrix, Decode: decodeCitrix,
	},
	{
		Name: "adpcm_ima_cunning", LongName: "ADPCM IMA Cunning Developments", Planar: adpcm.Always,
		Count: adpcm.Halves(0), Decode: adpcm.Blocks(nil, 0, false, expandCunning),
	},
	{
		Name: "adpcm_ima_dat4", LongName: "ADPCM IMA Eurocom DAT4", MaxChannels: 14, Planar: adpcm.Always,
		Count: adpcm.Halves(4), Decode: decodeDAT4,
	},
	{
		Name: "adpcm_ima_dk3", LongName: "ADPCM IMA Duck DK3",
		Count:  func(d *adpcm.Decoder, data []byte) int { return (len(d.Block(data)) - 16) * 2 / 3 * 4 / d.Channels() },
		Decode: decodeDK3,
	},
	{
		Name: "adpcm_ima_dk4", LongName: "ADPCM IMA Duck DK4",
		Count: func(d *adpcm.Decoder, data []byte) int {
			size, channels := len(d.Block(data)), d.Channels()
			if size < 4*channels {
				return 0
			}
			return 1 + (size-4*channels)*2/channels
		},
		Decode: func(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
			if err := readFirstSamples(d, in, out, adpcm.PredictorIndex); err != nil {
				return err
			}
			adpcm.Alternate(d, in, out.From(1), true, adpcm.ExpandIMA)
			return nil
		},
	},
	{
		Name: "adpcm_ima_iss", LongName: "ADPCM IMA Funcom ISS", Count: adpcm.Halves(4),
		Decode: func(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
			return adpcm.Alternating(adpcm.PredictorIndex, len(out) == 2, adpcm.ExpandIMA)(d, in, out)
		},
	},
	{
		Name: "adpcm_ima_moflex", LongName: "ADPCM IMA MobiClip MOFLEX", Planar: adpcm.Always,
		Count: adpcm.Halves(4), Decode: adpcm.Blocks(adpcm.IndexPredictor, 128, false, adpcm.ExpandIMA),
	},
	{
		Name: "adpcm_ima_mtf", LongName: "ADPCM IMA Capcom's MT Framework",
		Count: adpcm.Halves(0), Decode: adpcm.Blocks(nil, 1, true, expandMTF),
	},
	{
		Name: "adpcm_ima_oki", LongName: "ADPCM IMA Dialogic OKI",
		Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, expandOKI),
	},
	{
		Name: "adpcm_ima_qt", LongName: "ADPCM IMA QuickTime", Planar: adpcm.Always,
		Count: func(d *adpcm.Decoder, data []byte) int {
			if len(data) < blockSizeQT*d.Channels() {
				return 0
			}
			return samplesQT
		},
		Decode: decodeQT,
	},
	{
		Name: "adpcm_ima_rad", LongName: "ADPCM IMA Radical",
		Count: adpcm.AlignedHalves(4), Decode: adpcm.Blocks(adpcm.IndexPredictor, 1, false, adpcm.ExpandIMA),
	},
	{
		Name: "adpcm_ima_smjpeg", LongName: "ADPCM IMA Loki SDL MJPEG", Count: adpcm.Halves(4),
		Decode: adpcm.Alternating(func(in *adpcm.Reader, s *adpcm.State) {
			s.Predictor, s.Index = in.BE16(), in.Byte()
			in.Skip(1)
		}, true, adpcm.ExpandQT),
	},
	{
		Name: "adpcm_ima_ssi", LongName: "ADPCM IMA Simon & Schuster Interactive",
		Count: adpcm.Halves(0), Decode: adpcm.Alternating(nil, true, adpcm.ExpandQT),
	},
	{
		Name: "adpcm_ima_wav", LongName: "ADPCM IMA WAV", Planar: adpcm.Always,
		Check: func(p *avcodec.Parameters) error {
			return check(p.BitsPerCodedSample >= 2 && p.BitsPerCodedSample <= 5)
		},
		Count: countWAV, Decode: decodeWAV,
	},
	{
		Name: "adpcm_ima_ws", LongName: "ADPCM IMA Westwood",
		Reset: func(d *adpcm.Decoder) {
			if x := d.Stream.Extradata; len(x) >= 2 {
				d.Extra = int(binary.LittleEndian.Uint16(x)) // The version of the VQA file.
			}
		},
		Planar: isVQA3, Count: adpcm.Halves(0), Decode: decodeWS,
	},
	{
		Name: "adpcm_ima_xbox", LongName: "ADPCM IMA Xbox", Planar: adpcm.Always,
		Check:  func(p *avcodec.Parameters) error { return check(p.BitsPerCodedSample == 4) },
		Count:  func(d *adpcm.Decoder, data []byte) int { return countWAV(d, data) - 1 },
		Decode: decodeWithExtraSample,
	},
}

// readFirstSamples reads the headers of all channels. The predictors are also the first samples.
//
// Parameters:
//   - d: the decoder.
//   - in: the packet.
//   - out: the memory for the samples.
//   - header: the header of each channel.
func readFirstSamples(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks, header adpcm.Header) error {
	if err := header.Read(d, in); err != nil {
		return err
	}
	for c, track := range out {
		track[0] = int16(d.States[c].Predictor)
	}
	return nil
}

// decodeWithExtraSample reads a packet of an Xbox file. The first sample is in the header. The packet also has the code for
// one sample after the end of the frame, which is not a part of the audio.
func decodeWithExtraSample(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	if err := readFirstSamples(d, in, out, adpcm.PredictorIndex); err != nil {
		return err
	}
	const samples, size = 8, 4
	for start := 1; start <= len(out[0]); start += samples {
		for c, track := range out {
			var block [samples]int16
			adpcm.Codes(in, &d.States[c], block[:], false, adpcm.ExpandIMA)
			copy(track[start:], block[:])
		}
	}
	return nil
}

// countAMV returns the number of samples that the header of an AMV packet gives.
func countAMV(d *adpcm.Decoder, data []byte) int {
	if len(data) < headerSizeAMV {
		return 0
	}
	count, available := int(int32(binary.LittleEndian.Uint32(data[4:]))), (len(data)-headerSizeAMV)*2
	if count > available {
		return 0
	}
	return count
}

// headerSizeAMV is the size of the header of an AMV packet.
const headerSizeAMV = 8

// decodeAMV reads a packet of an AMV file.
func decodeAMV(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	if err := adpcm.Header(adpcm.PredictorByte).Read(d, in); err != nil {
		return err
	}
	in.Skip(4)
	s, track := &d.States[0], out[0]
	adpcm.Codes(in, s, track, true, adpcm.ExpandIMA)
	if len(track)%2 != 0 {
		track[len(track)-1] = adpcm.ExpandIMA(s, in.Byte()>>4)
	}
	return nil
}

// extraPredictor reads a predictor from the header of a file.
//
// Parameters:
//   - extradata: the header, from the position of the predictor.
func extraPredictor(extradata []byte) int {
	const limit = 1 << 18
	return min(max(int(int32(binary.LittleEndian.Uint32(extradata))), -limit), limit-1)
}

// resetAPC reads the predictors from the header of the file.
func resetAPC(d *adpcm.Decoder) {
	if x := d.Stream.Extradata; len(x) >= 8 {
		d.States[0].Predictor, d.States[1].Predictor = extraPredictor(x), extraPredictor(x[4:])
	}
}

// resetAPM reads the predictors and the indexes from the header of the file. The right channel is first.
func resetAPM(d *adpcm.Decoder) {
	x := d.Stream.Extradata
	if len(x) < 28 {
		return
	}
	for c, position := range [...]int{16, 4} {
		s := &d.States[c]
		s.Predictor = extraPredictor(x[position:])
		s.Index = min(max(int(int32(binary.LittleEndian.Uint32(x[position+4:]))), 0), adpcm.LastIndex)
	}
}

// countCitrix returns the number of samples in the blocks of a packet with 2 bits for each sample.
func countCitrix(d *adpcm.Decoder, data []byte) int {
	return len(data) / d.Stream.BlockAlign * (1 + (d.Stream.BlockAlign/d.Channels()-4)*4)
}

// decodeCitrix reads blocks with 2 bits for each sample.
func decodeCitrix(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	channels := len(out)
	unit := 1 // The number of bytes before the next channel.
	if channels == 2 {
		unit = 4
	}
	units := (d.Stream.BlockAlign/channels - 4) / unit
	for next := 0; in.Left() >= d.Stream.BlockAlign; next += 1 + units*unit*4 {
		if err := readFirstSamples(d, in, out.From(next), adpcm.PredictorByte); err != nil {
			return err
		}
		for i := range units {
			for c, track := range out {
				track = track[next+1+i*unit*4:]
				for j := range unit {
					code := in.Byte()
					for k := range 4 {
						track[j*4+k] = expandCitrix(&d.States[c], code>>(2*k)&3)
					}
				}
			}
		}
	}
	return nil
}

// expandCitrix is the [adpcm.Expander] for codes of 2 bits.
func expandCitrix(s *adpcm.State, code int) int16 {
	step := int(adpcm.Steps[s.Index])
	difference, change := step>>1, -1
	if code&1 != 0 {
		difference += step
		change = 1
	}
	if code&2 != 0 {
		difference = -difference
	}
	s.Index = min(max(s.Index+change, 0), adpcm.LastIndex)
	s.Predictor = adpcm.Clip16(s.Predictor + difference)
	return int16(s.Predictor)
}

// These are the tables for [expandCunning]. They are from the programs of the games.
var (
	cunningChanges = [9]int8{-1, -1, -1, -1, 1, 2, 3, 4, -1}
	cunningSteps   = [61]int16{
		1, 1, 1, 1, 2, 2, 3, 3, 4, 5,
		6, 7, 8, 10, 12, 14, 16, 20, 24, 28,
		32, 40, 48, 56, 64, 80, 96, 112, 128, 160,
		192, 224, 256, 320, 384, 448, 512, 640, 768, 896,
		1024, 1280, 1536, 1792, 2048, 2560, 3072, 3584, 4096, 5120,
		6144, 7168, 8192, 10240, 12288, 14336, 16384, 20480, 24576, 28672, 0,
	}
)

// expandCunning is the [adpcm.Expander] for the games of Cunning Developments.
func expandCunning(s *adpcm.State, code int) int16 {
	code = adpcm.SignExtend(code, 4)
	s.Predictor = adpcm.Clip16(s.Predictor + int(cunningSteps[s.Index])*code)
	s.Index = min(max(s.Index+int(cunningChanges[max(code, -code)]), 0), len(cunningSteps)-1)
	return int16(s.Predictor)
}

// decodeDAT4 reads a packet with one block for each channel. The function ignores the header of the block.
func decodeDAT4(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	for c, track := range out {
		in.Skip(4)
		adpcm.Codes(in, &d.States[c], track, true, adpcm.ExpandIMA)
	}
	return nil
}

// decodeDK3 reads a packet that contains the sum and the difference of the two channels. There are two values of the sum for
// each value of the difference.
func decodeDK3(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	in.Skip(10)
	sum, difference := &d.States[0], &d.States[1]
	sum.Predictor, difference.Predictor = in.LE16(), in.LE16()
	sum.Index, difference.Index = in.Byte(), in.Byte()
	if max(sum.Index, difference.Index) > adpcm.LastIndex {
		return adpcm.ErrIndex
	}
	last, hasCode := 0, false
	// next returns the next code. The low bits of a byte are first.
	next := func() int {
		if hasCode = !hasCode; hasCode {
			last = in.Byte()
			return last & 15
		}
		return last >> 4
	}
	for k := 0; k < len(out)*len(out[0]); k += 4 {
		for i := range 2 {
			adpcm.ExpandIMA(sum, next())
			if i == 0 {
				adpcm.ExpandIMA(difference, next())
			}
			out.Put(k+2*i, int16(sum.Predictor+difference.Predictor))
			out.Put(k+2*i+1, int16(sum.Predictor-difference.Predictor))
		}
	}
	in.Skip(in.Position & 1)
	return nil
}

// changesMTF gives the change of the step index for [expandMTF].
var changesMTF = [16]int8{8, 6, 4, 2, -1, -1, -1, -1, -1, -1, -1, -1, 2, 4, 6, 8}

// expandMTF is the [adpcm.Expander] for the games of Capcom.
func expandMTF(s *adpcm.State, code int) int16 {
	difference := int(adpcm.Steps[s.Index]) * (2*code - 15)
	s.Predictor = adpcm.Clip16((s.Predictor + difference) >> 4)
	s.Index = min(max(s.Index+int(changesMTF[code&15]), 0), adpcm.LastIndex)
	return int16(s.Predictor)
}

// okiSteps is the table of steps for [expandOKI].
var okiSteps = [49]int16{
	16, 17, 19, 21, 23, 25, 28, 31, 34, 37,
	41, 45, 50, 55, 60, 66, 73, 80, 88, 97,
	107, 118, 130, 143, 157, 173, 190, 209, 230, 253,
	279, 307, 337, 371, 408, 449, 494, 544, 598, 658,
	724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552,
}

// expandOKI is the [adpcm.Expander] for the codec of Dialogic. The samples have 12 bits.
func expandOKI(s *adpcm.State, code int) int16 {
	difference := (2*(code&7) + 1) * int(okiSteps[s.Index]) >> 3
	if code&8 != 0 {
		difference = -difference
	}
	s.Predictor = min(max(s.Predictor+difference, -1<<11), 1<<11-1)
	s.Index = min(max(s.Index+int(adpcm.IndexChanges[code&15]), 0), len(okiSteps)-1)
	return int16(s.Predictor * 16)
}

// These are the sizes of a block of one channel in a QuickTime file.
const blockSizeQT, samplesQT = 34, 64

// decodeQT reads one block of each channel. The header of a block has only the high bits of the predictor. Thus the decoder
// uses it only if the state is different.
func decodeQT(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	const lowBits = 0x7F
	for c, track := range out {
		s := &d.States[c]
		header := in.BE16()
		predictor, index := header&^lowBits, header&lowBits
		if s.Index != index || max(predictor-s.Predictor, s.Predictor-predictor) > lowBits {
			s.Predictor, s.Index = predictor, index
		}
		if s.Index > adpcm.LastIndex {
			return adpcm.ErrIndex
		}
		adpcm.Codes(in, s, track, false, adpcm.ExpandQT)
	}
	return nil
}

// blocksWAV gives the number of bytes and samples in a block of one channel for 2 to 5 bits for each sample.
var blocksWAV = [4]struct{ size, samples int }{{4, 16}, {12, 32}, {4, 8}, {20, 32}}

// changesWAV gives the change of the step index for 2 to 5 bits. The second index is the code without its sign.
var changesWAV = [4][16]int8{
	{-1, 2}, {-1, -1, 1, 2}, {-1, -1, -1, -1, 2, 4, 6, 8}, {-1, -1, -1, -1, -1, -1, -1, -1, 1, 2, 4, 6, 8, 10, 13, 16},
}

// countWAV returns the number of samples in the first block of a packet of a WAV file.
func countWAV(d *adpcm.Decoder, data []byte) int {
	block, channels := &blocksWAV[d.Stream.BitsPerCodedSample-2], d.Channels()
	size := len(d.Block(data)) - 4*channels
	if size < 0 {
		return 0
	}
	return 1 + size/(block.size*channels)*block.samples
}

// decodeWAV reads one block of a WAV file.
func decodeWAV(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	if err := readFirstSamples(d, in, out, adpcm.PredictorByte); err != nil {
		return err
	}
	channels, size := len(out), d.Stream.BitsPerCodedSample
	block := &blocksWAV[size-2]
	if size == 4 {
		adpcm.ReadBlocks(d, in, out.From(1), block.size, false, adpcm.ExpandQT)
		return nil
	}
	data := in.Data[in.Position:]
	for start := 1; start < len(out[0]); start += block.samples {
		for c, track := range out {
			// The channels change after each 4 bytes.
			var bytes [20]byte
			for i := range block.size {
				bytes[i] = data[i%4+i/4*4*channels+4*c]
			}
			r := bitio.NewLittleReader(bytes[:block.size])
			for i := range block.samples {
				track[start+i] = expandBits(&d.States[c], int(r.Bits(size)), size, &changesWAV[size-2])
			}
		}
		data = data[block.size*channels:]
	}
	in.Skip(d.Stream.BlockAlign - 4*channels)
	return nil
}

// expandBits converts a code to a sample. It is similar to [adpcm.ExpandQT], but the code can have 2 to 5 bits.
//
// Parameters:
//   - s: the state of the channel.
//   - code: the code.
//   - size: the number of bits.
//   - changes: the changes of the step index.
func expandBits(s *adpcm.State, code, size int, changes *[16]int8) int16 {
	sign := 1 << (size - 1)
	step := int(adpcm.Steps[s.Index])
	magnitude, difference := code&(sign-1), 0
	for bit := sign >> 1; bit > 0; bit >>= 1 {
		if magnitude&bit != 0 {
			difference += step
		}
		step >>= 1
	}
	if difference += step; code&sign != 0 {
		difference = -difference
	}
	s.Predictor = adpcm.Clip16(s.Predictor + difference)
	s.Index = min(max(s.Index+int(changes[magnitude&15]), 0), adpcm.LastIndex)
	return int16(s.Predictor)
}

// isVQA3 tells if a stream is from the third version of a VQA file.
func isVQA3(d *adpcm.Decoder) bool { return d.Extra == 3 }

// decodeWS reads a packet of a Westwood file. In the third version, the channels are not mixed.
func decodeWS(d *adpcm.Decoder, in *adpcm.Reader, out adpcm.Tracks) error {
	size := 1
	if isVQA3(d) {
		size = 0
	}
	adpcm.ReadBlocks(d, in, out, size, false, adpcm.ExpandIMA)
	in.End()
	return nil
}
