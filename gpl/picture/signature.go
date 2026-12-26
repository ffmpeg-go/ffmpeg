// MPEG-7 video signature
// Copyright (c) 2017 Gerion Entrup
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_signature.c and libavfilter/signature.h in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "signature", Description: "Calculate the MPEG-7 video signature",
		Options: []string{"detectmode", "nb_inputs", "filename", "format", "th_d", "th_dc", "th_xh", "th_di", "th_it"}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &signer{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p gray nv12 nv21"),
				mode:         signatureMode(o.NamedInt("detectmode", 0, 0, 2, map[string]int{"off": 0, "full": 1, "fast": 2})),
				streams:      make([]signedStream, o.Int("nb_inputs", 1, 1, math.MaxInt32)), name: o.String("filename", ""),
				xml: o.NamedInt("format", 0, 0, 1, map[string]int{"binary": 0, "xml": 1}) == 1,
				matcher: signatureMatcher{
					wordLimit: o.Int("th_d", 9000, 1, math.MaxInt32), wordsLimit: o.Int("th_dc", 60000, 1, math.MaxInt32),
					frameLimit: o.Int("th_xh", 116, 1, math.MaxInt32), least: o.Int("th_di", 0, 0, math.MaxInt32),
					goodShare: o.Float("th_it", 0.5, 0, 1),
				},
			}
			if _, err := s.fileName(0); err != nil {
				return nil, err
			}
			c.SetInputs(avfilter.NumberedPads("in", avutil.MediaVideo, len(s.streams)))
			return s, nil
		},
	})
}

// signatureMode tells how to compare the streams.
type signatureMode int

const (
	signatureOff  signatureMode = iota // Do not compare the streams.
	signatureFull                      // Find the best part that is equal.
	signatureFast                      // Stop after the first part that is equal.
)

// signer calculates the signatures of the input streams. It can write them to files and find equal parts of the streams.
type signer struct {
	pixels.FormatFilter
	mode    signatureMode
	name    string // The name of the file, or a pattern for the names.
	xml     bool   // Write a text file.
	streams []signedStream
	matcher signatureMatcher
	pts     int64 // The end of the first stream.
}

