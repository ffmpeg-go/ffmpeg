// Tests for the protocol RIST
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

package rist_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/rist"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestStream sends data from the program that waits, and from the program that connects.
func TestStream(t *testing.T) {
	const password = "&secret=a password&encryption="
	for _, c := range []struct{ name, options string }{
		{"main", ""}, {"simple", "&rist_profile=simple"}, {"short", password + "128"}, {"long", password + "256&key-rotation=100"},
		{"options", "&buffer=200&pkt_size=9972&timing-mode=1&virt-dst-port=5000"},
	} {
		for _, waitingSends := range []bool{false, true} {
			if waitingSends && c.name == "simple" {
				continue
			}
			t.Run(fmt.Sprint(c.name, waitingSends), func(t *testing.T) {
				t.Parallel()
				port := nettest.Port(t, "udp") &^ 1
				from := nettest.Side{Address: fmt.Sprintf("rist://127.0.0.1:%d?%s", port, c.options)}
				to := nettest.Side{Address: fmt.Sprintf("rist://@127.0.0.1:%d?%s", port, c.options)}
				if waitingSends {
					from, to = to, from
				}
				nettest.Transfer(t, from, to, testmedia.Noise(1<<20))
			})
		}
	}
}

// TestLoss sends data over a connection that loses packets. The program must also encrypt the packets that it sends again.
func TestLoss(t *testing.T) {
	for _, options := range []string{"", "&secret=a password&encryption=128", "&timing-mode=1"} {
		t.Run(options, func(t *testing.T) {
			t.Parallel()
			const lost = 20
			port := nettest.Port(t, "udp")
			nettest.Transfer(t, nettest.Side{Address: fmt.Sprintf("rist://127.0.0.1:%d?%s", nettest.Relay(t, port, lost), options)},
				nettest.Side{Address: fmt.Sprintf("rist://@:%d?%s", port, options)}, testmedia.Noise(1<<20))
		})
	}
}

// TestReceivers sends the same data to two receivers.
func TestReceivers(t *testing.T) {
	ctx, port, data := nettest.Context(t), nettest.Port(t, "udp"), testmedia.Noise(1<<18)
	results := make(chan error, 2)
	open := func() (avformat.Resource, error) {
		return nettest.Open(ctx, fmt.Sprintf("rist://127.0.0.1:%d?buffer=300", port), avformat.ForReading, nil)
	}
	for range cap(results) {
		in, err := open()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			got, err := io.ReadAll(in)
			if err == nil && string(got) != string(data) {
				err = fmt.Errorf("got %d bytes that are not correct", len(got))
			}
			results <- errors.Join(err, in.Close())
		}()
	}
	out, err := nettest.Open(ctx, fmt.Sprintf("rist://@127.0.0.1:%d?buffer=300", port), avformat.ForWriting, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // The second receiver also needs time to connect.
	if _, err := out.Write(data); err != nil {
		t.Error(err)
	}
	if err := errors.Join(out.Close(), <-results, <-results); err != nil {
		t.Error(err)
	}
}

// TestErrors examines the errors.
func TestErrors(t *testing.T) {
	ctx, port := nettest.Context(t), nettest.Port(t, "udp")
	for _, c := range []struct {
		address   string
		direction avformat.Direction
	}{
		{"rist://127.0.0.1", avformat.ForReading}, {"rist://:PORT", avformat.ForReading},
		{"rist://127.0.0.1:PORT?encryption=100&secret=a", avformat.ForReading}, {"rist://127.0.0.1:PORT?encryption=128", avformat.ForReading},
		{"rist://127.0.0.1:PORT?secret=a", avformat.ForReading}, {"rist://127.0.0.1:PORT?username=a", avformat.ForReading},
		{"rist://127.0.0.1:5000?rist_profile=simple", avformat.ForReading}, {"rist://@127.0.0.1:5000?rist_profile=simple", avformat.ForWriting},
		{"rist://127.0.0.1:5001?rist_profile=simple", avformat.ForWriting}, {"rist://@:PORT?timeout=50000", avformat.ForWriting},
		{"rist://@:PORT", avformat.ForReading | avformat.ForWriting},
	} {
		address := strings.ReplaceAll(c.address, "PORT", fmt.Sprint(port))
		if r, err := (&avformat.Access{Direction: c.direction, Context: ctx}).Open(address); err == nil {
			r.Close()
			t.Errorf("%s: no error", address)
		}
	}
}

// TestInterrupt stops an input that waits for data.
func TestInterrupt(t *testing.T) {
	for options, want := range map[string]error{"": context.Canceled, "?timeout=50000": context.DeadlineExceeded} {
		ctx, cancel := context.WithCancel(nettest.Context(t))
		defer cancel()
		in, err := nettest.Open(ctx, fmt.Sprintf("rist://@:%d%s", nettest.Port(t, "udp"), options), avformat.ForReading, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want == context.Canceled {
			time.AfterFunc(50*time.Millisecond, cancel)
		}
		if _, err := in.Read(make([]byte, 10)); !errors.Is(err, want) {
			t.Errorf("got the error %v, want %v", err, want)
		}
		in.Close()
	}
}

// BenchmarkStream measures the speed of a connection. The result also has the delay of the receiver.
func BenchmarkStream(b *testing.B) {
	for name, options := range map[string]string{"plain": "", "encrypted": "&secret=a password&encryption=128"} {
		b.Run(name, func(b *testing.B) {
			data := testmedia.Noise(32 << 20)
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				port := nettest.Port(b, "udp")
				options := "bandwidth=1500000&buffer=100&rtt-max=50" + options
				nettest.Transfer(b, nettest.Side{Address: fmt.Sprintf("rist://127.0.0.1:%d?%s", port, options)},
					nettest.Side{Address: fmt.Sprintf("rist://@127.0.0.1:%d?%s", port, options)}, data)
			}
		})
	}
}
