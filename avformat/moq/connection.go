// Connections of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/webtransport-go"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// protocolName is the version of the transport specification. Both sides must have the same version.
const protocolName = "moqt-23"

// These are the interfaces of the streams in the packages for QUIC and for WebTransport. The type of the error numbers is the only difference.
type (
	streamCode           interface{ ~uint32 | ~uint64 }
	source[E streamCode] interface {
		io.Reader
		CancelRead(E)
		StreamID() quic.StreamID
	}
	target[E streamCode] interface {
		io.WriteCloser
		CancelWrite(E)
	}
	exchange[E streamCode] interface {
		source[E]
		target[E]
	}
)

// transport is a connection of the package for QUIC or for WebTransport.
type transport[E streamCode, B exchange[E], S target[E], R source[E]] interface {
	OpenStreamSync(ctx context.Context) (B, error)
	AcceptStream(ctx context.Context) (B, error)
	OpenUniStreamSync(ctx context.Context) (S, error)
	AcceptUniStream(ctx context.Context) (R, error)
	ReceiveDatagram(ctx context.Context) ([]byte, error)
	Context() context.Context
}

// receivingStream is a stream from the other side.
type receivingStream struct {
	*bufio.Reader
	place uint64 // The position of the stream in the order in which the other side started the streams.
	stop  func() // It tells the other side that the program does not need the rest of the stream.
}

// sendingStream is a stream to the other side.
type sendingStream struct {
	io.WriteCloser
	stop func() // It ends the stream without the data that did not arrive yet.
}

// connection is a QUIC connection, or a session of WebTransport. Each stream in it is independent, thus a lost packet delays only one stream.
type connection interface {
	// openRequest starts a stream with two directions.
	openRequest(ctx context.Context) (receivingStream, sendingStream, error)
	// acceptRequest waits for a stream with two directions.
	acceptRequest(ctx context.Context) (receivingStream, sendingStream, error)
	// openData starts a stream with one direction.
	openData(ctx context.Context) (sendingStream, error)
	// acceptData waits for a stream with one direction.
	acceptData(ctx context.Context) (receivingStream, error)
	// ReceiveDatagram waits for a packet that is not part of a stream.
	ReceiveDatagram(ctx context.Context) ([]byte, error)
	// Context returns a context that ends with the connection.
	Context() context.Context
	// close ends the connection. The data that did not arrive yet is lost.
	close(code closeCode, text string)
	// needsAddress tells if the first message must contain the address of the session.
	needsAddress() bool
}

// adapter is the common implementation of [connection].
type adapter[E streamCode, B exchange[E], S target[E], R source[E]] struct {
	transport[E, B, S, R]
	end    func(code closeCode, text string)
	native bool
}

// cancelled is the reason if the program stops a stream.
const cancelled = 1

// newReceiver makes a stream from the other side.
//
// Parameters:
//   - r: the stream.
func newReceiver[E streamCode](r source[E]) receivingStream {
	const typeBits = 2 // They tell which side started the stream, and whether it has two directions.
	return receivingStream{bufio.NewReader(r), uint64(r.StreamID()) >> typeBits, func() { r.CancelRead(cancelled) }}
}

// newSender makes a stream to the other side.
//
// Parameters:
//   - w: the stream.
func newSender[E streamCode](w target[E]) sendingStream {
	return sendingStream{w, func() { w.CancelWrite(cancelled) }}
}

// openRequest implements [connection].
func (a *adapter[E, B, S, R]) openRequest(ctx context.Context) (receivingStream, sendingStream, error) {
	return bothDirections[E](a.OpenStreamSync(ctx))
}

// acceptRequest implements [connection].
func (a *adapter[E, B, S, R]) acceptRequest(ctx context.Context) (receivingStream, sendingStream, error) {
	return bothDirections[E](a.AcceptStream(ctx))
}

// bothDirections divides a stream with two directions.
//
// Parameters:
//   - b: the stream.
//   - err: the error of the function that made the stream.
func bothDirections[E streamCode, B exchange[E]](b B, err error) (receivingStream, sendingStream, error) {
	if err != nil {
		return receivingStream{}, sendingStream{}, err
	}
	return newReceiver[E](b), newSender[E](b), nil
}

// openData implements [connection].
func (a *adapter[E, B, S, R]) openData(ctx context.Context) (sendingStream, error) {
	s, err := a.OpenUniStreamSync(ctx)
	if err != nil {
		return sendingStream{}, err
	}
	return newSender[E](s), nil
}

