// Demuxers for the audio files of computer games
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

// Ported to Go from libavformat/apc.c, libavformat/boadec.c, libavformat/xa.c, libavformat/westwood_aud.c, libavformat/fwse.c, libavformat/wady.c, libavformat/derf.c and libavformat/kvag.c in FFmpeg 9.1.

package gameaudio

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "apc", LongName: "CRYO APC"}}, probeAPC, openAPC)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "boa", LongName: "Black Ops Audio"}, GenericIndex: true}, probeBOA, openBOA)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "xa", LongName: "Maxis XA"}}, probeXA, openXA)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "wsaud", LongName: "Westwood Studios audio"}}, probeAUD, openAUD)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "fwse", LongName: "Capcom's MT Framework sound", Extensions: []string{"fwse"}},
	}, probeFWSE, openFWSE)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "wady", LongName: "Marble WADY", Extensions: []string{"way"}}, GenericIndex: true,
	}, probeWADY, openWADY)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "kvag", LongName: "Simon & Schuster Interactive VAG"}}, probeKVAG, openKVAG)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "alp", LongName: "LEGO Racers ALP"}}, probeALP, openALP)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "apm", LongName: "Ubisoft Rayman 2 APM"}}, probeAPM, openAPM)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "derf", LongName: "Xilam DERF", Extensions: []string{"adp"}},
	}, probeDERF, openDERF)
}

// oneOrTwo returns the usual layout for a file that can only have 1 or 2 channels.
//
// Parameters:
//   - stereo: true if there are 2 channels.
func oneOrTwo(stereo bool) avutil.ChannelLayout {
	if stereo {
		return avutil.DefaultLayout(2)
	}
	return avutil.DefaultLayout(1)
}

func probeAPC(start head) int {
	if start.Has(0, "CRYO_APC") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openAPC(f *file) error {
	p := &f.Format
	f.Skip(16) // The name of the format, its version and the number of samples.
	p.SampleRate = f.Int()
	predictors, err := f.Bytes(8)
	if err != nil {
		return err
	}
	p.ID, p.Extradata, p.Layout, p.BitsPerCodedSample, p.BlockAlign = "adpcm_ima_apc", predictors, oneOrTwo(f.Unsigned() != 0), 4, 1
	p.BitRate = 4 * int64(p.Layout.Channels) * int64(p.SampleRate)
	f.PacketSize, f.NoRate = 4096, true
	return nil
}

func probeBOA(start head) int {
	const header = 2096
	if len(start) < header || start.Number(little, 0) != 1 || start.Number(little, 8) > 100000 || start.Number(little, 12) > 8 ||
		start.Number(little, 16) != header || start.Half(little, 25) != header {
		return 0
	}
	if block := start.Number(little, 21); block == 0 || start.Number(little, 48)%block != 0 {
		return 0
	}
	return avformat.ProbeScoreExtension
}

func openBOA(f *file) error {
	f.Skip(8)
	f.Format.ID, f.Format.SampleRate, f.NoRate = "adpcm_ms", f.Int(), true
	if err := f.SetChannels(f.Int(), mostChannels); err != nil {
		return err
	}
	start := int64(f.Unsigned())
	f.Skip(1)
	block := f.Int()
	if block > math.MaxInt32/mostChannels {
		return fmt.Errorf("a block has %d bytes: %w", block, avutil.ErrInvalidData)
	}
	if err := f.SetBlock(block); err != nil {
		return err
	}
	f.SeekTo(start)
	return nil
}

func probeXA(start head) int {
	if len(start) < 24 || !start.Has(0, "XA\x00\x00") && !start.Has(0, "XAI\x00") && !start.Has(0, "XAJ\x00") {
		return 0
	}
	channels, rate, bits := start.Half(little, 10), start.Number(little, 12), start.Half(little, 22)
	if channels == 0 || channels > 8 || rate == 0 || rate > 192000 || bits < 4 || bits > 32 {
		return 0
	}
	return avformat.ProbeScoreExtension
}

func openXA(f *file) error {
	const block, samples = 15, 28 // For each channel, there is one byte with the parameters and 14 bytes with samples.
	p := &f.Format
	f.Skip(4)
	decoded := f.Unsigned()
	f.Skip(2)
	channels := int(f.Uint16(little))
	p.SampleRate = f.Int()
	f.Skip(8) // The number of bytes in a second, and the size of a block and of a sample.
	if channels == 0 || p.SampleRate == 0 {
		return fmt.Errorf("%d channels with the sample rate %d: %w", channels, p.SampleRate, avutil.ErrInvalidData)
	}
	p.ID, p.Layout = "adpcm_ea_maxis_xa", avutil.ChannelLayout{Channels: channels}
	p.BitRate = max(0, min(block*8*int64(channels)*int64(p.SampleRate)/samples, math.MaxInt32))
	f.AtZero = true
	read, size := uint32(0), block*channels
	f.ReadBlock = func(p *avcodec.Packet) error {
		if read >= decoded {
			return io.EOF
		}
		if err := f.ReadPacket(p, size); err != nil {
			return err
		}
		read += uint32(size)
		p.Duration = samples
		return nil
	}
	return nil
}

const (
	audHeader    = 12
	audSignature = 0x0000DEAF // The end of the header of each block.
)

// probeAUD examines the start of a Westwood file. The format has no signature. Thus the function examines all fields.
//
// Parameters:
//   - start: the start of the file.
func probeAUD(start head) int {
	if len(start) < audHeader+8 {
		return 0
	}
	rate := start.Half(little, 0)
	if rate < 8000 || rate > 48000 || start[10]&0xFC != 0 || start[11] != 99 && start[11] != 1 || start.Number(little, 16) != audSignature {
		return 0
	}
	return avformat.ProbeScoreExtension
}

func openAUD(f *file) error {
	header, err := f.Bytes(audHeader)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	p := &f.Format
	p.SampleRate, p.Layout, f.ReadBlock = int(little.Uint16(header)), oneOrTwo(header[10]&1 != 0), f.readAUD
	switch codec := header[11]; {
	case codec == 1 && p.Layout.Channels == 1:
		p.ID, f.ReadBlock = "westwood_snd1", f.readSND1
	case codec == 99:
		p.ID, p.BitsPerCodedSample = "adpcm_ima_ws", 4
		p.BitRate = 4 * int64(p.Layout.Channels) * int64(p.SampleRate)
	default:
		return unknownCodec(uint32(codec))
	}
	return nil
}

// readHeaderAUD reads the header of a block and returns the size of the data in the file and after decompression.
func (f *file) readHeaderAUD() (size, decoded uint16, err error) {
	header, err := f.Bytes(8)
	if err != nil || little.Uint32(header[4:]) != audSignature {
		return 0, 0, fmt.Errorf("a block has no correct header: %w", avutil.ErrInvalidData)
	}
	return little.Uint16(header), little.Uint16(header[2:]), nil
}

// readAUD reads a block of ADPCM.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readAUD(p *avcodec.Packet) error {
	size, _, err := f.readHeaderAUD()
	if err != nil {
		return err
	}
	if err := f.ReadPacket(p, int(size)); size > 0 && (err != nil || p.Corrupt) {
		return fmt.Errorf("a block is too short: %w", avutil.ErrInvalidData)
	}
	p.Duration = 2 * int64(size) / int64(f.Format.Layout.Channels)
	return nil
}

