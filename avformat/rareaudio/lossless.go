// Rare lossless and speech codecs with files of their own
// Copyright (c) 2022 Paul B Mahol
// Copyright (c) 2016 Paul B Mahol
// Copyright (c) 2023 Paul B Mahol
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2005 Alex Beregszaszi
// Copyright (c) 2015 Carl Eugen Hoyos
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavformat/apac.c, libavformat/bonk.c, libavformat/osq.c, libavformat/rka.c, libavformat/shortendec.c, libavformat/wavarc.c, libavformat/qoadec.c and libavformat/vqf.c in FFmpeg 9.1.

package rareaudio

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	registerRaw("apac", "raw APAC", "apc", probeAPAC, openAPAC)
	registerRaw("bonk", "raw Bonk", "bonk", probeBonk, openBonk)
	registerRaw("osq", "raw OSQ", "osq", probeOSQ, openOSQ)
	registerRaw("shn", "raw Shorten", "shn", probeShorten, func(f *audiofile.File) error {
		f.Format.ID, f.NoRate, f.AtZero = "shorten", true, true // The decoder reads the header.
		return nil
	})
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rka", LongName: "RKA (RK Audio)", Extensions: []string{"rka"}},
	}, probeRKA, openRKA)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "wavarc", LongName: "Waveform Archiver", Extensions: []string{"wa"}},
		NoTimestamps: true, NoByteSeek: true, NoBinarySearch: true, NoGenericSeek: true,
	}, probeWavArc, openWavArc)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "qoa", LongName: "QOA", Extensions: []string{"qoa"}},
		GenericIndex: true,
	}, probeQOA, openQOA)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "vqf", LongName: "Nippon Telegraph and Telephone Corporation (NTT) TwinVQ", Extensions: []string{"vqf", "vql", "vqe"},
		},
	}, probeTwinVQ, openTwinVQ)
}

// registerRaw adds a format with a header and data without a structure. The program cannot find a time in such a file.
//
// Parameters:
//   - name, longName, extension: the description of the format.
//   - probe: examines the start of a file.
//   - open: reads the header.
func registerRaw(name, longName, extension string, probe func(start audiofile.Head) int, open func(f *audiofile.File) error) {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: name, LongName: longName, Extensions: []string{extension}, Options: raw.Options},
		NoTimestamps: true, NoByteSeek: true, NoBinarySearch: true, NoGenericSeek: true,
	}, probe, func(f *audiofile.File) error {
		f.Raw = true
		return open(f)
	})
}

// expect reads a mark with 4 bytes.
//
// Parameters:
//   - f: the file.
//   - mark: the correct mark.
func expect(f *audiofile.File, mark string) error {
	if got := f.Tag(); got != mark {
		return fmt.Errorf("the file has the mark %q in the place of %q: %w", got, mark, avutil.ErrInvalidData)
	}
	return nil
}

