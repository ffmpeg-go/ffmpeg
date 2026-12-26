// Audio streams without a container
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavformat/adxdec.c, libavformat/g722.c, libavformat/g726.c and libavformat/rawenc.c in FFmpeg 9.1.

// Package rawaudio contains the demuxers and the muxers for files that contain only the packets of one audio
// codec, sometimes after a short header. The codecs are those of telephones, Bluetooth devices, game consoles and digital
// television.
package rawaudio

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/adx"
	"github.com/avsuite-go/ffmpeg/avcodec/g722"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	adxFormat := avformat.Descriptor{Name: "adx", LongName: "CRI ADX", Extensions: []string{"adx"}}
	registerMuxer(adxFormat, adx.ID, func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
		return &adxMuxer{avformat.RawMuxer{Out: out}}, nil
	})
	adxFormat.Options = raw.Options
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: adxFormat, Probe: probeADX, GenericIndex: true, Open: openADX,
	})

	registerMuxer(
		avformat.Descriptor{Name: "g722", LongName: "raw G.722", Extensions: []string{"g722"}},
		g722.ID, avformat.NewRawMuxer,
	)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "g722", LongName: "raw G.722", Extensions: []string{"g722", "722"}, Options: raw.Options,
		},
		GenericIndex: true, Open: openG722,
	})

	registerLossless("mlp", "raw MLP", "mlp", syncMLP)
	registerLossless("truehd", "raw TrueHD", "thd", syncTrueHD)

	for _, d := range []struct{ name, order, demuxerAlignment, muxerAlignment string }{
		{"g726", "big-endian", "left aligned", "left-justified"},
		{"g726le", "little-endian", "right aligned", "right-justified"},
	} {
		id := avcodec.ID("adpcm_" + d.name)
		longName := func(alignment string) string { return fmt.Sprintf(`raw %s G.726 ("%s")`, d.order, alignment) }
		registerMuxer(avformat.Descriptor{Name: d.name, LongName: longName(d.muxerAlignment)}, id, avformat.NewRawMuxer)
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{
				Name: d.name, LongName: longName(d.demuxerAlignment), Options: []string{"code_size", "sample_rate"},
			},
			Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
				return openG726(in, options, id)
			},
		})
	}
}

// registerMuxer adds a muxer for one codec.
//
// Parameters:
//   - d: the names of the format.
//   - id: the codec.
//   - create: makes the muxer.
func registerMuxer(d avformat.Descriptor, id avcodec.ID, create func(*avformat.Output, *avutil.Options) (avformat.Muxer, error)) {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: id, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: create,
	})
}

// blockDemuxer reads blocks of a constant size.
type blockDemuxer struct {
	in   *avformat.Input
	size int
}

// ReadPacket implements [avformat.Demuxer].
func (d *blockDemuxer) ReadPacket(p *avcodec.Packet) error { return d.in.Reader.ReadPacket(p, d.size) }

// openG722 makes a demuxer for G.722.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openG722(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const rate = 16000
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: g722.ID, SampleRate: rate, Layout: avutil.DefaultLayout(1), BitsPerCodedSample: 4,
	}, avutil.Rational{Num: 1, Den: rate})
	demuxer := raw.New(in, s, options)
	s.Parsing = avformat.ParseNone
	return demuxer, options.Err()
}

// openG726 makes a demuxer for G.726.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - id: the codec, which gives the order of the bits.
func openG726(in *avformat.Input, options *avutil.Options, id avcodec.ID) (avformat.Demuxer, error) {
	const packetSize = 1020 // This is a multiple of each number of bits.
	bits := options.Int("code_size", 4, 2, 5)
	in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: id, SampleRate: options.Int("sample_rate", 8000, 0, math.MaxInt32),
		Layout: avutil.ChannelLayout{Channels: 1}, BitsPerCodedSample: bits, BitRate: int64(bits) * 8000,
	}, avutil.Rational{Num: 1, Den: 90000})
	return &blockDemuxer{in, packetSize}, options.Err()
}

// These are the values in the header of an ADX file.
const (
	adxSignature   = "(c)CRI"
	shortestADX    = 12
	encodingADX    = 3
	encodingAHX    = 16
	blocksInPacket = 128
)

