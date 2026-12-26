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

// Package inflate decompresses Deflate data in parts, as the function inflate of the zlib library does.
//
// The package compress/flate reads its input from an [io.Reader], and it cannot continue after the end of a part. The packets
// of many codecs are parts of one stream, so the port has its own decoder.
package inflate

import (
	"encoding/binary"
	"errors"
	"hash/adler32"
	"io"
	"math/bits"
)

// ErrData is the error for data that is not correct.
var ErrData = errors.New("inflate: the data is not correct")

// Format tells what is around the compressed data.
type Format int

// These are the values of [Format].
const (
	Zlib Format = iota // A header before the data and a checksum after it.
	Raw                // Nothing.
)

const (
	windowSize   = 1 << 15 // The largest distance to earlier bytes.
	longestMatch = 258
	mostBits     = 48 // The largest number of bits in a length and a distance together.
)

// state tells what the decoder reads next.
type state int

// These are the values of [state].
const (
	atHeader state = iota
	atBlock
	atStoredSize
	inStored
	atTableSizes
	inTableSizes
	inSymbols
	inMatch
	atChecksum
	atEnd
)

// Decoder decompresses one stream. The zero value is ready for a stream in the format [Zlib].
type Decoder struct {
	state  state
	format Format
	last   bool  // The current block is the last one.
	err    error // The first error. The decoder cannot continue after it.

	hold  uint64 // The bits that the decoder read, but did not use.
	count uint   // The number of these bits.

	stored           int // The number of bytes that remain in a block without compression.
	length, distance int // The part of a match that did not fit in the output.

	literals, distances codes
	fixed               bool // The tables contain the codes that the format specifies.
	lengths             [maxLiterals + maxDistances]uint8
	literalCount        int // The number of lengths for the literals.
	distanceCount       int
	sizeCount           int // The number of lengths for the codes of the lengths.
	read                int // The number of lengths that the decoder read.

	window   [windowSize]byte // The last bytes of the output, in a ring.
	position int              // The position in the ring of the next byte.
	filled   int              // The number of bytes in the ring.
	sum      uint32
}

// Reset prepares the decoder for a new stream.
//
// Parameters:
//   - format: the format of the stream.
func (d *Decoder) Reset(format Format) {
	d.state, d.format, d.last, d.err = atHeader, format, false, nil
	d.hold, d.count, d.filled, d.position, d.fixed = 0, 0, 0, 0, false
}

// Decode decompresses data until the output is full or until the input is empty.
//
// Parameters:
//   - dst: the output.
//   - src: the next part of the input.
//
// The results are the number of bytes that the function wrote and read. The error is [io.EOF] at the end of the stream, and
// [ErrData] if the data is not correct. The bytes before an error are correct.
func (d *Decoder) Decode(dst, src []byte) (written, read int, err error) {
	if d.err != nil {
		return 0, 0, d.err
	}
	w := work{Decoder: d, dst: dst, src: src}
	for err == nil && w.step(&err) {
	}
	unused := 0
	if !w.starved {
		// The input must continue at the first byte that the decoder did not use.
		unused = min(int(d.count/8), w.in)
		d.count -= uint(unused) * 8
		d.hold &= 1<<d.count - 1
	}
	if d.err = err; d.state == atEnd && err == nil {
		d.err = io.EOF
	}
	d.keep(dst[:w.out])
	return w.out, w.in - unused, d.err
}

// All decompresses a complete stream.
//
// Parameters:
//   - src: the compressed data.
//   - limit: the largest size of the output.
//
// If the data ends too early, the result is the data before that position without an error.
func (d *Decoder) All(src []byte, limit int) ([]byte, error) {
	dst := make([]byte, min(max(4*len(src), 512), limit))
	for total := 0; ; {
		written, read, err := d.Decode(dst[total:], src)
		total += written
		src = src[read:]
		switch {
		case err == io.EOF || err == nil && total < len(dst):
			return dst[:total], nil
		case err != nil:
			return nil, err
		case total == limit:
			return nil, ErrData
		}
		dst = append(dst, make([]byte, min(len(dst), limit-len(dst)))...)
	}
}

// Whole decompresses a complete stream in the format [Zlib] to memory with a known size, as the function uncompress of zlib does.
//
// Parameters:
//   - dst: the output.
//   - src: the compressed data.
//
// The result is the number of bytes that the function wrote, also if there is an error. The error is [ErrData], or
// [io.ErrUnexpectedEOF] if the output is too small or the data ends too early.
func (d *Decoder) Whole(dst, src []byte) (written int, err error) {
	d.Reset(Zlib)
	switch written, _, err = d.Decode(dst, src); err {
	case io.EOF:
		err = nil
	case nil:
		err = io.ErrUnexpectedEOF
	}
	return written, err
}

