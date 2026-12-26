// Tests for WebRTC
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

package webrtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// peer is one connection of the server.
type peer struct {
	*client
	guard   sync.Mutex
	ciphers map[uint32]*rtp.Cipher
}

// send encrypts and sends a packet.
//
// Parameters:
//   - packet: the packet.
//   - source: the number of its sender.
func (p *peer) send(packet []byte, source uint32) {
	p.guard.Lock()
	defer p.guard.Unlock()
	cipher := p.ciphers[source]
	if cipher == nil {
		cipher, _ = rtp.NewCipher(network.MediaKeySuite, p.key)
		p.ciphers[source] = cipher
	}
	if encrypted, err := cipher.Encrypt(packet); err == nil {
		p.link.send(encrypted)
	}
}

// server sends the streams from one client for WHIP to one client for WHEP.
type server struct {
	*httptest.Server
	tb          testing.TB
	lost        int64  // The network loses one packet of this number of packets. If it is zero, the network is good.
	token       string // The password, or empty.
	fingerprint string // It replaces the fingerprint of the server if it is not empty.
	silent      bool   // The address in the answer does not answer.
	noRepeats   bool   // The server does not support a payload type for repeated packets.

	guard     sync.Mutex
	publisher *peer
	viewer    *peer
	ready     chan struct{} // The server closes it when the viewer is connected.
	deleted   []string
}

// newServer starts a server.
//
// Parameters:
//   - tb: the current test.
//   - s: the behavior of the server.
func newServer(tb testing.TB, s *server) *server {
	tb.Helper()
	s.tb, s.ready = tb, make(chan struct{})
	s.Server = httptest.NewServer(s)
	tb.Cleanup(func() {
		s.Close()
		s.guard.Lock()
		defer s.guard.Unlock()
		for _, p := range []*peer{s.publisher, s.viewer} {
			if p != nil {
				p.link.close()
			}
		}
	})
	return s
}

// ServeHTTP implements [http.Handler].
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
		http.Error(w, "password", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodDelete {
		s.guard.Lock()
		s.deleted = append(s.deleted, r.URL.Path)
		s.guard.Unlock()
		return
	}
	body, _ := io.ReadAll(r.Body)
	text, err := s.accept(string(body), r.URL.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Location", "/session"+r.URL.Path)
	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusCreated)
	io.WriteString(w, text)
}

// accept starts the connection to a client. The result is the answer.
//
// Parameters:
//   - text: the description from the client.
//   - path: "/whip" or "/whep".
func (s *server) accept(text, path string) (string, error) {
	// A client gives no address. The server learns it from the first check. This address has no function.
	offered, err := parseAnswer(text + "a=candidate:1 1 udp 1 127.0.0.1 9 typ host\r\n")
	if err != nil {
		return "", err
	}
	role := "active"
	if offered.serverStarts {
		role = "passive"
	}
	o := &options{packetSize: 1200, bufferSize: -1, handshakeTime: 10 * time.Second}
	c, err := newClient(o, &avformat.Access{Context: s.tb.Context()}, role)
	if err != nil {
		return "", err
	}
	c.answer = offered
	if c.link, err = openLink(c.access.Context, c.own.credentials, offered, -1); err != nil {
		return "", err
	}
	port := c.link.socket.LocalAddr().(*net.UDPAddr).Port
	if s.lost > 0 {
		port = nettest.Relay(s.tb, port, s.lost)
	}
	if s.silent {
		port = nettest.Port(s.tb, "udp")
	}
	if s.fingerprint != "" {
		c.own.fingerprint = s.fingerprint
	}
	p := &peer{client: c, ciphers: map[uint32]*rtp.Cipher{}}
	go s.run(p, path, role == "passive")

	answer := c.own.header("-", "1", "-", []string{"0", "1"}) + "a=ice-lite\r\n"
	for i, m := range offered.media {
		number := map[string]int{"audio": audioPayload, "video": videoPayload}[m.kind]
		direction := "recvonly"
		if path == "/whep" {
			number, direction = map[string]int{"audio": 111, "video": 96}[m.kind], "sendonly"
		}
		repeats, supported := m.repeater(number)
		answer += c.own.media(m.kind, fmt.Sprint(i), direction, number)
		if supported && !s.noRepeats {
			answer = strings.Replace(answer, fmt.Sprintf("SAVPF %d\r\n", number), fmt.Sprintf("SAVPF %d %d\r\n", number, repeats), 1)
			answer += fmt.Sprintf("a=rtpmap:%d rtx/90000\r\na=fmtp:%[1]d apt=%d\r\n", repeats, number)
		}
		for _, line := range m.lines {
			if strings.HasPrefix(line, fmt.Sprintf("rtpmap:%d ", number)) || strings.HasPrefix(line, fmt.Sprintf("fmtp:%d ", number)) {
				answer += "a=" + line + "\r\n"
			}
		}
		// The program must use the second address, because nothing waits at the first one.
		answer += fmt.Sprintf("a=candidate:1 1 tcp 9 127.0.0.1 9 typ host\r\na=candidate:1 1 UDP 8 127.0.0.1 %d typ host\r\n"+
			"a=candidate:1 1 udp 7 127.0.0.1 %d typ srflx\r\n", nettest.Port(s.tb, "udp"), port)
	}
	return answer, nil
}

