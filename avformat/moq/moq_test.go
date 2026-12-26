// Tests for sessions of Media over QUIC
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
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/webtransport-go"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/bsf"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

const (
	frameCount  = 100
	audioFrames = 200
	audioRate   = 48000
)

// parameterSets has the parameter sets of H.264 with start codes.
const parameterSets = "\x00\x00\x00\x01\x67\x42\xC0\x1E\xD9\x00\x00\x00\x01\x68\xCE\x3C\x80"

// options are the options of a muxer or a demuxer.
type options = map[string]string

// media returns an H.264 stream and an Opus stream of 4 seconds.
func media() ([]*avformat.Stream, []avcodec.Packet) {
	noise := testmedia.Noise(200_000)
	for i := range noise {
		noise[i] |= 1 // Without zeros, the data has no start codes.
	}
	video := formattest.Packets(0, frameCount, 40, func(i int) ([]byte, bool) {
		if i%25 == 0 {
			return append([]byte(parameterSets+"\x00\x00\x00\x01\x65"), noise[i*100:][:5000]...), true
		}
		return append([]byte("\x00\x00\x00\x01\x41"), noise[i*100:][:100+i*50]...), false
	})
	audio := formattest.Packets(1, audioFrames, 20, func(i int) ([]byte, bool) {
		return append([]byte{0xFC}, noise[i*7:][:60+i]...), true // One stereo frame of 20 ms.
	})
	packets := slices.Concat(video, audio)
	slices.SortStableFunc(packets, func(a, b avcodec.Packet) int { return int(a.PTS - b.PTS) })
	unit := avutil.Rational{Num: 1, Den: 1000}
	return []*avformat.Stream{
		{Parameters: avcodec.Parameters{ID: avcodec.H264, Type: avcodec.Video, Width: 64, Height: 48, Extradata: []byte(parameterSets)}, TimeBase: unit},
		{Parameters: avcodec.Parameters{ID: avcodec.Opus, Type: avcodec.Audio, SampleRate: audioRate, Layout: avutil.DefaultLayout(2)}, TimeBase: unit},
	}, packets
}

// send sends the streams of [media], or other streams.
//
// Parameters:
//   - ctx: the context that stops the operations.
//   - address: the address.
//   - private: the options of the muxer.
//   - streams, packets: the media.
func send(ctx context.Context, address string, private options, streams []*avformat.Stream, packets []avcodec.Packet) error {
	format, err := avformat.MuxerByName("moq")
	if err != nil {
		return err
	}
	out := avformat.NewOutput(nil, format)
	out.Address, out.Access.Context, out.InOrder = address, ctx, true
	for _, s := range streams {
		out.AddStream(s.Parameters, s.TimeBase)
	}
	if err := out.WriteHeader(private); err != nil {
		return err
	}
	for i := range packets {
		p := packets[i].Share()
		p.Rescale(streams[p.Stream].TimeBase, out.Streams[p.Stream].TimeBase)
		if err := out.WritePacket(p); err != nil {
			out.Close()
			return err
		}
	}
	return out.Close()
}

