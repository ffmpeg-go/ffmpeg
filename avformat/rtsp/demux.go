// SDP and RTP demuxers
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtsp.c in FFmpeg 9.1.

package rtsp

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sdp", LongName: "SDP", Options: avformat.OptionNames(new(descriptionOptions).read)},
		Probe:      probeDescription, Discontinuous: true, NoGenericSeek: true, NoByteSeek: true, NoBinarySearch: true, Open: openDescription,
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rtp", LongName: "RTP input", Options: avformat.OptionNames(new(descriptionOptions).read)},
		NoFile:     true, Schemes: []string{"rtp"}, Open: openPlain,
	})
}

// descriptionFlags select parts of the operation of the demuxers for "sdp" and "rtp".
type descriptionFlags int

const (
	onlySource   descriptionFlags = 1 << iota // Only use packets from the address in the description.
	toSource                                  // Send the reports to the sender of the packets.
	noFlags      descriptionFlags = 0
	packetHeader                  = 12 // The size of the smallest RTP packet.
)

// descriptionOptions has the options of the demuxers for "sdp" and "rtp".
type descriptionOptions struct {
	sessionOptions
	flags   descriptionFlags
	timeout time.Duration
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (d *descriptionOptions) read(o *avutil.Options) {
	d.sessionOptions.read(o)
	names := map[string]descriptionFlags{"filter_src": onlySource, "rtcp_to_source": toSource}
	d.flags = avutil.Flags(o, "rtp_flags", noFlags, names) | avutil.Flags(o, "sdp_flags", noFlags, names)
	const usualTimeout = 10
	o.Int("listen_timeout", usualTimeout, 0, 1<<31-1) // FFmpeg also accepts this option, and does not use it.
	d.timeout = time.Duration(o.Int("timeout", 0, 0, 1<<62)) * time.Microsecond
}

// probeDescription looks for the line with the address of the session.
//
// Parameters:
//   - start: the start of the file.
func probeDescription(start []byte) int {
	start, _, _ = bytes.Cut(start, []byte{0})
	if line := []byte("c=IN IP"); bytes.HasPrefix(start, line) || bytes.Contains(start, append([]byte("\n"), line...)) {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// openDescription opens a file in the format SDP.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openDescription(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	var o descriptionOptions
	o.read(options)
	const longest = 1 << 20
	var text []byte
	for len(text) < longest {
		part := in.Reader.Next(1024)
		if len(part) == 0 {
			break
		}
		text = append(text, part...)
	}
	if err := in.Reader.Err(); err != nil {
		return nil, err
	}
	return o.start(in, parseDescription(string(text), "", accept, in.StreamLimit()))
}

// start opens the sockets for all streams of a description.
//
// Parameters:
//   - in: the input.
//   - d: the description.
func (o *descriptionOptions) start(in *avformat.Input, d *description) (avformat.Demuxer, error) {
	s := &session{in: in}
	s.describe(d)
	err := s.addReceivers(o.queueLength(in, false))
	for _, t := range s.tracks {
		if err != nil {
			break
		}
		t.conn, err = o.open(in.InnerAccess(nil), socketAddress(t.media,
			fmt.Sprintf("localrtpport=%d", t.port), fmt.Sprintf("ttl=%d", t.ttl), "connect=0",
			fmt.Sprintf("write_to_source=%d", o.flags&toSource/toSource)), avformat.ForReading)
		if err == nil && o.flags&onlySource != 0 && t.host != "" {
			err = t.conn.SetTarget(t.host, t.port, true)
		}
	}
	if err != nil {
		closeSockets(s.tracks)
		return nil, err
	}
	s.carrier = newSockets(in, s.tracks, o.timeout)
	return s, nil
}

// openPlain opens the address "rtp://host:port". There is no description, thus the number of the payload type must be sufficient to find the
// format.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openPlain(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	var o descriptionOptions
	o.read(options)
	address := avformat.SplitAddress(in.Address)
	if address.Port <= 0 {
		return nil, errors.New("the address has no port")
	}
	conn, err := o.open(in.InnerAccess(nil), in.Address, avformat.ForReading)
	if err != nil {
		return nil, err
	}
	t := &track{media: &media{port: address.Port}, conn: conn}
	s := &session{in: in, tracks: []*track{t}, carrier: newSockets(in, []*track{t}, o.timeout)}
	if err := s.identify(o.queueLength(in, false)); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// identify waits for the first packet, and makes the receiver for its payload type.
//
// Parameters:
//   - queueSize: refer to [rtp.NewReceiver].
func (s *session) identify(queueSize int) error {
	if s.in.MaxDelay < 0 {
		s.in.MaxDelay = usualDelay
	}
	for {
		d, err := s.carrier.next(nil)
		if err != nil {
			return err
		}
		if len(d.data) < packetHeader || d.data[0]>>6 != 2 || rtp.IsReport(d.data) {
			continue
		}
		number := int(d.data[1] & 0x7F)
		kind := rtp.TypeOf(number)
		if kind == avcodec.Unknown {
			return fmt.Errorf("unable to receive RTP payload type %d without an SDP file describing it", number)
		}
		if kind != avcodec.Data {
			s.in.Warn("Guessing on RTP content - if not received properly you need an SDP file describing it")
		}
		s.tracks[0].Format = rtp.Format{Type: kind, Number: number}
		if err := s.addReceivers(queueSize); err != nil {
			return err
		}
		s.tracks[0].receiver.Receive(d.data)
		s.takeTransport(s.tracks[0])
		return nil
	}
}
