// Other rare audio files with one track
// Copyright (c) 2012 Paul B Mahol
// Copyright (c) 2014 Peter Ross
// Copyright (C) 2017 foo86
// Copyright (c) 2014 Oleksij Rempel <linux@rempel-privat.de>
// Copyright (c) 2017 Paul B Mahol
// Copyright (c) 2015 Paul B Mahol
// Copyright (c) 2008 Jaikrishnan Menon <realityman@gmx.net>
// Copyright (c) 2011 Max Horn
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

// Ported to Go from libavformat/avr.c, libavformat/wsddec.c, libavformat/s337m.c, libavformat/dss.c, libavformat/nspdec.c, libavformat/acm.c, libavformat/iss.c and libavformat/xwma.c in FFmpeg 9.1.

package rareaudio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	registerRaw("acm", "Interplay ACM", "acm", probeInterplay, openInterplay)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "avr", LongName: "AVR (Audio Visual Research)", Extensions: []string{"avr"}},
		GenericIndex: true,
	}, probeAVR, openAVR)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "wsd", LongName: "Wideband Single-bit Data (WSD)", Extensions: []string{"wsd"}, Options: raw.Options,
		},
		GenericIndex: true, NoByteSeek: true,
	}, probeWideband, openWideband)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "s337m", LongName: "SMPTE 337M"},
		GenericIndex: true, Probe: probeProfessional, Open: openProfessional,
	})
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "dss", LongName: "Digital Speech Standard (DSS)", Extensions: []string{"dss"}},
	}, probeDictation, openDictation)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "nsp", LongName: "Computerized Speech Lab NSP", Extensions: []string{"nsp"}},
		GenericIndex: true,
	}, func(start audiofile.Head) int { return markProbe("FORMDS16")(start) }, openSpeechLab)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "iss", LongName: "Funcom ISS"},
	}, func(start audiofile.Head) int { return markProbe("IMA_ADPCM_Sound")(start) }, openFuncom)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "xwma", LongName: "Microsoft xWMA"},
	}, probeXWMA, openXWMA)
}