// run completes the connection to a client, and forwards its packets.
//
// Parameters:
//   - p: the client.
//   - path: refer to [server.accept].
//   - clientStarts: true if the client starts the handshake.
func (s *server) run(p *peer, path string, clientStarts bool) {
	p.answer.serverStarts = clientStarts
	link := p.link
	ctx, cancel := context.WithTimeout(p.access.Context, 10*time.Second)
	defer cancel()
	if link.findTarget(ctx) != nil {
		return
	}
	certificate := p.tlsConfig()
	key, other, err := link.encrypt(ctx, certificate, clientStarts, 1200)
	if err != nil {
		return
	}
	p.key = key
	p.decoder, _ = newDecoder(other)
	s.guard.Lock()
	if path == "/whip" {
		s.publisher = p
	} else {
		s.viewer = p
		close(s.ready)
	}
	s.guard.Unlock()
	for {
		var packet []byte
		select {
		case packet = <-link.media:
		case <-link.context.Done():
			return
		}
		packet, source, err := p.decoder.decrypt(packet)
		if err != nil {
			s.tb.Errorf("the server cannot decrypt a packet: %v", err)
			return
		}
		s.guard.Lock()
		to := s.viewer
		if p == s.viewer {
			to = s.publisher
		}
		s.guard.Unlock()
		if to == nil || p == s.viewer && !rtp.IsReport(packet) {
			continue
		}
		if !rtp.IsReport(packet) {
			numbers := map[byte]byte{audioPayload: 111, videoPayload: 96, repeatPayload: 97}
			packet[1] = packet[1]&0x80 | numbers[packet[1]&0x7F]
		}
		to.send(packet, source)
	}
}

const (
	frameCount  = 100
	audioFrames = 200
	videoRate   = 90000
	audioRate   = 48000
)

