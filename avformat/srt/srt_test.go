// Tests for the protocol SRT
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

package srt_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/srt"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// opened is the result of an open operation.
type opened struct {
	avformat.Resource
	err error
}

// listen waits for a connection in a goroutine.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - port: the port.
//   - direction: the direction of the data.
//   - options: more options.
func listen(ctx context.Context, port int, direction avformat.Direction, options string) <-chan opened {
	result := make(chan opened, 1)
	go func() {
		r, err := nettest.Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d?mode=listener%s", port, options), direction, nil)
		result <- opened{r, err}
	}()
	return result
}

// exchange sends data, and compares the received data with it.
//
// Parameters:
//   - tb: the test.
//   - data: the data.
//   - in, out: the two ends of the connection. The function closes them.
func exchange(tb testing.TB, data []byte, in, out avformat.Resource) {
	tb.Helper()
	sent := make(chan error, 1)
	go func() {
		const packet = 7 * 188
		for rest := data; len(rest) > 0; {
			n := min(packet, len(rest))
			if _, err := out.Write(rest[:n]); err != nil {
				out.Close()
				sent <- err
				return
			}
			rest = rest[n:]
		}
		sent <- out.Close()
	}()
	got, err := io.ReadAll(in)
	if err != nil {
		tb.Error(err)
	}
	if err := errors.Join(<-sent, in.Close()); err != nil {
		tb.Error(err)
	}
	if !bytes.Equal(got, data) {
		tb.Fatalf("got %d bytes, want %d, or the contents are different", len(got), len(data))
	}
}

// TestStream sends data from the listener to the caller, and from the caller to the listener.
func TestStream(t *testing.T) {
	const password = "&passphrase=a long password"
	for _, c := range []struct{ name, options string }{
		{"plain", ""}, {"encrypted", password}, {"key", password + "&pbkeylen=32&kmrefreshrate=300&kmpreannounce=100"},
		{"options", "&streamid=live&latency=50000&payload_size=max_size&maxbw=50000000&ffs=8192&timeout=5000000"},
		{"file", "&transtype=file" + password}, {"messages", "&transtype=file&messageapi=1"}, {"estimate", "&maxbw=0&lossmaxttl=3"},
	} {
		for _, listenerSends := range []bool{false, true} {
			t.Run(fmt.Sprint(c.name, listenerSends), func(t *testing.T) {
				t.Parallel()
				ctx, port := nettest.Context(t), nettest.Port(t, "udp")
				listening, calling := avformat.ForReading, avformat.ForWriting
				if listenerSends {
					listening, calling = calling, listening
				}
				wait := listen(ctx, port, listening, c.options)
				call, err := nettest.Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d?mode=caller%s", port, c.options), calling, nil)
				if err != nil {
					t.Fatal(err)
				}
				accepted := <-wait
				if accepted.err != nil {
					t.Fatal(accepted.err)
				}
				in, out := accepted.Resource, call
				if listenerSends {
					in, out = out, in
				}
				exchange(t, testmedia.Noise(1<<20), in, out)
			})
		}
	}
}

// TestRendezvous connects two programs that call each other.
func TestRendezvous(t *testing.T) {
	for _, options := range []string{"", "&passphrase=a long password&pbkeylen=24", "&transtype=file"} {
		ctx, port := nettest.Context(t), nettest.Port(t, "udp")
		open := func(own, other string, direction avformat.Direction) <-chan opened {
			result := make(chan opened, 1)
			go func() {
				address := fmt.Sprintf("srt://%s:%d?mode=rendezvous&localaddr=%s%s", other, port, own, options)
				r, err := (&avformat.Access{Direction: direction, Context: ctx}).Open(address)
				result <- opened{r, err}
			}()
			return result
		}
		wait := open("127.0.0.1", "127.0.0.2", avformat.ForReading)
		out, in := <-open("127.0.0.2", "127.0.0.1", avformat.ForWriting), <-wait
		if err := errors.Join(in.err, out.err); err != nil {
			t.Fatal(err)
		}
		exchange(t, testmedia.Noise(1<<20), in, out)
	}
}

