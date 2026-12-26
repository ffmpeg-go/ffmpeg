// The old formats for videos on the internet: Vivo, Vividas and NSV
// Copyright (c) 2009 Daniel Verkamp <daniel at drv.nu>
// Copyright (c) 2010 Andrzej Szombierski
// Copyright (c) 2019 Paul B Mahol
// Copyright (c) 2004 The FFmpeg project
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

// Ported to Go from libavformat/vivo.c, vividas.c and nsvdec.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "vivo", LongName: "Vivo", Extensions: []string{"viv"}},
	}, probeVivo, openVivo)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "vividas", LongName: "Vividas VIV"},
	}, isMark("vividas03"), openVividas)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "nsv", LongName: "Nullsoft Streaming Video"},
		ProbeFile:  probeNullsoft,
	}, nil, openNullsoft)
}

// probeVivo examines the start of a file. The first packet contains text, and the text starts with the version.
func probeVivo(start audiofile.Head) int {
	const least, most = 21, 1024
	if len(start) < 4 || start[0] != 0 {
		return 0
	}
	length, at := int(start[1]&0x7F), 2
	if start[1]&0x80 != 0 {
		length, at = length<<7|int(start[2]&0x7F), 3
		if start[2]&0x80 != 0 {
			return 0
		}
	}
	mark := "Version:Vivo/"
	if at += 2; length < least || length > most || !start.Has(at, mark) || len(start) <= at+len(mark) {
		return 0
	}
	if digit := start[at+len(mark)]; digit < '0' || digit > '2' {
		return 0
	}
	return avformat.ProbeScoreMax
}

// vivo reads Vivo files. The file has small parts with a type and a sequence number. A packet contains all subsequent parts with
// the same kind and the same number.
type vivo struct {
	*file
	version        int
	kind, sequence byte // The header of the next part.
	length         int
	audioDuration  int64
	fps            avutil.Rational // The duration of a picture.
}

// These are the types of the parts.
const (
	vivoText         = 0
	vivoPicture      = 1
	vivoPictureEnd   = 2
	vivoSound        = 3
	vivoSmallerSound = 4
)

// readPart reads the header of the next part.
func (v *vivo) readPart() error {
	const hasLength, more = 0x82, 0x80
	if v.EOF() {
		return io.EOF
	}
	c, isVariable := v.Byte(), false
	if c == hasLength {
		c, isVariable = v.Byte(), true
	}
	v.kind, v.sequence = c>>4, c&15
	switch v.kind {
	case vivoText, vivoPictureEnd:
		isVariable = true
	case vivoPicture:
		v.length = 128
	case vivoSound:
		v.length = 40
	case vivoSmallerSound:
		v.length = 24
	default:
		return fmt.Errorf("unknown packet type %d: %w", v.kind, avutil.ErrInvalidData)
	}
	if !isVariable {
		return nil
	}
	c = v.Byte()
	v.length = int(c & 0x7F)
	if c&more != 0 {
		c = v.Byte()
		v.length = v.length<<7 | int(c&0x7F)
		if c&more != 0 {
			return fmt.Errorf("the length of a packet has more than two bytes: %w", avutil.ErrInvalidData)
		}
	}
	return nil
}

func openVivo(f *file) error {
	const mostText = 1024
	v := &vivo{file: f}
	f.read = v.readPacket
	video, audio := f.addVideo(avcodec.None, 0, 0, 1, 25), f.addAudio("siren", 8000, 1, 0)
	for {
		if err := v.readPart(); err != nil {
			return err
		}
		if v.sequence != 0 || v.kind != vivoText {
			break
		}
		if v.length > mostText {
			f.in.Warn("The header is too large. The program ignores it.")
			f.Skip(int64(v.length))
			continue
		}
		text, err := f.exact(int64(v.length))
		if err != nil {
			return err
		}
		if err := v.readText(cString(text), video, audio); err != nil {
			return err
		}
	}
	if v.fps.Num == 0 || v.fps.Den == 0 {
		v.fps = avutil.Rational{Num: 1, Den: 25}
	}
	audio.SetTimeBase(64, 1, int64(audio.SampleRate))
	video.SetTimeBase(64, int64(v.fps.Num), int64(v.fps.Den))
	video.Start, audio.Start = 0, 0
	if audio.BitRate = 6400; v.version == 1 {
		video.ID = avcodec.H263
		audio.ID, audio.BitsPerCodedSample, audio.BlockAlign = "g723_1", 8, 24
	} else {
		audio.BitsPerCodedSample, audio.BlockAlign, v.audioDuration = 16, 40, 320
	}
	audio.Layout = avutil.ChannelLayout{Channels: 1}
	return nil
}

