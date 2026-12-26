// UDP protocol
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

// Ported to Go from libavformat/udp.c and libavformat/ip.c in FFmpeg 9.1.

package network

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "udp", Options: avformat.OptionNames(new(udpOptions).read), Open: openUDP,
	})
}

// errTimeout is the error of an operation that takes too long. It is the same as for the connections of the package net.
var errTimeout = os.ErrDeadlineExceeded

const (
	largestPacket = 65536
	queueUnit     = 188 // The unit of the option fifo_size.
)

// udpOptions has the options of a UDP socket.
type udpOptions struct {
	bufferSize      int
	bitrate, burst  int64 // The speed limit in bits per second, and the number of bits that can be faster.
	localPort       int
	localAddress    string
	packetSize      int
	reuse           int // It is -1 if the user did not give it.
	ttl, class      int
	connect         bool
	queueSize       int
	ignoreOverrun   bool
	timeout         time.Duration
	sources, blocks string
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (u *udpOptions) read(o *avutil.Options) {
	u.bufferSize = o.Int("buffer_size", -1, -1, math.MaxInt32)
	u.bitrate, u.burst = int64(o.Int("bitrate", 0, 0, 1<<40)), int64(o.Int("burst_bits", 0, 0, 1<<40))
	u.localPort = o.Int("local_port", o.Int("localport", -1, -1, 65535), -1, 65535)
	u.localAddress = o.String("localaddr", "")
	u.packetSize = o.Int("pkt_size", 1472, 1, largestPacket)
	u.reuse = max(o.AutoBool("reuse"), o.AutoBool("reuse_socket"))
	o.Bool("broadcast", false) // The package net always permits this.
	u.ttl, u.class = o.Int("ttl", 16, 0, 255), o.Int("dscp", -1, -1, 63)
	u.connect = o.Bool("connect", false)
	u.queueSize = o.Int("fifo_size", 7*4096, 0, math.MaxInt32) * queueUnit
	u.ignoreOverrun = o.Bool("overrun_nonfatal", false)
	u.timeout = microseconds(o, "timeout", "rw_timeout")
	u.sources, u.blocks = o.String("sources", ""), o.String("block", "")
}

// datagrams is an open UDP socket.
type datagrams struct {
	avformat.NotSeekable
	guard
	*udpOptions
	conn    *net.UDPConn
	target  netip.AddrPort // It is not valid if the socket has its own target.
	group   groupReader    // It is nil if the input is not a multicast group.
	filter  sourceFilter
	warn    func(string)
	queue   *packetQueue // It is nil if the program reads the socket directly.
	packet  []byte       // The memory for one packet.
	rest    []byte       // The part of the last packet that the program did not read yet.
	pace    pacer
	reading bool
	sender  atomic.Pointer[netip.AddrPort] // If it is not nil, the program ignores the packets of all other senders.
	closed  chan struct{}
	once    sync.Once
}

// openUDP opens "udp://host:port".
//
// An input receives the packets for its own port. If the host is a multicast group, the input joins the group. An output
// sends its packets to the host.
//
// Parameters: refer to [avformat.Protocol].
func openUDP(address string, a *avformat.Access) (avformat.Resource, error) {
	options := new(udpOptions)
	if err := a.ReadOptions(address, options.read); err != nil {
		return nil, err
	}
	d, err := newDatagrams(avformat.SplitAddress(address), options, a)
	if err != nil {
		return nil, err
	}
	d.packet = make([]byte, largestPacket)
	if a.Direction == avformat.ForReading && d.queueSize > 0 {
		d.queue = newPacketQueue(d.queueSize)
		go d.receive()
	}
	d.pace.rate, d.pace.burst = d.bitrate, d.burst
	return d, nil
}

// newDatagrams opens a socket.
//
// Parameters:
//   - address: the address of the user.
//   - options: the options.
//   - a: the direction, and the context that stops the operations.
func newDatagrams(address avformat.Address, options *udpOptions, a *avformat.Access) (*datagrams, error) {
	d := &datagrams{udpOptions: options, warn: a.Warn, reading: a.Direction&avformat.ForReading != 0, closed: make(chan struct{})}
	if err := d.filter.parse(a.Context, d.sources, d.blocks); err != nil {
		return nil, err
	}
	if err := d.open(a.Context, address, a.Direction); err != nil {
		if d.conn != nil {
			d.conn.Close()
		}
		return nil, err
	}
	d.guard = newGuard(a.Context, d.conn, options.timeout)
	return d, nil
}

// Resolve returns the IP address and the port for a host.
//
// Parameters:
//   - ctx: the context that stops the search.
//   - host: the name.
//   - port: the port.
func Resolve(ctx context.Context, host string, port int) (netip.AddrPort, error) {
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.AddrPort{}, err
	}
	best := addresses[0].Unmap()
	for _, a := range addresses {
		if a = a.Unmap(); a.Is4() {
			best = a
			break
		}
	}
	return netip.AddrPortFrom(best, uint16(port)), nil
}

