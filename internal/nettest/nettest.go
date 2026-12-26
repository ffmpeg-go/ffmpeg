// Help for tests of the network protocols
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

// Package nettest helps the tests of the network protocols. All connections stay on this computer.
package nettest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	mathrand "math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// limit is the longest time of one test. A longer test means that a connection does not stop.
const limit = 20 * time.Second

// These are the ports for the tests. Some protocols also use the ports immediately after the port in the address, thus [Port] uses
// only one port of each group.
const firstPort, groupCount, groupSize = 10000, 5500, 4

// lastGroup is the number of the last group. Each program starts at a different position, because the tests of several packages run
// at the same time.
var lastGroup atomic.Uint32

func init() { lastGroup.Store(mathrand.Uint32N(groupCount)) }

// Port returns a port that no program uses. The operating system does not give such a port to a different connection before the
// test uses it, because the port is below the usual range for that.
//
// Parameters:
//   - tb: the current test.
//   - network: "tcp" or "udp".
func Port(tb testing.TB, network string) int {
	tb.Helper()
	const attempts = 100
	var err error
	for range attempts {
		port := firstPort + int(lastGroup.Add(1)%groupCount)*groupSize
		address := fmt.Sprintf("127.0.0.1:%d", port)
		var socket io.Closer
		if network == "udp" {
			socket, err = net.ListenPacket(network, address)
		} else {
			socket, err = net.Listen(network, address)
		}
		if err == nil {
			socket.Close()
			return port
		}
	}
	tb.Fatal(err)
	return 0
}

// NeedIPv6 skips the test if this computer does not support IPv6.
//
// Parameters:
//   - tb: the current test.
func NeedIPv6(tb testing.TB) {
	tb.Helper()
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		tb.Skipf("no IPv6: %v", err)
	}
	listener.Close()
}

// Context returns a context that stops the operations of a test that takes too long.
//
// Parameters:
//   - tb: the current test.
func Context(tb testing.TB) context.Context {
	ctx, cancel := context.WithTimeout(tb.Context(), limit)
	tb.Cleanup(cancel)
	return ctx
}

// Certificate writes a certificate for this computer and its key. The certificate is its own authority.
//
// Parameters:
//   - tb: the current test.
//
// The results are the paths of the two files.
func Certificate(tb testing.TB) (certificate, key string) {
	tb.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	public, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		tb.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		tb.Fatal(err)
	}
	directory := tb.TempDir()
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0o600); err != nil {
			tb.Fatal(err)
		}
		return path
	}
	return write("certificate.pem", "CERTIFICATE", public), write("key.pem", "PRIVATE KEY", secret)
}

// Open opens an address. While the other side is not ready, the function tries again.
//
// Parameters:
//   - ctx: the context that stops the attempts.
//   - address: the address.
//   - direction: the direction of the data.
//   - options: the options of the protocol.
func Open(ctx context.Context, address string, direction avformat.Direction, options map[string]string) (avformat.Resource, error) {
	a := avformat.Access{Direction: direction, Context: ctx, Options: options}
	for {
		r, err := a.Open(address)
		if err == nil || ctx.Err() != nil {
			return r, err
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return nil, err
		}
	}
}

// Side tells how to open one side of a connection.
type Side struct {
	Address string
	Options map[string]string
}

// Transfer sends data from one side to the other side, and checks that it does not change.
//
// Parameters:
//   - tb: the current test.
//   - from, to: the sides.
//   - data: the data.
func Transfer(tb testing.TB, from, to Side, data []byte) {
	tb.Helper()
	ctx := Context(tb)
	sent := make(chan error, 1)
	go func() {
		w, err := Open(ctx, from.Address, avformat.ForWriting, from.Options)
		if err == nil {
			_, err = w.Write(data)
			if closeErr := w.Close(); err == nil {
				err = closeErr
			}
		}
		sent <- err
	}()
	r, err := Open(ctx, to.Address, avformat.ForReading, to.Options)
	if err != nil {
		tb.Fatalf("%s: %v", to.Address, err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if sendErr := <-sent; err != nil || sendErr != nil {
		tb.Fatalf("%s: read error %v, write error %v", to.Address, err, sendErr)
	}
	if !bytes.Equal(got, data) {
		tb.Errorf("%s: got %d bytes that are not the same as the %d bytes of the source", to.Address, len(got), len(data))
	}
}

// Relay forwards packets between two programs, and loses some of them.
//
// Parameters:
//   - t: the test.
//   - port: the port of the program that waits.
//   - lost: the relay loses one packet of this number of packets.
//
// The result is the port for the program that connects.
func Relay(t testing.TB, port int, lost int64) int {
	front, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { front.Close(); back.Close() })
	var client atomic.Pointer[net.Addr]
	var count atomic.Int64
	forward := func(read func([]byte) (int, error), write func([]byte)) {
		const firstPackets = 20 // They open the connection. A lost packet makes this slower.
		for b := make([]byte, 1<<16); ; {
			n, err := read(b)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if i := count.Add(1); err == nil && (i < firstPackets || i%lost != 0) {
				write(b[:n])
			}
		}
	}
	go forward(func(b []byte) (int, error) {
		n, from, err := front.ReadFrom(b)
		if err == nil {
			client.Store(&from)
		}
		return n, err
	}, func(b []byte) { back.Write(b) })
	go forward(back.Read, func(b []byte) { front.WriteTo(b, *client.Load()) })
	return front.LocalAddr().(*net.UDPAddr).Port
}
