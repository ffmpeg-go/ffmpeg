// Raw FLAC demuxer
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavformat/flacdec.c in FFmpeg 9.1.

// Package flac contains the demuxer and the muxer for FLAC files.
package flac

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/flacpicture"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// maskTag is the tag that contains the layout if it is not the usual one for the number of channels.
const maskTag = "WAVEFORMATEXTENSIBLE_CHANNEL_MASK"

// maxMask contains all channels that the tag can have.
const maxMask = 1<<18 - 1

func init() {
	d := avformat.Descriptor{Name: "flac", LongName: "raw FLAC", Extensions: []string{"flac"}, Options: raw.Options}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, GenericIndex: true, Open: id3.WithTags(open)})
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	if len(start) >= 4 && start[0] == 0xFF && start[1]&0xFE == 0xF8 {
		return probeFrame(start)
	}
	if len(start) < 4+4+13 || string(start[:4]) != flac.Marker {
		return 0
	}
	kind, size, _ := flac.ParseBlockHeader(start[4:])
	low, high := binary.BigEndian.Uint16(start[8:]), binary.BigEndian.Uint16(start[10:])
	rate := binary.BigEndian.Uint32(start[17:]) & 0xFFFFFF >> 4
	if kind == flac.BlockStreamInfo && size == flac.StreamInfoSize && low >= 16 && high >= low && rate > 0 && rate <= 655350 {
		return avformat.ProbeScoreMax
	}
	return avformat.ProbeScoreExtension
}

// probeFrame examines a file that has no header.
//
// Parameters:
//   - start: the first bytes.
func probeFrame(start []byte) int {
	switch b, c := start[2], start[3]; {
	case b&0xF0 == 0, b&0x0F == 0x0F, c&0xF0 >= 0xB0, c&0x06 == 0x06, c&0x01 != 0:
		return 0 // A code in the header of the frame is not permitted.
	}
	return avformat.ProbeScoreExtension/4 + 1
}

// open reads the header of a file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	stream := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: flac.ID}, avutil.Rational{Num: 1, Den: 90000})
	if start := in.Reader.Peek(4); string(start) != flac.Marker {
		// The file has no header, thus the first frame gives the time base.
		if len(start) == 4 {
			if rate := 50 * frameRates[start[2]&0xF]; rate > 0 {
				stream.TimeBase.Den = rate
			}
		}
		return raw.New(in, stream, options), nil
	}
	in.Reader.Skip(4)
	d := &demuxer{in: in}
	h := header{in: in, stream: stream}
	for last := false; !last && !in.Reader.EOF(); {
		var err error
		if last, err = h.readBlock(); err != nil {
			return nil, err
		}
	}
	replaygain.FromMetadata(&in.Metadata).Export(&stream.Parameters)
	for i := range stream.Entries {
		stream.Entries[i].Position += in.Reader.Tell() // The positions in the file are relative to the first frame.
	}
	d.Demuxer, d.hasSeekTable = raw.New(in, stream, options), h.hasSeekTable
	return d, nil
}

// demuxer reads a file with a header.
type demuxer struct {
	*raw.Demuxer
	in           *avformat.Input
	hasSeekTable bool
}

// errNoTable is the error if the file has no table for a seek, or if the user did not select it.
var errNoTable = errors.New("the seek table is not available")

// Seek implements [avformat.Seeker]. It uses the seek table of the file, which is fast but not exact.
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if !d.hasSeekTable || d.in.Flags&avformat.FlagFastSeek == 0 {
		return errNoTable
	}
	stream := d.in.Streams[0]
	i := stream.Entries.Search(time, flags)
	if i < 0 {
		return errNoTable
	}
	return d.in.Reader.SeekTo(stream.Entries[i].Position)
}

// ReadTime implements [avformat.TimeReader].
func (d *demuxer) ReadTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	parser, parameters := avcodec.NewParser(flac.ID), s.Parameters
	parser.CodecTimes = true
	if d.in.Reader.SeekTo(position) != nil {
		return position, avutil.NoTimestamp
	}
	for {
		var p avcodec.Packet
		err := d.ReadPacket(&p)
		frame, _ := parser.Parse(&parameters, p.Data, avutil.NoTimestamp, avutil.NoTimestamp, position)
		p.Release()
		if len(frame) > 0 && parser.PTS != avutil.NoTimestamp {
			// The position can be in the middle of a frame, thus calculate the start from the end.
			return parser.Next() - int64(len(frame)), parser.PTS
		}
		if len(frame) == 0 && err != nil {
			return position, avutil.NoTimestamp
		}
	}
}

// frameRates gives the sample rate for each code in a frame header, divided by 50.
var frameRates = [16]int{0, 1764, 3528, 3840, 160, 320, 441, 480, 640, 882, 960, 1920}

