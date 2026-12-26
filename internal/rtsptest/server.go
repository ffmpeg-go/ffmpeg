// RTSP server for tests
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

// Package rtsptest contains a small RTSP server. It sends recorded RTP packets to a client.
package rtsptest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
)

// Track is one stream of the server.
type Track struct {
	Rate    int      // The number of time units in one second.
	Packets [][]byte // The RTP packets.
}

// Server is an RTSP server. Change the fields before the first connection.
type Server struct {
	Description string // The session description. The address of track 1 is "streamid=1".
	Tracks      []Track
	User        string // The name and the password with a colon between them, or empty.
	Refused     string // The transports that the server does not accept, such as "udp multicast".
	Silent      bool   // The server does not send with UDP, as if a firewall stops the packets.
	Redirects   int    // The number of connections that get a different address.
	Short       bool   // The server says that a session ends after two seconds without a command.

	listener  net.Listener
	groupPort int        // The first port for multicast.
	lock      sync.Mutex // It protects the next fields.
	commands  []string
	tunnels   map[string]*tunnel
	open      []net.Conn
	work      sync.WaitGroup
}

// recorder is a resource that keeps the RTP packets of a muxer.
type recorder struct {
	avformat.NotSeekable
	packets [][]byte
}

// Read implements [avformat.Resource].
func (*recorder) Read([]byte) (int, error) { return 0, io.EOF }

// MaxPacketSize implements [avformat.PacketResource].
func (*recorder) MaxPacketSize() int { return 1200 }

// Close implements [avformat.Resource].
func (*recorder) Close() error { return nil }

// Write implements [avformat.Resource].
func (r *recorder) Write(p []byte) (int, error) {
	if !rtp.IsReport(p) {
		r.packets = append(r.packets, bytes.Clone(p))
	}
	return len(p), nil
}

// Record makes the tracks and the description from media.
//
// Parameters:
//   - tb: the test.
//   - streams: the streams.
//   - packets: the packets, in the time bases of the streams. The function changes them.
func (s *Server) Record(tb testing.TB, streams []*avformat.Stream, packets []avcodec.Packet) {
	tb.Helper()
	format, err := avformat.MuxerByName("rtp")
	if err != nil {
		tb.Fatal(err)
	}
	var outputs []*avformat.Output
	var recorders []*recorder
	for _, stream := range streams {
		r := new(recorder)
		out := avformat.NewOutput(r, format)
		out.AddStream(stream.Parameters, stream.TimeBase)
		if err := out.WriteHeader(map[string]string{"strict": "experimental"}); err != nil {
			tb.Fatal(err)
		}
		outputs, recorders = append(outputs, out), append(recorders, r)
	}
	if s.Description, err = rtp.DescribeAt(context.Background(), "rtsp://127.0.0.1", "test", outputs); err != nil {
		tb.Fatal(err)
	}
	for i := range packets {
		p := &packets[i]
		out := outputs[p.Stream]
		p.Rescale(streams[p.Stream].TimeBase, out.Streams[0].TimeBase)
		p.Stream = 0
		if err := out.WritePacket(p); err != nil {
			tb.Fatal(err)
		}
	}
	for i, r := range recorders {
		outputs[i].Close()
		s.Tracks = append(s.Tracks, Track{Rate: outputs[i].Streams[0].TimeBase.Den, Packets: r.packets})
	}
}

// tunnel is a connection over HTTP that waits for its second part.
type tunnel struct {
	down net.Conn
	up   chan net.Conn
}

// Start starts a server. The test stops it.
//
// Parameters:
//   - tb: the test.
//   - s: the server.
func Start(tb testing.TB, s *Server) *Server {
	var err error
	if s.listener, err = net.Listen("tcp4", "127.0.0.1:0"); err != nil {
		tb.Fatal(err)
	}
	s.groupPort = nettest.Port(tb, "udp")
	s.tunnels = map[string]*tunnel{}
	s.work.Go(func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			s.lock.Lock()
			s.open = append(s.open, conn)
			s.lock.Unlock()
			s.work.Go(func() {
				defer conn.Close()
				s.serve(conn)
			})
		}
	})
	tb.Cleanup(func() {
		s.listener.Close()
		s.lock.Lock()
		for _, conn := range s.open {
			conn.Close()
		}
		s.lock.Unlock()
		s.work.Wait()
	})
	return s
}

// Address returns the address of the session.
func (s *Server) Address() string { return "rtsp://" + s.listener.Addr().String() + "/live" }

// Commands returns the names of the commands of all clients, with spaces between them.
func (s *Server) Commands() string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return strings.Join(s.commands, " ")
}

// client is the state of one connection.
type client struct {
	*Server
	lock   sync.Mutex // Only one goroutine writes to the connection.
	out    io.Writer
	host   string
	routes []func(packet []byte, report bool) // They send the packets of each track.
	stop   chan struct{}
	send   sync.WaitGroup
}

