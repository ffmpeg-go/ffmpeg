// Interplay ACM decoder
//
// Copyright (c) 2004-2008 Marko Kreen
// Copyright (c) 2008 Adam Gashlin
// Copyright (c) 2015 Paul B Mahol
//
// Permission to use, copy, modify, and distribute this software for any
// purpose with or without fee is hereby granted, provided that the above
// copyright notice and this permission notice appear in all copies.
//
// THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
// WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
// MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
// ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
// WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
// ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
// OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

// Ported to Go from libavcodec/interplayacm.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	acmHeader     = 14      // The size of the header.
	acmMaxBlock   = 1 << 20 // The maximum number of samples in a block.
	acmLevels     = 1 << 16 // The number of entries in the table of levels.
	acmPrefixBits = 5       // The maximum number of bits in a prefix code.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "interplayacm", ID: "interplay_acm", LongName: "Interplay ACM", New: newACM})
}

// acm is the decoder for Interplay ACM. A block is a matrix of coefficients. Each column is a frequency band, and the packet has
// the columns one after the other. A filter bank then makes the samples.
type acm struct {
	decoder
	remaining uint64 // The number of samples for each channel that the file still has.
	level     int    // The binary logarithm of the number of columns.
	rows      int
	skip      int     // The number of bits of the first byte that the last block used.
	pending   []byte  // The data that no block used. A block starts when there is one byte for each sample.
	block     []int32 // The matrix, one row after the other.
	history   []int32 // The last two rows of each step of the filter bank.
	levels    [acmLevels]int32
}

// newACM creates a decoder for Interplay ACM.
//
// Parameters:
//   - stream: the format of the stream.
func newACM(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header := stream.Extradata
	if len(header) < acmHeader {
		return nil, audiodec.ErrHeader
	}
	if stream.Layout.Channels <= 0 {
		return nil, audiodec.ErrChannels
	}
	size := int(binary.LittleEndian.Uint16(header[12:]))
	d := &acm{
		decoder:   decoder{Base: audiodec.NewBase(stream, avutil.SampleS16)},
		remaining: uint64(binary.LittleEndian.Uint32(header[4:])) / uint64(stream.Layout.Channels),
		level:     size & 0xF,
		rows:      size >> 4,
	}
	if d.remaining == 0 {
		d.remaining = 1<<64 - 1 // The number is not known.
	}
	if d.rows<<d.level > acmMaxBlock {
		return nil, audiodec.ErrHeader
	}
	d.block = make([]int32, d.rows<<d.level)
	d.history = make([]int32, 2<<d.level)
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *acm) Flush() { d.pending = d.pending[:0] }

// Decode implements [avcodec.Decoder].
func (d *acm) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, func(data []byte) (int, error) {
			used := min(len(data), len(d.block)-len(d.pending))
			d.pending = append(d.pending, data[:used]...)
			if len(d.pending) < len(d.block) {
				return len(data), nil
			}
			return used, d.frame(false)
		})
	}
	defer d.Discard()
	for len(d.pending) > 0 {
		if err := d.frame(true); err != nil {
			return err
		}
		if err := d.Send(emit, avutil.NoTimestamp, 0); err != nil {
			return err
		}
	}
	return nil
}

// frame decodes a block from the pending data.
//
// Parameters:
//   - isEnd: true if no more data follows. The block can then have less data than it needs.
func (d *acm) frame(isEnd bool) error {
	samples := int(min(uint64(len(d.block)/d.Channels()), d.remaining))
	d.remaining -= uint64(samples)
	if samples == 0 {
		return audiodec.ErrPacket
	}
	r := bitio.NewLittleReader(d.pending)
	r.Skip(d.skip)
	d.readLevels(&r)
	if err := d.readBlock(&r); err != nil {
		return err
	}
	d.filter()
	used := r.Position() / 8
	if d.skip = r.Position() & 7; used > len(d.pending) {
		used, d.skip = len(d.pending), 0
		if !isEnd {
			d.pending = d.pending[:0]
			return audiodec.ErrPacket
		}
	}
	d.pending = d.pending[:copy(d.pending, d.pending[used:])]
	out := avutil.View[int16](d.NewFrame(samples).Data[0])
	for i := range out {
		out[i] = int16(d.block[i] >> d.level)
	}
	return nil
}

// readLevels calculates the table of levels. A code c has the entry acmLevels/2+c. The entries of the last block that the
// new table does not have do not change.
//
// Parameters:
//   - r: the data.
func (d *acm) readLevels(r *bitio.LittleReader) {
	count := 1 << r.Bits(4)
	step := int32(r.Bits(16))
	for i := -count; i < count; i++ {
		d.levels[acmLevels/2+i] = int32(i) * step
	}
}

// readBlock reads the coefficients of a block.
//
// Parameters:
//   - r: the data.
func (d *acm) readBlock(r *bitio.LittleReader) error {
	columns := 1 << d.level
	if r.Left() < columns*5 {
		return audiodec.ErrPacket
	}
	for column := range columns {
		switch kind := int(r.Bits(5)); {
		case kind == 0:
			for i := column; i < len(d.block); i += columns {
				d.block[i] = 0
			}
		case kind >= 3 && kind <= 16:
			first := acmLevels/2 - 1<<(kind-1)
			for i := column; i < len(d.block); i += columns {
				d.block[i] = d.levels[first+int(r.Bits(kind))]
			}
		case acmPrefixes[kind] != nil:
			d.readPrefixes(r, column, acmPrefixes[kind])
		case acmGroups[kind].count != 0:
			if !d.readGroups(r, column, acmGroups[kind]) {
				return audiodec.ErrPacket
			}
		default:
			return audiodec.ErrPacket
		}
	}
	return nil
}

