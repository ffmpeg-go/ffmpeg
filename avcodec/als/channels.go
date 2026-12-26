// MPEG-4 ALS multi-channel correlation
// Copyright (c) 2009 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/alsdec.c in FFmpeg 9.1.

package als

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// link describes how a channel depends on a different channel.
type link struct {
	channel  int
	weights  [6]int64 // The factors for three samples, and for three samples with a delay.
	hasDelay bool
	delay    int // The delay can be negative.
}

// readLinked decodes channels that can depend on all the other channels.
//
// Parameters:
//   - r: the packet.
//   - isIndependent: the frame does not use samples of the frame before.
func (d *decoder) readLinked(r *bitio.Reader, isIndependent bool) error {
	sizes, _ := d.readSizes(r)
	blocks, position := d.blocks[:d.Channels()], 0
	for _, size := range sizes {
		if size == 0 {
			continue
		}
		for c := range blocks {
			b := &blocks[c]
			b.start, b.size, b.other, b.isIndependent = d.start(c)+position, size, -1, isIndependent
			if err := d.readBlock(r, b); err != nil {
				return err
			}
			if err := d.readLinks(r, c); err != nil {
				return err
			}
		}
		clear(d.isDone)
		for c := range blocks {
			if err := d.addLinks(c, position, size); err != nil {
				return err
			}
		}
		for c := range blocks {
			d.predict(&blocks[c])
		}
		d.hasSamples = true
		position += size
		isIndependent = false
	}
	for c := range blocks {
		d.keep(c)
	}
	return nil
}

// readWeight reads the factor for a sample of a different channel.
//
// Parameters:
//   - r: the packet.
//   - k: the size of the Rice code.
//   - offset: the number of the usual factor.
func readWeight(r *bitio.Reader, k int, offset int32) int64 {
	return int64(16-min(max(rice(r, k)+offset, 0), 31)) * 64 / 5
}

// readLinks reads the links of a channel for a block.
//
// Parameters:
//   - r: the packet.
//   - channel: the number of the channel.
func (d *decoder) readLinks(r *bitio.Reader, channel int) error {
	channels := d.Channels()
	links := d.links[channel][:0]
	for !r.Flag() {
		l := link{channel: int(r.Bits(bits.Len(uint(channels - 1))))}
		if l.channel >= channels {
			return audiodec.ErrPacket
		}
		if l.channel != channel {
			l.hasDelay = r.Flag()
			l.weights = [6]int64{readWeight(r, 1, 16), readWeight(r, 2, 14), readWeight(r, 1, 16)}
			if l.hasDelay {
				for i := range l.weights[3:] {
					l.weights[3+i] = readWeight(r, 1, 16)
				}
				isNegative := r.Flag()
				if l.delay = int(r.Bits(d.lagBits-3)) + 3; isNegative {
					l.delay = -l.delay
				}
			}
		}
		if links = append(links, l); len(links) == channels {
			return audiodec.ErrPacket
		}
	}
	r.Align()
	d.links[channel] = links
	return nil
}

// addLinks adds the parts of the other channels to the residual of a channel. Before that, it does the same for each of these
// channels.
//
// Parameters:
//   - channel: the number of the channel.
//   - position, size: the position of the block in the frame and the number of samples.
func (d *decoder) addLinks(channel, position, size int) error {
	if d.isDone[channel] {
		return nil
	}
	d.isDone[channel] = true
	for _, l := range d.links[channel] {
		// If this function finds an error in the other channel, only that channel is incorrect.
		_ = d.addLinks(l.channel, position, size)
	}
	dst := d.samples[d.start(channel)+position:][:size]
	for _, l := range d.links[channel] {
		if l.channel == channel {
			continue
		}
		first, end := 1, size-1
		switch {
		case !l.hasDelay:
		case l.delay < 0:
			first -= l.delay
		case end < l.delay:
			return audiodec.ErrPacket
		default:
			end -= l.delay
		}
		start := d.start(l.channel) + position
		if start+min(first-1, first-1+l.delay) < 0 || start+max(end+1, end+1+l.delay) > len(d.samples) {
			return audiodec.ErrPacket
		}
		for i := first; i < end; i++ {
			sum := weigh(l.weights[:3], d.samples[start+i-1:])
			if l.hasDelay {
				sum += weigh(l.weights[3:], d.samples[start+i-1+l.delay:])
			}
			dst[i] += int32((sum + 1<<6) >> 7)
		}
	}
	return nil
}

// weigh returns the sum of three samples that are multiplied by factors.
//
// Parameters:
//   - weights: the factors.
//   - samples: the samples.
func weigh(weights []int64, samples []int32) int64 {
	return weights[0]*int64(samples[0]) + weights[1]*int64(samples[1]) + weights[2]*int64(samples[2])
}
