// The descriptors of MPEG-4 systems, which MP4 files and transport streams contain
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2002 Francois Revol <revol@free.fr>
// Copyright (c) 2006 Baptiste Coudurier <baptiste.coudurier@free.fr>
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

// Ported to Go from libavformat/isom.c in FFmpeg 9.1.

package isom

import (
	"bytes"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of the descriptors.
const (
	ObjectDescriptor        = 0x01
	InitialObjectDescriptor = 0x02
	StreamDescriptor        = 0x03
	DecoderConfig           = 0x04
	DecoderSpecific         = 0x05
	SyncLayerConfig         = 0x06
)

// ObjectTypes lists the numbers of the codecs in a decoder configuration. The first number of a codec is the usual one.
var ObjectTypes = avformat.ParseTags(`
mov_text: 0x08
mpeg4: 0x20
h264: 0x21
hevc: 0x23
vvc: 0x33
aac: 0x40
mp4als: 0x40
mpeg2video: 0x61 0x60 0x62 0x63 0x64 0x65
aac: 0x66 0x67 0x68
mp3: 0x69
mp2: 0x69
mpeg1video: 0x6A
mp3: 0x6B
mjpeg: 0x6C
png: 0x6D
jpeg2000: 0x6E
vc1: 0xA3
dirac: 0xA4
ac3: 0xA5
eac3: 0xA6
dts: 0xA9
opus: 0xAD
vp9: 0xB1
tscc2: 0xD0
evrc: 0xD1
vorbis: 0xDD
dvd_subtitle: 0xE0
qcelp: 0xE1
mpeg4systems: 0x01 0x02
`)

// ReadDescriptor reads the type and the size of a descriptor.
//
// Parameters:
//   - r: the reader. It is at the contents of the descriptor when the function ends.
func ReadDescriptor(r *avformat.Reader) (kind byte, size int) { return r.Byte(), ReadLength(r) }

// ReadLength reads a number that has 7 bits in each of a maximum of 4 bytes.
//
// Parameters:
//   - r: the reader.
func ReadLength(r *avformat.Reader) (length int) {
	for range 4 {
		c := r.Byte()
		length = length<<7 | int(c&0x7F)
		if c&0x80 == 0 {
			break
		}
	}
	return length
}

// ReadStreamHeader reads the start of the contents of a [StreamDescriptor].
//
// Parameters:
//   - r: the reader. It is at the first descriptor in the contents when the function ends.
//
// The result is the number of the stream.
func ReadStreamHeader(r *avformat.Reader) (code int) {
	code = int(r.Big16())
	flags := r.Byte()
	if flags&0x80 != 0 { // The stream depends on a different stream.
		r.Big16()
	}
	if flags&0x40 != 0 { // The stream is at a different address.
		r.Skip(int64(r.Byte()))
	}
	if flags&0x20 != 0 { // A different stream has the clock.
		r.Big16()
	}
	return code
}

// ReadStreamDescriptor reads the description of a stream, which is the contents of an esds box after the version.
//
// Parameters:
//   - r: the reader.
//   - stream: refer to [ReadDecoderConfig].
func ReadStreamDescriptor(r *avformat.Reader, stream *avcodec.Parameters) error {
	if kind, _ := ReadDescriptor(r); kind == StreamDescriptor {
		ReadStreamHeader(r)
	} else {
		r.Skip(2)
	}
	if kind, _ := ReadDescriptor(r); kind == DecoderConfig {
		return ReadDecoderConfig(r, stream)
	}
	return nil
}

// ReadDecoderConfig reads the contents of a [DecoderConfig] descriptor.
//
// Parameters:
//   - r: the reader.
//   - stream: the function sets the codec, the bit rate, the extradata, and the properties of AAC.
func ReadDecoderConfig(r *avformat.Reader, stream *avcodec.Parameters) error {
	object := r.Byte()
	r.Skip(8) // The type of the stream, the size of the buffer, and the largest bit rate.
	stream.BitRate = int64(r.Big32())
	if id := avformat.CodecFor(ObjectTypes, uint32(object)); id != avcodec.None {
		stream.ID = id
	}
	kind, size := ReadDescriptor(r)
	// MPEG-1 and MPEG-2 audio do not have a header.
	if kind != DecoderSpecific || object == 0x69 || object == 0x6B {
		return nil
	}
	if size == 0 {
		return fmt.Errorf("MPEG-4 descriptor: the header of the codec is empty: %w", avutil.ErrInvalidData)
	}
	var header avcodec.Packet
	defer header.Release()
	if err := r.ReadPacket(&header, size); err != nil || header.Corrupt {
		return fmt.Errorf("MPEG-4 descriptor: the header of the codec is not complete: %w", avutil.ErrInvalidData)
	}
	stream.Extradata = bytes.Clone(header.Data)
	if stream.ID == avcodec.AAC {
		return ReadAudioConfig(stream)
	}
	return nil
}

// ReadAudioConfig sets the properties of an MPEG-4 audio stream from its extradata.
//
// Parameters:
//   - stream: the stream.
func ReadAudioConfig(stream *avcodec.Parameters) error {
	c, err := mpeg4audio.Parse(stream.Extradata, true)
	if err != nil {
		return err
	}
	if c.Channels != stream.Layout.Channels {
		stream.Layout = avutil.ChannelLayout{Channels: c.Channels}
	}
	switch {
	case c.Object == mpeg4audio.PS && c.RateIndex < 3: // An old form of MP3 with many channels.
		stream.SampleRate = [3]int{44100, 48000, 32000}[c.RateIndex]
	case c.ExtensionRate != 0:
		stream.SampleRate = c.ExtensionRate
	default:
		stream.SampleRate = c.SampleRate
	}
	switch c.Object {
	case mpeg4audio.AACMain, mpeg4audio.AACLC, mpeg4audio.AACSSR, mpeg4audio.AACLTP, mpeg4audio.ERAACLC, mpeg4audio.ERAACLD,
		mpeg4audio.ERAACELD, mpeg4audio.USAC:
		stream.FrameSize = c.FrameLength
	}
	switch c.Object {
	case mpeg4audio.PS, mpeg4audio.Layer1, mpeg4audio.Layer2, mpeg4audio.Layer3:
		stream.ID = "mp3on4"
	case mpeg4audio.ALS:
		stream.ID = "mp4als"
	default:
		stream.ID = avcodec.AAC
	}
	return nil
}
