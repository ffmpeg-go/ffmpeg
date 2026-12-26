// RTSP client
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
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

// clientFlags select parts of the operation of the client.
type clientFlags int

const (
	onlyServer     clientFlags = 1 << iota // Ignore the packets of all computers other than the server.
	listenFlag                             // Wait for a client that sends the streams.
	tcpFirst                               // Try TCP before UDP.
	wholeSatellite                         // Do not divide the transport stream of a satellite receiver into its streams.
	noClientFlags  clientFlags = 0
)

// clientOptions has the options of the demuxer and the muxer for RTSP.
type clientOptions struct {
	sessionOptions
	transports         transport
	flags              clientFlags
	firstPort, endPort int // The range of the ports of this computer.
	timeout            time.Duration
	agent              string
}

// userAgent is the usual name of the program.
const userAgent = avformat.EncoderName

// read reads the options.
//
// Parameters:
//   - o: the options.
func (c *clientOptions) read(o *avutil.Options) {
	c.sessionOptions.read(o)
	c.transports = avutil.Flags(o, "rtsp_transport", noTransport, map[string]transport{
		"udp": overUDP, "tcp": overTCP, "udp_multicast": overMulticast, "http": overHTTP, "https": overHTTPS,
	})
	c.flags = avutil.Flags(o, "rtsp_flags", noClientFlags, map[string]clientFlags{
		"filter_src": onlyServer, "listen": listenFlag, "prefer_tcp": tcpFirst, "satip_raw": wholeSatellite,
	})
	const largestPort, usualFirst, usualLast = 65535, 5000, 65000
	c.firstPort = o.Int("min_port", usualFirst, 0, largestPort)
	c.endPort = o.Int("max_port", usualLast, 0, largestPort)
	c.timeout = time.Duration(o.Int("timeout", 0, -1<<31, 1<<53)) * time.Microsecond
	c.agent = o.String("user_agent", userAgent)
}

// client is the part of an RTSP session that the demuxer and the muxer have in common.
type client struct {
	clientOptions
	access    *avformat.Access
	control   *control
	address   avformat.Address // The address of the server, with a port.
	uri       string           // The address for the commands of the session.
	peer      string           // The numeric address of the other computer.
	sends     bool             // This computer sends the media.
	satellite bool             // The server is a receiver for satellite television.

	active    transport // The method that the server accepted.
	remaining transport // The methods that the client did not try.
}

// newClient makes a client.
//
// Parameters:
//   - options: the options.
//   - access: the access to the network.
//   - sends: true if this computer sends the media.
func newClient(options clientOptions, access *avformat.Access, sends bool) client {
	if access.Context == nil {
		access.Context = context.Background()
	}
	access = access.With(avformat.ForReading|avformat.ForWriting, nil)
	// These options have a different meaning for the session.
	for _, name := range []string{"timeout", "rw_timeout", "listen_timeout", "listen"} {
		delete(access.Options, name)
	}
	return client{clientOptions: options, access: access, sends: sends}
}

// connect connects to a server and does the first commands. If the server gives a different address, it uses that one.
//
// Parameters:
//   - address: the address of the user.
//   - begin: does the first commands. It must be possible to call it again after an error.
func (c *client) connect(address string, begin func() error) error {
	if c.endPort < c.firstPort {
		return fmt.Errorf("the range of ports from %d to %d is not correct", c.firstPort, c.endPort)
	}
	const mostRedirects = 8
	var state httpauth.State
	user := avformat.SplitAddress(address).User
	for redirects := 0; ; redirects++ {
		err := c.dial(address, user, state)
		if err == nil {
			err = begin()
		}
		if err == nil {
			return nil
		}
		if c.control != nil {
			c.control.close("")
		}
		var status *statusError
		if !errors.As(err, &status) || status.status < statusMultipleChoices || status.status >= statusBadRequest || status.location == "" {
			return err
		}
		if redirects >= mostRedirects {
			return errors.New("too many redirects")
		}
		state = c.control.auth
		before, after := avformat.SplitAddress(address), avformat.SplitAddress(status.location)
		if before.Scheme != after.Scheme || before.Host != after.Host || before.Port != after.Port {
			user, state = after.User, httpauth.State{} // Do not give the password to a different server.
		}
		c.access.Warn(fmt.Sprintf("Status %d: Redirecting to %s", status.status, status.location))
		address, c.control = status.location, nil
	}
}

