// Apple HTTP Live Streaming Sample Encryption/Decryption
// Copyright (c) 2021 Nachiket Tarate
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

// Ported to Go from libavformat/hls_sample_encryption.c in FFmpeg 9.1.

package hls

import (
	"bytes"
	stdaes "crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// audioSetup is the format of an audio stream whose frames are encrypted. An ID3 tag contains it.
type audioSetup struct {
	id   avcodec.ID // It is empty if there is no such tag.
	tag  uint32
	data []byte
}

// read reads the format from the private data of a tag.
//
// Parameters:
//   - data: the private data.
func (a *audioSetup) read(data []byte) {
	const header = 8 // The codec, the number of samples at the start, the version, and the size of the rest.
	if len(data) < header {
		return
	}
	*a = audioSetup{
		id:  map[string]avcodec.ID{"zaac": avcodec.AAC, "zac3": avcodec.AC3, "zec3": avcodec.EAC3}[string(data[:4])],
		tag: binary.LittleEndian.Uint32(data),
	}
	a.data = data[header:min(header+int(data[7]), len(data))]
}

// apply gives a stream the format.
//
// Parameters:
//   - s: the stream.
func (a *audioSetup) apply(s *avformat.Stream) error {
	s.Tag = a.tag
	if len(a.data) == 0 {
		return nil
	}
	switch s.ID {
	case avcodec.AC3:
		h, err := ac3.ParseHeader(a.data)
		if err != nil {
			return err
		}
		s.SampleRate, s.Layout, s.BitRate = h.SampleRate, h.Layout, h.BitRate
	case avcodec.EAC3: // The data is the box "dec3" of an MP4 file.
		r := bitio.NewReader(a.data)
		s.BitRate = int64(r.Bits(13)) * 1000
		r.Skip(3)
		s.SampleRate = [4]int{48000, 44100, 32000, 0}[r.Bits(2)]
		r.Skip(10)
		mode := ac3.Mode(r.Bits(3))
		s.Layout = mode.Layout(r.Flag())
	}
	return nil
}

// decrypt decrypts the frames of the packet that waits.
//
// Parameters:
//   - p: tells how to decrypt it.
func (pl *playlist) decrypt(p *protection) error {
	key, err := pl.load.key(p.address)
	if err != nil {
		return err
	}
	block, err := stdaes.NewCipher(key)
	if err != nil {
		return err
	}
	start := func() cipher.BlockMode { return cipher.NewCBCDecrypter(block, p.iv[:]) }
	data := bytes.Clone(pl.packet.Data) // A different packet can use the same memory.
	switch id := pl.in.Streams[pl.packet.Stream].ID; id {
	case avcodec.H264:
		data, err = decryptVideo(data, start)
	case avcodec.AAC, avcodec.AC3, avcodec.EAC3:
		err = decryptAudio(data, id, start())
	default:
		return nil
	}
	pl.packet.SetBuffer(nil, data)
	return err
}

// nextStart returns the position and the size of the first start code in data. The position is the length of data if there is
// none.
//
// Parameters:
//   - data: the data.
func nextStart(data []byte) (position, size int) {
	i := bytes.Index(data, []byte{0, 0, 1})
	switch {
	case i < 0:
		return len(data), 0
	case i > 0 && data[i-1] == 0:
		return i - 1, 4
	}
	return i, 3
}

// decryptVideo decrypts the slices of an H.264 frame. The server encrypts one block of 16 bytes in each 160 bytes.
//
// Parameters:
//   - data: the frame. The function changes it.
//   - start: makes the cipher for a slice.
//
// The result can be shorter, because the encryption adds bytes that prevent start codes.
func decryptVideo(data []byte, start func() cipher.BlockMode) ([]byte, error) {
	const (
		clear     = 32  // The number of bytes at the start of a slice that are not encrypted.
		clearPart = 144 // The number of bytes between two encrypted blocks.
		smallest  = 48  // A slice without encryption is not longer.
	)
	out := data[:0]
	for len(data) > 0 {
		position, size := nextStart(data)
		if position != 0 || size == 0 {
			return append(out, data...), fmt.Errorf("a unit does not start with a start code: %w", avutil.ErrInvalidData)
		}
		end, _ := nextStart(data[size:])
		unit := data[size : size+end]
		out = append(out, data[:size]...)
		data = data[size+end:]
		if len(unit) > smallest && (unit[0]&0x1F == 1 || unit[0]&0x1F == 5) {
			last := len(unit) - 1 // A unit can end with zeros and a byte that is not a part of the encrypted data.
			unit = append(bytes.ReplaceAll(unit[:last], []byte{0, 0, 3}, []byte{0, 0}), unit[last])
			mode := start()
			for rest := unit[min(clear, len(unit)):]; len(rest) > stdaes.BlockSize; rest = rest[min(clearPart, len(rest)):] {
				mode.CryptBlocks(rest[:stdaes.BlockSize], rest[:stdaes.BlockSize])
				rest = rest[stdaes.BlockSize:]
			}
		}
		out = append(out, unit...)
	}
	return out, nil
}

// decryptAudio decrypts the audio frames in a packet.
//
// Parameters:
//   - data: the packet. The function changes it.
//   - id: the codec.
//   - mode: the cipher.
func decryptAudio(data []byte, id avcodec.ID, mode cipher.BlockMode) error {
	const clear = 16 // The number of bytes after the header that are not encrypted.
	for len(data) > 0 {
		header, size := 0, 0
		if id == avcodec.AAC {
			h, err := aac.ParseADTSHeader(data)
			if err != nil {
				return err
			}
			if header, size = aac.ADTSHeaderSize, h.FrameSize; h.HasChecksum {
				header += 2
			}
		} else {
			h, err := ac3.ParseHeader(data)
			if err != nil {
				return err
			}
			size = h.FrameSize
		}
		if size < header || size > len(data) {
			return fmt.Errorf("the frame has %d bytes, but the packet has only %d: %w", size, len(data), avutil.ErrInvalidData)
		}
		if rest := data[header:size]; len(rest) > clear+stdaes.BlockSize-1 {
			rest = rest[clear:]
			rest = rest[:len(rest)/stdaes.BlockSize*stdaes.BlockSize]
			mode.CryptBlocks(rest, rest)
		}
		data = data[size:]
	}
	return nil
}
