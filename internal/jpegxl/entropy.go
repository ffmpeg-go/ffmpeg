// Entropy decoder of JPEG XL
// Copyright (c) 2023 Leo Izen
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

// Ported to Go from libavcodec/jpegxl_parser.c in FFmpeg 9.1.

package jpegxl

import (
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	largestPrefixAlphabet = 1 << 15
	ansBits               = 12 // The sum of the frequencies of the symbols has these bits.
	copyWindow            = 1 << 20
)

// newTable makes a table for codes of which each one is the first one that is free.
//
// Parameters:
//   - size: the number of bits in an index.
//   - lengths: the lengths of the codes in ascending order of the codes.
//   - symbols: the symbols.
func newTable[S uint8 | int16](size int, lengths []int8, symbols []S) (*bitio.VLC, error) {
	list := bitio.CodesFromLengths(lengths, symbols)
	for i := range list {
		list[i].Bits = bits.Reverse32(list[i].Bits) >> (32 - list[i].Length) // The first bit is the lowest one.
	}
	return bitio.NewLittleVLC(size, list)
}

// must is [newTable] for constant data. It panics if the data is not correct.
func must(size int, lengths []int8, symbols []uint8) *bitio.VLC {
	v, err := newTable(size, lengths, symbols)
	if err != nil {
		panic(err)
	}
	return v
}

var (
	// These are the lengths of the codes for the lengths of the prefix codes.
	lengthCodes = must(4, []int8{2, 2, 2, 3, 4, 4}, []uint8{0, 3, 4, 2, 1, 5})
	// These are the logarithms of the frequencies of the symbols.
	frequencyCodes = must(7, []int8{3, 3, 3, 3, 7, 7, 6, 5, 4, 3, 4, 4, 4, 4}, []uint8{10, 6, 7, 9, 12, 13, 11, 0, 4, 8, 3, 1, 5, 2})

	lengthOrder = [18]int{1, 2, 3, 4, 0, 5, 17, 6, 16, 7, 8, 9, 10, 11, 12, 13, 14, 15}
)

// These are the forms of the integers for the repeated numbers.
var (
	firstCopyForms  = [4]number{{224, 0}, {512, 0}, {4096, 0}, {8, 15}}
	copyLengthForms = [4]number{{3, 0}, {4, 0}, {5, 2}, {9, 8}}
)

// intForm tells how a number is divided into a token and some more bits.
type intForm struct{ splitExponent, high, low int }

// distribution contains the codes of one group of contexts.
type distribution struct {
	form         intForm
	alphabetSize int

	// These fields are for prefix codes. If there is no table, all symbols are equal to only.
	table *bitio.VLC
	only  uint32

	// These fields are for asymmetric numeral systems. Each bucket has a cutoff. The numbers from there on belong to a
	// different symbol.
	bucketBits int
	frequency  [258]uint32
	cutoff     [256]uint16
	symbol     [256]uint16
	offset     [256]uint16
	unique     int // The only symbol, or -1.
}

// codes contains the distributions for all contexts.
type codes struct {
	copies          bool // The data can repeat the numbers before the present one.
	firstCopy       uint32
	shortestCopy    uint32
	copyForm        intForm
	groups          []uint8 // The distribution for each context. The last one is for the distance of a copy.
	distributions   []distribution
	isPrefix        bool
	logAlphabetSize int
}

// entropyDecoder reads numbers.
type entropyDecoder struct {
	*parser
	codes
	state   int64 // The state of the numeral system, or -1 before the first number.
	window  []uint32
	left    uint32 // The number of numbers to copy.
	from    uint32 // The position of the next number to copy.
	decoded uint32
}

// newEntropyDecoder reads the distributions.
//
// Parameters:
//   - p: the reader.
//   - contexts: the number of contexts.
func newEntropyDecoder(p *parser, contexts int) (*entropyDecoder, error) {
	d := &entropyDecoder{parser: p, state: -1}
	return d, d.readCodes(contexts, false)
}

// check returns an error if the decoder read more bits than there are.
func (p *parser) check() error {
	if p.bits.Left() < 0 {
		return ErrShort
	}
	return nil
}

