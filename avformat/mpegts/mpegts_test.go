// Tests of MPEG transport streams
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

package mpegts_test

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files lists the files in testdata. FFmpeg made them. The file damaged.ts is a copy of programs.ts with errors and with
// packets of 204 bytes.
var files = []string{"programs.ts", "disc.m2ts", "h264.ts", "hevc.ts", "damaged.ts"}

// TestRead compares the results with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, name := range files {
		formattest.CheckReference(t, "", name)
	}
}

// TestWrite copies the files with different options. FFmpeg writes files with the same checksum for the command
//
//	ffmpeg -copyts -i FILE -map 0 -c copy -bitexact -muxpreload 0 OPTIONS copy.ts
func TestWrite(t *testing.T) {
	for _, c := range []struct {
		name    string
		options map[string]string
		sums    [4]string // For the files in the same order as in the list.
	}{
		{"no options", nil, [4]string{"b95be6d6843b0a65", "38b781500178b6d8", "1ea30c347d7a9ebb", "97547d1bdc63e6b9"}},
		{"a constant bit rate", map[string]string{"muxrate": "1000000"}, [4]string{"1d4928fc434541c3", "4a4607f77d9bd40d", "8387af649672bb29", "eec6b4db00527863"}},
		{"a clock with its own packets", map[string]string{"mpegts_pcr_pid": "100", "muxrate": "700000"}, [4]string{"45f523fb5712eb30", "4065dd97050ec7b2", "036c90b1fdd2dc9a", "f3dd73a46f0c9a9c"}},
		{"a disc", map[string]string{"mpegts_m2ts_mode": "1", "muxrate": "2000000"}, [4]string{"8b48ff31fcc1f809", "67799494802b4195", "f3eb86438baed84c", "d76fe0caa5ee3b48"}},
		{"all flags", map[string]string{"mpegts_flags": "nit+system_b+initial_discontinuity+pat_pmt_at_frames+omit_rai+resend_headers"}, [4]string{"20d03f15cdf3d483", "f57830f7189b71e7", "ee18daa4041dff9d", "f315903a61b73254"}},
		{"times", map[string]string{"pcr_period": "30", "pat_period": "0.05", "sdt_period": "0.2", "mpegts_copyts": "1"}, [4]string{"6415ae3f65477417", "99923c6defd56a95", "ea346e430a9838b5", "16e155733e4663ef"}},
	} {
		for i, sum := range c.sums {
			in, packets := formattest.Read(t, "", formattest.Load(t, files[i]), nil)
			options := map[string]string{"max_delay": "700000"} // The usual value of the command.
			maps.Copy(options, c.options)
			got := sha1.Sum(formattest.Write(t, "mpegts", formattest.Copy(in, packets, options)))
			if hex.EncodeToString(got[:8]) != sum {
				t.Errorf("%s with the options for %s: the file is different", files[i], c.name)
			}
		}
	}
}

// special returns a file with the types of streams that need additional data in the tables or in the packets.
//
// Parameters:
//   - count: the number of packets in each stream.
//   - size: the size of the packets.
func special(count, size int) formattest.File {
	noise := testmedia.Noise(size)
	streams := []struct {
		parameters avcodec.Parameters
		start      string // The first bytes of each packet.
	}{
		{avcodec.Parameters{
			Type: avcodec.Audio, ID: avcodec.Opus, SampleRate: 48000, Layout: avutil.Stereo,
			Extradata: []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"), InitialPadding: 312,
		}, "\x78"},
		{avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.DVBTeletext, Extradata: []byte{0x11, 0x23}}, "\x10\x02\x2C"},
		{avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, "\x06\x0E\x2B\x34"},
		{avcodec.Parameters{Type: avcodec.Data, ID: "timed_id3"}, "ID3\x04\x00\x00\x00\x00\x00\x00"},
	}
	var f formattest.File
	f.Setup = func(out *avformat.Output) {
		for _, s := range streams {
			stream := out.AddStream(s.parameters, avutil.Rational{Num: 1, Den: 48000})
			stream.Metadata.Set("language", "deu")
		}
		out.Metadata.Set("service_name", "Ä")
	}
	for i := range count {
		for stream, s := range streams {
			data := append([]byte(s.start), noise[:size*(i+1)/count]...)
			time := int64(i) * 960
			f.Packets = append(f.Packets, avcodec.Packet{Stream: stream, Data: data, PTS: time, DTS: time, Duration: 960, Key: true})
		}
	}
	return f
}