// open makes the socket.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - address: the address of the user.
//   - direction: the direction of the data.
func (d *datagrams) open(ctx context.Context, address avformat.Address, direction avformat.Direction) error {
	var target netip.AddrPort
	if address.Host != "" {
		var err error
		if target, err = Resolve(ctx, address.Host, max(address.Port, 0)); err != nil {
			return err
		}
	} else if !d.reading {
		return errors.New("the address has no host")
	}
	multicast := target.Addr().IsMulticast()
	port, local := d.localPort, d.localAddress
	if d.reading && (multicast || port < 0) {
		port = address.Port
	}
	port = max(port, 0)
	switch {
	case d.reading && multicast:
		local = "" // The local address selects only the network card, because the packets are not for that address.
	case local == "" && direction == avformat.ForReading:
		local = address.Host
	}

	network := "udp"
	if target.IsValid() {
		network = "udp6"
		if target.Addr().Is4() {
			network = "udp4"
		}
	}
	own, err := net.ResolveUDPAddr(network, net.JoinHostPort(local, fmt.Sprint(port)))
	if err != nil {
		return fmt.Errorf("local address: %w", err)
	}
	if err := d.bind(ctx, network, own, target, multicast); err != nil {
		return err
	}
	if !d.connect {
		d.target = target
	}
	if err := d.setSizes(); err != nil {
		return err
	}
	return d.setRoute(target, multicast)
}

