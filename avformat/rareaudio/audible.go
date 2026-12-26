// Audible files
// Copyright (c) 2015 Vesselin Bontchev
// Copyright (c) 2001-2014, Jim Teeuwen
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

// Ported to Go from libavformat/aadec.c in FFmpeg 9.1.

package rareaudio

import (
	"encoding/hex"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "aa", LongName: "Audible AA format files", Extensions: []string{"aa"}, Options: []string{"aa_fixed_key"},
		},
		NoByteSeek: true, NoGenericSeek: true,
	}, probeAudible, openAudible)
}

const (
	audibleKeySize       = 16
	audibleChapterHeader = 8
	audibleScale         = 1000 // The number of units of the time base for each byte of the audio.
	audibleMP3Frame      = 104
)

// audibleFixedKey is the key that is the same for all files. FFmpeg contains it.
var audibleFixedKey = []byte("\x77\x21\x4d\x4b\x19\x6a\x87\xcd\x52\x00\x45\xfd\x2a\x51\xd6\x73")

// audibleCodec describes a codec in Audible files.
type audibleCodec struct {
	id          avcodec.ID
	second      int // The number of bytes in one block, which has the sound of approximately one second.
	rate        int
	bytesPerSec int // Eight times the number of bytes in one second.
	align       int
}

var audibleCodecs = map[string]audibleCodec{
	"mp332":   {id: "mp3", second: 3982, rate: 22050, bytesPerSec: 32000},
	"acelp16": {id: "sipr", second: 2000, rate: 16000, bytesPerSec: 16000, align: 20},
	"acelp85": {id: "sipr", second: 1045, rate: 8500, bytesPerSec: 8500, align: 19},
}

// teaKey is a key for the Tiny Encryption Algorithm.
type teaKey [4]uint32

// These are the values of the Tiny Encryption Algorithm.
const (
	teaBlock  = 8
	teaRounds = 8
	teaDelta  = 0x9E3779B9
	teaSum    = teaDelta * teaRounds & 0xFFFFFFFF // The sum after all rounds.
)

// newTEAKey reads a key.
//
// Parameters:
//   - key: the 16 bytes of the key.
func newTEAKey(key []byte) (k teaKey) {
	for i := range k {
		k[i] = big.Uint32(key[4*i:])
	}
	return k
}

// encrypt encrypts the first block of data.
//
// Parameters:
//   - data: the data.
func (k *teaKey) encrypt(data []byte) {
	a, b, sum := big.Uint32(data), big.Uint32(data[4:]), uint32(0)
	for range teaRounds {
		sum += teaDelta
		a += (b<<4 + k[0]) ^ (b + sum) ^ (b>>5 + k[1])
		b += (a<<4 + k[2]) ^ (a + sum) ^ (a>>5 + k[3])
	}
	big.PutUint32(data, a)
	big.PutUint32(data[4:], b)
}

// decrypt decrypts all complete blocks of data. The bytes after them stay the same.
//
// Parameters:
//   - data: the data.
func (k *teaKey) decrypt(data []byte) {
	for ; len(data) >= teaBlock; data = data[teaBlock:] {
		a, b, sum := big.Uint32(data), big.Uint32(data[4:]), uint32(teaSum)
		for range teaRounds {
			b -= (a<<4 + k[2]) ^ (a + sum) ^ (a>>5 + k[3])
			a -= (b<<4 + k[0]) ^ (b + sum) ^ (b>>5 + k[1])
			sum -= teaDelta
		}
		big.PutUint32(data, a)
		big.PutUint32(data[4:], b)
	}
}

// audible reads an Audible file. The audio has chapters, and each chapter has encrypted blocks of the same size.
type audible struct {
	*audiofile.File
	key        teaKey
	codec      audibleCodec
	start, end int64 // The limits of the audio.

	block   int64 // The size of the next block.
	left    int64 // The number of bytes that remain in the chapter.
	discard int64 // The number of bytes before the first frame, after a change of the position.
}

func probeAudible(start audiofile.Head) int {
	const mark = 1469084982
	if start.Number(big, 4) == mark {
		return avformat.ProbeScoreMax / 2
	}
	return 0
}

