// SAP demuxer
// Copyright (c) 2009 Martin Storsjo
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

// Ported to Go from libavformat/sapdec.c in FFmpeg 9.1.

package rtsp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sap", LongName: "SAP input"},
		NoFile:     true, Schemes: []string{"sap"}, Discontinuous: true, Open: openAnnounced,
	})
}

// These are the usual addresses and the usual port for announcements.
const (
	announcementGroup  = "224.2.127.254" // It is also known as sap.mcast.net.
	announcementGroup6 = "ff0e::2:7ffe"
	announcementPort   = 9875
)

// These are the bits in the first byte of an announcement. Refer to RFC 2974.
const (
	announcementVersion  = 1 << 5
	announcementVersions = 7 << 5 // The mask for the version.
	announcementIPv6     = 1 << 4 // The address of the sender has 16 bytes.
	announcementDeletion = 1 << 2 // The session ended.
)

// descriptionType is the type of the contents of an announcement.
const descriptionType = "application/sdp"

// announcement tells that a session exists, or that it ended.
type announcement struct {
	hash        uint16 // It identifies the announcement.
	deletion    bool
	description string
}

// parseAnnouncement reads an announcement.
//
// Parameters:
//   - b: the packet.
func parseAnnouncement(b []byte) (*announcement, error) {
	const smallest, addressSize, addressSize6 = 8, 4, 16
	if len(b) < smallest {
		return nil, errors.New("received a SAP packet that is too short")
	}
	if b[0]&announcementVersions != announcementVersion {
		return nil, errors.New("received a SAP packet with an unsupported version")
	}
	a := &announcement{hash: binary.BigEndian.Uint16(b[2:]), deletion: b[0]&announcementDeletion != 0}
	if a.deletion {
		return a, nil
	}
	header := 4 + addressSize + 4*int(b[1]) // The second byte is the size of the signature in words of 32 bits.
	if b[0]&announcementIPv6 != 0 {
		header += addressSize6 - addressSize
	}
	if header >= len(b) {
		return nil, errors.New("received a SAP packet that is too short")
	}
	b = b[header:]
	if kind, rest, found := bytes.Cut(b, []byte{0}); found && string(kind) == descriptionType {
		b = rest
	} else if !bytes.HasPrefix(b, []byte("v=0")) {
		return nil, fmt.Errorf("received a SAP packet with the unsupported type %q", kind[:min(len(kind), 50)])
	}
	b, _, _ = bytes.Cut(b, []byte{0})
	a.description = string(b)
	return a, nil
}

// append adds the packet for an announcement to a slice.
//
// Parameters:
//   - b: the slice.
//   - source: the address of the sender, with 4 or 16 bytes.
func (a *announcement) append(b, source []byte) []byte {
	const addressSize6 = 16
	flags := byte(announcementVersion)
	if len(source) == addressSize6 {
		flags |= announcementIPv6
	}
	if a.deletion {
		flags |= announcementDeletion
	}
	b = binary.BigEndian.AppendUint16(append(b, flags, 0), a.hash)
	return slices.Concat(b, source, []byte(descriptionType), []byte{0}, []byte(a.description))
}

// announced is the demuxer for a session from an announcement.
type announced struct {
	avformat.Demuxer // It receives the streams.
	announcements    avformat.Resource
	stop             func()
	finished         chan struct{} // The program closes it after the last use of the connection.
}

// openAnnounced opens an address such as "sap://". It waits for an announcement, and then receives its streams.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openAnnounced(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	address := avformat.SplitAddress(in.Address)
	address.Scheme, address.User = "udp", ""
	if address.Host == "" {
		address.Host = announcementGroup
	}
	if address.Port < 0 {
		address.Port = announcementPort
	}
	address.Path = fmt.Sprintf("?localport=%d&fifo_size=0", address.Port)
	access := in.InnerAccess(nil)
	ctx, stop := context.WithCancel(access.Context)
	access.Context = ctx
	resource, err := access.Open(address.String())
	if err != nil {
		stop()
		return nil, err
	}
	s := &announced{announcements: resource, stop: stop, finished: make(chan struct{})}
	inner, err := s.begin(in)
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	s.Demuxer = inner
	return s, nil
}

// next waits for the next correct announcement.
//
// Parameters:
//   - warn: gets messages about packets that are not correct.
func (s *announced) next(warn func(string)) (*announcement, error) {
	const largest = 1 << 16
	buffer := make([]byte, largest)
	for {
		n, err := s.announcements.Read(buffer)
		if err != nil {
			return nil, err
		}
		a, err := parseAnnouncement(buffer[:n])
		if err == nil {
			return a, nil
		}
		warn(err.Error())
	}
}

// begin waits for the first announcement, and opens its session.
//
// Parameters:
//   - in: the input.
func (s *announced) begin(in *avformat.Input) (avformat.Demuxer, error) {
	first, err := s.next(in.Warn)
	for err == nil && first.deletion {
		in.Warn("Received stream deletion announcement")
		first, err = s.next(in.Warn)
	}
	if err != nil {
		close(s.finished)
		return nil, err
	}
	// The session ends when its deletion arrives.
	ended := make(chan struct{})
	go func() {
		defer close(s.finished)
		for {
			a, err := s.next(func(string) {})
			if err != nil {
				return
			}
			if a.deletion && a.hash == first.hash {
				close(ended)
				return
			}
		}
	}()
	var o descriptionOptions
	o.read(avutil.NewOptions(nil))
	inner, err := o.start(in, parseDescription(first.description, "", accept, in.StreamLimit()))
	if err != nil {
		return nil, err
	}
	inner.(*session).carrier.(*connections).ended = ended
	return inner, nil
}

// Close implements [io.Closer].
func (s *announced) Close() error {
	s.stop()
	<-s.finished
	err := s.announcements.Close()
	if closer, ok := s.Demuxer.(io.Closer); ok {
		err = errors.Join(err, closer.Close())
	}
	return err
}
