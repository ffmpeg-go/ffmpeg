// WMA 9/3/PRO compatible decoder
// Copyright (c) 2007 Baptiste Coudurier, Benjamin Larsson, Ulion
// Copyright (c) 2008 - 2011 Sascha Sommer, Benjamin Larsson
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

// Ported to Go from libavcodec/wmaprodec.c and libavcodec/wmalosslessdec.c in FFmpeg 9.1.

package wma

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are bits in the flags of WMA Pro and WMA Lossless.
const (
	flagSizes = 0x40 // Each frame starts with its size.
	flagRange = 0x80 // Each frame has a gain for the dynamic range.
)

// kind tells which codec a packet has.
type kind int

const (
	kindPro kind = iota
	kindXMA
	kindLossless
)

// maxProChannels is the largest number of channels of WMA Pro and WMA Lossless.
const maxProChannels = 8

// packets finds the frames of WMA Pro and WMA Lossless in packets. A packet can start with the end of a frame, and it can end
// with the start of a frame.
type packets struct {
	// decode decodes the frame at the position of the reader. The result is true if the packet has more frames. The function
	// sets isLost if it finds an error.
	decode func(r *bitio.Reader) (more bool)

	kind       kind
	packetSize int  // The number of bytes in a packet.
	sizeBits   int  // The number of bits in the size of a frame.
	hasSizes   bool // Each frame starts with its size.
	largest    int  // The largest number of bytes that saved can have.

	isLost   bool // There was an error. The decoder must wait for the start of a frame.
	isDone   bool // The decoder must read the header of the next packet.
	sequence int  // The number of the last packet, from 0 to 15.
	after    int  // The number of bytes after the present packet.
	offset   int  // The number of bits before the position in the packet, from 0 to 7.
	skip     int  // The number of packets of other streams that come before the next packet of this stream, for XMA.

	saved     bitio.Writer // The parts of the present frame.
	savedBits int          // The number of correct bits in saved.
	start     int          // The position of the frame in saved.
	frame     bitio.Reader // Reads saved.
}

// newPackets makes the part for a stream.
//
// Parameters:
//   - kind: the codec.
//   - packetSize: the number of bytes in a packet.
//   - flags: the flags in the header of the stream.
//   - largest: the largest number of bytes of a frame.
func newPackets(kind kind, packetSize int, flags uint32, largest int) packets {
	return packets{
		kind: kind, packetSize: packetSize, sizeBits: bits.Len(uint(packetSize)) + 3, hasSizes: flags&flagSizes != 0,
		largest: largest, isLost: true, saved: bitio.NewWriter(make([]byte, 0, largest+tailBytes)),
	}
}

// next decodes the next frame. It calls decode at most one time.
//
// Parameters:
//   - data: the packet, from the position of the frame.
func (p *packets) next(data []byte) (used int, err error) {
	var r bitio.Reader
	if p.isDone || p.isLost {
		p.isDone = false
		if p.kind == kindPro && len(data) < p.packetSize {
			p.isLost = true
			return 0, audiodec.ErrPacket
		}
		size := min(len(data), p.packetSize)
		p.after = len(data) - size
		r = bitio.NewReader(data[:size])
		p.startPacket(&r)
	} else {
		if len(data) < p.after {
			p.isLost = true
			return 0, audiodec.ErrPacket
		}
		r = bitio.NewReader(data[:len(data)-p.after])
		r.Skip(p.offset)
		p.continuePacket(&r)
	}
	if r.Left() < 0 {
		p.isLost = true
	}
	if p.isDone && !p.isLost && r.Left() > 0 {
		p.save(&r, r.Left(), false)
	}
	p.offset = r.Position() & 7
	if p.isLost {
		return 0, audiodec.ErrPacket
	}
	return r.Position() >> 3, nil
}

