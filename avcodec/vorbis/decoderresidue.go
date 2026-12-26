// Vorbis I decoder
// Author: Denes Balatoni ( dbalatoni programozo hu )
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

// Ported to Go from libavcodec/vorbisdec.c in FFmpeg 9.1.

package vorbis

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	passes        = 8
	maxPartitions = 1<<16 - 1
)

// residue contains the parameters for the fine structure of the spectrum. The stream divides it into partitions, and each
// partition has a class. The decoder adds the vectors of several passes.
type residue struct {
	kind       int // The sequence of the numbers: refer to the functions with the type vectorAdder.
	begin, end int
	size       int // The number of values in a partition.
	partitions int
	classes    [][passes]*codebook // The codebook for each pass, or nil if the class ignores the pass.
	passes     int                 // The number of passes in use.
	classBook  *codebook           // One code of this codebook has the classes of several partitions.
	numbers    []uint8             // The class of each partition, for all channels.
}

// readResidues reads the parameters of the residues.
func (r *setupReader) readResidues() error {
	for range r.Bits(6) + 1 {
		v := &residue{kind: int(r.Bits(16)), begin: int(r.Bits(24)), end: int(r.Bits(24)), size: int(r.Bits(24)) + 1}
		if v.kind >= len(vectorAdders) || v.begin > v.end || (v.end-v.begin)/v.size > maxPartitions {
			return incorrect("residue")
		}
		v.partitions = (v.end - v.begin) / v.size
		v.classes = make([][passes]*codebook, r.Bits(6)+1)
		number, err := r.index(8, len(r.codebooks))
		if err != nil {
			return err
		}
		v.classBook = &r.codebooks[number]
		v.numbers = make([]uint8, v.partitions*r.format.channels)

		var cascades [64]uint32 // The passes that each class uses.
		for i := range v.classes {
			cascades[i] = r.Bits(3)
			if r.Flag() {
				cascades[i] |= r.Bits(5) << 3
			}
		}
		for i := range v.classes {
			for pass := range passes {
				if cascades[i]>>pass&1 == 0 {
					continue
				}
				if number, err = r.index(8, len(r.codebooks)); err != nil {
					return err
				}
				v.passes = max(v.passes, pass+1)
				if book := &r.codebooks[number]; len(book.vectors) > 0 {
					v.classes[i][pass] = book
				}
			}
		}
		r.residues = append(r.residues, v)
	}
	return nil
}

// decode reads the residues of the channels in a submap.
//
// Parameters:
//   - r: the reader for the packet.
//   - dst: the function adds the residues to it. The channels follow each other.
//   - length: the number of values for each channel.
//   - skipped: tells which channels have no residue. The function changes it.
func (v *residue) decode(r *bitio.LittleReader, dst []float32, length int, skipped []bool) error {
	channels, limit := len(skipped), v.end
	if v.kind == 2 {
		// The stream contains the values of all channels as one vector.
		if !slices.Contains(skipped, false) {
			return nil
		}
		skipped[0], skipped, limit = false, skipped[:1], v.end/channels
	}
	partitions, isLong := v.partitions, false
	if excess := (channels-1)*length + limit - len(dst); excess > 0 {
		// Some files of libvorbis have one partition too many.
		if excess > v.size*len(skipped)/channels {
			return incorrect("size of a residue")
		}
		partitions, isLong = partitions-1, true
	}
	add := vectorAdders[v.kind]
	perCode := v.classBook.dimensions
	for pass := range max(v.passes, 1) {
		for first := 0; first < partitions; first += perCode {
			if pass == 0 {
				if err := v.readClasses(r, first, partitions, skipped); err != nil {
					return err
				}
			}
			for i := first; i < min(first+perCode, partitions); i++ {
				for channel, skip := range skipped {
					if skip {
						continue
					}
					book := v.classes[v.numbers[channel*partitions+i]][pass]
					if book == nil {
						continue
					}
					if r.Left() < 0 {
						return nil
					}
					if !add(r, book, dst[channel*length:], v.begin+i*v.size, v.size/book.dimensions, length, channels) {
						return incorrect("residue")
					}
				}
			}
		}
		if isLong && pass == 0 {
			for _, skip := range skipped {
				if !skip {
					r.VLC(v.classBook.codes)
				}
			}
		}
	}
	return nil
}

