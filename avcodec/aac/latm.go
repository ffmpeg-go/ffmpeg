// Decoder for AAC in LATM
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec_latm.h in FFmpeg 9.1.

package aac

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "aac_latm", LongName: "AAC LATM (Advanced Audio Coding LATM syntax)", Type: avcodec.Audio, ID: avcodec.AACLATM,
			Options: optionNames,
		},
		ChannelsFromData: true,
		New:              newLATMDecoder,
	})
}

// latmDecoder decodes frames in the LATM format, which digital television uses. A frame can contain the configuration.
type latmDecoder struct {
	*decoder[float32]
	isReady    bool // The decoder uses the configuration in the extradata.
	isUnknown  bool // The stream uses a version of the format that has no definition.
	lengthType int  // It tells how the stream gives the size of the audio data.
	length     int  // The size of the audio data, if it is constant.
}

// newLATMDecoder makes a decoder. Refer to [newDecoder].
func newLATMDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d, err := newDecoderOf[float32](stream, options)
	if err != nil {
		return nil, err
	}
	return &latmDecoder{decoder: d, isReady: len(stream.Extradata) > 0}, nil
}

// Decode makes a frame from each frame in a packet. The frames after the first one have no time.
func (d *latmDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	pts := packet.PTS
	for data := packet.Data; len(data) > 0; {
		used, samples, err := d.decodeMultiplex(data)
		if err == nil {
			err = d.emit(pts, packet.Duration, samples, emit)
		}
		if err != nil {
			return err
		}
		data, pts = data[min(used, len(data)):], avutil.NoTimestamp
	}
	return nil
}

// decodeMultiplex decodes one frame.
//
// Parameters:
//   - data: the data of the packet that the decoder did not use.
//
// The results are the number of bytes that the function used, and the number of samples in each channel.
func (d *latmDecoder) decodeMultiplex(data []byte) (used, samples int, err error) {
	const syncWord = 0x2B7
	d.bits = bitio.NewReader(data)
	r := &d.bits
	if r.Bits(11) != syncWord {
		return 0, 0, fmt.Errorf("the LATM frame has no synchronization word: %w", avutil.ErrInvalidData)
	}
	size := int(r.Bits(13)) + 3
	if size > len(data) {
		return 0, 0, errPastEnd
	}
	if hasSameConfig := r.Flag(); !hasSameConfig {
		if err := d.readMultiplexConfig(); err != nil {
			return 0, 0, err
		}
	} else if d.parameters.Extradata == nil {
		return len(data), 0, nil // The configuration is in a later packet.
	}
	if !d.isUnknown {
		length, err := d.readLength()
		if err != nil {
			return 0, 0, err
		}
		if left := r.Left(); length*8 > left || length*8+256 < left {
			return 0, 0, fmt.Errorf("the size of the audio data is not correct: %w", avutil.ErrInvalidData)
		}
	}
	if !d.isReady {
		if d.parameters.Extradata == nil {
			return len(data), 0, nil
		}
		d.save()
		if err := d.readExtradata(d.parameters.Extradata); err != nil {
			d.goBack()
			return 0, 0, err
		}
		d.isReady = true
	}
	if r.Peek(12) == 0xFFF {
		return 0, 0, fmt.Errorf("the LATM frame contains an ADTS header: %w", avutil.ErrInvalidData)
	}
	d.dualMono = both
	samples, err = d.decodeFrame()
	return size, samples, err
}

// readValue reads a number that has its size in front of it.
//
// Parameters:
//   - r: the stream.
func readValue(r *bitio.Reader) int {
	size := int(r.Bits(2)) + 1
	return int(r.Bits(8 * size))
}

// readMultiplexConfig reads the configuration of the format.
func (d *latmDecoder) readMultiplexConfig() error {
	r := &d.bits
	isExtended := r.Flag()
	if d.isUnknown = isExtended && r.Flag(); d.isUnknown {
		return nil
	}
	if isExtended {
		readValue(r) // The state of the buffer.
	}
	r.Skip(7)
	if r.Bits(4) != 0 || r.Bits(3) != 0 {
		return fmt.Errorf("more than one program or layer in LATM is not supported: %w", avutil.ErrUnsupported)
	}
	size := 0
	if isExtended {
		if size = readValue(r); size > 1<<30 {
			return errPastEnd
		}
	}
	if err := d.readAudioConfig(size); err != nil {
		return err
	}
	switch d.lengthType = int(r.Bits(3)); d.lengthType {
	case 0:
		r.Skip(8)
	case 1:
		d.length = int(r.Bits(9))
	case 3, 4, 5:
		r.Skip(6)
	case 6, 7:
		r.Skip(1)
	}
	if r.Flag() { // There is other data.
		if isExtended {
			readValue(r)
		} else {
			for isLast := false; !isLast; {
				if r.Left() < 9 {
					return errPastEnd
				}
				isLast = !r.Flag()
				r.Skip(8)
			}
		}
	}
	if r.Flag() {
		r.Skip(8) // The checksum.
	}
	return nil
}

// readAudioConfig reads the configuration of the audio. If it is new, the function puts it into the extradata.
//
// Parameters:
//   - size: the number of bits in the configuration, or zero if the stream does not contain it.
func (d *latmDecoder) readAudioConfig(size int) error {
	r := &d.bits
	if r.Left() <= 0 {
		return errPastEnd
	}
	var c streamConfig
	var err error
	if size > 0 {
		size = min(size, r.Left())
		copied := bitio.NewReader(copyBits(*r, size))
		c, err = readStreamConfig(&copied, 0, true, d.isStrict)
	} else {
		copied, start := *r, r.Position()
		c, err = readStreamConfig(&copied, start, false, d.isStrict)
		size = copied.Position() - start
	}
	if err == nil && c.usac != nil {
		err = fmt.Errorf("a multiplex with USAC is not supported: %w", avutil.ErrInvalidData)
	}
	if err != nil {
		return err
	}
	if last := &d.present.config; !d.isReady || last.SampleRate != c.config.SampleRate || last.ChannelConfig != c.config.ChannelConfig {
		d.isReady = false
		d.parameters.Extradata = copyBits(*r, size)
	}
	r.Skip(size)
	return nil
}

// readLength reads the number of bytes in the audio data.
func (d *latmDecoder) readLength() (int, error) {
	r, length := &d.bits, 0
	switch d.lengthType {
	case 0:
		for part := 255; part == 255; length += part {
			if r.Left() < 8 {
				return 0, errPastEnd
			}
			part = int(r.Bits(8))
		}
	case 1:
		length = d.length
	case 3, 5, 7:
		r.Skip(2)
	}
	return length, nil
}

// copyBits returns a copy of the next bits. If the last byte is not complete, it also has the bits after them.
//
// Parameters:
//   - r: the stream. Its position does not change.
//   - size: the number of bits.
func copyBits(r bitio.Reader, size int) []byte {
	data := make([]byte, (size+7)/8)
	for i := range data {
		data[i] = byte(r.Bits(8))
	}
	return data
}
