// Demuxers for the audio files of games for the GameCube, the Xbox, the Dreamcast and the 3DO, and for several consoles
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

// Ported to Go from libavformat/afc.c, libavformat/adp.c, libavformat/ast.c, libavformat/astdec.c, libavformat/rsd.c, libavformat/fsb.c, libavformat/sdns.c, libavformat/dcstr.c, libavformat/redspark.c, libavformat/3dostr.c and libavformat/genh.c in FFmpeg 9.1.

package gameaudio

import (
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:     avformat.Descriptor{Name: "afc", LongName: "AFC", Extensions: []string{"afc"}},
		NoBinarySearch: true, NoGenericSeek: true, NoByteSeek: true,
	}, nil, openAFC)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "adp", LongName: "ADP", Extensions: []string{"adp", "dtk"}}}, probeADP, openADP)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ast", LongName: "AST (Audio Stream)", Extensions: []string{"ast"}}, GenericIndex: true,
	}, probeAST, openAST)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rsd", LongName: "GameCube RSD", Extensions: []string{"rsd"}}, GenericIndex: true,
	}, probeRSD, openRSD)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "fsb", LongName: "FMOD Sample Bank", Extensions: []string{"fsb"}}, GenericIndex: true,
	}, probeFSB, openFSB)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sdns", LongName: "Xbox SDNS", Extensions: []string{"sdns"}}, GenericIndex: true,
	}, probeSDNS, openSDNS)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "dcstr", LongName: "Sega DC STR", Extensions: []string{"str"}},
		GenericIndex: true, NoByteSeek: true, NoBinarySearch: true,
	}, probeDCSTR, openDCSTR)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "genh", LongName: "GENeric Header", Extensions: []string{"genh"}}}, probeGENH, openGENH)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "redspark", LongName: "RedSpark", Extensions: []string{"rsd"}},
	}, probeRedSpark, openRedSpark)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "3dostr", LongName: "3DO STR", Extensions: []string{"str"}},
		GenericIndex: true,
	}, probe3DO, open3DO)
}

func openAFC(f *file) error {
	const header, block, blocks = 32, 18, 128
	f.Order = big
	f.Format.ID, f.Format.Layout, f.Format.Extradata = "adpcm_afc", avutil.DefaultLayout(2), []byte{16}
	end := int64(f.Unsigned()) + header
	f.Duration, f.Format.SampleRate = int64(f.Unsigned()), int(f.Big16())
	f.Skip(22)
	f.ReadBlock = func(p *avcodec.Packet) error {
		size := min(end-f.Tell(), block*blocks)
		if size <= 0 {
			return io.EOF
		}
		return f.ReadPacket(p, int(size))
	}
	return nil
}

// probeADP examines the start of blocks. The 2 bytes at the start of each block occur two times.
//
// Parameters:
//   - start: the start of the file.
func probeADP(start head) int {
	const block = 32
	if len(start) < block {
		return 0
	}
	changes, last := 0, byte(0)
	for i := 0; i < len(start)-3; i += block {
		if start[i] != start[i+2] || start[i+1] != start[i+3] {
			return 0
		}
		if start[i] != last {
			changes++
		}
		last = start[i]
	}
	switch {
	case changes <= 1:
		return 0
	case len(start) < 260:
		return 1
	}
	return avformat.ProbeScoreMax / 4
}

func openADP(f *file) error {
	f.Format.ID, f.Format.Layout, f.Format.SampleRate = "adpcm_dtk", avutil.DefaultLayout(2), 48000
	f.PacketSize, f.AtZero, f.Duration = 1024, true, f.DurationOf(0)
	return nil
}

func probeAST(start head) int {
	channels, rate := start.Half(big, 12), start.Number(big, 16)
	switch {
	case !start.Has(0, "STRM"):
		return 0
	case start.Half(big, 10) == 0, channels == 0, channels > 256, rate == 0, rate > 8*48000:
		return avformat.ProbeScoreMax / 8
	}
	return avformat.ProbeScoreMax / 3 * 2
}

