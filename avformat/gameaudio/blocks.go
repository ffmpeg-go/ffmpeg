// The common parts of the demuxers for the audio files of games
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

// Package gameaudio reads and writes the audio files of game consoles and computer games. Most of these files have a short header and then
// blocks of compressed samples. All blocks have the same size.
//
// For each format, there is a function that examines the start of a file and a function that reads the header. The package
// internal/audiofile contains the demuxer and the muxer that all formats have in common.
package gameaudio

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

const (
	mostChannels = audiofile.MostChannels
	psxBlock     = 16 // The number of bytes of a block of PlayStation ADPCM, for one channel.
	psxSamples   = 28 // The number of samples in such a block.
	thpBlock     = 8  // The number of bytes of a block of GameCube ADPCM, for one channel.
	thpTable     = 32 // The number of bytes of the coefficients of GameCube ADPCM, for one channel.
)

var little, big = binary.LittleEndian, binary.BigEndian

type head = audiofile.Head

// file is an audio file with the methods for the codecs of games.
type file struct{ *audiofile.File }

// register adds a format to the list of demuxers.
//
// Parameters: refer to [audiofile.Register].
func register(d avformat.DemuxerDescriptor, probe func(start head) int, open func(f *file) error) {
	audiofile.Register(d, probe, func(f *audiofile.File) error { return open(&file{f}) })
}

// readTables reads the coefficients of GameCube ADPCM for all channels.
//
// Parameters:
//   - gap: the number of bytes after the coefficients of each channel.
func (f *file) readTables(gap int64) error {
	f.Format.Extradata = nil
	for range f.Format.Layout.Channels {
		table, err := f.Bytes(thpTable)
		if err != nil {
			return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
		}
		f.Format.Extradata = append(f.Format.Extradata, table...)
		f.Skip(gap)
	}
	return nil
}

// readPairs reads one block of GameCube ADPCM for each channel. The file has 2 bytes for each channel in turn.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readPairs(p *avcodec.Packet) error {
	if f.EOF() {
		return io.EOF
	}
	channels := f.Format.Layout.Channels
	p.Position = f.Tell()
	p.Allocate(thpBlock * channels)
	for i := 0; i < thpBlock; i += 2 {
		for c := range channels {
			p.Data[c*thpBlock+i], p.Data[c*thpBlock+i+1] = f.Byte(), f.Byte()
		}
	}
	return nil
}

// readXMA reads a packet of Xbox Media Audio 2, whose first byte gives the duration.
//
// Parameters:
//   - p: receives the packet.
func (f *file) readXMA(p *avcodec.Packet) error {
	const samples = 512 // The number of samples of a frame.
	err := f.ReadPacket(p, f.Format.BlockAlign)
	if len(p.Data) > 0 {
		p.Duration = int64(p.Data[0]>>2) * samples
	}
	return err
}

// unknownCodec returns the error for a codec that the port does not know.
//
// Parameters:
//   - code: the code in the file.
func unknownCodec(code uint32) error {
	return fmt.Errorf("the codec has the code %X: %w", code, avutil.ErrUnsupported)
}