// readText reads the lines of a header. Each line has a key and a value.
//
// Parameters:
//   - text: the lines.
//   - video, audio: the streams.
func (v *vivo) readText(text string, video, audio *avformat.Stream) error {
	for {
		line, rest, found := strings.Cut(text, "\r\n")
		if !found {
			return nil
		}
		if text = rest; line == "" {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			v.in.Warn(fmt.Sprintf("missing colon in key:value pair '%s'", key))
			continue
		}
		if number, rest, _ := cscan.Cut(value); rest == "" && v.setNumber(key, number, video, audio) {
			continue
		}
		switch key {
		case "Version":
			if cscan.Scan(value, "Vivo/%d.", &v.version) != 1 {
				return fmt.Errorf("the version %q is not correct: %w", value, avutil.ErrInvalidData)
			}
		case "FPS":
			fps, ok := cscan.Decimal(value)
			if !ok {
				return fmt.Errorf("the frame rate %q is not correct: %w", value, avutil.ErrInvalidData)
			}
			if v.fps == (avutil.Rational{}) {
				v.fps = avutil.FromFloat(fps, 10000).Inverse()
			}
		default:
			v.in.Metadata.Set(key, value)
		}
	}
}

// setNumber uses a value of the header that is an integer. The result is false if the key is not known.
//
// Parameters:
//   - key, number: the key and its value.
//   - video, audio: the streams.
func (v *vivo) setNumber(key string, number int64, video, audio *avformat.Stream) bool {
	value := int(int32(number))
	switch key {
	case "Duration":
		if number != 0 {
			v.in.SetDuration(number * 1000)
		}
	case "Width":
		video.Width = value
	case "Height":
		video.Height = value
	case "TimeUnitNumerator":
		v.fps.Num = int(int32(number / 1000))
	case "TimeUnitDenominator":
		v.fps.Den = value
	case "SamplingFrequency":
		audio.SampleRate = value
	case "NominalBitrate", "Length":
	default:
		return false
	}
	return true
}

func (v *vivo) readPacket(p *avcodec.Packet) error {
	// As in FFmpeg, a text before the packet has an effect on the sequence of the parts.
	kind, sequence := v.kind, v.sequence
	for v.kind == vivoText && !v.EOF() {
		v.Skip(int64(v.length))
		if err := v.readPart(); err != nil {
			return err
		}
	}
	if v.EOF() {
		return io.EOF
	}
	isSound := func(kind byte) bool { return kind >= vivoSound }
	stream := 0
	switch {
	case v.kind > vivoSmallerSound: // The last call found this error.
		return fmt.Errorf("unknown packet type %d: %w", v.kind, avutil.ErrInvalidData)
	case isSound(v.kind):
		stream = 1
	}
	for i := 0; i == 0 || v.sequence == sequence && v.kind != vivoText && kind != vivoText && isSound(v.kind) == isSound(kind); i++ {
		if i == 0 {
			if err := v.ReadPacket(p, v.length); err != nil {
				return err
			}
		} else if v.EOF() {
			return io.EOF
		} else if err := v.AppendPacket(p, v.length); err != nil {
			return err
		}
		// As in FFmpeg, the last packet of the file is lost, because the header of the subsequent part is missing.
		if err := v.readPart(); err != nil {
			return err
		}
	}
	p.Duration = 1
	if stream == 1 {
		p.Stream, p.Duration = 1, v.audioDuration
	}
	return nil
}

// vividasKey decodes the data of a Vividas file. The key of each number with 32 bits is the key before it plus a constant.
type vividasKey struct{ step, key uint32 }

// readVividasKey finds a key in the bits of the header.
//
// Parameters:
//   - data: the bytes with the key.
func readVividasKey(data []byte) (key uint32) {
	positions := [32]byte{
		20, 52, 111, 10, 27, 71, 142, 53, 82, 138, 1, 78, 86, 121, 183, 85,
		105, 152, 39, 140, 172, 11, 64, 144, 155, 6, 71, 163, 186, 49, 126, 43,
	}
	for i, position := range positions {
		key |= uint32(data[position]>>((i*5+3)&7)&1) << i
	}
	return key
}

// decode decodes data in place.
//
// Parameters:
//   - data: the bytes.
//   - align: the position of the first byte in a number with 32 bits. The function uses only the lowest two bits.
func (k *vividasKey) decode(data []byte, align int) {
	if align &= 3; align != 0 { // The last key also decodes the bytes that complete its number.
		last := little.AppendUint32(nil, k.key-k.step)[align:]
		n := min(len(last), len(data))
		for i := range n {
			data[i] ^= last[i]
		}
		data = data[n:]
	}
	for ; len(data) >= 4; data = data[4:] {
		little.PutUint32(data, little.Uint32(data)^k.key)
		k.key += k.step
	}
	if len(data) > 0 {
		for i := range data {
			data[i] ^= byte(k.key >> (8 * i))
		}
		k.key += k.step
	}
}