func openAST(f *file) error {
	f.Order = big
	f.Skip(8)
	switch f.Big16() {
	case 0:
		f.Format.ID = "adpcm_afc"
	case 1:
		f.Format.ID = "pcm_s16be_planar"
	}
	if size := f.Big16(); size != 16 {
		return fmt.Errorf("a sample has %d bits: %w", size, avutil.ErrInvalidData)
	}
	if err := f.SetChannels(int(f.Big16()), math.MaxUint16); err != nil {
		return err
	}
	if channels := f.Format.Layout.Channels; channels == 2 || channels == 4 {
		f.Format.Layout = avutil.DefaultLayout(channels)
	}
	f.Skip(2)
	if err := f.ReadRate(); err != nil {
		return err
	}
	f.Duration, f.AtZero, f.ReadBlock = int64(f.Unsigned()), true, f.readBLCK
	f.Skip(40)
	return nil
}

// readBLCK reads a block with its header from an AST file.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readBLCK(p *avcodec.Packet) error {
	const padding = 24
	if f.EOF() {
		return io.EOF
	}
	position := f.Tell()
	tag, size := f.Tag(), int64(f.Unsigned())*int64(f.Format.Layout.Channels)
	if size > math.MaxInt32 {
		return fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := f.Skip(padding); err != nil && !f.Seekable() {
		return err
	}
	if tag != "BLCK" {
		f.Skip(size)
		return fmt.Errorf("unknown block %q: %w", tag, avutil.ErrInvalidData)
	}
	err := f.ReadPacket(p, int(size))
	p.Position = position
	return err
}

// rsdTags lists the codes of the codecs in RSD files.
var rsdTags = avformat.TagTables{avformat.ParseTags(`
adpcm_ima_rad: RADP
adpcm_ima_wav: XADP
adpcm_psx: 0x20474156
adpcm_thp: WADP
adpcm_thp_le: GADP
pcm_s16be: PCMB
pcm_s16le: 0x204D4350
xma2: 0x20414D58
`)}

func probeRSD(start head) int {
	if !start.Has(0, "RSD") || len(start) < 4 || start[3] < '2' || start[3] > '6' {
		return 0
	}
	if channels, rate := start.Number(little, 8), start.Number(little, 16); channels > 256 || channels == 0 || rate > 8*48000 || rate == 0 {
		return avformat.ProbeScoreMax / 8
	}
	return avformat.ProbeScoreMax
}

func openRSD(f *file) error {
	const (
		tables    = 0x1A4 // The position of the coefficients for GameCube ADPCM.
		usualSize = 1024
	)
	p, start := &f.Format, 0x800
	f.Skip(3)
	version := f.Byte() - '0'
	p.Tag = f.Unsigned()
	if p.ID = rsdTags.Codec(p.Tag); p.ID == avcodec.None {
		return unknownCodec(p.Tag)
	}
	if err := f.SetChannels(f.Int(), math.MaxInt32/36); err != nil {
		return err
	}
	channels := p.Layout.Channels
	f.Skip(4) // The number of bits of a sample.
	if p.SampleRate = f.Int(); p.SampleRate == 0 {
		return fmt.Errorf("the sample rate is zero: %w", avutil.ErrInvalidData)
	}
	f.Skip(4)
	f.PacketSize, f.ReadBlock = usualSize, nil
	switch p.ID {
	case "xma2":
		p.BlockAlign, p.Extradata, f.ReadBlock = 2048, make([]byte, 34), f.readXMA
	case "adpcm_psx":
		p.BlockAlign, f.PacketSize = psxBlock*channels, 0
	case "adpcm_ima_rad":
		p.BlockAlign, f.PacketSize = 20*channels, 0
	case "adpcm_ima_wav":
		if version == 2 {
			start = f.Int()
		}
		p.BlockAlign, p.BitsPerCodedSample, f.PacketSize = 36*channels, 4, 0
	case "adpcm_thp_le":
		// These files have only one channel. Thus there is only one table.
		start = f.Int()
		table, err := f.Bytes(thpTable)
		if err != nil {
			return err
		}
		p.Extradata = table
	case "adpcm_thp":
		p.BlockAlign = thpBlock * channels
		f.Skip(tables - f.Tell())
		if err := f.readTables(8); err != nil {
			return err
		}
		if channels > 1 {
			f.ReadBlock = f.readPairs
		}
	default:
		if version != 4 {
			start = f.Int()
		}
	}
	if start < 0 {
		return fmt.Errorf("the samples start at %d: %w", start, avutil.ErrInvalidData)
	}
	if size := f.Size() - int64(start); f.Seekable() && size >= 0 && size <= math.MaxInt32 {
		switch p.ID {
		case "xma2":
		case "adpcm_thp":
			f.Duration = size / int64(p.BlockAlign) * 14
		case avcodec.ID("pcm_s16be"), avcodec.PCMS16LE:
			f.Duration = size / 2 / int64(channels)
		default:
			f.Duration = p.SamplesIn(int(size))
		}
	}
	f.Skip(int64(start) - f.Tell())
	if p.ID == "xma2" {
		f.Skip(int64(f.Big32() + f.Big32()))
		f.Duration = int64(f.Big32())
	}
	return nil
}

