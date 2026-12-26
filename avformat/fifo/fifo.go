// The muxer that writes in a separate goroutine
// Copyright (c) 2016 Jan Sebechlebsky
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

// Ported to Go from libavformat/fifo.c in FFmpeg 9.1.

// Package fifo puts a queue before a different muxer. That muxer works in its own goroutine. Thus a slow network does not stop the
// encoders, and the program can start the output again after an error.
package fifo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "fifo", LongName: "FIFO queue pseudo-muxer", Options: avformat.OptionNames(new(options).read)},
		NoFile:     true, NegativeTimes: true, New: newMuxer,
	})
}

// options has the options of the muxer.
type options struct {
	format  string
	private map[string]string // The options for the format.
	size    int               // The largest number of packets in the queue.
	drop    bool              // If the queue is full, discard its packets, and do not wait.
	delay   time.Duration     // The time that a packet stays in the queue.

	recover     bool // Start the output again after an error.
	anyError    bool // Do this for all errors, also if a second attempt cannot help.
	attempts    int  // The largest number of attempts, or zero for no limit.
	pause       time.Duration
	byMediaTime bool // Measure the pause with the times of the packets.
	fromKey     bool // Continue with a key frame.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (f *options) read(o *avutil.Options) {
	duration := func(name string, usual int64) time.Duration {
		return time.Duration(min(max(o.Duration(name, usual), 0), math.MaxInt64/1000)) * time.Microsecond
	}
	f.format, f.private = o.String("fifo_format", ""), o.Pairs("format_opts")
	f.size, f.drop = o.Int("queue_size", 60, 1, math.MaxInt32), o.Bool("drop_pkts_on_overflow", false)
	f.delay = duration("timeshift", 0)
	f.recover, f.anyError = o.Bool("attempt_recovery", false), o.Bool("recover_any_error", false)
	f.attempts, f.pause = o.Int("max_recovery_attempts", 0, 0, math.MaxInt32), duration("recovery_wait_time", 5_000_000)
	f.byMediaTime, f.fromKey = o.Bool("recovery_wait_streamtime", false), o.Bool("restart_with_keyframe", false)
}

// muxer is the part that gets the packets.
type muxer struct {
	options
	out    *avformat.Output
	within *avformat.MuxerDescriptor

	queue    chan message
	overflow atomic.Bool  // The queue was full. The writer must discard its packets.
	waiting  atomic.Int64 // The duration of the packets in the queue in microseconds. Only the option timeshift needs it.
	sent     clock

	stopped chan struct{} // The writer closes it at its end. Then the subsequent field is valid.
	err     error
}

// message is an operation for the writer.
type message struct {
	kind   messageKind
	packet *avcodec.Packet // For writePacket.
}

// release releases the packet of the message.
func (m message) release() {
	if m.packet != nil {
		m.packet.Release()
	}
}

// messageKind is the type of a [message].
type messageKind int

// These are the values of [messageKind].
const (
	doNothing messageKind = iota
	writeHeader
	writePacket
	flushOutput
)

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, stopped: make(chan struct{}), sent: newClock()}
	m.options.read(options)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if m.byMediaTime && !m.drop {
		return nil, errors.New("recovery_wait_streamtime can be turned on only when drop_pkts_on_overflow is also turned on")
	}
	var err error
	m.within, err = avformat.FindMuxer(m.format, out.Address)
	return m, err
}

// WriteHeader implements [avformat.Muxer]. It starts the writer.
func (m *muxer) WriteHeader() error {
	const mostReserved = 1 << 16 // A channel uses memory for all its messages.
	m.queue = make(chan message, min(m.size, mostReserved))
	w := &writer{m: m, received: newClock()}
	for _, s := range m.out.Streams {
		w.hasVideo = w.hasVideo || s.Type == avcodec.Video
	}
	go w.run()
	return nil
}