// sevenBits reads a number with 7 bits in each byte. The first byte contains the highest bits.
//
// Parameters:
//   - r: the reader.
func sevenBits(r *avformat.Reader) (value uint64) {
	for {
		c := r.Byte()
		if value = value<<7 + uint64(c&0x7F); c&0x80 == 0 {
			return value
		}
	}
}

// vividasSize reads the size at the start of a block, in the same format as sevenBits.
//
// Parameters:
//   - data: the start of the block.
func vividasSize(data []byte) (size uint32) {
	for _, c := range data {
		if size >= math.MaxUint32/128-uint32(c) {
			break
		}
		if size = size<<7 + uint32(c&0x7F); c&0x80 == 0 {
			break
		}
	}
	return size
}

// vividasBlock is a part of the file with packets.
type vividasBlock struct {
	position    int64 // From the first block.
	size        int
	firstPacket int64
	packets     int
}

// vividasPacket is a packet in a block.
type vividasPacket struct {
	size        int64
	onlyPicture bool // The packet contains only a picture.
}

// vividasSound is an audio packet. It is after a picture in the block.
type vividasSound struct{ size, samplesSize int }

// vividas reads Vividas files.
type vividas struct {
	*file
	key     uint32
	start   int64 // The position of the first block.
	blocks  []vividasBlock
	block   int              // The number of the block in contents.
	content *avformat.Reader // The decoded block, or nil after an error.
	packets []vividasPacket  // The packets in the block.
	packet  int
	sounds  []vividasSound // The audio packets after the last picture.
	tracks  int            // The number of audio tracks.
	samples int64
}

