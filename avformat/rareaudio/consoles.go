// Audio files of game consoles
// Copyright (c) 2012 Paul B Mahol
// Copyright (c) 2020 Paul B Mahol
// Copyright (c) 2023 Paul B Mahol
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

// Ported to Go from libavformat/brstm.c, libavformat/aaxdec.c and libavformat/xmd.c in FFmpeg 9.1.

// Package rareaudio reads audio files that are not frequent: old lossless formats, dictation machines, audio books, game consoles and
// others.
package rareaudio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

var little, big = binary.LittleEndian, binary.BigEndian

func init() {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "brstm", LongName: "BRSTM (Binary Revolution Stream)", Extensions: []string{"brstm"}},
	}, func(start audiofile.Head) int { return probeBinary(start, "RSTM") }, openRevolution)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bfstm", LongName: "BFSTM (Binary Cafe Stream)", Extensions: []string{"bfstm", "bcstm"}},
	}, func(start audiofile.Head) int { return max(probeBinary(start, "FSTM"), probeBinary(start, "CSTM")) }, openCafe)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "aax", LongName: "CRI AAX", Extensions: []string{"aax"}},
		GenericIndex: true,
	}, probeCRI, openCRI)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "xmd", LongName: "Konami XMD", Extensions: []string{"xmd"}},
		GenericIndex: true,
	}, probeKonami, openKonami)
}

// binaryStream reads the files of the Nintendo Wii, Wii U and 3DS. The audio has blocks, and each block has the samples of the first
// channel, then those of the second channel, and so on.
type binaryStream struct {
	*audiofile.File
	revolution   bool  // The file is for the Wii.
	compressed   bool  // The audio is ADPCM.
	header, size int64 // The position and the size of the part that describes the audio.

	start    int64 // The position of the first block.
	block    int64 // The number of the next block.
	blocks   int64
	bytes    uint32 // The size of a block for each channel.
	samples  uint32
	last     lastBlock
	table    []byte // The coefficients of the predictors for all channels.
	previous []byte // The samples before each block.
}

// lastBlock has the values of the last block. It has a different size, and it can have unused bytes at its end.
type lastBlock struct{ used, samples, bytes uint32 }

// These are the numbers of the table that describes ADPCM.
const (
	coefficientBytes = 32
	previousBytes    = 4
)

// probeBinary examines the mark and the byte order.
//
// Parameters:
//   - start: the start of the file.
//   - mark: the correct mark.
func probeBinary(start audiofile.Head, mark string) int {
	if order := start.Half(little, 4); start.Has(0, mark) && (order == 0xFFFE || order == 0xFEFF) {
		return avformat.ProbeScoreMax / 3 * 2
	}
	return 0
}

// readOrder reads the mark that shows the order of the bytes.
func (b *binaryStream) readOrder() error {
	b.Skip(4)
	switch order := b.Big16(); order {
	case 0xFEFF:
		b.Order = big
	case 0xFFFE:
		b.Order = little
	default:
		return fmt.Errorf("the byte order %X is not correct: %w", order, avutil.ErrInvalidData)
	}
	return nil
}

// goTo goes to a position. It uses a relative movement, because the input can be a pipe.
//
// Parameters:
//   - position: the position.
func (b *binaryStream) goTo(position int64) { b.Skip(position - b.Tell()) }