// byteNumber reads a number from 0 to 255.
func (p *parser) byteNumber() int {
	if !p.bits.Flag() {
		return 0
	}
	n := int(p.bits.Bits(3))
	return 1<<n | int(p.bits.Bits(n))
}

// intForm reads the form of the numbers.
//
// Parameters:
//   - logAlphabetSize: the logarithm of the number of tokens.
func (p *parser) intForm(logAlphabetSize int) (f intForm, err error) {
	// upTo reads a number that is not larger than a limit, if the data is correct.
	upTo := func(limit int) int { return int(p.bits.Bits(bits.Len(uint(limit)))) }
	if f.splitExponent = upTo(logAlphabetSize); f.splitExponent == logAlphabetSize {
		return f, nil
	}
	if f.high = upTo(f.splitExponent); f.high > f.splitExponent {
		return f, avutil.ErrInvalidData
	}
	if f.low = upTo(f.splitExponent - f.high); f.high+f.low > f.splitExponent {
		return f, avutil.ErrInvalidData
	}
	return f, nil
}

// number reads the bits after a token and returns the number.
//
// Parameters:
//   - f: the form.
//   - token: the token.
func (p *parser) number(f *intForm, token uint32) (uint32, error) {
	split := uint32(1) << f.splitExponent
	if token < split {
		return token, nil
	}
	n := uint32(f.splitExponent-f.low-f.high) + (token-split)>>(f.high+f.low)
	if n >= 32 {
		return 0, avutil.ErrInvalidData
	}
	low := token & (1<<f.low - 1)
	high := token>>f.low&(1<<f.high-1) | 1<<f.high
	return (high<<n|p.bits.Bits(int(n)))<<f.low | low, nil
}

// token reads a token.
//
// Parameters:
//   - s: the distribution.
func (d *entropyDecoder) token(s *distribution) uint32 {
	if d.isPrefix {
		if s.table == nil {
			return s.only
		}
		return uint32(d.bits.VLC(s.table))
	}
	if d.state < 0 {
		d.state = int64(d.bits.Bits(32))
	}
	index := uint32(d.state) & (1<<ansBits - 1)
	bucket, position := index>>s.bucketBits, index&(1<<s.bucketBits-1)
	symbol, offset := bucket, position
	if position >= uint32(s.cutoff[bucket]) {
		symbol, offset = uint32(s.symbol[bucket]), position+uint32(s.offset[bucket])
	}
	d.state = int64(s.frequency[symbol])*(d.state>>ansBits) + int64(offset)
	if d.state < 1<<16 {
		d.state = d.state<<16 | int64(d.bits.Bits(16))
	}
	d.state &= 1<<32 - 1
	return symbol
}

// next reads a number.
//
// Parameters:
//   - context: the context. It is less than the number of contexts.
func (d *entropyDecoder) next(context int) (uint32, error) {
	s := &d.distributions[d.groups[context]]
	for d.left == 0 {
		token := d.token(s)
		if !d.copies || token < d.firstCopy {
			v, err := d.number(&s.form, token)
			if err == nil && d.copies {
				d.add(v)
			}
			return v, err
		}
		if d.decoded == 0 {
			return 0, avutil.ErrInvalidData
		}
		length, err := d.number(&d.copyForm, token-d.firstCopy)
		if err != nil {
			return 0, err
		}
		d.left = length + d.shortestCopy
		s := &d.distributions[d.groups[len(d.groups)-1]]
		distance, err := d.number(&s.form, d.token(s))
		if err != nil {
			return 0, err
		}
		d.from = d.decoded - min(distance+1, d.decoded, copyWindow)
	}
	v := d.window[d.from%copyWindow]
	d.from++
	d.left--
	d.add(v)
	return v, nil
}

// add keeps a number for the copies.
//
// Parameters:
//   - v: the number.
func (d *entropyDecoder) add(v uint32) {
	d.window[d.decoded%copyWindow] = v
	d.decoded++
}

