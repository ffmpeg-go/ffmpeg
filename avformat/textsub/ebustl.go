// EBU STL demuxer
// Copyright (C) 2010 Laurent Aimar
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

// Ported to Go from modules/demux/stl.c in VLC 4.0 (development version).

package textsub

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ebu_stl", LongName: "EBU STL subtitles", Extensions: []string{"stl"}},
		Probe:      probeBroadcast, Open: openBroadcast,
	})
}

// These are the positions and the sizes in an EBU STL file. The file has a header, and then blocks of the same size.
const (
	broadcastMark       = 3 // The position of the text "STL25.01" or "STL30.01".
	broadcastRate       = 6
	broadcastBlocks     = 238 // The number of blocks.
	broadcastStart      = 256 // The time at the start of the program.
	broadcastHeaderSize = 1024
	broadcastBlockSize  = 128
)

// broadcastFrameRate returns the frame rate of an EBU STL file, or zero if the file has a different format.
//
// Parameters:
//   - start: the first bytes of the file.
func broadcastFrameRate(start []byte) int64 {
	const mark, version = "STL", ".01"
	if len(start) < 11 || string(start[broadcastMark:broadcastRate]) != mark || string(start[broadcastRate+2:11]) != version {
		return 0
	}
	switch string(start[broadcastRate : broadcastRate+2]) {
	case "25":
		return 25
	case "30":
		return 30
	}
	return 0
}

// probeBroadcast is the Probe function for EBU STL.
//
// Parameters:
//   - start: the first bytes of the file.
func probeBroadcast(start []byte) int {
	if broadcastFrameRate(start) == 0 {
		return 0
	}
	return avformat.ProbeScoreMax
}

// broadcastBlock is one block of a file. A subtitle with much text has more than one block.
type broadcastBlock []byte

// These are the numbers of the last block of a subtitle and of the blocks that are not a subtitle.
const (
	lastBlock       = 0xFF
	firstReserved   = 0xF0
	commentPosition = 15
)

// number returns the position of the block in its subtitle.
func (b broadcastBlock) number() byte { return b[3] }

// isText tells if the block contains text for the screen.
func (b broadcastBlock) isText() bool {
	return (b.number() < firstReserved || b.number() == lastBlock) && b[commentPosition] == 0
}

// subtitle returns the numbers of the group and of the subtitle.
func (b broadcastBlock) subtitle() uint32 { return binary.BigEndian.Uint32(b) &^ 0xFF }

// time returns a time as a number of frames.
//
// Parameters:
//   - position: 5 for the start, or 9 for the end.
//   - rate: the frame rate.
func (b broadcastBlock) time(position int, rate int64) int64 {
	t := b[position:]
	return clockTime([4]int{int(t[0]), int(t[1]), int(t[2]), int(t[3])}, rate)
}

// openBroadcast reads an EBU STL file.
//
// Parameters:
//   - in: the input.
func openBroadcast(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	header := make([]byte, broadcastHeaderSize)
	if in.Reader.Read(header) < len(header) {
		return nil, fmt.Errorf("the header of the EBU STL file is not complete: %w", avutil.ErrInvalidData)
	}
	rate := broadcastFrameRate(header)
	if rate == 0 {
		return nil, fmt.Errorf("the file is not an EBU STL file: %w", avutil.ErrInvalidData)
	}
	s := addStream(in, "ebu_stl", avutil.Rational{Num: 1, Den: int(rate)})
	s.Extradata = header

	q := &queue{}
	block := make(broadcastBlock, broadcastBlockSize)
	var open *avcodec.Packet // The subtitle whose last block did not come yet.
	for position := int64(broadcastHeaderSize); ; position += broadcastBlockSize {
		if in.Reader.Read(block) < len(block) {
			break
		}
		if !block.isText() {
			continue
		}
		if open != nil && broadcastBlock(open.Data).subtitle() == block.subtitle() {
			open.Data = append(open.Data, block...)
		} else {
			start := block.time(5, rate)
			open = q.add(block, position, start, max(block.time(9, rate)-start, 0))
		}
		if block.number() == lastBlock {
			open = nil
		}
	}
	if start := broadcastOffset(header, rate); start > 0 {
		q.sort(byTime)
		// Some files have a time that is after the first subtitle. Such a time cannot be correct.
		if len(q.subtitles) > 0 && q.subtitles[0].PTS >= start {
			for i := range q.subtitles {
				q.subtitles[i].PTS -= start
				q.subtitles[i].DTS -= start
			}
		}
	}
	if count, err := strconv.Atoi(string(bytes.TrimSpace(header[broadcastBlocks : broadcastBlocks+5]))); err != nil || count == 0 && len(q.subtitles) > 0 {
		in.Warn("The number of blocks in the header is not correct")
	}
	q.complete(in)
	return q, nil
}

// broadcastOffset returns the time at the start of the program as a number of frames, or zero if it is not correct.
//
// Parameters:
//   - header: the header of the file.
//   - rate: the frame rate.
func broadcastOffset(header []byte, rate int64) int64 {
	var clock [4]int
	for i, digits := range slices.Collect(slices.Chunk(header[broadcastStart:broadcastStart+8], 2)) {
		value, err := strconv.Atoi(string(digits))
		if err != nil || value < 0 {
			return 0
		}
		clock[i] = value
	}
	return clockTime(clock, rate)
}
