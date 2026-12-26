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

package avformat

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// recordSize is the size of a packet in the test format: the stream, the key frame flag, and the two times.
const recordSize = 10

// record is one packet of the test format. The time base is one millisecond.
type record struct {
	stream   int
	key      bool
	pts, dts int32
}

// recordFile makes a file in the test format.
//
// Parameters:
//   - records: the packets.
func recordFile(records []record) []byte {
	var data []byte
	for _, r := range records {
		key := byte(0)
		if r.key {
			key = 1
		}
		data = append(data, byte(r.stream), key)
		data = binary.BigEndian.AppendUint32(data, uint32(r.pts))
		data = binary.BigEndian.AppendUint32(data, uint32(r.dts))
	}
	return data
}

// recordDemuxer reads the test format.
type recordDemuxer struct{ in *Input }

func (d *recordDemuxer) ReadPacket(p *avcodec.Packet) error {
	at := d.in.Reader.Tell()
	if err := d.in.Reader.ReadPacket(p, recordSize); err != nil {
		return err
	}
	if len(p.Data) < recordSize {
		p.Release()
		return io.EOF
	}
	p.Stream, p.Key, p.Position = int(p.Data[0]), p.Data[1] != 0, at
	p.PTS = int64(int32(binary.BigEndian.Uint32(p.Data[2:])))
	p.DTS = int64(int32(binary.BigEndian.Uint32(p.Data[6:])))
	return nil
}

// searchDemuxer is a recordDemuxer that also supports a binary search.
type searchDemuxer struct{ recordDemuxer }

func (d *searchDemuxer) ReadTime(s *Stream, position, limit int64) (at, time int64) {
	at = (position + recordSize - 1) / recordSize * recordSize
	if d.in.Reader.SeekTo(at) != nil {
		return at, avutil.NoTimestamp
	}
	for ; at < limit; at += recordSize {
		var p avcodec.Packet
		if d.ReadPacket(&p) != nil {
			break
		}
		stream, key, dts := p.Stream, p.Key, p.DTS
		if p.Release(); stream == s.Index && key {
			return at, dts
		}
	}
	return at, avutil.NoTimestamp
}

// recordFormat returns a demuxer for the test format.
//
// Parameters:
//   - streams: the number of video streams.
//   - search: true for a binary search, and false for the index.
func recordFormat(streams int, search bool) *DemuxerDescriptor {
	return &DemuxerDescriptor{
		Descriptor: Descriptor{Name: "records"}, GenericIndex: true,
		Open: func(in *Input, _ *avutil.Options) (Demuxer, error) {
			for range streams {
				in.AddStream(avcodec.Parameters{
					Type: avcodec.Video, ID: avcodec.VP9, Width: 2, Height: 2, PixelFormat: avutil.PixelFormatYUV420P,
				}, avutil.Rational{Num: 1, Den: 1000})
			}
			if search {
				return &searchDemuxer{recordDemuxer{in}}, nil
			}
			return &recordDemuxer{in}, nil
		},
	}
}

