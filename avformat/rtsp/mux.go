// RTSP muxer
// Copyright (c) 2010 Martin Storsjo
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

// Ported to Go from libavformat/rtspenc.c in FFmpeg 9.1.

package rtsp

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "rtsp", LongName: "RTSP output",
			Options: slices.Concat(avformat.OptionNames(new(muxOptions).read), network.TLSOptionNames),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.MPEG4, NoFile: true, GlobalHeader: true, New: newMuxer,
	})
}

// muxOptions has the options of the muxer.
type muxOptions struct {
	clientOptions
	payloadFlags string // The option "rtpflags" of the RTP muxer.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (m *muxOptions) read(o *avutil.Options) {
	m.clientOptions.read(o)
	m.payloadFlags = o.String("rtpflags", "")
}

// muxer sends the streams to an RTSP server.
type muxer struct {
	client
	rtp.Senders
	out     *avformat.Output
	writers []*rtp.PacketWriter
	tracks  []*track
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	var o muxOptions
	o.read(options)
	access := out.Access.With(avformat.ForWriting, nil)
	for _, name := range network.TLSOptionNames {
		if value := options.String(name, ""); value != "" {
			access.Options[name] = value
		}
	}
	access.Warn = out.Warn
	m := &muxer{out: out, client: newClient(o.clientOptions, access, true)}
	rtp.SetStartDate(out)
	own := map[string]string{}
	if o.payloadFlags != "" {
		own["rtpflags"] = o.payloadFlags
	}
	const usualSize = 1472
	size := o.packetSize
	if size <= 0 {
		size = usualSize
	}
	for _, s := range out.Streams {
		w := &rtp.PacketWriter{Limit: size}
		sender, err := rtp.NewSender(out, s, w, own)
		if err != nil {
			return nil, err
		}
		m.Senders, m.writers = append(m.Senders, sender), append(m.writers, w)
	}
	return m, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return m.connect(m.out.Address, m.begin) }

// begin does the commands before the first packet.
func (m *muxer) begin() error {
	if _, err := m.control.command("OPTIONS", m.uri, nil); err != nil {
		return err
	}
	target := avformat.Address{Scheme: "rtsp", Host: m.peer, Port: -1}
	title, _ := m.out.Metadata.Get("title")
	text, err := rtp.DescribeAt(m.access.Context, target.String(), title, m.Senders)
	if err != nil {
		return err
	}
	if _, err := m.control.command("ANNOUNCE", m.uri, []byte(text), "Content-Type: application/sdp"); err != nil {
		return err
	}
	m.tracks = nil
	for i := range m.Senders {
		// The description contains the same addresses.
		m.tracks = append(m.tracks, &track{media: &media{control: fmt.Sprintf("%s/streamid=%d", m.uri, i)}})
	}
	if err := m.setUp(m.tracks); err != nil {
		return err
	}
	for i, t := range m.tracks {
		m.writers[i].Send = func(packet []byte) error {
			if t.conn != nil {
				_, err := t.conn.Write(packet)
				return err
			}
			number := t.low
			if rtp.IsReport(packet) {
				number = t.high
			}
			return m.control.sendPacket(number, packet)
		}
	}
	if _, err := m.control.command("RECORD", m.uri, nil, "Range: npt=0.000-"); err != nil {
		closeSockets(m.tracks)
		return err
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if err := m.readMessages(); err != nil {
		return err
	}
	return m.Senders.WritePacket(p)
}

// readMessages uses the messages from the server that already arrived.
func (m *muxer) readMessages() error {
	for {
		select {
		case a := <-m.control.arrived:
			if a.packet != nil {
				continue // It is a report from the server.
			}
			if err := m.control.take(a); errors.Is(err, io.EOF) {
				return errors.New("the server ended the session")
			} else if err != nil {
				return err
			}
		case <-m.control.alive.C:
			if err := m.control.keepAlive(); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	return errors.Join(m.Senders.Close(), m.control.close(m.uri), closeSockets(m.tracks))
}
