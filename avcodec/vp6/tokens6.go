// Coefficients of VP6
// Copyright (C) 2006 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vp6.c in FFmpeg 9.1.

package vp6

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// codes has the Huffman codes of the coefficients. Most fields have an index for luma or chroma.
type codes struct {
	reader     bitio.Reader
	first      [2]*bitio.VLC
	others     [2][3][4]*bitio.VLC // The other indexes are the last kind of token and the group.
	runCodes   [2]*bitio.VLC       // The index is that of the field runs.
	emptyFirst [2]int              // The number of the next blocks that have no first coefficient.
	emptyOther [2]int              // The number of the next blocks that have no other coefficients.
}

// These are the symbols of the codes for the coefficients. The symbols between them are numbers. Refer to largeNumbers.
const (
	symbolZero  = 0
	symbolLarge = 5
	symbolEnd   = 11
)

// readTokenModel implements [version].
func (v *vp6) readTokenModel(l *layer) error {
	latest := [11]uint8{128, 128, 128, 128, 128, 128, 128, 128, 128, 128, 128}
	for plane := range firstChanges6 {
		l.updateTokens(&latest, &l.model.first[plane], &firstChanges6[plane])
	}
	if l.coder.Bit(128) {
		for i := 1; i < len(v.order); i++ {
			if l.coder.Bit(orderChanges6[i]) {
				v.order[i] = uint8(l.coder.Bits(4))
			}
		}
		v.setOrder()
	}
	for i := range runChanges6 {
		for j, change := range runChanges6[i] {
			l.update(&v.runs[i][j], change)
		}
	}
	l.updateOthers(&latest, &otherChanges6)
	if v.hasCodes {
		if v.hasSecond {
			return v.makeCodes(&l.model)
		}
		return nil // Without a second part, there are no codes. FFmpeg then does not calculate the probabilities below.
	}
	for plane := range l.model.first {
		for context := range firstLines6 {
			for node, line := range firstLines6[context] {
				l.model.firstTokens[plane][context][node] = onLine(l.model.first[plane][node], line, 255)
			}
		}
	}
	return nil
}

// makeCodes makes the Huffman codes from the probabilities.
//
// Parameters:
//   - m: the probabilities.
func (v *vp6) makeCodes(m *model) (err error) {
	// set makes one of the codes.
	set := func(vlc **bitio.VLC, probabilities, nodes []uint8) {
		if e := makeCode(vlc, probabilities, nodes); e != nil {
			err = e
		}
	}
	for plane := range v.first {
		set(&v.first[plane], m.first[plane][:], tokenNodes6[:])
		set(&v.runCodes[plane], v.runs[plane][:], runNodes6[:])
		for kind := range v.others[plane] {
			for group := range v.others[plane][kind] {
				set(&v.others[plane][kind][group], m.others[plane][kind][group][:], tokenNodes6[:])
			}
		}
	}
	v.emptyFirst, v.emptyOther = [2]int{}, [2]int{}
	return err
}

// makeCode makes a Huffman code for the leaves of a binary tree with probabilities.
//
// Parameters:
//   - vlc: gets the code.
//   - probabilities: the probability of the first branch at each inner node.
//   - nodes: the two branches of each inner node. The inner nodes have the numbers after those of the symbols.
func makeCode(vlc **bitio.VLC, probabilities, nodes []uint8) (err error) {
	const size = 9
	symbols := len(nodes)/2 + 1
	var counts [23]uint32
	counts[symbols] = 256
	for i := range symbols - 1 {
		count, p := counts[symbols+i], uint32(probabilities[i])
		counts[nodes[2*i]] = max(count*p>>8, 1)
		counts[nodes[2*i+1]] = max(count*(255-p)>>8, 1)
	}
	*vlc, err = bitio.NewVLC(size, bitio.HuffmanCodes(counts[:symbols], true, true))
	return err
}

// readTokens implements [version].
func (v *vp6) readTokens(l *layer, x int) error {
	if v.hasCodes && v.hasSecond {
		return v.readCodes(l)
	}
	c := &l.coder
	if v.hasSecond {
		c = &v.second
	}
	if c.IsExhausted() {
		return picture.Invalid("end of the coefficients")
	}
	for i := range l.coefficients {
		left, above := &l.left[leftOf(i)], &l.above[l.position(i, x)]
		b := &l.coefficients[i]
		end := v.readBlock(l, c, b, i>>2, left.context+above.context)
		left.context = 0
		if b[0] != 0 {
			left.context = 1
		}
		above.context = left.context
		l.largest[i] = v.largest[min(end, 63)]
	}
	return nil
}