// bind makes the socket and gives it a local address.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - network: "udp", "udp4" or "udp6".
//   - own: the local address.
//   - target: the address of the user.
//   - multicast: true if the target is a multicast group.
func (d *datagrams) bind(ctx context.Context, network string, own *net.UDPAddr, target netip.AddrPort, multicast bool) error {
	control := func(_, _ string, c syscall.RawConn) error {
		if d.reuse > 0 || d.reuse < 0 && multicast {
			return setOption(c, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		}
		return nil
	}
	var conn any
	var err error
	if d.connect && target.IsValid() {
		dialer := net.Dialer{LocalAddr: own, Control: control}
		conn, err = dialer.DialContext(ctx, network, target.String())
	} else {
		d.connect = false
		config := net.ListenConfig{Control: control}
		conn, err = config.ListenPacket(ctx, network, own.String())
	}
	if err != nil {
		return err
	}
	d.conn = conn.(*net.UDPConn)
	return nil
}

// setSizes sets the size of the buffer in the operating system.
func (d *datagrams) setSizes() error {
	const inputSize, outputSize = 384 * 1024, 32 * 1024
	if !d.reading {
		size := d.bufferSize
		if size < 0 {
			size = outputSize
		}
		return d.conn.SetWriteBuffer(size)
	}
	size := d.bufferSize
	if size < 0 {
		size = inputSize
	}
	if err := d.conn.SetReadBuffer(size); err != nil {
		d.warn(fmt.Sprintf("cannot set the size of the receive buffer: %v", err))
	}
	return nil
}

// setRoute sets the class and the lifetime of the packets, and joins a multicast group.
//
// Parameters:
//   - target: the address of the user.
//   - multicast: true if the target is a multicast group.
func (d *datagrams) setRoute(target netip.AddrPort, multicast bool) error {
	var g group
	if target.Addr().Is6() {
		g = &group6{PacketConn: ipv6.NewPacketConn(d.conn)}
	} else {
		g = &group4{PacketConn: ipv4.NewPacketConn(d.conn)}
	}
	if d.class >= 0 {
		if err := g.setClass(d.class << 2); err != nil {
			return err
		}
	}
	if !multicast {
		return nil
	}
	card, err := cardWith(net.ParseIP(d.localAddress))
	if err != nil {
		return err
	}
	if !d.reading {
		if card != nil {
			if err := g.setCard(card); err != nil {
				return err
			}
		}
		return g.setLifetime(d.ttl)
	}
	d.group = g
	return d.filter.join(g, card, net.UDPAddrFromAddrPort(target))
}

// cardWith returns the network card that has an address, or nil if the operating system must select the card.
//
// Parameters:
//   - ip: the address.
func cardWith(ip net.IP) (*net.Interface, error) {
	if ip == nil || ip.IsUnspecified() {
		return nil, nil
	}
	cards, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for i := range cards {
		addresses, err := cards[i].Addrs()
		if err != nil {
			continue
		}
		for _, a := range addresses {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
				return &cards[i], nil
			}
		}
	}
	return nil, fmt.Errorf("no network card has the address %v", ip)
}

// receivePacket gets the next packet that the filter permits.
//
// Parameters:
//   - buffer: gets the packet.
//
// The result is the size of the packet and its sender.
func (d *datagrams) receivePacket(buffer []byte) (int, netip.AddrPort, error) {
	for {
		var n int
		var source netip.AddrPort
		var err error
		if d.group != nil {
			n, source, err = d.group.read(buffer)
		} else {
			n, source, err = d.conn.ReadFromUDPAddrPort(buffer)
		}
		if source = netip.AddrPortFrom(source.Addr().Unmap(), source.Port()); err != nil {
			return n, source, err
		}
		if only := d.sender.Load(); d.filter.permits(source.Addr()) && (only == nil || *only == source) {
			return n, source, err
		}
	}
}

// receive moves the packets from the socket to the queue. Then the operating system does not lose packets while the
// program is busy.
func (d *datagrams) receive() {
	buffer := make([]byte, largestPacket)
	for {
		n, _, err := d.receivePacket(buffer)
		if err != nil {
			d.queue.fail(err)
			return
		}
		if d.queue.push(buffer[:n]) {
			continue
		}
		if !d.ignoreOverrun {
			d.queue.fail(errors.New("the queue for UDP packets is full; increase fifo_size, or use overrun_nonfatal to lose packets"))
			return
		}
		d.warn("The queue for UDP packets is full. The program lost a packet.")
	}
}

// Read implements [avformat.Resource]. If the buffer is too small for a packet, the next call returns the rest.
func (d *datagrams) Read(p []byte) (int, error) {
	if len(d.rest) == 0 {
		var n int
		var err error
		if d.queue != nil {
			n, err = d.queue.pop(d.context, d.packet, d.guard.timeout)
		} else if err = d.start(d.conn.SetReadDeadline); err == nil {
			n, _, err = d.receivePacket(d.packet)
		}
		if err != nil {
			return 0, d.result(err)
		}
		d.rest = d.packet[:n]
	}
	n := copy(p, d.rest)
	d.rest = d.rest[n:]
	return n, nil
}