// openRecords opens packets in the test format.
//
// Parameters:
//   - t: the test.
//   - records: the packets.
//   - streams, search: refer to recordFormat.
//   - options: the options of the input.
func openRecords(t *testing.T, records []record, streams int, search bool, options map[string]string) *Input {
	t.Helper()
	in, err := NewInput(&testmedia.Memory{Data: recordFile(records)}, "test", InputOptions{Format: recordFormat(streams, search), Private: options})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// evenRecords makes a stream with a key frame in each group of 10 frames. The time between two frames is 40 ms.
//
// Parameters:
//   - frames: the number of frames.
func evenRecords(frames int) (records []record) {
	for i := range frames {
		records = append(records, record{key: i%10 == 0, pts: int32(40 * i), dts: int32(40 * i)})
	}
	return records
}

// TestStreamInfo checks the times and the rates that the program finds in the packets.
func TestStreamInfo(t *testing.T) {
	in := openRecords(t, evenRecords(100), 1, false, nil)
	defer in.Close()
	s := in.Streams[0]
	if in.InfoErr != nil {
		t.Error(in.InfoErr)
	}
	if want := (avutil.Rational{Num: 25, Den: 1}); s.AverageRate != want || s.BaseRate != want || s.GuessFrameRate() != want {
		t.Errorf("the rates are %v and %v, want %v", s.AverageRate, s.BaseRate, want)
	}
	if in.Start != 0 || s.Start != 0 {
		t.Errorf("the start is %d and %d", in.Start, s.Start)
	}
	var p avcodec.Packet
	for i := range 100 {
		if err := in.ReadPacket(&p); err != nil || p.DTS != int64(40*i) {
			t.Fatalf("packet %d: time %d, error %v", i, p.DTS, err)
		}
		p.Release()
	}
	if err := in.ReadPacket(&p); err != io.EOF {
		t.Errorf("the error at the end is %v", err)
	}
}

// TestSeek goes to times with the index and with a binary search.
func TestSeek(t *testing.T) {
	for _, search := range []bool{false, true} {
		in := openRecords(t, evenRecords(200), 1, search, nil)
		for _, test := range []struct {
			time  int64
			flags SeekFlags
			want  int64 // The time of the next packet, or -1 for an error.
		}{
			{1000, SeekBackward, 800},
			{1000, 0, 1200},
			{0, SeekBackward, 0},
			{7700, SeekBackward, 7600},
			{400, 0, 400},
			{3 * recordSize, SeekByte, 120},
		} {
			got := int64(-1)
			if err := in.Seek(in.Streams[0], test.time, test.flags); err == nil {
				var p avcodec.Packet
				if err := in.ReadPacket(&p); err != nil {
					t.Fatal(err)
				}
				got = p.DTS
				p.Release()
			}
			if got != test.want {
				t.Errorf("binary search %t: time %d with flags %d gives %d, want %d", search, test.time, test.flags, got, test.want)
			}
		}
		in.Close()
	}
}

// TestIndex adds entries in an incorrect order and finds them.
func TestIndex(t *testing.T) {
	var x Index
	for _, time := range []int64{30, 10, 20, 0, 40, 20} {
		x.Add(IndexEntry{Time: time, Position: time * 2, Key: time != 20})
	}
	if !slices.IsSortedFunc(x, func(a, b IndexEntry) int { return int(a.Time - b.Time) }) || len(x) != 5 {
		t.Fatalf("the index is %v", x)
	}
	for _, test := range []struct {
		time  int64
		flags SeekFlags
		want  int
	}{
		{20, 0, 3}, {20, SeekBackward, 1}, {20, SeekAny, 2}, {25, SeekBackward | SeekAny, 2}, {41, 0, -1}, {-1, SeekBackward, -1}, {99, SeekBackward, 4},
	} {
		if got := x.Search(test.time, test.flags); got != test.want {
			t.Errorf("time %d with flags %d: got %d, want %d", test.time, test.flags, got, test.want)
		}
	}
	x.reduce(5)
	if len(x) != 3 || x[1].Time != 20 {
		t.Errorf("the reduced index is %v", x)
	}
	if x.Add(IndexEntry{Time: avutil.NoTimestamp}) != -1 {
		t.Error("the index accepts an entry without a time")
	}
}

// listMuxer writes the stream and the times of each packet as text.
type listMuxer struct{ *RawMuxer }

func (m listMuxer) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Printf("%d:%d/%d ", p.Stream, p.PTS, p.DTS)
	return nil
}

// TestInterleave writes packets of two streams and checks their order and their times.
func TestInterleave(t *testing.T) {
	packets := []record{{0, true, 0, -40}, {0, false, 80, 0}, {0, false, 40, 40}, {1, true, 0, 0}, {1, true, 30, 30}, {0, false, 120, 80}, {1, true, 60, 60}}
	for _, test := range []struct {
		format  MuxerDescriptor
		options map[string]string
		want    string
	}{
		{MuxerDescriptor{}, nil, "0:40/0 0:120/40 1:40/40 1:70/70 0:80/80 1:100/100 0:160/120"},
		{MuxerDescriptor{NegativeTimes: true}, nil, "0:0/-40 0:80/0 1:0/0 1:30/30 0:40/40 1:60/60 0:120/80"},
		{MuxerDescriptor{NegativeTimes: true}, map[string]string{"avoid_negative_ts": "make_zero"},
			"0:40/0 0:120/40 1:40/40 1:70/70 0:80/80 1:100/100 0:160/120"},
		{MuxerDescriptor{NegativeTimes: true}, map[string]string{"output_ts_offset": "1"},
			"0:1000/960 0:1080/1000 1:1000/1000 1:1030/1030 0:1040/1040 1:1060/1060 0:1120/1080"},
	} {
		test.format.Name = "list"
		test.format.VariableRate = true
		test.format.New = func(out *Output, _ *avutil.Options) (Muxer, error) { return listMuxer{&RawMuxer{out}}, nil }
		file := &testmedia.Memory{}
		out := NewOutput(file, &test.format)
		for range 2 {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.RawVideo, Width: 2, Height: 2}, avutil.Rational{Num: 1, Den: 1000})
		}
		if err := out.WriteHeader(test.options); err != nil {
			t.Fatal(err)
		}
		for _, r := range packets {
			p := avcodec.Packet{Data: []byte{1}, Stream: r.stream, Key: r.key, PTS: int64(r.pts), DTS: int64(r.dts), Duration: 30, Position: -1}
			if err := out.WritePacket(&p); err != nil {
				t.Fatal(err)
			}
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(file.Data)); got != test.want {
			t.Errorf("negative times %t, options %v:\n got %s\nwant %s", test.format.NegativeTimes, test.options, got, test.want)
		}
	}
}

