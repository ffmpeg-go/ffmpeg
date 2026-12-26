// Tests of the connections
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

package network

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

type options = map[string]string

// TestStreams sends data through each type of connection, in the two directions.
func TestStreams(t *testing.T) {
	certificate, key := nettest.Certificate(t)
	server := options{"listen": "1", "cert_file": certificate, "key_file": key}
	client := options{"ca_file": certificate}
	for _, test := range []struct {
		name, address  string // The address has a verb for the port.
		server, client options
	}{
		{"TCP", "tcp://127.0.0.1:%d", options{"listen": "1"}, options{"tcp_nodelay": "1", "tcp_keepalive": "1"}},
		{"TCP over IPv6", "tcp://[::1]:%d", options{"listen": "1", "recv_buffer_size": "8192"}, options{"send_buffer_size": "8192"}},
		{"TCP with local address", "tcp://127.0.0.1:%d", options{"listen": "1"}, options{"local_addr": "127.0.0.1", "tcp_mss": "1000"}},
		{"TLS", "tls://127.0.0.1:%d", server, client},
		{"TLS with a different name", "tls://127.0.0.1:%d", server, options{"ca_file": certificate, "verifyhost": "localhost"}},
		{"TLS without verification", "tls://127.0.0.1:%d", server, options{"tls_verify": "0"}},
		{"Unix", "unix:" + filepath.Join(t.TempDir(), "s%d"), options{"listen": "1"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(test.address, "[::1]") {
				nettest.NeedIPv6(t)
			}
			data := testmedia.Noise(300_000)
			for range 2 {
				address := fmt.Sprintf(test.address, nettest.Port(t, "tcp"))
				listening, calling := nettest.Side{Address: address, Options: test.server}, nettest.Side{Address: address, Options: test.client}
				nettest.Transfer(t, calling, listening, data)
				address = fmt.Sprintf(test.address, nettest.Port(t, "tcp"))
				listening.Address, calling.Address = address, address
				nettest.Transfer(t, listening, calling, data)
			}
		})
	}
}

// TestBadCertificate checks that a client does not accept a server with an unknown certificate.
func TestBadCertificate(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	server.Config.ErrorLog = nil
	address := strings.Replace(server.URL, "https", "tls", 1)
	if _, err := avformat.OpenResource(address, false); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got the error %v", err)
	}
}

// TestStop checks that the end of the context and the time limits stop each operation that waits.
func TestStop(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0") // It accepts connections, but it sends nothing.
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	tcp := "tcp://" + silent.Addr().String()
	for _, test := range []struct {
		name, address string
		options       options // They make the operation stop with a time limit.
	}{
		{"TCP read", tcp, options{"timeout": "50000"}},
		{"TCP accept", fmt.Sprintf("tcp://127.0.0.1:%d?listen=1", nettest.Port(t, "tcp")), options{"listen_timeout": "50"}},
		{"TLS", strings.Replace(tcp, "tcp", "tls", 1), options{"rw_timeout": "50000"}},
		{"UDP read", fmt.Sprintf("udp://127.0.0.1:%d", nettest.Port(t, "udp")), options{"timeout": "50000"}},
		{"UDP read without queue", fmt.Sprintf("udp://127.0.0.1:%d?fifo_size=0", nettest.Port(t, "udp")), options{"timeout": "50000"}},
		{"Unix accept", "unix:" + filepath.Join(t.TempDir(), "s"), options{"listen": "1", "timeout": "50"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// use opens the address and reads from it. One of the operations must fail.
			use := func(ctx context.Context, o options) error {
				a := avformat.Access{Context: ctx, Options: o}
				r, err := a.Open(test.address)
				if err != nil {
					return err
				}
				defer r.Close()
				_, err = r.Read(make([]byte, 10))
				return err
			}
			if err := use(nettest.Context(t), test.options); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("with a time limit: got the error %v", err)
			}
			ctx, cancel := context.WithCancel(nettest.Context(t))
			time.AfterFunc(50*time.Millisecond, cancel)
			o := options{}
			if test.options["listen"] != "" {
				o["listen"] = "1"
			}
			if err := use(ctx, o); !errors.Is(err, context.Canceled) {
				t.Errorf("with the end of the context: got the error %v", err)
			}
		})
	}
}