// readCodes reads the distributions for some contexts.
//
// Parameters:
//   - contexts: the number of contexts.
//   - noCopies: true if a copy of numbers is not permitted.
func (d *entropyDecoder) readCodes(contexts int, noCopies bool) (err error) {
	c := codes{copies: d.bits.Flag()}
	if c.copies {
		if noCopies {
			return avutil.ErrInvalidData
		}
		c.firstCopy, c.shortestCopy = d.integer(&firstCopyForms), d.integer(&copyLengthForms)
		contexts++
		if c.copyForm, err = d.intForm(8); err != nil {
			return err
		}
		if d.window == nil {
			d.window = make([]uint32, copyWindow)
		}
	}
	count, err := d.readGroups(&c, contexts)
	if err != nil {
		return err
	}
	c.distributions = make([]distribution, count)
	c.isPrefix, c.logAlphabetSize = d.bits.Flag(), 15
	if !c.isPrefix {
		c.logAlphabetSize = 5 + int(d.bits.Bits(2))
	}
	for i := range c.distributions {
		if c.distributions[i].form, err = d.intForm(c.logAlphabetSize); err != nil {
			return err
		}
		if err := d.check(); err != nil {
			return err
		}
	}
	if c.isPrefix {
		for i := range c.distributions {
			if c.distributions[i].alphabetSize = 1; d.bits.Flag() {
				n := int(d.bits.Bits(4))
				if c.distributions[i].alphabetSize = 1 + 1<<n + int(d.bits.Bits(n)); c.distributions[i].alphabetSize > largestPrefixAlphabet {
					return avutil.ErrInvalidData
				}
			}
		}
	}
	for i := range c.distributions {
		s := &c.distributions[i]
		if c.isPrefix {
			err = s.readPrefixCodes(d.parser)
		} else {
			err = s.readFrequencies(d.parser, 1<<c.logAlphabetSize)
		}
		if err == nil {
			err = d.check()
		}
		if err != nil {
			return err
		}
	}
	if !c.isPrefix {
		for i := range c.distributions {
			if err := c.distributions[i].makeBuckets(c.logAlphabetSize); err != nil {
				return err
			}
		}
	}
	d.codes = c
	return nil
}

// readGroups reads which contexts have the same distribution.
//
// Parameters:
//   - c: gets the groups.
//   - contexts: the number of contexts.
//
// The result is the number of distributions.
func (d *entropyDecoder) readGroups(c *codes, contexts int) (int, error) {
	c.groups = make([]uint8, contexts)
	if contexts == 1 {
		return 1, nil
	}
	if d.bits.Flag() {
		n := int(d.bits.Bits(2))
		for i := range c.groups {
			c.groups[i] = uint8(d.bits.Bits(n))
		}
	} else {
		moveToFront := d.bits.Flag()
		if err := d.readCodes(1, contexts <= 2); err != nil {
			return 0, err
		}
		for i := range c.groups {
			group, err := d.next(0)
			if err != nil {
				return 0, err
			}
			c.groups[i] = uint8(group)
		}
		d.state, d.left, d.decoded = -1, 0, 0
		if moveToFront {
			var order [256]uint8
			for i := range order {
				order[i] = uint8(i)
			}
			for i, index := range c.groups {
				group := order[index]
				copy(order[1:], order[:index])
				order[0], c.groups[i] = group, group
			}
		}
	}
	count := 0
	for _, group := range c.groups {
		count = max(count, int(group)+1)
	}
	if count > contexts {
		return 0, avutil.ErrInvalidData
	}
	return count, d.check()
}