// TestIncorrectTimes checks that the output rejects times that go backward.
func TestIncorrectTimes(t *testing.T) {
	out := NewOutput(&testmedia.Memory{}, &MuxerDescriptor{Descriptor: Descriptor{Name: "raw"}, New: NewRawMuxer})
	out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.RawVideo, Width: 2, Height: 2}, avutil.Rational{Num: 1, Den: 1000})
	if err := out.WriteHeader(nil); err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for i, test := range []struct {
		pts, dts int64
		ok       bool
	}{{10, 10, true}, {20, 5, false}, {5, 20, false}, {20, 20, true}, {20, 20, false}} {
		p := avcodec.Packet{Data: []byte{1}, Key: true, PTS: test.pts, DTS: test.dts, Position: -1}
		if err := out.WritePacket(&p); (err == nil) != test.ok {
			t.Errorf("packet %d: the error is %v", i, err)
		}
	}
}

// TestDispositions reads sets of dispositions.
func TestDispositions(t *testing.T) {
	for text, want := range map[string]Disposition{
		"default+forced": DispositionDefault | DispositionForced, "-default": DispositionDub, "+forced": DispositionDefault | DispositionDub | DispositionForced, "0": 0,
	} {
		if got, err := ParseDisposition(text, DispositionDefault|DispositionDub); err != nil || got != want {
			t.Errorf("%q: got %d and error %v, want %d", text, got, err, want)
		}
	}
	if _, err := ParseDisposition("incorrect", 0); err == nil {
		t.Error("an incorrect name gives no error")
	}
}

// FuzzInput reads packets with all possible times, and goes to times in the file.
func FuzzInput(f *testing.F) {
	f.Add(recordFile(evenRecords(30)), int64(500))
	f.Add(recordFile([]record{{1, true, math.MaxInt32, math.MinInt32}, {0, false, 0, math.MaxInt32}, {1, false, math.MinInt32, 5}}), int64(-1))
	f.Fuzz(func(t *testing.T, data []byte, time int64) {
		for i := 0; i < len(data); i += recordSize {
			data[i] &= 1
		}
		for _, search := range []bool{false, true} {
			in, err := NewInput(&testmedia.Memory{Data: slices.Clone(data)}, "test", InputOptions{Format: recordFormat(2, search)})
			if err != nil {
				continue
			}
			for range 2 {
				for {
					var p avcodec.Packet
					if in.ReadPacket(&p) != nil {
						break
					}
					p.Release()
				}
				in.SeekTo(time)
			}
			in.Close()
		}
	})
}

// BenchmarkReadPacket measures the work that the program does for each packet of a demuxer.
func BenchmarkReadPacket(b *testing.B) {
	data := recordFile(evenRecords(10000))
	b.ReportAllocs()
	for b.Loop() {
		in, err := NewInput(&testmedia.Memory{Data: data}, "test", InputOptions{Format: recordFormat(1, false)})
		if err != nil {
			b.Fatal(err)
		}
		n := 0
		for {
			var p avcodec.Packet
			if in.ReadPacket(&p) != nil {
				break
			}
			p.Release()
			n++
		}
		if in.Close(); n != 10000 {
			b.Fatal(fmt.Errorf("the input has %d packets", n))
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/10000, "ns/packet")
}

// TestNumberedAddress makes the names of the files in a sequence.
func TestNumberedAddress(t *testing.T) {
	for _, c := range []struct {
		pattern string
		number  int64
		want    string // Empty if the pattern is not correct.
	}{
		{"a%d.chk", 5, "a5.chk"}, {"a%03d%%", 5, "a005%"}, {"%2d", 123, "123"}, {"%03d", -5, "-005"}, {"a", 1, ""},
		{"%d%d", 1, ""}, {"%", 1, ""}, {"%5", 1, ""}, {"%s", 1, ""}, {"%99999999999d", 1, ""},
	} {
		got, err := NumberedAddress(c.pattern, c.number)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: got %q and %v, want %q", c.pattern, got, err, c.want)
		}
	}
}

// TestLine reads lines of text with different ends.
func TestLine(t *testing.T) {
	r := NewMemoryReader([]byte("one\ntwo\r\nthree\rfour\x00a long line\nend"))
	for _, want := range []string{"one\n", "two\r", "three\r", "four", "a long", "end", ""} {
		if got := r.Line(6); got != want {
			t.Errorf("got the line %q, want %q", got, want)
		}
	}
	if !r.EOF() {
		t.Error("the reader is not at the end")
	}
}