// send puts a message into the queue.
//
// Parameters:
//   - msg: the message.
//
// The result is false if there is no space for it. The error is the one that stopped the writer.
func (m *muxer) send(msg message) (bool, error) {
	select {
	case <-m.stopped:
		return false, m.err
	default:
	}
	if m.drop {
		select {
		case m.queue <- msg:
			return true, nil
		default:
			if !m.overflow.Swap(true) {
				m.out.Warn("FIFO queue full")
			}
			return false, nil
		}
	}
	select {
	case m.queue <- msg:
		return true, nil
	case <-m.stopped:
		return false, m.err
	}
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	shared := p.Share()
	time, base := p.DTS, m.out.Streams[p.Stream].TimeBase
	sent, err := m.send(message{writePacket, shared})
	if !sent {
		shared.Release()
		return err
	}
	if m.delay > 0 && time != avutil.NoTimestamp {
		m.waiting.Add(m.sent.advance(time, base))
	}
	return nil
}

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error {
	_, err := m.send(message{kind: flushOutput})
	return err
}

// WriteTrailer implements [avformat.Muxer]. It waits for the end of the writer.
func (m *muxer) WriteTrailer() error {
	close(m.queue)
	// The last packets must also stay in the queue for the correct time.
	for start, last := time.Now(), time.Now(); m.delay > 0 && time.Since(start) <= m.delay; {
		now := time.Now()
		m.waiting.Add(now.Sub(last).Microseconds())
		last = now
		select {
		case <-m.stopped:
			return m.err
		case <-time.After(interval):
		}
	}
	m.waiting.Store(math.MaxInt64)
	<-m.stopped
	return m.err
}

// interval is the time between two examinations of a condition.
const interval = 10 * time.Millisecond

// clock measures the time between packets.
type clock struct{ last int64 }

// newClock makes a clock that has no time yet.
func newClock() clock { return clock{avutil.NoTimestamp} }

// advance returns the time in microseconds after the last packet.
//
// Parameters:
//   - time, base: the time of the next packet and its unit.
func (c *clock) advance(time int64, base avutil.Rational) int64 {
	time = avutil.RescaleTime(time, base, avutil.Microseconds)
	passed := time - c.last
	if c.last == avutil.NoTimestamp {
		passed = 0
	}
	c.last = time
	return passed
}

// writer is the part that has its own goroutine and writes the packets.
type writer struct {
	m        *muxer
	inner    *avformat.Output // It is nil if there is no header.
	hasVideo bool
	received clock

	attempts int       // The number of unsuccessful attempts after the last error. If it is not zero, there is no output.
	attempt  time.Time // The time of the last attempt.
	time     int64     // The time of the packet at the last attempt, or avutil.NoTimestamp.
	skipping bool      // Discard all packets before the next key frame.
}

// errAgain tells that the next attempt to start the output comes later.
var errAgain = errors.New("the output does not operate yet")

// run handles the messages until the end of the queue.
func (w *writer) run() {
	m := w.m
	defer close(m.stopped)
	msg := message{kind: writeHeader}
	if m.delay > 0 {
		msg.kind = doNothing
	}
	for open := true; open; msg, open = <-m.queue {
		var err error
		if w.attempts == 0 {
			err = w.handle(msg)
		}
		if err != nil || w.attempts > 0 {
			err = w.restart(msg, err)
		}
		msg.release()
		if err != nil {
			m.err = err
			break
		}
		if m.overflow.Load() {
			w.discard()
		}
		for m.delay > 0 && m.waiting.Load() < m.delay.Microseconds() {
			time.Sleep(interval)
		}
	}
	m.err = errors.Join(m.err, w.finish())
}

// discard removes all messages from the queue.
func (w *writer) discard() {
	for len(w.m.queue) > 0 {
		msg := <-w.m.queue
		msg.release()
	}
	w.skipping = w.skipping || w.m.fromKey
	w.m.overflow.Store(false)
	w.m.out.Warn("FIFO queue flushed")
}

// handle does one operation. It opens the output if this is necessary.
//
// Parameters:
//   - msg: the operation.
func (w *writer) handle(msg message) error {
	if msg.kind == doNothing {
		return nil
	}
	if w.inner == nil {
		if err := w.open(); err != nil {
			return err
		}
	}
	switch msg.kind {
	case writePacket:
		return w.write(msg.packet)
	case flushOutput:
		return w.inner.FlushPackets()
	}
	return nil
}

// open opens the output and writes its header.
func (w *writer) open() error {
	m := w.m
	inner, _ := m.out.Mirror(m.within, nil)
	private := map[string]string{"strict": "normal"} // As in FFmpeg, this option of the output has no effect.
	for name, value := range m.private {
		private[name] = value
	}
	if err := m.out.OpenNested(inner, m.out.Address, private); err != nil {
		return err
	}
	w.inner = inner
	return nil
}

