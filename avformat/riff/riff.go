// RIFF common functions and data
// Copyright (c) 2000 Fabrice Bellard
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

// Ported to Go from libavformat/riff.c, libavformat/riffdec.c and libavformat/riffenc.c in FFmpeg 9.1.

// Package riff contains the parts that the formats of the RIFF family have in common.
package riff

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are codes of codecs in a WAVE header.
const (
	TagPCM        = 0x0001
	tagFloat      = 0x0003
	tagAAC        = 0x00FF
	tagXMA        = 0x0165
	tagHEAAC      = 0x1610
	tagExtensible = 0xFFFE // The code is in a longer header.
)

// WaveCodec returns the codec for a code.
//
// Parameters:
//   - tag: the code from the header.
//   - bitsPerSample: the size of a sample from the header.
func WaveCodec(tag uint32, bitsPerSample int) avcodec.ID {
	byBytes := map[int]avcodec.ID{}
	switch id := avformat.CodecFor(AudioTags, tag); {
	case id == avcodec.PCMS16LE:
		byBytes = map[int]avcodec.ID{
			1: avcodec.PCMU8, 2: avcodec.PCMS16LE, 3: avcodec.PCMS24LE, 4: avcodec.PCMS32LE, 8: avcodec.PCMS64LE,
		}
	case id == avcodec.PCMF32LE:
		if bitsPerSample == 32 || bitsPerSample == 64 {
			byBytes = map[int]avcodec.ID{4: avcodec.PCMF32LE, 8: avcodec.PCMF64LE}
		}
	case id == "adpcm_ima_wav" && bitsPerSample == 8:
		return "adpcm_zork"
	default:
		return id
	}
	if id, ok := byBytes[(bitsPerSample+7)/8]; ok {
		return id
	}
	return avcodec.None
}

// extensibleBases lists the last 12 bytes of the identifiers that contain a code in their first 4 bytes.
var extensibleBases = []string{
	"\x00\x00\x10\x00\x80\x00\x00\xAA\x00\x38\x9B\x71",
	"\x21\x07\xD3\x11\x86\x44\xC8\xC1\xCA\x00\x00\x00", // Ambisonics.
	"\x00\x00\x00\x00\x00\x00\x10\x00\x80\x00\x00\xAA", // A usual error in files.
}

// identifiers lists the codecs that do not use a code.
var identifiers = []struct {
	codec      avcodec.ID
	identifier string
}{
	{"ac3", "\x2C\x80\x6D\xE0\x46\xDB\xCF\x11\xB4\xD1\x00\x80\x5F\x6C\xBB\xEA"},
	{"atrac3p", "\xBF\xAA\x23\xE9\x58\xCB\x71\x44\xA1\x19\xFF\xFA\x01\xE4\xCE\x62"},
	{"atrac9", "\xD2\x42\xE1\x47\xBA\x36\x8D\x4D\x88\xFC\x61\x65\x4F\x8C\x83\x6C"},
	{"eac3", "\xAF\x87\xFB\xA7\x02\x2D\xFB\x42\xA4\xD4\x05\xCD\x93\x84\x3B\xDD"},
	{"mp2", "\x2B\x80\x6D\xE0\x46\xDB\xCF\x11\xB4\xD1\x00\x80\x5F\x6C\xBB\xEA"},
	{"adpcm_agm", "\x82\xEC\x1F\x6A\xCA\xDB\x19\x45\xBD\xE7\x56\xD3\xB3\xEF\x98\x1D"},
	{"dfpwm", "\x3A\xC1\xFA\x38\x81\x1D\x43\x61\xA4\x0D\xCE\x53\xCA\x60\x7C\xD1"},
}