// AcceptsAllSizes tells the graph that the inputs can have different sizes.
func (s *signer) AcceptsAllSizes() {}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *signer) ConfigureOutput(*avfilter.Link) error {
	for i, in := range s.Context.Inputs {
		if in.Width < signatureCells || in.Height < signatureCells {
			return fmt.Errorf("the picture must have a minimum of %dx%[1]d pixels", signatureCells)
		}
		s.streams[i].configure(in)
		if s.streams[i].rounds {
			s.Context.Log("Input dimension too high for precise calculation, numbers will be rounded.")
		}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (s *signer) Activate() error {
	c := s.Context
	if c.StopIfClosed() {
		return nil
	}
	out, ended := c.Outputs[0], true
	for i, in := range c.Inputs {
		for in.Queued() > 0 {
			frame := in.Next()
			s.streams[i].add(frame)
			if i > 0 {
				frame.Release()
			} else if err := out.Push(frame); err != nil {
				return err
			}
		}
		status, pts := in.Status()
		if status == nil {
			ended = false
			if out.Wanted() {
				in.Request()
			}
			continue
		}
		if i == 0 {
			s.pts = pts
		}
		if err := s.finish(i); err != nil {
			return err
		}
	}
	if ended {
		s.compare()
		out.Finish(io.EOF, s.pts)
	}
	return nil
}

// finish writes the file for a stream, if this is not done.
//
// Parameters:
//   - index: the index of the stream.
func (s *signer) finish(index int) error {
	stream := &s.streams[index]
	if stream.finished {
		return nil
	}
	stream.finished = true
	stream.makeSegments()
	name, err := s.fileName(index)
	if name == "" || err != nil {
		return err
	}
	if len(stream.frames) == 0 {
		return errors.New("a stream without frames has no signature")
	}
	if s.xml {
		return stream.writeText(name)
	}
	return stream.writeBinary(name)
}

// compare finds equal parts in each pair of streams.
func (s *signer) compare() {
	if s.mode == signatureOff {
		return
	}
	for i := range s.streams {
		for j := i + 1; j < len(s.streams); j++ {
			first, second := &s.streams[i], &s.streams[j]
			match, found := s.matcher.compare(first, second, s.mode)
			if !found {
				s.Context.Log("no matching of video %d and %d", i, j)
				continue
			}
			s.Context.Log("matching of video %d at %f and %d at %f, %d frames matching", i, first.seconds(match.first), j, second.seconds(match.second), match.frames)
			if match.whole {
				s.Context.Log("whole video matching")
			}
		}
	}
}

// signaturePattern finds the parts of a file name that the number of the stream replaces.
var signaturePattern = regexp.MustCompile(`%(\d*)([%d]?)`)

// fileName returns the name of the file for a stream.
//
// Parameters:
//   - index: the index of the stream.
func (s *signer) fileName(index int) (string, error) {
	if len(s.streams) == 1 || s.name == "" {
		return s.name, nil
	}
	numbers, correct := 0, true
	name := signaturePattern.ReplaceAllStringFunc(s.name, func(text string) string {
		if text[len(text)-1] == 'd' {
			numbers++
			digits, _ := strconv.Atoi(text[1 : len(text)-1])
			return fmt.Sprintf("%0*d", digits, index)
		}
		correct = correct && strings.HasSuffix(text[1:], "%")
		return "%"
	})
	if !correct || numbers != 1 {
		return "", errors.New("the filename must contain %d or %0nd, if there is more than one input")
	}
	return name, nil
}

const (
	signatureCells    = 32  // The number of cells in the width and in the height of a picture.
	signatureElements = 380 // The number of elements in the signature of a frame.
	signatureDigits   = 5   // The number of elements in a byte.
	signatureWords    = 5   // The number of words for a frame.

	segmentStep   = 45 // The number of frames from the start of a segment to the start of the next one.
	segmentLength = 2 * segmentStep

	// signatureUnit is the smallest number that is a multiple of the number of cells in all blocks. All mean values are integers with it.
	signatureUnit = 476985600
	// roundedUnit replaces signatureUnit if the numbers are too large.
	roundedUnit = 65536
)

// signaturePowers has the factors for the elements in a byte. An element has the value 0, 1 or 2.
var signaturePowers = [signatureDigits]uint8{81, 27, 9, 3, 1}

// wordElements has the elements that are in each word.
var wordElements = [signatureWords][signatureDigits]int{
	{210, 217, 219, 274, 334}, {44, 175, 233, 270, 273}, {57, 70, 103, 237, 269}, {100, 285, 295, 337, 354}, {101, 102, 111, 275, 296},
}

// frameSignature is the signature of a frame.
type frameSignature struct {
	pts        int64
	confidence uint8
	words      [signatureWords]uint8
	elements   [signatureElements / signatureDigits]uint8
}

// signatureSegment tells which words are in a part of a stream. Each word has a set of 243 bits. The first bit is the highest one in the
// first byte.
type signatureSegment struct {
	first, last int // The indexes of the frames.
	sets        [signatureWords][31]uint8
}

// signedStream has the signature of a stream.
type signedStream struct {
	timeBase      avutil.Rational
	width, height int
	columns, rows []int // The cell for each column and for each row of the picture.
	factors       [signatureCells][signatureCells]uint64
	divisor       uint64 // The divisor for the products with the factors.
	rounds        bool   // The numbers are too large for the exact calculation.
	unit          int64  // The sum for a cell in which all pixels have the value 1.

	frames   []frameSignature
	segments []signatureSegment
	finished bool
}

// cellsOf returns the cell for each line of a picture, and a factor for each cell. The factor compensates for the number of lines in the
// cell: the product is equal for all cells.
//
// Parameters:
//   - size: the number of lines.
func cellsOf(size int) (cells []int, factors [signatureCells]int, product int) {
	cells = make([]int, size)
	var counts [signatureCells]int
	for i := range cells {
		cells[i] = i * signatureCells / size
		counts[cells[i]]++
	}
	small, large := size/signatureCells, 1
	if size%signatureCells != 0 {
		large = small + 1
	}
	for i, count := range counts {
		factors[i] = small
		if count == small {
			factors[i] = large
		}
	}
	return cells, factors, small * large
}

// configure prepares the calculation.
//
// Parameters:
//   - in: the link that supplies the frames.
func (s *signedStream) configure(in *avfilter.Link) {
	s.timeBase, s.width, s.height = in.TimeBase, in.Width, in.Height
	columns, rows := uint64(in.Width/signatureCells), uint64(in.Height/signatureCells)
	s.rounds = columns*(columns+1)*(rows*uint64(in.Height)/signatureCells+1) > math.MaxInt64/(signatureUnit*255)
	var across, down [signatureCells]int
	var productX, productY int
	s.columns, across, productX = cellsOf(in.Width)
	s.rows, down, productY = cellsOf(in.Height)
	unit, product := uint64(signatureUnit), int64(productX)*int64(productY)
	s.divisor, s.unit = 1, signatureUnit*product
	if s.rounds {
		unit, s.divisor, s.unit = roundedUnit, uint64(product), roundedUnit
	}
	for y := range s.factors {
		for x := range s.factors[y] {
			s.factors[y][x] = uint64(down[y]) * uint64(across[x]) * unit
		}
	}
}

// seconds returns the time of a frame.
//
// Parameters:
//   - index: the index of the frame.
func (s *signedStream) seconds(index int) float64 {
	return float64(s.frames[index].pts) * float64(s.timeBase.Num) / float64(s.timeBase.Den)
}

// cellSums has, for each cell, the sum of all cells above it and at its left side. The cell is also in the sum. The first row and the
// first column are zero.
type cellSums [signatureCells + 1][signatureCells + 1]uint64

// sumCells calculates the sums for a picture.
//
// Parameters:
//   - frame: the picture.
func (s *signedStream) sumCells(frame *avutil.Frame) (sums cellSums) {
	for y, cell := range s.rows {
		row := sums[cell+1][1:]
		pixels := frame.Data[0][y*frame.Linesize[0]:][:len(s.columns)]
		for x, column := range s.columns {
			row[column] += uint64(pixels[x])
		}
	}
	for y := range signatureCells {
		total := uint64(0)
		for x := range signatureCells {
			total += sums[y+1][x+1] * s.factors[y][x] / s.divisor
			sums[y+1][x+1] = sums[y][x+1] + total
		}
	}
	return sums
}

// mean returns the mean value of the cells in some blocks.
//
// Parameters:
//   - blocks: the blocks.
func (s *cellSums) mean(blocks []signatureBlock) int64 {
	sum, size := uint64(0), 0
	for _, b := range blocks {
		sum += s[b.bottom+1][b.right+1] + s[b.top][b.left] - s[b.bottom+1][b.left] - s[b.top][b.right+1]
		size += int(b.bottom-b.top+1) * int(b.right-b.left+1)
	}
	return int64(sum / uint64(size))
}

// add calculates the signature of a frame.
//
// Parameters:
//   - frame: the frame.
func (s *signedStream) add(frame *avutil.Frame) {
	const middle = 128
	signature := frameSignature{pts: frame.PTS}
	sums := s.sumCells(frame)
	digits := make([]uint8, 0, signatureElements)
	var differences []int64
	for _, category := range signatureCategories {
		var values, sizes []int64
		for blocks := range slices.Chunk(category.blocks, category.count) {
			value := sums.mean(blocks[:category.first])
			if category.first == category.count {
				value -= middle * s.unit
			} else {
				value -= sums.mean(blocks[category.first:])
				differences = append(differences, absolute(value*8/s.unit))
			}
			values, sizes = append(values, value), append(sizes, absolute(value))
		}
		slices.Sort(sizes)
		limit := sizes[int(float64(len(sizes))*0.333)]
		for _, value := range values {
			digit := uint8(1)
			if value < -limit {
				digit = 0
			} else if value > limit {
				digit = 2
			}
			digits = append(digits, digit)
		}
	}
	for i, digit := range digits {
		signature.elements[i/signatureDigits] += digit * signaturePowers[i%signatureDigits]
	}
	for i, elements := range wordElements {
		for j, element := range elements {
			signature.words[i] += digits[element] * signaturePowers[j]
		}
	}
	slices.Sort(differences)
	signature.confidence = uint8(min(differences[len(differences)/2], 255))
	s.frames = append(s.frames, signature)
}

// absolute returns the value without its sign.
//
// Parameters:
//   - v: the value.
func absolute(v int64) int64 { return max(v, -v) }

// makeSegments divides the stream into segments and finds the words in each segment.
func (s *signedStream) makeSegments() {
	for first := 0; first < len(s.frames); first += segmentStep {
		segment := signatureSegment{first: first, last: min(first+segmentLength, len(s.frames)) - 1}
		for _, frame := range s.frames[first : segment.last+1] {
			for i, word := range frame.words {
				segment.sets[i][word/8] |= 1 << (7 - word%8)
			}
		}
		s.segments = append(s.segments, segment)
	}
}