// header reads the metadata blocks at the start of a file.
type header struct {
	in     *avformat.Input
	stream *avformat.Stream
	found  bool // The file has a STREAMINFO block.

	hasSeekTable bool
}

// readBlock reads one metadata block. The result is true if it is the last block.
func (h *header) readBlock() (last bool, err error) {
	r := h.in.Reader
	var start [4]byte
	if r.Read(start[:]) < len(start) {
		return false, io.EOF
	}
	kind, size, last := flac.ParseBlockHeader(start[:])
	switch kind {
	case flac.BlockStreamInfo, flac.BlockVorbisComment, flac.BlockCueSheet, flac.BlockPicture, flac.BlockSeekTable:
	default:
		return last, r.Skip(int64(size))
	}
	data := make([]byte, size)
	if r.Read(data) < size {
		return false, io.EOF
	}
	switch kind {
	case flac.BlockStreamInfo:
		if h.found || size != flac.StreamInfoSize {
			return false, fmt.Errorf("bad STREAMINFO block: %w", avutil.ErrInvalidData)
		}
		h.found, h.stream.Extradata = true, data
		// The parser gets the other parameters.
		if rate := binary.BigEndian.Uint32(data[10:]) >> 12; rate > 0 {
			h.stream.TimeBase = avutil.Rational{Num: 1, Den: int(rate)}
			if samples := int64(binary.BigEndian.Uint64(data[13:]) >> 24 & (1<<36 - 1)); samples > 0 {
				h.stream.Duration = samples
			}
		}
	case flac.BlockCueSheet:
		return last, h.readCueSheet(data)
	case flac.BlockPicture:
		return last, flacpicture.Read(h.in, data, true)
	case flac.BlockSeekTable:
		h.hasSeekTable = true
		if h.in.Flags&avformat.FlagFastSeek != 0 {
			for ; len(data) >= seekPointSize; data = data[seekPointSize:] {
				time, position := int64(binary.BigEndian.Uint64(data)), int64(binary.BigEndian.Uint64(data[8:]))
				h.stream.AddEntry(avformat.IndexEntry{Position: position, Time: time, Key: true})
			}
		}
	case flac.BlockVorbisComment:
		if !h.found {
			return false, fmt.Errorf("STREAMINFO is not the first block: %w", avutil.ErrInvalidData)
		}
		h.readComments(data)
	}
	return last, nil
}

// These are the sizes of the parts of a cue sheet in bytes.
const (
	cueSheetStart = 395 // The number of tracks comes after this part.
	cueTrackSize  = 36
	cueIndexSize  = 12
	recordingSize = 12 // The size of the international recording code of a track.
)

// seekPointSize is the size of an entry in the seek table.
const seekPointSize = 18

// readCueSheet adds a chapter for each track in a cue sheet. The last track is only the end of the disc.
//
// Parameters:
//   - data: the block.
func (h *header) readCueSheet(data []byte) error {
	invalid := fmt.Errorf("bad CUESHEET block: %w", avutil.ErrInvalidData)
	if len(data) < cueSheetStart+cueTrackSize {
		return invalid
	}
	tracks := int(data[cueSheetStart]) - 1
	data = data[cueSheetStart+1:]
	if tracks <= 0 {
		return invalid
	}
	for range tracks {
		if len(data) < cueTrackSize {
			return invalid
		}
		start, number := int64(binary.BigEndian.Uint64(data)), int64(data[8])
		code, _, _ := strings.Cut(string(data[9:][:recordingSize]), "\x00")
		indexes := int(data[cueTrackSize-1])
		if indexes == 0 {
			return invalid
		}
		if c := h.in.AddChapter(number, h.stream.TimeBase, start, avutil.NoTimestamp, code); c != nil {
			c.Metadata.Set("title", code) // The title is there although the code can be empty.
		}
		data = data[min(cueTrackSize+indexes*cueIndexSize, len(data)):]
	}
	return nil
}

// readComments reads the metadata.
//
// Parameters:
//   - data: the block.
func (h *header) readComments(data []byte) {
	tags := &h.in.Metadata
	if _, err := vorbiscomment.Read(tags, data, vorbiscomment.Pictures(h.in)); err != nil {
		h.in.Warn("error parsing VorbisComment metadata")
	}
	text, found := tags.Get(maskTag)
	if !found {
		return
	}
	mask, err := strconv.ParseUint(text, 0, 64)
	if err != nil || mask == 0 || mask&^maxMask != 0 {
		h.in.Warn("Invalid value of " + maskTag)
		return
	}
	h.stream.Layout = avutil.LayoutFromMask(mask)
	tags.Delete(maskTag)
}