// Continue is [Decoder.Decode] with the errors of zlib for the option Z_SYNC_FLUSH. The end of the stream is not an error, but it
// is an error if the function can do nothing.
//
// Parameters:
//   - dst, src: refer to Decode.
func (d *Decoder) Continue(dst, src []byte) (written, read int, err error) {
	switch written, read, err = d.Decode(dst, src); {
	case err == io.EOF:
		err = nil
	case err == nil && written == 0 && read == 0:
		err = io.ErrNoProgress
	}
	return written, read, err
}

// Prime puts the decoder in the state after the header of a [Zlib] stream and after some data without compression.
//
// Parameters:
//   - data: the data.
func (d *Decoder) Prime(data []byte) {
	d.Reset(Zlib)
	d.state, d.sum = atBlock, 1
	d.keep(data)
}

// keep puts the last bytes of the output in the window.
//
// Parameters:
//   - data: the new output.
func (d *Decoder) keep(data []byte) {
	if d.state == atEnd {
		return
	}
	if d.format == Zlib {
		d.sum = extendAdler(d.sum, data)
	}
	d.filled = min(d.filled+len(data), windowSize)
	if len(data) > windowSize {
		data = data[len(data)-windowSize:]
	}
	n := copy(d.window[d.position:], data)
	copy(d.window[:], data[n:])
	d.position = (d.position + len(data)) % windowSize
}

// extendAdler adds bytes to an Adler-32 checksum.
//
// Parameters:
//   - sum: the checksum of the earlier bytes.
//   - data: the new bytes.
func extendAdler(sum uint32, data []byte) uint32 {
	const modulus = 65521
	next := adler32.Checksum(data)
	a, b := sum&0xFFFF, sum>>16
	c, e := next&0xFFFF, next>>16
	// The checksum of the new bytes starts with 1, so remove this start value.
	size := uint32(len(data) % modulus)
	return (a+c+modulus-1)%modulus | uint32((uint64(b)+uint64(e)+uint64(size)*uint64(a+modulus-1))%modulus)<<16
}

// work is one call of [Decoder.Decode].
type work struct {
	*Decoder
	dst, src []byte
	out, in  int
	starved  bool // The input is empty, but the decoder needs more of it.
}

// need makes sure that the decoder holds some bits. The result is false if the input is empty.
//
// Parameters:
//   - n: the number of bits, from 0 to 56.
func (w *work) need(n uint) bool {
	for w.count < n {
		if w.in >= len(w.src) {
			w.starved = true
			return false
		}
		w.hold |= uint64(w.src[w.in]) << w.count
		w.in++
		w.count += 8
	}
	return true
}

// take removes bits that the decoder holds.
//
// Parameters:
//   - n: the number of bits.
func (w *work) take(n uint) int {
	v := w.hold & (1<<n - 1)
	w.hold >>= n
	w.count -= n
	return int(v)
}

// step does the work of one state. The result is false if the function can do nothing more.
//
// Parameters:
//   - err: the function puts an error here.
func (w *work) step(err *error) bool {
	switch w.state {
	case atHeader:
		w.sum = 1
		if w.format == Zlib {
			if !w.need(16) {
				return false
			}
			method, flags := w.take(8), w.take(8)
			const deflate, dictionary = 8, 0x20
			if (method<<8|flags)%31 != 0 || method&15 != deflate || method>>4 > 7 || flags&dictionary != 0 {
				*err = ErrData
				return false
			}
		}
		w.state = atBlock
	case atBlock:
		return w.startBlock(err)
	case atStoredSize:
		w.take(w.count % 8)
		if !w.need(32) {
			return false
		}
		w.stored = w.take(16)
		if w.take(16) != w.stored^0xFFFF {
			*err = ErrData
		}
		w.state = inStored
	case inStored:
		return w.copyStored()
	case atTableSizes:
		if !w.need(14) {
			return false
		}
		w.literalCount, w.distanceCount, w.sizeCount = w.take(5)+257, w.take(5)+1, w.take(4)+4
		if w.literalCount > usedLiterals || w.distanceCount > usedDistances {
			*err = ErrData
		}
		w.read, w.state = 0, inTableSizes
		clear(w.lengths[:])
	case inTableSizes:
		return w.readTables(err)
	case inSymbols:
		w.fast(err)
		return *err == nil && w.state == inSymbols && w.symbol(err) || w.state != inSymbols
	case inMatch:
		return w.copyMatch()
	case atChecksum:
		w.take(w.count % 8)
		if w.format == Zlib {
			if !w.need(32) {
				return false
			}
			if bits.ReverseBytes32(uint32(w.take(32))) != extendAdler(w.sum, w.dst[:w.out]) {
				*err = ErrData
				return false
			}
		}
		w.state = atEnd
	case atEnd:
		return false
	}
	return true
}

