// Encrypted packets with DTLS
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

// Ported to Go from libavformat/tls.c in FFmpeg 9.1. The cryptography comes from the package github.com/pion/dtls.

package network

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/pion/dtls/v3"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "dtls", Options: avformat.OptionNames(new(dtlsOptions).read), Open: openDTLS,
	})
}

// dtlsOptions has the options of the protocol.
type dtlsOptions struct {
	TLSOptions
	bufferSize int
	limit      int // The largest size of a UDP packet.
	mediaKeys  bool
	timeout    time.Duration
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (d *dtlsOptions) read(o *avutil.Options) {
	const usualBuffer, usualLimit, smallestLimit = 384 * 1024, 1096, 256
	d.TLSOptions.Read(o)
	d.bufferSize = o.Int("buffer_size", usualBuffer, -1, 1<<31-1)
	if d.limit = o.Int("mtu", 0, 0, 1<<16-1); d.limit < smallestLimit {
		d.limit = usualLimit
	}
	d.mediaKeys = o.Bool("use_srtp", false)
	d.timeout = Microseconds(o, "timeout", "rw_timeout")
}

// MediaKeySuite is the encryption for media that [StartDTLS] negotiates.
const MediaKeySuite = "SRTP_AES128_CM_HMAC_SHA1_80"

// StartDTLS makes an encrypted connection from a socket for packets. The context stops only this function.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - conn: the socket.
//   - peer: the address of the other computer.
//   - config: the certificates.
//   - server: true if the other computer starts the connection.
//   - limit: the largest size of a UDP packet.
//   - mediaKeys: true to also agree about keys for SRTP. Refer to RFC 5764.
func StartDTLS(ctx context.Context, conn net.PacketConn, peer net.Addr, config *tls.Config, server bool, limit int, mediaKeys bool) (*dtls.Conn, error) {
	const repeatInterval = 250 * time.Millisecond // The time after which a packet is lost.
	options := []dtls.Option{
		dtls.WithMTU(limit), dtls.WithFlightInterval(repeatInterval), dtls.WithInsecureSkipVerify(config.InsecureSkipVerify),
	}
	if len(config.Certificates) > 0 {
		options = append(options, dtls.WithCertificates(config.Certificates...))
	}
	if config.RootCAs != nil {
		options = append(options, dtls.WithRootCAs(config.RootCAs))
	}
	if config.VerifyPeerCertificate != nil {
		options = append(options, dtls.WithVerifyPeerCertificate(config.VerifyPeerCertificate))
	}
	if mediaKeys {
		options = append(options, dtls.WithSRTPProtectionProfiles(dtls.SRTP_AES128_CM_HMAC_SHA1_80))
	}
	var secure *dtls.Conn
	var err error
	if server {
		all := []dtls.ServerOption{dtls.WithClientAuth(dtls.ClientAuthType(config.ClientAuth))}
		for _, o := range options {
			all = append(all, o)
		}
		secure, err = dtls.ServerWithOptions(conn, peer, all...)
	} else {
		all := []dtls.ClientOption{dtls.WithServerName(config.ServerName)}
		for _, o := range options {
			all = append(all, o)
		}
		secure, err = dtls.ClientWithOptions(conn, peer, all...)
	}
	if err == nil {
		err = secure.HandshakeContext(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("DTLS: %w", err)
	}
	return secure, nil
}

// repeatedPacket is a socket that gives the first packet to its reader again.
type repeatedPacket struct {
	net.PacketConn
	data   []byte
	sender net.Addr
}

// ReadFrom implements [net.PacketConn].
func (r *repeatedPacket) ReadFrom(p []byte) (int, net.Addr, error) {
	if r.data == nil {
		return r.PacketConn.ReadFrom(p)
	}
	n := copy(p, r.data)
	r.data = nil
	return n, r.sender, nil
}

// securePackets is an open connection.
type securePackets struct {
	*Stream
	rest   Leftover
	packet []byte // The memory for one packet.
}

// openDTLS opens "dtls://host:port". With the option listen, it waits for a client.
//
// Parameters: refer to [avformat.Protocol].
func openDTLS(address string, a *avformat.Access) (avformat.Resource, error) {
	var o dtlsOptions
	if err := a.ReadOptions(address, o.read); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	config, err := o.Config(target.Host)
	if err != nil {
		return nil, err
	}
	if o.listen && len(config.Certificates) == 0 {
		return nil, errors.New("a server needs the options cert_file and key_file")
	}
	socket, other, err := OpenSocket(a.Context, target, o.listen, "", o.bufferSize)
	if err != nil {
		return nil, err
	}
	const longestAttempt = 30 * time.Second
	first := &repeatedPacket{PacketConn: socket, sender: net.UDPAddrFromAddrPort(other)}
	if o.listen {
		// The first packet tells the address of the client.
		stop := newGuard(a.Context, socket, 0)
		first.data = make([]byte, largestPacket)
		n, sender, err := socket.ReadFrom(first.data)
		if stop.release(); err != nil {
			socket.Close()
			return nil, stop.result(err)
		}
		first.data, first.sender = first.data[:n], sender
	}
	ctx, cancel := context.WithTimeout(a.Context, longestAttempt)
	defer cancel()
	conn, err := StartDTLS(ctx, first, first.sender, config, o.listen, o.limit, o.mediaKeys)
	if err != nil {
		return nil, err
	}
	s := &securePackets{Stream: NewStream(a.Context, conn, o.timeout), packet: make([]byte, largestPacket)}
	const mostOverhead = 64 // The header, the number, the proof and the padding that a cipher adds to a packet.
	s.packetSize = o.limit - mostOverhead
	return s, nil
}

// Read implements [avformat.Resource].
func (s *securePackets) Read(p []byte) (int, error) {
	return s.rest.Read(p, func(deliver func(packet []byte)) error {
		n, err := s.Stream.Read(s.packet)
		deliver(s.packet[:n])
		return err
	})
}