// CodecOfIdentifier returns the codec for an identifier of 16 bytes, or [avcodec.None].
//
// Parameters:
//   - identifier: the identifier.
//   - bitsPerSample: the size of the samples. The identifier of uncompressed audio does not contain it.
func CodecOfIdentifier(identifier string, bitsPerSample int) avcodec.ID {
	if base := extensibleBases[0]; strings.HasSuffix(identifier, base) {
		return WaveCodec(binary.LittleEndian.Uint32([]byte(identifier)), bitsPerSample)
	}
	for _, row := range identifiers {
		if row.identifier == identifier {
			return row.codec
		}
	}
	return avcodec.None
}

// IdentifierOf returns the identifier of 16 bytes for a codec, or an empty text if the codec has no code and no identifier.
//
// Parameters:
//   - id: the codec.
//   - codes: the codes of the codecs.
func IdentifierOf(id avcodec.ID, codes avformat.TagTables) string {
	for _, row := range identifiers {
		if row.codec == id {
			return row.identifier
		}
	}
	code, found := codes.Tag(id)
	if !found || code == 0 {
		return ""
	}
	return string(binary.LittleEndian.AppendUint32(nil, code)) + extensibleBases[0]
}

// CheckStartCode examines a packet with H.264 video. The packets must start with a start code. If the first packet does not have it,
// the result is an error. For other packets, there is only a warning.
//
// Parameters:
//   - p: the packet.
//   - isFirst: true for the first packet of the stream.
//   - warn: a function that gets messages about problems.
func CheckStartCode(p *avcodec.Packet, isFirst bool, warn func(string)) error {
	const message = "the h264 packet has no start code"
	switch {
	case len(p.Data) >= 5 && nal.HasStartCode(p.Data):
	case isFirst:
		return fmt.Errorf("%s. The bitstream filter h264_mp4toannexb can correct it: %w", message, avutil.ErrInvalidData)
	default:
		warn(message)
	}
	return nil
}

// ReadWaveHeader reads a WAVEFORMAT structure, which is the contents of a "fmt " chunk.
//
// Parameters:
//   - r: the reader, at the start of the structure.
//   - size: the number of bytes in the structure.
//   - order: the byte order of the numbers.
//   - warn: a function that gets messages about problems.
func ReadWaveHeader(r *avformat.Reader, size int64, order binary.ByteOrder, warn func(string)) (avcodec.Parameters, error) {
	p := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.None}
	if size < 14 {
		return p, fmt.Errorf("WAVE header with less than 14 bytes: %w", avutil.ErrInvalidData)
	}
	channels, big := 0, order == binary.ByteOrder(binary.BigEndian)
	tag := uint32(r.Uint16(order))
	isXMA := tag == tagXMA && !big
	if !isXMA {
		channels = int(r.Uint16(order))
		p.SampleRate = int(int32(r.Uint32(order)))
		p.BitRate = int64(r.Uint32(order)) * 8
		p.BlockAlign = int(r.Uint16(order))
	}
	p.BitsPerCodedSample = 8
	if size > 14 {
		p.BitsPerCodedSample = int(r.Uint16(order))
	}
	if tag != tagExtensible {
		p.Tag = tag
		p.ID = WaveCodec(tag, p.BitsPerCodedSample)
	}
	var err error
	switch {
	case isXMA && size >= 32:
		channels, err = readXMA(r, int(size-4), &p)
	case !isXMA && size >= 18:
		if big {
			return p, fmt.Errorf("extended WAVE header with big-endian numbers: %w", avutil.ErrUnsupported)
		}
		err = readExtension(r, size-18, tag, &p, warn)
	}
	if err != nil {
		return p, err
	}
	if p.SampleRate <= 0 {
		return p, fmt.Errorf("invalid sample rate %d: %w", p.SampleRate, avutil.ErrInvalidData)
	}
	switch {
	case p.ID == "aac_latm":
		channels, p.SampleRate = 0, 0 // The header has the values before the spectral band replication.
	case p.ID == "adpcm_g726":
		p.BitsPerCodedSample = int(p.BitRate / int64(p.SampleRate))
	case p.ID == "adpcm_rhetorex" && p.BitsPerCodedSample == 3:
		p.SampleRate = p.SampleRate * 3 / 4
	}
	if p.Layout.Channels != channels {
		p.Layout = avutil.ChannelLayout{Channels: channels}
	}
	if want := constantBitRate(&p); want != 0 && p.BitRate/8 != want/8 {
		warn(fmt.Sprintf("the header gives %d bytes per second, but the other fields give %d; using the second value", p.BitRate/8, want/8))
		p.BitRate = want
	}
	return p, nil
}