// split examines the address of a session, and finds the protocol of the connection.
//
// Parameters:
//   - address: the address.
func (c *client) split(address string) (protocol string, err error) {
	const plainPort, encryptedPort = 554, 322
	c.address = avformat.SplitAddress(address)
	port := plainPort
	switch protocol = "tcp"; c.address.Scheme {
	case "rtsp":
	case "satip":
		c.address.Scheme, c.satellite = "rtsp", true
	case "rtsps":
		protocol, port = "tls", encryptedPort
	default:
		return "", fmt.Errorf("the protocol %q is not possible for RTSP", c.address.Scheme)
	}
	if c.address.Port < 0 {
		c.address.Port = port
	}
	c.address.User = ""
	c.uri = c.address.String()
	return protocol, nil
}

// dial connects to a server.
//
// Parameters:
//   - address: the address of the server.
//   - user: the name and the password, as they are in an address, or empty.
//   - state: the information from the server about the password.
func (c *client) dial(address, user string, state httpauth.State) error {
	protocol, err := c.split(address)
	if err != nil {
		return err
	}
	c.remaining = c.transports & allTransports
	tunnel := c.transports & (overHTTP | overHTTPS)
	if tunnel != 0 || protocol == "tls" {
		c.remaining = overTCP
	}
	if c.remaining == 0 {
		c.remaining = allTransports
	}
	if c.sends {
		if c.remaining &^= overMulticast; c.remaining == 0 || tunnel != 0 {
			return errors.New("the output can only use UDP and TCP")
		}
	}

	link, err := c.link(func(access *avformat.Access) (connection, error) {
		if tunnel != 0 {
			owner := c.address
			owner.User = user
			return openTunnel(access, owner, c.uri, tunnel&overHTTPS != 0, &state)
		}
		target := avformat.Address{Scheme: protocol, Host: c.address.Host, Port: c.address.Port}
		return network.Dial(target.String(), access, nil)
	})
	if err != nil {
		return err
	}
	c.start(link)
	owner := avformat.Address{User: user}
	c.control.user, c.control.password, _ = owner.Credentials()
	c.control.auth = state
	return nil
}

// connection is a connection to a different computer.
type connection interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Close() error
	RemoteAddr() net.Addr
	LocalAddr() net.Addr
}

// link is an open connection.
type link struct {
	connection
	cancel func() // It stops all operations.
}

// link opens a connection that continues for a short time after the end of the context. Thus the program can tell the server that the session
// ends.
//
// Parameters:
//   - open: opens the connection.
func (c *client) link(open func(access *avformat.Access) (connection, error)) (link, error) {
	user := c.access.Context
	ctx, cancel := context.WithCancel(context.WithoutCancel(user))
	interrupt := context.AfterFunc(user, cancel)
	if c.timeout > 0 {
		late := time.AfterFunc(c.timeout, cancel)
		defer late.Stop()
	}
	access := *c.access
	access.Context = ctx
	conn, err := open(&access)
	if !interrupt() || err != nil {
		if cancel(); err == nil {
			conn.Close()
		}
		if user.Err() != nil {
			err = user.Err()
		}
		return link{}, err
	}
	const patience = time.Second
	context.AfterFunc(user, func() { time.AfterFunc(patience, cancel) })
	return link{conn, cancel}, nil
}

// start starts to use a connection for the commands.
//
// Parameters:
//   - l: the connection.
func (c *client) start(l link) {
	c.peer = c.address.Host
	if host, _, err := net.SplitHostPort(l.RemoteAddr().String()); err == nil {
		c.peer = host
	}
	c.control = newControl(c.access.Context, l.cancel, l, c.access.Warn)
	c.control.agent, c.control.limit = c.agent, max(c.timeout, 0)
}

// setUp makes a connection for each track. It tries the methods until the server accepts one of them.
//
// Parameters:
//   - tracks: the tracks.
func (c *client) setUp(tracks []*track) error {
	for {
		method := c.remaining & -c.remaining // The lowest bit has priority.
		if c.flags&tcpFirst != 0 && c.remaining&overTCP != 0 {
			method = overTCP
		}
		c.remaining &^= method
		err := c.setUpWith(tracks, method)
		if err == nil {
			return nil
		}
		closeSockets(tracks)
		var status *statusError
		if !errors.As(err, &status) || status.status != statusUnsupportedTransport || c.remaining == 0 {
			return err
		}
	}
}