func probeInterplay(start audiofile.Head) int {
	if start.Has(0, "\x97\x28\x03\x01") {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

func openInterplay(f *audiofile.File) error {
	if err := f.ReadExtradata(14); err != nil {
		return err
	}
	h := audiofile.Head(f.Format.Extradata)
	f.Format.ID, f.Format.SampleRate = "interplayacm", int(h.Half(little, 10))
	if err := f.SetChannels(int(h.Half(little, 8)), math.MaxUint16); err != nil {
		return err
	}
	if f.Format.SampleRate == 0 {
		return fmt.Errorf("the sample rate is zero: %w", avutil.ErrInvalidData)
	}
	f.AtZero, f.Parsing = true, avformat.ParseRaw
	f.Duration = int64(h.Number(little, 4)) / int64(f.Format.Layout.Channels)
	return nil
}

func probeAVR(start audiofile.Head) int {
	channels, bits := start.Half(big, 12), start.Half(big, 14)
	switch {
	case !start.Has(0, "2BIT"):
		return 0
	case channels == 0, channels > 256, bits > 256:
		return avformat.ProbeScoreExtension / 2
	}
	return avformat.ProbeScoreExtension
}

func openAVR(f *audiofile.File) error {
	const mono, stereo = 0, 0xFFFF
	f.Skip(12)
	channels := 0
	switch code := f.Big16(); code {
	case mono:
		channels = 1
	case stereo:
		channels = 2
	default:
		return fmt.Errorf("the code %d for the channels: %w", code, avutil.ErrUnsupported)
	}
	bits, signed := int(f.Big16()), f.Big16()
	f.Skip(5)
	if f.Format.SampleRate = int(f.Big24()); f.Format.SampleRate == 0 {
		return fmt.Errorf("the sample rate is zero: %w", avutil.ErrInvalidData)
	}
	f.Skip(4*3 + 2*3 + 20 + 64)
	// The bit of the sign value for the number of bytes tells if the samples have a sign.
	size := (bits + 7) / 8
	names := map[int][2]avcodec.ID{
		1: {"pcm_u8", "pcm_s8"}, 2: {"pcm_u16be", "pcm_s16be"}, 3: {"pcm_u24be", "pcm_s24be"}, 4: {"pcm_u32be", "pcm_s32be"}, 8: {"", "pcm_s64be"},
	}[size]
	if size > 0 {
		f.Format.ID = names[signed>>(size-1)&1]
	}
	if f.Format.ID == "" {
		return fmt.Errorf("%d bits with the sign value %d: %w", bits, signed, avutil.ErrUnsupported)
	}
	f.Format.BitsPerCodedSample, f.Format.BlockAlign, f.PCM = bits, bits*channels/8, audiofile.PCM
	return f.SetChannels(channels, 2)
}

func probeWideband(start audiofile.Head) int {
	// The first byte is a digit, thus the positions in the header are always present.
	if len(start) >= 45 && start.Has(0, "1bit") && start.Number(big, 36) != 0 && start[44] != 0 && start.Number(big, 20) >= 0x80 && start.Number(big, 24) >= 0x80 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// widebandChannels contains the position of the channel for each bit in the header.
var widebandChannels = map[int]int{2: 5, 4: 8, 6: 4, 24: 3, 26: 1, 27: 7, 28: 2, 29: 6, 30: 0}

func openWideband(f *audiofile.File) error {
	f.Skip(8)
	version := f.Byte()
	f.Skip(11)
	texts, data := int64(f.Big32()), int64(f.Big32())
	if version < 0x10 {
		texts, data = 0x80, 0x800
	}
	f.Skip(4)
	time := avutil.BinaryTimecode(f.Big32() & 0xFFFFFF)
	f.In.Metadata.Set("playback_time", time.Text(avutil.Rational{Num: 1, Den: 1}))
	f.Format.ID, f.Format.SampleRate = "dsd_msbf", int(f.Big32()/8)
	f.Skip(4)
	if err := f.SetChannels(int(f.Byte()&0xF), 15); err != nil {
		return err
	}
	f.Format.BitRate = int64(f.Format.Layout.Channels) * int64(f.Format.SampleRate) * 8
	f.Skip(3)
	if assigned := f.Big32(); assigned&1 == 0 {
		mask := uint64(0)
		for bit, channel := range widebandChannels {
			mask |= uint64(assigned>>bit&1) << channel
		}
		if mask != 0 {
			f.Format.Layout = avutil.LayoutFromMask(mask)
		}
	}
	if f.SeekTo(texts) == nil {
		for _, text := range []struct {
			name string
			size int64
		}{
			{"title", 128}, {"composer", 128}, {"song_writer", 128}, {"artist", 128}, {"album", 128}, {"genre", 32}, {"date", 32},
			{"location", 32}, {"comment", 512}, {"user", 512},
		} {
			value, err := f.Bytes(text.size)
			if err != nil || strings.Trim(string(value), " ") == "" {
				continue
			}
			before, _, _ := strings.Cut(string(value), "\x00")
			f.In.Metadata.Set(text.name, before)
		}
	}
	f.NoRate, f.Raw = true, true
	return f.SeekTo(data)
}

// professional reads the sound of professional equipment: compressed audio in the samples of an uncompressed stereo signal. A mark is before
// each frame.
type professional struct{ in *avformat.Input }

// professionalMarks contains the marks for each number of bits in a sample.
var professionalMarks = []struct {
	bits        int
	mask, value uint64
}{
	{16, 0xFFFFFFFF, 0x72F81F4E}, {20, 0xF0FFFFF0FFFF, 0x20876FF0E154}, {24, 0xFFFFFFFFFFFF, 0x72F8961F4EA5},
}

// professionalMark returns the number of bits in a sample, or zero if the bytes are not a mark.
//
// Parameters:
//   - state: the last bytes of the file.
func professionalMark(state uint64) int {
	for _, m := range professionalMarks {
		if state&m.mask == m.value {
			return m.bits
		}
	}
	return 0
}

// professionalSize returns the number of bytes in a frame.
//
// Parameters:
//   - bits: the number of bits in a sample.
//   - kind, size: the two values after the mark.
func professionalSize(bits int, kind, size uint32) (int, error) {
	const dolbyE = 0x1C
	if bits > 16 {
		kind >>= 8
	}
	if bits == 20 {
		size >>= 4
	}
	if kind &= 0x1F; kind != dolbyE {
		return 0, fmt.Errorf("the type %#x of the data: %w", kind, avutil.ErrUnsupported)
	}
	// The number of words tells the frame rate of the video, and thus the distance to the next frame.
	samples := map[uint32]int{3648: 1920, 3644: 2002, 3640: 2000, 3040: 1601}[size/uint32(bits)]
	if samples == 0 {
		return 0, fmt.Errorf("a Dolby E frame with %d bits: %w", size, avutil.ErrUnsupported)
	}
	return (samples - 4) * ((bits + 7) / 8) * 2, nil
}

func probeProfessional(data []byte) int {
	start, state, counts, sum, most := audiofile.Head(data), uint64(0), map[int]int{}, 0, 0
	for i := 0; i < len(start); i++ {
		state = state<<8 | uint64(start[i])
		bits := professionalMark(state)
		if bits == 0 {
			continue
		}
		kind, size, header := uint32(start.Half(little, i+1)), uint32(start.Half(little, i+3)), 4
		if bits > 16 {
			kind, size, header = start.Number(little, i+1)&0xFFFFFF, start.Number(little, i+4)&0xFFFFFF, 6
		}
		frame, err := professionalSize(bits, kind, size)
		if err != nil {
			continue
		}
		counts[bits]++
		sum++
		most = max(most, counts[bits])
		i, state = i+header+frame, 0
	}
	if most > 3 && most*4 > sum*3 {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

func openProfessional(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	in.NoHeader = true
	return &professional{in}, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *professional) ReadPacket(p *avcodec.Packet) error {
	r, state, bits := d.in.Reader, uint64(0), 0
	for bits == 0 {
		state = state<<8 | uint64(r.Byte())
		if r.EOF() {
			return io.EOF
		}
		bits = professionalMark(state)
	}
	// number reads a value in the first bytes of a sample.
	number, width := func() uint32 { return uint32(r.Uint16(little)) }, 2
	if bits > 16 {
		number, width = func() uint32 { return uint32(r.Uint16(little)) | uint32(r.Byte())<<16 }, 3
	}
	kind := number()
	size, err := professionalSize(bits, kind, number())
	if err != nil {
		return err
	}
	if err := r.ReadPacket(p, size); err != nil {
		return err
	} else if len(p.Data) != size {
		return io.EOF
	}
	for i := 0; i+width <= size; i += width {
		p.Data[i], p.Data[i+width-1] = p.Data[i+width-1], p.Data[i]
	}
	if len(d.in.Streams) == 0 {
		format := avcodec.Parameters{Type: avcodec.Audio, ID: "dolby_e"}
		d.in.AddStream(format, avutil.Rational{Num: 1, Den: 90000}).Parsing = avformat.ParseHeaders
	}
	return nil
}

// dictation reads the files of dictation machines. The file has blocks of 512 bytes with a small header, and the frames continue from one
// block to the next.
type dictation struct {
	*audiofile.File
	header int64 // The size of the header of the file.
	left   int   // The number of bytes that remain in the block.
	size   int   // The size of the last frame of the codec G.723.1.
	odd    bool  // The next frame starts in the middle of a word.
	middle int   // The byte that belongs to the subsequent frame, or -1 if it is not known.
}

// These are the sizes in dictation files.
const (
	dictationBlock       = 512
	dictationBlockHeader = 6
	dictationFrame       = 42
	dictationSamples     = 264
	dictationLongSamples = 240
)

func probeDictation(start audiofile.Head) int {
	if start.Has(0, "\x02dss") || start.Has(0, "\x03dss") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openDictation(f *audiofile.File) error {
	const author, end, codec, comment = 0xC, 0x32, 0x2A4, 0x31E
	d := &dictation{File: f, header: int64(f.Byte()) * dictationBlock}
	text, err := d.readText(author, 16)
	if err != nil {
		return err
	}
	f.In.Metadata.Set("author", text)
	if text, err = d.readText(end, 12); err != nil {
		return err
	}
	var t [6]int
	if cscan.Scan(text, "%2d%2d%2d%2d%2d%2d", &t[0], &t[1], &t[2], &t[3], &t[4], &t[5]) != len(t) {
		return fmt.Errorf("the date %q is not correct: %w", text, avutil.ErrInvalidData)
	}
	f.In.Metadata.Set("date", fmt.Sprintf("%.4d-%.2d-%.2dT%.2d:%.2d:%.2d", t[0]+2000, t[1], t[2], t[3], t[4], t[5]))
	if text, err = d.readText(comment, 64); err != nil {
		return err
	}
	f.In.Metadata.Set("comment", text)
	f.SeekTo(codec)
	switch kind := f.Byte(); kind {
	case 0:
		f.Format.ID, f.Format.SampleRate, f.ReadBlock = "dss_sp", 11025, d.readStandard
		f.In.SetBitRate(d.bitRate(dictationFrame-1, dictationSamples))
	case 2:
		f.Format.ID, f.Format.SampleRate, f.ReadBlock = "g723_1", 8000, d.readLong
	default:
		return fmt.Errorf("the codec %d: %w", kind, avutil.ErrUnsupported)
	}
	f.Format.Layout, f.AtZero, f.SeekBlock = avutil.Mono, true, d.seekBlock
	return f.SeekTo(d.header)
}

// readText reads a text from the header.
//
// Parameters:
//   - position: the position of the text.
//   - size: the number of bytes.
func (d *dictation) readText(position, size int64) (string, error) {
	d.SeekTo(position)
	data, err := d.Bytes(size)
	if err != nil {
		return "", io.EOF
	}
	text, _, _ := strings.Cut(string(data), "\x00")
	return text, nil
}

// bitRate returns the bit rate of the file, with the headers of the blocks.
//
// Parameters:
//   - size: the number of bytes in a frame.
//   - samples: the number of samples in a frame.
func (d *dictation) bitRate(size, samples int) int64 {
	return int64(8*size*d.Format.SampleRate*dictationBlock) / int64((dictationBlock-dictationBlockHeader)*samples)
}

// skipHeader goes to the data of the next block.
func (d *dictation) skipHeader() {
	d.Skip(dictationBlockHeader)
	d.left += dictationBlock - dictationBlockHeader
}

// readFrame reads a part of a frame. The part can be in two blocks.
//
// Parameters:
//   - data: the function fills it.
func (d *dictation) readFrame(data []byte) error {
	if d.left < len(data) {
		first := data[:d.left]
		if d.Read(first) < len(first) {
			return io.EOF
		}
		data, d.left = data[len(first):], 0
		d.skipHeader()
	}
	d.left -= len(data)
	if d.Read(data) < len(data) {
		return io.EOF
	}
	return nil
}

// readStandard reads a frame of the codec DSS SP. A frame has 41 bytes in words of 16 bits, thus two frames share a word.
//
// Parameters:
//   - p: the packet.
func (d *dictation) readStandard(p *avcodec.Packet) error {
	position := d.Tell()
	if d.left == 0 {
		d.skipHeader()
	}
	var data [dictationFrame + 1]byte
	part := data[:dictationFrame]
	if d.odd {
		part = data[3:]
	}
	if err := d.readFrame(part); err != nil {
		return err
	}
	if d.odd {
		for i := 0; i < dictationFrame-2; i += 2 {
			data[i] = data[i+4]
		}
		data[1] = byte(d.middle)
	} else {
		d.middle = int(data[dictationFrame-2])
	}
	data[dictationFrame-2] = 0
	d.odd = !d.odd
	if d.middle < 0 {
		return avformat.ErrAgain // The first part of the frame is not known after a change of the position.
	}
	p.SetBuffer(nil, append([]byte(nil), data[:dictationFrame]...))
	p.Position, p.Duration = position, dictationSamples
	return nil
}

// readLong reads a frame of the codec G.723.1.
//
// Parameters:
//   - p: the packet.
func (d *dictation) readLong(p *avcodec.Packet) error {
	position := d.Tell()
	if d.left == 0 {
		d.skipHeader()
	}
	first := d.Byte()
	if first == 0xFF {
		return fmt.Errorf("the header of a frame is not correct: %w", avutil.ErrInvalidData)
	}
	d.size = [4]int{24, 20, 4, 1}[first&3]
	d.left--
	data := make([]byte, d.size)
	data[0] = first
	d.In.SetBitRate(d.bitRate(d.size, dictationLongSamples))
	if err := d.readFrame(data[1:]); err != nil {
		return err
	}
	p.SetBuffer(nil, data)
	p.Position, p.Duration = position, dictationLongSamples
	return nil
}

func (d *dictation) seekBlock(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	block := time / dictationLongSamples * int64(d.size) / (dictationBlock - dictationBlockHeader)
	if d.Format.ID == "dss_sp" {
		block = time / dictationSamples * (dictationFrame - 1) / (dictationBlock - dictationBlockHeader)
	}
	if err := d.SeekTo(max(block*dictationBlock, 0) + d.header); err != nil {
		return err
	}
	header, err := d.Bytes(dictationBlockHeader)
	if err != nil {
		return fmt.Errorf("the header of the block is not complete: %w", avutil.ErrInvalidData)
	}
	// The header has the position of the first frame that starts in the block.
	d.odd = header[0]&0x80 != 0
	first := 2 * int(header[1])
	if d.odd {
		first += 2
	}
	switch {
	case first < dictationBlockHeader:
		return fmt.Errorf("the header of the block is not correct: %w", avutil.ErrInvalidData)
	case first == dictationBlockHeader:
		d.left, first = 0, 0
	default:
		d.left = dictationBlock - first
	}
	d.Skip(int64(first - dictationBlockHeader))
	d.middle = -1
	return nil
}

func openSpeechLab(f *audiofile.File) error {
	const mostText = 1023
	f.Skip(12)
	channels := 0
	for channels == 0 && !f.EOF() {
		// The program does not skip the parts that it does not know.
		kind, size := f.Tag(), int64(f.Unsigned())
		switch kind {
		case "HEDR", "HDR8":
			if size < 32 {
				return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			f.Skip(20)
			f.Format.SampleRate = f.Int()
			f.Skip(size - 24)
		case "NOTE":
			text, _ := f.Text(size, mostText)
			f.In.Metadata.Set("Comment", text)
			f.Skip(size & 1)
		case "SDAB":
			channels = 2
		case "SD_2", "SD_3", "SD_4", "SD_5", "SD_6", "SD_7", "SD_8":
			f.In.Warn("the file has more channels than the program supports")
			channels = 1
		case "SDA_", "SD_A":
			channels = 1
		}
	}
	f.Format.ID, f.Format.BlockAlign, f.NoRate, f.PCM = "pcm_s16le", 2*channels, true, audiofile.PCM
	f.Format.Layout = avutil.ChannelLayout{Channels: channels}
	return nil
}

func openFuncom(f *audiofile.File) error {
	const usualRate = 44100
	// The header is a line of words.
	var words [10]string
	for i := range words {
		words[i] = readWord(f)
	}
	var size, stereo, divisor int
	for i, value := range map[int]*int{1: &size, 4: &stereo, 6: &divisor} {
		if cscan.Scan(words[i], "%d", value) != 1 {
			return fmt.Errorf("the word %q is not a number: %w", words[i], avutil.ErrInvalidData)
		}
	}
	if size <= 0 {
		return fmt.Errorf("a packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Format.Layout = avutil.Mono
	if stereo != 0 {
		f.Format.Layout = avutil.Stereo
	}
	channels := int64(f.Format.Layout.Channels)
	f.Format.ID, f.Format.SampleRate = "adpcm_ima_iss", usualRate/max(divisor, 1)
	f.Format.BitsPerCodedSample, f.Format.BitRate = 4, channels*int64(f.Format.SampleRate)*4
	f.Format.BlockAlign, f.WrapBits = size, 32
	start := f.Tell()
	f.ReadBlock = func(p *avcodec.Packet) error {
		if err := f.ReadPacket(p, size); err != nil || len(p.Data) != size {
			return fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
		}
		p.PTS = (f.Tell() - start) / (2 * channels)
		return nil
	}
	return nil
}

// readWord reads a word. A space or a zero is at its end.
//
// Parameters:
//   - f: the file.
func readWord(f *audiofile.File) string {
	const most = 19
	var word []byte
	for {
		c := f.Byte()
		if c == ' ' {
			break
		} else if c == 0 {
			f.Byte()
			break
		}
		if len(word) < most {
			word = append(word, c)
		}
	}
	return string(word)
}

func probeXWMA(start audiofile.Head) int {
	if start.Has(0, "RIFF") && start.Has(8, "XWMA") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// xwmaBitRates contains the correct bit rates. Some programs write a different bit rate, but the decoder needs the correct value. The key is the
// number of channels, the sample rate and the bit rate in the file.
var xwmaBitRates = map[[3]int64]int64{
	{1, 22050, 48000}: 20000, {1, 22050, 192000}: 20000, {1, 32000, 48000}: 20000, {1, 32000, 192000}: 20000,
	{1, 44100, 96000}: 48000, {1, 44100, 192000}: 48000, {2, 22050, 48000}: 32000, {2, 22050, 192000}: 32000, {2, 32000, 192000}: 48000,
}

func openXWMA(f *audiofile.File) error {
	const usualBlock = 2230
	if err := expect(f, "RIFF"); err != nil {
		return err
	}
	f.Skip(4)
	if err := expect(f, "XWMA"); err != nil {
		return err
	}
	if err := expect(f, "fmt "); err != nil {
		return err
	}
	var err error
	if f.Format, err = riff.ReadWaveHeader(f.Reader, int64(f.Unsigned()), binary.LittleEndian, f.In.Warn); err != nil {
		return err
	}
	if err := fixXWMA(f); err != nil {
		return err
	}
	table, size, err := readXWMATable(f)
	if err != nil {
		return err
	}
	end := int64(math.MaxInt64)
	if size != 0 {
		end = f.Tell() + size
	}
	if len(table) != 0 {
		sample := uint32(f.Format.Layout.Channels*f.Format.BitsPerCodedSample) >> 3
		if sample == 0 {
			return fmt.Errorf("a sample has no bytes: %w", avutil.ErrInvalidData)
		}
		// The table has the number of bytes after the decoder for each packet and all packets before it.
		f.Duration = int64(table[len(table)-1] / sample)
		position := f.Tell()
		for i, bytes := range table {
			f.Entries.Add(avformat.IndexEntry{
				Position: position + int64(i+1)*int64(f.Format.BlockAlign), Time: int64(bytes / sample), Size: f.Format.BlockAlign, Key: true,
			})
		}
	} else if f.Format.BitRate != 0 {
		f.Duration = avutil.Rescale(size<<3, int64(f.Format.SampleRate), f.Format.BitRate, avutil.RoundNearest)
	}
	block := int64(f.Format.BlockAlign)
	if block <= 1 {
		block = usualBlock
	}
	f.ReadBlock = func(p *avcodec.Packet) error {
		left := end - f.Tell()
		if left <= 0 {
			return io.EOF
		}
		return f.ReadPacket(p, int(min(block, left)))
	}
	return nil
}

// fixXWMA examines the format, and adds the values that the decoder needs but that are not in the file.
//
// Parameters:
//   - f: the file.
func fixXWMA(f *audiofile.File) error {
	p := &f.Format
	isPro := p.ID == "wmapro"
	if p.ID == "wmav2" {
		p.BitRate = int64(int32(p.BitRate))
		if rate, found := xwmaBitRates[[3]int64{int64(p.Layout.Channels), int64(p.SampleRate), p.BitRate}]; found {
			p.BitRate = rate
		}
	}
	switch {
	case p.ID != "wmav2" && !isPro:
		f.In.Warn("the codec is not usual for this format")
	case len(p.Extradata) != 0:
		f.In.Warn("the file has extradata")
	case isPro:
		p.Extradata = make([]byte, 18)
		p.Extradata[0], p.Extradata[14] = byte(p.BitsPerCodedSample), 224
	default:
		p.Extradata = []byte{0, 0, 0, 0, 31, 0}
	}
	if p.Layout.Channels <= 0 || p.BitsPerCodedSample == 0 || p.BitsPerCodedSample > 64 {
		return fmt.Errorf("%d channels with %d bits: %w", p.Layout.Channels, p.BitsPerCodedSample, avutil.ErrInvalidData)
	}
	return nil
}

// readXWMATable reads the parts of the file before the audio. One part can have a table with the size of the sound for each packet.
//
// Parameters:
//   - f: the file.
//
// The result size is the number of bytes of the audio.
func readXWMATable(f *audiofile.File) (table []uint32, size int64, err error) {
	for {
		if f.EOF() {
			return nil, 0, io.EOF
		}
		kind := f.Tag()
		if size = int64(f.Unsigned()); kind == "data" {
			return table, size, nil
		}
		if kind == "dpds" {
			count := size / 4
			if table != nil || count == 0 || count >= math.MaxInt32/4 {
				return nil, 0, fmt.Errorf("the table is not correct: %w", avutil.ErrInvalidData)
			}
			for range count {
				if f.EOF() {
					return nil, 0, fmt.Errorf("the table is not complete: %w", avutil.ErrInvalidData)
				}
				table = append(table, f.Unsigned())
			}
			size &= 3
		}
		f.Skip(size)
	}
}
