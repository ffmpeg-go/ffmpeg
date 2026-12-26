// Core demuxing component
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

// Ported to Go from libavformat/demux.c and libavformat/format.c in FFmpeg 9.1.

package avformat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Input is an open media file.
type Input struct {
	Format  *DemuxerDescriptor
	Address string
	Reader  *Reader // It is at the end of an empty file if the format does not use a file.
	Contents
	GeneralOptions

	Access Access // It tells the demuxer how to open more files.

	Start int64 // The time of the first packet in microseconds, or avutil.NoTimestamp if it is not known.

	RealStart int64 // The date of the time zero in microseconds since 1970, or avutil.NoTimestamp if it is not known.

	Score int // The probe score of the format. Zero if the user selected the format.

	NoHeader    bool // The demuxer can find new streams at any time.
	MoreStreams bool // The demuxer knows that there are streams that it did not add yet.

	// InfoErr is an error if the search for the stream information did not find the necessary properties of all streams.
	InfoErr error

	// Warn gets messages about problems that do not stop the operation. It is never nil.
	Warn func(message string)

	// TraceID3 gets the contents of each frame of an ID3v2 tag. It is nil if the user does not want them.
	TraceID3 func(message string)

	options   inputOptions
	demuxer   Demuxer
	dataStart int64 // The size of the header.
	length    int64 // The duration in microseconds, or avutil.NoTimestamp.
	bitRate   int64 // Zero if it is not known.
	fault     error // The first error of AddStream.

	// These queues contain the packets that wait for the caller.
	raw     []*avcodec.Packet // The packets of the demuxer.
	rawSize int               // The number of bytes in the queue raw.
	parsed  []*avcodec.Packet // The frames of the parsers.
	ahead   []*avcodec.Packet // The packets that the search for the stream information read. They come first.

	// MetadataUpdated tells that the metadata changed while the program read the file. The program can clear it.
	MetadataUpdated bool
}

// InputOptions controls [OpenInput]. The zero value selects the format from the contents of the file.
type InputOptions struct {
	Context context.Context // It stops all operations that wait for data. It can be nil.
	Format  *DemuxerDescriptor
	Private map[string]string    // The options of the demuxer, and the general options. Refer to [InputOptionNames].
	Hints   map[string]string    // More options. They have no effect if the demuxer does not have them and they are not general.
	Warn    func(message string) // Refer to [Input].

	// HeaderOnly stops the search for the stream information. Then only the properties in the header are known.
	HeaderOnly bool

	// Contained prevents that the demuxer opens more files. Use it for a file that a different file contains.
	Contained bool

	// Prepare is a function that can change the streams before the search for the stream information. It can be nil.
	Prepare func(in *Input) error
}

// OpenInput opens a media file and reads its header.
//
// Parameters:
//   - address: the address of the file. Refer to [OpenResource].
//   - options: the options.
func OpenInput(address string, options InputOptions) (*Input, error) {
	var resource Resource = nowhere{}
	score := ProbeScoreRetry
	if options.Format == nil {
		options.Format = demuxerForScheme(address)
	}
	if options.Format == nil {
		if options.Format = probeName(address); options.Format != nil {
			score = options.Format.ProbeName(address)
		}
	}
	if options.Format == nil || !options.Format.NoFile {
		protocol, err := ProtocolOf(address)
		if err != nil {
			return nil, err
		}
		access := options.access()
		if resource, err = access.Open(address); err != nil {
			return nil, err
		}
		// The demuxer must not get the options that the protocol used.
		options.Private = maps.Clone(options.Private)
		// The files that the first file refers to have the same limits.
		if options.Hints = maps.Clone(options.Hints); options.Hints == nil {
			options.Hints = map[string]string{}
		}
		for _, name := range accessOptions {
			if value, given := options.Private[name]; given {
				options.Hints[name] = value
			}
		}
		maps.DeleteFunc(options.Private, func(name, _ string) bool { return protocol.HasOption(name) })
	}
	in, err := NewInput(resource, address, options)
	if err != nil {
		resource.Close()
	} else if in.Format.NoFile && !in.HasFile() {
		in.Score = score
	}
	return in, err
}