// TestSpecialStreams writes and reads streams that are not in testdata.
func TestSpecialStreams(t *testing.T) {
	for _, options := range []map[string]string{nil, {"muxrate": "2000000"}} {
		f := special(20, 400)
		f.Options = options
		in, packets := formattest.Read(t, "mpegts", formattest.Write(t, "mpegts", f), nil)
		if name, _ := in.Programs[0].Metadata.Get("service_name"); name != "Ä" {
			t.Errorf("the name of the program is %q", name)
		}
		got := make([][]byte, len(in.Streams))
		want := make([][]byte, len(in.Streams))
		for _, p := range packets {
			got[p.Stream] = append(got[p.Stream], p.Data...)
		}
		for _, p := range f.Packets {
			want[p.Stream] = append(want[p.Stream], p.Data...)
		}
		for i, id := range []avcodec.ID{avcodec.Opus, avcodec.DVBTeletext, "klv", "timed_id3"} {
			if in.Streams[i].ID != id {
				t.Errorf("stream %d has the codec %s, want %s", i, in.Streams[i].ID, id)
			}
			// The Opus packets keep their additional header until a parser removes it.
			if id != avcodec.Opus && !bytes.Equal(got[i], want[i]) {
				t.Errorf("the data of the codec %s is different", id)
			}
		}
		if extra := in.Streams[1].Extradata; string(extra) != "\x11\x23" {
			t.Errorf("the extradata of the teletext is %x", extra)
		}
	}
}

// TestWriteErrors gives the muxer values that are not correct.
func TestWriteErrors(t *testing.T) {
	format, err := avformat.MuxerByName("mpegts")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		codes   []int
		title   string
		options map[string]string
	}{
		{"two streams with one number", []int{300, 300}, "", nil},
		{"the number of the program", []int{0x1000}, "", nil},
		{"a large number", []int{0x1FFF}, "", nil},
		{"a long name", []int{0}, string(make([]byte, 256)), nil},
		{"the number of the clock", []int{0}, "", map[string]string{"mpegts_pcr_pid": "3"}},
	} {
		out := avformat.NewOutput(nil, format)
		for _, code := range c.codes {
			out.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, avutil.Rational{Num: 1, Den: 1000}).Code = code
		}
		out.Metadata.Set("title", c.title)
		if out.WriteHeader(c.options) == nil {
			t.Errorf("%s: no error", c.name)
		}
	}
}

// TestSeek goes to a time and reads the next packet of the video.
func TestSeek(t *testing.T) {
	f := formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: "s302m", SampleRate: 48000, Layout: avutil.Stereo},
				avutil.Rational{Num: 1, Den: 100})
		},
		Packets: formattest.Packets(0, 1000, 10, func(int) ([]byte, bool) { return testmedia.Noise(1000), true }),
	}
	in, packets := formattest.Read(t, "mpegts", formattest.Write(t, "mpegts", f), nil)
	for _, i := range []int{500, 20, 990, 0} {
		if err := in.Seek(in.Streams[0], packets[i].DTS+1, avformat.SeekBackward); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			t.Fatal(err)
		}
		if p.DTS > packets[i].DTS || p.DTS < packets[max(i-20, 0)].DTS {
			t.Errorf("a seek to %d gives the time %d", packets[i].DTS, p.DTS)
		}
	}
}

// TestRaw reads the transport packets without the streams in them.
func TestRaw(t *testing.T) {
	data := formattest.Load(t, "h264.ts")
	in, packets := formattest.Read(t, "mpegtsraw", data, map[string]string{"compute_pcr": "1"})
	if len(packets) != len(data)/188 || !bytes.Equal(packets[3].Data, data[3*188:4*188]) {
		t.Fatalf("got %d packets", len(packets))
	}
	// The option muxrate of the file is 200 kbit/s.
	if rate := in.Streams[0].BitRate; rate != 200_000 {
		t.Errorf("the bit rate is %d", rate)
	}
	const packetTime = 188 * 8 * 27_000_000 / 200_000
	if d := packets[9].PTS - packets[8].PTS; d != packetTime {
		t.Errorf("the duration of a packet is %d, want %d", d, packetTime)
	}
}