// relay forwards packets between two programs, and loses some of them.
//
// Parameters:
//   - t: the test.
//   - port: the port of the listener.
//   - lost: the relay loses one packet of this number of packets.
//
// The result is the port for the caller.
func relay(t *testing.T, port int, lost int64) int {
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

// TestLoss sends data over a connection that loses packets. The time is sufficient to send a packet again several times.
func TestLoss(t *testing.T) {
	for _, options := range []string{"&latency=1000000", "&latency=1000000&lossmaxttl=5", "&transtype=file"} {
		t.Run(options, func(t *testing.T) { t.Parallel(); transferWithLoss(t, options) })
	}
}

// transferWithLoss sends data over a connection that loses packets.
//
// Parameters:
//   - t: the test.
//   - options: the options of the two programs.
func transferWithLoss(t *testing.T, options string) {
	ctx, port := nettest.Context(t), nettest.Port(t, "udp")
	wait := listen(ctx, port, avformat.ForReading, options)
	const lost = 20
	out, err := nettest.Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d?mode=caller%s", relay(t, port, lost), options), avformat.ForWriting, nil)
	if err != nil {
		t.Fatal(err)
	}
	accepted := <-wait
	if accepted.err != nil {
		t.Fatal(accepted.err)
	}
	exchange(t, testmedia.Noise(1<<20), accepted.Resource, out)
}

// TestErrors examines the errors.
func TestErrors(t *testing.T) {
	ctx, port := nettest.Context(t), nettest.Port(t, "udp")
	open := func(address string, direction avformat.Direction) error {
		r, err := (&avformat.Access{Direction: direction, Context: ctx}).Open(address)
		if err == nil {
			r.Close()
		}
		return err
	}
	for _, c := range []struct {
		address string
		want    error
	}{
		{"srt://127.0.0.1", nil}, {"srt://127.0.0.1:PORT?mode=rendezvous", nil}, {"srt://:PORT", nil}, {"srt://127.0.0.1:PORT?pbkeylen=17", nil},
		{"srt://127.0.0.1:PORT?passphrase=short", nil}, {"srt://127.0.0.1:PORT?connect_timeout=50", nil},
		{"srt://127.0.0.1:PORT?mode=listener&listen_timeout=50000", context.DeadlineExceeded},
	} {
		address := strings.ReplaceAll(c.address, "PORT", fmt.Sprint(port))
		if err := open(address, avformat.ForReading); err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", address, err, c.want)
		}
	}

	// The listener waits for a program with the correct password.
	stopped, cancel := context.WithCancel(ctx)
	wait := listen(stopped, port, avformat.ForReading, "&passphrase=correct password")
	for _, options := range []string{
		"?passphrase=wrong password", "", "?passphrase=correct password&transtype=file&messageapi=1", "?passphrase=correct password&messageapi=0",
	} {
		if err := open(fmt.Sprintf("srt://127.0.0.1:%d%s", port, options), avformat.ForWriting); err == nil {
			t.Errorf("%q: no error for an incorrect password", options)
		}
	}
	cancel()
	if got := <-wait; !errors.Is(got.err, context.Canceled) {
		t.Errorf("got the error %v after the end of the context", got.err)
	}
}

// TestInterrupt stops an operation that waits for data.
func TestInterrupt(t *testing.T) {
	for _, limited := range []bool{true, false} {
		ctx, cancel := context.WithCancel(nettest.Context(t))
		defer cancel()
		port, options := nettest.Port(t, "udp"), ""
		if limited {
			options = "&timeout=50000"
		} else {
			time.AfterFunc(300*time.Millisecond, cancel)
		}
		wait := listen(ctx, port, avformat.ForReading, options)
		out, err := nettest.Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d", port), avformat.ForWriting, nil)
		if err != nil {
			t.Fatal(err)
		}
		in := <-wait
		if in.err != nil {
			t.Fatal(in.err)
		}
		if _, err := in.Read(make([]byte, 10)); err == nil || errors.Is(err, io.EOF) {
			t.Errorf("got the error %v", err)
		}
		in.Close()
		out.Close()
	}
}

// BenchmarkStream measures the speed of a connection.
func BenchmarkStream(b *testing.B) {
	for name, options := range map[string]string{"plain": "", "encrypted": "&passphrase=a long password"} {
		b.Run(name, func(b *testing.B) {
			data := testmedia.Noise(16 << 20)
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				ctx, port := nettest.Context(b), nettest.Port(b, "udp")
				wait := listen(ctx, port, avformat.ForReading, options)
				out, err := nettest.Open(ctx, fmt.Sprintf("srt://127.0.0.1:%d?%s", port, options), avformat.ForWriting, nil)
				if err != nil {
					b.Fatal(err)
				}
				exchange(b, data, <-wait, out)
			}
		})
	}
}
