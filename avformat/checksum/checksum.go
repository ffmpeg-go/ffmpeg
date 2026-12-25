// Muxers that write checksums
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/crcenc.c, libavformat/framecrcenc.c, libavformat/hashenc.c, libavformat/framehash.c and libavutil/hash.c in FFmpeg 9.1.

// Package checksum contains the muxers that write checksums of the packets. They are for tests: two programs have the
// same output if their checksums are equal.
package checksum

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"hash"
	"hash/adler32"
	"hash/crc32"
	"maps"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	avadler32 "github.com/ffmpeg-go/ffmpeg/avutil/adler32"
)

// softwareName is the name of the program in the header. It has the same contents as in FFmpeg, because the port must
// make the same files.
const softwareName = "Lavf63.16.100"

// algorithms contains the hash functions that a user can select. The names are the same as in FFmpeg.
var algorithms = map[string]func() hash.Hash{
	"MD5": md5.New, "SHA160": sha1.New, "SHA224": sha256.New224, "SHA256": sha256.New, "SHA384": sha512.New384,
	"SHA512": sha512.New, "SHA512/224": sha512.New512_224, "SHA512/256": sha512.New512_256,
	"CRC32":   func() hash.Hash { return crc32.NewIEEE() },
	"adler32": func() hash.Hash { return adler32.New() },
}

func init() {
	register := func(name, longName string, newMuxer func(*avformat.Output, *avutil.Options) (avformat.Muxer, error), options ...string) {
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: name, LongName: longName, Options: options},
			AudioCodec: avcodec.PCMS16LE, VideoCodec: avcodec.RawVideo,
			VariableRate: true, EqualTimes: true, NoTimestamps: name == "crc", New: newMuxer,
		})
	}
	register("crc", "CRC testing", newCRC)
	register("framecrc", "framecrc testing", newFrameCRC)
	register("hash", "Hash testing", newFileHash("sha256"), "hash")
	register("md5", "MD5 testing", newFileHash("md5"), "hash")
	register("streamhash", "Per-stream hash testing", newStreamHash, "format_version", "hash")
	register("framehash", "Per-frame hash testing", newFrameHash("sha256"), "format_version", "hash")
	register("framemd5", "Per-frame MD5 testing", newFrameHash("md5"), "format_version", "hash")
}

// crc writes one Adler-32 checksum of all packets.
type crc struct {
	avformat.RawMuxer
	hash.Hash32
}

// newCRC makes the muxer crc.
//
// Parameters:
//   - out: the output.
func newCRC(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &crc{avformat.RawMuxer{Out: out}, adler32.New()}, nil
}

// WritePacket adds a packet to the checksum.
func (m *crc) WritePacket(p *avcodec.Packet) error {
	m.Write(p.Data)
	return nil
}

// WriteTrailer writes the checksum.
func (m *crc) WriteTrailer() error {
	m.Out.Writer.Printf("CRC=0x%08x\n", m.Sum32())
	return nil
}

// writeStreams writes the part of the header that describes the streams.
//
// Parameters:
//   - out: the output.
func writeStreams(out *avformat.Output) {
	w := out.Writer
	if !out.BitExact {
		w.Printf("#software: %s\n", softwareName)
	}
	for i, s := range out.Streams {
		w.Printf("#tb %d: %s\n#media_type %d: %s\n#codec_id %d: %s\n", i, s.TimeBase, i, s.Type, i, s.ID)
		switch s.Type {
		case avcodec.Audio:
			w.Printf("#sample_rate %d: %d\n#channel_layout_name %d: %s\n", i, s.SampleRate, i, s.Layout)
		case avcodec.Video:
			aspect := s.SampleAspect
			if aspect.Num == 0 {
				aspect.Den = 1
			}
			w.Printf("#dimensions %d: %dx%d\n#sar %d: %s\n", i, s.Width, s.Height, i, aspect)
		}
	}
}

// frameCRC writes one line with an Adler-32 checksum for each packet.
type frameCRC struct{ avformat.RawMuxer }