func openVividas(f *file) error {
	const keySize, keyChunk = 187, 22
	v := &vividas{file: f}
	f.read, f.seek = v.readPacket, v.seekBlock
	f.Skip(9)
	end := f.Tell()
	end += int64(sevenBits(f.Reader))
	if tracks := f.Byte(); tracks != 1 {
		return fmt.Errorf("number of tracks %d is not 1: %w", tracks, avutil.ErrInvalidData)
	}
	f.Skip(int64(f.Byte()))
	data, err := f.exact(keySize)
	if err != nil {
		return err
	}
	v.key = readVividasKey(data)
	f.Skip(4)
	extraKey, extraSize := uint32(0), uint32(0)
	for f.Tell() < end {
		here := f.Tell()
		size := int64(int32(sevenBits(f.Reader)))
		if f.EOF() || size <= 0 {
			return fmt.Errorf("a chunk of the header has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		if f.Byte() == keyChunk {
			if data, err = f.exact(keySize); err != nil {
				return err
			}
			extraKey, extraSize = readVividasKey(data), f.Uint32(little)
		}
		f.SeekTo(here + size)
	}
	if extraSize != 0 {
		if _, err := v.readHeaderBlock(&vividasKey{extraKey, extraKey}, 0); err != nil {
			return err
		}
	}
	key := &vividasKey{v.key, v.key}
	tracks, err := v.readHeaderBlock(key, 0)
	if err != nil {
		return err
	}
	if err := v.readTracks(avformat.NewMemoryReader(tracks)); err != nil {
		return err
	}
	index, err := v.readHeaderBlock(key, len(tracks))
	if err != nil {
		return err
	}
	if err := v.readIndex(avformat.NewMemoryReader(index)); err != nil {
		return err
	}
	if v.start = f.Tell(); len(v.blocks) == 0 {
		v.block = -1
		return nil
	}
	return v.load(uint32(v.blocks[0].size))
}

// readHeaderBlock reads and decodes a block of the header.
//
// Parameters:
//   - key: the key. The function changes it for the next block.
//   - align: the number of bytes that the program decoded with the key before.
func (v *vividas) readHeaderBlock(key *vividasKey, align int) ([]byte, error) {
	head, err := v.exact(4)
	if err != nil {
		return nil, err
	}
	key.decode(head, align)
	size := vividasSize(head)
	if size < uint32(len(head)) {
		return nil, fmt.Errorf("a block of the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	rest, err := v.Bytes(int64(size) - 4)
	if err != nil {
		return nil, fmt.Errorf("a block of the header is not complete: %w", avutil.ErrInvalidData)
	}
	key.decode(rest, align)
	return append(head, rest...), nil
}

// readTracks reads the formats of the streams.
//
// Parameters:
//   - r: the decoded block.
func (v *vividas) readTracks(r *avformat.Reader) error {
	// next reads the size of a part and returns the position after it.
	next := func() int64 {
		at := r.Tell()
		return at + int64(sevenBits(r))
	}
	sevenBits(r)
	r.Skip(1)
	for range int32(sevenBits(r)) {
		count := int64(r.Byte())
		if r.EOF() {
			return io.EOF
		}
		for range 2 * count {
			if r.Byte(); r.EOF() {
				return io.EOF
			}
		}
	}
	r.Byte()
	end := next()
	r.Byte()
	if count := r.Byte(); count != 1 {
		return fmt.Errorf("number of video tracks %d is not 1: %w", count, avutil.ErrUnsupported)
	}
	r.SeekTo(end)

	end = next()
	r.Skip(2)
	num, den := int64(r.Uint32(little)), int64(r.Uint32(little))
	video := v.addVideo("vp6", 0, 0, num, den)
	video.Frames = int64(r.Uint32(little))
	video.Width, video.Height = int(r.Uint16(little)), int(r.Uint16(little))
	r.SeekTo(end)

	end = next()
	r.Byte()
	v.tracks = int(r.Byte())
	r.SeekTo(end)
	if v.tracks != 1 {
		v.in.Warn(fmt.Sprintf("number of audio tracks %d is not 1", v.tracks))
	}
	for i := range v.tracks {
		s := v.in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.Vorbis}, avutil.Rational{Num: 1, Den: 90000})
		s.Code = i + 1
		end = next()
		r.Skip(4)
		s.Layout.Channels, s.SampleRate = int(r.Uint16(little)), int(int32(r.Uint32(little)))
		if s.SampleRate <= 0 || s.Layout.Channels == 0 {
			return fmt.Errorf("the format of an audio track is not correct: %w", avutil.ErrInvalidData)
		}
		r.Skip(10)
		r.Skip(int64(r.Byte()))
		if r.Byte(); r.Tell() < end {
			extradata, err := vividasExtradata(r)
			if err != nil {
				return err
			}
			s.Extradata = extradata
		}
	}
	return nil
}

// vividasExtradata reads the headers of Vorbis and combines them, as in Matroska files. The result is nil if one is missing.
//
// Parameters:
//   - r: the decoded block.
func vividasExtradata(r *avformat.Reader) ([]byte, error) {
	sevenBits(r)
	r.Byte()
	sevenBits(r)
	sizes := make([]int64, r.Byte())
	total := int64(1)
	for i := range sizes {
		size := sevenBits(r)
		if size > uint64(math.MaxInt32/2-total) {
			return nil, fmt.Errorf("a header of Vorbis has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		sizes[i] = int64(size)
		total += sizes[i] + 1 + sizes[i]/255
	}
	extradata := []byte{2}
	for _, size := range sizes[:max(len(sizes)-1, 0)] {
		for ; size >= 255; size -= 255 {
			extradata = append(extradata, 255)
		}
		extradata = append(extradata, byte(size))
	}
	for _, size := range sizes {
		data, err := r.Bytes(size)
		if err != nil {
			return nil, nil
		}
		extradata = append(extradata, data...)
	}
	return extradata, nil
}

// readIndex reads the list of blocks.
//
// Parameters:
//   - r: the decoded block of the header.
func (v *vividas) readIndex(r *avformat.Reader) error {
	sevenBits(r)
	r.Byte()
	count := sevenBits(r)
	if count > uint64(r.Size()/2) {
		return fmt.Errorf("the index has %d blocks: %w", count, avutil.ErrInvalidData)
	}
	position, packet := int64(0), int64(0)
	for range count {
		size, packets := sevenBits(r), sevenBits(r)
		if size > math.MaxInt32 || packets > math.MaxInt32 {
			return fmt.Errorf("a block has %d bytes and %d packets: %w", size, packets, avutil.ErrInvalidData)
		}
		v.blocks = append(v.blocks, vividasBlock{position, int(size), packet, int(packets)})
		position += int64(size)
		packet += int64(packets)
	}
	if size := v.Size(); size > 0 && packet > size {
		return fmt.Errorf("the file has %d packets: %w", packet, avutil.ErrInvalidData)
	}
	return nil
}

// load reads the block with the number v.block and the list of its packets.
//
// Parameters:
//   - size: the correct size, or zero if it is not known.
func (v *vividas) load(size uint32) error {
	v.content = nil
	data, err := v.readBlock(size)
	if err != nil {
		return err
	}
	r := avformat.NewMemoryReader(data)
	v.content = r
	r.Skip(2)
	sevenBits(r)
	r.Byte()
	sevenBits(r)
	v.packet, v.packets = 0, nil
	count := v.blocks[v.block].packets
	if count > len(data)/2 { // Each entry has two or more bytes.
		return nil
	}
	for range count {
		v.packets = append(v.packets, vividasPacket{int64(int32(sevenBits(r))), r.Byte() != 0})
	}
	sevenBits(r)
	r.Byte()
	return nil
}

// readBlock reads and decodes the next block of packets. If the key is not correct, the function calculates it from the start of
// the block, because the start is known.
//
// Parameters:
//   - size: the correct size, or zero if it is not known.
func (v *vividas) readBlock(size uint32) ([]byte, error) {
	const mark, header = "SB", 8
	coded, err := v.exact(header)
	if err != nil {
		return nil, err
	}
	key := &vividasKey{v.key, v.key}
	head := bytes.Clone(coded)
	key.decode(head, 0)
	n := vividasSize(head[len(mark):])
	isCorrect := func() bool { return string(head[:len(mark)]) == mark }
	if !isCorrect() || size > 0 && n != size {
		plain := []byte(mark)
		for shift := 28; shift > 0; shift -= 7 {
			if high := size >> shift; high != 0 {
				plain = append(plain, byte(high)|0x80)
			}
		}
		v.key = little.Uint32(coded) ^ little.Uint32(append(plain, 0, 0))
		key = &vividasKey{v.key, v.key}
		head = bytes.Clone(coded)
		key.decode(head, 0)
		if n = vividasSize(head[len(mark):]); !isCorrect() || n != size {
			return nil, fmt.Errorf("the key for a block is not known: %w", avutil.ErrInvalidData)
		}
	}
	if n < header {
		return nil, fmt.Errorf("a block has %d bytes: %w", n, avutil.ErrInvalidData)
	}
	rest, err := v.Bytes(int64(n - header))
	if err != nil {
		return nil, fmt.Errorf("a block is not complete: %w", avutil.ErrInvalidData)
	}
	key.decode(rest, 0)
	return append(head, rest...), nil
}

func (v *vividas) readPacket(p *avcodec.Packet) error {
	switch {
	case v.content == nil:
		return fmt.Errorf("the file has no block of packets: %w", avutil.ErrInvalidData)
	case v.content.EOF():
		return io.EOF
	case len(v.sounds) > 0:
		return v.readSound(p)
	}
	if v.packet >= len(v.packets) {
		if v.block+1 >= len(v.blocks) {
			return fmt.Errorf("the file has no more blocks: %w", avutil.ErrInvalidData)
		}
		v.block++
		if err := v.load(0); err != nil {
			return err
		}
		if len(v.packets) == 0 {
			return fmt.Errorf("a block has no packets: %w", avutil.ErrInvalidData)
		}
	}
	const isDelta = 0x80
	r, packet, block := v.content, v.packets[v.packet], v.blocks[v.block]
	end := r.Tell() + packet.size
	size := sevenBits(r)
	if !packet.onlyPicture {
		if v.tracks == 0 {
			return fmt.Errorf("a packet contains audio, but there is no audio stream: %w", avutil.ErrInvalidData)
		}
		sevenBits(r)
	}
	if size == 0 || size > math.MaxInt32 {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := r.ReadPacket(p, int(size)); err != nil {
		return err
	}
	p.Position += v.start + block.position
	p.PTS, p.Key = block.firstPacket+int64(v.packet), p.Data[0]&isDelta == 0
	if !packet.onlyPicture {
		if err := v.readSounds(end); err != nil {
			return err
		}
	}
	v.packet++
	return nil
}

// readSounds reads the list of the audio packets after a picture.
//
// Parameters:
//   - end: the position after the last audio packet.
func (v *vividas) readSounds(end int64) error {
	const most = 99
	r := v.content
	var starts []int
	for i := range most {
		start, samples := int(int32(sevenBits(r))), int(int32(sevenBits(r)))
		if i > 0 && start == 0 {
			break
		}
		if i > 0 {
			v.sounds[i-1].size = start - starts[i-1]
		}
		if start < 0 || i > 0 && start < starts[i-1] {
			return fmt.Errorf("the positions of the audio packets are not in order: %w", avutil.ErrInvalidData)
		}
		starts, v.sounds = append(starts, start), append(v.sounds, vividasSound{samplesSize: samples})
	}
	last := len(starts) - 1
	size := int(int32(end-r.Tell())) - starts[last]
	if size < 0 {
		v.sounds = nil
		return fmt.Errorf("the audio packets have too many bytes: %w", avutil.ErrInvalidData)
	}
	v.sounds[last].size = size
	return nil
}

// readSound reads the next audio packet.
//
// Parameters:
//   - p: receives the packet.
func (v *vividas) readSound(p *avcodec.Packet) error {
	sound, s := v.sounds[0], v.in.Streams[1]
	if err := v.content.ReadPacket(p, sound.size); err != nil {
		return err
	}
	v.sounds = v.sounds[1:]
	p.Position += v.start + v.blocks[v.block].position
	p.Stream, p.Key = s.Index, true
	p.PTS = avutil.RescaleTime(v.samples, avutil.Rational{Num: 1, Den: s.SampleRate}, s.TimeBase)
	v.samples += int64(sound.samplesSize / 2 / s.Layout.Channels)
	return nil
}

// seekBlock goes to the block with a picture. It has no effect if no block contains the picture.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
func (v *vividas) seekBlock(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	video := v.in.Streams[0]
	if s != video {
		time = avutil.RescaleTime(time, video.TimeBase, s.TimeBase) // As in FFmpeg. The correct direction is the opposite one.
	}
	for i, block := range v.blocks {
		if time < block.firstPacket || time >= block.firstPacket+int64(block.packets) {
			continue
		}
		v.block = i
		v.SeekTo(v.start + block.position)
		if err := v.load(0); err != nil {
			return err
		}
		if v.tracks > 0 {
			// The position of the first audio in the block is not known. One second is the usual difference.
			rate := v.in.Streams[1].SampleRate
			v.sounds = nil
			v.samples = avutil.RescaleTime(block.firstPacket, avutil.Rational{Num: rate, Den: 1}, video.TimeBase.Inverse()) + int64(rate)
		}
		return nil
	}
	return nil
}

// nullsoftTags contains the codes of the codecs. A number is a code that ends with a space.
var nullsoftTags = avformat.TagTables{avformat.ParseTags(`
vp3: 0x20335056 VP30 VP31
vp5: 0x20355056 VP50
vp6: 0x20365056 VP60 VP61 VP62
vp8: VP80
vp4: 0x20345056 VP40
mpeg4: XVID
h264: H264
rawvideo: RGB3
`), avformat.ParseTags(`
mp3: 0x2033504D
aac: 0x20434141 AACP 0x20564141 0x20424C56
speex: 0x20585053
pcm_u16le: 0x204D4350
`)}

// probeNullsoft examines the start of a file. The file can start at each position of a transmission.
//
// Parameters:
//   - name: the name of the file.
//   - data: the start of the file.
func probeNullsoft(name string, data []byte) int {
	const header, syncMark = 23, 0xBEEF
	start, score := audiofile.Head(data), 0
	if start.Has(0, "NSVf") || start.Has(0, "NSVs") {
		return avformat.ProbeScoreMax
	}
	for i := 1; ; i++ {
		next := bytes.Index(data[min(i, len(data)):], []byte("NSVs"))
		if next < 0 {
			break
		}
		i += next
		// If the subsequent chunk has its mark, the format is almost sure.
		video, audio := int(start.Number(little, i+19)&0xFFFFFF)>>4, int(start.Half(little, i+22))
		if end := i + header + audio + video + 1; end <= len(data)-2 && start.Half(little, end) == syncMark {
			return 4 * avformat.ProbeScoreMax / 5
		}
		score = avformat.ProbeScoreMax / 5
	}
	if strings.HasSuffix(strings.ToLower(name), ".nsv") {
		return avformat.ProbeScoreExtension
	}
	return score
}

// nullsoftState is the last mark that the program found.
type nullsoftState int

const (
	nullsoftUnknown    nullsoftState = iota // The program must find the next mark.
	nullsoftFileHeader                      // "NSVf"
	nullsoftHasIndex                        // The program read the header of the file.
	nullsoftSync                            // "NSVs"
	nullsoftHasFormat                       // The program read the header with the formats of the streams.
	nullsoftChunk                           // The mark of a chunk without such a header.
)

// nullsoft reads NSV files. The file is a sequence of chunks. Each chunk contains one picture and the audio for it.
type nullsoft struct {
	*file
	state        nullsoftState
	hasHeader    bool // The program found the header of the file.
	duration     int64
	positions    []uint32 // The positions of the key frames.
	times        []uint32 // Their times. It can be nil.
	video, audio *avformat.Stream
	fps          avutil.Rational
	offset       int64 // The difference between the audio and the picture in milliseconds.
	frame        int64
	ahead        [2]*avcodec.Packet // The picture and the audio of the last chunk, or nil.
}

const nullsoftTries = 300 // The number of marks that the program examines before it stops.

func openNullsoft(f *file) error {
	n := &nullsoft{file: f}
	f.read, f.seek = n.readPacket, n.seekKey
	for i := 0; i < nullsoftTries && len(f.in.Streams) == 0; i++ {
		if err := n.findMark(); err != nil {
			return err
		}
		var err error
		switch n.state {
		case nullsoftFileHeader:
			err = n.readFileHeader()
		case nullsoftSync:
			err = n.readFormats()
			i = nullsoftTries
		}
		if err != nil {
			return err
		}
	}
	if len(f.in.Streams) == 0 {
		return fmt.Errorf("the file has no streams: %w", avutil.ErrInvalidData)
	}
	return n.readChunk(true)
}

// findMark reads bytes until it finds a mark.
func (n *nullsoft) findMark() error {
	const most, syncMark = 500 << 10, 0xEFBE
	last := uint32(0)
	for range most {
		if n.EOF() {
			n.state = nullsoftUnknown
			return io.EOF
		}
		last = last<<8 | uint32(n.Byte())
		switch {
		case last&0xFFFF == syncMark:
			n.state = nullsoftChunk
			return nil
		case last == 'N'<<24|'S'<<16|'V'<<8|'f':
			n.state = nullsoftFileHeader
			return nil
		case last == 'N'<<24|'S'<<16|'V'<<8|'s':
			n.state = nullsoftSync
			return nil
		}
	}
	return fmt.Errorf("the file has no mark: %w", avutil.ErrInvalidData)
}

// readFileHeader reads the duration, the metadata and the index of the file.
func (n *nullsoft) readFileHeader() error {
	const least = 28
	n.state = nullsoftUnknown
	if n.hasHeader {
		return nil
	}
	n.hasHeader = true
	size := n.Uint32(little)
	if size < least {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	n.Skip(4) // The size of the file.
	n.duration = int64(n.Uint32(little))
	texts, entries, used := n.int32(), n.int32(), n.int32()
	var text []byte
	var err error
	if texts > 0 {
		text, err = n.Bytes(int64(texts))
	}
	if err != nil || n.EOF() {
		return fmt.Errorf("the header is not complete: %w", avutil.ErrInvalidData)
	}
	n.readTexts(text)
	for range used {
		if n.EOF() {
			return fmt.Errorf("the index is not complete: %w", avutil.ErrInvalidData)
		}
		n.positions = append(n.positions, n.Uint32(little)+size)
	}
	if used > 0 && entries > used && n.Tag() == "TOC2" {
		for range used {
			n.times = append(n.times, n.Uint32(little))
		}
	}
	n.SeekTo(int64(size))
	if n.EOF() {
		return fmt.Errorf("the header is not complete: %w", avutil.ErrInvalidData)
	}
	n.state = nullsoftHasIndex
	return nil
}

// readTexts reads the metadata. Each entry has the form key="value", and the character after "=" is the quotation mark.
//
// Parameters:
//   - text: the metadata.
func (n *nullsoft) readTexts(text []byte) {
	// cut returns the text before a character and the text after it. A zero byte ends the metadata.
	cut := func(text []byte, end byte) (before, after []byte, found bool) {
		before, after, found = bytes.Cut(text, []byte{end})
		return before, after, found && bytes.IndexByte(before, 0) < 0
	}
	for {
		text = bytes.TrimLeft(text, " ")
		if len(text) <= 2 {
			return
		}
		key, rest, found := cut(text, '=')
		if !found || len(rest) < 2 {
			return
		}
		value, rest, found := cut(rest[1:], rest[0])
		if !found {
			return
		}
		n.in.Metadata.Set(string(key), string(value))
		text = rest
	}
}

// nullsoftRate converts the code of a frame rate.
//
// Parameters:
//   - code: the code. A small number is the number of frames per second.
func nullsoftRate(code byte) avutil.Rational {
	const isFraction = 0x80
	if code&isFraction == 0 {
		return avutil.Rational{Num: int(code), Den: 1}
	}
	fps := avutil.Rational{Num: 1, Den: 1}
	if t := int(code&0x7F) >> 2; t < 16 {
		fps.Den = t + 1
	} else {
		fps.Num = t - 15
	}
	if code&1 != 0 {
		fps.Num *= 1000
		fps.Den *= 1001
	}
	fps.Num *= [4]int{30, 30, 25, 24}[code&3]
	return fps
}

// readFormats reads the header of a chunk with the formats of the streams. The first such header adds the streams.
func (n *nullsoft) readFormats() error {
	const none = "NONE"
	video, audio := n.Uint32(little), n.Uint32(little)
	width, height := n.half(), n.half()
	n.fps = nullsoftRate(n.Byte())
	n.offset = int64(int16(n.half()))
	n.state = nullsoftHasFormat
	if len(n.in.Streams) > 0 {
		return nil
	}
	none32 := little.Uint32([]byte(none))
	if num, den := int64(n.fps.Num), int64(n.fps.Den); video != none32 {
		s := n.addVideo(avformat.CodecFor(nullsoftTags[0], video), width, height, den, num)
		s.Tag, s.BitsPerCodedSample = video, 24
		s.Start, s.Duration = 0, avutil.Rescale(n.duration, num, 1000*den, avutil.RoundNearest)
		for i, position := range n.positions {
			time := int64(0)
			if n.times != nil {
				time = int64(n.times[i])
			} else {
				time = avutil.Rescale(int64(i)*n.duration/int64(len(n.positions)), num, 1000*den, avutil.RoundNearest)
			}
			s.AddEntry(avformat.IndexEntry{Position: int64(position), Time: time, Key: true})
		}
		n.video = s
	}
	if audio != none32 {
		s := n.in.AddStream(avcodec.Parameters{
			Type: avcodec.Audio, ID: avformat.CodecFor(nullsoftTags[1], audio), Tag: audio,
		}, avutil.Rational{Num: 1, Den: 90000})
		s.Code, s.Parsing = 1, avformat.ParseFull
		if audio == little.Uint32([]byte("AAV ")) {
			s.SampleRate = 44100
			s.Extradata = []byte("\x12\x00\x05\x08\x48\x00\x20\x00\xC6\x40\x04\x4C\x61\x76\x63\x56\xE5\x00\x00\x00")
		}
		s.SetTimeBase(64, 1, int64(n.fps.Num)*1000) // This unit can represent milliseconds and frames.
		s.Start, s.Duration = 0, n.duration*int64(n.fps.Num)
		n.audio = s
	}
	return nil
}

// readChunk reads the next chunk with a picture or audio.
//
// Parameters:
//   - isFirst: true for the first chunk. Its audio header completes the format of the audio stream.
func (n *nullsoft) readChunk(isFirst bool) error {
	if n.ahead[0] != nil || n.ahead[1] != nil {
		return nil
	}
	video, audio := uint32(0), 0
	for video == 0 && audio == 0 {
		if n.EOF() {
			return io.EOF
		}
		for i := 0; i < nullsoftTries && n.state < nullsoftSync; i++ {
			if err := n.findMark(); err != nil {
				return err
			}
		}
		if n.state == nullsoftSync {
			if err := n.readFormats(); err != nil {
				return err
			}
		}
		if n.state != nullsoftHasFormat && n.state != nullsoftChunk {
			return fmt.Errorf("the file has no chunk: %w", avutil.ErrInvalidData)
		}
		extras := n.Byte()
		video, audio = uint32(n.half())<<4|uint32(extras>>4), n.half()
		for range extras & 15 { // The extra data is a part of the picture.
			size := uint32(n.half()) + 6
			n.Skip(int64(size) - 2)
			if video < size {
				return fmt.Errorf("the extra data has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			video -= size
		}
		if n.EOF() {
			return io.EOF
		}
		if video == 0 && audio == 0 {
			n.state = nullsoftUnknown
		}
	}
	isKey := n.state == nullsoftHasFormat
	if n.video != nil {
		if video > 0 {
			if err := n.readAhead(n.video, int(video), n.frame, isKey); err != nil {
				return err
			}
		}
		n.frame++
	}
	if audio > 0 && n.audio != nil {
		if err := n.readSound(audio, isFirst, isKey); err != nil {
			return err
		}
	}
	n.state = nullsoftUnknown
	return nil
}

// readSound reads the audio of a chunk.
//
// Parameters:
//   - size: the number of bytes.
//   - isFirst: true for the first chunk.
//   - isKey: true if the chunk has a header with the difference between audio and picture.
func (n *nullsoft) readSound(size int, isFirst, isKey bool) error {
	const header = 4
	if size >= header && n.audio.Tag == little.Uint32([]byte("PCM ")) {
		bits, channels, rate := int(n.Byte()), int(n.Byte()), n.half()
		if channels == 0 || rate == 0 {
			return fmt.Errorf("the audio header has %d channels and the rate %d: %w", channels, rate, avutil.ErrInvalidData)
		}
		if size -= header; isFirst {
			n.audio.Parsing = avformat.ParseNone
			if bits/channels == 8 {
				n.audio.ID = pcm8
			}
			n.audio.Layout, n.audio.SampleRate = avutil.DefaultLayout(1), rate/4
		}
	}
	time := int64(avutil.NoTimestamp)
	if isKey && n.video != nil {
		time = (n.frame-1)*1000*int64(n.fps.Den) + n.offset*int64(n.fps.Num)
	}
	return n.readAhead(n.audio, size, time, isKey)
}

// readAhead reads a packet and keeps it for readPacket.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
//   - time: the decoding time.
//   - isKey: true if the packet is a key frame.
func (n *nullsoft) readAhead(s *avformat.Stream, size int, time int64, isKey bool) error {
	p := &avcodec.Packet{Stream: s.Index, PTS: avutil.NoTimestamp, DTS: time, Key: isKey}
	if err := n.ReadPacket(p, size); err != nil {
		return err
	}
	if len(p.Data) > 0 {
		n.ahead[s.Code] = p
	}
	return nil
}

func (n *nullsoft) readPacket(p *avcodec.Packet) error {
	if err := n.readChunk(false); err != nil {
		return err
	}
	for i, ahead := range n.ahead {
		if ahead != nil {
			*p, n.ahead[i] = *ahead, nil
			return nil
		}
	}
	return fmt.Errorf("a chunk has no packets: %w", avutil.ErrInvalidData)
}

// seekKey goes to a position in the index.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (n *nullsoft) seekKey(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	i, err := n.in.SeekIndex(s, time, flags)
	if err != nil {
		return err
	}
	if s == n.video {
		n.frame = s.Entries[i].Time
	}
	n.state = nullsoftUnknown
	return nil
}
