// Tests of the RTMP protocol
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

package rtmp

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/amf"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

type settings = map[string]string

// film makes an FLV file with metadata, audio and video.
func film() []byte {
	var b amf.Buffer
	b.String(metadata)
	b.MixedArray(2)
	for _, name := range []string{"videocodecid", "audiocodecid"} {
		b.Key(name)
		b.Number(7)
	}
	b.End()
	file := appendTag([]byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"), kindNotify, 0, b)
	noise := testmedia.Noise(100_000)
	for i, size := range []int{1, 127, 128, 129, 5000, 100_000, 128, 128, 128, 20} {
		time := uint32(i) * 23
		if i > 4 {
			time += longTime - 100 // These times need more bytes in the header of a chunk.
		}
		file = appendTag(file, kindVideo, time, noise[:size])
		file = appendTag(file, kindAudio, time+5, noise[size/2:size])
	}
	return file
}

// receiveAll opens an address for input and reads all of it.
//
// Parameters:
//   - t: the current test.
//   - address: the address.
//   - o: the options.
func receiveAll(t *testing.T, address string, o settings) ([]byte, error) {
	r, err := nettest.Open(nettest.Context(t), address, avformat.ForReading, o)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// sendAll opens an address for output and writes data in small parts.
//
// Parameters:
//   - t: the current test.
//   - address: the address.
//   - o: the options.
//   - data: the data.
func sendAll(t *testing.T, address string, o settings, data []byte) error {
	w, err := nettest.Open(nettest.Context(t), address, avformat.ForWriting, o)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(data, 1000) {
		if _, err := w.Write(part); err != nil {
			w.Close()
			return err
		}
	}
	return w.Close()
}

// relay accepts connections of an other protocol, and connects them to an RTMP server.
//
// Parameters:
//   - t: the current test.
//   - target: the host and the port of the server.
//   - open: makes the connection without the other protocol. It can be nil.
//
// The result is the host and the port of the relay.
func relay(t *testing.T, target string, open func(net.Conn) (io.ReadWriter, error)) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				// This waits until the server is ready.
				server, err := nettest.Open(nettest.Context(t), "tcp://"+target, avformat.ForReading|avformat.ForWriting, nil)
				if err != nil {
					t.Errorf("the relay: %v", err)
					return
				}
				defer server.Close()
				outer := io.ReadWriter(client)
				if open != nil {
					if outer, err = open(client); err == nil {
						_, err = greetServer(server, false)
					}
					if err != nil {
						t.Errorf("the relay: %v", err)
						return
					}
				}
				go func() {
					io.Copy(server, outer)
					closeWrite(server)
				}()
				io.Copy(outer, server)
			}()
		}
	}()
	return listener.Addr().String()
}

// plain is a connection that a test uses as a resource.
type plain struct {
	net.Conn
	avformat.NotSeekable
}

// resource makes a resource from a connection.
//
// Parameters:
//   - conn: the connection.
func resource(conn net.Conn) avformat.Resource { return plain{Conn: conn} }