// setUpWith makes a connection for each track with one method.
//
// Parameters:
//   - tracks: the tracks.
//   - method: the method.
func (c *client) setUpWith(tracks []*track, method transport) error {
	c.active = method
	lifetime := usualLifetimeOfSession
	port := c.firstPort
	if half := (c.endPort - c.firstPort) / 2; half > 1 {
		port += rand.IntN(half) &^ 1 // The ports from the last session can still get packets.
	}
	for i, t := range tracks {
		request := "RTP/AVP/TCP;unicast;interleaved=" + pair(2*i)
		switch method {
		case overUDP:
			var err error
			if t.conn, port, err = c.openPorts(avformat.Address{Scheme: "rtp", Host: c.address.Host, Port: -1}, port); err != nil {
				return err
			}
			profile := "RTP/AVP/UDP"
			if c.satellite {
				profile = "RTP/AVP"
			}
			request = profile + ";unicast;client_port=" + pair(t.conn.LocalPort())
		case overMulticast:
			request = "RTP/AVP/UDP;multicast"
		}
		if c.sends {
			request += ";mode=record"
		}
		reply, err := c.control.command("SETUP", t.control, nil, "Transport: "+request)
		if err != nil {
			return err
		}
		if err := c.accept(t, reply); err != nil {
			return err
		}
		if _, given := reply.session(); given > 0 {
			lifetime = given
		}
	}
	c.control.setLifetime(lifetime)
	c.control.aliveTarget = c.uri
	return nil
}

// pair returns two consecutive numbers with a hyphen between them.
//
// Parameters:
//   - first: the first number.
func pair(first int) string { return fmt.Sprintf("%d-%d", first, first+1) }

// openPorts opens two consecutive ports of this computer.
//
// Parameters:
//   - target: the address of the other computer. The port can be -1.
//   - port: the first port that the function tries.
//
// The second result is the next port to try.
func (c *client) openPorts(target avformat.Address, port int) (*network.RTP, int, error) {
	err := errors.New("the range of ports is empty")
	for ; port < c.endPort; port += 2 {
		var conn *network.RTP
		target.Path = fmt.Sprintf("?localrtpport=%d", port)
		if conn, err = c.open(c.access, target.String(), avformat.ForReading|avformat.ForWriting); err == nil {
			return conn, port + 2, nil
		}
		if c.access.Context.Err() != nil {
			break
		}
	}
	return nil, port, fmt.Errorf("cannot open an RTP port: %w", err)
}

// accept uses the method that the server selected for a track.
//
// Parameters:
//   - t: the track.
//   - reply: the reply of the server.
func (c *client) accept(t *track, reply *message) error {
	fields := reply.transports()
	if len(fields) != 1 || fields[0].method != c.active {
		return errors.New("the server selected a transport that the program did not ask for")
	}
	if identifier := reply.get("com.ses.streamid"); c.satellite && identifier != "" {
		address := avformat.SplitAddress(c.uri)
		address.Path = "/stream=" + identifier
		c.uri = address.String()
	}
	switch f := fields[0]; c.active {
	case overTCP:
		t.low, t.high = f.first, f.last
	case overUDP:
		host := f.source
		if host == "" {
			host = c.peer
		}
		return t.conn.SetTarget(host, f.server, c.flags&onlyServer != 0)
	case overMulticast:
		group := *t.media
		if f.destination != "" {
			group.host, group.port, group.ttl = f.destination, f.port, f.ttl
		}
		var options []string
		if group.ttl > 0 {
			options = append(options, fmt.Sprintf("ttl=%d", group.ttl))
		}
		var err error
		t.conn, err = c.open(c.access, socketAddress(&group, options...), avformat.ForReading|avformat.ForWriting)
		return err
	}
	return nil
}

// mediaChoice is a set of types of streams.
type mediaChoice int

// These are the values of [mediaChoice].
const (
	videoChoice mediaChoice = 1 << iota
	audioChoice
	dataChoice
	subtitleChoice
	allMedia = videoChoice | audioChoice | dataChoice | subtitleChoice
)

// accepts tells if a type of stream is in the set.
//
// Parameters:
//   - t: the type.
func (m mediaChoice) accepts(t avcodec.MediaType) bool {
	return m&map[avcodec.MediaType]mediaChoice{
		avcodec.Video: videoChoice, avcodec.Audio: audioChoice, avcodec.Data: dataChoice, avcodec.Subtitle: subtitleChoice,
	}[t] != 0
}