// finish completes the output and closes it.
func (w *writer) finish() error {
	if w.inner == nil {
		return nil
	}
	err := w.inner.Close()
	w.inner = nil
	return err
}

// write writes a packet.
//
// Parameters:
//   - p: the packet.
func (w *writer) write(p *avcodec.Packet) error {
	s := w.m.out.Streams[p.Stream]
	if w.m.delay > 0 && p.DTS != avutil.NoTimestamp {
		w.m.waiting.Add(-w.received.advance(p.DTS, s.TimeBase))
	}
	if w.skipping {
		if !p.Key || w.hasVideo && s.Type != avcodec.Video {
			return nil
		}
		w.skipping = false
	}
	return avformat.Forward(w.inner, p.Stream, p, s.TimeBase)
}

// restart starts the output again after an error, and does the operation again.
//
// Parameters:
//   - msg: the operation.
//   - cause: the error, or nil if the last attempt was not successful.
//
// If the user permits the loss of packets, the function does not wait for the next attempt.
func (w *writer) restart(msg message, cause error) error {
	for {
		if !w.m.byMediaTime && w.attempts > 0 {
			if err := w.wait(min(w.m.pause-time.Since(w.attempt), interval)); err != nil {
				return err
			}
		}
		switch err := w.tryAgain(msg, cause); {
		case err != errAgain:
			return err
		case w.m.drop:
			return nil // The packet is lost.
		}
	}
}

// wait waits for some time. The error tells that the user stopped the program.
//
// Parameters:
//   - duration: the time.
func (w *writer) wait(duration time.Duration) error {
	ctx := w.m.out.Access.Context
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(duration):
		return nil
	}
}

// tryAgain makes one attempt to start the output, if the pause after the last attempt is complete.
//
// Parameters: refer to [writer.restart].
//
// The error is errAgain if a subsequent attempt can be successful.
func (w *writer) tryAgain(msg message, cause error) error {
	m := w.m
	if !m.canRestart(cause) {
		return cause
	}
	if err := w.finish(); err != nil {
		m.out.Warn(fmt.Sprintf("the end of the output is not correct: %v", err))
	}
	if w.attempts > 0 && !w.isPauseComplete() {
		return errAgain
	}
	w.attempts++
	w.skipping = w.skipping || m.fromKey && m.drop
	err := w.handle(msg)
	if err == nil {
		w.attempts = 0
		m.out.Warn("Recovery successful")
		return nil
	}
	if !m.canRestart(err) {
		return err
	}
	m.out.Warn(fmt.Sprintf("Recovery failed: %v", err))
	w.attempt, w.time = time.Now(), avutil.NoTimestamp
	if msg.packet != nil {
		w.time = msg.packet.PTS
	}
	if m.attempts > 0 && w.attempts >= m.attempts {
		return fmt.Errorf("maximal number of %d recovery attempts reached: %w", m.attempts, err)
	}
	return errAgain
}

// isPauseComplete tells if the next attempt is possible. With the times of the packets, FFmpeg does not wait if the packet of the
// last attempt has a time.
func (w *writer) isPauseComplete() bool {
	if w.m.byMediaTime {
		return w.time != avutil.NoTimestamp || w.m.pause == 0
	}
	return time.Since(w.attempt) >= w.m.pause
}

// canRestart tells if a second attempt can be successful after an error. This is not possible for an incorrect option, for example.
//
// Parameters:
//   - err: the error. It is nil if an earlier attempt already had an error.
func (m *muxer) canRestart(err error) bool {
	switch {
	case !m.recover || errors.Is(err, context.Canceled):
		return false
	case m.anyError || err == nil:
		return true
	case slices.ContainsFunc([]error{io.EOF, syscall.EINVAL, syscall.ENOSYS, avutil.ErrUnsupported, errors.ErrUnsupported},
		func(target error) bool { return errors.Is(err, target) }):
		return false
	}
	// The errors of files, connections and damaged packets are usually not permanent. The muxers make the other errors.
	var number syscall.Errno
	var path *fs.PathError
	var network net.Error
	return errors.As(err, &number) || errors.As(err, &path) || errors.As(err, &network) || errors.Is(err, avutil.ErrInvalidData)
}