// acceptData implements [connection].
func (a *adapter[E, B, S, R]) acceptData(ctx context.Context) (receivingStream, error) {
	r, err := a.AcceptUniStream(ctx)
	if err != nil {
		return receivingStream{}, err
	}
	return newReceiver[E](r), nil
}

// close implements [connection].
func (a *adapter[E, B, S, R]) close(code closeCode, text string) { a.end(code, text) }

// needsAddress implements [connection].
func (a *adapter[E, B, S, R]) needsAddress() bool { return a.native }

// carrierKind is the protocol below Media over QUIC.
type carrierKind int

// These are the values of [carrierKind].
const (
	nativeQUIC carrierKind = iota
	webTransport
)

// connectionOptions has the options of the connection.
type connectionOptions struct {
	network.TLSOptions
	carrier    carrierKind
	listen     bool
	token      string // The value that proves the rights of the user, such as "Bearer 1234", or empty.
	bufferSize int
	timeout    time.Duration // The longest time without a packet, and the longest time for an answer.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (c *connectionOptions) read(o *avutil.Options) {
	const usualBuffer, usualTimeout = 1 << 20, 10_000_000
	c.TLSOptions.Read(o)
	c.carrier = avutil.Choice(o, "transport", nativeQUIC, map[string]carrierKind{"quic": nativeQUIC, "webtransport": webTransport})
	c.token = o.String("authorization", "")
	c.listen = o.Bool("listen", false)
	c.bufferSize = o.Int("buffer_size", usualBuffer, 1, 1<<31-1)
	if c.timeout = time.Duration(o.Duration("timeout", usualTimeout)) * time.Microsecond; c.timeout <= 0 {
		c.timeout = usualTimeout * time.Microsecond
	}
}

// quicConfig returns the limits of the connection.
func (c *connectionOptions) quicConfig() *quic.Config {
	const mostStreams, aliveParts = 1024, 3
	return &quic.Config{
		EnableDatagrams: true, EnableStreamResetPartialDelivery: true, MaxIdleTimeout: c.timeout, HandshakeIdleTimeout: c.timeout,
		KeepAlivePeriod: c.timeout / aliveParts, MaxIncomingUniStreams: mostStreams, MaxIncomingStreams: mostStreams,
	}
}

// connect opens the connection to a server, or waits for a client.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - a: the address.
func (c *connectionOptions) connect(ctx context.Context, a *address) (connection, error) {
	config, err := c.Config(a.Host)
	if err != nil {
		return nil, err
	}
	config.NextProtos = []string{protocolName}
	if c.listen && c.carrier == webTransport {
		return nil, errors.New("MoQ: the option listen supports only the transport quic")
	}
	if c.listen && len(config.Certificates) == 0 {
		return nil, errors.New("MoQ: a server needs the options cert_file and key_file")
	}
	socket, peer, err := network.OpenSocket(ctx, a.Address, c.listen, "", c.bufferSize)
	if err != nil {
		return nil, err
	}
	carrier := &quic.Transport{Conn: socket}
	release := func() {
		carrier.Close()
		socket.Close()
	}
	var result connection
	switch {
	case c.listen:
		result, err = c.accept(ctx, carrier, config, release)
	case c.carrier == webTransport:
		result, err = c.dialWeb(ctx, carrier, net.UDPAddrFromAddrPort(peer), config, a, release)
	default:
		var conn *quic.Conn
		if conn, err = carrier.Dial(ctx, net.UDPAddrFromAddrPort(peer), config, c.quicConfig()); err == nil {
			result = newNative(conn, release)
		}
	}
	if err != nil {
		release()
		if refused, ok := errors.AsType[*quic.TransportError](err); ok && refused.ErrorCode.IsCryptoError() && refused.Remote {
			err = fmt.Errorf("the server does not support %s: %w", protocolName, err)
		}
		return nil, fmt.Errorf("MoQ: %w", err)
	}
	return result, nil
}

// newNative makes a [connection] from a QUIC connection.
//
// Parameters:
//   - conn: the QUIC connection.
//   - release: closes the socket.
func newNative(conn *quic.Conn, release func()) connection {
	return &adapter[quic.StreamErrorCode, *quic.Stream, *quic.SendStream, *quic.ReceiveStream]{
		transport: conn, native: true,
		end: func(code closeCode, text string) {
			conn.CloseWithError(quic.ApplicationErrorCode(code), text)
			release()
		},
	}
}