// session returns an H.264 stream and an Opus stream of 4 seconds. The key frames have no parameter sets.
func session() ([]*avformat.Stream, []avcodec.Packet) {
	noise := testmedia.Noise(200_000)
	for i := range noise {
		noise[i] |= 1 // Without zeros, the data has no start codes.
	}
	video := formattest.Packets(0, frameCount, videoRate/25, func(i int) ([]byte, bool) {
		isKey := i%25 == 0
		header := byte(0x41)
		if isKey {
			header = 0x65
		}
		return append([]byte{0, 0, 0, 1, header}, noise[i*100:][:100+i*50]...), isKey
	})
	audio := formattest.Packets(1, audioFrames, audioRate/50, func(i int) ([]byte, bool) {
		return append([]byte{0xFC}, noise[i*7:][:60+i]...), true // One stereo frame of 20 ms.
	})
	packets := slices.Concat(video, audio)
	slices.SortStableFunc(packets, func(a, b avcodec.Packet) int {
		return int(a.PTS*audioRate/int64([]int{videoRate, audioRate}[a.Stream]) - b.PTS*audioRate/int64([]int{videoRate, audioRate}[b.Stream]))
	})
	return []*avformat.Stream{
		{Parameters: avcodec.Parameters{ID: avcodec.H264, Type: avcodec.Video, Width: 64, Height: 48,
			Extradata: []byte{0, 0, 0, 1, 0x67, 0x42, 0xC0, 0x1E, 0xD9, 0, 0, 0, 1, 0x68, 0xCE, 0x3C, 0x80}},
			TimeBase: avutil.Rational{Num: 1, Den: videoRate}},
		{Parameters: avcodec.Parameters{ID: avcodec.Opus, Type: avcodec.Audio, SampleRate: audioRate, Layout: avutil.DefaultLayout(2)},
			TimeBase: avutil.Rational{Num: 1, Den: audioRate}},
	}, packets
}

// openOutput starts to send the streams of [session].
//
// Parameters:
//   - ctx: the context that stops the operations.
//   - address: the address of the server.
//   - options: the options of the muxer.
func openOutput(ctx context.Context, address string, options map[string]string) (*avformat.Output, error) {
	format, err := avformat.MuxerByName("whip")
	if err != nil {
		return nil, err
	}
	out := avformat.NewOutput(nil, format)
	out.Address, out.Access.Context, out.InOrder = address, ctx, true
	streams, _ := session()
	for _, s := range streams {
		out.AddStream(s.Parameters, s.TimeBase)
	}
	return out, out.WriteHeader(options)
}

// units returns the NAL units of a packet as one text for each unit.
func units(data []byte) (list []string) {
	for unit := range nal.Units(data) {
		list = append(list, string(unit))
	}
	return list
}