func probeFSB(start head) int {
	if start.Has(0, "FSB") && len(start) > 3 && start[3] >= '1' && start[3] <= '5' && start.Number(little, 4) == 1 {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openFSB(f *file) error {
	const gap = 14 // The number of bytes after the coefficients of a channel.
	f.Skip(3)
	version := f.Byte() - '0'
	if version != 3 && version != 4 {
		return fmt.Errorf("version %d of the format: %w", version, avutil.ErrUnsupported)
	}
	f.Skip(4)
	p, start, code, tables := &f.Format, int64(f.Unsigned()), uint32(0), int64(0)
	if version == 3 {
		f.Skip(44)
		f.Duration = int64(f.Unsigned())
		f.Skip(12)
		code, start, tables = f.Unsigned(), int64(uint32(start+0x18)), 0x68
		p.ID = codecFSB3(code)
	} else {
		f.Skip(80)
		f.Duration = int64(f.Unsigned())
		code, start, tables = f.Big32(), int64(uint32(start+0x30)), 0x80
		p.ID = codecFSB4(code)
	}
	if p.ID == avcodec.None && version == 4 {
		return unknownCodec(code)
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	f.Skip(6)
	if err := f.SetChannels(int(f.Uint16(little)), math.MaxUint16); err != nil {
		return err
	}
	channels := p.Layout.Channels
	switch p.ID {
	case avcodec.PCMS16LE:
		p.BlockAlign = 4096 * channels
	case "adpcm_ima_wav":
		p.BlockAlign, p.BitsPerCodedSample = 36*channels, 4
	case "adpcm_psx":
		p.BlockAlign = psxBlock * channels
	case "adpcm_thp":
		p.BlockAlign = thpBlock * channels
		f.SeekTo(tables)
		if err := f.readTables(gap); err != nil {
			return err
		}
		if channels > 1 {
			f.ReadBlock = f.readPairs
		}
	case "xma2":
		p.BlockAlign, p.Extradata, f.ReadBlock = 2048, make([]byte, 34), f.readXMA
	default:
		return unknownCodec(code)
	}
	f.Skip(start - f.Tell())
	return nil
}

// codecFSB3 returns the codec of a file with version 3, or [avcodec.None].
//
// Parameters:
//   - flags: the properties of the samples.
func codecFSB3(flags uint32) avcodec.ID {
	switch {
	case flags&0x00000100 != 0:
		return avcodec.PCMS16LE
	case flags&0x00400000 != 0:
		return "adpcm_ima_wav"
	case flags&0x00800000 != 0:
		return "adpcm_psx"
	case flags&0x02000000 != 0:
		return "adpcm_thp"
	}
	return avcodec.None
}

// codecFSB4 returns the codec of a file with version 4, or [avcodec.None].
//
// Parameters:
//   - flags: the properties of the samples.
func codecFSB4(flags uint32) avcodec.ID {
	switch flags {
	case 0x40001001, 0x00001005, 0x40001081, 0x40200001:
		return "xma2"
	case 0x40000802:
		return "adpcm_thp"
	}
	return avcodec.None
}

func probeSDNS(start head) int {
	channels := start.Number(big, 12)
	if start.Has(0, "SDNS") && start.Number(big, 8) != 0 && channels != 0 && channels <= 128 {
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

// openSDNS reads the header of an SDNS file, and makes the configuration of the codec. The configuration has a description for
// each pair of channels.
//
// Parameters:
//   - f: the file.
func openSDNS(f *file) error {
	const header, description, channelsAt = 8, 20, 17
	f.Order = big
	f.Skip(8)
	rateErr := f.ReadRate()
	channels := f.Int()
	if err := f.SetChannels(channels, 128); err != nil {
		return err
	}
	if rateErr != nil {
		return rateErr
	}
	streams := (channels + 1) / 2
	extradata := make([]byte, header+description*streams)
	extradata[4] = byte(streams)
	for i := range streams {
		extradata[header+description*i+channelsAt] = byte(min(2, channels-2*i))
	}
	f.Format.ID, f.Format.Layout, f.Format.BlockAlign, f.Format.Extradata = "xma1", avutil.DefaultLayout(channels), 2048, extradata
	f.SeekTo(0x1000)
	return nil
}

func probeDCSTR(start head) int {
	if start.Has(213, "Sega Stream") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openDCSTR(f *file) error {
	channels := f.Int()
	if err := f.ReadRate(); err != nil {
		return err
	}
	codec, block := f.Unsigned(), f.Int()
	f.Skip(4)
	f.Duration = int64(f.Unsigned())
	groups := f.Int()
	if channels <= 0 || groups <= 0 || groups > math.MaxInt32/channels {
		return fmt.Errorf("%d x %d channels: %w", channels, groups, avutil.ErrInvalidData)
	}
	if err := f.SetChannels(channels*groups, math.MaxInt32); err != nil {
		return err
	}
	if err := f.SetBlock(block); err != nil {
		return err
	}
	switch codec {
	case 4:
		f.Format.ID = "adpcm_aica"
	case 16:
		f.Format.ID = "pcm_s16le_planar"
	default:
		return unknownCodec(codec)
	}
	f.Skip(0x800 - f.Tell())
	return nil
}

func probeGENH(start head) int {
	if channels := start.Number(little, 4); start.Has(0, "GENH") && channels != 0 && channels <= 0xFFFF {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

// openGENH reads a header that a program made for samples from a different file. The program and not the game made this header.
//
// Parameters:
//   - f: the file.
func openGENH(f *file) error {
	f.Skip(4)
	if err := f.SetChannels(f.Int(), math.MaxInt32); err != nil {
		return err
	}
	p, channels := &f.Format, f.Format.Layout.Channels
	if channels <= 2 {
		p.Layout = avutil.DefaultLayout(channels)
	}
	block := f.Int()
	if block < 0 || block > math.MaxInt32/channels {
		return fmt.Errorf("a block has %d bytes: %w", block, avutil.ErrInvalidData)
	}
	p.BlockAlign = block * channels
	if p.SampleRate = f.Int(); p.SampleRate < 0 {
		return fmt.Errorf("the sample rate is %d: %w", p.SampleRate, avutil.ErrInvalidData)
	}
	f.Skip(4)
	f.Duration = int64(f.Unsigned())
	if err := f.setCodecGENH(f.Unsigned()); err != nil {
		return err
	}
	start, header := f.Unsigned(), f.Unsigned()
	if header > start {
		return fmt.Errorf("the header has %d bytes, but the samples start at %d: %w", header, start, avutil.ErrInvalidData)
	}
	if header == 0 {
		start = 0x800
	}
	if p.ID == "adpcm_thp" {
		if err := f.openPairsGENH(block); err != nil {
			return err
		}
	}
	if p.BlockAlign <= 0 {
		return fmt.Errorf("the size of a block is not known: %w", avutil.ErrInvalidData)
	}
	if p.ID == "sdx2_dpcm" {
		f.PacketSize = p.BlockAlign * 1024
	}
	f.Skip(int64(start) - f.Tell())
	return nil
}

// setCodecGENH sets the codec of a GENH file.
//
// Parameters:
//   - code: the code of the codec.
func (f *file) setCodecGENH(code uint32) error {
	p := &f.Format
	switch code {
	case 0:
		p.ID = "adpcm_psx"
	case 1, 11:
		const block = 36
		if p.Layout.Channels > math.MaxInt32/block {
			return fmt.Errorf("%d channels: %w", p.Layout.Channels, avutil.ErrInvalidData)
		}
		p.ID, p.BitsPerCodedSample, p.BlockAlign = "adpcm_ima_wav", 4, block*p.Layout.Channels
	case 2:
		p.ID = "adpcm_dtk"
	case 3, 4, 5:
		if p.ID = [...]avcodec.ID{avcodec.ID("pcm_s16be"), avcodec.PCMS16LE, "pcm_s8"}[code-3]; p.BlockAlign > 0 {
			p.ID += "_planar"
		}
	case 6:
		if p.BlockAlign > math.MaxInt32/1024 {
			return fmt.Errorf("a block has %d bytes: %w", p.BlockAlign, avutil.ErrInvalidData)
		}
		p.ID = "sdx2_dpcm"
	case 7:
		p.ID, p.Extradata = "adpcm_ima_ws", []byte{3, 0}
	case 10:
		p.ID = "adpcm_aica"
	case 12:
		p.ID = "adpcm_thp"
	case 13:
		p.ID = "pcm_u8"
	case 17:
		p.ID = "adpcm_ima_qt"
	default:
		return unknownCodec(code)
	}
	return nil
}

// openPairsGENH reads the coefficients of GameCube ADPCM and the method that puts the channels in the file.
//
// Parameters:
//   - interleave: the number of bytes of a channel before the bytes of the subsequent channel.
func (f *file) openPairsGENH(interleave int) error {
	p, channels := &f.Format, f.Format.Layout.Channels
	positions, inPairs, split := [2]uint32{f.Unsigned(), f.Unsigned()}, f.Unsigned() == 1, f.Unsigned()&1 != 0
	if channels > 2 || split {
		return fmt.Errorf("the coefficients of %d channels: %w", channels, avutil.ErrUnsupported)
	}
	for _, position := range positions[:channels] {
		f.SeekTo(int64(position))
		table, err := f.Bytes(thpTable)
		if err != nil {
			return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
		}
		p.Extradata = append(p.Extradata, table...)
	}
	if !inPairs {
		return nil
	}
	if p.BlockAlign = thpBlock * channels; interleave != 1 && interleave != 2 && interleave != 4 {
		return fmt.Errorf("the channels change after %d bytes: %w", interleave, avutil.ErrInvalidData)
	}
	if channels > 1 {
		f.ReadBlock = func(q *avcodec.Packet) error {
			if interleave != 2 {
				return fmt.Errorf("the channels change after %d bytes: %w", interleave, avutil.ErrUnsupported)
			}
			err := f.readPairs(q)
			q.Position = -1 // As in FFmpeg, the packet has no position.
			return err
		}
	}
	return nil
}

// decryptRedSpark decrypts the start of a RedSpark file. The first word is always "RedS", which gives the key.
//
// Parameters:
//   - data: the encrypted data. Its size must be a multiple of 4.
func decryptRedSpark(data []byte) {
	const first = 0x52656453
	key := big.Uint32(data) ^ first
	big.PutUint32(data, first)
	key = bits.RotateLeft32(key, 11)
	for i := 4; i < len(data); i += 4 {
		key += bits.RotateLeft32(key, 3)
		big.PutUint32(data[i:], big.Uint32(data[i:])^key)
	}
}

func probeRedSpark(start head) int {
	if len(start) < 8 {
		return 0
	}
	name := append([]byte(nil), start[:8]...)
	if decryptRedSpark(name); string(name) == "RedSpark" {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openRedSpark(f *file) error {
	const (
		headerSize = 4096
		gap        = 14 // The number of bytes after the coefficients of a channel.
		samples    = 14 // The number of samples in a packet.
	)
	header := make([]byte, headerSize)
	f.Read(header)
	decryptRedSpark(header)
	p := &f.Format
	if p.SampleRate = int(int32(big.Uint32(header[0x3C:]))); p.SampleRate <= 0 || p.SampleRate > 96000 {
		return fmt.Errorf("the sample rate is %d: %w", p.SampleRate, avutil.ErrInvalidData)
	}
	f.Duration = int64(big.Uint32(header[0x40:]) * samples)
	channels := int(header[0x4E])
	tables := 0x54 + channels*8
	if header[0x4F] != 0 { // The file has a loop.
		tables += 16
	}
	if channels == 0 || tables+channels*(thpTable+gap) > headerSize {
		return fmt.Errorf("%d channels: %w", channels, avutil.ErrInvalidData)
	}
	for c := range channels {
		p.Extradata = append(p.Extradata, header[tables+c*(thpTable+gap):][:thpTable]...)
	}
	p.ID, p.Layout = "adpcm_thp", avutil.ChannelLayout{Channels: channels}
	position, size := int64(0), thpBlock*channels
	f.ReadBlock = func(p *avcodec.Packet) error {
		if f.EOF() || position == f.Duration {
			return io.EOF
		}
		if err := f.ReadPacket(p, size); err != nil || p.Corrupt {
			return fmt.Errorf("a packet is too short: %w", avutil.ErrInvalidData)
		}
		position, p.Duration = position+samples, samples
		return nil
	}
	return nil
}

// probe3DO examines the parts at the start of the file until it finds the header of the audio.
//
// Parameters:
//   - start: the start of the file.
func probe3DO(start head) int {
	const audioHeader = 56
	for at := 0; at < len(start); {
		size := start.Number(big, at+4)
		if size < 8 || int64(len(start)-at) < int64(size) {
			return 0
		}
		if start.Has(at, "SNDS") {
			if size >= audioHeader+8 && start.Has(at+16, "SHDR") && start.Number(big, at+44) != 0 && start.Number(big, at+48) != 0 && start.Has(at+52, "SDX2") {
				return avformat.ProbeScoreMax
			}
			return 0
		}
		at += int(size)
	}
	return 0
}

// open3DO finds the header of the audio in the parts of the file.
//
// Parameters:
//   - f: the file.
func open3DO(f *file) error {
	const unknown = math.MaxUint32
	f.Order, f.ReadBlock = big, f.read3DO
	for control := uint32(unknown); !f.EOF(); {
		tag, size := f.Tag(), f.Unsigned()
		if size < 8 {
			return fmt.Errorf("a part of the file has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		size -= 8
		switch tag {
		case "CTRL":
			control = size
		case "SHDR":
			if size > 0x78 {
				f.Skip(0x74)
				if size -= 0x78; f.Tag() == "CTRL" && size > 4 {
					control = f.Unsigned()
					size -= 4
				}
			}
		case "SNDS":
			return f.readHeader3DO(size, control == 20 || control == 3 || control == unknown)
		}
		f.Skip(int64(size))
	}
	return unknownCodec(0)
}

// readHeader3DO reads the header of the audio in a 3DO file.
//
// Parameters:
//   - size: the number of bytes of the header.
//   - inSamples: true if the duration is the number of samples and not of groups of 16 samples.
func (f *file) readHeader3DO(size uint32, inSamples bool) error {
	const used = 56
	f.Skip(8)
	if size < used || f.Tag() != "SHDR" {
		return fmt.Errorf("the header of the audio is not correct: %w", avutil.ErrInvalidData)
	}
	f.Skip(24)
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(f.Int(), math.MaxInt32); err != nil {
		return err
	}
	if codec := f.Tag(); codec != "SDX2" {
		return fmt.Errorf("the codec %q: %w", codec, avutil.ErrUnsupported)
	}
	f.Skip(4)
	channels := f.Format.Layout.Channels
	samples := f.Unsigned()
	if samples--; !inSamples {
		samples = (samples + 1) * 16
	}
	f.Format.ID, f.Format.BlockAlign, f.Duration = "sdx2_dpcm", channels, int64(samples/uint32(channels))
	f.Skip(int64(size - used))
	return nil
}

// read3DO reads the next part of the file that has audio.
//
// Parameters:
//   - p: receives the packet.
func (f *file) read3DO(p *avcodec.Packet) error {
	const header = 16
	for !f.EOF() {
		position := f.Tell()
		tag, size := f.Tag(), f.Unsigned()
		if size == 0 {
			continue
		}
		if size < 8 {
			return fmt.Errorf("a part of the file has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		if size -= 8; tag != "SNDS" {
			f.Skip(int64(size))
			continue
		}
		f.Skip(8)
		if size <= header || f.Tag() != "SSMP" {
			return fmt.Errorf("a part of the audio is not correct: %w", avutil.ErrInvalidData)
		}
		f.Skip(4)
		size -= header
		err := f.ReadPacket(p, int(int32(size)))
		p.Position, p.Duration = position, int64(size)/int64(f.Format.Layout.Channels)
		return err
	}
	return io.EOF
}