// readClasses reads the classes of several partitions. The number of partitions is the size of a vector in the codebook.
//
// Parameters:
//   - r: the reader for the packet.
//   - first: the first partition.
//   - partitions: the number of partitions of each channel.
//   - skipped: refer to decode.
func (v *residue) readClasses(r *bitio.LittleReader, first, partitions int, skipped []bool) error {
	for channel, skip := range skipped {
		if skip {
			continue
		}
		code := int(r.VLC(v.classBook.codes))
		if code < 0 {
			return incorrect("class of a residue")
		}
		numbers := v.numbers[channel*partitions:][:partitions]
		for i := first + v.classBook.dimensions - 1; i >= first; i-- {
			if i < partitions {
				numbers[i] = uint8(code % len(v.classes))
			}
			code /= len(v.classes)
		}
	}
	return nil
}

// vectorAdder reads the vectors of a partition and adds them. The result is false if a code does not exist. The parameters are:
//   - r: the reader for the packet.
//   - book: the codebook.
//   - dst: the values. They start with the first value of the channel.
//   - start: the first value of the partition.
//   - count: the number of vectors.
//   - length: the distance between the channels in dst.
//   - channels: the number of channels.
type vectorAdder func(r *bitio.LittleReader, book *codebook, dst []float32, start, count, length, channels int) bool

// vectorAdders contains the function for each kind of residue.
var vectorAdders = [...]vectorAdder{addSpread, addContinuous, addInterleaved}

// addSpread adds vectors whose values have a constant distance. The parameters are as in [vectorAdder].
func addSpread(r *bitio.LittleReader, book *codebook, dst []float32, start, count, _, _ int) bool {
	n := book.dimensions
	for i := range count {
		code := int(r.VLC(book.codes))
		if code < 0 {
			return false
		}
		for j, v := range book.vectors[code*n:][:n] {
			dst[start+i+j*count] += v
		}
	}
	return true
}

// addContinuous adds vectors that follow each other. The parameters are as in [vectorAdder].
func addContinuous(r *bitio.LittleReader, book *codebook, dst []float32, start, count, _, _ int) bool {
	n := book.dimensions
	dst = dst[start:][:count*n]
	for ; len(dst) > 0; dst = dst[n:] {
		code := int(r.VLC(book.codes))
		if code < 0 {
			return false
		}
		values := dst[:n]
		for j, v := range book.vectors[code*n:][:n] {
			values[j] += v
		}
	}
	return true
}

// addInterleaved adds vectors that contain the values of all channels in turn. The parameters are as in [vectorAdder].
func addInterleaved(r *bitio.LittleReader, book *codebook, dst []float32, start, count, length, channels int) bool {
	n := book.dimensions
	switch {
	case channels == 1:
		return addContinuous(r, book, dst, start, count, length, channels)
	case channels == 2 && start%2 == 0 && n%2 == 0:
		return addPairs(r, book, dst[start/2:][:count*n/2], dst[length+start/2:][:count*n/2], count)
	}
	position, channel := start/channels, start%channels
	for range count {
		code := int(r.VLC(book.codes))
		if code < 0 {
			return false
		}
		for _, v := range book.vectors[code*n:][:n] {
			dst[position+channel*length] += v
			if channel++; channel == channels {
				position, channel = position+1, 0
			}
		}
	}
	return true
}

// addPairs is [addInterleaved] for two channels. Most files use it.
//
// Parameters:
//   - r: the reader for the packet.
//   - book: the codebook. It has an even number of dimensions.
//   - left, right: the values of each channel.
//   - count: the number of vectors.
func addPairs(r *bitio.LittleReader, book *codebook, left, right []float32, count int) bool {
	n := book.dimensions
	for i := range count {
		code := int(r.VLC(book.codes))
		if code < 0 {
			return false
		}
		vector := book.vectors[code*n:][:n]
		first, second := left[i*n/2:][:n/2], right[i*n/2:][:n/2]
		for j := range first {
			first[j] += vector[2*j]
			second[j] += vector[2*j+1]
		}
	}
	return true
}