// probeADX examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probeADX(start []byte) int {
	if len(start) < 4 || binary.BigEndian.Uint16(start) != adx.Signature {
		return 0
	}
	offset := int(binary.BigEndian.Uint16(start[2:]))
	if offset < 8 || offset > len(start)-4 || string(start[offset-2:][:len(adxSignature)]) != adxSignature {
		return 0
	}
	return avformat.ProbeScoreMax * 3 / 4
}

// adxDemuxer reads the packets of an ADX file.
type adxDemuxer struct {
	in         *avformat.Input
	headerSize int
	blockSize  int // The number of bytes in one block for all channels.
}

// openADX reads the header of an ADX file. The file can also contain AHX, which is a different codec.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openADX(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	start := in.Reader.Peek(4)
	if len(start) < 4 || binary.BigEndian.Uint16(start) != adx.Signature {
		return nil, avutil.ErrInvalidData
	}
	size := int(binary.BigEndian.Uint16(start[2:])) + 4
	header, err := in.Reader.Bytes(int64(size))
	if err != nil {
		return nil, err
	}
	if len(header) < shortestADX {
		return nil, fmt.Errorf("invalid extradata size: %w", avutil.ErrInvalidData)
	}
	channels, rate := int(header[7]), int(int32(binary.BigEndian.Uint32(header[8:])))
	if channels == 0 {
		return nil, fmt.Errorf("invalid number of channels %d: %w", channels, avutil.ErrInvalidData)
	}
	if rate <= 0 {
		return nil, fmt.Errorf("invalid sample rate %d: %w", rate, avutil.ErrInvalidData)
	}
	parameters := avcodec.Parameters{
		Type: avcodec.Audio, SampleRate: rate, Layout: avutil.ChannelLayout{Channels: channels}, Extradata: header,
	}
	samples := int64(1) // The number of samples in the unit of the times.
	switch header[4] {
	case encodingADX:
		parameters.ID, samples = adx.ID, adx.BlockSamples
		parameters.BitRate = int64(rate) * int64(channels) * adx.BlockSize * 8 / adx.BlockSamples
	case encodingAHX:
		parameters.ID = "ahx"
	default:
		return nil, fmt.Errorf("unsupported format %d: %w", header[4], avutil.ErrInvalidData)
	}
	s := in.AddStream(parameters, avutil.Rational{Num: 1, Den: rate})
	s.SetTimeBase(64, samples, int64(rate))
	demuxer := raw.New(in, s, options)
	if parameters.ID == adx.ID {
		return &adxDemuxer{in, size, adx.BlockSize * channels}, options.Err()
	}
	return demuxer, options.Err()
}

// ReadPacket implements [avformat.Demuxer]. The unit of the times is one block.
func (d *adxDemuxer) ReadPacket(p *avcodec.Packet) error {
	position := d.in.Reader.Tell()
	if err := d.in.Reader.ReadPacket(p, d.blockSize*blocksInPacket); err != nil {
		return err
	}
	blocks := len(p.Data) / d.blockSize
	if blocks == 0 {
		return avutil.ErrInvalidData
	}
	if size := blocks * d.blockSize; size < len(p.Data) {
		p.Data, p.Corrupt = p.Data[:size], false // The rest is not a full block.
	}
	p.Duration, p.PTS = int64(blocks), (position-int64(d.headerSize))/int64(d.blockSize)
	return nil
}

// adxMuxer writes the packets and puts the number of samples in the header.
type adxMuxer struct{ avformat.RawMuxer }

// WriteTrailer implements [avformat.Muxer].
func (m *adxMuxer) WriteTrailer() error {
	const headerSize, countPosition = 36, 12
	w := m.Out.Writer
	if !w.Seekable() {
		return nil
	}
	size := w.Tell()
	// The count is negative if the file does not have a full header. The conversion then makes it too large.
	count := uint64((size-headerSize)/int64(m.Out.Streams[0].Layout.Channels)/adx.BlockSize) * adx.BlockSamples
	if count <= math.MaxUint32 {
		w.SeekTo(countPosition)
		w.Big32(uint32(count))
		w.SeekTo(size)
	}
	return nil
}