// acceptCrypt does the handshake of a server for RTMPE.
//
// Parameters:
//   - conn: the connection.
//   - version: the type of encryption for the signatures.
//   - scheme: the place of the digest and the key in the answer.
func acceptCrypt(conn net.Conn, version byte, scheme int) (io.ReadWriter, error) {
	greeting := make([]byte, 1+handshakeSize)
	if _, err := io.ReadFull(conn, greeting); err != nil {
		return nil, err
	}
	client := greeting[1:]
	sum, clientScheme, err := findDigest(client, playerText)
	if err != nil {
		return nil, err
	}
	if greeting[0] != versionCrypt || clientScheme != encryptedScheme {
		return nil, fmt.Errorf("the client uses version %d and scheme %d", greeting[0], clientScheme)
	}
	c := &crypt{Resource: resource(conn)}
	if err := c.makeKeys(); err != nil {
		return nil, err
	}
	if err := c.agree(client[keyPlace(client, encryptedScheme):][:keySize]); err != nil {
		return nil, err
	}
	answer := make([]byte, 1+2*handshakeSize)
	rand.Read(answer)
	answer[0] = version
	own, echo := answer[1:][:handshakeSize], answer[1+handshakeSize:]
	copy(own[4:], []byte{4, 5, 0, 1})
	copy(own[keyPlace(own, scheme):], c.public)
	position, ownSum := digestIn(own, scheme, serverText)
	copy(own[position:], ownSum)
	copy(echo[handshakeSize-digestSize:], sign(echo, serverKey, sum, version))
	if _, err := conn.Write(answer); err != nil {
		return nil, err
	}
	reply := make([]byte, handshakeSize)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return nil, err
	}
	// A client that publishes sends the message of the server back without a signature.
	if !bytes.Equal(reply, own) && !bytes.Equal(reply[handshakeSize-digestSize:], sign(reply, playerKey, ownSum, version)) {
		return nil, errors.New("the signature of the client is not correct")
	}
	c.start()
	return c, nil
}

// relayTunnel accepts RTMPT connections, and connects them to an RTMP server.
//
// Parameters:
//   - t: the current test.
//   - target: the host and the port of the server.
//
// The result is the host and the port of the relay.
func relayTunnel(t *testing.T, target string) string {
	type client struct {
		net.Conn
		mutex   sync.Mutex
		pending []byte // The data for the client.
		number  int
	}
	var clients sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kind := r.Header.Get("Content-Type"); r.Method != "POST" || kind != "application/x-fcs" {
			t.Errorf("got the request %s with the type %q", r.Method, kind)
		}
		if r.URL.Path == "/open/1" {
			conn, err := net.Dial("tcp", target)
			if err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			c := &client{Conn: conn}
			clients.Store(conn.LocalAddr().String(), c)
			fmt.Fprintf(w, "%s\n", conn.LocalAddr())
			go func() {
				buffer := make([]byte, 5000)
				for {
					n, err := conn.Read(buffer)
					c.mutex.Lock()
					c.pending = append(c.pending, buffer[:n]...)
					c.mutex.Unlock()
					if err != nil {
						return
					}
				}
			}()
			return
		}
		part := strings.Split(r.URL.Path, "/")
		found, ok := clients.Load(part[2])
		if !ok {
			t.Errorf("got a request for the unknown connection %q", part[2])
			return
		}
		c := found.(*client)
		if part[3] != fmt.Sprint(c.number) {
			t.Errorf("got the request %s, want the number %d", part[3], c.number)
		}
		c.number++
		switch part[1] {
		case "send":
			io.Copy(c, r.Body)
		case "close":
			c.Conn.(*net.TCPConn).CloseWrite()
		}
		c.mutex.Lock()
		defer c.mutex.Unlock()
		w.Write(append([]byte{1}, c.pending...))
		c.pending = nil
	}))
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

// relays has the relays for the protocols that need one.
var relays = map[string]func(t *testing.T, target string) string{
	"rtmp": func(_ *testing.T, target string) string { return target },
	"rtmps": func(t *testing.T, target string) string {
		certificate, key := nettest.Certificate(t)
		tls := "tls://" + fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp"))
		go func() {
			a := avformat.Access{
				Direction: avformat.ForReading | avformat.ForWriting, Context: nettest.Context(t),
				Options: settings{"listen": "1", "cert_file": certificate, "key_file": key},
			}
			outer, err := a.Open(tls)
			if err != nil {
				t.Errorf("the relay: %v", err)
				return
			}
			defer outer.Close()
			inner, err := nettest.Open(a.Context, "tcp://"+target, a.Direction, nil)
			if err != nil {
				t.Errorf("the relay: %v", err)
				return
			}
			go func() {
				io.Copy(inner, outer)
				closeWrite(inner)
			}()
			io.Copy(outer, inner)
		}()
		return strings.TrimPrefix(tls, "tls://")
	},
	"rtmpe": func(t *testing.T, target string) string {
		return relay(t, target, func(c net.Conn) (io.ReadWriter, error) { return acceptCrypt(c, versionXTEA, plainScheme) })
	},
	"rtmpt": relayTunnel,
	"rtmpte": func(t *testing.T, target string) string {
		return relayTunnel(t, relay(t, target, func(c net.Conn) (io.ReadWriter, error) {
			return acceptCrypt(c, versionBlowfish, encryptedScheme)
		}))
	},
}