// readXMA reads the header of the codec XMA.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
//   - p: the format that the function completes.
//
// The result is the number of channels.
func readXMA(r *avformat.Reader, size int, p *avcodec.Parameters) (channels int, err error) {
	p.Extradata = make([]byte, size)
	if r.Read(p.Extradata) < size {
		return 0, avutil.ErrInvalidData
	}
	streams := int(binary.LittleEndian.Uint16(p.Extradata[4:]))
	p.SampleRate = int(int32(binary.LittleEndian.Uint32(p.Extradata[12:])))
	if size < 8+streams*20 {
		return 0, avutil.ErrInvalidData
	}
	for i := range streams {
		channels += int(p.Extradata[8+i*20+17])
	}
	return channels, nil
}

// readExtension reads the fields after the first 16 bytes of a WAVEFORMATEX structure.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes after the field with the size of the extension.
//   - tag: the code of the codec.
//   - p: the format that the function completes.
//   - warn: a function that gets messages about problems.
func readExtension(r *avformat.Reader, size int64, tag uint32, p *avcodec.Parameters, warn func(string)) error {
	extra := min(size, int64(r.Uint16(binary.LittleEndian)))
	switch {
	case extra >= 22 && tag == tagExtensible:
		readExtensible(r, p, warn)
		extra -= 22
		size -= 22
	case extra >= 12 && tag == tagHEAAC:
		if r.Uint16(binary.LittleEndian) == 3 {
			p.ID = "aac_latm"
		}
		r.Skip(2)
		if kind := r.Uint16(binary.LittleEndian); kind != 0 {
			return fmt.Errorf("AAC header of type %d: %w", kind, avutil.ErrUnsupported)
		}
		r.Skip(6)
		extra -= 12
		size -= 12
	}
	if extra > 0 {
		p.Extradata = make([]byte, extra)
		if r.Read(p.Extradata) < len(p.Extradata) {
			return avutil.ErrInvalidData
		}
		size -= extra
	}
	// The structure can have unknown data at the end.
	r.Skip(size)
	return nil
}

// readExtensible reads the additional fields of a WAVEFORMATEXTENSIBLE structure.
//
// Parameters:
//   - r: the reader.
//   - p: the format that the function completes.
//   - warn: a function that gets messages about problems.
func readExtensible(r *avformat.Reader, p *avcodec.Parameters, warn func(string)) {
	if valid := int(r.Uint16(binary.LittleEndian)); valid != 0 {
		p.BitsPerCodedSample = valid
	}
	p.Layout = avutil.LayoutFromMask(uint64(r.Uint32(binary.LittleEndian)))
	var identifier [16]byte
	r.Read(identifier[:])
	if slices.Contains(extensibleBases, string(identifier[4:])) {
		p.Tag = binary.LittleEndian.Uint32(identifier[:])
		p.ID = WaveCodec(p.Tag, p.BitsPerCodedSample)
		return
	}
	for _, row := range identifiers {
		if row.identifier == string(identifier[:]) {
			p.ID = row.codec
			return
		}
	}
	warn(fmt.Sprintf("unknown WAVE subformat %x", identifier))
}

