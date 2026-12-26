// The operations of ffprobe that read a file
// Copyright (c) 2007-2010 Stefano Sabatini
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// probe reads one file.
type probe struct {
	*commandLine
	in      *avformat.Input
	log     *cmdutil.Logger
	streams []*stream

	readPackets, readFrames bool // The program must count or show the packets or the frames.
	showPackets, showFrames bool

	position int64 // The time of the last packet in microseconds, or avutil.NoTimestamp.
}

// stream is a stream of the file.
type stream struct {
	*avformat.Stream
	descriptor      *avcodec.DecoderDescriptor
	decoder         avcodec.Decoder   // It is nil if the port does not have the decoder.
	options         map[string]string // The options for all decoders.
	selected        bool
	packets, frames int64 // The numbers of packets and frames that the program read.
}

// openDecoder makes a new decoder for the stream.
func (s *stream) openDecoder() (err error) {
	if s.descriptor.ID != s.ID {
		return fmt.Errorf("the decoder %s cannot decode %s", s.descriptor.Name, s.ID)
	}
	own := maps.Clone(s.options)
	maps.DeleteFunc(own, func(name, _ string) bool {
		return !slices.Contains(s.descriptor.Options, name) && (s.Type != avcodec.Subtitle || !slices.Contains(avcodec.SubtitleOptions, name))
	})
	s.decoder, err = avcodec.OpenDecoder(s.descriptor, &s.Parameters, s.TimeBase, avutil.NewOptions(own))
	return err
}

// rawBits returns the number of bits with information in a sample, or zero.
func (s *stream) rawBits() int {
	if s.decoder == nil {
		return s.BitsPerRawSample
	}
	return s.decoder.Parameters().BitsPerRawSample
}

// hasDecoder tells if FFmpeg can decode the video stream. The port does not have all decoders yet, but it shows the fields
// that the others give. A decoder starts with the size of the stream. A stream that enhances a different one has no decoder,
// and FFmpeg needs an external library for EVC.
func (s *stream) hasDecoder() bool {
	return s.decoder != nil || s.ID.Info().Type == avcodec.Video && !s.ID.Has(avcodec.Enhancement) && s.ID != avcodec.EVC
}

// bitRates returns the average and the largest bit rate. A value is zero if it is not known. Of the decoders in the port, only
// those for MPEG-1 and MPEG-2 video find better values than the demuxers.
func (s *stream) bitRates() (average, most int64) {
	if s.decoder == nil || s.ID != avcodec.MPEG1Video && s.ID != avcodec.MPEG2Video {
		return s.BitRate, 0
	}
	p := s.decoder.Parameters()
	return p.BitRate, p.RateLimits.Max
}

// probe opens the input and writes the information about it.
//
// Parameters:
//   - w: the output.
//   - log: the receiver of messages.
func (c *commandLine) probe(w *textformat.Writer, log *cmdutil.Logger) (err error) {
	p := &probe{commandLine: c, log: log}
	showStreams := c.selection.section("streams")
	c.analyze = c.analyze && showStreams
	p.showPackets, p.showFrames = c.selection.section("packets"), c.selection.section("frames")
	p.readPackets, p.readFrames = p.showPackets || c.countPackets, p.showFrames || c.countFrames || c.analyze

	if err = p.open(); err != nil {
		return fmt.Errorf("%s: %w", c.input, err)
	}
	defer func() { err = errors.Join(err, p.in.Close()) }()
	if p.readPackets || p.readFrames {
		if err = p.showContents(w); err != nil {
			return err
		}
	}
	if c.selection.section("programs") {
		if err := p.showPrograms(w); err != nil {
			return err
		}
	}
	if c.selection.section("stream_groups") {
		if err := p.showGroups(w); err != nil {
			return err
		}
	}
	if showStreams {
		w.Begin("streams")
		for i, s := range p.streams {
			if s.selected {
				if err := p.showStream(w, i, "stream"); err != nil {
					return err
				}
			}
		}
		w.End()
	}
	if c.selection.section("chapters") {
		if err := p.showChapters(w); err != nil {
			return err
		}
	}
	if c.selection.section("format") {
		return p.showFormat(w)
	}
	return nil
}