// access returns the way to open the files of the input.
func (o *InputOptions) access() Access {
	a := Access{Direction: ForReading, Context: o.Context, Warn: o.Warn, Options: maps.Clone(o.Hints), Closed: o.Contained}
	if a.Options == nil {
		a.Options = map[string]string{}
	}
	maps.Copy(a.Options, o.Private)
	return a
}

// InnerAccess returns the way to open the addresses that the input contains. They have the same limits as an address that the protocol of the
// input opens.
//
// Parameters:
//   - options: more options for the protocols, or nil.
func (in *Input) InnerAccess(options map[string]string) *Access {
	a := in.Access.With(ForReading, options)
	if a.Warn = in.Warn; a.Context == nil {
		a.Context = context.Background()
	}
	if a.Allowed == "" && a.Options["protocol_whitelist"] == "" {
		if p, err := ProtocolOf(in.Address); err == nil {
			a.Allowed = p.Allowed
		}
	}
	return a
}

// NewInput reads the header of a media file that is already open.
//
// Parameters:
//   - resource: the file. Close closes it.
//   - name: the name of the file. Its extension helps to find the format.
//   - options: the options.
func NewInput(resource Resource, name string, options InputOptions) (*Input, error) {
	in := &Input{
		Format: options.Format, Address: name, Reader: NewReader(resource), Warn: options.Warn,
		Access: options.access(), Start: avutil.NoTimestamp, RealStart: avutil.NoTimestamp, length: avutil.NoTimestamp,
	}
	if in.Warn == nil {
		in.Warn = func(string) {}
	}
	values := maps.Clone(options.Private)
	if values == nil {
		values = map[string]string{}
	}
	for name, value := range options.Hints {
		if slices.Contains(InputOptionNames, name) {
			values[name] = value
		}
	}
	given := avutil.NewOptions(values)
	in.GeneralOptions.read(given)
	in.options.read(given)
	if in.Format == nil {
		if in.Format, in.Score = in.findFormat(name); in.Format == nil {
			if err := in.Reader.Err(); err != nil {
				return nil, err
			}
			return nil, avutil.ErrInvalidData
		}
	} else if in.Format.NoFile {
		in.Score = ProbeScoreRetry
	}
	for name, value := range options.Hints {
		if in.Format.HasOption(name) {
			values[name] = value
		}
	}
	if err := in.Reader.Skip(in.options.skipBytes); err != nil {
		return nil, err
	}
	demuxer, err := in.Format.Open(in, given)
	// A bad option is frequently the cause of the other error. Thus report it first.
	if err := cmp.Or(given.Err(), err, in.fault); err != nil {
		return nil, err
	}
	in.demuxer = demuxer
	in.queuePictures()
	if in.dataStart == 0 {
		in.dataStart = in.Reader.Tell()
	}
	in.rawSize = 0
	for _, s := range in.Streams {
		in.refreshCodec(s, false)
	}
	if options.Prepare != nil {
		if err := options.Prepare(in); err != nil {
			in.closeDemuxer()
			return nil, err
		}
	}
	if !options.HeaderOnly {
		in.findStreamInfo()
	}
	return in, nil
}

// Size returns the number of bytes in the file. It is zero if the size is not known.
func (in *Input) Size() int64 { return max(in.Reader.Size(), 0) }

// Duration returns the duration in microseconds. It is zero if it is not known.
func (in *Input) Duration() int64 {
	if in.length == avutil.NoTimestamp {
		return 0
	}
	return in.length
}

// SetDuration sets the duration that the header gives.
//
// Parameters:
//   - microseconds: the duration, or avutil.NoTimestamp.
func (in *Input) SetDuration(microseconds int64) { in.length = microseconds }

// BitRate returns the mean number of bits in one second. It is zero if it is not known.
func (in *Input) BitRate() int64 { return in.bitRate }