// TestStreams sends a file through each type of connection, in the two directions.
func TestStreams(t *testing.T) {
	want := film()
	for scheme, through := range relays {
		for _, publishes := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s publishes=%v", scheme, publishes), func(t *testing.T) {
				t.Parallel()
				host := fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp"))
				server, client := "rtmp://"+host+"/app/name", scheme+"://"+through(t, host)+"/app/name"
				listen, options := settings{"listen": "1"}, settings{"tls_verify": "0", "tcp_nodelay": "1"}
				sender, receiver, senderOptions, receiverOptions := client, server, options, listen
				if !publishes {
					sender, receiver, senderOptions, receiverOptions = server, client, listen, options
				}
				sent := make(chan error, 1)
				go func() { sent <- sendAll(t, sender, senderOptions, want) }()
				got, err := receiveAll(t, receiver, receiverOptions)
				if err != nil {
					t.Error(err)
				}
				if err := <-sent; err != nil {
					t.Error(err)
				}
				// The flags in the header can be different, because the server does not know them.
				if len(got) < fileHeaderSize || !bytes.Equal(got[fileHeaderSize:], want[fileHeaderSize:]) {
					t.Errorf("got %d bytes, which are different from the %d bytes that the test sent", len(got), len(want))
				}
			})
		}
	}
}

// TestSignatures compares the encryption of the signatures with the results of FFmpeg.
func TestSignatures(t *testing.T) {
	for version, want := range map[byte]string{
		versionXTEA:     "8cee4fc20abfaa76989e01816d200a663efe33f594a3391c614413117fd61cdc",
		versionBlowfish: "2514a11fd17dcc5e13ba585f58ceedcd7ac740588f3710e64c244edbce3ccf93",
	} {
		signature, key := make([]byte, digestSize), make([]byte, digestSize)
		for i := range signature {
			signature[i], key[i] = byte(i*7+1), byte(i*9+4)
		}
		encryptSignature(signature, key, version)
		if got := hex.EncodeToString(signature); got != want {
			t.Errorf("version %d: got %s, want %s", version, got, want)
		}
	}
}

// TestSplitPath checks how the path of an address gives the application and the stream.
func TestSplitPath(t *testing.T) {
	for _, test := range []struct{ path, given, app, stream string }{
		{"/app/name", "", "app", "name"},
		{"/app/instance/name.flv", "", "app/instance", "name"},
		{"/app/instance/directory/name.mp4", "", "app/instance", "mp4:directory/name.mp4"},
		{"/app/mp4:directory/name.mp4", "", "app", "mp4:directory/name.mp4"},
		{"/app", "", "app", ""},
		{"/name?key=1", "app", "app", "name?key=1"},
		{"/a/b", "app", "app", "b"},
		{"/ondemand/a/b/c.f4v", "", "ondemand", "mp4:a/b/c.f4v"},
		{"/app?slist=name&x=1", "", "app?slist=name&x=1", "name"},
		{"", "", "", ""},
	} {
		if app, stream := splitPath(test.path, test.given); app != test.app || stream != test.stream {
			t.Errorf("%q: got %q and %q, want %q and %q", test.path, app, stream, test.app, test.stream)
		}
	}
}