// TestProxy opens a tunnel through a proxy that needs a password, and starts to receive data immediately.
func TestProxy(t *testing.T) {
	var targets []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targets = append(targets, r.Method+" "+r.Host)
		if user, password, _ := basic(r); user != "me" || password != "a:b" {
			w.Header().Set("Proxy-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		conn, _, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		// The first data is in the same packet as the header.
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\nfirst ")
		io.WriteString(conn, "second")
	}))
	defer proxy.Close()
	host := strings.TrimPrefix(proxy.URL, "http://")
	r, err := avformat.OpenResource("httpproxy://me:a%3Ab@"+host+"/example.org:7", false)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := io.ReadAll(r); string(got) != "first second" || err != nil {
		t.Errorf("got %q and error %v", got, err)
	}
	if len(targets) != 2 || targets[1] != "CONNECT example.org:7" {
		t.Errorf("the proxy got the requests %q", targets)
	}
	if _, err := avformat.OpenResource("httpproxy://"+host+"/example.org:7", false); err == nil || !strings.Contains(err.Error(), "407") {
		t.Errorf("without a password: got the error %v", err)
	}
	a := avformat.Access{Options: options{"http_proxy": proxy.URL}}
	if _, err := a.Open("tls://example.org:7"); err == nil || !strings.Contains(err.Error(), "407") {
		t.Errorf("TLS does not use the proxy: got the error %v", err)
	}
}

// basic reads the user and the password for a proxy.
//
// Parameters:
//   - r: the request.
func basic(r *http.Request) (user, password string, found bool) {
	r.Header.Set("Authorization", r.Header.Get("Proxy-Authorization"))
	return r.BasicAuth()
}

// TestProxyFor checks which hosts use the proxy.
func TestProxyFor(t *testing.T) {
	t.Setenv("http_proxy", "http://proxy:1")
	t.Setenv("no_proxy", "a.org, .b.org,*.c.org")
	for host, want := range map[string]bool{"a.org": false, "x.a.org": false, "b.org": false, "x.c.org": false, "xa.org": true, "d.org": true} {
		if got := ProxyFor("", host) != ""; got != want {
			t.Errorf("%s: got %t", host, got)
		}
	}
	if ProxyFor("http://own", "d.org") != "http://own" || ProxyFor("socks://own", "d.org") != "" {
		t.Error("the proxy from the options is not correct")
	}
}

// openPair opens an input and an output for UDP.
//
// Parameters:
//   - tb: the current test.
//   - host: the host.
//   - in, out: the options of the two sides.
func openPair(tb testing.TB, host string, in, out options) (avformat.Resource, avformat.Resource) {
	tb.Helper()
	ctx, address := nettest.Context(tb), fmt.Sprintf("udp://%s:%d", host, nettest.Port(tb, "udp"))
	input := avformat.Access{Context: ctx, Options: in}
	r, err := input.Open(address)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { r.Close() })
	output := avformat.Access{Context: ctx, Options: out, Direction: avformat.ForWriting}
	w, err := output.Open(address)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { w.Close() })
	return r, w
}

// TestPackets sends UDP packets with different options.
func TestPackets(t *testing.T) {
	for _, test := range []struct {
		name, host string
		in, out    options
	}{
		{"IPv4", "127.0.0.1", options{"timeout": "5000000"}, options{"dscp": "10", "buffer_size": "65536"}},
		{"IPv6", "[::1]", nil, options{"dscp": "10"}},
		{"name", "localhost", nil, nil},
		{"no queue", "127.0.0.1", options{"fifo_size": "0"}, nil},
		{"connected output", "127.0.0.1", nil, options{"connect": "1"}},
		{"sources", "127.0.0.1", options{"sources": "127.0.0.1,127.0.0.9"}, nil},
		{"blocked others", "127.0.0.1", options{"block": "127.0.0.9"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.host == "[::1]" {
				nettest.NeedIPv6(t)
			}
			exchange(t, test.host, test.in, test.out)
		})
	}
}

