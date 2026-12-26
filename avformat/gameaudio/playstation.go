// Demuxers for the audio files of PlayStation games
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

// Ported to Go from libavformat/svag.c, libavformat/mtaf.c, libavformat/vag.c, libavformat/ads.c, libavformat/vpk.c, libavformat/msf.c, libavformat/xvag.c and libavformat/svs.c in FFmpeg 9.1.

package gameaudio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "svag", LongName: "Konami PS2 SVAG", Extensions: []string{"svag"}}}, probeSVAG, openSVAG)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "mtaf", LongName: "Konami PS2 MTAF", Extensions: []string{"mtaf"}}}, probeMTAF, openMTAF)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "vag", LongName: "Sony PS2 VAG", Extensions: []string{"vag"}}}, probeVAG, openVAG)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "ads", LongName: "Sony PS2 ADS", Extensions: []string{"ads", "ss2"}}}, probeADS, openADS)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "vpk", LongName: "Sony PS2 VPK", Extensions: []string{"vpk"}}}, probeVPK, openVPK)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "msf", LongName: "Sony PS3 MSF", Extensions: []string{"msf"}}}, probeMSF, openMSF)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "xvag", LongName: "Sony PS3 XVAG", Extensions: []string{"xvag"}}}, probeXVAG, openXVAG)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "svs", LongName: "Square SVS", Extensions: []string{"svs"}}}, probeSVS, openSVS)
}