// readBlock decodes the coefficients of a block. It returns the number of positions before the end, or more than 63.
//
// Parameters:
//   - c: the coder.
//   - b: gets the coefficients.
//   - plane: 0 for luma, and 1 for chroma.
//   - context: the context of the first coefficient.
func (v *vp6) readBlock(l *layer, c *vpx.Coder, b *blocks.Block, plane int, context uint8) int {
	others, tokens := &l.model.first[plane], &l.model.firstTokens[plane][context]
	kind, factor := tokenOne, int32(1)
	for i := 0; ; {
		// After a run of zeros, there is always a number.
		if i > 1 && kind == tokenZero || c.Bit(tokens[0]) {
			size, context := readSize(c, tokens, others)
			if context == 4 {
				size = readMore(c, size)
			}
			if c.Bit(128) {
				size = -size
			}
			kind = min(int(context), tokenLarge)
			b[blocks.Zigzag[v.positions[i]]] = int16(size * factor)
			i++
		} else {
			kind = tokenZero
			if i == 0 {
				i++
			} else {
				if !c.Bit(tokens[1]) {
					return i
				}
				i += readRun(c, &v.runs[runIndex(i)])
			}
		}
		if i >= len(b) {
			return i
		}
		others = &l.model.others[plane][kind][groups6[i]]
		tokens, factor = (*[5]uint8)(others[:]), l.otherFactor
	}
}

// runIndex returns the index in the field runs.
//
// Parameters:
//   - i: the position of the first zero.
func runIndex(i int) int {
	if i >= 6 {
		return 1
	}
	return 0
}

// readRun decodes the number of zeros.
//
// Parameters:
//   - c: the coder.
//   - p: the probabilities.
func readRun(c *vpx.Coder, p *[14]uint8) int {
	run := c.Tree(runTree, p[:8])
	if run == 0 {
		run = 9
		for bit, p := range p[8:] {
			run += c.Number(p) << bit
		}
	}
	return run
}

// readCodes decodes the coefficients of a macroblock from the Huffman codes.
func (v *vp6) readCodes(l *layer) error {
	for i := range l.coefficients {
		end, err := v.readCodedBlock(&l.coefficients[i], i>>2, l.otherFactor)
		if err != nil {
			return err
		}
		l.largest[i] = v.largest[min(end, 63)]
	}
	return nil
}

// readCodedBlock decodes the coefficients of a block. Refer to readBlock for the result.
//
// Parameters:
//   - b: gets the coefficients.
//   - plane: 0 for luma, and 1 for chroma.
//   - factor: the factor of the coefficients after the first one.
func (v *vp6) readCodedBlock(b *blocks.Block, plane int, factor int32) (int, error) {
	r, vlc := &v.reader, v.first[plane]
	for i := 0; ; {
		kind, step := tokenZero, 1
		if i == 0 && v.emptyFirst[plane] > 0 {
			v.emptyFirst[plane]--
		} else if i == 1 && v.emptyOther[plane] > 0 {
			v.emptyOther[plane]--
			return i, nil
		} else {
			if r.Left() <= 0 {
				return 0, picture.Invalid("end of the coefficients")
			}
			switch symbol := r.VLC(vlc); {
			case symbol == symbolZero && i == 0:
				v.emptyFirst[plane] = readEmpty(r)
			case symbol == symbolZero:
				if step += int(r.VLC(v.runCodes[runIndex(i)])); step >= 9 {
					step += int(r.Bits(6))
				}
			case symbol == symbolEnd:
				if i == 1 {
					v.emptyOther[plane] = readEmpty(r)
				}
				return i, nil
			default:
				size := symbol
				if size >= symbolLarge {
					number := &largeNumbers[size-symbolLarge]
					size = number.base + int32(r.Bits(len(number.bits)))
				}
				if kind = tokenOne; size > 1 {
					kind = tokenLarge
				}
				if r.Flag() {
					size = -size
				}
				if i > 0 {
					size *= factor
				}
				b[blocks.Zigzag[v.positions[i]]] = int16(size)
			}
		}
		if i += step; i >= len(b) {
			return i, nil
		}
		vlc = v.others[plane][kind][min(groups6[i], 3)]
	}
}

// readEmpty decodes the number of blocks without coefficients.
//
// Parameters:
//   - r: the data.
func readEmpty(r *bitio.Reader) int {
	number := int(r.Bits(2))
	switch number {
	case 2:
		number += int(r.Bits(2))
	case 3:
		if r.Flag() {
			number = 10 + int(r.Bits(6))
		} else {
			number = 6 + int(r.Bits(2))
		}
	}
	return number
}