// startPacket reads the header of a packet, and decodes the frame that started in the packet before it.
//
// Parameters:
//   - r: the packet.
func (p *packets) startPacket(r *bitio.Reader) {
	sequence := int(r.Bits(4))
	r.Skip(2)
	count := int(r.Bits(p.sizeBits)) // The number of bits that are the end of a frame.
	if p.kind == kindXMA {
		r.Skip(3)
		p.skip = int(r.Bits(8))
	} else if (p.sequence+1)&15 != sequence {
		p.isLost = true
	}
	p.sequence = sequence
	if count > 0 {
		if left := r.Left(); count >= left {
			count, p.isDone = left, true
		}
		p.save(r, count, true)
		if !p.isLost && !(p.isDone && p.kind == kindLossless) {
			p.decode(&p.frame)
		}
	}
	if p.isLost { // The next frame starts in this packet.
		p.isLost, p.savedBits, p.saved = false, 0, bitio.NewWriter(p.saved.Bytes())
	}
}

// continuePacket decodes a frame after the first one.
//
// Parameters:
//   - r: the packet.
func (p *packets) continuePacket(r *bitio.Reader) {
	if p.hasSizes {
		if left := r.Left(); left > p.sizeBits {
			if size := int(r.Peek(p.sizeBits)); size > 0 && size <= left {
				if p.save(r, size, false); !p.isLost {
					p.isDone = !p.decode(&p.frame)
				}
				return
			}
		}
	} else if p.savedBits > p.frame.Position() {
		// The size of a frame is not known. Thus the decoder saves the packet, and waits for the first part of the next one.
		p.isDone = !p.decode(&p.frame)
		return
	}
	p.isDone = true
}

// save copies bits to the memory for the present frame.
//
// Parameters:
//   - r: the packet.
//   - count: the number of bits.
//   - isNext: true to add the bits to the frame, false to start a frame.
func (p *packets) save(r *bitio.Reader, count int, isNext bool) {
	if !isNext {
		p.start = r.Position() & 7
		p.savedBits = p.start
	}
	if count <= 0 || (p.savedBits+count+7)/8 > p.largest {
		p.isLost, p.savedBits = true, 0
		return
	}
	p.savedBits += count
	if isNext {
		for ; count > 0; count -= 32 {
			n := min(count, 32)
			p.saved.Bits(n, r.Bits(n))
		}
	} else { // Full bytes are faster.
		p.saved = bitio.NewWriter(p.saved.Bytes())
		end := r.Position() + count
		r.SetPosition(end - p.savedBits)
		data := r.Rest()[:(p.savedBits+7)/8]
		if n := p.savedBits & 7; n == 0 {
			p.saved.Append(data)
		} else {
			last := len(data) - 1
			p.saved.Append(data[:last])
			p.saved.Bits(n, uint32(data[last]>>(8-n)))
		}
		r.SetPosition(end)
	}
	w := p.saved // The next call can add bits after an incomplete byte.
	p.frame = bitio.NewReader(w.Bytes())
	p.frame.Skip(p.start)
}

// endFrame reads the end of a frame.
//
// Parameters:
//   - r: the data.
//   - size: the number of bits of the frame, if hasSizes is true.
func (p *packets) endFrame(r *bitio.Reader, size int) (more bool) {
	if p.hasSizes {
		position := min(r.Position(), p.savedBits+tailBits) // The position of FFmpeg stops there.
		if size != position-p.start+2 {
			p.isLost = true
			return false
		}
		r.Skip(1)
	} else if p.kind != kindLossless { // Zeros come after the frame.
		for r.Position() < p.savedBits && !r.Flag() {
		}
	}
	return r.Flag()
}

// tile is a group of samples of one channel. Its data is complete.
type tile struct{ start, size int }

// tiles has the tiles of a channel in one frame.
type tiles struct {
	list    []tile
	current int // The index of the next tile.
}

// tiling divides the frames of WMA Pro and WMA Lossless into tiles. The channels can have different tiles.
type tiling struct {
	frameSize int // The number of samples in a frame.
	most      int // The largest number of tiles of a channel.
	smallest  int // The smallest number of samples in a tile.
	channels  []tiles
}