// readFrequencies reads the frequencies of the symbols.
//
// Parameters:
//   - p: the reader.
//   - most: the largest number of symbols.
func (s *distribution) readFrequencies(p *parser, most int) error {
	const total = 1 << ansBits
	s.unique = -1
	if p.bits.Flag() {
		if p.bits.Flag() { // Two symbols.
			a, b := p.byteNumber(), p.byteNumber()
			if a == b {
				return avutil.ErrInvalidData
			}
			s.frequency[a] = p.bits.Bits(ansBits)
			s.frequency[b] = total - s.frequency[a]
			if s.frequency[a] == 0 {
				s.unique = b
			}
			s.alphabetSize = 1 + max(a, b)
		} else { // One symbol.
			s.unique = p.byteNumber()
			s.frequency[s.unique] = total
			s.alphabetSize = 1 + s.unique
		}
		return s.checkSize(most)
	}
	if p.bits.Flag() { // The frequencies are equal.
		s.alphabetSize = p.byteNumber() + 1
		for i := range s.alphabetSize {
			if s.frequency[i] = uint32(total / s.alphabetSize); i < total%s.alphabetSize {
				s.frequency[i]++
			}
		}
		return s.checkSize(most)
	}

	n := 0
	for n < 3 && p.bits.Flag() {
		n++
	}
	shift := (int(p.bits.Bits(n)) | 1<<n) - 1
	s.alphabetSize = p.byteNumber() + 3
	if shift > 13 {
		return avutil.ErrInvalidData
	}
	if err := s.checkSize(most); err != nil {
		return err
	}
	const repeat = 13
	var logs, same [258]uint8
	largest, omitted := -1, -1 // The data does not contain the largest frequency.
	for i := 0; i < s.alphabetSize; i++ {
		if logs[i] = uint8(p.bits.VLC(frequencyCodes)); logs[i] == repeat {
			count := p.byteNumber()
			same[i] = uint8(count + 5)
			i += count + 3
		} else if int(logs[i]) > largest {
			largest, omitted = int(logs[i]), i
		}
	}
	if omitted < 0 || omitted+1 < s.alphabetSize && logs[omitted+1] == repeat {
		return avutil.ErrInvalidData
	}
	sum, before, left := uint32(0), uint32(0), 0
	for i := range s.alphabetSize {
		if same[i] != 0 {
			left, before = int(same[i])-1, 0
			if i > 0 {
				before = s.frequency[i-1]
			}
		}
		log := int(logs[i])
		switch {
		case left > 0:
			s.frequency[i] = before
			left--
		case i == omitted || log == 0:
			continue
		case log == 1:
			s.frequency[i] = 1
		default:
			n := min(max(0, shift-(ansBits-log+1)>>1), log-1)
			s.frequency[i] = 1<<(log-1) + p.bits.Bits(n)<<(log-1-n)
		}
		sum += s.frequency[i]
	}
	s.frequency[omitted] = total - sum
	return nil
}

// checkSize returns an error if there are too many symbols.
//
// Parameters:
//   - most: the largest number of symbols.
func (s *distribution) checkSize(most int) error {
	if s.alphabetSize > most {
		return avutil.ErrInvalidData
	}
	return nil
}

// makeBuckets divides the range of the numeral system into buckets with one or two symbols.
//
// Parameters:
//   - logAlphabetSize: the logarithm of the number of buckets.
func (s *distribution) makeBuckets(logAlphabetSize int) error {
	s.bucketBits = ansBits - logAlphabetSize
	size, count := uint32(1)<<s.bucketBits, 1<<logAlphabetSize
	if s.unique >= 0 {
		for i := range count {
			s.symbol[i], s.offset[i] = uint16(s.unique), uint16(size*uint32(i))
		}
		return nil
	}
	var over, under []int // The buckets with too many numbers and with too few.
	for i := range count {
		if i < s.alphabetSize {
			s.cutoff[i], s.symbol[i] = uint16(s.frequency[i]), uint16(i)
		}
		if cutoff := uint32(s.cutoff[i]); cutoff > size {
			over = append(over, i)
		} else if cutoff < size {
			under = append(under, i)
		}
	}
	for len(over) > 0 {
		if len(under) == 0 {
			return avutil.ErrInvalidData
		}
		u, o := under[len(under)-1], over[len(over)-1]
		under, over = under[:len(under)-1], over[:len(over)-1]
		s.cutoff[o] -= uint16(size) - s.cutoff[u]
		s.symbol[u], s.offset[u] = uint16(o), s.cutoff[o]
		if cutoff := uint32(s.cutoff[o]); cutoff < size {
			under = append(under, o)
		} else if cutoff > size {
			over = append(over, o)
		}
	}
	for i := range count {
		if uint32(s.cutoff[i]) == size {
			s.symbol[i], s.offset[i], s.cutoff[i] = uint16(i), 0, 0
		} else {
			s.offset[i] -= s.cutoff[i]
		}
	}
	return nil
}

