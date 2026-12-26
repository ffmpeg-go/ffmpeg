// RTSP demuxer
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

// Ported to Go from libavformat/rtspdec.c in FFmpeg 9.1.

package rtsp

import (
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "rtsp", LongName: "RTSP input",
			Options: slices.Concat(avformat.OptionNames(new(playerOptions).read), network.TLSOptionNames),
		},
		NoFile: true, Schemes: []string{"rtsp", "rtsps", "satip"}, Discontinuous: true, Open: openPlayer,
	})
}

// playerOptions has the options of the demuxer.
type playerOptions struct {
	clientOptions
	paused        bool // Do not start the streams immediately.
	media         mediaChoice
	listenTimeout int // The longest wait for a client in seconds, or a negative number.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (p *playerOptions) read(o *avutil.Options) {
	p.clientOptions.read(o)
	p.paused = o.Bool("initial_pause", false)
	p.media = avutil.Flags(o, "allowed_media_types", allMedia, map[string]mediaChoice{
		"video": videoChoice, "audio": audioChoice, "data": dataChoice, "subtitle": subtitleChoice,
	})
	p.listenTimeout = o.Int("listen_timeout", -1, -1<<31, 1<<31-1)
	if p.listenTimeout > 0 {
		p.flags |= listenFlag
	}
}

// sessionState tells what a session does.
type sessionState int

// These are the values of [sessionState].
const (
	idle sessionState = iota
	paused
	streaming
)

// player is the demuxer for RTSP.
type player struct {
	session
	client
	options  playerOptions
	state    sessionState
	start    int64 // The time in microseconds at which the streams start.
	received bool  // A packet arrived.
}

// openPlayer opens an address such as "rtsp://host/stream".
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openPlayer(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	p := &player{session: session{in: in}}
	p.options.read(options)
	// The options for the encrypted connection are also options of the demuxer.
	access := in.InnerAccess(nil)
	for _, name := range network.TLSOptionNames {
		if value := options.String(name, ""); value != "" {
			access.Options[name] = value
		}
	}
	p.client = newClient(p.options.clientOptions, access, false)
	begin := func() error { return p.connect(in.Address, p.begin) }
	if p.flags&listenFlag != 0 {
		begin = p.listen
	}
	if err := begin(); err != nil {
		p.session.Close()
		return nil, err
	}
	if p.flags&listenFlag != 0 || p.options.paused {
		return p, nil
	}
	if err := p.play(); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// begin does the commands before the start of the streams.
func (p *player) begin() error {
	p.tracks = nil
	reply, err := p.control.command("OPTIONS", p.uri, nil)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(reply.header["public"], func(names string) bool { return containsWord(names, "GET_PARAMETER") }) {
		p.control.aliveCommand = "GET_PARAMETER"
	}
	if p.satellite {
		const transportStream = 33
		p.tracks = []*track{{media: &media{
			Format: rtp.Format{Type: avcodec.Data, Number: transportStream, Whole: p.flags&wholeSatellite != 0}, control: p.uri,
		}}}
	} else if err := p.askDescription(); err != nil {
		return err
	}
	if len(p.tracks) == 0 {
		return errNoStreams
	}
	if err := p.setUp(p.tracks); err != nil {
		return err
	}
	return p.startReceivers()
}

// askDescription asks the server for the description of the session, and makes the tracks.
func (p *player) askDescription() error {
	reply, err := p.control.command("DESCRIBE", p.uri, nil, "Accept: application/sdp")
	if err != nil {
		return err
	}
	if base := reply.get("content-base"); base != "" {
		p.uri = base
	}
	p.useDescription(string(reply.body))
	return nil
}

// useDescription makes the tracks for a description.
//
// Parameters:
//   - text: the description.
func (p *player) useDescription(text string) {
	d := parseDescription(text, p.uri, p.options.media.accepts, p.in.StreamLimit())
	p.uri = d.control
	p.describe(d)
}

// startReceivers prepares the tracks to receive packets. Their connections must be ready.
func (p *player) startReceivers() error {
	if p.tracks[0].receiver == nil {
		if p.in.MaxDelay < 0 {
			p.in.MaxDelay = usualDelay
		}
		if err := p.addReceivers(p.queueLength(p.in, p.active == overTCP)); err != nil {
			return err
		}
	}
	p.carrier = newConnections(p.in, p.tracks, p.control, p.timeout)
	return nil
}

// play tells the server to send the streams.
func (p *player) play() error {
	if p.active == overUDP {
		data, report := rtp.Greeting()
		for _, t := range p.tracks {
			// The program can receive the packets although the other computer does not accept these.
			t.conn.Write(data)
			t.conn.Write(report)
		}
	}
	p.transportData = nil
	for _, t := range p.tracks {
		t.receiver.Reset()
		t.ended = false
	}
	var headers []string
	if p.state != paused {
		const millisecond, second = 1_000, 1_000_000
		headers = []string{fmt.Sprintf("Range: npt=%d.%03d-", p.start/second, p.start/millisecond%1000)}
	}
	reply, err := p.control.command("PLAY", p.uri, nil, headers...)
	if err != nil {
		return err
	}
	times := reply.streamTimes()
	start, hasStart := reply.startTime()
	for _, t := range p.tracks {
		if time, given := times[t.control]; given {
			t.receiver.SetStart(time)
		}
		if t.receiver.Stream != nil && hasStart {
			t.receiver.Offset = avutil.RescaleTime(start, avutil.Microseconds, t.receiver.Stream.TimeBase)
		}
	}
	p.state = streaming
	return nil
}

// pause tells the server to stop the streams.
func (p *player) pause() error {
	if p.state != streaming {
		return nil
	}
	if _, err := p.control.command("PAUSE", p.uri, nil); err != nil {
		return err
	}
	p.state = paused
	return nil
}

// ReadPacket implements [avformat.Demuxer]. If no packets arrive with UDP, for example because of a firewall, it uses TCP.
func (p *player) ReadPacket(packet *avcodec.Packet) error {
	for {
		err := p.session.ReadPacket(packet)
		if err == nil {
			p.received = true
			return nil
		}
		if !errors.Is(err, errSilence) || p.received || p.active != overUDP || p.remaining&overTCP == 0 {
			return err
		}
		p.in.Warn("UDP timeout, retrying with TCP")
		if err := p.useTCP(); err != nil {
			return err
		}
	}
}

// useTCP starts the streams again with the packets on the control connection.
func (p *player) useTCP() error {
	if err := p.pause(); err != nil {
		return err
	}
	p.carrier.close()
	p.carrier = nil
	p.control.identifier = ""
	p.remaining = overTCP
	if err := p.setUp(p.tracks); err != nil {
		return err
	}
	if err := p.startReceivers(); err != nil {
		return err
	}
	p.state = idle
	return p.play()
}

// Seek implements [avformat.Seeker].
func (p *player) Seek(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	if p.flags&listenFlag != 0 {
		return errors.New("the program cannot change the position of a stream that a client sends")
	}
	p.start = max(avutil.RescaleTime(time, s.TimeBase, avutil.Microseconds), 0)
	wasStreaming := p.state == streaming
	if err := p.pause(); err != nil {
		return err
	}
	if p.state = idle; !wasStreaming {
		return nil
	}
	p.carrier.(*connections).drain()
	if err := p.play(); err != nil {
		return err
	}
	if p.inner != nil {
		p.inner.Restart()
	}
	return nil
}

// Close implements [io.Closer].
func (p *player) Close() error {
	target := p.uri
	if p.flags&listenFlag != 0 {
		target = "" // The client ends the session.
	}
	return errors.Join(p.control.close(target), p.session.Close())
}