// newFrameCRC makes the muxer framecrc.
//
// Parameters:
//   - out: the output.
func newFrameCRC(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &frameCRC{avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader describes the streams.
func (m *frameCRC) WriteHeader() error {
	for i, s := range m.Out.Streams {
		if len(s.Extradata) > 0 {
			m.Out.Writer.Printf("#extradata %d: %8d, 0x%08x\n", i, len(s.Extradata), avadler32.Update(0, s.Extradata))
		}
	}
	writeStreams(m.Out)
	return nil
}

// WritePacket writes the line for a packet.
func (m *frameCRC) WritePacket(p *avcodec.Packet) error {
	w := m.Out.Writer
	w.Printf("%d, %10d, %10d, %8d, %8d, 0x%08x", p.Stream, p.DTS, p.PTS, p.Duration, len(p.Data), avadler32.Update(0, p.Data))
	const key, corrupt = 1, 2 // The flags have the same values as in FFmpeg.
	flags := 0
	if p.Key {
		flags |= key
	}
	if p.Corrupt {
		flags |= corrupt
	}
	if flags != key {
		w.Printf(", F=0x%0X", flags)
	}
	w.Printf("\n")
	return nil
}

// checksum is a hash function with its name.
type checksum struct {
	hash.Hash
	name string
}

// newChecksum makes the checksum that the option hash selects.
//
// Parameters:
//   - options: the private options.
//   - usual: the default algorithm.
func newChecksum(options *avutil.Options, usual string) checksum {
	name := options.String("hash", usual)
	for known, newHash := range algorithms {
		if strings.EqualFold(name, known) {
			return checksum{newHash(), known}
		}
	}
	return avutil.Option(options, "hash", checksum{}, func(string) (checksum, error) {
		return checksum{}, fmt.Errorf("%q is not one of %v", name, slices.Sorted(maps.Keys(algorithms)))
	})
}

// of returns the hash value of a text.
//
// Parameters:
//   - data: the bytes.
func (c checksum) of(data []byte) string {
	c.Reset()
	c.Write(data)
	return fmt.Sprintf("%x", c.Sum(nil))
}

// fileHash writes one hash value of all packets.
type fileHash struct {
	avformat.RawMuxer
	checksum
}

// newFileHash returns the function that makes the muxer hash or md5.
//
// Parameters:
//   - usual: the default algorithm.
func newFileHash(usual string) func(*avformat.Output, *avutil.Options) (avformat.Muxer, error) {
	return func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
		return &fileHash{avformat.RawMuxer{Out: out}, newChecksum(options, usual)}, nil
	}
}

// WritePacket adds a packet to the hash value.
func (m *fileHash) WritePacket(p *avcodec.Packet) error {
	m.Write(p.Data)
	return nil
}

// WriteTrailer writes the hash value.
func (m *fileHash) WriteTrailer() error {
	m.Out.Writer.Printf("%s=%x\n", m.name, m.Sum(nil))
	return nil
}

// described is the part that the muxers with a header have in common.
type described struct {
	avformat.RawMuxer
	version int
}

// newDescribed reads the version of the format.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newDescribed(out *avformat.Output, options *avutil.Options) described {
	return described{avformat.RawMuxer{Out: out}, options.Int("format_version", 2, 1, 2)}
}

// writeHeader writes the header.
//
// Parameters:
//   - contents: the type of the checksums.
//   - columns: the names of the columns.
//   - c: the hash function.
func (m *described) writeHeader(contents, columns string, c checksum) {
	w := m.Out.Writer
	w.Printf("#format: %s checksums\n#version: %d\n#hash: %s\n", contents, m.version, c.name)
	for i, s := range m.Out.Streams {
		if len(s.Extradata) > 0 {
			w.Printf("#extradata %d, %31d, %s\n", i, len(s.Extradata), c.of(s.Extradata))
		}
	}
	writeStreams(m.Out)
	w.Printf("%s\n", columns)
}

// streamHash writes one hash value for each stream.
type streamHash struct {
	described
	hashes []checksum
	sizes  []int64
}

// newStreamHash makes the muxer streamhash.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newStreamHash(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &streamHash{described: newDescribed(out, options), sizes: make([]int64, len(out.Streams))}
	for range out.Streams {
		m.hashes = append(m.hashes, newChecksum(options, "sha256"))
	}
	return m, nil
}

// WriteHeader describes the streams.
func (m *streamHash) WriteHeader() error {
	if m.version > 1 {
		m.writeHeader("stream", "#stream#, size, hash", m.hashes[0])
		m.hashes[0].Reset()
	}
	return nil
}

// WritePacket adds a packet to the hash value of its stream.
func (m *streamHash) WritePacket(p *avcodec.Packet) error {
	m.hashes[p.Stream].Write(p.Data)
	m.sizes[p.Stream] += int64(len(p.Data))
	return nil
}

// WriteTrailer writes the hash values.
func (m *streamHash) WriteTrailer() error {
	for i, c := range m.hashes {
		if m.version > 1 {
			m.Out.Writer.Printf("%d, %11d, %x\n", i, m.sizes[i], c.Sum(nil))
		} else {
			m.Out.Writer.Printf("%d,%c,%s=%x\n", i, m.Out.Streams[i].Type.String()[0], c.name, c.Sum(nil))
		}
	}
	return nil
}

// frameHash writes one line with a hash value for each packet.
type frameHash struct {
	described
	checksum
}

// newFrameHash returns the function that makes the muxer framehash or framemd5.
//
// Parameters:
//   - usual: the default algorithm.
func newFrameHash(usual string) func(*avformat.Output, *avutil.Options) (avformat.Muxer, error) {
	return func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
		return &frameHash{newDescribed(out, options), newChecksum(options, usual)}, nil
	}
}

// WriteHeader describes the streams.
func (m *frameHash) WriteHeader() error {
	m.writeHeader("frame", "#stream#, dts,        pts, duration,     size, hash", m.checksum)
	return nil
}

// WritePacket writes the line for a packet.
func (m *frameHash) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Printf("%d, %10d, %10d, %8d, %8d, %s\n", p.Stream, p.DTS, p.PTS, p.Duration, len(p.Data), m.of(p.Data))
	return nil
}
