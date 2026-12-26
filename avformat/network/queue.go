// Queue of packets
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

// Ported to Go from libavformat/udp.c in FFmpeg 9.1.

package network

import (
	"context"
	"sync"
	"time"
)

// packetQueue keeps the packets that a goroutine receives until the program needs them. One goroutine adds packets, and
// one goroutine gets them.
type packetQueue struct {
	mutex   sync.Mutex
	packets [][]byte
	free    [][]byte // The memory of old packets.
	size    int      // The number of bytes in the packets.
	limit   int      // The largest value of size.
	err     error    // The reason why no more packets come.
	changed chan struct{}
}

// newPacketQueue makes a queue.
//
// Parameters:
//   - limit: the largest number of bytes.
func newPacketQueue(limit int) *packetQueue {
	return &packetQueue{limit: limit, changed: make(chan struct{}, 1)}
}

// wake tells the reader that the queue changed.
func (q *packetQueue) wake() {
	select {
	case q.changed <- struct{}{}:
	default: // The reader did not see the last change yet, and it will see the two together.
	}
}

// push adds a copy of a packet. The result is false if there is no space.
//
// Parameters:
//   - data: the packet.
func (q *packetQueue) push(data []byte) bool {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if q.size+len(data) > q.limit {
		return false
	}
	var memory []byte
	if last := len(q.free) - 1; last >= 0 {
		memory, q.free = q.free[last], q.free[:last]
	}
	q.packets = append(q.packets, append(memory[:0], data...))
	q.size += len(data)
	q.wake()
	return true
}

// fail tells the reader that no more packets come.
//
// Parameters:
//   - err: the reason.
func (q *packetQueue) fail(err error) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	q.err = err
	q.wake()
}

// poll gets the first packet. The result is false if there is no packet and no error.
//
// Parameters:
//   - buffer: gets the packet. It must be sufficient for the largest packet.
func (q *packetQueue) poll(buffer []byte) (n int, found bool, err error) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if len(q.packets) == 0 {
		return 0, q.err != nil, q.err
	}
	first := q.packets[0]
	q.packets = q.packets[1:]
	q.free = append(q.free, first)
	q.size -= len(first)
	return copy(buffer, first), true, nil
}

// pop waits for a packet.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - buffer: refer to [packetQueue.poll].
//   - timeout: the longest wait, or zero.
func (q *packetQueue) pop(ctx context.Context, buffer []byte, timeout time.Duration) (int, error) {
	var expired <-chan time.Time
	for {
		if n, found, err := q.poll(buffer); found {
			return n, err
		}
		if timeout > 0 && expired == nil {
			expired = time.After(timeout)
		}
		select {
		case <-q.changed:
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-expired:
			return 0, errTimeout
		}
	}
}
