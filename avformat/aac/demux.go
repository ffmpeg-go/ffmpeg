// Demuxers for AAC
// Copyright (c) 2008 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2009 Robert Swain ( rob opendot cl )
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

// Ported to Go from libavformat/aacdec.c and libavformat/loasdec.c in FFmpeg 9.1.

// Package aac contains the demuxers and the muxers for files that contain only frames of AAC.
package aac

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	timeUnits  = 28224000 // The number of time units in a second. It is a multiple of all sample rates.
	headerSize = aac.ADTSHeaderSize

	loasHeaderSize = 3
	loasSync       = 0x2B7 // The value of the first 11 bits.
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "aac", LongName: "raw ADTS AAC (Advanced Audio Coding)", Extensions: []string{"aac"}},
		ContentTypes: []string{"audio/aac", "audio/aacp", "audio/x-aac"},
		Probe:        probeADTS, GenericIndex: true, Open: id3.WithTags(openADTS),
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "loas", LongName: "LOAS AudioSyncStream", Options: raw.Options},
		Probe:      probeLOAS, GenericIndex: true,
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			return raw.New(in, addStream(in, avcodec.AACLATM), options), nil
		},
	})
}

// addStream adds the stream of a file.
//
// Parameters:
//   - in: the input.
//   - id: the codec.
func addStream(in *avformat.Input, id avcodec.ID) *avformat.Stream {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: id}, avutil.Rational{Num: 1, Den: timeUnits})
	s.Parsing = avformat.ParseRaw
	return s
}

// adtsFrameSize returns the size of a frame, or zero if the size is not correct.
//
// Parameters:
//   - header: the header of the frame.
func adtsFrameSize(header []byte) int {
	size := int(binary.BigEndian.Uint32(header[3:])>>13) & 0x1FFF
	if size < headerSize {
		return 0
	}
	return size
}

// probeADTS examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probeADTS(start []byte) int {
	first, most := countFrames(start, headerSize, true, func(header []byte) int {
		if binary.BigEndian.Uint16(header)&0xFFF6 != 0xFFF0 {
			return 0
		}
		return adtsFrameSize(header)
	})
	if score := score(first, most); score > 0 {
		return score
	}
	return min(first, 1)
}

// probeLOAS examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probeLOAS(start []byte) int {
	return score(countFrames(start, loasHeaderSize, false, func(header []byte) int {
		h := uint32(header[0])<<16 | uint32(header[1])<<8 | uint32(header[2])
		if size := int(h&0x1FFF) + loasHeaderSize; h>>13 == loasSync && size >= 7 {
			return size
		}
		return 0
	}))
}

// score returns the score of a file from the numbers of frames that follow each other.
//
// Parameters:
//   - first: the number of frames at the start of the file.
//   - most: the largest number of frames at a position.
func score(first, most int) int {
	switch {
	case first >= 3:
		return avformat.ProbeScoreExtension + 1
	case most > 100:
		return avformat.ProbeScoreExtension
	case most >= 3:
		return avformat.ProbeScoreExtension / 2
	}
	return 0
}

// countFrames counts the frames that follow each other. The results are the parameters of the function score.
//
// Parameters:
//   - data: the start of a file.
//   - size: the number of bytes in a header.
//   - isStrict: true to ignore frames that have other data after them, if they are not at the start.
//   - frameSize: returns the size of a frame, or zero if its header is not correct. The slice has more bytes than a header.
func countFrames(data []byte, size int, isStrict bool, frameSize func(header []byte) int) (first, most int) {
	end := len(data) - size
	for start := 0; start < end; {
		at, frames := start, 0
		for ; at < end; frames++ {
			n := frameSize(data[at:])
			if n == 0 {
				if isStrict && start > 0 && !hasADTSSync(data[at:]) {
					frames = 0
				}
				break
			}
			at += min(n, end-at)
		}
		most = max(most, frames)
		if start == 0 {
			first = frames
		}
		start = at + 1
	}
	return first, most
}

// hasADTSSync tells if data starts with the synchronization word of ADTS.
//
// Parameters:
//   - data: the data.
func hasADTSSync(data []byte) bool { return binary.BigEndian.Uint16(data)&0xFFF6 == 0xFFF0 }

// adtsDemuxer reads a file with ADTS headers.
type adtsDemuxer struct{ in *avformat.Input }

// openADTS reads the metadata of a file and finds the first frame.
//
// Parameters:
//   - in: the input.
func openADTS(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	addStream(in, avcodec.AAC)
	id3.ReadOld(in)
	if in.Metadata.Len() == 0 {
		apetag.Read(in)
	}
	d := &adtsDemuxer{in}
	return d, d.findFrame()
}

// findFrame goes to the next synchronization word.
func (d *adtsDemuxer) findFrame() error {
	r := d.in.Reader
	start := r.Tell()
	state := uint16(r.Byte())
	for !r.EOF() && r.Tell()-start < d.in.ProbeSize() {
		if state = state<<8 | uint16(r.Byte()); state>>4 == 0xFFF {
			return r.SeekTo(r.Tell() - 2)
		}
	}
	if r.EOF() {
		return io.EOF
	}
	return fmt.Errorf("no ADTS frame found: %w", avutil.ErrInvalidData)
}

// ReadPacket implements [avformat.Demuxer].
func (d *adtsDemuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		header := r.Peek(id3.HeaderSize)
		switch {
		case len(header) == 0:
			if err := r.Err(); err != nil {
				return err
			}
			return io.EOF
		case len(header) < headerSize:
			return fmt.Errorf("the last frame is not complete: %w", avutil.ErrInvalidData)
		case header[0] == 0xFF && header[1]>>4 == 0xF:
			size := adtsFrameSize(header)
			if size == 0 {
				return fmt.Errorf("the size of a frame is not correct: %w", avutil.ErrInvalidData)
			}
			p.Position, p.Key = r.Tell(), true
			return r.ReadPacket(p, size)
		case len(header) < id3.HeaderSize:
			return fmt.Errorf("the file has other data at its end: %w", avutil.ErrInvalidData)
		case id3.Match(header, "ID3"):
			// Files from a live stream have a tag at each change of the program.
			tag := id3.Read(d.in, "ID3")
			tag.AddPrivates(&tag.Metadata)
			for key, value := range tag.Metadata.All() {
				d.in.Metadata.Set(key, value)
				d.in.MetadataUpdated = true
			}
		default:
			r.Skip(id3.HeaderSize)
			if err := d.findFrame(); err != nil {
				return err
			}
		}
	}
}