// receiveAll opens an address and returns its streams and packets.
//
// Parameters:
//   - ctx: the context that stops the operations.
//   - address: the address.
//   - private: the options of the demuxer.
func receiveAll(ctx context.Context, address string, private options) ([]*avformat.Stream, []*avcodec.Packet, error) {
	in, err := avformat.OpenInput(address, avformat.InputOptions{Context: ctx, Private: private, HeaderOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer in.Close()
	var packets []*avcodec.Packet
	for {
		p := new(avcodec.Packet)
		err := in.ReadPacket(p)
		if err == io.EOF {
			return in.Streams, packets, nil
		}
		if err != nil {
			return in.Streams, packets, err
		}
		packets = append(packets, p)
	}
}

// with returns a copy of options with more options.
//
// Parameters:
//   - all: the options.
func with(all ...options) options {
	result := options{}
	for _, one := range all {
		maps.Copy(result, one)
	}
	return result
}

// checkPackets compares the received packets of each stream with the sent packets.
//
// Parameters:
//   - tb: the current test.
//   - got: the received packets.
//   - streams: the received streams.
//   - want: the sent packets, with the time base 1/1000.
func checkPackets(tb testing.TB, got []*avcodec.Packet, streams []*avformat.Stream, want []avcodec.Packet) {
	tb.Helper()
	next := make([]int, len(streams))
	for _, p := range want {
		i := next[p.Stream]
		for i < len(got) && got[i].Stream != p.Stream {
			i++
		}
		if i == len(got) {
			tb.Fatalf("stream %d: the packet with the time %d did not arrive", p.Stream, p.PTS)
		}
		g := got[i]
		time := avutil.RescaleTime(g.PTS, streams[p.Stream].TimeBase, avutil.Rational{Num: 1, Den: 1000})
		isEqual := bytes.Equal(g.Data, p.Data)
		if streams[p.Stream].ID == avcodec.H264 { // The start codes can have a different size.
			isEqual = slices.EqualFunc(slices.Collect(nal.Units(g.Data)), slices.Collect(nal.Units(p.Data)), bytes.Equal)
		}
		if time != p.PTS || g.Key != p.Key || !isEqual {
			tb.Fatalf("stream %d: got a packet with the time %d, %d bytes and %v, want %d, %d bytes and %v", p.Stream, time, len(g.Data), g.Key, p.PTS, len(p.Data), p.Key)
		}
		next[p.Stream] = i + 1
	}
	if len(got) != len(want) {
		tb.Errorf("got %d packets, want %d", len(got), len(want))
	}
}

// TestSession sends streams from a muxer to a demuxer.
func TestSession(t *testing.T) {
	t.Parallel()
	certificate, key := nettest.Certificate(t)
	server, client := options{"listen": "1", "cert_file": certificate, "key_file": key}, options{"ca_file": certificate}
	streams, packets := media()
	for name, test := range map[string]struct {
		mux, demux   options
		playerWaits  bool // The demuxer is the server.
		lost         int64
		webTransport bool
		fragment     string
	}{
		"publish":                   {playerWaits: true},
		"publish frames":            {playerWaits: true, mux: options{"mapping": "frame"}, fragment: "#msf:live-one--all"},
		"announce":                  {playerWaits: true, mux: options{"flow": "announce"}, fragment: "#msf:live-one--catalog"},
		"play":                      {},
		"play frames":               {mux: options{"mapping": "frame"}, fragment: "#msf:live--catalog"},
		"publish, bad network":      {playerWaits: true, lost: 15},
		"play, bad network":         {lost: 15},
		"play with WebTransport":    {webTransport: true, demux: options{"transport": "webtransport"}},
		"publish with WebTransport": {webTransport: true, playerWaits: true, mux: options{"transport": "webtransport"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, port := nettest.Context(t), nettest.Port(t, "udp")
			muxOptions, demuxOptions := with(server, test.mux), with(client, test.demux)
			front := port
			switch {
			case test.lost > 0:
				front = nettest.Relay(t, port, test.lost)
			case test.webTransport:
				front = newBridge(t, certificate, key, port)
			}
			muxPort, demuxPort := port, front
			if test.playerWaits {
				muxOptions, demuxOptions = with(client, test.mux), with(server, test.demux)
				muxPort, demuxPort = front, port
			}
			address := func(port int) string { return fmt.Sprintf("moqt://127.0.0.1:%d/live%s", port, test.fragment) }
			sent := make(chan error, 1)
			go func() { sent <- send(ctx, address(muxPort), muxOptions, streams, packets) }()
			// Without the parsers, the packets do not change.
			gotStreams, got, err := receiveAll(ctx, address(demuxPort), with(demuxOptions, options{"fflags": "noparse"}))
			if err := <-sent; err != nil {
				t.Error(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(gotStreams) != 2 {
				t.Fatalf("got %d streams", len(gotStreams))
			}
			if v, a := gotStreams[0], gotStreams[1]; v.ID != avcodec.H264 || v.Width != 64 || a.ID != avcodec.Opus || a.Layout.Channels != 2 || a.SampleRate != audioRate {
				t.Errorf("got the streams %+v and %+v", v.Parameters, a.Parameters)
			}
			if !bytes.Contains(gotStreams[0].Extradata, []byte("\x00\x00\x01\x67\x42")) {
				t.Errorf("got the extradata %x", gotStreams[0].Extradata)
			}
			checkPackets(t, got, gotStreams, packets)
		})
	}
}

// newBridge starts a server for WebTransport that forwards all streams to a server for native QUIC. The result is its port.
//
// Parameters:
//   - t: the current test.
//   - certificate, key: the paths of the files for the server.
//   - port: the port of the other server.
func newBridge(t *testing.T, certificate, key string, port int) int {
	pair, err := tls.LoadX509KeyPair(certificate, key)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &webtransport.Server{
		H3:                   &http3.Server{TLSConfig: http3.ConfigureTLSConfig(&tls.Config{Certificates: []tls.Certificate{pair}})},
		ApplicationProtocols: []string{protocolName},
	}
	webtransport.ConfigureHTTP3Server(server.H3)
	server.H3.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		session, err := server.Upgrade(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		o := &connectionOptions{bufferSize: 1 << 16, timeout: 10 * time.Second}
		o.TLSOptions.Read(avutil.NewOptions(options{"tls_verify": "0"}))
		a, _ := parseAddress(fmt.Sprintf("moqt://127.0.0.1:%d", port), o)
		to, err := o.connect(t.Context(), a)
		if err != nil {
			t.Error(err)
			return
		}
		bridge(t.Context(), newWeb(session, func() {}), to)
	})
	go server.Serve(socket)
	t.Cleanup(func() {
		server.Close()
		socket.Close()
	})
	return socket.LocalAddr().(*net.UDPAddr).Port
}

// bridge forwards all streams between two connections until one of them ends.
//
// Parameters:
//   - ctx: the context that stops the operation.
//   - a, b: the connections.
func bridge(ctx context.Context, a, b connection) {
	copyStream := func(from receivingStream, to sendingStream) {
		if _, err := io.Copy(to, from); err != nil {
			from.stop()
			to.stop()
			return
		}
		to.Close()
	}
	var workers sync.WaitGroup
	forward := func(from, to connection) {
		workers.Go(func() {
			// The streams must keep their order. The package for WebTransport can give them in a different order.
			waiting, next := map[uint64]receivingStream{}, uint64(0)
			if !from.needsAddress() {
				next = 1 // The first stream of a client with WebTransport is the control stream of HTTP/3.
			}
			for {
				in, err := from.acceptData(ctx)
				if err != nil {
					to.close(noError, "")
					return
				}
				waiting[in.place] = in
				for first, found := waiting[next]; found; first, found = waiting[next] {
					delete(waiting, next)
					next++
					if out, err := to.openData(ctx); err == nil {
						workers.Go(func() { copyStream(first, out) })
					}
				}
			}
		})
		workers.Go(func() {
			for {
				in, answer, err := from.acceptRequest(ctx)
				if err != nil {
					return
				}
				if result, out, err := to.openRequest(ctx); err == nil {
					workers.Go(func() { copyStream(in, out) })
					workers.Go(func() { copyStream(result, answer) })
				}
			}
		})
	}
	forward(a, b)
	forward(b, a)
	workers.Wait()
}

// TestCodecs sends one stream for each codec.
func TestCodecs(t *testing.T) {
	t.Parallel()
	certificate, key := nettest.Certificate(t)
	const (
		avcRecord  = "\x01\x42\xC0\x1E\xFF\xE1\x00\x05\x67\x42\xC0\x1E\xD9\x01\x00\x04\x68\xCE\x3C\x80"
		streamInfo = "\x10\x00\x10\x00\x00\x00\x10\x00\x00\x10\x0b\xb8\x02\xf0\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"
		delimiter  = "\x12\x00"
	)
	for name, test := range map[string]struct {
		id              avcodec.ID
		extradata, data string
		want, result    string // The extradata and the packet that must arrive. They are empty if there is no change.
	}{
		"H.264 in a container": {avcodec.H264, avcRecord, "\x00\x00\x00\x02\x65\x81", parameterSets, parameterSets + "\x00\x00\x01\x65\x81"},
		"VP8":                  {id: avcodec.VP8, data: "\x10\x02\x00"},
		"VP9":                  {id: avcodec.VP9, data: "\x82\x49\x83"},
		"AV1":                  {id: avcodec.AV1, data: delimiter + "\x32\x01\x10", result: "\x32\x01\x10"},
		"AAC":                  {id: avcodec.AAC, extradata: "\x11\x90", data: "abc"},
		"AAC without header":   {id: avcodec.AAC, data: "abc", want: "\x11\x90"},
		"FLAC":                 {id: avcodec.FLAC, extradata: streamInfo, data: "abc"},
		"MP3":                  {id: avcodec.MP3, data: "abc"},
		"PCM":                  {id: avcodec.PCMS16LE, data: "abcd"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, address := nettest.Context(t), fmt.Sprintf("moqt://127.0.0.1:%d/live", nettest.Port(t, "udp"))
			s := &avformat.Stream{
				Parameters: avcodec.Parameters{ID: test.id, Type: test.id.Info().Type, Extradata: []byte(test.extradata)},
				TimeBase:   avutil.Rational{Num: 1, Den: 1000},
			}
			if s.Type == avcodec.Video {
				s.Width, s.Height = 64, 48
			} else {
				s.SampleRate, s.Layout = audioRate, avutil.DefaultLayout(2)
			}
			sent := make(chan error, 1)
			go func() {
				sent <- send(ctx, address, options{"ca_file": certificate}, []*avformat.Stream{s}, []avcodec.Packet{{Data: []byte(test.data), PTS: 0, DTS: 0, Key: true}})
			}()
			streams, got, err := receiveAll(ctx, address, options{"listen": "1", "cert_file": certificate, "key_file": key, "fflags": "noparse"})
			if err := <-sent; err != nil {
				t.Error(err)
			}
			if err != nil || len(streams) != 1 || len(got) != 1 {
				t.Fatalf("got %d streams, %d packets and %v", len(streams), len(got), err)
			}
			if test.want == "" {
				test.want = test.extradata
			}
			if test.result == "" {
				test.result = test.data
			}
			if streams[0].ID != test.id || string(streams[0].Extradata) != test.want || string(got[0].Data) != test.result {
				t.Errorf("got %s with the extradata %x and the packet %x, want %x and %x", streams[0].ID, streams[0].Extradata, got[0].Data, test.want, test.result)
			}
		})
	}
}

// strictServer is a [handler] that examines the requests of a client. It has a catalog but no media.
type strictServer struct {
	noMedia
	token   string // The correct token, or empty.
	catalog string
}

// answer implements [handler].
func (s *strictServer) answer(r *request, m *message) {
	const unauthorizedRequest = 0x1
	token := ""
	if p := m.parameter(tokenParameter); p != nil && len(p.data) > 2 {
		token = string(p.data[2:])
	}
	switch {
	case token != s.token:
		r.reject(unauthorizedRequest, "")
	case m.kind != subscribe || m.track.name != "catalog":
		r.reject(requestUnknownTrack, "")
	default:
		r.send(&message{kind: subscribeOK, alias: 5})
		t := &outbound{alias: 5, started: make(chan struct{})}
		t.accept(r, nil)
		t.sendCatalog(r.session, []byte(s.catalog))
		<-r.context.Done()
	}
}

// TestErrors examines sessions that cannot start.
func TestErrors(t *testing.T) {
	t.Parallel()
	certificate, key := nettest.Certificate(t)
	const video = `{"name":"0","packaging":"%s","codec":"%s","isLive":true}`
	list := func(tracks string) string { return `{"version":"draft-02","tracks":[` + tracks + `]}` }
	for name, test := range map[string]struct {
		server strictServer
		client options
		muxes  bool
		want   string
	}{
		"no token":            {server: strictServer{token: "secret"}, want: "the user or the password is not correct"},
		"token":               {server: strictServer{token: "secret", catalog: list("")}, client: options{"authorization": "secret"}, want: "no track that the program can play"},
		"other version":       {server: strictServer{catalog: `{"version":"1","tracks":[]}`}, want: `the version "1" of the catalog is not supported`},
		"no JSON":             {server: strictServer{catalog: "x"}, want: "the catalog is not correct"},
		"only changes":        {server: strictServer{catalog: `{"version":"draft-02","deltaUpdate":[]}`}, want: "only changes"},
		"unknown format":      {server: strictServer{catalog: list(fmt.Sprintf(video, "cmaf", "avc1"))}, want: "no track that the program can play"},
		"unknown codec":       {server: strictServer{catalog: list(fmt.Sprintf(video, "loc", "xyz"))}, want: "no track that the program can play"},
		"absent track":        {server: strictServer{catalog: list(fmt.Sprintf(video, "loc", "vp8"))}, want: "no track that the program can play"},
		"wrong certificate":   {client: options{"ca_file": ""}, want: "certificate"},
		"refused publisher":   {muxes: true, want: "the server does not accept the catalog"},
		"wrong track address": {client: options{"address": "#x"}, want: "it must start with msf"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(nettest.Context(t))
			defer cancel()
			port := nettest.Port(t, "udp")
			o := new(connectionOptions)
			o.read(avutil.NewOptions(options{"listen": "1", "cert_file": certificate, "key_file": key}))
			done := make(chan struct{})
			go func() {
				defer close(done)
				a, _ := parseAddress(fmt.Sprintf("moqt://127.0.0.1:%d", port), o)
				if s, err := openSession(&avformat.Access{Context: ctx}, a, o, &test.server, "test"); err == nil {
					<-s.context.Done()
					s.end()
				}
			}()
			client := with(options{"ca_file": certificate, "timeout": "2000000"}, test.client)
			address := fmt.Sprintf("moqt://127.0.0.1:%d/live%s", port, client["address"])
			delete(client, "address")
			var err error
			if test.muxes {
				streams, packets := media()
				err = send(ctx, address, client, streams, packets)
			} else {
				_, _, err = receiveAll(ctx, address, client)
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got the error %v, want %q", err, test.want)
			}
			cancel()
			<-done
		})
	}
}

// TestInterrupt stops operations that wait.
func TestInterrupt(t *testing.T) {
	t.Parallel()
	certificate, key := nettest.Certificate(t)
	server := options{"listen": "1", "cert_file": certificate, "key_file": key}
	streams, packets := media()
	for name, run := range map[string]func(ctx context.Context, address string) error{
		"player without a server": func(ctx context.Context, address string) error {
			_, _, err := receiveAll(ctx, address, nil)
			return err
		},
		"publisher without a server": func(ctx context.Context, address string) error { return send(ctx, address, nil, streams, packets) },
		"player without a client": func(ctx context.Context, address string) error {
			_, _, err := receiveAll(ctx, address, server)
			return err
		},
		"publisher without a client": func(ctx context.Context, address string) error { return send(ctx, address, server, streams, packets) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(nettest.Context(t), 100*time.Millisecond)
			defer cancel()
			begin := time.Now()
			if err := run(ctx, fmt.Sprintf("moqt://127.0.0.1:%d", nettest.Port(t, "udp"))); err == nil || time.Since(begin) > 5*time.Second {
				t.Errorf("got the error %v after %v", err, time.Since(begin))
			}
		})
	}
}

