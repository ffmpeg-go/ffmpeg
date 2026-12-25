// Muxing functions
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

// Ported to Go from libavformat/mux.c and libavformat/rawenc.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// Output is a media file that the program makes.
//
// Call [NewOutput], AddStream, WriteHeader, WritePacket and Close in this order.
type Output struct {
	Format   *MuxerDescriptor
	Writer   *Writer
	Streams  []*Stream
	Metadata avutil.Dict

	// BitExact removes data that depends on the version of the program or on the date.
	BitExact bool

	// Warn gets messages about problems that do not stop the operation. It is never nil.
	Warn func(message string)

	muxer Muxer
}

// encoderName is the metadata tag that shows which program made the file. It has the same contents as in
// FFmpeg, because the port must make the same files.
const encoderName = "Lavf63.16.100"

// NewOutput makes an output.
//
// Parameters:
//   - resource: the open file. Close closes it.
//   - format: the file format.
func NewOutput(resource Resource, format *MuxerDescriptor) *Output {
	return &Output{Format: format, Writer: NewWriter(resource), Warn: func(string) {}}
}

// AddStream adds a stream to the output.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the time base that the caller has. The muxer can select a different one.
func (out *Output) AddStream(parameters avcodec.Parameters, timeBase avutil.Rational) (*Stream, error) {
	usual := out.Format.UsualCodec(parameters.Type)
	if usual == "" && (out.Format.OnlyUsualCodecs || out.Format.OneStreamPerType) {
		return nil, fmt.Errorf("format %s cannot have %s streams", out.Format.Name, parameters.Type)
	}
	if out.Format.OnlyUsualCodecs && parameters.ID != usual {
		return nil, fmt.Errorf("format %s supports only the codec %s for %s streams", out.Format.Name, usual, parameters.Type)
	}
	for _, s := range out.Streams {
		if out.Format.OneStreamPerType && s.Type == parameters.Type {
			return nil, fmt.Errorf("format %s supports only one %s stream", out.Format.Name, parameters.Type)
		}
	}
	s := &Stream{Parameters: parameters, TimeBase: timeBase}
	out.Streams = append(out.Streams, s)
	return s, nil
}

// WriteHeader starts the file.
//
// Parameters:
//   - private: the private options of the muxer. The map can be nil.
func (out *Output) WriteHeader(private map[string]string) error {
	if len(out.Streams) == 0 {
		return errors.New("output file does not contain any stream")
	}
	if out.BitExact {
		out.Metadata.Delete("encoder")
	} else {
		out.Metadata.Set("encoder", encoderName)
	}
	options := avutil.NewOptions(private)
	muxer, err := out.Format.New(out, options)
	if err := errors.Join(options.Err(), err); err != nil {
		return err
	}
	if err := muxer.WriteHeader(); err != nil {
		return err
	}
	out.muxer = muxer
	return out.Writer.Err()
}

// WritePacket writes one packet. The times must be in the time base of the stream.
//
// Parameters:
//   - p: the packet.
func (out *Output) WritePacket(p *avcodec.Packet) error {
	if err := out.muxer.WritePacket(p); err != nil {
		return err
	}
	return out.Writer.Err()
}

// Close completes the file and closes it. If WriteHeader was not successful, it only closes the file.
func (out *Output) Close() error {
	var err error
	if out.muxer != nil {
		err = out.muxer.WriteTrailer()
	}
	return errors.Join(err, out.Writer.Flush(), out.Writer.resource.Close())
}

// RawMuxer writes only the data of the packets. Formats without a header use it. Other muxers can embed it
// and replace some of its methods.
type RawMuxer struct{ Out *Output }

// NewRawMuxer is the New function of a [MuxerDescriptor] for a format without a header.
func NewRawMuxer(out *Output, _ *avutil.Options) (Muxer, error) { return &RawMuxer{out}, nil }

// WriteHeader does nothing.
func (m *RawMuxer) WriteHeader() error { return nil }

// WritePacket writes the data of a packet.
func (m *RawMuxer) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer does nothing.
func (m *RawMuxer) WriteTrailer() error { return nil }
