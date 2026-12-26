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

package avcodec

import (
	"bytes"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// lineParser is a parser for a test codec. Each frame starts with the character "#". The parser finds the end of a frame
// only when it sees the start of the next one, as in most video codecs.
type lineParser struct{ Combiner }

// Parse implements [FrameParser].
func (l *lineParser) Parse(p *Parser, stream *Parameters, data []byte) ([]byte, int) {
	next := NotFound
	if p.Complete {
		return data, len(data)
	}
	for i, b := range data {
		// The start code has two bytes, so it can be in two packets.
		l.State = l.State<<8 | uint32(b)
		if l.State&0xffff == '#'<<8|'#' {
			if l.Started {
				next, l.Started, l.State = i-1, false, 0
				break
			}
			l.Started = true
		}
	}
	frame, complete := l.Combine(next, data)
	if !complete {
		return nil, len(data)
	}
	stream.SampleRate = 1000
	return frame, next
}

func init() {
	RegisterParser(&ParserDescriptor{Name: "test", Codecs: []ID{"test"}, New: func() FrameParser { return new(lineParser) }})
}

// parseAll divides a stream into packets of a constant size and returns the frames.
//
// Parameters:
//   - t: the current test.
//   - stream: the bytes.
//   - size: the size of a packet. The time of a packet is its number multiplied by 10.
func parseAll(t *testing.T, stream []byte, size int) (frames []string, times []int64) {
	t.Helper()
	p, format := NewParser("test"), Parameters{Type: Audio, ID: "test"}
	feed := func(data []byte, pts, position int64) {
		for calls := 0; ; calls++ {
			frame, used := p.Parse(&format, data, pts, pts, position)
			if len(frame) > 0 {
				frames, times = append(frames, string(frame)), append(times, p.PTS)
			}
			data, pts, position = data[used:], avutil.NoTimestamp, -1
			if len(data) == 0 && (len(frame) == 0 || used > 0 || calls > 100) {
				return
			}
		}
	}
	for i := 0; i < len(stream); i += size {
		feed(bytes.Clone(stream[i:min(i+size, len(stream))]), int64(i/size*10), int64(i))
	}
	feed(nil, avutil.NoTimestamp, -1)
	return frames, times
}

// TestParser examines the frames and their times for all sizes of the packets.
func TestParser(t *testing.T) {
	want := []string{"##first", "##2", "##the third frame", "##last"}
	var stream []byte
	for _, frame := range want {
		stream = append(stream, frame...)
	}
	for size := 1; size <= len(stream)+1; size++ {
		frames, times := parseAll(t, stream, size)
		if !slices.Equal(frames, want) {
			t.Fatalf("packets of %d bytes: got %q, want %q", size, frames, want)
		}
		if times[0] != 0 {
			t.Errorf("packets of %d bytes: the first time is %d", size, times[0])
		}
		if !slices.IsSortedFunc(times, func(a, b int64) int {
			if a == avutil.NoTimestamp || b == avutil.NoTimestamp {
				return 0
			}
			return int(a - b)
		}) {
			t.Errorf("packets of %d bytes: the times %d are not in order", size, times)
		}
	}
	if NewParser("no such codec") != nil {
		t.Error("NewParser returned a parser for an unknown codec")
	}
}

// TestBitstreamFilters examines a list of filters and the packets that a filter still has at the end.
func TestBitstreamFilters(t *testing.T) {
	add := func(text string, delayed bool) func(*BitstreamFormat, *avutil.Options) (BitstreamFilter, error) {
		return func(f *BitstreamFormat, o *avutil.Options) (BitstreamFilter, error) {
			f.Extradata = append(slices.Clip(f.Extradata), text...)
			return &suffix{text: []byte(o.String("text", text)), delayed: delayed}, nil
		}
	}
	RegisterBitstreamFilter(&BitstreamFilterDescriptor{Name: "suffix", Options: []string{"text"}, New: add("s", false)})
	RegisterBitstreamFilter(&BitstreamFilterDescriptor{Name: "delay", Codecs: []ID{"test"}, New: add("d", true)})

	format := BitstreamFormat{Parameters: Parameters{ID: "test"}}
	f, err := ParseBitstreamFilters("suffix=a,delay,suffix=text=b", &format)
	if err != nil {
		t.Fatal(err)
	}
	if string(format.Extradata) != "sds" {
		t.Errorf("the output format has the extradata %q", format.Extradata)
	}
	var got []string
	for _, data := range []string{"1", "2", "3", ""} {
		p := &Packet{Data: []byte(data)}
		if data == "" {
			p = nil
		}
		if err := f.Filter(p, func(p *Packet) error { got = append(got, string(p.Data)); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"1adb", "2adb", "3adb"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	for _, bad := range []string{"", "suffix,", "unknown", "suffix=bad=1", "delay=1"} {
		if _, err := ParseBitstreamFilters(bad, &format); err == nil {
			t.Errorf("no error for the list %q", bad)
		}
	}
	format.ID = "other"
	if _, err := ParseBitstreamFilters("delay", &format); err == nil {
		t.Error("no error for a codec that the filter does not support")
	}
}

// suffix adds text to each packet. If delayed is true, it keeps one packet.
type suffix struct {
	text    []byte
	delayed bool
	last    *Packet
}

// Filter implements [BitstreamFilter].
func (s *suffix) Filter(p *Packet, emit func(*Packet) error) error {
	if p != nil {
		p.Data = append(p.Data, s.text...)
	}
	if s.delayed {
		last := s.last
		if s.last = nil; p != nil {
			s.last = p.Take()
		}
		p = last
	}
	if p == nil {
		return nil
	}
	return emit(p)
}

// TestSideData examines that a change to a list does not change its copies.
func TestSideData(t *testing.T) {
	var a SideDataList
	a.Set(SidePalette, []byte{1})
	a.Set(SideEXIF, []byte{2})
	b := a
	b.Set(SidePalette, []byte{3})
	b.Set(SideHDR10Plus, nil)
	if a.Get(SidePalette)[0] != 1 || b.Get(SidePalette)[0] != 3 || len(a) != 2 || !b.Has(SideHDR10Plus) {
		t.Errorf("got %v and %v", a, b)
	}
	b.Delete(SidePalette)
	if b.Has(SidePalette) || !a.Has(SidePalette) {
		t.Errorf("after the delete operation: got %v and %v", a, b)
	}
	if SideGainMap.String() != "Gain Map Parameters" || len(sideDataNames) != int(SideGainMap)+1 {
		t.Error("the names do not agree with the types")
	}
}
