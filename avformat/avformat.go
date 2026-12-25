// Format registration
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/format.c and libavformat/avformat.h in FFmpeg 9.1.

// Package avformat reads and writes media files. It finds the file formats and the protocols by name.
package avformat

import (
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/registry"
)

// Stream is one audio or video stream in a file.
type Stream struct {
	avcodec.Parameters

	TimeBase avutil.Rational // The unit of the times in the packets.
	Start    int64           // The time of the first packet, or avutil.NoTimestamp if it is not known.
	Duration int64           // In the time base. Zero if it is not known.

	// AverageRate is the mean frame rate that the file gives. Zero if it is not known.
	AverageRate avutil.Rational

	next int64 // The time of the next packet, for formats without timestamps.

	// These fields are for output.
	last   int64 // The time of the last packet, or avutil.NoTimestamp.
	queued int   // The number of packets that wait for other streams.
}

// usualDuration returns the duration of a packet that has no duration. The result is zero if it is not known.
//
// Parameters:
//   - size: the number of bytes in the packet.
//   - rounding: the method for the duration of a video frame.
func (s *Stream) usualDuration(size int, rounding avutil.Rounding) int64 {
	switch {
	case s.Type == avcodec.Audio && s.SampleRate > 0:
		return avutil.RescaleTime(s.SamplesIn(size), avutil.Rational{Num: 1, Den: s.SampleRate}, s.TimeBase)
	case s.Type == avcodec.Video && s.FrameRate.Num > 0 && s.FrameRate.Den > 0:
		return avutil.Rescale(1, int64(s.FrameRate.Den)*int64(s.TimeBase.Den), int64(s.FrameRate.Num)*int64(s.TimeBase.Num), rounding)
	case s.Type == avcodec.Video && int64(s.TimeBase.Num)*1000 > int64(s.TimeBase.Den):
		return 1
	}
	return 0
}

// Demuxer reads one file format.
type Demuxer interface {
	// ReadPacket reads the next packet. The error is io.EOF at the end of the file.
	ReadPacket(p *avcodec.Packet) error
}

// Seeker is a demuxer that can go to a different time.
type Seeker interface {
	// SeekTo goes to a time in the first stream, or to the nearest possible time before it. The result is the
	// time of the next packet.
	SeekTo(timestamp int64) (int64, error)
}

// Muxer writes one file format.
type Muxer interface {
	// WriteHeader writes the start of the file. It can change the time bases of the streams.
	WriteHeader() error

	// WritePacket writes one packet.
	WritePacket(p *avcodec.Packet) error

	// WriteTrailer completes the file.
	WriteTrailer() error
}

// Descriptor contains the information that demuxers and muxers have in common.
type Descriptor struct {
	Name       string // The name that a user gives, such as "wav".
	LongName   string
	Extensions []string // The extensions of the file names, without the period.
	Options    []string // The names of the private options.
}

// hasExtension tells if the format uses the extension of a file name.
//
// Parameters:
//   - name: the name of the file.
func (d *Descriptor) hasExtension(name string) bool {
	extension := strings.TrimPrefix(filepath.Ext(name), ".")
	return slices.ContainsFunc(d.Extensions, func(e string) bool { return strings.EqualFold(e, extension) })
}

// HasOption tells if the format has a private option.
//
// Parameters:
//   - name: the name of the option.
func (d *Descriptor) HasOption(name string) bool { return slices.Contains(d.Options, name) }

// The probe scores show how sure a demuxer is that it can read a file.
const (
	ProbeScoreMax       = 100
	ProbeScoreExtension = 50 // Only the file name agrees.
	probeScoreRetry     = 25 // Try again with more data if the score is not larger. Also the score without a file.
)

// DemuxerDescriptor describes a demuxer.
type DemuxerDescriptor struct {
	Descriptor

	// Probe examines the start of a file and returns a score. It is nil if the format has no header.
	Probe func(start []byte) int

	NoFile    bool // The demuxer does not read a file. The address has a different meaning.
	FindStart bool // The time of the first packets can be different from zero.

	// Open reads the header and adds the streams to the input.
	Open func(in *Input, options *avutil.Options) (Demuxer, error)
}

// MuxerDescriptor describes a muxer.
type MuxerDescriptor struct {
	Descriptor

	// These are the usual codecs of the format, or empty if the format cannot have such a stream.
	AudioCodec, VideoCodec avcodec.ID

	OnlyUsualCodecs  bool // The usual codecs are the only permitted codecs.
	OneStreamPerType bool // The file can have only one audio stream and one video stream.
	NoFile           bool // The muxer does not write a file.

	// These fields tell how the format stores times.
	NoTimestamps bool // The format has no times.
	VariableRate bool // The time between two video frames can change.
	EqualTimes   bool // Two packets of a stream can have the same time.

	// New makes a muxer for an output that has all its streams.
	New func(out *Output, options *avutil.Options) (Muxer, error)
}

// UsualCodec returns the usual codec for a type of stream, or an empty identifier.
//
// Parameters:
//   - t: the type of the stream.
func (d *MuxerDescriptor) UsualCodec(t avcodec.MediaType) avcodec.ID {
	switch t {
	case avcodec.Audio:
		return d.AudioCodec
	case avcodec.Video:
		return d.VideoCodec
	}
	return ""
}

var (
	demuxers registry.Registry[DemuxerDescriptor]
	muxers   registry.Registry[MuxerDescriptor]
)

// RegisterDemuxer adds a demuxer. Call it only from an init function.
func RegisterDemuxer(d *DemuxerDescriptor) { demuxers.Add(d.Name, d) }

// RegisterMuxer adds a muxer. Call it only from an init function.
func RegisterMuxer(m *MuxerDescriptor) { muxers.Add(m.Name, m) }

// Demuxers returns all demuxers in the order of their names.
func Demuxers() iter.Seq[*DemuxerDescriptor] { return demuxers.All() }

// Muxers returns all muxers in the order of their names.
func Muxers() iter.Seq[*MuxerDescriptor] { return muxers.All() }

// DemuxerByName returns the demuxer with a name.
func DemuxerByName(name string) (*DemuxerDescriptor, error) {
	if d := demuxers.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown input format: %q", name)
}

// MuxerByName returns the muxer with a name.
func MuxerByName(name string) (*MuxerDescriptor, error) {
	if m := muxers.Get(name); m != nil {
		return m, nil
	}
	return nil, fmt.Errorf("unknown output format: %q", name)
}

// GuessMuxer returns the muxer for the extension of a file name.
//
// Parameters:
//   - name: the name of the file.
func GuessMuxer(name string) (*MuxerDescriptor, error) {
	for m := range muxers.All() {
		if m.hasExtension(name) {
			return m, nil
		}
	}
	return nil, fmt.Errorf("unable to choose an output format for %q; use a standard extension for the filename or specify the format manually", name)
}

// probe returns the demuxer with the best score. The result is nil if no demuxer or several demuxers have it.
//
// Parameters:
//   - name: the name of the file.
//   - start: the first bytes of the file.
func probe(name string, start []byte) (best *DemuxerDescriptor, bestScore int) {
	for d := range demuxers.All() {
		score := 0
		if d.Probe != nil {
			score = d.Probe(start)
			if d.hasExtension(name) {
				score = max(score, 1)
			}
		} else if d.hasExtension(name) {
			score = ProbeScoreExtension
		}
		if score > bestScore {
			best, bestScore = d, score
		} else if score == bestScore {
			best = nil
		}
	}
	return best, bestScore
}