// newTiling makes the tiles for a stream.
//
// Parameters:
//   - frameBits: the binary logarithm of the number of samples in a frame.
//   - flags: the flags in the header of the stream.
//   - channels: the number of channels.
func newTiling(frameBits int, flags uint32, channels int) (tiling, error) {
	const limit = 32
	count := 1 << (flags >> 3 & 7)
	if count > limit {
		return tiling{}, audiodec.ErrHeader
	}
	size := 1 << frameBits
	return tiling{size, count, size / count, make([]tiles, channels)}, nil
}

// readTiles reads the tiles of a frame.
//
// Parameters:
//   - r: the data.
//   - isFixed: all channels have the same tiles.
//   - needsChannel: a tile without a channel is an error.
//   - readSize: reads the size of a tile.
func (t *tiling) readTiles(r *bitio.Reader, isFixed, needsChannel bool, readSize func(r *bitio.Reader) int) error {
	var ends [maxProChannels]int // The number of known samples in each channel.
	for c := range t.channels {
		t.channels[c] = tiles{list: t.channels[c].list[:0]}
	}
	for position, count := 0, len(t.channels); position < t.frameSize; { // Count is the number of channels that end at position.
		var uses [maxProChannels]bool
		isLast := position == t.frameSize-t.smallest
		isUsed := false
		for c := range t.channels {
			if ends[c] == position {
				uses[c] = isFixed || count == 1 || isLast || r.Flag()
				isUsed = isUsed || uses[c]
			}
		}
		size := t.smallest
		if !isUsed && needsChannel || !isLast && r.Left() < 1 {
			return errBlock
		}
		if !isLast {
			if size = readSize(r); size < t.smallest || size > t.frameSize {
				return errBlock
			}
		}
		next := position + size
		for c := range t.channels {
			if uses[c] {
				channel := &t.channels[c]
				if next > t.frameSize {
					return errBlock
				}
				channel.list = append(channel.list, tile{position, size})
				ends[c] = next
			}
		}
		position, count = next, 0
		for c := range t.channels {
			if ends[c] < position {
				position, count = ends[c], 0
			}
			if ends[c] == position {
				count++
			}
		}
	}
	return nil
}

// nextTile finds the first tile that is not decoded.
//
// Parameters:
//   - list: the memory for the result channels.
//
// The result channels has the channels that have a tile with this position and this size. The next call gives a different tile.
func (t *tiling) nextTile(list []int) (block tile, channels []int, isLast bool) {
	block.start = t.frameSize
	for _, c := range t.channels {
		if c.current < len(c.list) && c.list[c.current].start < block.start {
			block = c.list[c.current]
		}
	}
	channels, isLast = list[:0], true
	for i := range t.channels {
		c := &t.channels[i]
		if c.current < len(c.list) && c.list[c.current] == block {
			channels = append(channels, i)
			c.current++
		}
		isLast = isLast && c.current == len(c.list)
	}
	return block, channels, isLast
}

const (
	tailBytes = 16 // The number of bytes after the data that a tailReader can read.
	tailBits  = 8  // The largest number of bits between the end of the data and the position.
)

// tailReader reads the last bits of a frame that is not complete. After the data, it reads the same bits as FFmpeg does: the
// bits that an earlier frame left in the memory. The position stops 8 bits after the end.
type tailReader struct {
	memory   []byte
	position int
	last     int // The last position.
}

// tail returns a reader for the bits after a position in the present frame.
//
// Parameters:
//   - position: the position.
func (p *packets) tail(position int) tailReader {
	w := p.saved
	size := len(w.Bytes())
	last := p.savedBits + tailBits
	return tailReader{w.Bytes()[:size+tailBytes], min(position, last), last}
}

// bits reads a number.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (t *tailReader) bits(n int) uint32 {
	r := bitio.NewReader(t.memory)
	r.Skip(t.position)
	t.position = min(t.position+n, t.last)
	return r.Bits(n)
}