func probeAPAC(start audiofile.Head) int {
	if start.Has(0, "APAC") && start.Has(8, "PROFNAD ") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openAPAC(f *audiofile.File) error {
	f.Skip(16)
	f.Skip(int64(f.Unsigned()))
	if err := expect(f, "PFMT"); err != nil {
		return err
	}
	size := int64(f.Unsigned())
	end := f.Tell() + size + size&1
	f.Skip(2)
	channels := int(f.Uint16(little))
	if err := f.ReadRate(); err != nil {
		return err
	}
	if err := f.SetChannels(channels, 2); err != nil {
		return err
	}
	f.Skip(2)
	f.Format.ID, f.Format.BitsPerCodedSample = "apac", int(f.Uint16(little))
	f.Skip(end - f.Tell())
	if err := expect(f, "PAD "); err != nil {
		return err
	}
	return f.Skip(4)
}

func probeBonk(start audiofile.Head) int {
	for i := range len(start) - 22 {
		if !start.Has(i, "\x00BONK") {
			continue
		}
		h := start[i+5:]
		size := h.Half(little, 12)
		if h[0] == 0 && h.Number(little, 1) != 0 && h.Number(little, 5) != 0 && h[9] != 0 && size != 0 && size <= 2048 && h[14] != 0 && h.Half(little, 15) != 0 {
			return avformat.ProbeScoreMax
		}
		return 0
	}
	return 0
}

func openBonk(f *audiofile.File) error {
	// A program that makes sound can be before the header.
	for !f.EOF() {
		if f.Byte() != 0 {
			continue
		}
		f.Keep(3)
		mark := f.Tag()
		if mark == "BONK" {
			break
		} else if mark != " ID3" {
			return fmt.Errorf("the mark %q is not known: %w", mark, avutil.ErrInvalidData)
		}
		f.Skip(-3)
		if tag := id3.Read(f.In, "ID3"); tag != nil {
			f.In.Metadata.AddAll(&tag.Metadata)
			tag.Chapters = nil
			tag.Apply(f.In)
		}
		f.Skip(8)
	}
	if err := f.ReadExtradata(17); err != nil {
		return err
	}
	h := f.Format.Extradata
	f.Format.ID, f.Format.SampleRate = "bonk", int(int32(little.Uint32(h[5:])))
	f.Duration = int64(little.Uint32(h[1:])) / max(int64(h[9]), 1)
	return f.SetChannels(int(h[9]), math.MaxUint8)
}

func probeOSQ(start audiofile.Head) int {
	if len(start) > 11 && start.Has(0, "OSQ ") && start.Number(little, 4) == 48 && start.Half(little, 8) == 1 && start[10] != 0 && start[11] != 0 &&
		start.Number(little, 12) != 0 && start.Half(little, 16) != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openOSQ(f *audiofile.File) error {
	const headerSize = 48
	if err := expect(f, "OSQ "); err != nil {
		return err
	}
	if size := f.Unsigned(); size != headerSize {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := f.ReadExtradata(headerSize); err != nil {
		return err
	}
	// The header of the original WAV file is next.
	if err := expect(f, "RIFF"); err != nil {
		return err
	}
	f.Skip(8)
	if err := expect(f, "fmt "); err != nil {
		return err
	}
	f.Skip(int64(f.Unsigned()))
	for f.Tag() != "data" {
		f.Skip(int64(f.Unsigned()))
		if f.EOF() {
			return fmt.Errorf("the WAV header has no data: %w", avutil.ErrInvalidData)
		}
	}
	f.Unsigned()
	h := f.Format.Extradata
	f.Format.ID, f.Format.SampleRate = "osq", int(int32(little.Uint32(h[4:])))
	if f.Format.SampleRate <= 0 {
		return fmt.Errorf("the sample rate is %d: %w", f.Format.SampleRate, avutil.ErrInvalidData)
	}
	f.AtZero, f.Duration = true, int64(little.Uint32(h[16:]))
	return f.SetChannels(int(h[3]), math.MaxUint8)
}

// probeShorten reads the numbers at the start of the stream.
//
// Parameters:
//   - start: the start of the file.
func probeShorten(start audiofile.Head) int {
	const first, padding = 5, 64
	if !start.Has(0, "ajkg") || len(start) < first+padding {
		return 0
	}
	bits := bitio.NewReader(start[first : len(start)-padding])
	valid := true
	// number reads a number with a known number of fixed bits.
	number := func(size uint32) uint32 {
		if valid = valid && size < 32; !valid {
			return 0
		}
		return bits.Golomb(int(size), math.MaxInt32, 0)
	}
	kind, channels, block := uint32(0), uint32(0), uint32(256)
	if start[4] == 0 {
		kind, channels = number(4), number(0)
	} else {
		// The number of fixed bits comes before each number.
		kind = number(number(2))
		channels = number(number(2))
		block = number(number(2))
	}
	if valid && (kind == 2 || kind == 3 || kind == 5) && channels >= 1 && channels <= 8 && block >= 1 && block <= math.MaxUint16 {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

// rka reads the files of RK Audio. An index at the end of the file has the sizes of the blocks.
type rka struct {
	*audiofile.File
	frame, frames int
	last          int64 // The number of bytes that the last block gives.
}

const rkaBlock = 128 * 1024 // The number of bytes that the decoder makes from a block.

func probeRKA(start audiofile.Head) int {
	if len(start) >= 16 && start.Has(0, "RKA7") && start.Number(little, 4) != 0 && start.Number(little, 8) != 0 &&
		(start[12] == 1 || start[12] == 2) && (start[13] == 8 || start[13] == 16) && start[15]&2 != 0 {
		return avformat.ProbeScoreExtension + 30
	}
	return 0
}

func openRKA(f *audiofile.File) error {
	if err := f.ReadExtradata(16); err != nil {
		return err
	}
	h := f.Format.Extradata
	total, channels, bits := int64(little.Uint32(h[4:])), int(h[12]), int(h[13])
	f.Format.ID, f.Format.SampleRate, f.Format.BitsPerRawSample = "rka", int(int32(little.Uint32(h[8:]))), bits
	if channels == 0 || bits < 8 {
		return fmt.Errorf("%d channels with %d bits: %w", channels, bits, avutil.ErrInvalidData)
	}
	f.Format.Layout = avutil.ChannelLayout{Channels: channels}
	index := int64(f.Unsigned())
	position := f.Tell()
	f.SeekTo(index)
	r := &rka{File: f, frames: int((total + rkaBlock - 1) / rkaBlock), last: total % rkaBlock}
	for i := 0; i < r.frames && !f.EOF(); i++ {
		b := f.Next(3)
		size := int64(audiofile.Head(b).Number(little, 0) & 0xFFFFFF)
		atEnd := size == 0
		if atEnd {
			// The last block ends at the index.
			if size = index - position; size <= 0 {
				break
			}
		}
		time := int64(i) * rkaBlock / int64(channels*(bits>>3))
		if f.Entries.Add(avformat.IndexEntry{Position: position, Time: time, Size: int(size), Key: true}) < 0 {
			return fmt.Errorf("the size of block %d is not correct: %w", i, avutil.ErrInvalidData)
		}
		if position += size; atEnd {
			break
		}
	}
	f.AtZero, f.Duration = true, 8*total/int64(channels*bits)
	if f.Seekable() {
		apetag.Read(f.In)
	}
	f.SeekTo(20)
	f.ReadBlock, f.SeekBlock = r.readBlock, r.seekBlock
	return nil
}

func (r *rka) readBlock(p *avcodec.Packet) error {
	if r.EOF() || r.frame >= len(r.Entries) {
		return io.EOF
	}
	e := r.Entries[r.frame]
	if err := r.ReadPacket(p, e.Size); err != nil {
		return err
	}
	r.frame++
	if p.DTS, p.Duration = e.Time, rkaBlock; r.frame == r.frames {
		p.Duration = r.last
	}
	return nil
}

func (r *rka) seekBlock(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	i := r.Entries.Search(time, flags)
	if i < 0 {
		return fmt.Errorf("the index does not have the time: %w", avutil.ErrInvalidData)
	}
	r.frame = i
	return r.SeekTo(r.Entries[i].Position)
}

func probeWavArc(start audiofile.Head) int {
	if len(start) == 0 {
		return 0
	}
	size := int(start[0])
	if size == 0 || size+6 >= len(start) || start[size+1] != 0 {
		return 0
	}
	switch string(start[size+2 : size+6]) {
	case "0CPY", "1DIF", "2SLP", "3NLP", "4ALP", "5ELP":
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

func openWavArc(f *audiofile.File) error {
	const headerSize, formatPosition = 36, 16
	invalid := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	size := f.Byte()
	if f.Skip(int64(size)); size == 0 || f.Byte() != 0 {
		return invalid
	}
	f.Format.ID, f.Format.Tag = "wavarc", f.Unsigned()
	end := f.Tell()
	if err := f.ReadExtradata(headerSize); err != nil {
		return err
	}
	end += formatPosition + int64(little.Uint32(f.Format.Extradata[4:]))
	formatSize := int64(int32(little.Uint32(f.Format.Extradata[32:])))
	if formatSize < 12 {
		return invalid
	}
	format, err := f.Bytes(formatSize)
	if err != nil {
		return err
	}
	f.Format.Extradata = append(f.Format.Extradata, format...)
	for f.Tag() != "data" {
		if f.Skip(int64(f.Unsigned())); f.EOF() {
			break
		}
	}
	f.Skip(4)
	if h := audiofile.Head(f.Format.Extradata); !h.Has(16, "RIFF") || !h.Has(24, "WAVEfmt ") {
		return invalid
	}
	f.Format.Layout = avutil.DefaultLayout(int(little.Uint16(format[2:])))
	f.Format.SampleRate = int(int32(little.Uint32(format[4:])))
	f.AtZero = true
	f.ReadBlock = func(p *avcodec.Packet) error {
		size := min(end-f.Tell(), 1024)
		if size <= 0 {
			return io.EOF
		}
		return f.ReadPacket(p, int(size))
	}
	return nil
}

func probeQOA(start audiofile.Head) int {
	if len(start) >= 16 && start.Has(0, "qoaf") && start.Number(big, 4) != 0 && start[8] != 0 && start.Number(big, 8)&0xFFFFFF != 0 &&
		start.Half(big, 12) != 0 && start.Half(big, 14) != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openQOA(f *audiofile.File) error {
	const headerSize = 8
	f.Skip(4)
	f.Format.ID, f.AtZero, f.Duration = "qoa", true, int64(f.Big32())
	f.Keep(4)
	if err := f.SetChannels(int(f.Byte()), math.MaxUint8); err != nil {
		return err
	}
	if f.Format.SampleRate = int(f.Big24()); f.Format.SampleRate == 0 {
		return fmt.Errorf("the sample rate is zero: %w", avutil.ErrInvalidData)
	}
	f.Skip(-4)
	f.ReadBlock = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		position := f.Tell()
		header, err := f.Bytes(headerSize)
		if err != nil {
			return io.EOF
		}
		body, err := f.Bytes(int64(big.Uint16(header[6:])) - headerSize)
		if err != nil {
			return fmt.Errorf("a frame is not complete: %w", avutil.ErrInvalidData)
		}
		p.SetBuffer(nil, append(header, body...))
		p.Position, p.Duration = position, int64(big.Uint16(header[4:]))
		return nil
	}
	return nil
}

// twinVQ reads the files of the codec TwinVQ. The size of a frame is a number of bits, thus the demuxer adds two bytes to each packet: the
// number of bits that belong to the frame before, and the byte with these bits.
type twinVQ struct {
	*audiofile.File
	frameBits int64
	lastByte  byte
	remaining int64 // The number of bits of the last byte that belong to the next frame.
}

// twinVQTexts contains the names of the metadata.
var twinVQTexts = map[string]string{
	"(c) ": "copyright", "ARNG": "arranger", "AUTH": "author", "BAND": "band", "CDCT": "conductor", "COMT": "comment", "FILE": "filename",
	"GENR": "genre", "LABL": "publisher", "MUSC": "composer", "NAME": "title", "NOTE": "note", "PROD": "producer", "PRSN": "personnel",
	"REMX": "remixer", "SING": "singer", "TRCK": "track", "WORD": "words",
}

// twinVQSamples contains the number of samples in a frame for the sample rate in kHz and the bit rate of a channel in kbit/s.
var twinVQSamples = map[[2]int]int{
	{11, 8}: 512, {8, 8}: 512, {11, 10}: 512, {22, 32}: 512, {16, 16}: 1024, {22, 20}: 1024, {22, 24}: 1024, {44, 40}: 2048, {44, 48}: 2048,
}

func probeTwinVQ(start audiofile.Head) int {
	switch {
	case !start.Has(0, "TWIN"):
		return 0
	case start.Has(4, "97012000"), start.Has(4, "00052200"):
		return avformat.ProbeScoreMax
	case start.Number(little, 12) > 1<<27:
		return avformat.ProbeScoreExtension / 2
	}
	return avformat.ProbeScoreExtension
}

func openTwinVQ(f *audiofile.File) error {
	const formatSize = 12
	f.Skip(12)
	left := int64(int32(f.Big32()))
	if left < 0 {
		return fmt.Errorf("the header has %d bytes: %w", left, avutil.ErrInvalidData)
	}
	v := &twinVQ{File: f}
	bitRate, rate, found := 0, 0, false
	for {
		kind := f.Tag()
		if kind == "DATA" {
			break
		}
		size := int64(f.Big32())
		if size > math.MaxInt32/2 || left < 8 {
			return fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
		}
		left -= 8
		switch kind {
		case "COMM":
			if size < formatSize {
				return fmt.Errorf("the format has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			if err := f.ReadExtradata(formatSize); err != nil {
				return err
			}
			h := f.Format.Extradata
			bitRate, rate, found = int(int32(big.Uint32(h[4:]))), int(int32(big.Uint32(h[8:]))), true
			f.Skip(size - formatSize)
			if err := f.SetChannels(int(int32(big.Uint32(h)+1)), 2); err != nil {
				return err
			}
			f.Format.BitRate = int64(bitRate) * 1000
		case "DSIZ":
			f.In.Metadata.Set("size", strconv.Itoa(int(int32(f.Big32()))))
		case "YEAR", "ENCD", "EXTR", "_YMH", "_NTT", "_ID3":
			f.Skip(min(size, left))
		default:
			text, err := f.Bytes(min(size, left))
			if err != nil {
				return err
			}
			v.addText(kind, string(text))
		}
		if left -= size; left < 0 || f.EOF() {
			break
		}
	}
	if !found || rate == -1 {
		return fmt.Errorf("the file has no format: %w", avutil.ErrInvalidData)
	}
	switch {
	case rate == 44, rate == 22, rate == 11:
		f.Format.SampleRate = 11025 * (rate / 11)
	case rate < 8, rate > 44:
		return fmt.Errorf("the code %d for the sample rate is not correct: %w", rate, avutil.ErrInvalidData)
	default:
		f.Format.SampleRate = rate * 1000
	}
	channelRate := bitRate / f.Format.Layout.Channels
	samples := twinVQSamples[[2]int{f.Format.SampleRate / 1000, channelRate}]
	if samples == 0 {
		return fmt.Errorf("%d Hz with %d kbit/s for each channel is not supported: %w", f.Format.SampleRate, channelRate, avutil.ErrInvalidData)
	}
	v.frameBits = f.Format.BitRate * int64(samples) / int64(f.Format.SampleRate)
	f.Format.ID, f.AtZero, f.TimeBase = "twinvq", true, avutil.Rational{Num: samples, Den: f.Format.SampleRate}
	f.ReadBlock, f.SeekBlock = v.readBlock, v.seekBlock
	return nil
}

// addText adds a text to the metadata.
//
// Parameters:
//   - kind: the name in the file.
//   - text: the text. It can have a zero at its end.
func (v *twinVQ) addText(kind, text string) {
	name, _, _ := strings.Cut(kind, "\x00")
	for native, usual := range twinVQTexts {
		if strings.EqualFold(name, native) {
			name = usual
			break
		}
	}
	text, _, _ = strings.Cut(text, "\x00")
	v.In.Metadata.Set(name, text)
}

func (v *twinVQ) readBlock(p *avcodec.Packet) error {
	position := v.Tell()
	size := (v.frameBits - v.remaining + 7) >> 3
	data, err := v.Bytes(size)
	if err != nil {
		return fmt.Errorf("a frame is not complete: %w", avutil.ErrInvalidData)
	}
	p.SetBuffer(nil, append([]byte{byte(8 - v.remaining), v.lastByte}, data...))
	p.Position, p.Duration = position, 1
	v.lastByte = p.Data[size+1]
	v.remaining += size<<3 - v.frameBits
	return nil
}

func (v *twinVQ) seekBlock(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	rounding := avutil.RoundUp
	if flags&avformat.SeekBackward != 0 {
		rounding = avutil.RoundDown
	}
	num, den := int64(s.TimeBase.Num), int64(s.TimeBase.Den)
	bits := avutil.Rescale(time*s.BitRate, num, den*v.frameBits, rounding) * v.frameBits
	if err := v.SeekTo((bits-7)>>3 + v.In.DataStart()); err != nil {
		return err
	}
	v.In.SetNextTimes(s, avutil.Rescale(bits, den, s.BitRate*num, avutil.RoundNearest))
	v.remaining = -7 - (bits-7)&7
	return nil
}