// exchange sends some packets and checks that they arrive.
//
// Parameters:
//   - t: the current test.
//   - host, in, out: refer to [openPair].
func exchange(t *testing.T, host string, in, out options) {
	r, w := openPair(t, host, in, out)
	if size := w.(avformat.PacketResource).MaxPacketSize(); size != 1472 {
		t.Errorf("the packet size is %d", size)
	}
	buffer := make([]byte, 5000)
	for _, size := range []int{1, 1472, 5000} {
		data := testmedia.Noise(size)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		// The first read operation gets only a part of the packet.
		n, err := r.Read(buffer[:size/2+1])
		if err == nil && n < size {
			var rest int
			rest, err = r.Read(buffer[n:])
			n += rest
		}
		if err != nil || !bytes.Equal(buffer[:n], data) {
			t.Errorf("%d bytes: got %d bytes and error %v", size, n, err)
		}
	}
}

// TestDTLS sends encrypted packets in the two directions.
func TestDTLS(t *testing.T) {
	certificate, key := nettest.Certificate(t)
	server := options{"listen": "1", "cert_file": certificate, "key_file": key}
	for name, client := range map[string]options{
		"with authority":       {"ca_file": certificate},
		"without verification": {"tls_verify": "0", "mtu": "1400"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, address := nettest.Context(t), fmt.Sprintf("dtls://127.0.0.1:%d", nettest.Port(t, "udp"))
			sides := make(chan avformat.Resource, 1)
			go func() {
				r, err := nettest.Open(ctx, address, avformat.ForReading, server)
				if err != nil {
					t.Error(err)
				}
				sides <- r
			}()
			calling, err := nettest.Open(ctx, address, avformat.ForWriting, client)
			if err != nil {
				t.Fatal(err)
			}
			defer calling.Close()
			listening := <-sides
			if listening == nil {
				return
			}
			defer listening.Close()
			buffer := make([]byte, 2000)
			for _, size := range []int{1, 1000, calling.(avformat.PacketResource).MaxPacketSize()} {
				data := testmedia.Noise(size)
				for _, pair := range [][2]avformat.Resource{{calling, listening}, {listening, calling}} {
					if _, err := pair[0].Write(data); err != nil {
						t.Fatal(err)
					}
					if n, err := pair[1].Read(buffer); err != nil || !bytes.Equal(buffer[:n], data) {
						t.Errorf("%d bytes: got %d bytes and error %v", size, n, err)
					}
				}
			}
		})
	}
	t.Run("wrong authority", func(t *testing.T) {
		ctx, address := nettest.Context(t), fmt.Sprintf("dtls://127.0.0.1:%d", nettest.Port(t, "udp"))
		go func() {
			listening := avformat.Access{Context: ctx, Options: server}
			if r, err := listening.Open(address); err == nil {
				r.Close()
			}
		}()
		time.Sleep(50 * time.Millisecond) // UDP does not tell when the server is ready.
		calling := avformat.Access{Context: ctx, Direction: avformat.ForWriting}
		if w, err := calling.Open(address); err == nil {
			w.Close()
			t.Error("a certificate without an authority gives no error")
		}
	})
}

// TestMulticast sends packets to a group, and checks that the input ignores packets that are not for the group.
func TestMulticast(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the network card for this computer itself does not always support multicast")
	}
	for name, in := range map[string]options{
		"all sources": {"localaddr": "127.0.0.1"},
		"one source":  {"localaddr": "127.0.0.1", "sources": "127.0.0.1"},
		"blocked":     {"localaddr": "127.0.0.1", "block": "127.0.0.9"},
	} {
		t.Run(name, func(t *testing.T) {
			in["timeout"] = "2000000"
			r, w := openPair(t, "239.255.7.9", in, options{"localaddr": "127.0.0.1", "ttl": "0"})
			d := w.(*datagrams)
			direct := *net.UDPAddrFromAddrPort(d.target)
			direct.IP = net.IPv4(127, 0, 0, 1)
			d.conn.WriteToUDP([]byte("other"), &direct)
			if _, err := w.Write([]byte("group")); err != nil {
				t.Skipf("this computer does not permit multicast: %v", err)
			}
			buffer := make([]byte, 100)
			if n, err := r.Read(buffer); string(buffer[:n]) != "group" || err != nil {
				t.Errorf("got %q and error %v", buffer[:n], err)
			}
		})
	}
}