// serveScript starts a server for one connection after the other.
//
// Parameters:
//   - t: the current test.
//   - answer: does something for each message. The value c is nil if the message is not a command. If the result is an error,
//     the connection ends.
//
// The result is the host and the port.
func serveScript(t *testing.T, answer func(s *session, m *message, c *command) error) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s := &session{access: &avformat.Access{Warn: func(string) {}}, in: newChunkReader(conn), out: newChunkWriter(conn)}
			s.window, s.listen, s.app = 1000, true, "app"
			err = greetClient(conn, func(message string) { t.Error(message) })
			for err == nil {
				var m *message
				if m, err = s.in.read(); err == nil {
					var c *command
					if m.kind == kindCommand {
						c = parseCommand(m)
					}
					err = answer(s, m, c)
				}
			}
			conn.Close()
		}
	}()
	return listener.Addr().String()
}

// reject answers a command with an error.
//
// Parameters:
//   - s: the connection.
//   - c: the command.
//   - reason: the reason.
func reject(s *session, c *command, reason string) error {
	var b amf.Buffer
	b.Values("_error", c.number, nil)
	addStatus(&b, "NetConnection.Connect.Rejected", reason, "")
	return s.respond(0, b)
}

// TestLogin sends the name and the password with the two methods. If FFmpeg is available, it does the same.
func TestLogin(t *testing.T) {
	port := func(t *testing.T, address string) error { return sendAll(t, address, nil, film()) }
	reference := func(t *testing.T, address string) error {
		args := []string{"-f", "lavfi", "-i", "sine=d=0.1", "-c:a", "pcm_s16le", "-f", "flv", address}
		return reftest.Command(t, args...).Run()
	}
	for client, send := range map[string]func(*testing.T, string) error{"port": port, "FFmpeg": reference} {
		for method, login := range map[string]func(given map[string]string) string{
			"adobe": func(given map[string]string) string { return adobeLogin(given, "secret", given["random"]) },
			"llnw": func(given map[string]string) string {
				return limelightLogin(given, "secret", "app", given["random"])
			},
		} {
			t.Run(client+" "+method, func(t *testing.T) {
				t.Parallel()
				attempts, accepted := 0, make(chan bool, 1)
				host := serveScript(t, func(s *session, m *message, c *command) error {
					if c == nil || c.name != "connect" {
						s.plays = true
						return s.handle(m)
					}
					attempts++
					app := c.status("app")
					given := map[string]string{"user": "name", "salt": "abc", "challenge": "def", "opaque": "ghi", "nonce": "jkl"}
					for _, name := range []string{"challenge=", "&cnonce="} {
						if _, random, found := strings.Cut(app, name); found {
							given["random"], _, _ = strings.Cut(random, "&")
						}
					}
					switch attempts {
					case 1:
						return reject(s, c, "[ AccessManager.Reject ] : [ code=403 need auth; authmod="+method+" ] : ")
					case 2:
						if want := "app?authmod=" + method + "&user=name"; app != want {
							t.Errorf("got the application %q, want %q", app, want)
						}
						return reject(s, c, "[ AccessManager.Reject ] : [ authmod="+method+
							" ] : ?reason=needauth&user=name&salt=abc&challenge=def&opaque=ghi&nonce=jkl")
					}
					if want := "app" + login(given); app != want {
						t.Errorf("got the application %q, want %q", app, want)
					}
					accepted <- true
					return s.handle(m)
				})
				if err := send(t, "rtmp://name:secret@"+host+"/app/name"); err != nil {
					t.Error(err)
				}
				select {
				case <-accepted:
				default:
					t.Error("the client did not log in")
				}
			})
		}
	}
}

// TestLoginErrors checks the errors of a server that does not accept the client.
func TestLoginErrors(t *testing.T) {
	for reason, want := range map[string]string{
		"no space":                                      "no space",
		"[ authmod=other ]":                             "unknown login method",
		"[ authmod=adobe ] : ?reason=authfailed":        "did not accept",
		"[ authmod=adobe ] : nothing":                   "no parameters",
		"[ authmod=llnw ] : ?reason=needauth&user=name": "no nonce",
	} {
		host := serveScript(t, func(s *session, _ *message, c *command) error { return reject(s, c, reason) })
		a := avformat.Access{Direction: avformat.ForWriting, Context: nettest.Context(t)}
		if _, err := a.Open("rtmp://name:secret@" + host + "/app/name"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got the error %v, want %q", reason, err, want)
		}
	}
}

