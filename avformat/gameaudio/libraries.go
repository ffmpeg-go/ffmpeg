// Demuxers for the audio files of libraries that many games use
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

// Ported to Go from libavformat/acedec.c, libavformat/binka.c, libavformat/hca.c, libavformat/musx.c and libavformat/mca.c in FFmpeg 9.1.

package gameaudio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "ace", LongName: "tri-Ace Audio Container"},
		GenericIndex: true,
	}, probeACE, openACE)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "binka", LongName: "Bink Audio", Extensions: []string{"binka"}},
		GenericIndex: true, NoTimestamps: true,
	}, probeBinka, openBinka)
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "hca", LongName: "CRI HCA", Extensions: []string{"hca"}, Options: []string{"hca_lowkey", "hca_highkey", "hca_subkey"}},
		GenericIndex: true,
	}, probeHCA, openHCA)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "musx", LongName: "Eurocom MUSX", Extensions: []string{"musx"}},
	}, probeMUSX, openMUSX)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mca", LongName: "MCA Audio Format", Extensions: []string{"mca"}},
	}, probeMCA, openMCA)
}

// setATRAC3 sets the size of a block and the configuration for ATRAC3 audio.
//
// Parameters:
//   - code: 4 is 66 kbit/s with joint stereo, 5 is 105 kbit/s and all other codes are 132 kbit/s.
func (f *file) setATRAC3(code uint32) {
	channels, size, joint := f.Format.Layout.Channels, 192, byte(0)
	switch code {
	case 4:
		size, joint = 96, 1
	case 5:
		size = 152
	}
	// The version, the size of the samples, the two values for joint stereo and the number of frames.
	extradata := []byte{1, 0, 0, 0, 0, 0, joint, 0, joint, 0, 1, 0, 0, 0}
	little.PutUint16(extradata[2:], uint16(2048*channels))
	f.Format.ID, f.Format.BlockAlign, f.Format.Extradata = "atrac3", size*channels, extradata
}

func probeACE(start head) int {
	if !start.Has(0, "AAC ") || len(start) < 0x44 {
		return 0
	}
	if position := start.Number(big, 0x40); position >= 0x44 && int64(position) <= int64(len(start)-4) && start.Has(int(position), "ASC ") {
		return avformat.ProbeScoreMax/2 + 1
	}
	return 0
}

func openACE(f *file) error {
	f.Order = big
	f.Skip(0x40)
	if position := f.Unsigned(); position >= 0x44 {
		f.Skip(int64(position) - 0x44)
	}
	if f.Tag() != "ASC " {
		return fmt.Errorf("the header of the audio is missing: %w", avutil.ErrInvalidData)
	}
	f.Skip(0xEC)
	code := f.Unsigned()
	if err := f.SetChannels(f.Int(), 8); err != nil {
		return err
	}
	size := f.Unsigned()
	if err := f.ReadRate(); err != nil {
		return err
	}
	if size == 0 {
		return fmt.Errorf("the file has no samples: %w", avutil.ErrInvalidData)
	}
	f.Skip(16)
	f.setATRAC3(code)
	f.Duration, f.AtZero = int64(size)/int64(f.Format.BlockAlign)*1024, true
	return nil
}