// endBlock selects the state after the end of a block.
func (w *work) endBlock() {
	if w.state = atBlock; w.last {
		w.state = atChecksum
	}
}

// startBlock reads the header of a block. The parameter and the result are the same as for step.
func (w *work) startBlock(err *error) bool {
	if !w.need(3) {
		return false
	}
	w.last = w.take(1) != 0
	switch w.take(2) {
	case 0:
		w.state = atStoredSize
	case 1:
		if !w.fixed {
			w.fixed = true
			w.literals.build(fixedLengths[:], &literalValues, literalRoot)
			w.distances.build(fixedDistances[:], &distanceValues, distanceRoot)
		}
		w.state = inSymbols
	case 2:
		w.state = atTableSizes
	default:
		*err = ErrData
		return false
	}
	return true
}

// copyStored copies bytes that are not compressed. The result is the same as for step.
func (w *work) copyStored() bool {
	for w.stored > 0 && w.count > 0 && w.out < len(w.dst) {
		w.dst[w.out] = byte(w.take(8))
		w.out++
		w.stored--
	}
	if w.count == 0 {
		n := copy(w.dst[w.out:], w.src[w.in:][:min(w.stored, len(w.src)-w.in)])
		w.out, w.in, w.stored = w.out+n, w.in+n, w.stored-n
	}
	if w.stored > 0 {
		return false
	}
	w.endBlock()
	return true
}

// readTables reads the lengths of the codes. The parameter and the result are the same as for step.
func (w *work) readTables(err *error) bool {
	// The lengths have their own code. The decoder keeps it in the table for the distances.
	for ; w.read < w.sizeCount; w.read++ {
		if !w.need(3) {
			return false
		}
		w.lengths[sizeOrder[w.read]] = uint8(w.take(3))
		if w.read == w.sizeCount-1 {
			w.fixed = false
			if !w.distances.build(w.lengths[:len(sizeOrder)], nil, sizeRoot) || w.distances.empty {
				*err = ErrData
				return false
			}
			clear(w.lengths[:len(sizeOrder)])
		}
	}
	total := w.literalCount + w.distanceCount
	for w.read < w.sizeCount+total {
		at := w.read - w.sizeCount
		e, found := w.lookup(&w.distances)
		if !found {
			return false
		}
		value := e.value()
		if value < 16 {
			w.take(e.size())
			w.lengths[at] = uint8(value)
			w.read++
			continue
		}
		repeat := repeats[value-16]
		if !w.need(e.size() + repeat.bits) {
			return false
		}
		w.take(e.size())
		n, length := repeat.base+w.take(repeat.bits), uint8(0)
		if value == 16 {
			if at == 0 {
				*err = ErrData
				return false
			}
			length = w.lengths[at-1]
		}
		if at+n > total {
			*err = ErrData
			return false
		}
		for i := range n {
			w.lengths[at+i] = length
		}
		w.read += n
	}
	if w.lengths[endOfBlock] == 0 || !w.literals.build(w.lengths[:w.literalCount], &literalValues, literalRoot) ||
		!w.distances.build(w.lengths[w.literalCount:total], &distanceValues, distanceRoot) {
		*err = ErrData
		return false
	}
	w.state = inSymbols
	return true
}

// lookup finds the next code, but does not remove it. The result is false if the input is empty.
//
// Parameters:
//   - c: the table of the codes.
func (w *work) lookup(c *codes) (entry, bool) {
	for {
		if e := c.find(w.hold); e.size() <= w.count {
			return e, true
		}
		if !w.need(w.count + 1) {
			return 0, false
		}
	}
}

// symbol decompresses one byte or one match. It examines all limits. The parameter and the result are the same as for step.
func (w *work) symbol(err *error) bool {
	e, found := w.lookup(&w.literals)
	if !found {
		return false
	}
	switch e.kind() {
	case literal:
		if w.out >= len(w.dst) {
			return false
		}
		w.take(e.size())
		w.dst[w.out] = byte(e.value())
		w.out++
		return true
	case blockEnd:
		w.take(e.size())
		w.endBlock()
		return true
	case invalid:
		*err = ErrData
		return false
	}
	// The decoder removes the bits only if it has the complete match.
	size := e.size() + e.extra()
	if !w.need(size) {
		return false
	}
	length := e.value() + int(w.hold>>e.size()&(1<<e.extra()-1))
	var f entry
	for {
		if f = w.distances.find(w.hold >> size); size+f.size() <= w.count {
			break
		}
		if !w.need(w.count + 1) {
			return false
		}
	}
	if f.kind() == invalid {
		*err = ErrData
		return false
	}
	if !w.need(size + f.size() + f.extra()) {
		return false
	}
	w.take(size + f.size())
	w.length, w.distance = length, f.value()+w.take(f.extra())
	if w.distance > w.filled+w.out {
		*err = ErrData
		return false
	}
	w.state = inMatch
	return true
}