func openAudible(f *audiofile.File) error {
	const mostParts, mostPairs = 16, 128
	a := &audible{File: f}
	f.Skip(8)
	count := f.Big32()
	f.Skip(4)
	if count > mostParts || count < 2 {
		return fmt.Errorf("the file has %d parts: %w", count, avutil.ErrInvalidData)
	}
	// The largest part contains the audio. The first part is the list itself.
	first, size := uint32(0), int64(-1)
	for i := range count {
		f.Skip(4)
		position, length := f.Big32(), int64(f.Big32())
		if i > 0 && length > size {
			first, size = position, length
		}
	}
	f.Skip(24)
	pairs := f.Big32()
	if pairs > mostPairs {
		return fmt.Errorf("the file has %d texts: %w", pairs, avutil.ErrInvalidData)
	}
	if err := a.readTexts(pairs); err != nil {
		return err
	}
	f.Format.ID, f.Format.SampleRate, f.Format.BlockAlign = a.codec.id, a.codec.rate, a.codec.align
	if a.codec.align != 0 {
		f.Format.Layout, f.Format.BitRate = avutil.ChannelLayout{Channels: 1}, int64(a.codec.rate)
	}
	f.TimeBase, _ = avutil.Reduce(8, int64(a.codec.bytesPerSec)*audibleScale, math.MaxInt32)
	f.Parsing, f.AtZero, f.Absolute = avformat.ParseRaw, true, true

	f.SeekTo(int64(first))
	a.start, a.end = int64(first), int64(first)+size
	for position := f.Tell(); position >= 0 && position < a.end; position = f.Tell() {
		number := len(f.In.Chapters)
		length := f.Big32()
		if length == 0 || f.EOF() {
			break
		}
		position -= int64(first + audibleChapterHeader*uint32(number))
		f.Skip(4 + int64(length))
		if f.In.AddChapter(int64(number), f.TimeBase, position*audibleScale, (position+int64(length))*audibleScale, "") == nil {
			return fmt.Errorf("chapter %d is not correct: %w", number, avutil.ErrInvalidData)
		}
	}
	f.Duration = (size - audibleChapterHeader*int64(len(f.In.Chapters))) * audibleScale
	f.SeekTo(int64(first))
	f.ReadBlock, f.SeekBlock = a.readBlock, a.seekBlock
	return nil
}

// readTexts reads the metadata, and calculates the key of the file.
//
// Parameters:
//   - count: the number of pairs with a name and a value.
func (a *audible) readTexts(count uint32) error {
	const most = 127
	var name string
	var seed uint32
	var header [audibleKeySize]byte
	for range count {
		a.Skip(1)
		nameSize, valueSize := a.Big32(), a.Big32()
		key, _ := a.Text(int64(int32(nameSize)), most)
		value, _ := a.Text(int64(int32(valueSize)), most)
		switch key {
		case "codec":
			name = value[:min(len(value), 63)]
		case "HeaderSeed":
			seed = uint32(cscan.Number(value))
		case "HeaderKey":
			var parts [4]int
			if cscan.Scan(value, "%u%u%u%u", &parts[0], &parts[1], &parts[2], &parts[3]) != len(parts) {
				return fmt.Errorf("the key %q is not correct: %w", value, avutil.ErrInvalidData)
			}
			for i, part := range parts {
				big.PutUint32(header[4*i:], uint32(part))
			}
		default:
			a.In.Metadata.Set(key, value)
		}
	}
	fixed := avutil.Option(a.Options, "aa_fixed_key", audibleFixedKey, hex.DecodeString)
	if len(fixed) != audibleKeySize {
		return fmt.Errorf("the option aa_fixed_key must have %d bytes", audibleKeySize)
	}
	found := false
	if a.codec, found = audibleCodecs[name]; !found {
		return fmt.Errorf("unknown codec %q", name)
	}
	// The key is the header key together with a part of an encrypted series of numbers.
	series, key := [3 * teaBlock]byte{}, newTEAKey(fixed)
	for i := range len(series) / 4 {
		big.PutUint32(series[4*i:], seed+uint32(i))
	}
	for i := 0; i < len(series); i += teaBlock {
		key.encrypt(series[i:])
	}
	for i := range header {
		header[i] ^= series[2+i]
	}
	a.key, a.block = newTEAKey(header[:]), int64(a.codec.second)
	return nil
}

func (a *audible) readBlock(p *avcodec.Packet) error {
	if a.Tell() >= a.end {
		return io.EOF
	}
	if a.left == 0 {
		if a.left = int64(a.Big32()); a.left == 0 {
			return io.EOF
		}
		a.Skip(4)
		a.block = int64(a.codec.second)
	}
	if a.left < a.block {
		a.block = a.left // This is the last block of the chapter.
	}
	if a.ReadPacket(p, int(a.block)) != nil || int64(len(p.Data)) != a.block {
		return io.EOF
	}
	a.key.decrypt(p.Data)
	a.left -= a.block
	if a.discard <= a.block {
		p.Data = p.Data[a.discard:]
	}
	a.discard = 0
	return nil
}

func (a *audible) seekBlock(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	time = max(time, 0)
	chapters := a.In.Chapters
	if len(chapters) == 0 {
		return fmt.Errorf("the file has no chapters: %w", avutil.ErrInvalidData)
	}
	i := 0
	for i < len(chapters) && time >= chapters[i].End {
		i++
	}
	if i == len(chapters) {
		i--
		time = chapters[i].End
	}
	// Go to the nearest block in the chapter.
	c, second, rounding := chapters[i], int64(a.codec.second), avutil.RoundUp
	if flags&avformat.SeekBackward != 0 {
		rounding = avutil.RoundDown
	}
	size := c.End/audibleScale - c.Start/audibleScale
	position := min(avutil.Rescale((time-c.Start)/audibleScale, 1, second, rounding)*second, size)
	a.SeekTo(a.start + c.Start/audibleScale + audibleChapterHeader*int64(1+i) + position)
	a.block, a.left = second, size-position
	if a.codec.id == "mp3" {
		// The block does not start with a frame. All frames before it have the same size.
		a.discard = (audibleMP3Frame - position%audibleMP3Frame) % audibleMP3Frame
	}
	a.In.SetNextTimes(s, c.Start+(position+a.discard)*audibleScale)
	return nil
}