func probeBinka(start head) int {
	if len(start) < 6 {
		return 0
	}
	old := start.Has(0, "1FCB") && (start[4] == 1 || start[4] == 2)
	if old || start.Has(0, "ABEU\x01") && (start[5] == 1 || start[5] == 2) && start.Number(little, 8) != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openBinka reads the header of a Bink audio file. There are the files of the Bink tools, and those of the Unreal Engine.
//
// Parameters:
//   - f: the file.
func openBinka(f *file) error {
	unreal := f.Tag() == "ABEU"
	f.Skip(1)
	f.Format.ID, f.Format.Layout.Channels = "binkaudio_dct", int(f.Byte())
	if unreal {
		f.Format.Extradata = []byte{'2'}
		f.Skip(2)
		if err := f.ReadRate(); err != nil {
			return err
		}
	} else {
		f.Format.SampleRate = int(f.Uint16(little))
	}
	f.Duration = int64(f.Unsigned())
	f.Skip(8)
	f.Skip(2*int64(f.Uint16(little)) + 2) // The index.
	f.ReadBlock = func(p *avcodec.Packet) error { return f.readBinka(p, unreal) }
	return nil
}

// readBinka reads a packet and puts its size before the data, as in Bink video files.
//
// Parameters:
//   - p: receives the packet.
//   - unreal: true for a file of the Unreal Engine, in which a packet can have its duration.
func (f *file) readBinka(p *avcodec.Packet, unreal bool) error {
	const hasDuration = 0xFFFF
	position := f.Tell()
	f.Skip(2)
	if f.EOF() {
		return io.EOF
	}
	size, duration, skip := f.Uint16(little), int64(0), 0
	switch {
	case size == 0:
		return fmt.Errorf("a packet is empty: %w", avutil.ErrInvalidData)
	case unreal && size == hasDuration:
		size, duration = f.Uint16(little), int64(f.Uint16(little))
		if duration > 0 {
			samples := 1920 // The number of new samples in a frame.
			if f.Format.SampleRate < 22050 {
				samples = 480
			} else if f.Format.SampleRate < 44100 {
				samples = 960
			}
			skip = max(0, samples-int(duration))
		}
	default:
		duration = f.Format.SamplesIn(0)
	}
	data, err := f.Bytes(int64(size))
	if err != nil {
		return fmt.Errorf("a packet is too short: %w", avutil.ErrInvalidData)
	}
	p.Allocate(4 + len(data))
	little.PutUint32(p.Data, uint32(size))
	copy(p.Data[4:], data)
	p.Position, p.Duration, p.SkipEnd = position, duration, skip
	return nil
}

// hcaTag returns the name of a part of an HCA file. In encrypted files, the highest bit of each byte is set.
//
// Parameters:
//   - data: the start of the part.
func hcaTag(data []byte) string {
	tag := [4]byte{}
	for i := range min(len(data), len(tag)) {
		tag[i] = data[i] & 0x7F
	}
	return string(tag[:])
}

func probeHCA(start head) int {
	if len(start) > 12 && hcaTag(start) == "HCA\x00" && hcaTag(start[8:]) == "fmt\x00" {
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

// openHCA reads the header of an HCA file. The decoder gets the full header, and then the keys.
//
// Parameters:
//   - f: the file.
func openHCA(f *file) error {
	const (
		tagSize, keysSize = 8, 10
		samples           = 1024
	)
	f.Skip(4)
	version, size := f.Big16(), f.Big16()
	if size <= tagSize {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	data, err := f.Bytes(int64(size) - tagSize)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	extradata := big.AppendUint16([]byte("HCA\x00"), version)
	extradata = append(big.AppendUint16(extradata, size), data...)
	extradata = big.AppendUint32(extradata, uint32(f.Options.Int("hca_highkey", 0, 0, math.MaxUint32)))
	extradata = big.AppendUint32(extradata, uint32(f.Options.Int("hca_lowkey", 0, 0, math.MaxUint32)))
	extradata = big.AppendUint16(extradata, uint16(f.Options.Int("hca_subkey", 0, 0, math.MaxUint16)))

	// The numbers after a short header are the keys, and then zero.
	fields := make([]byte, 22)
	copy(fields, extradata[tagSize:])
	kind := hcaTag(fields[16:])
	block := big.Uint16(fields[20:])
	if hcaTag(fields) != "fmt\x00" || kind != "comp" && kind != "dec\x00" || block < 8 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	f.Format.ID, f.Format.Extradata, f.Format.BlockAlign = "hca", extradata, int(block)
	f.Format.Layout.Channels, f.Format.SampleRate = int(fields[4]), int(big.Uint32(fields[4:])&0xFFFFFF)
	f.Duration = int64(samples * big.Uint32(fields[8:]))
	f.SeekTo(int64(size))
	f.ReadBlock = func(p *avcodec.Packet) error {
		err := f.ReadPacket(p, int(block))
		p.Duration = samples
		return err
	}
	return nil
}

func probeMUSX(start head) int {
	if start.Has(0, "MUSX") {
		switch start.Number(little, 8) {
		case 4, 5, 6, 10, 201:
			return avformat.ProbeScoreMax / 5 * 2
		}
	}
	return 0
}

func openMUSX(f *file) error {
	f.Skip(8)
	version := f.Unsigned()
	f.Skip(4)
	start := int64(0x800)
	switch version {
	case 201:
		f.Skip(8)
		start = int64(f.Unsigned())
		f.setMUSX("adpcm_psx", 32000)
	case 10:
		if err := f.openMUSX10(f.Tag()); err != nil {
			return err
		}
	case 4, 5, 6:
		console := f.Tag()
		f.Skip(20)
		order := binary.ByteOrder(little)
		switch console {
		case "GC__":
			f.setMUSX("adpcm_ima_dat4", 32000)
			order = big
		case "PS2_":
			f.setMUSX("adpcm_psx", 32000)
		case "XB__":
			f.setMUSX("adpcm_ima_dat4", 44100)
		default:
			return fmt.Errorf("the console %q: %w", console, avutil.ErrUnsupported)
		}
		start = int64(f.Uint32(order))
	default:
		return fmt.Errorf("version %d of the format: %w", version, avutil.ErrUnsupported)
	}
	f.SeekTo(start)
	return nil
}

// setMUSX sets the usual format of the audio on a console.
//
// Parameters:
//   - id: the codec.
//   - rate: the sample rate.
func (f *file) setMUSX(id avcodec.ID, rate int) {
	const channels = 2
	f.Format.ID, f.Format.SampleRate, f.Format.Layout, f.Format.BlockAlign = id, rate, avutil.ChannelLayout{Channels: channels}, 0x20*channels
	if id == "adpcm_psx" {
		f.Format.BlockAlign = 0x80 * channels
	}
}

// openMUSX10 finds the format of the audio in a file with version 10.
//
// Parameters:
//   - console: the code of the console.
func (f *file) openMUSX10(console string) error {
	switch console {
	case "XE__":
		f.setMUSX("adpcm_ima_dat4", 32000)
		return nil
	case "PSP_":
		f.setMUSX("adpcm_psx", 32768)
		return nil
	case "PS2_":
		f.setMUSX("adpcm_psx", 32000)
		return nil
	case "PS3_", "WII_":
		f.setMUSX("adpcm_ima_dat4", 44100)
	default:
		return fmt.Errorf("the console %q: %w", console, avutil.ErrUnsupported)
	}
	f.Skip(44)
	if coding := f.Tag(); coding != "DAT4" && coding != "DAT8" {
		if console == "PS3_" {
			return nil
		}
		return fmt.Errorf("the codec %q: %w", coding, avutil.ErrUnsupported)
	}
	f.Skip(4)
	const block = 0x20
	if err := f.SetChannels(f.Int(), math.MaxInt32/block); err != nil {
		return err
	}
	f.Format.SampleRate, f.Format.BlockAlign = f.Int(), block*f.Format.Layout.Channels
	return nil
}

func probeMCA(start head) int {
	if start.Has(0, "MADP") && start.Half(little, 4) <= 5 {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

// mca contains the header of an MCA file, which is for the Nintendo 3DS.
type mca struct {
	version, block          uint16
	samples                 uint32 // The number of samples of each channel.
	loopStart, loopEnd      uint32
	headerSize, dataSize    uint32
	marks                   uint32 // The number of entries before the coefficients.
	start, blocks, samples1 uint32 // The position of the data, the number of blocks and the number of samples in a block.
}

func openMCA(f *file) error {
	const (
		tableSize = 0x30 // The number of bytes of the coefficients of one channel.
		markSize  = 0x14
	)
	h := mca{}
	f.Skip(4)
	h.version = f.Uint16(little)
	f.Skip(2)
	channels := int(f.Byte())
	f.Skip(1)
	h.block, h.samples = f.Uint16(little), f.Unsigned()
	rateErr := f.ReadRate()
	h.loopStart, h.loopEnd, h.headerSize, h.dataSize = f.Unsigned(), f.Unsigned(), f.Unsigned(), f.Unsigned()
	f.Skip(4)
	h.marks = uint32(f.Uint16(little))
	if h.samples1 = uint32(h.block) * 14 / thpBlock; h.samples1 > 0 {
		h.blocks = h.samples / h.samples1
	}
	if rateErr != nil {
		return rateErr
	}
	if channels == 0 || h.loopStart > h.loopEnd || h.blocks == 0 {
		return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	f.Format.Layout.Channels, f.Duration, f.AtZero = channels, int64(h.samples), true
	inMicroseconds := func(sample uint32) string {
		return strconv.FormatInt(avutil.Rescale(int64(sample), 1000000, int64(f.Format.SampleRate), avutil.RoundNearest), 10)
	}
	f.In.Metadata.Set("loop_start", inMicroseconds(h.loopStart))
	f.In.Metadata.Set("loop_end", inMicroseconds(h.loopEnd))
	if err := h.findStart(f, tableSize*uint32(channels)); err != nil {
		return err
	}
	tables := tableSize * uint32(channels)
	if tables+h.marks*markSize > h.headerSize {
		return fmt.Errorf("the coefficients are not in the header: %w", avutil.ErrInvalidData)
	}
	if err := f.SeekTo(int64(h.headerSize - tables + h.marks*markSize)); err != nil {
		return err
	}
	if err := f.readTables(tableSize - thpTable); err != nil {
		return err
	}
	f.Format.ID = "adpcm_thp_le"
	h.setMethods(f, int(h.block)*channels)
	return f.SeekTo(int64(h.start))
}

// findStart finds the position of the data.
//
// Parameters:
//   - f: the file.
//   - tables: the number of bytes of all coefficients.
func (h *mca) findStart(f *file, tables uint32) error {
	size, data := f.Size(), int64(h.dataSize)
	switch {
	case h.version <= 4:
		// The header does not give the position in these versions. Before version 4, its own size is also not correct.
		if size < 0 {
			return fmt.Errorf("the size of the file is not known: %w", avutil.ErrInvalidData)
		}
		if h.start = uint32(size - data); h.version <= 3 {
			h.marks, h.headerSize = 0, h.start
		}
	case h.version > 5:
		return fmt.Errorf("version %d of the format: %w", h.version, avutil.ErrUnsupported)
	case tables+4 > h.headerSize:
		return fmt.Errorf("the header has %d bytes: %w", h.headerSize, avutil.ErrInvalidData)
	default:
		if err := f.SeekTo(int64(h.headerSize - tables - 4)); err != nil {
			return err
		}
		h.start = f.Unsigned()
		if size > 0 && int64(h.start)+data > size {
			if int64(h.headerSize)+data > size {
				return fmt.Errorf("the position of the data is not known: %w", avutil.ErrInvalidData)
			}
			f.In.Warn("the position of the data is not correct; the demuxer calculates it from the size of the data")
			h.start = uint32(size - data)
		}
	}
	return nil
}

// setMethods sets the functions that read the blocks and that find a time.
//
// Parameters:
//   - f: the file.
//   - size: the number of bytes of a block for all channels.
func (h *mca) setMethods(f *file, size int) {
	block := uint32(0)
	f.ReadBlock = func(p *avcodec.Packet) error {
		if block++; f.EOF() || block > h.blocks {
			return io.EOF
		}
		err := f.ReadPacket(p, size)
		p.Duration = int64(h.samples1)
		return err
	}
	f.SeekBlock = func(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
		at := min(max(time, 0)/int64(h.samples1), int64(h.blocks)-1)
		if err := f.SeekTo(int64(h.start) + at*int64(size)); err != nil {
			return err
		}
		block = uint32(at)
		f.In.SetNextTimes(s, at*int64(h.samples1))
		return nil
	}
}