// slowServer is a [handler] that accepts all tracks, but does not read the media.
type slowServer struct{ noMedia }

// answer implements [handler].
func (slowServer) answer(r *request, _ *message) {
	r.send(&message{kind: requestOK})
	<-r.context.Done()
}

// receive implements [handler].
func (slowServer) receive(receivingStream, uint64, uint64) error { return nil }

// TestSlowServer stops a publisher that waits because the server does not read the media.
func TestSlowServer(t *testing.T) {
	t.Parallel()
	certificate, key := nettest.Certificate(t)
	ctx := nettest.Context(t)
	o := new(connectionOptions)
	o.read(avutil.NewOptions(options{"listen": "1", "cert_file": certificate, "key_file": key}))
	a, err := parseAddress(fmt.Sprintf("moqt://127.0.0.1:%d", nettest.Port(t, "udp")), o)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if s, err := openSession(&avformat.Access{Context: ctx}, a, o, slowServer{}, "test"); err != nil {
			t.Error(err)
		} else {
			<-s.context.Done()
			s.end()
		}
	}()
	const count, size, longestTime = 40, 1 << 20, 5 * time.Second
	streams, _ := media()
	packets := formattest.Packets(0, count, 40, func(int) ([]byte, bool) {
		return append([]byte("\x00\x00\x00\x01\x65"), bytes.Repeat([]byte{1}, size)...), true
	})
	limit, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	begin := time.Now()
	err = send(limit, a.String(), options{"ca_file": certificate}, streams[:1], packets)
	if passed := time.Since(begin); err == nil || passed > longestTime {
		t.Errorf("got the error %v after %v", err, passed)
	}
	<-done
}