// TestPlayback plays a stream from a server that uses the messages which this program does not send as a server.
func TestPlayback(t *testing.T) {
	const duration, beforeSeek, afterSeek = 12.5, uint32(100), uint32(5000)
	playerFile := []byte("FWS the data of the player")
	answers := make(chan string, 20) // The answers of the client.
	host := serveScript(t, func(s *session, m *message, c *command) error {
		sound := func(time uint32) error {
			return s.send(&message{channel: channelAudio, kind: kindAudio, time: time, stream: 1, data: testmedia.Noise(700)})
		}
		status := func(code string) error { return s.announce(&command{stream: 1}, code, "", "") }
		if m.kind == kindUserControl {
			answers <- fmt.Sprintf("control %x", m.data[:min(len(m.data), 12)])
		}
		if m.kind == kindBytesRead {
			answers <- "report"
		}
		if c == nil {
			return nil
		}
		switch c.name {
		case "getStreamLength":
			return s.returnValues(c, duration)
		case "FCSubscribe":
			answers <- c.text(1)
			return reject(s, c, "not known")
		case "play":
			tags := appendTag(nil, kindAudio, 7, []byte{1, 2, 3})
			tags = appendTag(tags, kindAudio, 9, []byte{4})
			return errors.Join(
				status("NetStream.Play.Start"),
				s.sendNumbers(kindUserControl, 0, controlPing, uint32(0xABCDEF)),
				s.sendNumbers(kindUserControl, 0, controlVerify),
				sound(beforeSeek),
				s.send(&message{channel: channelAudio, kind: kindTags, time: 200, stream: 1, data: tags}),
			)
		case "seek":
			answers <- fmt.Sprint("seek ", c.arguments[1])
			return errors.Join(sound(beforeSeek+1), status("NetStream.Seek.Notify"), sound(afterSeek), status("NetStream.Play.Stop"))
		}
		return s.handle(m)
	})

	verify := filepath.Join(t.TempDir(), "player.swf")
	if err := os.WriteFile(verify, playerFile, 0o600); err != nil {
		t.Fatal(err)
	}
	a := avformat.Access{Context: nettest.Context(t), Options: settings{"rtmp_subscribe": "other", "rtmp_swfverify": verify}}
	r, err := a.Open("rtmp://" + host + "/app/name")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	noise := testmedia.Noise(700)
	var b amf.Buffer
	b.String(metadata)
	b.MixedArray(1)
	b.Key("duration")
	b.Number(duration)
	b.End()
	want := appendTag([]byte("FLV\x01\x04\x00\x00\x00\x09\x00\x00\x00\x00"), kindNotify, 0, b)
	want = appendTag(want, kindAudio, beforeSeek, noise)
	want = appendTag(want, kindAudio, 200, []byte{1, 2, 3})
	want = appendTag(want, kindAudio, 202, []byte{4})
	got := make([]byte, len(want))
	if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, want) {
		t.Errorf("before the seek operation: got the error %v and % x\nwant % x", err, got, want)
	}
	if err := r.(avformat.TimeSeeker).SeekToTime(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, appendTag(nil, kindAudio, afterSeek, noise)) {
		t.Errorf("after the seek operation: got the error %v and % x", err, got)
	}
	size, hasReport := len(playerFile), false
	for _, want := range []string{
		"other", "control 00030000000100000bb8", "control 000700abcdef",
		fmt.Sprintf("control 001b0101%08x%08x", size, size), "seek 5000",
	} {
		got := <-answers
		for ; got == "report"; got = <-answers {
			hasReport = true // It can come at any time.
		}
		if got != want {
			t.Errorf("got the answer %q, want %q", got, want)
		}
	}
	if !hasReport {
		t.Error("the client did not report how many bytes it received")
	}
}

