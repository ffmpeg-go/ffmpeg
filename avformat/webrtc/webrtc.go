// The session with a server for WebRTC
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

// Package webrtc sends and receives media with WebRTC. A server for WHIP (RFC 9725) accepts a stream, and a server for WHEP
// (draft-ietf-wish-whep) sends one. One HTTP request starts the session.
package webrtc

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/http"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// options has the options that the muxer and the demuxer have in common.
type options struct {
	handshakeTime    time.Duration // The limit for the checks of ICE and the handshake of DTLS, or zero.
	timeout          int64         // The limit for the operations of the HTTP connection in microseconds, or -1.
	packetSize       int           // The largest size of a UDP packet.
	bufferSize       int
	token            string // The password for the server, or empty.
	certificate, key string // The paths of the files, or empty to make a new certificate.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (s *options) read(o *avutil.Options) {
	s.handshakeTime = time.Duration(max(o.Int("handshake_timeout", 5000, -1, 1<<31-1), 0)) * time.Millisecond
	s.timeout = o.Duration("timeout", -1)
	s.packetSize = o.Int("pkt_size", 1200, -1, 1<<31-1)
	s.bufferSize = o.Int("ts_buffer_size", -1, -1, 1<<31-1)
	s.token = o.String("authorization", "")
	s.certificate, s.key = o.String("cert_file", ""), o.String("key_file", "")
}

// client is one session with a server.
type client struct {
	*options
	access      *avformat.Access
	own         offer
	certificate *tls.Certificate
	answer      *answer
	resource    string // The address that ends the session, or empty.
	link        *link
	key         string   // The key for the packets to the server.
	decoder     *decoder // It decrypts the packets from the server.
}

// newClient prepares a session.
//
// Parameters:
//   - o: the options.
//   - access: the access to the network.
//   - role: refer to [offer].
func newClient(o *options, access *avformat.Access, role string) (*client, error) {
	c := &client{options: o, access: access.With(avformat.ForReading|avformat.ForWriting, nil)}
	if c.access.Context == nil {
		c.access.Context = context.Background()
	}
	if o.timeout >= 0 {
		c.access.Options["timeout"] = strconv.FormatInt(o.timeout, 10)
	}
	var err error
	if o.certificate != "" && o.key != "" {
		files := new(network.TLSOptions)
		files.Read(avutil.NewOptions(map[string]string{"cert_file": o.certificate, "key_file": o.key}))
		var config *tls.Config
		if config, err = files.Config(""); err == nil {
			c.certificate = &config.Certificates[0]
		}
	} else {
		c.certificate, err = makeCertificate()
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(c.certificate.Certificate[0])
	c.own = offer{credentials{randomText(4), randomText(16)}, hexadecimal(sum[:]), role}
	return c, nil
}

// randomText returns a random text with hexadecimal digits.
//
// Parameters:
//   - size: the number of random bytes.
func randomText(size int) string {
	b := make([]byte, size)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// makeCertificate makes a certificate for one session. The description contains its fingerprint, thus no authority is necessary.
func makeCertificate() (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	const day = 24 * time.Hour
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "WebRTC"},
		NotBefore: time.Now().Add(-day), NotAfter: time.Now().Add(365 * day),
	}
	public, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{public}, PrivateKey: key}, nil
}

// headers returns the lines for an HTTP request.
func (c *client) headers() string {
	text := "Cache-Control: no-cache\r\nContent-Type: application/sdp\r\n"
	if c.token != "" {
		text += "Authorization: Bearer " + c.token + "\r\n"
	}
	return text
}

// connect sends the description to the server, and makes the connection.
//
// Parameters:
//   - address: the address of the server.
//   - description: the description of the streams.
func (c *client) connect(address, description string) error {
	if scheme := avformat.SplitAddress(address).Scheme; scheme != "http" && scheme != "https" {
		return fmt.Errorf("WebRTC needs an address that starts with http or https, not %q", scheme)
	}
	err := c.exchange(address, description)
	if err == nil {
		err = c.open()
	}
	if err != nil {
		c.close()
	}
	return err
}

// exchange sends the description to the server, and reads the answer.
//
// Parameters: refer to [client.connect].
func (c *client) exchange(address, description string) error {
	const mostText = 1 << 18
	p := http.NewPoster(c.access, c.headers())
	defer p.Close()
	r, resource, err := p.Send("POST", address, []byte(description))
	if err != nil {
		return err
	}
	c.resource = resource
	text, err := io.ReadAll(io.LimitReader(r, mostText))
	if err != nil {
		return err
	}
	c.answer, err = parseAnswer(string(text))
	return err
}

// open connects to the address in the answer.
func (c *client) open() (err error) {
	ctx, cancel := c.access.Context, context.CancelFunc(func() {})
	if c.handshakeTime > 0 {
		ctx, cancel = context.WithTimeout(ctx, c.handshakeTime)
	}
	defer cancel()
	if c.link, err = openLink(c.access.Context, c.own.credentials, c.answer, c.bufferSize); err != nil {
		return err
	}
	if err := c.link.findTarget(ctx); err != nil {
		return err
	}
	// The packets of the handshake must fit through the same network as the media.
	const smallestPacket = 256
	key, other, err := c.link.encrypt(ctx, c.tlsConfig(), c.answer.serverStarts, max(c.packetSize, smallestPacket))
	if err != nil {
		return err
	}
	c.key = key
	c.decoder, err = newDecoder(other)
	return err
}

// tlsConfig returns the certificates for the handshake of DTLS.
func (c *client) tlsConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{*c.certificate}, InsecureSkipVerify: true, ClientAuth: tls.RequireAnyClientCert,
		// The fingerprint replaces the authority.
		VerifyPeerCertificate: func(certificates [][]byte, _ [][]*x509.Certificate) error {
			return c.answer.checkCertificate(certificates)
		},
	}
}

// checkCertificate compares a certificate with the fingerprint in the answer.
//
// Parameters:
//   - certificates: the certificates of the server.
func (a *answer) checkCertificate(certificates [][]byte) error {
	if len(certificates) == 0 {
		return errors.New("the server has no certificate")
	}
	data := certificates[0]
	var sum []byte
	switch a.hash {
	case "sha-1":
		s := sha1.Sum(data)
		sum = s[:]
	case "sha-256":
		s := sha256.Sum256(data)
		sum = s[:]
	case "sha-384":
		s := sha512.Sum384(data)
		sum = s[:]
	case "sha-512":
		s := sha512.Sum512(data)
		sum = s[:]
	default:
		return fmt.Errorf("the fingerprint function %q is not supported", a.hash)
	}
	want, err := hex.DecodeString(strings.ReplaceAll(a.fingerprint, ":", ""))
	if err != nil || !bytes.Equal(want, sum) {
		return errors.New("the certificate of the server does not have the fingerprint from its answer")
	}
	return nil
}

// close ends the connection, and tells the server to release the session. Without this, the server waits for a timeout, and other programs cannot
// use the same address.
func (c *client) close() error {
	if c.link != nil {
		c.link.close()
	}
	if c.resource == "" {
		return nil
	}
	const limit = 5 * time.Second
	// The user can stop the program. The server must also know about this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.access.Context), limit)
	defer cancel()
	access := *c.access
	access.Context = ctx
	p := http.NewPoster(&access, c.headers())
	r, _, err := p.Send("DELETE", c.resource, nil)
	if c.resource = ""; err == nil {
		_, err = io.Copy(io.Discard, r)
	}
	return cmp.Or(err, p.Close())
}
