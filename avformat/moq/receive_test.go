// Tests for the order of the objects of Media over QUIC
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
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// testStream is a stream of a track in a test.
type testStream struct {
	group  uint64
	first  int           // The number of the first object.
	last   int           // The number of the last object.
	start  time.Duration // The header arrives after this time.
	pause  time.Duration // The time before each object.
	end    bool          // The last object is the last one of the group.
	isFill bool          // The stream has older objects.
}

// data returns the parts of the stream in the order of their arrival.
//
// Parameters:
//   - alias: the number of the track.
func (s *testStream) data(alias uint64) (parts []string) {
	if s.isFill {
		parts = append(parts, string(appendNumber(appendNumber(nil, fetchHeader), alias)))
	} else {
		h := subgroupHeader{kind: subgroupMarker | subgroupDefaultPriority, alias: alias, group: s.group}
		if s.end {
			h.kind |= subgroupEndsGroup
		}
		parts = append(parts, string(h.appendTo(nil)))
	}
	for i := s.first; i <= s.last; i++ {
		var b []byte
		switch {
		case s.isFill && i == s.first:
			b = appendNumber(appendNumber(appendNumber(nil, fetchHasGroup|fetchHasObject), s.group), uint64(i))
		case !s.isFill && i == s.first:
			b = appendNumber(nil, uint64(i))
		default:
			b = appendNumber(nil, 0)
		}
		parts = append(parts, string(appendBytes(b, fmt.Sprintf("%d:%d", s.group, i))))
	}
	return parts
}

// TestReceiver sends objects of one track with several streams that arrive at different times.
func TestReceiver(t *testing.T) {
	const ms = time.Millisecond
	for name, test := range map[string]struct {
		streams []testStream
		fills   bool
		sent    uint64 // The number of streams that the other side sent.
		want    string
		limit   time.Duration // The longest time until the last object.
	}{
		"in order":        {streams: []testStream{{last: 2, end: true}, {group: 1, last: 1, start: ms, end: true}}, want: "0:0 0:1 0:2 1:0 1:1", limit: 10 * ms},
		"late header":     {streams: []testStream{{last: 1, end: true, start: 50 * ms}, {group: 1, last: 0, end: true}}, want: "0:0 0:1 1:0", limit: 60 * ms},
		"slow stream":     {streams: []testStream{{last: 2, end: true, pause: 30 * ms}, {group: 1, last: 1, end: true}}, want: "0:0 0:1 0:2 1:0 1:1", limit: 130 * ms},
		"one per object":  {streams: []testStream{{start: 9 * ms}, {first: 1, last: 1, start: 5 * ms}, {first: 2, last: 2}, {group: 1}}, want: "0:0 0:1 0:2 1:0", limit: 20 * ms},
		"missing group":   {streams: []testStream{{end: true}, {group: 2, end: true}}, want: "0:0 2:0", limit: 10 * ms},
		"missing objects": {streams: []testStream{{first: 3, last: 4}, {group: 1, end: true}}, want: "0:3 0:4 1:0", limit: 10 * ms},
		"lost stream":     {streams: []testStream{{start: time.Hour}, {group: 1, last: 1, end: true}}, want: "1:0 1:1", limit: 510 * ms},
		"older objects": {
			streams: []testStream{{first: 3, last: 4, end: true}, {last: 3, isFill: true, start: 20 * ms}, {group: 1}},
			fills:   true, want: "0:0 0:1 0:2 0:3 0:4 1:0", limit: 30 * ms,
		},
		"no older objects": {streams: []testStream{{group: 1, last: 1}}, fills: true, want: "1:0 1:1", limit: 510 * ms},
		"absent stream":    {streams: []testStream{{last: 1, end: true}}, sent: 2, want: "0:0 0:1", limit: 510 * ms},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const alias = 9
				r := newInbound(500 * ms)
				for i, s := range test.streams {
					number := uint64(i + 1)
					r.expect(number)
					go func() {
						if s.start == time.Hour {
							time.Sleep(2 * time.Second)
							r.identify(number)
							return
						}
						from, to := io.Pipe()
						go func() {
							time.Sleep(s.start)
							for _, part := range s.data(alias) {
								io.WriteString(to, part)
								time.Sleep(s.pause)
							}
							to.Close()
						}()
						stream := receivingStream{Reader: bufio.NewReader(from), stop: func() {}}
						kind, err := readNumber(stream)
						if err != nil {
							t.Error(err)
						}
						if err := r.receive(stream, kind, number); err != io.EOF {
							t.Error(err)
						}
					}()
				}
				synctest.Wait() // The first streams arrive before the answer to the request.
				if err := r.add(alias, alias, 4, test.fills); err != nil {
					t.Error(err)
				}
				if err := r.add(alias, 0, 0, false); err == nil {
					t.Error("no error for the second track with the same number")
				}
				begin := time.Now()
				time.AfterFunc(100*ms, func() { r.finish(alias, max(test.sent, uint64(len(test.streams)))) })
				var got []string
				var last time.Duration
				d := &demuxer{receiver: r}
				for {
					found, err := d.nextObject(t.Context())
					if err == io.EOF {
						break
					}
					if err != nil || found.track != 4 {
						t.Fatalf("got the track %d and %v", found.track, err)
					}
					got, last = append(got, string(found.packet.Data)), time.Since(begin)
					found.release()
				}
				if text := strings.Join(got, " "); text != test.want || last > test.limit {
					t.Errorf("got %s after %v, want %s after %v", text, last, test.want, test.limit)
				}
				r.drop()
				time.Sleep(5 * time.Second)
			})
		})
	}
}

// TestSlowUser examines that the receiver limits the number of objects that wait for the user.
func TestSlowUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const count = 2000
		r := newInbound(time.Second)
		r.add(1, 1, 0, false)
		s := testStream{last: count - 1, end: true}
		data := strings.Join(s.data(1), "")
		stream := receivingStream{Reader: bufio.NewReader(strings.NewReader(data)), stop: func() {}}
		r.expect(1)
		go func() {
			kind, _ := readNumber(stream)
			r.receive(stream, kind, 1)
		}()
		synctest.Wait()
		if waiting := len(r.ready); waiting == 0 || waiting >= count {
			t.Errorf("%d objects wait", waiting)
		}
		r.finish(1, 1)
		d, got := &demuxer{receiver: r}, 0
		for {
			found, err := d.nextObject(t.Context())
			if err != nil {
				break
			}
			if want := fmt.Sprintf("0:%d", got); string(found.packet.Data) != want {
				t.Fatalf("got %s, want %s", found.packet.Data, want)
			}
			got++
		}
		if got != count {
			t.Errorf("got %d objects, want %d", got, count)
		}
		r.drop()
	})
}

// TestDatagramOrder examines objects that are not in a stream.
func TestDatagramOrder(t *testing.T) {
	r := newInbound(time.Hour)
	r.add(1, 1, 0, false)
	for _, data := range []string{"\x0c\x01\x00a", "\x0a\x01\x00\x01b", "\x0c\x01\x01c", "\x0c\x07\x01x"} {
		if err := r.receivePacket([]byte(data)); err != nil {
			t.Error(err)
		}
	}
	var got []string
	for {
		found, _, _ := r.take(false)
		if found.object == nil {
			break
		}
		got = append(got, string(found.packet.Data))
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	r.drop()
}