// TestCommandsAfterEnd closes a player after the end of the stream. The other program sends one more command after this, and must not get an error.
func TestCommandsAfterEnd(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := make(chan error, 1)
	go func() {
		peer, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer peer.Close()
		if _, err = io.Copy(io.Discard, peer); err == nil { // The player ended its output.
			for range 3 {
				time.Sleep(20 * time.Millisecond)
				if _, err = peer.Write([]byte("command")); err != nil {
					break
				}
			}
		}
		result <- err
	}()
	conn, err := nettest.Open(nettest.Context(t), "tcp://"+listener.Addr().String(), avformat.ForReading, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &player{session: &session{conn: conn, state: stateStopped, plays: true, calls: map[float64]string{}, out: newChunkWriter(conn)}}
	if err := p.Close(); err != nil {
		t.Error(err)
	}
	if err := <-result; err != nil {
		t.Error(err)
	}
}

// TestDamagedMessages checks that incorrect messages give errors, and that the program does not stop.
func TestDamagedMessages(t *testing.T) {
	var full bytes.Buffer
	w := newChunkWriter(&full)
	w.write(&message{channel: channelAudio, kind: kindAudio, data: make([]byte, 300)})
	for name, data := range map[string][]byte{
		"end in the header":  full.Bytes()[:5],
		"end in the message": full.Bytes()[:200],
		"other size":         append(bytes.Clone(full.Bytes()[:12+128]), full.Bytes()[:12+128]...)[:12+128+6],
		"new size":           append(bytes.Clone(full.Bytes()[:12+128]), 0x44, 0, 0, 0, 0, 0, 9, 8, 1, 2, 3),
	} {
		if m, err := newChunkReader(bytes.NewReader(data)).read(); err == nil || err == io.EOF {
			t.Errorf("%s: got the message %v and the error %v", name, m, err)
		}
	}
	for _, m := range []*message{
		{kind: kindChunkSize, data: []byte{0}}, {kind: kindChunkSize, data: make([]byte, 4)}, {kind: kindUserControl},
		{kind: kindUserControl, data: []byte{0, 6}},
	} {
		s := &session{in: newChunkReader(&full), access: &avformat.Access{}}
		if err := s.handle(m); err == nil {
			t.Errorf("the message %v gave no error", m)
		}
	}
}

// TestTunnelAgainstFFmpeg receives a stream from the C program through the relay for RTMPT. Thus the test shows that the
// relay, which also tests the port, follows the protocol.
func TestTunnelAgainstFFmpeg(t *testing.T) {
	host := fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp"))
	args := []string{"-re", "-f", "lavfi", "-i", "sine=d=1", "-c:a", "pcm_s16le", "-f", "flv", "rtmpt://" + relayTunnel(t, host) + "/app/name"}
	command := reftest.Command(t, args...)
	sent := make(chan error, 1)
	go func() {
		for {
			// The relay is ready before the server.
			c := exec.Command(command.Path, command.Args[1:]...)
			err := c.Run()
			if err == nil || t.Context().Err() != nil {
				sent <- err
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	got, err := receiveAll(t, "rtmp://"+host+"/app/name", settings{"listen": "1"})
	if err != nil {
		t.Error(err)
	}
	if err := <-sent; err != nil {
		t.Error(err)
	}
	if len(got) < 80_000 {
		t.Errorf("got only %d bytes", len(got))
	}
}

// BenchmarkMessages measures the speed of the two directions of the messages.
func BenchmarkMessages(b *testing.B) {
	var stream bytes.Buffer
	w := newChunkWriter(&stream)
	data := testmedia.Noise(50_000)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for i := range b.N {
		stream.Reset()
		w.forget(channelVideo)
		if err := w.write(&message{channel: channelVideo, kind: kindVideo, time: uint32(i), data: data}); err != nil {
			b.Fatal(err)
		}
		if m, err := newChunkReader(&stream).read(); err != nil || len(m.data) != len(data) {
			b.Fatal(err)
		}
	}
}