// serve does the commands of one connection.
//
// Parameters:
//   - conn: the connection.
func (s *Server) serve(conn net.Conn) {
	host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	c := &client{Server: s, out: conn, host: host, routes: make([]func([]byte, bool), len(s.Tracks))}
	defer c.halt()
	var in io.Reader = conn
	for r := bufio.NewReader(in); ; {
		line, header, err := readCommand(r)
		if err != nil {
			return
		}
		words := append(strings.Fields(line), "", "", "")
		s.lock.Lock()
		s.commands = append(s.commands, words[0])
		s.lock.Unlock()
		if strings.HasPrefix(words[2], "HTTP/1.") {
			second, done := s.tunnel(words[0], header, conn, r)
			if done {
				return
			}
			defer second.Close()
			r = bufio.NewReader(base64.NewDecoder(base64.StdEncoding, second))
			continue
		}
		if !c.command(words[0], words[1], header) {
			return
		}
	}
}

// readCommand reads the first line and the headers of a command. It ignores the packets of the client.
//
// Parameters:
//   - r: the connection.
func readCommand(r *bufio.Reader) (string, textproto.MIMEHeader, error) {
	for {
		first, err := r.Peek(4)
		if err != nil {
			return "", nil, err
		}
		if first[0] != '$' {
			break
		}
		r.Discard(4 + int(binary.BigEndian.Uint16(first[2:])))
	}
	t := textproto.NewReader(r)
	line, err := t.ReadLine()
	if err != nil {
		return "", nil, err
	}
	header, err := t.ReadMIMEHeader()
	return line, header, err
}

// tunnel connects the two parts of a connection over HTTP. The result is the second connection. The last result is true if this connection is
// the second one, thus a different goroutine uses it.
//
// Parameters:
//   - method: GET for the first part, and POST for the second part.
//   - header: the headers.
//   - conn: the connection.
//   - r: the reader of the connection.
func (s *Server) tunnel(method string, header textproto.MIMEHeader, conn net.Conn, r *bufio.Reader) (net.Conn, bool) {
	cookie := header.Get("x-sessioncookie")
	if method == "GET" {
		t := &tunnel{conn, make(chan net.Conn)}
		s.lock.Lock()
		s.tunnels[cookie] = t
		s.lock.Unlock()
		io.WriteString(conn, "HTTP/1.0 200 OK\r\nContent-Type: application/x-rtsp-tunnelled\r\n\r\n")
		return <-t.up, false
	}
	s.lock.Lock()
	t := s.tunnels[cookie]
	s.lock.Unlock()
	if t == nil {
		return nil, true
	}
	first, second := net.Pipe()
	t.up <- second
	io.Copy(first, r)
	first.Close()
	return nil, true
}

// realm is the text for the authentication.
const realm = `realm="test", nonce="0123456789abcdef"`

// permitted tells if a command has the correct password.
//
// Parameters:
//   - method: the name of the command.
//   - uri: its address.
//   - header: its headers.
func (s *Server) permitted(method, uri string, header textproto.MIMEHeader) bool {
	hash := func(text string) string { return fmt.Sprintf("%x", md5.Sum([]byte(text))) }
	name, password, _ := strings.Cut(s.User, ":")
	response := hash(hash(name+":test:"+password) + ":0123456789abcdef:" + hash(method+":"+uri))
	return s.User == "" || strings.Contains(header.Get("Authorization"), response)
}

// command does one command. The result is false after the last command.
//
// Parameters:
//   - method: the name of the command.
//   - uri: its address.
//   - header: its headers.
func (c *client) command(method, uri string, header textproto.MIMEHeader) bool {
	reply := func(status, body string, headers ...string) {
		lines := append([]string{"RTSP/1.0 " + status, "CSeq: " + header.Get("CSeq")}, headers...)
		if body != "" {
			lines = append(lines, "Content-Length: "+strconv.Itoa(len(body)))
		}
		c.write([]byte(strings.Join(append(lines, "", ""), "\r\n") + body))
	}
	if !c.permitted(method, uri, header) {
		reply("401 Unauthorized", "", "WWW-Authenticate: Digest "+realm)
		return true
	}
	session := "Session: 12345678"
	if c.Short {
		session += ";timeout=2"
	}
	switch method {
	case "OPTIONS", "GET_PARAMETER":
		reply("200 OK", "", "Public: OPTIONS, DESCRIBE, SETUP, PLAY, PAUSE, TEARDOWN, GET_PARAMETER")
	case "DESCRIBE":
		c.Server.lock.Lock()
		redirect := c.Redirects > 0
		c.Redirects--
		c.Server.lock.Unlock()
		if redirect {
			reply("302 Moved", "", "Location: "+uri+"/next")
			return true
		}
		reply("200 OK", c.Description, "Content-Type: application/sdp", "Content-Base: "+uri+"/")
	case "SETUP":
		transport, err := c.route(uri, header.Get("Transport"))
		if err != nil {
			reply("461 Unsupported Transport", "")
			return true
		}
		reply("200 OK", "", "Transport: "+transport, session)
	case "PLAY":
		start, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(header.Get("Range"), "npt="), "-"), 64)
		var info []string
		for i, t := range c.Tracks {
			base := packetTime(t.Packets[0]) + uint32(start*float64(t.Rate))
			info = append(info, fmt.Sprintf("url=%s/streamid=%d;seq=1;rtptime=%d", strings.TrimSuffix(uri, "/"), i, base))
		}
		reply("200 OK", "", session, fmt.Sprintf("Range: npt=%.3f-", start), "RTP-Info: "+strings.Join(info, ","))
		c.play(start)
	case "PAUSE":
		c.halt()
		reply("200 OK", "", session)
	case "TEARDOWN":
		c.halt()
		reply("200 OK", "", session)
		return false
	default:
		reply("501 Not Implemented", "")
	}
	return true
}