// TestOverrun fills the queue of an input.
func TestOverrun(t *testing.T) {
	for _, ignore := range []string{"0", "1"} {
		r, w := openPair(t, "127.0.0.1", options{"fifo_size": "10", "overrun_nonfatal": ignore}, nil)
		data := make([]byte, 1000)
		for i := range 5 {
			data[0] = byte(i)
			w.Write(data)
		}
		q := r.(*datagrams).queue
		for range 1000 {
			q.mutex.Lock()
			done := q.err != nil
			q.mutex.Unlock()
			if done {
				break
			}
			if ignore == "1" {
				time.Sleep(50 * time.Millisecond)
				break
			}
			time.Sleep(time.Millisecond)
		}
		if n, err := r.Read(data); n != 1000 || data[0] != 0 || err != nil {
			t.Errorf("got %d bytes and error %v", n, err)
		}
		if ignore == "1" {
			w.Write([]byte("last"))
			if n, err := r.Read(data); string(data[:n]) != "last" || err != nil {
				t.Errorf("got %q and error %v", data[:n], err)
			}
		} else if _, err := r.Read(data); err == nil || !strings.Contains(err.Error(), "full") {
			t.Errorf("got the error %v", err)
		}
	}
}

// TestPacer checks the speed of an output with a limit.
func TestPacer(t *testing.T) {
	p := pacer{rate: 800_000, burst: 80_000} // It is 100 kB per second.
	start := time.Now()
	for range 30 {
		if err := p.wait(t.Context(), 1000); err != nil {
			t.Fatal(err)
		}
	}
	// The burst is 10 kB, thus the last packet waits for 19 kB.
	if used := time.Since(start); used < 180*time.Millisecond || used > 2*time.Second {
		t.Errorf("30 kB took %v", used)
	}
}

// TestBadOptions checks addresses and options that are not correct.
func TestBadOptions(t *testing.T) {
	for _, address := range []string{
		"tcp://127.0.0.1", "tcp://127.0.0.1:1?listen=2", "tcp://127.0.0.1:1?listen=9", "tls://127.0.0.1:1?listen=1",
		"tls://127.0.0.1:1?ca_file=/nowhere", "tls://127.0.0.1:1?cert_file=/nowhere", "udp://127.0.0.1:1?ttl=300",
		"udp://127.0.0.1:0?sources=1.1.1.1&block=2.2.2.2", "udp://239.0.0.1:0?localaddr=203.0.113.9", "unix:/nowhere/x",
		"httpproxy://127.0.0.1:1/a b", "dtls://127.0.0.1:1?listen=1",
	} {
		if r, err := avformat.OpenResource(address, false); err == nil {
			r.Close()
			t.Errorf("%s: got no error", address)
		}
	}
	if _, err := avformat.OpenResource("udp://", true); err == nil {
		t.Error("an output without a host gives no error")
	}
}

// BenchmarkQueue measures the queue between the receiver and the program.
func BenchmarkQueue(b *testing.B) {
	q, data, buffer := newPacketQueue(1<<20), make([]byte, 1316), make([]byte, largestPacket)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		q.push(data)
		q.pop(b.Context(), buffer, 0)
	}
}

// BenchmarkUDP measures a full transfer of packets with the usual size for MPEG-TS.
func BenchmarkUDP(b *testing.B) {
	for name, in := range map[string]options{"queue": nil, "direct": {"fifo_size": "0"}} {
		b.Run(name, func(b *testing.B) {
			r, w := openPair(b, "127.0.0.1", in, nil)
			data, buffer := make([]byte, 1316), make([]byte, 1316)
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				w.Write(data)
				if _, err := r.Read(buffer); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