// makeTable makes the table for prefix codes. The codes are in ascending order of their lengths and then of their symbols.
//
// Parameters:
//   - size: the number of bits in an index of the table.
//   - lengths: the length for each symbol, or zero.
func makeTable(size int, lengths []int8) (*bitio.VLC, error) {
	var sorted []int8
	var symbols []int16
	for length := int8(1); int(length) <= size; length++ {
		for symbol, l := range lengths {
			if l == length {
				sorted, symbols = append(sorted, l), append(symbols, int16(symbol))
			}
		}
	}
	return newTable(size, sorted, symbols)
}

// readPrefixCodes reads the prefix codes of the symbols.
//
// Parameters:
//   - p: the reader.
func (s *distribution) readPrefixCodes(p *parser) error {
	if s.alphabetSize == 1 {
		return nil
	}
	first := int(p.bits.Bits(2))
	if first == 1 {
		return s.readFewCodes(p)
	}
	// The lengths of the codes are also codes.
	var lengths [18]int8
	total, count := 0, 0
	for i := first; i < len(lengths) && total < 32; i++ {
		length := p.bits.VLC(lengthCodes)
		if lengths[lengthOrder[i]] = int8(length); length != 0 {
			total += 32 >> length
			count++
		}
	}
	if total != 32 && count >= 2 || count < 1 {
		return avutil.ErrInvalidData
	}
	table, err := makeTable(5, lengths[:])
	if err != nil {
		return err
	}
	symbols, err := s.readLengths(p, table)
	if err != nil {
		return err
	}
	s.table, err = makeTable(15, symbols)
	return err
}

// readLengths reads the lengths of the prefix codes.
//
// Parameters:
//   - p: the reader.
//   - table: the codes of the lengths.
func (s *distribution) readLengths(p *parser, table *bitio.VLC) ([]int8, error) {
	const full = 1 << 15
	lengths := make([]int8, s.alphabetSize)
	total, unused, before := 0, s.alphabetSize, int32(8)
	repeated, zeros := 0, 0 // The size of the present group of equal lengths.
	for i := 0; i < len(lengths) && total < full; i++ {
		length := p.bits.VLC(table)
		if length < 0 {
			return nil, avutil.ErrInvalidData
		}
		if err := p.check(); err != nil {
			return nil, err
		}
		switch length {
		case 16: // Repeat the last length.
			extra := 3 + int(p.bits.Bits(2))
			if repeated > 0 {
				extra += 4*(repeated-2) - repeated
			}
			extra = min(extra, len(lengths)-i)
			for j := range extra {
				lengths[i+j] = int8(before)
			}
			total += full >> before * extra
			unused -= extra
			i += extra - 1
			repeated, zeros = repeated+extra, 0
		case 17: // Symbols without a code.
			extra := 3 + int(p.bits.Bits(3))
			if zeros > 0 {
				extra += 8*(zeros-2) - zeros
			}
			extra = min(extra, len(lengths)-i)
			i += extra - 1
			repeated, zeros = 0, zeros+extra
		default:
			lengths[i] = int8(length)
			if repeated, zeros = 0, 0; length != 0 {
				total += full >> length
				before = length
				unused--
			}
		}
	}
	if total != full && unused < len(lengths)-1 {
		return nil, avutil.ErrInvalidData
	}
	return lengths, nil
}

// readFewCodes reads the prefix codes if there are not more than 4 symbols.
//
// Parameters:
//   - p: the reader.
func (s *distribution) readFewCodes(p *parser) error {
	symbols := make([]int16, 1+p.bits.Bits(2))
	for i := range symbols {
		symbols[i] = int16(p.bits.Bits(bits.Len(uint(s.alphabetSize - 1))))
	}
	forms := [][]int8{{}, {1, 1}, {1, 2, 2}, {2, 2, 2, 2}, {1, 2, 3, 3}}
	form := len(symbols) - 1
	if form == 0 {
		s.only = uint32(symbols[0])
		return nil
	}
	if form == 3 && p.bits.Flag() {
		form++
	}
	// The symbols that have codes of the same length are in ascending order.
	lengths := forms[form]
	for start := 0; start < len(symbols); {
		end := start + 1
		for end < len(symbols) && lengths[end] == lengths[start] {
			end++
		}
		slices.Sort(symbols[start:end])
		start = end
	}
	var err error
	s.table, err = newTable(int(lengths[len(lengths)-1]), lengths, symbols)
	return err
}
