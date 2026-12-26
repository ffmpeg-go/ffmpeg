// EBU Tech 3285 - Supplement 3 - Peak Envelope Chunk encoder
// Copyright (c) 2014 Georg Lippitsch <georg.lippitsch@gmx.at>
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

// Ported to Go from libavformat/wavenc.c in FFmpeg 9.1.

package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
)

// peakMode tells if the file contains a peak chunk.
type peakMode int

const (
	peakOff  peakMode = iota
	peakOn            // The peak chunk is after the samples.
	peakOnly          // The file has no samples.
)

// peakHeaderSize is the number of bytes in a peak chunk before the first value.
const peakHeaderSize = 128

// peakWriter finds the largest and the smallest sample in each block of samples. An audio editor uses these
// values to show the waveform quickly.
type peakWriter struct {
	// These fields come from the options.
	blockSize   int // The number of samples of each channel in a block.
	valueSize   int // The number of bytes in one value.
	valuesCount int // 2 for positive and negative values, or 1 for the larger one of the two.

	sampleSize int
	channel    int // The channel of the next sample.
	position   int // The position of the next sample in its block.
	highest    []int16
	lowest     []int16

	blocks uint32
	values []byte
}

// setFormat prepares the writer for a stream.
//
// Parameters:
//   - p: the format of the stream.
func (k *peakWriter) setFormat(p *avcodec.Parameters) error {
	switch p.ID {
	case "pcm_s8", avcodec.PCMS16LE, avcodec.PCMU8, "pcm_u16le":
	default:
		return fmt.Errorf("codec %s not supported for the peak chunk", p.ID)
	}
	k.sampleSize = p.ID.BitsPerSample() / 8
	if k.sampleSize == 1 && k.valueSize == 2 {
		return errors.New("16-bit peak values for 8-bit audio are not useful; use -peak_format 1")
	}
	k.highest = make([]int16, p.Layout.Channels)
	k.lowest = make([]int16, p.Layout.Channels)
	return nil
}

// add examines samples.
//
// Parameters:
//   - data: the samples of all channels.
func (k *peakWriter) add(data []byte) {
	for ; len(data) >= k.sampleSize; data = data[k.sampleSize:] {
		// FFmpeg uses unsigned samples as if they were signed. The port must make the same file.
		sample := int16(int8(data[0]))
		if k.sampleSize == 2 {
			sample = int16(binary.LittleEndian.Uint16(data))
		}
		k.highest[k.channel] = max(k.highest[k.channel], sample)
		k.lowest[k.channel] = min(k.lowest[k.channel], sample)
		if k.channel++; k.channel < len(k.highest) {
			continue
		}
		k.channel = 0
		if k.position++; k.position == k.blockSize {
			k.endBlock()
			k.position = 0
		}
	}
}

// endBlock stores the values of a block.
func (k *peakWriter) endBlock() {
	// put stores one value.
	put := func(v int16) {
		if k.valueSize == 1 {
			k.values = append(k.values, byte(v))
		} else {
			k.values = binary.LittleEndian.AppendUint16(k.values, uint16(v))
		}
	}
	for ch := range k.highest {
		positive, negative := k.highest[ch], -k.lowest[ch]
		if k.sampleSize == 2 && k.valueSize == 1 {
			positive /= 256
			negative /= 256
		}
		if k.valuesCount == 1 {
			put(max(positive, negative))
		} else {
			put(positive)
			put(negative)
		}
		k.highest[ch], k.lowest[ch] = 0, 0
	}
	k.blocks++
}

// write writes the peak chunk. It writes nothing if there are no samples.
//
// Parameters:
//   - out: the output.
func (k *peakWriter) write(out *avformat.Output) {
	if len(k.values) == 0 {
		return
	}
	if k.position != 0 {
		k.endBlock()
	}
	w := out.Writer
	chunk := riff.StartChunk(w, "levl")
	for _, v := range []uint32{
		1, // The version.
		uint32(k.valueSize), uint32(k.valuesCount), uint32(k.blockSize), uint32(len(k.highest)), k.blocks,
		math.MaxUint32, // The position of the largest sample is not known.
		peakHeaderSize,
	} {
		w.Uint32(v)
	}
	var timestamp [28]byte
	if !out.BitExact {
		now := time.Now()
		copy(timestamp[:], fmt.Sprintf("%s:%03d", now.Format("2006:01:02:15:04:05"), now.Nanosecond()/1e6))
	}
	w.Write(timestamp[:])
	w.Zeros(60)
	w.Write(k.values)
	riff.EndChunk(w, chunk)
}
