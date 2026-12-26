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
	"time"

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

// packetWriter is the resource for the RTP muxer of one stream.
type packetWriter struct {
	avformat.NotSeekable
	size  int                       // The largest size of a packet.
	write func(packet []byte) error // It is nil until the server accepts the stream.
}

// Read implements [avformat.Resource].
func (*packetWriter) Read([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Write implements [avformat.Resource].
func (w *packetWriter) Write(packet []byte) (int, error) {
	if w.write == nil {
		return 0, errors.New("the RTP connection is not ready")
	}
	if err := w.write(packet); err != nil {
		return 0, err
	}
	return len(packet), nil
}

// MaxPacketSize implements [avformat.PacketResource].
func (w *packetWriter) MaxPacketSize() int { return w.size }

// Close implements [avformat.Resource].
func (*packetWriter) Close() error { return nil }

// senders is the part of a muxer that has an RTP output for each stream.
type senders []*avformat.Output

// WritePacket implements [avformat.Muxer].
func (s senders) WritePacket(p *avcodec.Packet) error {
	sender := s[p.Stream]
	p.Stream = 0
	return sender.WritePacket(p)
}

// close completes all streams.
func (s senders) close() error {
	var err error
	for _, out := range s {
		err = errors.Join(err, out.Close())
	}
	return err
}

// setStartDate sets the date of the start if the user did not give it. All streams need the same date.
//
// Parameters:
//   - out: the output.
func setStartDate(out *avformat.Output) {
	if out.RealStart == 0 || out.RealStart == avutil.NoTimestamp {
		out.RealStart = time.Now().UnixMicro()
	}
}

// muxer sends the streams to an RTSP server.
type muxer struct {
	client
	senders
	out     *avformat.Output
	writers []*packetWriter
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
	setStartDate(out)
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
		w := &packetWriter{size: size}
		sender, err := rtp.NewSender(out, s, w, own)
		if err != nil {
			return nil, err
		}
		m.senders, m.writers = append(m.senders, sender), append(m.writers, w)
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
	text, err := rtp.DescribeAt(m.access.Context, target.String(), title, m.senders)
	if err != nil {
		return err
	}
	if _, err := m.control.command("ANNOUNCE", m.uri, []byte(text), "Content-Type: application/sdp"); err != nil {
		return err
	}
	m.tracks = nil
	for i := range m.senders {
		// The description contains the same addresses.
		m.tracks = append(m.tracks, &track{media: &media{control: fmt.Sprintf("%s/streamid=%d", m.uri, i)}})
	}
	if err := m.setUp(m.tracks); err != nil {
		return err
	}
	for i, t := range m.tracks {
		m.writers[i].write = func(packet []byte) error {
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
	return m.senders.WritePacket(p)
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
	return errors.Join(m.senders.close(), m.control.close(m.uri), closeSockets(m.tracks))
}
