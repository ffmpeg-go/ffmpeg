// SAP muxer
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

// Ported to Go from libavformat/sapenc.c in FFmpeg 9.1.

package rtsp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sap", LongName: "SAP output"},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.MPEG4, NoFile: true, GlobalHeader: true, New: newAnnouncer,
	})
}

// announcerOptions has the options that are in the address.
type announcerOptions struct {
	port     int    // The port for the announcements.
	samePort bool   // All streams use one port.
	ttl      int    // The lifetime of the packets.
	address  string // The address for the announcements, or empty.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (a *announcerOptions) read(o *avutil.Options) {
	const largestPort, largestLifetime = 65535, 255
	a.port = o.Int("announce_port", announcementPort, 1, largestPort)
	a.samePort = o.Bool("same_port", false)
	a.ttl = o.Int("ttl", largestLifetime, 0, largestLifetime)
	a.address = o.String("announce_addr", "")
}

// announcer sends streams with RTP, and tells all computers in a multicast group about them.
type announcer struct {
	rtp.Senders
	announcements avformat.Resource
	announcement  announcement
	source        net.IP
	last          time.Time // The time of the last announcement.
}

// newAnnouncer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newAnnouncer(out *avformat.Output, _ *avutil.Options) (_ avformat.Muxer, err error) {
	m := &announcer{announcement: announcement{hash: uint16(rand.Uint32())}}
	defer func() {
		if err != nil {
			m.close()
		}
	}()
	var o announcerOptions
	if err := (&avformat.Access{}).ReadOptions(out.Address, o.read); err != nil {
		return nil, err
	}
	const usualPort = 5004
	target := avformat.SplitAddress(out.Address)
	if target.Port < 0 {
		target.Port = usualPort
	}
	target.Scheme, target.User, target.Path = "rtp", "", fmt.Sprintf("?ttl=%d", o.ttl)
	rtp.SetStartDate(out)
	access := out.Access.With(avformat.ForWriting, nil)
	for _, s := range out.Streams {
		resource, err := access.Open(target.String())
		if err != nil {
			return nil, err
		}
		sender, err := rtp.NewSender(out, s, resource, nil)
		if err != nil {
			resource.Close()
			return nil, err
		}
		sender.Address = target.String()
		if m.Senders = append(m.Senders, sender); !o.samePort {
			target.Port += 2
		}
	}
	return m, m.describe(out, access, target.Host, &o)
}

// describe prepares the announcement, and opens the connection for it.
//
// Parameters:
//   - out: the output.
//   - access: the access to the network.
//   - host: the address of the streams.
//   - o: the options.
func (m *announcer) describe(out *avformat.Output, access *avformat.Access, host string, o *announcerOptions) error {
	if title, given := out.Metadata.Get("title"); given && len(m.Senders) > 0 {
		m.Senders[0].Metadata.Set("title", title)
	}
	ctx := access.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if o.address == "" {
		target, err := network.Resolve(ctx, host, 0)
		if err != nil {
			return err
		}
		if o.address = announcementGroup; target.Addr().Is6() {
			o.address = announcementGroup6
		}
	}
	address := avformat.Address{Scheme: "udp", Host: o.address, Port: o.port, Path: fmt.Sprintf("?ttl=%d&connect=1", o.ttl)}
	var err error
	if m.announcements, err = access.Open(address.String()); err != nil {
		return err
	}
	if local, ok := m.announcements.(interface{ LocalAddr() net.Addr }); ok {
		m.source = local.LocalAddr().(*net.UDPAddr).IP
	}
	if short := m.source.To4(); short != nil {
		m.source = short
	}
	m.announcement.description, err = rtp.Describe(ctx, m.Senders)
	return err
}

// WriteHeader implements [avformat.Muxer].
func (m *announcer) WriteHeader() error {
	limit := m.announcements.(avformat.PacketResource).MaxPacketSize()
	if len(m.announcement.append(nil, m.source)) > limit {
		return errors.New("the announcement is too large for one packet")
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *announcer) WritePacket(p *avcodec.Packet) error {
	const interval = 5 * time.Second
	if now := time.Now(); m.last.IsZero() || now.Sub(m.last) > interval {
		// The streams continue although no computer uses the announcements.
		m.announcements.Write(m.announcement.append(nil, m.source))
		m.last = now
	}
	return m.Senders.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *announcer) WriteTrailer() error {
	err := m.Senders.Close()
	if !m.last.IsZero() {
		m.announcement.deletion = true
		m.announcements.Write(m.announcement.append(nil, m.source))
	}
	return cmp.Or(err, m.announcements.Close())
}

// close closes the connections after an error.
func (m *announcer) close() {
	m.Senders.Close()
	if m.announcements != nil {
		m.announcements.Close()
	}
}
