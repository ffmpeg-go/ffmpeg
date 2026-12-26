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

package effect

import (
	"errors"
	"io"
	"slices"
	"testing"
)

// memory is a source and a destination of samples. It gives only a few samples for each call.
type memory struct {
	in, out []int32
	step    int
}

// ReadSamples implements [Reader].
func (m *memory) ReadSamples(buffer []int32) (int, error) {
	n := copy(buffer[:min(len(buffer), m.step)], m.in)
	if m.in = m.in[n:]; n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// WriteSamples implements [Writer].
func (m *memory) WriteSamples(samples []int32) error {
	m.out = append(m.out, samples...)
	return nil
}

// tagged is an effect for this test. It adds one to the samples, or adds a tail, or stops early.
type tagged struct {
	perChannel bool
	tail       int
	limit      int // The number of samples to read, or 0 for all.
	stopped    *int
}

// Start implements [Effect].
func (e tagged) Start(c *Context) ([]Processor, error) {
	create := func(int) Processor { return &taggedProcessor{tagged: e} }
	if e.perChannel {
		return PerChannel(c, create), nil
	}
	return Together(create(0)), nil
}

// taggedProcessor does the work of tagged.
type taggedProcessor struct {
	tagged
	read int
}

// Flow implements [Processor].
func (p *taggedProcessor) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	if p.limit > 0 {
		n = min(n, p.limit-p.read)
	}
	for i, v := range in[:n] {
		out[i] = v + 1
	}
	p.read += n
	if p.limit > 0 && p.read == p.limit {
		return n, n, io.EOF
	}
	return n, n, nil
}

// Drain implements [Drainer].
func (p *taggedProcessor) Drain(out []int32) (int, error) {
	n := min(len(out), p.tail)
	for i := range out[:n] {
		out[i] = -1
	}
	p.tail -= n
	return n, nil
}

// Stop implements [Stopper].
func (p *taggedProcessor) Stop() error {
	*p.stopped++
	return nil
}

func init() {
	Register(
		&Descriptor{Name: "test-together", Usage: "[tail]", New: newTagged(false)},
		&Descriptor{Name: "test-split", Usage: "[tail]", New: newTagged(true)},
	)
}

// stopped counts the calls of Stop.
var stopped int

// newTagged makes the function New.
//
// Parameters:
//   - perChannel: true for one processor for each channel.
func newTagged(perChannel bool) func([]string) (Effect, error) {
	return func(args []string) (Effect, error) {
		a := Arguments{List: args}
		tail, limit := int(a.Number("tail", 0, 0, 1000)), int(a.Number("limit", 0, 0, 1000))
		return tagged{perChannel, tail, limit, &stopped}, a.Finish()
	}
}

// TestChain sends samples through effects with different orders of the samples and with small buffers.
func TestChain(t *testing.T) {
	const channels, frames = 3, 100
	in := make([]int32, channels*frames)
	for i := range in {
		in[i] = int32(i)
	}
	for _, size := range []int{3, 4, 7, 64, 1000} {
		for _, names := range [][]string{{}, {"test-together"}, {"test-split"}, {"test-split", "test-split"},
			{"test-split", "test-together", "test-split"}} {
			c, err := NewChain(Signal{Rate: 8000, Channels: channels, Length: int64(len(in))}, Config{BufferSize: size})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if err := c.Add(name); err != nil {
					t.Fatal(err)
				}
			}
			m := &memory{in: in, step: 6}
			if size < 6 {
				m.step = 3
			}
			if err := c.Run(m, m); err != nil {
				t.Fatal(err)
			}
			want := make([]int32, len(in))
			for i := range want {
				want[i] = int32(i + len(names))
			}
			if !slices.Equal(m.out, want) {
				t.Errorf("a buffer of %d and %v: the samples are not correct", size, names)
			}
		}
	}
}

// TestChainEnds checks effects that write samples after the end and effects that stop before the end.
func TestChainEnds(t *testing.T) {
	c, err := NewChain(Signal{Rate: 8000, Channels: 2, Length: 40}, Config{BufferSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range [][]string{{"test-split", "0", "10"}, {"test-together", "6"}, {"test-split", "5"}} {
		if err := c.Add(e[0], e[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	stopped = 0
	m := &memory{in: make([]int32, 40), step: 8}
	if err := c.Run(m, m); err != nil {
		t.Fatal(err)
	}
	want := slices.Concat(slices.Repeat([]int32{3}, 20), slices.Repeat([]int32{0}, 6), slices.Repeat([]int32{-1}, 10))
	if !slices.Equal(m.out, want) {
		t.Errorf("got %v, want %v", m.out, want)
	}
	if stopped != 5 {
		t.Errorf("Stop was called %d times, want 5", stopped)
	}
}

// TestChainErrors checks incorrect signals and arguments.
func TestChainErrors(t *testing.T) {
	for _, s := range []Signal{{}, {Rate: 1}, {Channels: 1}, {Rate: -1, Channels: 1}, {Rate: 1, Channels: 10000}} {
		if _, err := NewChain(s, Config{}); err == nil {
			t.Errorf("%+v: want an error", s)
		}
	}
	c, err := NewChain(Signal{Rate: 1, Channels: 1}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Add("missing"); err == nil {
		t.Error("an effect that does not exist must give an error")
	}
	if err := c.Add("test-split", "x"); !errors.Is(err, ErrUsage) {
		t.Errorf("got %v, want %v", err, ErrUsage)
	}
	if n := NoArguments(func() Effect { return nil }); n != nil {
		if _, err := n([]string{"x"}); !errors.Is(err, ErrUsage) {
			t.Errorf("got %v, want %v", err, ErrUsage)
		}
	}
}