// readSND1 reads a block of the older codec. The packet also has the two sizes, as in VQA files, because the decoder must know if
// the samples are compressed.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readSND1(p *avcodec.Packet) error {
	size, decoded, err := f.readHeaderAUD()
	if err != nil {
		return err
	}
	data, err := f.Bytes(int64(size))
	if err != nil {
		return fmt.Errorf("a block is too short: %w", avutil.ErrInvalidData)
	}
	p.Allocate(4 + len(data))
	little.PutUint16(p.Data, decoded)
	little.PutUint16(p.Data[2:], size)
	copy(p.Data[4:], data)
	p.Duration = int64(decoded)
	return nil
}

func probeFWSE(start head) int {
	version, channels := start.Number(little, 4), start.Number(little, 16)
	if start.Has(0, "FWSE") && (version == 2 || version == 3) && (channels == 1 || channels == 2) {
		return avformat.ProbeScoreMax / 4 * 3
	}
	return 0
}

func openFWSE(f *file) error {
	f.Skip(4)
	if version := f.Unsigned(); version != 2 && version != 3 {
		return fmt.Errorf("version %d of the format: %w", version, avutil.ErrInvalidData)
	}
	f.Skip(4)
	start := int64(f.Unsigned())
	if err := f.SetChannels(f.Int(), 2); err != nil {
		return err
	}
	f.Format.ID, f.Format.SampleFormat, f.Format.BlockAlign = "adpcm_ima_mtf", avutil.SampleS16, 1
	f.Format.Layout = avutil.DefaultLayout(f.Format.Layout.Channels)
	f.Duration, f.PCM = int64(f.Unsigned()), audiofile.PCMPackets
	if err := f.ReadRate(); err != nil {
		return err
	}
	f.Skip(start - f.Tell())
	return nil
}