// TestSession sends streams with WHIP to a server, and receives them from there with WHEP.
func TestSession(t *testing.T) {
	for name, test := range map[string]struct {
		server  *server
		options map[string]string
	}{
		"plain":           {server: &server{}},
		"active":          {server: &server{}, options: map[string]string{"whip_flags": "dtls_active"}},
		"password":        {server: &server{token: "secret"}},
		"bad network":     {server: &server{lost: 20}},
		"without repeats": {server: &server{lost: 20, noRepeats: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, ctx := newServer(t, test.server), nettest.Context(t)
			options := map[string]string{"handshake_timeout": "15000"}
			if s.token != "" {
				options["authorization"] = s.token
			}
			// The test is faster than the time in the stream. Thus the audio must not wait long for its lost packets.
			reading := map[string]string{"fflags": "noparse", "max_delay": "300000"}
			for name, value := range options {
				reading[name] = value
			}
			for name, value := range test.options {
				options[name] = value
			}
			out, err := openOutput(ctx, s.URL+"/whip", options)
			if err != nil {
				t.Fatal(err)
			}
			sent := make(chan error, 1)
			go func() {
				select {
				case <-s.ready:
				case <-ctx.Done():
				}
				_, packets := session()
				for i := range packets {
					if err := out.WritePacket(&packets[i]); err != nil {
						sent <- err
						return
					}
					time.Sleep(3 * time.Millisecond)
				}
				time.Sleep(700 * time.Millisecond) // The receiver can ask for the last packets again.
				sent <- out.Close()
			}()
			in, err := avformat.OpenInput(strings.Replace(s.URL, "http", "whep", 1)+"/whep",
				avformat.InputOptions{Context: ctx, Private: reading, HeaderOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			checkPackets(t, in, s.lost > 0)
			if err := in.Close(); err != nil {
				t.Error(err)
			}
			if err := <-sent; err != nil {
				t.Error(err)
			}
			s.guard.Lock()
			defer s.guard.Unlock()
			slices.Sort(s.deleted)
			if want := []string{"/session/whep", "/session/whip"}; !slices.Equal(s.deleted, want) {
				t.Errorf("the client released the sessions %q, want %q", s.deleted, want)
			}
		})
	}
}

// checkPackets compares the packets of an input with the packets of [session].
//
// Parameters:
//   - tb: the current test.
//   - in: the input.
//   - lossy: true if the network loses packets. WebRTC does not repeat the audio packets.
func checkPackets(tb testing.TB, in *avformat.Input, lossy bool) {
	tb.Helper()
	streams, packets := session()
	count := frameCount
	if lossy {
		count -= 20 // The receiver asks for missing packets only when other packets arrive. Thus the last frames can be incomplete.
	}
	sets := units(streams[0].Extradata)
	video, audio := 0, 0
	var frame []byte // Without a parser, each packet of a large frame is separate.
	for time := int64(0); video < count; {
		p := formattest.Next(tb, in)
		if p.Stream != 0 {
			audio++
			continue
		}
		if len(frame) > 0 && p.PTS != avutil.NoTimestamp && p.PTS != time {
			tb.Fatalf("video frame %d: got %d units with %d bytes that are not correct", video, len(units(frame)), len(frame))
		}
		if len(frame) == 0 {
			time = p.PTS
		}
		frame = append(frame, p.Data...)
		p.Release()
		at := slices.IndexFunc(packets, func(p avcodec.Packet) bool { return p.Stream == 0 && p.PTS == int64(video*videoRate/25) })
		want := units(packets[at].Data)
		if video%25 == 0 {
			want = append(slices.Clone(sets), want...)
		}
		if slices.Equal(units(frame), want) {
			frame = frame[:0]
			video++
		}
	}
	const mostWaiting = 5 // The last audio packets can be behind the last video frame.
	if least := audioFrames - mostWaiting; audio < least && !lossy || audio < least/3 {
		tb.Errorf("got %d audio packets of %d", audio, audioFrames)
	}
}

// TestErrors examines sessions that cannot start.
func TestErrors(t *testing.T) {
	for name, test := range map[string]struct {
		server  *server
		options map[string]string
		want    string
	}{
		"password":    {&server{token: "secret"}, map[string]string{"authorization": "wrong"}, "401"},
		"fingerprint": {&server{fingerprint: "00:11"}, nil, "fingerprint"},
		"silence":     {&server{silent: true}, map[string]string{"handshake_timeout": "200"}, "no address of the server answers"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, ctx := newServer(t, test.server), nettest.Context(t)
			if _, err := openOutput(ctx, s.URL+"/whip", test.options); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("the muxer gives the error %v, want %q", err, test.want)
			}
			format, _ := avformat.DemuxerByName("whep")
			_, err := avformat.OpenInput(s.URL+"/whep", avformat.InputOptions{Context: ctx, Private: test.options, Format: format})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("the demuxer gives the error %v, want %q", err, test.want)
			}
		})
	}
	if _, err := openOutput(t.Context(), "udp://127.0.0.1:9", nil); err == nil || !strings.Contains(err.Error(), "http") {
		t.Errorf("a wrong address gives the error %v", err)
	}
}

// TestFormats checks that the muxer rejects streams that WebRTC does not support.
func TestFormats(t *testing.T) {
	for name, change := range map[string]func(video, audio *avcodec.Parameters){
		"B-frames": func(video, _ *avcodec.Parameters) { video.VideoDelay = 1 },
		"profile":  func(video, _ *avcodec.Parameters) { video.Extradata = nil },
		"channels": func(_, audio *avcodec.Parameters) { audio.Layout = avutil.DefaultLayout(1) },
		"rate":     func(_, audio *avcodec.Parameters) { audio.SampleRate = 44100 },
		"codec":    func(video, _ *avcodec.Parameters) { video.ID = avcodec.VP8 },
	} {
		format, _ := avformat.MuxerByName("whip")
		out := avformat.NewOutput(nil, format)
		out.Address = "http://127.0.0.1:9/"
		streams, _ := session()
		change(&streams[0].Parameters, &streams[1].Parameters)
		for _, s := range streams {
			out.AddStream(s.Parameters, s.TimeBase)
		}
		if err := out.WriteHeader(nil); err == nil || strings.Contains(err.Error(), "connect") {
			t.Errorf("%s: got the error %v", name, err)
		}
	}
}