// repair corrects the checksums of the sections that fit in one packet.
//
// Parameters:
//   - data: the file.
func repair(data []byte) {
	for ; len(data) >= 188; data = data[188:] {
		if data[0] != 0x47 || data[1]&0x40 == 0 || data[3]&0x30 != 0x10 || data[4] != 0 || data[5] == 0 && data[6] == 0 {
			continue
		}
		section := data[5:188]
		size := int(binary.BigEndian.Uint16(section[1:])&0xFFF) + 3
		if size > 4 && size <= len(section) {
			binary.BigEndian.PutUint32(section[size-4:], crc.IEEE32.Update(0xFFFFFFFF, section[:size-4]))
		}
	}
}

// section returns a packet with a section. Use the function [repair] to set the checksum.
//
// Parameters:
//   - pid: the number of the packet.
//   - table: the number of the table.
//   - body: the contents after the header.
func section(pid uint16, table byte, body []byte) []byte {
	p := append([]byte{0x47, 0x40 | byte(pid>>8), byte(pid), 0x10, 0, table, 0xB0, byte(len(body) + 9), 0, 1, 0xC1, 0, 0}, body...)
	return append(p, bytes.Repeat([]byte{0xFF}, 188-len(p))...)
}

// TestGroups reads tables with descriptors that connect two streams.
func TestGroups(t *testing.T) {
	for _, c := range []struct{ program, streams, want string }{
		{ // The streams 0x100 and 0x101 have the LCEVC number 9.
			"", "\x1B\xE1\x00\xF0\x05\x3F\x03\x18\x01\x09" + "\x36\xE1\x01\xF0\x04\x3F\x02\x17\x09",
			"9 LCEVC (Split video and enhancement) {Kind:0 Enhancement:1 Width:0 Height:0}, disposition 0, entries 256 257\n",
		},
		{ // The enhancement layer of Dolby Vision refers to the stream 0x100.
			"", "\x06\xE1\x01\xF0\x0F\x05\x04HEVC\xB0\x07\x01\x00\x0E\x0E\x08\x00\x00" + "\x24\xE1\x00\xF0\x00",
			"257 Dolby Vision (Split base and enhancement layer) {Kind:1 Enhancement:1 Width:0 Height:0}, disposition 0, entries 256 257\n",
		},
		{ // A Blu-ray disc has constant numbers for the layers.
			"\x05\x04HDMV", "\x24\xF0\x15\xF0\x00" + "\x24\xF0\x11\xF0\x00",
			"4117 Dolby Vision (Split base and enhancement layer) {Kind:1 Enhancement:1 Width:0 Height:0}, disposition 0, entries 4113 4117\n",
		},
	} {
		programs := section(0, 0, []byte{0, 1, 0xFF, 0})
		table := append([]byte{0xE1, 0, 0xF0, byte(len(c.program))}, c.program+c.streams...)
		file := bytes.Repeat(append(programs, section(0x1F00, 2, table)...), 4)
		repair(file)
		in, _ := formattest.Read(t, "mpegts", file, nil)
		if got := formattest.DescribeGroups(in); got != c.want {
			t.Errorf("got\n%swant\n%s", got, c.want)
		}
	}
}

// TestCableTables reads the subtitles and the alerts of American television. FFmpeg does not support them.
func TestCableTables(t *testing.T) {
	const registration = "\x05\x04GA94"
	table := append([]byte{0xFF, 0xFF, 0xF0, byte(len(registration))}, registration+"\x82\xE1\x01\xF0\x00"...)
	// The subtitle has the time 0x00015F90, which is one second. The fields of the header are a part of the message.
	subtitle := section(0x101, 0xC6, []byte("\x00\x01\x5F\x90\x10\x10\x00\x00"))
	copy(subtitle[8:], "\x00eng\x80")
	alert := func(priority byte) []byte {
		body := "\x00\x00\x01EAS\x03TOR\x02No\x1E\x00\x00\x00\x00\x00\x1E\x00" + string(priority) + "\x00\x00\x00\x00\x00\x00\x00\x00" +
			"\x00\x0D\x01eng\x01\x00\x00\x05Storm"
		return section(0x1FFB, 0xD8, []byte(body))
	}
	file := slices.Concat(section(0, 0, []byte{0, 1, 0xFF, 0}), section(0x1F00, 2, table), subtitle, alert(3), alert(11), alert(11))
	repair(file)
	in, packets := formattest.Read(t, "mpegts", file, nil)
	if len(in.Streams) != 2 || in.Streams[0].ID != "scte_27" || in.Streams[1].ID != "scte_18" || len(packets) != 2 {
		t.Fatalf("got %d streams and %d packets", len(in.Streams), len(packets))
	}
	if p := packets[0]; p.PTS != 90000 || p.Data[0] != 0xC6 {
		t.Errorf("the subtitle is at %d", p.PTS)
	}
	if p := packets[1]; p.Duration != 30*90000 || !bytes.HasSuffix(p.Data, []byte("Storm")) {
		t.Errorf("the alert has the duration %d and the data %q", p.Duration, p.Data)
	}
}

