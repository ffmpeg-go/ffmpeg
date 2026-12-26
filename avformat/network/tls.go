// TLS protocol
// Copyright (c) 2011 Martin Storsjo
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

// Ported to Go from libavformat/tls.c in FFmpeg 9.1.

package network

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "tls", Options: slices.Concat(TLSOptionNames, TCPOptionNames), Open: openTLS})
}

// TLSOptions has the options of an encrypted connection.
type TLSOptions struct {
	verify           bool
	authorities      string // The path of the file with the certificates of the authorities.
	certificate, key string // The paths of the files for this program.
	certificateText  string // The contents of these files, which have priority.
	keyText          string
	host             string // The name in the certificate of the server, if it is different from the name in the address.
	listen           bool
	proxy            string
}

// Read reads the options.
//
// Parameters:
//   - o: the options.
func (t *TLSOptions) Read(o *avutil.Options) {
	verify := o.Bool("verify", true)
	t.verify = o.Bool("tls_verify", verify)
	text := func(name, alias string) string { return cmp.Or(o.String(name, ""), o.String(alias, "")) }
	t.authorities = text("ca_file", "cafile")
	t.certificate, t.key = text("cert_file", "cert"), text("key_file", "key")
	t.certificateText, t.keyText = o.String("cert_pem", ""), o.String("key_pem", "")
	t.host = o.String("verifyhost", "")
	t.listen = o.Bool("listen", false)
	t.proxy = o.String("http_proxy", "")
}

// TLSOptionNames lists the options of an encrypted connection, without the options of the TCP connection.
var TLSOptionNames = avformat.OptionNames(new(TLSOptions).Read)

// Config returns the configuration for the package crypto/tls.
//
// Parameters:
//   - host: the name of the server.
func (t *TLSOptions) Config(host string) (*tls.Config, error) {
	config := &tls.Config{ServerName: cmp.Or(t.host, host), InsecureSkipVerify: !t.verify}
	if t.authorities != "" {
		text, err := os.ReadFile(t.authorities)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(text) {
			return nil, fmt.Errorf("%s contains no certificates", t.authorities)
		}
		config.RootCAs, config.ClientCAs = pool, pool
	}
	certificate, key := []byte(t.certificateText), []byte(t.keyText)
	for _, file := range []struct {
		text *[]byte
		path string
	}{{&certificate, t.certificate}, {&key, cmp.Or(t.key, t.certificate)}} {
		if len(*file.text) == 0 && file.path != "" {
			var err error
			if *file.text, err = os.ReadFile(file.path); err != nil {
				return nil, err
			}
		}
	}
	if len(certificate) > 0 {
		pair, err := tls.X509KeyPair(certificate, key)
		if err != nil {
			return nil, fmt.Errorf("certificate of this program: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return config, nil
}

// openTLS opens "tls://host:port". With the option listen, it waits for a client.
//
// Parameters: refer to [avformat.Protocol].
func openTLS(address string, a *avformat.Access) (avformat.Resource, error) {
	var o TLSOptions
	if err := a.ReadOptions(address, o.Read); err != nil {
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

	target.Scheme = "tcp"
	lower, listen := target.String(), "0"
	if o.listen {
		listen = "1"
	} else if address := ProxyFor(o.proxy, target.Host); address != "" {
		proxy := avformat.SplitAddress(address)
		proxy.Scheme, proxy.Path = "httpproxy", "/"+target.HostPort()
		lower = proxy.String()
	}
	transport, err := Dial(lower, a, map[string]string{"listen": listen})
	if err != nil {
		return nil, err
	}
	conn := tls.Client(transport, config)
	if o.listen {
		conn = tls.Server(transport, config)
	}
	if err := conn.HandshakeContext(a.Context); err != nil {
		transport.Close()
		return nil, fmt.Errorf("TLS: %w", err)
	}
	// The transport already has the interrupt and the time limit.
	return NewStream(a.Context, conn, 0), nil
}