// TestMessage compares the messages with the examples in RFC 5769.
func TestMessage(t *testing.T) {
	request, _ := hex.DecodeString("000100582112a442b7e7a701bc34d686fa87dfae802200105354554e207465737420636c69656e74002400046e0001ff80290008932ff9b151263b36" +
		"000600096576746a3a68367659202020000800149aeaa70cbfd8cb56781ef2b5b2d3f249c1b571a280280004e57a3bcf")
	const password = "VOkJxbRl1RmTxUk/WvJxBt"
	m, correct := readMessage(request)
	if !isMessage(request) || !correct || m.kind != bindingRequest || m.user != "evtj:h6vY" || !m.isFrom(password) || m.isFrom("wrong") {
		t.Errorf("the request gives the wrong message %+v", m)
	}
	number := transaction(request[8:20])
	got := maskedAddress(netip.MustParseAddrPort("192.0.2.1:32853"), number)
	if want, _ := hex.DecodeString("0001a147e112a643"); !bytes.Equal(got, want) {
		t.Errorf("the masked address is %x, want %x", got, want)
	}
	b := finishMessage(appendAttribute(newMessage(bindingRequest, number), userAttribute, []byte("evtj:h6vY")), password)
	if m, correct := readMessage(b); !correct || !m.isFrom(password) || int(binary.BigEndian.Uint16(b[2:])) != len(b)-stunHeader {
		t.Errorf("the program cannot read its own message %x", b)
	}
}

// FuzzPackets reads damaged messages and packets.
func FuzzPackets(f *testing.F) {
	f.Add(finishMessage(newMessage(bindingRequest, transaction{}), "password"))
	f.Add([]byte{0xB1, 97, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 1, 2, 3, 4, 0, 9, 8, 2})
	f.Fuzz(func(_ *testing.T, data []byte) {
		if isMessage(data) {
			if m, correct := readMessage(data); correct {
				m.isFrom("password")
			}
		}
		if len(data) >= packetHeader {
			w := &whep{client: &client{}, senders: map[int]uint32{0: 1}}
			w.restore(&received{data: slices.Clone(data)}, 96)
			new(whip).useFeedback(data)
		}
		parseAnswer("v=0\n" + string(data))
	})
}

// BenchmarkPackets measures the steps for one received packet: the decryption, and the restoration of a repeated packet.
func BenchmarkPackets(b *testing.B) {
	const payloadSize = 1100
	key := strings.Repeat("A", 40)
	packet := append([]byte{0x80, 97, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0, 9}, testmedia.Noise(payloadSize)...)
	for name, repeated := range map[string]bool{"usual": false, "repeated": true} {
		b.Run(name, func(b *testing.B) {
			d, err := newDecoder(key)
			if err != nil {
				b.Fatal(err)
			}
			cipher, _ := rtp.NewCipher(network.MediaKeySuite, key)
			encrypted, _ := cipher.Encrypt(packet)
			w := &whep{client: &client{decoder: d}, owners: map[uint32]int{}, senders: map[int]uint32{0: 1}}
			w.answer = &answer{media: []answerMedia{{kind: "video", numbers: []int{97}}}}
			if repeated {
				w.answer.media[0].numbers = []int{96, 97}
				w.answer.media[0].lines = []string{"rtpmap:97 rtx/90000", "fmtp:97 apt=96"}
			}
			buffer := make([]byte, len(encrypted))
			b.SetBytes(payloadSize)
			b.ReportAllocs()
			for b.Loop() {
				copy(buffer, encrypted)
				if _, found := w.sort(buffer); !found {
					b.Fatal("the program ignores the packet")
				}
			}
		})
	}
}
