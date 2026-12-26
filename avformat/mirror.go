// Outputs that contain a different output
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

// Ported to Go from libavformat/avformat.c and libavformat/mux_utils.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// FindMuxer returns the muxer with a name, or the muxer for the extension of a file name.
//
// Parameters:
//   - name: the name of the format. It can be empty.
//   - address: the address of the file.
func FindMuxer(name, address string) (*MuxerDescriptor, error) {
	if name == "" {
		return GuessMuxer(address)
	}
	m, err := MuxerByName(name)
	if err != nil {
		// As in FFmpeg, the extension is sufficient if the name is not correct.
		if guessed, guessErr := GuessMuxer(address); guessErr == nil {
			return guessed, nil
		}
	}
	return m, err
}

// Mirror makes an output that has the streams, the metadata and the programs of this output. Call [Output.OpenNested] or
// [Output.StartNested] after it.
//
// Parameters:
//   - format: the format of the new output.
//   - keep: tells if the new output has a stream. It is nil if the output has all streams.
//
// The positions tell where the new output has each stream of this output. They are -1 for other streams.
func (out *Output) Mirror(format *MuxerDescriptor, keep func(s *Stream) bool) (inner *Output, positions []int) {
	inner = out.Nested(format)
	inner.Metadata.Merge(&out.Metadata)
	for _, s := range out.Streams {
		if keep != nil && !keep(s) {
			positions = append(positions, -1)
			continue
		}
		own := inner.Copy(s)
		own.Tag = s.Tag // As in FFmpeg, the code must be correct for the new format too. Refer to AdaptTags.
		own.Disposition, own.Discard, own.Duration, own.Start = s.Disposition, s.Discard, s.Duration, s.Start
		own.AverageRate, own.BaseRate, own.Picture, own.WrapBits = s.AverageRate, s.BaseRate, s.Picture, s.WrapBits
		positions = append(positions, own.Index)
	}
	for _, p := range out.Programs {
		own := inner.AddProgram(p.Code)
		own.Number, own.PMTPID, own.PCRPID, own.PMTVersion, own.Discard = p.Number, p.PMTPID, p.PCRPID, p.PMTVersion, p.Discard
		own.Metadata.Merge(&p.Metadata)
		for _, stream := range p.Streams {
			// As in FFmpeg, the program keeps the numbers of the streams, also if the output does not have all streams.
			if stream < len(inner.Streams) {
				inner.AddToProgram(p.Code, stream)
			}
		}
	}
	return inner, positions
}

// AdaptTags removes the codes of the codecs that are for a different format. Then the muxer selects the codes.
func (out *Output) AdaptTags() {
	for _, s := range out.Streams {
		out.adaptTag(s)
	}
}

// OpenNested opens the file of an output from [Output.Mirror] and writes its header.
//
// Parameters:
//   - inner: the output.
//   - address: the address of the file.
//   - options: the options of the muxer and of the protocol.
func (out *Output) OpenNested(inner *Output, address string, options map[string]string) error {
	forMuxer, forProtocol := map[string]string{}, map[string]string{}
	protocol, protocolErr := ProtocolOf(address)
	for name, value := range options {
		known := inner.Format.HasOption(name) || slices.Contains(OutputOptionNames, name)
		if !known && (protocolErr == nil && protocol.HasOption(name) || inner.Format.NoFile && IsProtocolOption(name)) {
			forProtocol[name] = value
		} else {
			forMuxer[name] = value
		}
	}
	inner.Address, inner.Access = address, *out.Access.With(ForWriting, forProtocol)
	inner.Writer = NewWriter(nowhere{})
	if !inner.Format.NoFile {
		file, err := inner.Access.Open(address)
		if err != nil {
			return err
		}
		inner.Writer = NewWriter(file)
	}
	if err := out.StartNested(inner, forMuxer); err != nil {
		return errors.Join(err, inner.Writer.Close())
	}
	return nil
}

// Forward writes a packet to a nested output. The packet keeps its contents.
//
// Parameters:
//   - inner: the nested output.
//   - stream: the position of the stream in the nested output.
//   - p: the packet.
//   - base: the time base of the packet.
func Forward(inner *Output, stream int, p *avcodec.Packet, base avutil.Rational) error {
	own := p.Share()
	defer own.Release()
	own.Stream = stream
	own.Rescale(base, inner.Streams[stream].TimeBase)
	return inner.WritePacket(own)
}

// CheckNested examines a packet as [StreamChecker], but the muxer of a nested output decides. The stream of this output gets the
// filter.
//
// Parameters:
//   - inner: the nested output. Its stream has the same position.
//   - s: the stream of the outer output.
//   - p: the packet.
func CheckNested(inner *Output, s *Stream, p *avcodec.Packet) (bool, error) {
	checker, ok := inner.muxer.(StreamChecker)
	if !ok {
		return true, nil
	}
	enough, err := checker.CheckStream(inner.Streams[s.Index], p)
	if enough && err == nil {
		s.TakeFilter(inner.Streams[s.Index])
	}
	return enough, err
}