func probeWADY(start head) int {
	channels := start.Half(little, 6)
	if start.Has(0, "WADY\x00") && start.Half(little, 4) != 0 && channels != 0 && channels <= 2 && int32(start.Number(little, 8)) > 0 {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

func openWADY(f *file) error {
	f.Skip(5)
	shift, err := f.Bytes(1)
	if err != nil {
		return err
	}
	channels := int(f.Uint16(little))
	if channels == 0 {
		return fmt.Errorf("the file has no channels: %w", avutil.ErrInvalidData)
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	f.Skip(4)
	f.Format.ID, f.Format.SampleFormat, f.Format.Extradata = "wady_dpcm", avutil.SampleS16, shift
	f.Format.Layout, f.Format.BlockAlign = avutil.DefaultLayout(channels), channels
	f.Duration, f.PCM = int64(f.Unsigned()), audiofile.PCM
	f.SeekTo(0x30)
	return nil
}

func probeKVAG(start head) int {
	if start.Has(0, "KVAG") {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

func openKVAG(f *file) error {
	const header = 14
	data, err := f.Bytes(header)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	p := &f.Format
	if p.SampleRate = int(int32(little.Uint32(data[8:]))); p.SampleRate <= 0 {
		return fmt.Errorf("the sample rate is %d: %w", p.SampleRate, avutil.ErrInvalidData)
	}
	p.ID = "adpcm_ima_ssi"
	f.setIMA(oneOrTwo(little.Uint16(data[12:]) != 0))
	f.AtZero, f.Duration = true, int64(little.Uint32(data[4:])*2/uint32(p.Layout.Channels))
	f.onlyStart(header)
	return nil
}

func probeDERF(start head) int {
	if channels := start.Number(little, 4); start.Has(0, "DERF") && (channels == 1 || channels == 2) {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

func openDERF(f *file) error {
	f.Skip(4)
	if err := f.SetChannels(f.Int(), 2); err != nil {
		return err
	}
	channels := f.Format.Layout.Channels
	f.Format.ID, f.Format.SampleFormat, f.Format.Layout = "derf_dpcm", avutil.SampleS16, avutil.DefaultLayout(channels)
	f.Format.SampleRate, f.Format.BlockAlign = 22050, 1
	f.Duration, f.PCM = int64(f.Unsigned()/uint32(channels)), audiofile.PCM
	return nil
}

// setIMA sets the format of samples with 4 bits and the function that reads them.
//
// Parameters:
//   - layout: the channels.
func (f *file) setIMA(layout avutil.ChannelLayout) {
	const most = 4096 // The number of bytes of a packet.
	p := &f.Format
	p.SampleFormat, p.Layout, p.BitsPerCodedSample, p.BlockAlign = avutil.SampleS16, layout, 4, 1
	p.BitRate = 4 * int64(layout.Channels) * int64(p.SampleRate)
	f.ReadBlock = func(p *avcodec.Packet) error {
		err := f.ReadPacket(p, most)
		p.Corrupt, p.Duration = false, int64(2*len(p.Data)/layout.Channels)
		return err
	}
}

// onlyStart sets the function that finds a time. It accepts only the time zero.
//
// Parameters:
//   - start: the position of the first packet.
func (f *file) onlyStart(start int64) {
	f.SeekBlock = func(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
		if time != 0 {
			return errors.New("the demuxer can only go to the start of the file")
		}
		return f.SeekTo(start)
	}
}

func probeALP(start head) int {
	if size := start.Number(little, 4); !start.Has(0, "ALP ") || size != 8 && size != 12 || !start.Has(8, "ADPCM\x00") {
		return 0
	}
	return avformat.ProbeScoreMax - 1
}

func openALP(f *file) error {
	data, err := f.Bytes(16)
	if err != nil || probeALP(data) == 0 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	p := &f.Format
	p.ID, p.SampleRate = "adpcm_ima_alp", 22050
	if little.Uint32(data[4:]) == 12 { // It is a sound, not music.
		p.SampleRate = f.Int()
	}
	if p.SampleRate < 0 || p.SampleRate > 44100 {
		return fmt.Errorf("the sample rate %d is not supported", p.SampleRate)
	}
	channels := int(data[15])
	if channels == 0 || channels > 2 {
		return fmt.Errorf("%d channels: %w", channels, avutil.ErrInvalidData)
	}
	f.setIMA(avutil.DefaultLayout(channels))
	f.onlyStart(f.Tell())
	return nil
}

const (
	apmCodec  = 0x2000
	apmHeader = 80 // The number of bytes between the format and the samples.
	apmState  = 28 // The number of bytes of the state of the decoder.
)

func probeAPM(start head) int {
	if start.Half(little, 0) != apmCodec || !start.Has(20, "vs12") || !start.Has(96, "DATA") {
		return 0
	}
	return avformat.ProbeScoreMax - 1
}

func openAPM(f *file) error {
	data, err := f.Bytes(100)
	if err != nil || probeAPM(data) == 0 || little.Uint32(data[16:]) != apmHeader || little.Uint16(data[14:]) != 4 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	p := &f.Format
	p.ID, p.SampleRate = "adpcm_ima_apm", int(int32(little.Uint32(data[4:])))
	channels, block := int(little.Uint16(data[2:])), int(little.Uint16(data[12:]))
	if p.SampleRate > math.MaxInt32/8 || channels == 0 || channels > 2 {
		return fmt.Errorf("%d channels with the sample rate %d: %w", channels, p.SampleRate, avutil.ErrInvalidData)
	}
	header := data[20:]
	if little.Uint32(header[20:]) != 0 {
		return errors.New("a file with samples in its header is not supported")
	}
	f.setIMA(avutil.DefaultLayout(channels))
	p.BlockAlign, p.Extradata = block, header[20:][:apmState]
	f.AtZero, f.Duration = true, int64(little.Uint32(header[8:])*2/uint32(channels))
	return nil
}
