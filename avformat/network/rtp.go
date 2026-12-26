// RTP protocol
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtpproto.c in FFmpeg 9.1.

package network

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "rtp", Options: avformat.OptionNames(new(rtpOptions).read),
		Open: func(address string, a *avformat.Access) (avformat.Resource, error) { return openRTP(address, a) },
	})
}

// rtpOptions has the options of the protocol.
type rtpOptions struct {
	udp                        udpOptions // The options for the two sockets. Only some of them are available.
	reportPort                 int        // The port of the other computer for the reports, or -1.
	localPort, localReportPort int        // They are -1 if the program must select them.
	toSource                   bool       // Send the packets to the sender of the last packet.
	correction                 string     // The error correction to send, such as "prompeg=l=5:d=5".
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (r *rtpOptions) read(o *avutil.Options) {
	const largestPort = math.MaxUint16
	port := func(names ...string) int {
		value := -1
		for _, name := range names {
			value = o.Int(name, value, -1, largestPort)
		}
		return value
	}
	r.reportPort = port("rtcpport", "rtcp_port")
	r.localPort = port("localport", "localrtpport", "local_rtpport")
	r.localReportPort = port("localrtcpport", "local_rtcpport")
	r.toSource = o.Bool("write_to_source", false)
	r.correction = o.String("fec", "")

	u := &r.udp
	u.reuse = -1
	u.ttl = o.Int("ttl", -1, -1, 255)
	if u.ttl < 0 {
		u.ttl = 16
	}
	u.bufferSize = o.Int("buffer_size", -1, -1, math.MaxInt32)
	if u.packetSize = o.Int("pkt_size", -1, -1, largestPacket); u.packetSize <= 0 {
		u.packetSize = 1472
	}
	u.connect = o.Bool("connect", false)
	u.class = o.Int("dscp", -1, -1, 63)
	u.timeout = Microseconds(o, "timeout", "rw_timeout")
	u.sources, u.blocks = o.String("sources", ""), o.String("block", "")
	u.localAddress = o.String("localaddr", "")
}

// RTP is a pair of UDP sockets. The first one is for the media in RTP packets, and the second one is for the reports in RTCP packets.
type RTP struct {
	avformat.NotSeekable
	rtpOptions
	access        *avformat.Access
	data, reports *datagrams
	dataSource    atomic.Pointer[netip.AddrPort] // The sender of the last packet.
	reportSource  atomic.Pointer[netip.AddrPort]
	corrector     *corrector    // It is nil if the program does not send data for error correction.
	arrived       chan delivery // The packets for Read. It is nil before the first call.
	rest          []byte        // The part of the last packet that did not fit in the buffer.
}

// delivery is a packet, or the reason why no more packets come.
type delivery struct {
	packet []byte
	err    error
}

// openRTP opens "rtp://host:port". The port for the reports is the next one.
//
// Parameters: refer to [avformat.Protocol].
func openRTP(address string, a *avformat.Access) (*RTP, error) {
	if err := a.Permits("udp"); err != nil {
		return nil, err
	}
	r := &RTP{access: a}
	if err := a.ReadOptions(address, r.read); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	if r.reportPort < 0 {
		r.reportPort = max(target.Port, 0) + 1
	}
	if err := r.openPair(target); err != nil {
		return nil, err
	}
	if r.correction != "" {
		var err error
		if r.corrector, err = newCorrector(target, r.correction, r.udp.ttl, a); err != nil {
			r.Close()
			return nil, err
		}
	}
	return r, nil
}

// openPair opens the two sockets. If the operating system selects the first port, the next port can be in use. Then the program
// tries different ports.
//
// Parameters:
//   - target: the address of the user.
func (r *RTP) openPair(target avformat.Address) (err error) {
	const attempts = 3
	reportTarget := target
	reportTarget.Port = r.reportPort
	for range attempts {
		if r.data, err = r.openSocket(target, r.localPort, r.access.Direction); err != nil {
			return err
		}
		port := r.localReportPort
		if port < 0 {
			port = r.LocalPort() + 1
		}
		if port <= math.MaxUint16 {
			// The program also sends reports to the sender of the media.
			if r.reports, err = r.openSocket(reportTarget, port, r.access.Direction|avformat.ForWriting); err == nil {
				return nil
			}
		}
		r.data.Close()
		if r.localReportPort >= 0 {
			break
		}
	}
	if err == nil {
		err = errors.New("no pair of consecutive ports is free")
	}
	return err
}

// openSocket opens one of the sockets.
//
// Parameters:
//   - target: the address of the other computer.
//   - port: the port of this computer, or -1.
//   - direction: the direction of the data.
func (r *RTP) openSocket(target avformat.Address, port int, direction avformat.Direction) (*datagrams, error) {
	options := r.udp
	options.localPort = port
	access := r.access.With(direction, nil)
	d, err := newDatagrams(target, &options, access)
	if direction != avformat.ForReading || err == nil || options.localAddress != "" {
		return d, err
	}
	// The address in the description of a session can be the address of the sender. Then use all addresses of this computer.
	options = r.udp
	options.localPort, options.localAddress = port, "0.0.0.0"
	if strings.Contains(target.Host, ":") {
		options.localAddress = "::"
	}
	if d, secondErr := newDatagrams(target, &options, access); secondErr == nil {
		return d, nil
	}
	return nil, err
}

// LocalPort returns the port of this computer for the media.
func (r *RTP) LocalPort() int { return r.data.conn.LocalAddr().(*net.UDPAddr).Port }

// SetTarget changes the other computer.
//
// Parameters:
//   - host: the name or the address.
//   - port: the port for the media. The next port gets the reports.
//   - only: true to ignore the packets of all other computers.
func (r *RTP) SetTarget(host string, port int, only bool) error {
	target, err := Resolve(r.access.Context, host, port)
	if err != nil {
		return err
	}
	if only {
		r.data.sender.Store(&target)
	}
	r.data.target = target
	reportTarget := netip.AddrPortFrom(target.Addr(), uint16(port+1))
	if only {
		r.reports.sender.Store(&reportTarget)
	}
	r.reports.target = reportTarget
	return nil
}

// Receive starts to receive packets. Only one goroutine can call this function, and it must not call Read.
//
// Parameters:
//   - deliver: gets each packet, and it owns the memory. After an error, no more packets come from this socket. Two goroutines call
//     it at the same time. If its result is false, the program stops to receive.
func (r *RTP) Receive(deliver func(packet []byte, err error) bool) {
	receive := func(d *datagrams, source *atomic.Pointer[netip.AddrPort]) {
		buffer := make([]byte, largestPacket)
		for {
			n, sender, err := d.receivePacket(buffer)
			if err != nil {
				deliver(nil, d.result(err))
				return
			}
			if r.toSource {
				source.Store(&sender)
			}
			if n > 0 && !deliver(append([]byte(nil), buffer[:n]...), nil) {
				return
			}
		}
	}
	go receive(r.reports, &r.reportSource)
	go receive(r.data, &r.dataSource)
}

// Read implements [avformat.Resource]. If the buffer is too small for a packet, the next call returns the rest.
func (r *RTP) Read(p []byte) (int, error) {
	ctx := r.access.Context
	if r.arrived == nil {
		const queueLength = 4096 // If the program is slower, the packets wait in the buffer of the operating system.
		r.arrived = make(chan delivery, queueLength)
		r.Receive(func(packet []byte, err error) bool {
			select {
			case r.arrived <- delivery{packet, err}:
				return true
			case <-r.data.closed:
			case <-ctx.Done():
			}
			return false
		})
	}
	if len(r.rest) == 0 {
		var expired <-chan time.Time
		if limit := r.udp.timeout; limit > 0 {
			timer := time.NewTimer(limit)
			defer timer.Stop()
			expired = timer.C
		}
		select {
		case d := <-r.arrived:
			if d.err != nil {
				return 0, d.err
			}
			r.rest = d.packet
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-expired:
			return 0, errTimeout
		}
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// isReport tells if a packet belongs to RTCP and not to RTP.
//
// Parameters:
//   - packet: the packet. It must have a minimum of 2 bytes.
func isReport(packet []byte) bool { return packet[1] >= 192 && packet[1] <= 223 }

// Write implements [avformat.Resource]. It sends one packet. The contents of the packet select the socket.
func (r *RTP) Write(p []byte) (int, error) {
	if len(p) < 2 {
		return 0, avutil.ErrInvalidData
	}
	report := isReport(p)
	socket := r.data
	if report {
		socket = r.reports
	}
	if r.toSource {
		target, found := r.source(report)
		if !found {
			r.access.Warn("Unable to send packet to source, no packets received yet")
			return len(p), nil
		}
		if err := socket.start(socket.conn.SetWriteDeadline); err != nil {
			return 0, err
		}
		n, err := socket.conn.WriteToUDPAddrPort(p, target)
		return n, socket.result(err)
	}
	n, err := socket.Write(p)
	if err == nil && r.corrector != nil && !report {
		err = r.corrector.add(p)
	}
	return n, err
}

// source returns the target for an answer to the other computer. If no packet arrived from the necessary port, the program calculates
// it from the other port.
//
// Parameters:
//   - report: true for the port of the reports.
//
// The second result is false if no packet arrived.
func (r *RTP) source(report bool) (target netip.AddrPort, found bool) {
	own, other, distance := r.dataSource.Load(), r.reportSource.Load(), -1
	if report {
		own, other, distance = other, own, 1
	}
	switch {
	case own != nil:
		return *own, true
	case other != nil:
		return netip.AddrPortFrom(other.Addr(), uint16(int(other.Port())+distance)), true
	}
	return netip.AddrPort{}, false
}

// MaxPacketSize implements [avformat.PacketResource].
func (r *RTP) MaxPacketSize() int { return r.udp.packetSize }

// Close implements [avformat.Resource].
func (r *RTP) Close() error {
	err := errors.Join(r.data.Close(), r.reports.Close())
	if r.corrector != nil {
		err = errors.Join(err, r.corrector.Close())
	}
	if err != nil {
		return fmt.Errorf("RTP: %w", err)
	}
	return nil
}