// constantBitRate returns the correct bit rate, or zero if the codec does not have blocks of a constant size.
//
// Parameters:
//   - p: the format from the header.
func constantBitRate(p *avcodec.Parameters) int64 {
	if p.Layout.Channels <= 0 || p.BlockAlign <= 0 {
		return 0
	}
	if p.ID == "adpcm_ms" || p.ID == "adpcm_ima_wav" {
		if samples := p.SamplesIn(p.BlockAlign); samples > 0 {
			return 8 * int64(p.SampleRate) * int64(p.BlockAlign) / samples
		}
		return 0
	}
	if !strings.HasPrefix(string(p.ID), "pcm_") || p.ID.BitsPerSample() == 0 || p.BlockAlign != (p.BitsPerCodedSample+7)/8*p.Layout.Channels {
		return 0
	}
	return int64(p.SampleRate) * int64(p.BlockAlign) * 8
}

// WaveOptions changes the result of [WriteWaveHeader].
type WaveOptions struct {
	NoChannelMask bool // Do not write the layout of the channels.
	Extended      bool // Write the size of the extension also if there is no extension.
	Unofficial    bool // Write a layout with channels that the standard does not have.
	Warn          func(message string)
}

// noSampleSize lists the codecs that have the value zero as the number of bits for each sample.
var noSampleSize = []avcodec.ID{"atrac3", "g723_1", "g728", "mp2", "mp3", "gsm_ms"}

// WriteWaveHeader writes a WAVEFORMAT structure, which is the contents of a "fmt " chunk.
//
// Parameters:
//   - w: the writer.
//   - p: the format of the stream. Its field Tag must contain the code of the codec.
//   - options: the options.
func WriteWaveHeader(w *avformat.Writer, p *avcodec.Parameters, options WaveOptions) error {
	if p.Tag == 0 || p.Tag > 0xFFFF || p.ID == "adpcm_swf" && p.BlockAlign == 0 {
		return fmt.Errorf("codec %s not supported in WAVE format", p.ID)
	}
	samples := p.SamplesIn(p.BlockAlign)
	sampleBits := p.ID.BitsPerSample()
	if slices.Contains(noSampleSize, p.ID) {
		sampleBits = 0
	} else if sampleBits == 0 {
		if sampleBits = p.BitsPerCodedSample; sampleBits == 0 {
			sampleBits = 16
		}
	}
	if p.BitsPerCodedSample != 0 && p.BitsPerCodedSample != sampleBits {
		options.Warn(fmt.Sprintf("the stream has %d bits for each sample, but the header gives %d", p.BitsPerCodedSample, sampleBits))
	}
	blockAlign := waveBlockAlign(p, sampleBits)
	byteRate := p.BitRate / 8
	switch p.ID {
	case avcodec.PCMU8, avcodec.PCMS16LE, avcodec.PCMS24LE, avcodec.PCMS32LE, avcodec.PCMF32LE, avcodec.PCMF64LE:
		byteRate = int64(p.SampleRate) * int64(blockAlign)
	case "g723_1":
		byteRate = 800
	case "adpcm_ms", "adpcm_ima_wav":
		if samples <= 0 {
			return fmt.Errorf("invalid block size for %s", p.ID)
		}
		byteRate = int64(p.SampleRate) * int64(blockAlign) / samples
	}
	// A short header is sufficient for the usual mono and stereo formats.
	usualLayout := p.Layout.Mask == 0 || p.Layout == avutil.Mono || p.Layout == avutil.Stereo
	hasIdentifier := p.ID == "eac3" || p.ID == "dfpwm"
	extensible := !usualLayout || p.SampleRate > 48000 || hasIdentifier || p.ID.BitsPerSample() > 16 && p.Tag != tagFloat

	tag := uint16(p.Tag)
	if extensible {
		tag = tagExtensible
	}
	w.Uint16(tag)
	w.Uint16(uint16(p.Layout.Channels))
	w.Uint32(uint32(p.SampleRate))
	w.Uint32(uint32(byteRate))
	w.Uint16(uint16(blockAlign))
	w.Uint16(uint16(sampleBits))

	extension := waveExtension(p, samples)
	switch {
	case extensible:
		w.Uint16(uint16(len(extension) + 22))
		w.Uint16(uint16(sampleBits))
		mask := uint32(0)
		if !options.NoChannelMask && (options.Unofficial || bits.Len64(p.Layout.Mask) <= 18) { // The standard has 18 loudspeakers.
			mask = uint32(p.Layout.Mask)
		}
		w.Uint32(mask)
		if hasIdentifier {
			w.WriteString(IdentifierOf(p.ID, nil))
		} else {
			w.Uint32(p.Tag)
			w.WriteString(extensibleBases[0])
		}
	case p.Tag == tagHEAAC:
		w.Uint16(uint16(len(p.Extradata) + 12))
		payload := uint16(0)
		if len(p.Extradata) == 0 {
			payload = 1 // The packets have ADTS headers.
		}
		w.Uint16(payload)
		w.Uint16(0xFE) // The profile is not known.
		w.Zeros(8)
	case p.Tag == tagAAC && len(p.Extradata) == 0:
		return fmt.Errorf("AAC with ADTS headers needs the tag %#x", tagHEAAC)
	case options.Extended || p.Tag != TagPCM || len(extension) > 0:
		w.Uint16(uint16(len(extension)))
	}
	w.Write(extension)
	if len(extension)%2 != 0 {
		w.Zeros(1)
	}
	return nil
}