// TestServerOptions examines the options that a server needs.
func TestServerOptions(t *testing.T) {
	for want, private := range map[string]options{
		"cert_file and key_file":           {"listen": "1"},
		"supports only the transport quic": {"listen": "1", "transport": "webtransport"},
	} {
		if _, _, err := receiveAll(t.Context(), "moqt://127.0.0.1:1", private); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got the error %v, want %q", err, want)
		}
	}
}

// BenchmarkSession measures the speed of a full session with large video frames.
func BenchmarkSession(b *testing.B) {
	certificate, key := nettest.Certificate(b)
	const count, size = 300, 100_000
	noise := testmedia.Noise(size)
	for i := range noise {
		noise[i] |= 1
	}
	streams, _ := media()
	packets := formattest.Packets(0, count, 40, func(i int) ([]byte, bool) {
		if i%50 == 0 {
			return append([]byte(parameterSets+"\x00\x00\x00\x01\x65"), noise...), true
		}
		return append([]byte("\x00\x00\x00\x01\x41"), noise...), false
	})
	for _, mapping := range []string{"group", "frame"} {
		b.Run(mapping, func(b *testing.B) {
			b.SetBytes(count * size)
			b.ReportAllocs()
			for b.Loop() {
				ctx, address := nettest.Context(b), fmt.Sprintf("moqt://127.0.0.1:%d", nettest.Port(b, "udp"))
				sent := make(chan error, 1)
				go func() {
					sent <- send(ctx, address, options{"ca_file": certificate, "mapping": mapping}, streams[:1], packets)
				}()
				_, got, err := receiveAll(ctx, address, options{"listen": "1", "cert_file": certificate, "key_file": key})
				if sendErr := <-sent; err != nil || sendErr != nil || len(got) != count {
					b.Fatalf("got %d packets, %v and %v", len(got), err, sendErr)
				}
				for _, p := range got {
					p.Release()
				}
			}
		})
	}
}