// Write implements [avformat.Resource]. It sends one packet.
func (d *datagrams) Write(p []byte) (int, error) {
	if err := d.pace.wait(d.context, len(p)); err != nil {
		return 0, err
	}
	if err := d.start(d.conn.SetWriteDeadline); err != nil {
		return 0, err
	}
	var n int
	var err error
	if d.target.IsValid() {
		n, err = d.conn.WriteToUDPAddrPort(p, d.target)
	} else {
		n, err = d.conn.Write(p)
	}
	return n, d.result(err)
}

// MaxPacketSize implements [avformat.PacketResource].
func (d *datagrams) MaxPacketSize() int { return d.packetSize }

// LocalAddr returns the address of the socket.
func (d *datagrams) LocalAddr() net.Addr { return d.conn.LocalAddr() }

// Close implements [avformat.Resource]. The operating system then also leaves the multicast group.
func (d *datagrams) Close() error {
	d.release()
	d.once.Do(func() { close(d.closed) })
	return d.conn.Close()
}

// pacer limits the speed of an output.
type pacer struct {
	rate, burst int64 // Refer to udpOptions.
	start       time.Time
	sent        int64 // The number of bits since the start.
}

// wait waits until the output can send the next packet.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - size: the number of bytes in the packet.
func (p *pacer) wait(ctx context.Context, size int) error {
	if p.rate <= 0 {
		return nil
	}
	now := time.Now()
	due := p.start.Add(time.Duration(float64(p.sent) / float64(p.rate) * float64(time.Second)))
	reserve := time.Duration(float64(p.burst) / float64(p.rate) * float64(time.Second))
	if earliest := now.Add(-reserve); p.start.IsZero() || due.Before(earliest) {
		// The program was slow. Do not send more than the permitted burst to correct this.
		p.start, p.sent, due = earliest, 0, earliest
	}
	p.sent += int64(size) * 8
	delay := due.Sub(now)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sourceFilter selects the packets by their senders.
type sourceFilter struct{ permitted, blocked []netip.Addr }

// parse reads the lists of addresses.
//
// Parameters:
//   - ctx: the context that stops the search for the hosts.
//   - permitted, blocked: the lists, with commas between the hosts.
func (f *sourceFilter) parse(ctx context.Context, permitted, blocked string) error {
	if permitted != "" && blocked != "" {
		return errors.New("the options sources and block cannot be used together")
	}
	for _, list := range []struct {
		text   string
		target *[]netip.Addr
	}{{permitted, &f.permitted}, {blocked, &f.blocked}} {
		for host := range strings.FieldsFuncSeq(list.text, func(r rune) bool { return r == ',' }) {
			address, err := Resolve(ctx, host, 0)
			if err != nil {
				return err
			}
			*list.target = append(*list.target, address.Addr())
		}
	}
	return nil
}

// permits tells if the program uses the packets of a sender.
//
// Parameters:
//   - source: the address of the sender.
func (f *sourceFilter) permits(source netip.Addr) bool {
	contains := func(list []netip.Addr) bool {
		for _, a := range list {
			if a == source {
				return true
			}
		}
		return false
	}
	return !contains(f.blocked) && (len(f.permitted) == 0 || contains(f.permitted))
}

// join joins a multicast group, and tells the network which senders it needs.
//
// Parameters:
//   - g: the socket.
//   - card: the network card, or nil.
//   - address: the address of the group.
func (f *sourceFilter) join(g group, card *net.Interface, address *net.UDPAddr) error {
	if err := g.selectGroup(address.IP); err != nil {
		return err
	}
	for _, source := range f.permitted {
		if err := g.JoinSourceSpecificGroup(card, address, &net.UDPAddr{IP: source.AsSlice()}); err != nil {
			return err
		}
	}
	if len(f.permitted) == 0 {
		if err := g.JoinGroup(card, address); err != nil {
			return err
		}
	}
	for _, source := range f.blocked {
		if err := g.ExcludeSourceSpecificGroup(card, address, &net.UDPAddr{IP: source.AsSlice()}); err != nil {
			return err
		}
	}
	return nil
}