// waveBlockAlign returns the number of bytes that belong together.
//
// Parameters:
//   - p: the format of the stream.
//   - sampleBits: the number of bits for each sample in the header.
func waveBlockAlign(p *avcodec.Parameters, sampleBits int) int {
	switch p.ID {
	case "mp2":
		return int((144*p.BitRate-1)/int64(p.SampleRate)) + 1
	case "mp3":
		if p.SampleRate <= (24000+32000)/2 {
			return 576
		}
		return 2 * 576
	case "ac3":
		return 3840 // The largest size of a frame.
	case "aac":
		return 768 * p.Layout.Channels // The largest size of a frame.
	case "g723_1":
		return 24
	}
	if p.BlockAlign != 0 {
		return p.BlockAlign
	}
	return sampleBits * p.Layout.Channels / int(avutil.GCD(8, int64(sampleBits)))
}

// waveExtension returns the data that belongs to the codec.
//
// Parameters:
//   - p: the format of the stream.
//   - samples: the number of samples in a block, or zero.
func waveExtension(p *avcodec.Parameters, samples int64) []byte {
	numbers := avformat.NewMemoryWriter()
	switch p.ID {
	case "mp3":
		numbers.Uint16(1)    // The identifier.
		numbers.Uint32(2)    // The flags.
		numbers.Uint16(1152) // The size of a block.
		numbers.Uint16(1)    // The number of frames in a block.
		numbers.Uint16(1393) // The delay of the codec.
	case "mp2":
		numbers.Uint16(2) // The layer.
		numbers.Uint32(uint32(p.BitRate))
		mode := uint16(8)
		if p.Layout.Channels == 2 {
			mode = 1
		}
		numbers.Uint16(mode)
		numbers.Uint16(0)  // The extension of the mode.
		numbers.Uint16(1)  // The emphasis.
		numbers.Uint16(16) // The flags.
		numbers.Uint64(0)  // The time.
	case "g723_1":
		// The usual codec on Windows needs these values.
		numbers.Uint32(0x9ACE0002)
		numbers.Uint32(0xAEA2F732)
		numbers.Uint16(0xACDE)
	case "gsm_ms", "adpcm_ima_wav":
		numbers.Uint16(uint16(samples))
	default:
		return p.Extradata
	}
	return numbers.Contents()
}

// bitmapHeaderSize is the number of bytes of a BITMAPINFOHEADER structure.
const bitmapHeaderSize = 40

// BitmapHeader is the information in a BITMAPINFOHEADER structure.
type BitmapHeader struct {
	Size          uint32
	Width, Height int
	BitsPerPixel  int
	Tag           uint32
}

