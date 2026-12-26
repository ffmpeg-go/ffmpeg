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

package ffmpeg

import (
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// label is a queue element for tests.
type label string

// Release does nothing.
func (label) Release() {}

// TestSyncQueue sends elements of several streams and examines the order of the results. In a script, "a3" is an
// element of the first stream that ends after 3 seconds, and "b." is the end of the second stream.
func TestSyncQueue(t *testing.T) {
	for _, c := range []struct {
		name     string
		limiting string // One letter for each stream: "l" if its end is the end of the others.
		longest  int64  // The largest number of elements of the first stream.
		seconds  int64  // The largest difference between two streams.
		script   string
		want     string
	}{
		{"free streams do not wait", "--", 9, 9, "a1 a2 a3 b1", "a1 a2 a3 b1"},
		{"limiting streams wait", "ll", 9, 9, "a1 a2 a3 b1 b2", "a1 b1 a2 b2"},
		{"the shortest stream ends the others", "ll", 9, 9, "a1 a2 a3 b1 b. a4", "a1 b1 end"},
		{"a number of elements ends the others", "ll", 1, 9, "a1 b1 b2", "a1 b1 end"},
		{"a slow stream does not stop the queue", "ll", 9, 2, "b1 a1 a2 a3 a4 a5", "a1 b1 a2 a3"},
		{"one limiting stream", "l-", 9, 9, "b1 b2 a1 a. b3", "a1 b1 end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := newSyncQueue[label](c.seconds * 1e6)
			for i, kind := range c.limiting {
				longest := c.longest
				if i > 0 {
					longest = 9
				}
				q.add(kind == 'l', longest)
			}
			q.limit()
			var got []string
			for _, step := range strings.Fields(c.script) {
				stream := int(step[0] - 'a')
				if step[1] == '.' {
					q.finish(stream)
				} else if err := q.send(stream, label(step), instant{int64(step[1] - '0'), avutil.Rational{Num: 1, Den: 1}}); err != nil && err != errFinished {
					t.Fatal(err)
				}
				for {
					element, index, err := q.receive()
					if err == errFinished && (len(got) == 0 || got[len(got)-1] != "end") {
						got = append(got, "end")
					}
					if err != nil {
						break
					}
					if index != int(element[0]-'a') {
						t.Errorf("element %s has the stream %d", element, index)
					}
					got = append(got, string(element))
				}
			}
			q.release()
			if text := strings.Join(got, " "); text != c.want {
				t.Errorf("got %q, want %q", text, c.want)
			}
		})
	}
}