// open opens the input and the decoders.
func (p *probe) open() (err error) {
	warn := func(message string) { p.log.Print(cmdutil.LogWarning, "%s: %s", p.input, message) }
	hints := map[string]string{cmdutil.ScanAllPrograms: "1"}
	maps.Copy(hints, p.hints)
	p.in, err = avformat.OpenInput(p.input, avformat.InputOptions{Format: p.demuxer, Hints: hints, Warn: warn, HeaderOnly: !p.streamInfo})
	if err != nil {
		return err
	}
	if p.in.InfoErr != nil {
		return errors.Join(p.in.InfoErr, p.in.Close())
	}
	p.log.Print(cmdutil.LogInfo, "Input #0: %s, %s", p.in.Format.Name, p.input)
	protocol, err := avformat.ProtocolOf(p.input)
	if err != nil {
		protocol = &avformat.Protocol{} // The demuxer does not use a file.
	}
	for name := range p.hints {
		if !p.in.Format.HasOption(name) && !slices.Contains(avformat.InputOptionNames, name) && !protocol.HasOption(name) {
			warn(fmt.Sprintf("Option %s skipped - not known to demuxer.", name))
		}
	}
	if selected := p.commandLine.streams; selected != nil && !selected.HasGroup(&p.in.Contents) {
		return errors.Join(errors.New("the stream specifier names a group that is not in the file"), p.in.Close())
	}
	for i, s := range p.in.Streams {
		p.log.Print(cmdutil.LogInfo, "  Stream #0:%d: %s", i, cmdutil.Describe(&s.Parameters))
		own := &stream{Stream: s, descriptor: p.decoders[s.Type], options: p.codec}
		own.selected = p.commandLine.streams == nil || p.commandLine.streams.Matches(&p.in.Contents, i)
		if !own.selected {
			s.Discard = avcodec.DiscardAll
		}
		p.streams = append(p.streams, own)
		if own.descriptor == nil {
			if own.descriptor, err = avcodec.FindDecoder(s.ID); err != nil {
				warn(fmt.Sprintf("Unsupported codec for input stream %d: %v", i, err))
				continue
			}
		}
		if err := own.openDecoder(); err != nil {
			return errors.Join(fmt.Errorf("Could not open codec for input stream %d: %w", i, err), p.in.Close())
		}
		if s.SampleFormat == avutil.SampleNone {
			s.SampleFormat = own.decoder.Parameters().SampleFormat
		}
	}
	return nil
}

// showContents reads the packets and writes the sections for the packets and the frames.
//
// Parameters:
//   - w: the output.
func (p *probe) showContents(w *textformat.Writer) error {
	if p.showPackets || p.showFrames {
		switch {
		case p.showPackets && p.showFrames && w.MixedArrays():
			w.Begin("packets_and_frames")
		case p.showPackets && !p.showFrames:
			w.Begin("packets")
		default:
			w.Begin("frames")
		}
		defer w.End()
	}
	p.position = p.in.Start
	reads := p.reads
	if reads == nil {
		reads = []interval{{start: avutil.NoTimestamp, end: avutil.NoTimestamp}}
	}
	for i := range reads {
		if i > 0 && p.readFrames {
			for _, s := range p.streams {
				if s.decoder != nil {
					if err := s.openDecoder(); err != nil {
						return err
					}
				}
			}
		}
		if err := p.read(w, &reads[i]); err != nil {
			return fmt.Errorf("Could not read packets in interval %d: %w", i, err)
		}
	}
	return nil
}

// read reads the packets of an interval.
//
// Parameters:
//   - w: the output.
//   - i: the interval.
func (p *probe) read(w *textformat.Writer, i *interval) error {
	if i.start != avutil.NoTimestamp {
		target := i.start
		if i.fromHere {
			if p.position == avutil.NoTimestamp {
				return errors.New("Could not seek to relative position since current timestamp is not defined")
			}
			target += p.position
		}
		if err := p.in.SeekRange(nil, math.MinInt64, target, math.MaxInt64, 0); err != nil {
			return fmt.Errorf("Could not seek to position %d: %w", i.start, err)
		}
	}
	first, end, packets := int64(avutil.NoTimestamp), i.end, int64(0)
	if i.duration {
		end = avutil.NoTimestamp
	}
	for {
		var packet avcodec.Packet
		if err := p.in.ReadPacket(&packet); err != nil {
			if err != io.EOF {
				p.log.Print(cmdutil.LogError, "%s: %v", p.input, err)
			}
			break
		}
		// The demuxer can find a new stream while it reads the packets. The output does not contain these streams.
		if packet.Stream >= len(p.streams) || !p.streams[packet.Stream].selected {
			packet.Release()
			continue
		}
		s := p.streams[packet.Stream]
		time := packet.PTS
		if time == avutil.NoTimestamp {
			time = packet.DTS
		}
		if time != avutil.NoTimestamp {
			p.position = avutil.RescaleTime(time, s.TimeBase, avutil.Microseconds)
		}
		if first == avutil.NoTimestamp && p.position != avutil.NoTimestamp {
			first = p.position
			if i.duration && !i.packets {
				end = first + i.end
			}
		}
		if i.packets && packets >= i.end || end != avutil.NoTimestamp && p.position != avutil.NoTimestamp && p.position >= end {
			packet.Release()
			break
		}
		packets++
		if p.readPackets {
			if p.showPackets {
				p.showPacket(w, &packet)
			}
			s.packets++
		}
		p.decode(w, &packet, packet.Stream)
		packet.Release()
	}
	for index := range p.streams {
		p.decode(w, nil, index)
	}
	return nil
}

// decode decodes a packet if the program must read the frames.
//
// Parameters:
//   - w: the output.
//   - packet: the packet, or nil to get the frames that the decoder still has.
//   - index: the number of the stream.
func (p *probe) decode(w *textformat.Writer, packet *avcodec.Packet, index int) {
	s := p.streams[index]
	if !p.readFrames || s.decoder == nil {
		return
	}
	// As in FFmpeg, a damaged packet does not stop the program.
	err := s.decoder.Decode(packet, func(frame *avutil.Frame) error {
		s.frames++
		if p.showFrames {
			p.showFrame(w, frame, packet, index)
		}
		return nil
	})
	if err != nil {
		p.log.Print(cmdutil.LogError, "Error while decoding a packet: %v", err)
	}
}