// acmPrefix is an entry of the table for a prefix code. Its index is the next bits of the packet.
type acmPrefix struct {
	bits   uint8
	value  int8
	isPair bool // The code is for two zeros.
}

// acmPrefixes contains the table for each column type that uses a prefix code.
var acmPrefixes = [32]*[1 << acmPrefixBits]acmPrefix{
	17: newACMPrefixes([]string{"0", "10"}, "11", -1, 1),
	18: newACMPrefixes([]string{"", "0"}, "1", -1, 1),
	20: newACMPrefixes([]string{"0", "10"}, "11", -2, -1, 1, 2),
	21: newACMPrefixes([]string{"", "0"}, "1", -2, -1, 1, 2),
	23: newACMPrefixes([]string{"0", "10", "1100", "1101"}, "111", -3, -2, 2, 3),
	24: newACMPrefixes([]string{"", "0", "100", "101"}, "11", -3, -2, 2, 3),
	26: newACMPrefixes([]string{"0", "10"}, "11", -4, -3, -2, -1, 1, 2, 3, 4),
	27: newACMPrefixes([]string{"", "0"}, "1", -4, -3, -2, -1, 1, 2, 3, 4),
}

// newACMPrefixes makes the table for a prefix code.
//
// Parameters:
//   - codes: the codes for two zeros, for one zero, for -1 and for 1. The code is empty if the prefix code does not have it.
//   - prefix: the start of the codes for the other values. The position of the value follows it.
//   - values: the other values.
func newACMPrefixes(codes []string, prefix string, values ...int8) *[1 << acmPrefixBits]acmPrefix {
	table := new([1 << acmPrefixBits]acmPrefix)
	// add writes the entries for all bits that can follow a code. The first bit of a code is the lowest bit of the index.
	add := func(code, length int, value int8, isPair bool) {
		for i := code; i < len(table); i += 1 << length {
			table[i] = acmPrefix{uint8(length), value, isPair}
		}
	}
	// parse returns the number for the text of a code.
	parse := func(text string) (code int) {
		for i, bit := range text {
			code |= int(bit-'0') << i
		}
		return code
	}
	for i, value := range []int8{0, 0, -1, 1}[:len(codes)] {
		if codes[i] != "" {
			add(parse(codes[i]), len(codes[i]), value, i == 0)
		}
	}
	width := bits.Len(uint(len(values) - 1))
	for i, value := range values {
		add(parse(prefix)|i<<len(prefix), len(prefix)+width, value, false)
	}
	return table
}

// readPrefixes reads a column that uses a prefix code.
//
// Parameters:
//   - r: the data.
//   - column: the column.
//   - table: the table of the code.
func (d *acm) readPrefixes(r *bitio.LittleReader, column int, table *[1 << acmPrefixBits]acmPrefix) {
	isPair := false
	for i := column; i < len(d.block); i += 1 << d.level {
		if isPair {
			d.block[i], isPair = 0, false
			continue
		}
		code := table[r.Peek(acmPrefixBits)]
		r.Skip(int(code.bits))
		d.block[i], isPair = d.levels[acmLevels/2+int(code.value)], code.isPair
	}
}

// acmGroup describes a code for some values at the same time. The values are the digits of the code, with the lowest digit first.
type acmGroup struct {
	count int // The number of values.
	base  int // The number of different values. The middle one is zero.
	codes int // The number of codes.
	bits  int
}

// acmGroups contains the code for each column type that uses groups.
var acmGroups = [32]acmGroup{19: {3, 3, 27, 5}, 22: {3, 5, 125, 7}, 29: {2, 11, 121, 7}}

// readGroups reads a column that uses a code for groups. It returns false if a code is not correct.
//
// Parameters:
//   - r: the data.
//   - column: the column.
//   - g: the code.
func (d *acm) readGroups(r *bitio.LittleReader, column int, g acmGroup) bool {
	code, left := 0, 0
	for i := column; i < len(d.block); i += 1 << d.level {
		if left == 0 {
			code, left = int(r.Bits(g.bits)), g.count
			if code >= g.codes {
				return false
			}
		}
		d.block[i] = d.levels[acmLevels/2-g.base/2+code%g.base]
		code /= g.base
		left--
	}
	return true
}

// filter makes the samples from the coefficients. Each step makes two bands from one, until one band is left. The function
// does all steps for some rows before it continues, because the memory of the steps then continues in the same sequence as in the
// encoder.
func (d *acm) filter() {
	columns := 1 << d.level
	size := max(2048>>d.level-2, 1) * columns
	for block := d.block; len(block) > 0; {
		part := block[:min(size, len(block))]
		block = block[len(part):]
		history := d.history
		for width := columns / 2; width > 0; width /= 2 {
			acmStep(part, history[:2*width], width)
			history = history[2*width:]
			if width == columns/2 {
				for i := 0; i < len(part); i += width {
					part[i]++
				}
			}
		}
	}
}

// acmStep does one step of the filter bank.
//
// Parameters:
//   - block: the coefficients. Two rows have the coefficients of the two bands at the same time.
//   - history: the last two rows. The function changes them.
//   - width: the number of columns.
func acmStep(block, history []int32, width int) {
	last, next := history[:width], history[width:][:width]
	for ; len(block) >= 2*width; block = block[2*width:] {
		low, high := block[:width], block[width:][:width]
		for i := range low {
			l, h := low[i], high[i]
			low[i] = next[i]*2 + last[i] + l
			high[i] = l*2 - next[i] - h
			last[i], next[i] = l, h
		}
	}
}