// ReadBitmapHeader reads a BITMAPINFOHEADER structure.
//
// Parameters:
//   - r: the reader.
func ReadBitmapHeader(r *avformat.Reader) (h BitmapHeader) {
	h.Size = r.Uint32(binary.LittleEndian)
	h.Width = int(int32(r.Uint32(binary.LittleEndian)))
	h.Height = int(int32(r.Uint32(binary.LittleEndian)))
	r.Uint16(binary.LittleEndian)
	h.BitsPerPixel = int(r.Uint16(binary.LittleEndian))
	h.Tag = r.Uint32(binary.LittleEndian)
	for range 5 { // The size of the image, the resolution, and the numbers of colors.
		r.Uint32(binary.LittleEndian)
	}
	return h
}

// BitmapOptions changes the result of [WriteBitmapHeader].
type BitmapOptions struct {
	NoPalette   bool // The format is not AVI, thus the header has no color table and no padding.
	NoExtradata bool
	Flipped     bool // The first row of an RGB picture is the bottom row.
}

// WriteBitmapHeader writes a BITMAPINFOHEADER structure and the extradata.
//
// Parameters:
//   - w: the writer.
//   - p: the format of the stream.
//   - options: the options.
func WriteBitmapHeader(w *avformat.Writer, p *avcodec.Parameters, options BitmapOptions) {
	extradata, bottomUp := bytes.CutSuffix(p.Extradata, []byte("BottomUp\x00"))
	format := p.PixelFormat
	if format == avutil.PixelNone && p.BitsPerCodedSample == 1 {
		format = avutil.PixelFormatMONOWHITE
	}
	palette := !options.NoPalette &&
		(format == avutil.PixelFormatPAL8 || format == avutil.PixelFormatMONOWHITE || format == avutil.PixelFormatMONOBLACK)
	size := bitmapHeaderSize
	if !options.NoExtradata && !palette {
		size += len(extradata)
	}
	w.Uint32(uint32(size))
	w.Uint32(uint32(p.Width))
	height := p.Height
	if p.Tag == 0 && !bottomUp && !options.Flipped {
		height = -height // The first row is the top row.
	}
	w.Uint32(uint32(height))
	w.Uint16(1) // The number of planes.
	depth := p.BitsPerCodedSample
	if depth == 0 {
		depth = 24
	}
	w.Uint16(uint16(depth))
	tag, colors := p.Tag, 0
	if p.ID == "msrle" {
		tag = 1 // Windows 95 needs this code and no number of colors.
	} else if palette {
		colors = 1 << p.BitsPerCodedSample
	}
	w.Uint32(tag)
	w.Uint32(uint32((p.Width*p.Height*depth + 7) / 8))
	w.Uint64(0) // The resolution.
	w.Uint32(uint32(colors))
	w.Uint32(0)
	switch {
	case options.NoExtradata:
	case len(p.Extradata) > 0:
		w.Write(extradata)
		if !options.NoPalette && len(extradata)%2 != 0 {
			w.Zeros(1)
		}
	case palette:
		for i := range 1 << p.BitsPerCodedSample {
			color := uint32(0)
			if i == 0 && format == avutil.PixelFormatMONOWHITE || i == 1 && format == avutil.PixelFormatMONOBLACK {
				color = 0xFFFFFF
			}
			w.Uint32(color)
		}
	}
}

// StartChunk writes the header of a chunk. The result is the position of the contents.
//
// Parameters:
//   - w: the writer.
//   - tag: the identifier, which has 4 characters.
func StartChunk(w *avformat.Writer, tag string) int64 {
	w.WriteString(tag)
	w.Uint32(math.MaxUint32) // This shows that the size is not known.
	return w.Tell()
}

// EndChunk writes the size of a chunk into its header. It makes the total size even.
//
// Parameters:
//   - w: the writer, at the end of the contents.
//   - start: the result of [StartChunk].
func EndChunk(w *avformat.Writer, start int64) {
	end := w.Tell()
	if end%2 != 0 {
		w.Zeros(1)
	}
	next := w.Tell()
	w.SeekTo(start - 4)
	w.Uint32(uint32(end - start))
	w.SeekTo(next)
}