// TestWriteGroup writes a video stream with an LCEVC stream, and reads the group from the file.
func TestWriteGroup(t *testing.T) {
	setup := func(streams int) func(out *avformat.Output) {
		return func(out *avformat.Output) {
			group := &avformat.StreamGroup{Parameters: &avformat.LayeredVideo{Kind: avformat.LayerLCEVC, Enhancement: 1}}
			for i := range streams {
				id := []avcodec.ID{avcodec.H264, avcodec.LCEVC}[min(i, 1)]
				s := out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id}, avutil.Rational{Num: 1, Den: 90000})
				group.Entries = append(group.Entries, avformat.GroupEntry{Stream: s})
			}
			out.Groups = append(out.Groups, group)
		}
	}
	f := formattest.File{Setup: setup(2)}
	for i, start := range []string{"\x00\x00\x00\x01\x65", "\x00\x00\x00\x01\x7B\xFF"} {
		f.Packets = append(f.Packets, avcodec.Packet{Stream: i, Data: append([]byte(start), testmedia.Noise(50)...), Key: true, Duration: 3600})
	}
	in, _ := formattest.Read(t, "mpegts", formattest.Write(t, "mpegts", f), nil)
	const want = "0 LCEVC (Split video and enhancement) {Kind:0 Enhancement:1 Width:0 Height:0}, disposition 0, entries 256 257\n"
	if got := formattest.DescribeGroups(in); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}

	descriptor, err := avformat.MuxerByName("mpegts")
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(&testmedia.Memory{}, descriptor)
	setup(3)(out)
	if err := out.WriteHeader(nil); err == nil {
		t.Error("there is no error for a group with three streams")
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	formattest.Damage(t, "mpegts", formattest.Load(t, "programs.ts"), repair)
	formattest.Damage(t, "mpegts", formattest.Write(t, "mpegts", special(5, 200)), repair)
	formattest.Damage(t, "mpegtsraw", formattest.Load(t, "h264.ts"), nil)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "mpegts", repair, formattest.Load(f, "programs.ts"), formattest.Load(f, "disc.m2ts"),
		formattest.Write(f, "mpegts", special(3, 200)))
}

// largeFile returns a file with a video stream of about 10 Mbit/s and an audio stream.
//
// Parameters:
//   - b: the test.
func largeFile(b *testing.B) formattest.File {
	in, packets := formattest.Read(b, "mpegts", formattest.Load(b, "programs.ts"), nil)
	var large []*avcodec.Packet
	for i := range int64(100) {
		for _, p := range packets {
			next := avcodec.Packet{Stream: p.Stream, Data: p.Data, Duration: p.Duration, Key: p.Key}
			next.PTS, next.DTS = p.PTS+i*200_000, p.DTS+i*200_000
			if p.Stream == 0 {
				next.Data = append(bytes.Clone(p.Data), bytes.Repeat([]byte{0x5A, 0xC3, 0x99, 0}, 12_500)...)
			}
			large = append(large, &next)
		}
	}
	return formattest.Copy(in, large, map[string]string{"max_delay": "700000"})
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "mpegts", formattest.Write(b, "mpegts", largeFile(b)))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	f := largeFile(b)
	b.ReportAllocs()
	for b.Loop() {
		b.SetBytes(int64(len(formattest.Write(b, "mpegts", f))))
	}
}