// copyMatch copies earlier bytes of the output. The result is the same as for step.
func (w *work) copyMatch() bool {
	for w.length > 0 {
		if w.out >= len(w.dst) {
			return false
		}
		if w.distance > w.out {
			// The bytes are in the output of the previous calls.
			from := (w.position + w.out - w.distance) & (windowSize - 1)
			n := min(w.length, w.distance-w.out, windowSize-from)
			n = copy(w.dst[w.out:], w.window[from:][:n])
			w.out, w.length = w.out+n, w.length-n
			continue
		}
		n := min(w.length, len(w.dst)-w.out)
		copyWithin(w.dst, w.out, w.distance, n)
		w.out, w.length = w.out+n, w.length-n
	}
	w.state = inSymbols
	return true
}

// copyWithin repeats bytes of the output. The source and the destination can overlap.
//
// Parameters:
//   - dst: the output.
//   - at: the position of the destination.
//   - distance: the distance from the source to the destination.
//   - length: the number of bytes.
func copyWithin(dst []byte, at, distance, length int) {
	end := at + length
	for from := at - distance; at < end; {
		at += copy(dst[at:end], dst[from:at])
	}
}

// fast decompresses symbols while there is sufficient input and output, so that it does not examine the limits of each one.
//
// Parameters:
//   - err: the function puts an error here.
func (w *work) fast(err *error) {
	dst, src := w.dst, w.src
	out, in, hold, count := w.out, w.in, w.hold, w.count
	literals, distances := w.literals.table, w.distances.table
	first, second := (*[1 << literalRoot]entry)(literals), (*[1 << distanceRoot]entry)(distances)
loop:
	// One step can write a literal and a match.
	for len(src)-in >= 8 && len(dst)-out > longestMatch {
		// After this, there are at least 56 bits.
		hold |= binary.LittleEndian.Uint64(src[in:]) << (count & 63)
		in += int(63-count) >> 3
		count |= 56

		e := first[hold&(1<<literalRoot-1)]
		if e.kind() == literal {
			// Two literals and a match do not need more bits than there are, if the code of the second one is short.
			dst[out] = byte(e >> valueShift)
			out++
			hold >>= e.size() & 63
			count -= e.size()
			if e = first[hold&(1<<literalRoot-1)]; e.kind() == literal {
				dst[out] = byte(e >> valueShift)
				out++
				hold >>= e.size() & 63
				count -= e.size()
				continue
			}
			if count < mostBits {
				continue
			}
		}
		if e.kind() == link {
			e = literals[uint64(e.value())+hold>>literalRoot&(1<<e.extra()-1)]
			if e.kind() == literal {
				dst[out] = byte(e >> valueShift)
				out++
				hold >>= e.size() & 63
				count -= e.size()
				continue
			}
		}
		if e.kind() != match {
			break // The slow function does this.
		}
		size := e.size()
		length := e.value() + int(hold>>(size&63)&(1<<(e.extra()&63)-1))
		size += e.extra()
		rest := hold >> (size & 63)
		f := second[rest&(1<<distanceRoot-1)]
		if f.kind() == link {
			f = distances[uint64(f.value())+rest>>distanceRoot&(1<<f.extra()-1)]
		}
		if f.kind() != match {
			*err = ErrData
			break loop
		}
		rest >>= f.size() & 63
		distance := f.value() + int(rest&(1<<(f.extra()&63)-1))
		if distance > out {
			break // The bytes are in the window, or the distance is not correct.
		}
		size += f.size() + f.extra()
		hold >>= size & 63
		count -= size
		if distance >= length {
			copy(dst[out:out+length], dst[out-distance:])
		} else {
			copyWithin(dst, out, distance, length)
		}
		out += length
	}
	// Give back the complete bytes, but not those of an earlier call.
	unused := min(int(count/8), in-w.in)
	in -= unused
	count -= uint(unused) * 8
	w.out, w.in, w.hold, w.count = out, in, hold&(1<<count-1), count
}