func openRevolution(f *audiofile.File) error {
	b := &binaryStream{File: f, revolution: true}
	if err := b.readOrder(); err != nil {
		return err
	}
	f.Skip(6) // The version and the size of the file.
	size := f.Uint16(f.Order)
	if size < 14 {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Skip(int64(size) - 14)
	if b.header = f.Tell(); f.Tag() != "HEAD" {
		return fmt.Errorf("the file has no description of the audio: %w", avutil.ErrInvalidData)
	}
	return b.readAudio(0)
}

func openCafe(f *audiofile.File) error {
	b := &binaryStream{File: f}
	if err := b.readOrder(); err != nil {
		return err
	}
	size := int64(f.Uint16(f.Order))
	f.Skip(8) // The version and the size of the file.
	count := f.Uint16(f.Order)
	f.Skip(2)
	var description, start uint32
	for i := uint16(0); f.Tell() < size && (start == 0 || description == 0) && i < count; i++ {
		kind := f.Uint16(f.Order)
		f.Skip(2)
		// The program reads the position and the size only for the known parts.
		if kind < 0x4000 || kind > 0x4003 {
			continue
		}
		position := f.Unsigned()
		f.Skip(4)
		switch kind {
		case 0x4000:
			description = position
		case 0x4002:
			start = position + 8
		}
	}
	if description == 0 || start == 0 {
		return fmt.Errorf("the file has no list of its parts: %w", avutil.ErrInvalidData)
	}
	b.goTo(int64(description))
	if b.header = f.Tell(); f.Tag() != "INFO" {
		return fmt.Errorf("the file has no description of the audio: %w", avutil.ErrInvalidData)
	}
	return b.readAudio(start)
}

// readAudio reads the description of the audio and goes to the first block.
//
// Parameters:
//   - start: the position of the first block, if it is already known.
func (b *binaryStream) readAudio(start uint32) error {
	invalid := func(what string) error { return fmt.Errorf("%s is not correct: %w", what, avutil.ErrInvalidData) }
	if b.size = int64(b.Unsigned()); b.size < 40 {
		return invalid("the size of the description")
	}
	b.Skip(4)
	format := int64(b.Unsigned())
	if format > b.size {
		return invalid("the position of the format")
	}
	b.Skip(12)
	channels := int64(b.Unsigned()) + 16
	if channels > b.size {
		return invalid("the position of the channels")
	}
	b.goTo(b.header + format + 8)
	suffix := ""
	switch codec := b.Byte(); codec {
	case 0:
		b.Format.ID = "pcm_s8_planar"
	case 1:
		b.Format.ID = map[bool]avcodec.ID{true: "pcm_s16le_planar", false: "pcm_s16be_planar"}[b.Order == little]
	case 2:
		if b.compressed = true; b.Order == little {
			suffix = "_le"
		}
		b.Format.ID = avcodec.ID("adpcm_thp" + suffix)
	default:
		return fmt.Errorf("the codec %d: %w", codec, avutil.ErrUnsupported)
	}
	loops := b.Byte() != 0
	if err := b.SetChannels(int(b.Byte()), 255); err != nil {
		return err
	}
	b.Skip(1)
	if b.revolution {
		b.Format.SampleRate = int(b.Uint16(b.Order))
		b.Skip(2)
	} else {
		b.Format.SampleRate = b.Int()
	}
	if b.Format.SampleRate <= 0 {
		return invalid("the sample rate")
	}
	if again := int64(b.Unsigned()); loops {
		microseconds := avutil.Rescale(again, 1_000_000, int64(b.Format.SampleRate), avutil.RoundNearest)
		b.In.Metadata.Set("loop_start", strconv.FormatInt(microseconds, 10))
	}
	b.AtZero, b.Duration = true, int64(b.Unsigned())
	if b.revolution {
		start = b.Unsigned()
	}
	count := uint32(b.Format.Layout.Channels)
	if b.blocks = int64(b.Unsigned()); b.blocks > math.MaxUint16 {
		return invalid("the number of blocks")
	}
	b.bytes, b.samples = b.Unsigned(), b.Unsigned()
	b.last = lastBlock{used: b.Unsigned(), samples: b.Unsigned(), bytes: b.Unsigned()}
	if b.bytes > math.MaxUint32/count || b.last.bytes > math.MaxUint32/count || b.last.used > b.last.bytes {
		return invalid("the size of a block")
	}
	if b.compressed {
		if err := b.readCoefficients(channels); err != nil {
			return err
		}
	}
	if b.size < b.Tell()-b.header {
		return invalid("the size of the description")
	}
	b.goTo(b.header + b.size)
	b.ReadBlock, b.SeekBlock = b.readBlock, b.seekBlock
	return b.findData(int64(start))
}

// readCoefficients reads the coefficients of the predictors.
//
// Parameters:
//   - position: the position of the list of channels in the description.
func (b *binaryStream) readCoefficients(position int64) error {
	count := int64(b.Format.Layout.Channels)
	b.goTo(b.header + position)
	if b.revolution {
		position = int64(b.Unsigned()) + 16
	} else {
		position += int64(b.Unsigned()) + count*8 - 8
	}
	if position > b.size {
		return fmt.Errorf("the position of the coefficients is not correct: %w", avutil.ErrInvalidData)
	}
	offsets := make([]uint32, count)
	if b.revolution {
		b.goTo(b.header + position - 8*(count+1))
		for i := range offsets {
			b.Skip(4)
			offsets[i] = b.Unsigned()
		}
		slices.Sort(offsets)
	}
	b.goTo(b.header + position)
	for _, offset := range offsets {
		if b.revolution {
			b.goTo(b.header + 16 + int64(offset))
		}
		data, err := b.Bytes(coefficientBytes)
		if err != nil {
			return fmt.Errorf("the coefficients are not complete: %w", avutil.ErrInvalidData)
		}
		b.table = append(b.table, data...)
		if !b.revolution {
			b.Skip(14)
		}
	}
	return nil
}

// findData reads the parts of the file until it finds the audio, and goes to the first block.
//
// Parameters:
//   - start: the position of the first block.
func (b *binaryStream) findData(start int64) error {
	for !b.EOF() {
		kind, size := b.Tag(), int64(b.Unsigned())-8
		if size < 0 {
			return fmt.Errorf("the size of a part is not correct: %w", avutil.ErrInvalidData)
		}
		switch {
		case kind == "DATA":
			if start < b.Tell() || b.compressed && b.previous == nil {
				return fmt.Errorf("the position of the audio is not correct: %w", avutil.ErrInvalidData)
			}
			b.goTo(start)
			if !b.revolution && b.compressed {
				b.Skip(24)
			}
			b.start = b.Tell()
			return nil
		case (kind == "SEEK" || kind == "ADPC") && b.compressed && b.previous == nil:
			need := b.blocks * int64(b.Format.Layout.Channels) * previousBytes
			if size < need {
				return fmt.Errorf("the list with the previous samples is not complete: %w", avutil.ErrInvalidData)
			}
			b.previous = make([]byte, need)
			b.Read(b.previous)
			if !b.revolution && b.Order == big {
				// These numbers are little-endian, although all others in the file are big-endian.
				for i := 0; i < len(b.previous); i += 2 {
					b.previous[i], b.previous[i+1] = b.previous[i+1], b.previous[i]
				}
			}
			b.Skip(size - need)
		default:
			b.Skip(size)
		}
	}
	return io.EOF
}

func (b *binaryStream) readBlock(p *avcodec.Packet) error {
	if b.EOF() || b.block >= b.blocks {
		return io.EOF
	}
	b.block++
	size, samples, unused := b.bytes, b.samples, uint32(0)
	if b.block == b.blocks {
		size, samples, unused = b.last.used, b.last.samples, b.last.bytes-b.last.used
		if samples < size*14/8 {
			// Each frame has 14 samples in 8 bytes. The first byte is the header of the frame.
			correct := samples / 14 * 8
			if rest := samples % 14; rest != 0 {
				correct += (rest+1)/2 + 1
			}
			unused += size - correct
			size = correct
		}
	}
	channels := b.Format.Layout.Channels
	if !b.compressed {
		size *= uint32(channels)
		if size > math.MaxInt32 || b.ReadPacket(p, int(size)) != nil || len(p.Data) != int(size) {
			return fmt.Errorf("a block is not complete: %w", avutil.ErrInvalidData)
		}
		return nil
	}
	return b.readCompressed(p, int64(size), samples, int64(unused))
}

// readCompressed makes a packet with ADPCM: the sizes, the coefficients, the previous samples and the data of all channels.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes for each channel.
//   - samples: the number of samples for each channel.
//   - unused: the number of bytes after the data of each channel.
func (b *binaryStream) readCompressed(p *avcodec.Packet, size int64, samples uint32, unused int64) error {
	channels := int64(b.Format.Layout.Channels)
	if (coefficientBytes+previousBytes+size)*channels > math.MaxInt32-8 {
		return fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	data := make([]byte, 0, 8+len(b.table))
	data = b.appendNumber(data, uint32(size*channels))
	data = b.appendNumber(data, samples)
	data = append(data, b.table...)
	previous := (b.block - 1) * channels * previousBytes
	data = append(data, b.previous[previous:previous+channels*previousBytes]...)
	for range channels {
		part, err := b.Bytes(size)
		if err != nil {
			return fmt.Errorf("a block is not complete: %w", avutil.ErrInvalidData)
		}
		data = append(data, part...)
		b.Skip(unused)
	}
	p.SetBuffer(nil, data)
	p.Duration = int64(samples)
	return nil
}

// appendNumber adds a number in the byte order of the file.
//
// Parameters:
//   - data: the data.
//   - value: the number.
func (b *binaryStream) appendNumber(data []byte, value uint32) []byte {
	if b.Order == little {
		return little.AppendUint32(data, value)
	}
	return big.AppendUint32(data, value)
}

func (b *binaryStream) seekBlock(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	if b.samples == 0 {
		return fmt.Errorf("the blocks have no samples: %w", avutil.ErrInvalidData)
	}
	block := max(min(max(time, 0)/int64(b.samples), b.blocks-1), 0)
	if err := b.SeekTo(b.start + block*int64(b.bytes)*int64(b.Format.Layout.Channels)); err != nil {
		return err
	}
	b.block = block
	b.In.SetNextTimes(s, block*int64(b.samples))
	return nil
}

// These are the flags and the types of the columns in the table of an AAX file.
const (
	criHasName  = 1
	criConstant = 2 // All rows have the same value.
	criInRow    = 4
	criData     = 0xB // The type for the position and the size of data.
)

// criSizes contains the number of bytes for each type of a column. Zero shows a type that is not known.
var criSizes = [16]int64{1, 1, 2, 2, 4, 4, 0, 0, 4, 0, 4, 8, 16}

// criColumn describes a column.
type criColumn struct {
	flags, kind byte
	name        uint32 // The position of the name in the texts.
	position    int64
}

// criSegment is a part of the audio.
type criSegment struct{ start, end int64 }

// cri reads the AAX files of CRI Middleware. They contain a table with one row for each part of the audio.
type cri struct {
	*audiofile.File
	segments []criSegment
	current  int
}

func probeCRI(start audiofile.Head) int {
	if start.Has(0, "@UTF") && start.Number(big, 4) != 0 && start.Half(big, 8) <= 1 && start.Number(big, 28) != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openCRI(f *audiofile.File) error {
	const schema = 32
	invalid := func(what string) error { return fmt.Errorf("%s is not correct: %w", what, avutil.ErrInvalidData) }
	f.Skip(4)
	size := int64(f.Big32()) + 8
	f.Skip(2)
	rows, texts, data := int64(f.Big16())+8, int64(f.Big32())+8, int64(f.Big32())+8
	name := int64(f.Big32())
	columns := make([]criColumn, f.Big16())
	rowSize, count := int64(f.Big16()), f.Big32()
	textSize := data - texts
	if count == 0 || rows > size || texts > size || data > size || textSize <= 0 || name >= textSize || textSize > math.MaxUint16 || len(columns) == 0 {
		return invalid("the header of the table")
	}
	inRow := int64(0)
	for i := range columns {
		info, position := f.Byte(), f.Big32()
		c := criColumn{flags: info >> 4, kind: info & 0xF, name: position}
		width := criSizes[c.kind]
		if int64(position) >= textSize || width == 0 {
			return invalid("a column of the table")
		}
		if c.flags&criConstant != 0 {
			c.position = f.Tell() - schema
			f.Skip(width)
		}
		if c.flags&criInRow != 0 {
			c.position = inRow
			inRow += width
		}
		columns[i] = c
	}
	if err := f.SeekTo(texts); err != nil {
		return err
	}
	content, err := f.Bytes(textSize)
	if err != nil {
		return invalid("the list of texts")
	}
	// text returns the text at a position.
	text := func(position int64) string {
		value, _, _ := strings.Cut(string(content[position:]), "\x00")
		return value
	}
	x := &cri{File: f}
	for _, c := range columns {
		if c.flags&criHasName == 0 || text(int64(c.name)) != "data" {
			continue
		}
		for row := range int64(count) {
			position := rows + row*rowSize + c.position
			if c.flags&criConstant != 0 {
				position = schema + c.position
			} else if c.flags&criInRow == 0 {
				return invalid("the column with the data")
			}
			if err := f.SeekTo(position); err != nil {
				return err
			}
			start, length := int64(f.Big32())+data, int64(f.Big32())
			part := criSegment{start, start + length}
			if c.kind != criData || length == 0 {
				return invalid("a part of the audio")
			}
			if row > 0 {
				if before := x.segments[row-1]; part.start < before.end && part.end > before.start {
					return invalid("the position of a part of the audio")
				}
			}
			x.segments = append(x.segments[:row], part)
		}
	}
	if len(x.segments) == 0 || text(name) != "AAX" {
		return invalid("the table")
	}
	if err := f.SeekTo(x.segments[0].start); err != nil {
		return err
	}
	if f.Format.Extradata, err = x.readHeader(); err != nil {
		return err
	}
	f.Format.ID, f.Format.SampleRate = "adpcm_adx", int(int32(big.Uint32(f.Format.Extradata[8:])))
	if err := f.SetChannels(int(f.Format.Extradata[7]), 255); err != nil {
		return err
	}
	if f.Format.SampleRate == 0 {
		return invalid("the sample rate")
	}
	f.TimeBase, f.AtZero, f.ReadBlock = avutil.Rational{Num: 32, Den: f.Format.SampleRate}, true, x.readBlock
	return nil
}

// readHeader reads the header of the codec at the start of a part.
func (x *cri) readHeader() ([]byte, error) {
	mark, size := x.Big16(), int64(x.Big16())+4
	if mark != 0x8000 || size < 12 {
		return nil, fmt.Errorf("the header of the audio is not correct: %w", avutil.ErrInvalidData)
	}
	x.Skip(-4)
	return x.Bytes(size)
}

func (x *cri) readBlock(p *avcodec.Packet) error {
	size := 18 * int64(x.Format.Layout.Channels)
	if x.EOF() {
		return io.EOF
	}
	position, unused := x.Tell(), int64(0)
	for i, s := range x.segments {
		if position >= s.start && position <= s.end {
			x.current, unused = i, (s.end-s.start)%size
			break
		}
	}
	var header []byte
	if position >= x.segments[x.current].end-unused {
		if x.current+1 == len(x.segments) {
			return io.EOF
		}
		x.current++
		x.SeekTo(x.segments[x.current].start)
		var err error
		if header, err = x.readHeader(); err != nil {
			return err
		}
	}
	if err := x.ReadPacket(p, int(size)); err != nil {
		return err
	} else if int64(len(p.Data)) != size {
		return fmt.Errorf("a block is not complete: %w", avutil.ErrInvalidData)
	}
	p.Duration, p.PTS = 1, (p.Position-x.segments[x.current].start)/size
	for _, s := range x.segments[:x.current] {
		p.PTS += (s.end - s.start) / size
	}
	if header != nil {
		p.SideData.Set(avcodec.SideNewExtradata, header)
	}
	return nil
}

func probeKonami(start audiofile.Head) int {
	if start.Has(0, "xmd") && (start.Has(3, "\x01") || start.Has(3, "\x02")) && start.Half(little, 4) != 0 && start.Number(little, 6) != 0 {
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

func openKonami(f *audiofile.File) error {
	const block, samples = 21, 32
	f.Skip(3)
	channels := int(f.Byte())
	f.Format.ID, f.Format.SampleRate = "adpcm_xmd", int(f.Uint16(little))
	if channels == 0 || f.Format.SampleRate == 0 {
		return fmt.Errorf("%d channels with the sample rate %d: %w", channels, f.Format.SampleRate, avutil.ErrInvalidData)
	}
	f.Format.Layout, f.Format.BlockAlign = avutil.DefaultLayout(channels), block*channels
	f.Duration = int64(f.Unsigned()) / int64(f.Format.BlockAlign) * samples
	f.PCM = audiofile.PCMPackets
	return f.Skip(7)
}