func probeSVAG(start head) int {
	if start.Has(0, "Svag") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openSVAG(f *file) error {
	f.Skip(4)
	size := f.Unsigned()
	f.Format.ID = "adpcm_psx"
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(f.Int(), 8); err != nil {
		return err
	}
	f.Duration = int64(size / uint32(psxBlock*f.Format.Layout.Channels) * psxSamples)
	if err := f.SetBlock(f.Int()); err != nil {
		return err
	}
	f.Skip(0x800 - f.Tell())
	return nil
}

func probeMTAF(start head) int {
	if start.Has(0, "MTAF") && start.Has(0x40, "HEAD") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openMTAF(f *file) error {
	const block = 0x110 // The number of bytes of a block with 2 channels.
	f.Skip(0x5C)
	f.Duration = int64(f.Unsigned())
	f.Skip(1)
	pairs := int(f.Byte())
	if err := f.SetChannels(2*pairs, mostChannels); err != nil {
		return err
	}
	f.Format.ID, f.Format.SampleRate, f.Format.BlockAlign = "adpcm_mtaf", 48000, block*pairs
	f.SeekTo(0x800)
	return nil
}

func probeVAG(start head) int {
	if start.Has(0, "VAGp\x00\x00\x00") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openVAG reads the header of a VAG file. A file with 2 channels can have a complete header for each channel, and then large
// blocks of the two channels in turn.
//
// Parameters:
//   - f: the file.
func openVAG(f *file) error {
	const largeBlock = 0x1000
	f.Order, f.Format.ID = big, "adpcm_psx"
	f.Skip(4)
	channels := 1
	if f.Unsigned() == 4 {
		channels = 2
	}
	f.Format.Layout = avutil.ChannelLayout{Channels: channels}
	f.Skip(4)
	size := f.Unsigned()
	if f.Duration = int64(size); channels == 1 {
		f.Duration = int64(size / psxBlock * psxSamples)
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	f.SeekTo(largeBlock)
	start := int64(0x30)
	switch f.Format.BlockAlign = psxBlock * channels; {
	case f.Tag() == "VAGp":
		f.Format.BlockAlign, start = largeBlock*channels, 0
		f.Duration = f.Duration / psxBlock * psxSamples
	case channels > 1:
		start = 0x80
	}
	f.SeekTo(start)
	return nil
}

func probeADS(start head) int {
	if start.Has(0, "SShd") && start.Has(32, "SSbd") {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

func openADS(f *file) error {
	const extra = 0x40 // The number of bytes without samples.
	f.Skip(8)
	if f.Format.ID = "adpcm_psx"; f.Int() == 1 {
		f.Format.ID = "pcm_s16le_planar"
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(f.Int(), math.MaxInt32); err != nil {
		return err
	}
	if err := f.SetBlock(f.Int()); err != nil {
		return err
	}
	f.Skip(12)
	if size := int64(f.Unsigned()); f.Format.ID == "adpcm_psx" && size >= extra {
		f.Duration = (size - extra) / psxBlock / int64(f.Format.Layout.Channels) * psxSamples
	}
	return nil
}

func probeVPK(start head) int {
	if start.Has(0, " KPV") {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

// vpk contains the state of the demuxer for VPK files, whose last block is short.
type vpk struct {
	*file
	start         int64  // The position of the first block.
	blocks, block uint32 // The number of blocks, and the number of the next block.
	last          uint32 // The number of bytes of the last block without its padding.
}

func openVPK(f *file) error {
	f.Skip(4)
	duration := int64(f.Unsigned() * psxSamples / psxBlock)
	f.Format.ID, f.Duration = "adpcm_psx", duration
	v := &vpk{file: f, start: int64(f.Unsigned())}
	block := f.Int()
	if f.Format.BlockAlign = block; block <= 0 {
		return fmt.Errorf("a block has %d bytes: %w", block, avutil.ErrInvalidData)
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(f.Int(), math.MaxInt32); err != nil {
		return err
	}
	channels := int64(f.Format.Layout.Channels)
	samples := int64(int32(int64(block) / channels * psxSamples / psxBlock))
	if samples <= 0 || v.start < f.Tell() {
		return fmt.Errorf("a block has %d samples: %w", samples, avutil.ErrInvalidData)
	}
	v.blocks = uint32((duration + samples - 1) / samples)
	v.last = uint32((duration - (int64(v.blocks)-1)*samples) * psxBlock / psxSamples * channels)
	f.Skip(v.start - f.Tell())
	f.ReadBlock, f.SeekBlock = v.readBlock, v.seekBlock
	return nil
}

// readBlock reads one block. In the last block, there is padding after the samples of each channel.
//
// Parameters:
//   - p: receives the packet.
func (v *vpk) readBlock(p *avcodec.Packet) error {
	block := uint32(v.Format.BlockAlign)
	switch v.block++; {
	case v.block > v.blocks:
		return io.EOF
	case v.block < v.blocks:
		return v.ReadPacket(p, int(block))
	}
	channels := uint32(v.Format.Layout.Channels)
	size, padding := v.last/channels, int64((block-v.last)/channels)
	position := v.Tell()
	p.Allocate(0)
	for range channels {
		part, err := v.Bytes(int64(size))
		if err != nil {
			return fmt.Errorf("the last block is too short: %w", avutil.ErrInvalidData)
		}
		p.Data = append(p.Data, part...)
		v.Skip(padding)
	}
	p.Position = position
	return nil
}

// seekBlock goes to the block that contains a time.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
func (v *vpk) seekBlock(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	samples := v.Format.SamplesIn(v.Format.BlockAlign)
	if samples <= 0 {
		return errors.New("the duration of a block is not known")
	}
	block := time / samples
	if err := v.SeekTo(v.start + block*int64(v.Format.BlockAlign)); err != nil {
		return err
	}
	v.block = uint32(block)
	v.In.SetNextTimes(s, block*samples)
	return nil
}

func probeMSF(start head) int {
	if !start.Has(0, "MSF") || start.Number(big, 8) == 0 || start.Number(big, 16) == 0 {
		return 0
	}
	if start.Number(big, 4) > 16 {
		return avformat.ProbeScoreMax / 5 // The port does not know the codec.
	}
	return avformat.ProbeScoreMax / 3 * 2
}

func openMSF(f *file) error {
	const usualSize = 1024 // The number of bytes of a packet for each channel, if the codec has no blocks.
	f.Order = big
	f.Skip(4)
	codec := f.Unsigned()
	if err := f.SetChannels(f.Int(), math.MaxInt32/usualSize-1); err != nil {
		return err
	}
	size := f.Int()
	if err := f.ReadRate(); err != nil {
		return err
	}
	p := &f.Format
	channels := p.Layout.Channels
	switch codec {
	case 0:
		p.ID = avcodec.ID("pcm_s16be")
	case 1:
		p.ID = avcodec.PCMS16LE
	case 3:
		p.ID, p.BlockAlign = "adpcm_psx", psxBlock*channels
	case 4, 5, 6:
		if channels > math.MaxUint16/2048 {
			return fmt.Errorf("%d channels: %w", channels, avutil.ErrInvalidData)
		}
		f.setATRAC3(codec)
	case 7:
		p.ID, f.Parsing = avcodec.MP3, avformat.ParseRaw
	default:
		return unknownCodec(codec)
	}
	if f.PacketSize = p.BlockAlign; f.PacketSize == 0 {
		f.PacketSize = usualSize * channels
	}
	f.Duration = p.SamplesIn(size)
	f.Skip(0x40 - f.Tell())
	return nil
}

func probeXVAG(start head) int {
	if start.Has(0, "XVAG") && start.Has(32, "fmat") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openXVAG(f *file) error {
	const mp3Block = 0x1000
	f.Skip(4)
	offset := f.Unsigned()
	if swapped := bits.ReverseBytes32(offset); offset > swapped {
		offset, f.Order = swapped, binary.ByteOrder(big)
	}
	f.Skip(28)
	codec, channels := f.Unsigned(), f.Int()
	f.Skip(4)
	f.Duration = int64(f.Unsigned())
	f.Skip(8)
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(channels, mostChannels); err != nil {
		return err
	}
	if codec != 0x1C {
		return unknownCodec(codec)
	}
	f.Format.ID, f.Format.BlockAlign = "adpcm_psx", psxBlock*channels
	f.Skip(int64(offset) - f.Tell())
	// Some files contain MP3 data, but the code of the codec is the same.
	if f.Big16() == 0xFFFB {
		f.Format.ID, f.Format.BlockAlign, f.Parsing = avcodec.MP3, mp3Block, avformat.ParseRaw
	}
	f.Skip(-2)
	return nil
}

func probeSVS(start head) int {
	if len(start) >= 32 && start.Has(0, "SVS\x00") && start.Number(little, 16) != 0 {
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

func openSVS(f *file) error {
	const header = 32
	f.Skip(16)
	pitch := int64(f.Unsigned())
	f.Skip(12)
	f.Format.ID, f.Format.Layout, f.Format.BlockAlign = "adpcm_psx", avutil.DefaultLayout(2), 2*psxBlock
	f.Format.SampleRate = int(int32(avutil.Rescale(pitch, 48000, 4096, avutil.RoundUp)))
	f.PacketSize, f.Complete, f.AtZero = 256*f.Format.BlockAlign, true, true
	f.Duration = f.DurationOf(header)
	return nil
}