// write sends data on the control connection.
//
// Parameters:
//   - data: the data.
func (c *client) write(data []byte) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.out.Write(data)
}

// route prepares the way for the packets of a track. The result is the header Transport.
//
// Parameters:
//   - uri: the address of the track.
//   - transport: the header of the client.
func (c *client) route(uri, transport string) (string, error) {
	_, number, _ := strings.Cut(uri, "streamid=")
	index, err := strconv.Atoi(number)
	if err != nil || index >= len(c.Tracks) {
		return "", fmt.Errorf("no track %q", number)
	}
	refused := func(name string) bool { return slices.Contains(strings.Fields(c.Refused), name) }
	field := func(name string) (first, second int) {
		_, rest, _ := strings.Cut(transport, name+"=")
		fmt.Sscanf(rest, "%d-%d", &first, &second)
		return first, second
	}
	if strings.Contains(transport, "/TCP") {
		data, report := field("interleaved")
		c.routes[index] = func(packet []byte, isReport bool) {
			channel := data
			if isReport {
				channel = report
			}
			c.write(append(binary.BigEndian.AppendUint16([]byte{'$', byte(channel)}, uint16(len(packet))), packet...))
		}
		if refused("tcp") {
			return "", fmt.Errorf("TCP is not possible")
		}
		return transport, nil
	}
	const group = "239.255.42.42"
	host, answer := c.host, transport
	data, report := field("client_port")
	kind := "udp"
	if strings.Contains(transport, "multicast") {
		kind, host, data, report = "multicast", group, c.groupPort+2*index, c.groupPort+2*index+1
		answer = fmt.Sprintf("RTP/AVP;multicast;destination=%s;port=%d-%d;ttl=1", group, data, report)
	}
	if refused(kind) {
		return "", fmt.Errorf("UDP is not possible")
	}
	dial := func(own, port int) (net.Conn, error) {
		return net.DialUDP("udp4", &net.UDPAddr{Port: own}, &net.UDPAddr{IP: net.ParseIP(host), Port: port})
	}
	var first, second net.Conn
	for range 20 { // The next port can be in use.
		if first, err = dial(0, data); err != nil {
			return "", err
		}
		if second, err = dial(first.LocalAddr().(*net.UDPAddr).Port+1, report); err == nil {
			break
		}
		first.Close()
	}
	if err != nil {
		return "", err
	}
	if kind == "udp" {
		answer += fmt.Sprintf(";server_port=%d-%d", first.LocalAddr().(*net.UDPAddr).Port, second.LocalAddr().(*net.UDPAddr).Port)
	}
	silent := c.Silent
	c.routes[index] = func(packet []byte, isReport bool) {
		const pause = 50 * time.Microsecond
		time.Sleep(pause) // The buffer of the client must not become full.
		if silent {
			return
		}
		if isReport {
			// The report uses a different socket. FFmpeg reads this socket first, and then does not read the data that waits in the other.
			const drain = 200 * time.Millisecond
			time.Sleep(drain)
			second.Write(packet)
			return
		}
		first.Write(packet)
	}
	return answer, nil
}

// packetTime returns the time in an RTP packet.
//
// Parameters:
//   - packet: the packet.
func packetTime(packet []byte) uint32 { return binary.BigEndian.Uint32(packet[4:]) }

// play sends the packets of all tracks as fast as possible, and then tells that the streams ended.
//
// Parameters:
//   - start: the time of the first packet in seconds.
func (c *client) play(start float64) {
	c.halt()
	stop := make(chan struct{})
	c.stop = stop
	for i, t := range c.Tracks {
		route := c.routes[i]
		if route == nil {
			continue
		}
		c.send.Go(func() {
			first := packetTime(t.Packets[0]) + uint32(start*float64(t.Rate))
			for _, packet := range t.Packets {
				select {
				case <-stop:
					return
				default:
				}
				if int32(packetTime(packet)-first) >= 0 {
					route(packet, false)
				}
			}
			// The standard needs a different report before the message that a stream ended.
			const receiverReport, end = 201, 203
			source := t.Packets[0][8:12]
			route(slices.Concat([]byte{0x80, receiverReport, 0, 1}, source, []byte{0x81, end, 0, 1}, source), true)
		})
	}
}

// halt stops to send packets.
func (c *client) halt() {
	if c.stop != nil {
		close(c.stop)
		c.stop = nil
	}
	c.send.Wait()
}