// accept waits for one client.
//
// Parameters:
//   - ctx: the context that stops the function.
//   - carrier: the socket.
//   - config: the certificates.
//   - release: closes the socket.
func (c *connectionOptions) accept(ctx context.Context, carrier *quic.Transport, config *tls.Config, release func()) (connection, error) {
	server, err := carrier.Listen(config, c.quicConfig())
	if err != nil {
		return nil, err
	}
	conn, err := server.Accept(ctx)
	if err != nil {
		return nil, err
	}
	server.Close() // This rejects other clients, and keeps the connection.
	return newNative(conn, release), nil
}

// dialWeb connects to a server with WebTransport.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - carrier: the socket.
//   - peer: the address of the server.
//   - config: the certificates.
//   - a: the address of the user.
//   - release: closes the socket.
func (c *connectionOptions) dialWeb(ctx context.Context, carrier *quic.Transport, peer net.Addr, config *tls.Config, a *address, release func()) (connection, error) {
	config.NextProtos = nil
	dialer := &webtransport.Transport{
		TLSClientConfig: config, QUICConfig: c.quicConfig(), ApplicationProtocols: []string{protocolName},
		DialAddr: func(ctx context.Context, _ string, config *tls.Config, limits *quic.Config) (*quic.Conn, error) {
			return carrier.Dial(ctx, peer, config, limits)
		},
	}
	web := a.Address
	web.Scheme, web.User, web.Path = "https", "", a.path
	answer, session, err := dialer.Dial(ctx, web.String(), nil)
	if err != nil {
		dialer.Close()
		return nil, err
	}
	if name := strings.Trim(answer.Header.Get("WT-Protocol"), `"`); name != protocolName {
		dialer.Close() // The caller closes the socket.
		return nil, fmt.Errorf("the server does not support %s", protocolName)
	}
	return newWeb(session, func() {
		dialer.Close()
		release()
	}), nil
}

// newWeb makes a [connection] from a session of WebTransport.
//
// Parameters:
//   - session: the session.
//   - release: closes the socket.
func newWeb(session *webtransport.Session, release func()) connection {
	return &adapter[webtransport.StreamErrorCode, *webtransport.Stream, *webtransport.SendStream, *webtransport.ReceiveStream]{
		transport: session,
		end: func(code closeCode, text string) {
			session.CloseWithError(webtransport.SessionErrorCode(code), text)
			release()
		},
	}
}

// address is the address of a session and of a track.
type address struct {
	avformat.Address
	path  string    // The path and the query for the server.
	track trackName // The track with the catalog.
}

// parseAddress reads an address such as "moqt://host:port/path?query#msf:namespace--track". Refer to section 11.1 of the specification of the
// catalog (MSF).
//
// Parameters:
//   - text: the address.
//   - o: the options. The address can change them.
func parseAddress(text string, o *connectionOptions) (*address, error) {
	const usualTrack, usualPort = "catalog", 443
	a := &address{Address: avformat.SplitAddress(text), track: trackName{name: usualTrack}}
	if a.Port < 0 {
		a.Port = usualPort
	}
	path, fragment, _ := strings.Cut(a.Path, "#")
	if a.path = path; !strings.HasPrefix(path, "/") {
		a.path = "/" + path
	}
	if name, password, found := a.Credentials(); found && o.token == "" {
		o.token = "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":"+password))
	}
	if fragment == "" {
		return a, nil
	}
	kind, value, _ := strings.Cut(fragment, ":")
	if kind != "msf" {
		return nil, fmt.Errorf("MoQ: the part %q of the address is not correct; it must start with msf", fragment)
	}
	name, options, _ := strings.Cut(value, "&")
	var err error
	if a.track, err = parseTrackName(name); err != nil {
		return nil, fmt.Errorf("MoQ: %w", err)
	}
	for option := range strings.SplitSeq(options, "&") {
		switch name, value, _ := strings.Cut(option, "="); name {
		case "connection":
			if o.carrier = nativeQUIC; value == "wt" {
				o.carrier = webTransport
			}
		case "cat":
			token, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return nil, fmt.Errorf("MoQ: the token in the address is not correct: %w", err)
			}
			o.token = string(token)
		}
	}
	return a, nil
}