// SetBitRate sets the bit rate that the header gives.
//
// Parameters:
//   - rate: the number of bits in one second.
func (in *Input) SetBitRate(rate int64) { in.bitRate = rate }

// DataStart returns the position of the first packet. It is zero until the demuxer read the header.
func (in *Input) DataStart() int64 { return in.dataStart }

// SetDataStart sets the position of the first packet. Demuxers use it if this is not the end of the header.
//
// Parameters:
//   - position: the position in the file.
func (in *Input) SetDataStart(position int64) { in.dataStart = position }

// now returns the date in microseconds since 1970.
func (in *Input) now() int64 { return time.Now().UnixMicro() }

// HasFile tells if the program opened a file for the input. It opens no file for some formats, such as devices.
func (in *Input) HasFile() bool {
	_, none := in.Reader.resource.(nowhere)
	return !none
}

// findFormat finds the format from the start of the file.
//
// Parameters:
//   - name: the name of the file.
//
// The result is the format and its score.
func (in *Input) findFormat(name string) (*DemuxerDescriptor, int) {
	contentType := ""
	if typed, ok := in.Reader.resource.(TypedResource); ok {
		contentType = typed.ContentType()
	}
	return DetectFormat(name, contentType, in.options.formatProbeSize, in.Reader.Peek, in.Warn)
}

// UsualProbeSize is the largest number of bytes that the program usually reads to find a format.
const UsualProbeSize = 1 << 20

// DetectFormat finds the format of a file. It uses more and more data until it is sure.
//
// Parameters:
//   - name: the name of the file. Its extension helps to find the format.
//   - contentType: the content type from the server, or empty.
//   - most: the largest number of bytes to read.
//   - peek: the function that returns the first bytes of the file. Its result is shorter at the end of the file.
//   - warn: gets a message if the result is not sure.
//
// The result is the format and its score. The format is nil if it is not known.
func DetectFormat(name, contentType string, most int, peek func(size int) []byte, warn func(string)) (*DemuxerDescriptor, int) {
	most = max(most, 2048)
	for size := 2048; ; size *= 2 {
		start := peek(size)
		d, score, undecided := probe(name, contentType, start)
		last := size >= most || len(start) < size
		if undecided && !last {
			continue
		}
		if d != nil && score > ProbeScoreRetry || last {
			if d != nil && score <= ProbeScoreRetry {
				warn(fmt.Sprintf("Format %s detected only with low score of %d, misdetection possible!", d.Name, score))
			}
			return d, score
		}
	}
}

// ProbeSize returns the number of bytes that the program reads to find the stream information.
func (in *Input) ProbeSize() int64 { return int64(in.options.probeSize) }

// Key returns the key for encrypted data. It is empty if the user did not give it.
func (in *Input) Key() []byte { return in.options.key }

// StreamLimit returns the largest permitted number of streams.
func (in *Input) StreamLimit() int { return in.options.maxStreams }

// AddStream adds a stream to the input. Demuxers use it. The program stops with an error if there are too many streams.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the unit of its times.
func (in *Input) AddStream(parameters avcodec.Parameters, timeBase avutil.Rational) *Stream {
	s := newStream(parameters, timeBase)
	if s.ID == "" {
		s.ID = avcodec.None
	}
	s.Index, s.read.probePackets = len(in.Streams), in.options.probePackets
	if s.Index >= in.options.maxStreams && in.fault == nil {
		in.fault = fmt.Errorf("the file has more than %d streams; refer to the option max_streams", in.options.maxStreams)
	}
	s.collectInfo() // The delay of the decoder is not reliable before the program collects this information.
	in.Streams = append(in.Streams, s)
	return s
}

// closeDemuxer releases the resources of the demuxer and the packets that wait.
func (in *Input) closeDemuxer() error {
	in.flushQueues()
	for _, s := range in.Streams {
		if s.Picture != nil {
			s.Picture.Release()
		}
	}
	if c, ok := in.demuxer.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// Close closes the file.
func (in *Input) Close() error { return errors.Join(in.closeDemuxer(), in.Reader.resource.Close()) }
