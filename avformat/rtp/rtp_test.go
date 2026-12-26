// Tests for RTP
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

package rtp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/rtsptest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// sample is a stream for the tests.
type sample struct {
	avcodec.Parameters
	rate     int // The number of time units in one second.
	duration int64
	data     func(noise []byte, i int) ([]byte, bool) // It returns the contents of a packet, and tells if it is a key frame.
}

// fixed returns a function that makes packets with equal sizes.
//
// Parameters:
//   - size: the number of bytes.
//   - start: the first bytes of each packet.
func fixed(size int, start ...byte) func([]byte, int) ([]byte, bool) {
	return func(noise []byte, i int) ([]byte, bool) {
		data := slices.Clone(noise[i*7:][:size])
		copy(data, start)
		return data, true
	}
}

// frames returns a function that makes video frames with different sizes. A bit of the first byte is different in key frames.
//
// Parameters:
//   - first: the first byte of a key frame.
//   - other: the first byte of the other frames.
func frames(first, other byte) func([]byte, int) ([]byte, bool) {
	return func(noise []byte, i int) ([]byte, bool) {
		data := slices.Clone(noise[i*7:][:50+i*300])
		isKey := i%10 == 0
		if data[0] = other; isKey {
			data[0] = first
		}
		return data, isKey
	}
}

// units makes pictures with NAL units. Some units are small, thus several fit in one packet, and some need several packets.
//
// Parameters:
//   - header: the size of the header of a unit.
//   - key, other: the types of the units, as the first byte.
func units(header int, key, other byte) func([]byte, int) ([]byte, bool) {
	return func(noise []byte, i int) ([]byte, bool) {
		var data []byte
		isKey := i%10 == 0
		for j, size := range []int{20, 40, 100 + i*200} {
			unit := bytes.ReplaceAll(noise[i*31+j*7:][:size], []byte{0}, []byte{1})
			if unit[0] = other; isKey {
				unit[0] = key
			}
			if header > 1 {
				unit[1] = 1
			}
			data = append(append(data, 0, 0, 0, 1), unit...)
		}
		return data, isKey
	}
}

// audio returns the parameters of an audio stream.
//
// Parameters:
//   - id: the codec.
//   - rate: the sample rate.
//   - channels: the number of channels.
func audio(id avcodec.ID, rate, channels int) avcodec.Parameters {
	return avcodec.Parameters{ID: id, Type: avcodec.Audio, SampleRate: rate, Layout: avutil.DefaultLayout(channels)}
}

// video returns the parameters of a video stream.
//
// Parameters:
//   - id: the codec.
func video(id avcodec.ID) avcodec.Parameters {
	return avcodec.Parameters{ID: id, Type: avcodec.Video, Width: 64, Height: 48}
}

// samples returns streams with different codecs.
func samples() map[string]sample {
	const videoRate, frameTime = 90000, 3600
	lowBitRate := audio("ilbc", 8000, 1)
	lowBitRate.BlockAlign = 38
	return map[string]sample{
		"L16":   {audio("pcm_s16be", 48000, 2), 48000, 256, fixed(1024)},
		"L24":   {audio("pcm_s24be", 48000, 2), 48000, 128, fixed(768)},
		"PCMU":  {audio(avcodec.PCMMulaw, 8000, 1), 8000, 160, fixed(160)},
		"opus":  {audio(avcodec.Opus, 48000, 2), 48000, 960, fixed(200)},
		"speex": {audio("speex", 8000, 1), 8000, 160, fixed(38)},
		"AMR":   {audio("amr_nb", 8000, 1), 8000, 160, fixed(32, 0x3C)},
		"iLBC":  {lowBitRate, 8000, 160, fixed(38)},
		"VP8":   {video(avcodec.VP8), videoRate, frameTime, frames(0x10, 0x11)},
		"VP9":   {video(avcodec.VP9), videoRate, frameTime, frames(0x82, 0x86)},
		"H264":  {video(avcodec.H264), videoRate, frameTime, units(1, 0x65, 0x41)},
		"H265":  {video(avcodec.HEVC), videoRate, frameTime, units(2, 19<<1, 1<<1)},
	}
}

// packetCount is the number of packets in each stream.
const packetCount = 25

// packets returns the packets of a stream.
func (s *sample) packets() []avcodec.Packet {
	noise := testmedia.Noise(1 << 14)
	return formattest.Packets(0, packetCount, s.duration, func(i int) ([]byte, bool) { return s.data(noise, i) })
}

// send returns the RTP packets of a stream, and the number of time units in one second.
//
// Parameters:
//   - tb: the test.
func (s *sample) send(tb testing.TB) ([][]byte, *rtsptest.Server) {
	server := new(rtsptest.Server)
	stream := &avformat.Stream{Parameters: s.Parameters, TimeBase: avutil.Rational{Num: 1, Den: s.rate}}
	server.Record(tb, []*avformat.Stream{stream}, s.packets())
	return server.Tracks[0].Packets, server
}

// check compares received packets with the stream.
//
// Parameters:
//   - t: the test.
//   - got: the packets.
//   - lost: the numbers of the packets that must be missing.
func (s *sample) check(t *testing.T, got []*avcodec.Packet, lost ...int) {
	t.Helper()
	want := s.packets()
	for i := len(lost) - 1; i >= 0; i-- {
		want = slices.Delete(want, lost[i], lost[i]+1)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d packets, want %d", len(got), len(want))
	}
	for i, p := range got {
		if w := &want[i]; p.PTS != w.PTS || !bytes.Equal(p.Data, w.Data) {
			t.Fatalf("packet %d: got %d bytes at %d, want %d bytes at %d", i, len(p.Data), p.PTS, len(w.Data), w.PTS)
		}
	}
}

// join puts consecutive packets with the same time together. The receivers of H.264 and H.265 make one packet from each unit of a picture.
//
// Parameters:
//   - packets: the packets. The function changes them.
func join(packets []*avcodec.Packet) (joined []*avcodec.Packet) {
	for _, p := range packets {
		if n := len(joined); n > 0 && (p.PTS == avutil.NoTimestamp || p.PTS == joined[n-1].PTS) {
			joined[n-1].Data = append(joined[n-1].Data, p.Data...)
			continue
		}
		joined = append(joined, p)
	}
	return joined
}

// receive reads all packets of a server.
//
// Parameters:
//   - t: the test.
//   - server: the server.
func receive(t *testing.T, server *rtsptest.Server) []*avcodec.Packet {
	t.Helper()
	in, err := avformat.OpenInput(rtsptest.Start(t, server).Address(), avformat.InputOptions{
		Private: map[string]string{"rtsp_transport": "tcp"}, HeaderOnly: true, Context: nettest.Context(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	for _, s := range in.Streams {
		s.Parsing = 0 // Compare the packets of the receiver.
	}
	var packets []*avcodec.Packet
	for {
		p := new(avcodec.Packet)
		if err := in.ReadPacket(p); errors.Is(err, io.EOF) {
			return packets
		} else if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, p)
	}
}

// TestRoundTrip sends and receives a stream in each payload format.
func TestRoundTrip(t *testing.T) {
	for name, s := range samples() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			packets, server := s.send(t)
			for i, p := range packets {
				if number := binary.BigEndian.Uint16(p[2:]) - binary.BigEndian.Uint16(packets[0][2:]); int(number) != i {
					t.Fatalf("packet %d has the number %d", i, number)
				}
			}
			if name != "PCMU" && !strings.Contains(strings.ToLower(server.Description), " "+strings.ToLower(name)+"/") {
				t.Errorf("the description does not have the format %s:\n%s", name, server.Description)
			}
			s.check(t, join(receive(t, server)))
		})
	}
}

// newReceiver makes a receiver without a connection.
//
// Parameters:
//   - tb: the test.
//   - format: the format.
//   - queueSize: refer to [rtp.NewReceiver].
func newReceiver(tb testing.TB, format rtp.Format, queueSize int) *rtp.Receiver {
	tb.Helper()
	r, err := rtp.NewReceiver(&avformat.Input{Warn: func(string) {}}, format, queueSize)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

// ready returns all complete packets.
//
// Parameters:
//   - r: the receiver.
func ready(r *rtp.Receiver) []*avcodec.Packet {
	var packets []*avcodec.Packet
	for p := r.Next(); p != nil; p = r.Next() {
		packets = append(packets, p)
	}
	return packets
}

// vp8Format is the format of the sample with VP8.
var vp8Format = rtp.Format{Type: avcodec.Video, Number: rtp.FirstDynamic, Name: "VP8", Rate: 90000}

// TestOrder receives packets in an incorrect order, and packets two times.
func TestOrder(t *testing.T) {
	s := samples()["VP8"]
	packets, _ := s.send(t)
	const queueSize = 10
	r := newReceiver(t, vp8Format, queueSize)
	r.Receive(packets[0])
	for i := 1; i < len(packets); i += 3 {
		group := slices.Clone(packets[i:min(i+3, len(packets))])
		slices.Reverse(group)
		for _, p := range group {
			r.Receive(p)
			r.Receive(p)
		}
	}
	s.check(t, ready(r))
}

// TestLoss receives a stream without one of its packets.
func TestLoss(t *testing.T) {
	s := samples()["opus"]
	packets, _ := s.send(t)
	const queueSize, missing = 100, 5
	r := newReceiver(t, rtp.Format{Type: avcodec.Audio, Number: rtp.FirstDynamic + 1, Name: "opus", Rate: 48000, Channels: 2}, queueSize)
	for i, p := range packets {
		if i != missing {
			r.Receive(p)
		}
	}
	early := ready(r)
	if len(early) != missing || r.WaitsSince().IsZero() {
		t.Errorf("got %d packets before the missing packet, want %d", len(early), missing)
	}
	message := r.Feedback()
	const headerSize = 12
	if len(message) != headerSize+4 || binary.BigEndian.Uint16(message[headerSize:]) != binary.BigEndian.Uint16(packets[missing][2:]) {
		t.Errorf("the message about the missing packet is % x", message)
	}
	r.SkipMissing()
	s.check(t, append(early, ready(r)...), missing)

	// A video must continue with a complete frame.
	s = samples()["VP8"]
	packets, _ = s.send(t)
	r = newReceiver(t, vp8Format, 0)
	const lostFrame = 13
	frame := 0
	for _, p := range packets {
		const lastOfFrame = 0x80
		if frame != lostFrame {
			r.Receive(p)
		}
		if p[1]&lastOfFrame != 0 {
			frame++
		}
	}
	// The next key frame is number 20.
	s.check(t, ready(r), 13, 14, 15, 16, 17, 18, 19)
}

// TestMissing checks the message about several missing packets.
func TestMissing(t *testing.T) {
	const queueSize, first = 100, 65530 // The numbers start at zero again.
	r := newReceiver(t, vp8Format, queueSize)
	for i := range 60 {
		if i == 5 || i == 6 || i == 9 || i == 21 || i == 22 || i == 50 {
			continue
		}
		packet := binary.BigEndian.AppendUint16([]byte{0x80, rtp.FirstDynamic}, uint16(first+i))
		packet = append(packet, 0, 0, 0, 0, 0, 0, 0, 7, 0x10, 0)
		r.Receive(packet)
	}
	want := []byte{0x81, 205, 0, 5, 0, 0, 0, 8, 0, 0, 0, 7,
		0xFF, 0xFF, 0x80, 0x09, // 5, and the bits for 6, 9 and 21.
		0, 16, 0, 0, 0, 44, 0, 0}
	if got := r.Feedback(); !bytes.HasSuffix(got, want) {
		t.Errorf("the message is % x, want % x", got, want)
	}
	if r.Feedback() != nil {
		t.Error("the second message is too early")
	}
}

// TestLayers receives VP9 packets with the fields for layers and references. Refer to RFC 9628.
func TestLayers(t *testing.T) {
	for name, header := range map[string][]byte{
		"layers":     {0x80 | 0x20 | 0x0C, 5, 0x10, 77},
		"flexible":   {0x80 | 0x20 | 0x10 | 0x0C, 0x85, 1, 0x10},
		"references": {0x80 | 0x40 | 0x20 | 0x10 | 0x0C, 5, 0x10, 3, 5, 6},
		"reference":  {0x80 | 0x40 | 0x10 | 0x0C, 5, 2},
	} {
		r := newReceiver(t, rtp.Format{Type: avcodec.Video, Number: rtp.FirstDynamic, Name: "VP9", Rate: 90000}, 0)
		packet := append([]byte{0x80, 0x80 | rtp.FirstDynamic, 0, 1, 0, 0, 0, 0, 0, 0, 0, 7}, header...)
		r.Receive(append(packet, "frame"...))
		if got := ready(r); len(got) != 1 || string(got[0].Data) != "frame" {
			t.Errorf("%s: got %d packets", name, len(got))
		}
	}
}

// TestReport examines the report about the quality of the connection.
func TestReport(t *testing.T) {
	s := samples()["L16"]
	packets, _ := s.send(t)
	r := newReceiver(t, rtp.Format{Type: avcodec.Audio, Number: rtp.FirstDynamic + 1, Name: "L16", Rate: 48000, Channels: 2}, 0)
	received := 0
	for i, p := range packets {
		if i%4 != 3 {
			r.Receive(p)
			received++
		}
	}
	const enough = 1 << 20
	if r.Report(10) != nil {
		t.Error("got a report after a small number of bytes")
	}
	b := r.Report(enough)
	if len(b) < 32 || !rtp.IsReport(b) || !bytes.Equal(b[8:12], packets[0][8:12]) {
		t.Fatalf("got the report % x", b)
	}
	// The receiver does not know about a packet that is missing at the end.
	expected := len(packets)
	if len(packets)%4 == 0 {
		expected--
	}
	if lost := int(b[13])<<16 | int(b[14])<<8 | int(b[15]); lost != expected-received {
		t.Errorf("got %d lost packets, want %d", lost, expected-received)
	}
	if highest := binary.BigEndian.Uint16(b[18:]); highest != binary.BigEndian.Uint16(packets[expected-1][2:]) {
		t.Errorf("got the highest number %d", highest)
	}
}

// TestCipher decrypts the packets of the test in FFmpeg, and encrypts them again.
func TestCipher(t *testing.T) {
	const (
		key     = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmn"
		media   = "80e012341234567812345678" + "626976cac5"
		control = "81c9000712345678"
	)
	for suite, texts := range map[string][2]string{
		"AES_CM_128_HMAC_SHA1_80": {media + "a1ac1bb4a01cd5492899",
			control + "8aacdca54cf678a6628f24da6c093fa9287ab57f1f0fc93580000003e93bc05c0c069fabc0de"},
		"AES_CM_128_HMAC_SHA1_32":     {media + "a1ac1bb4", control + "35e9b5ff0dd1de707410aa1bb28df02002996b1b0bd04734800000045bd2a99d"},
		"SRTP_AES128_CM_HMAC_SHA1_32": {media + "a1ac1bb4", control + "d6aec1586370c98866261c53ff5d5d2b0f8c723ec91d43f9800000050916b4279ae992264e10"},
	} {
		in, err := rtp.NewCipher(suite, key)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := rtp.NewCipher(suite, key)
		for i, text := range texts {
			packet, _ := hex.DecodeString(text)
			plain, err := in.Decrypt(bytes.Clone(packet))
			if err != nil {
				t.Fatalf("%s: %v", suite, err)
			}
			if want := "80e012341234567812345678" + "0102030405"; i == 0 && hex.EncodeToString(plain) != want {
				t.Errorf("%s: got %x, want %s", suite, plain, want)
			}
			if again, err := out.Encrypt(bytes.Clone(plain)); err != nil || i == 0 && !bytes.Equal(again, packet) {
				t.Errorf("%s: got %x, %v, want %x", suite, again, err, packet)
			}
			packet[len(packet)-1]++
			if _, err := in.Decrypt(packet); err == nil {
				t.Errorf("%s: no error for a damaged packet", suite)
			}
		}
	}
	testNumbers(t, key)
	if _, err := rtp.NewCipher("unknown", key); err == nil {
		t.Error("no error for an unknown algorithm")
	}
}

// testNumbers encrypts packets whose numbers start at zero again, and an old packet after them.
//
// Parameters:
//   - t: the current test.
//   - key: the key.
func testNumbers(t *testing.T, key string) {
	out, _ := rtp.NewCipher("AES_CM_128_HMAC_SHA1_80", key)
	in, _ := rtp.NewCipher("AES_CM_128_HMAC_SHA1_80", key)
	for _, number := range []uint16{65533, 65534, 0, 65535, 1, 2, 0, 3} {
		packet := binary.BigEndian.AppendUint16([]byte{0x80, 96}, number)
		packet = append(packet, "timesrc.data"...)
		encrypted, err := out.Encrypt(packet)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := in.Decrypt(encrypted); err != nil || !bytes.Equal(got, packet) {
			t.Errorf("packet %d: got %x and the error %v", number, got, err)
		}
	}
}

// TestEncryptedProtocol sends encrypted packets.
func TestEncryptedProtocol(t *testing.T) {
	const suite, key = "AES_CM_128_HMAC_SHA1_80", "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmn"
	ctx := nettest.Context(t)
	address := fmt.Sprintf("srtp://127.0.0.1:%d", nettest.Port(t, "udp"))
	in, err := nettest.Open(ctx, address, avformat.ForReading, map[string]string{"srtp_in_suite": suite, "srtp_in_params": key})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := nettest.Open(ctx, address, avformat.ForWriting, map[string]string{"srtp_out_suite": suite, "srtp_out_params": key})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	s := samples()["opus"]
	packets, _ := s.send(t)
	buffer := make([]byte, 1<<16)
	for i, p := range packets {
		if _, err := out.Write(p); err != nil {
			t.Fatal(err)
		}
		if n, err := in.Read(buffer); err != nil || !bytes.Equal(buffer[:n], p) {
			t.Fatalf("packet %d: got %d bytes, %v, want %d bytes", i, n, err, len(p))
		}
	}
}

// TestDescribe examines the description for outputs with addresses.
func TestDescribe(t *testing.T) {
	format, err := avformat.MuxerByName("rtp")
	if err != nil {
		t.Fatal(err)
	}
	var outputs []*avformat.Output
	for i, name := range []string{"PCMU", "VP8"} {
		s := samples()[name]
		out := avformat.NewOutput(nil, format)
		out.Writer = avformat.NewWriter(&limited{})
		out.Address = fmt.Sprintf("rtp://239.0.0.1:%d?ttl=3", 5000+2*i)
		out.AddStream(s.Parameters, avutil.Rational{Num: 1, Den: s.rate})
		if err := out.WriteHeader(map[string]string{}); err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	got, err := rtp.Describe(context.Background(), outputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"m=audio 5000 RTP/AVP 0", "c=IN IP4 239.0.0.1/3", "m=video 5002 RTP/AVP 96", "a=rtpmap:96 VP8/90000",
	} {
		if !strings.Contains(got, line+"\r\n") {
			t.Errorf("the description does not have the line %q:\n%s", line, got)
		}
	}
	if _, err := rtp.Describe(context.Background(), nil); err == nil {
		t.Error("no error without outputs")
	}
}

// limited is a resource with a limit for the size of a packet. It ignores the data.
type limited struct{ avformat.NotSeekable }

func (limited) Read([]byte) (int, error)    { return 0, io.EOF }
func (limited) Write(b []byte) (int, error) { return len(b), nil }
func (limited) Close() error                { return nil }
func (limited) MaxPacketSize() int          { return 1200 }

// fuzzFormats has a payload format for each unpacker.
var fuzzFormats = []rtp.Format{
	{Type: avcodec.Video, Number: 26}, {Type: avcodec.Video, Number: 31}, {Type: avcodec.Video, Number: 32}, {Type: avcodec.Video, Number: 34},
	{Type: avcodec.Audio, Number: 14}, {Type: avcodec.Data, Number: 33},
	{Type: avcodec.Audio, Name: "AC3", Rate: 48000}, {Type: avcodec.Audio, Name: "AMR", Rate: 8000, Parameters: []string{"octet-align=1"}},
	{Type: avcodec.Audio, Name: "mpeg4-generic", Rate: 48000, Parameters: []string{"sizelength=13; indexlength=3; indexdeltalength=3; mode=AAC-hbr"}},
	{Type: avcodec.Audio, Name: "MP4A-LATM", Rate: 48000}, {Type: avcodec.Audio, Name: "mpa-robust", Rate: 90000},
	{Type: avcodec.Audio, Name: "iLBC", Rate: 8000, Parameters: []string{"mode=20"}}, {Type: avcodec.Audio, Name: "x-Purevoice", Rate: 8000},
	{Type: avcodec.Audio, Name: "X-QDM", Rate: 44100}, {Type: avcodec.Audio, Name: "vorbis", Rate: 48000}, {Type: avcodec.Audio, Name: "G726-24", Rate: 8000},
	{Type: avcodec.Video, Name: "AV1"}, {Type: avcodec.Video, Name: "DV"}, {Type: avcodec.Video, Name: "H263-1998"}, {Type: avcodec.Video, Name: "H264"},
	{Type: avcodec.Video, Name: "H265"}, {Type: avcodec.Video, Name: "MP4V-ES"}, {Type: avcodec.Video, Name: "theora"}, {Type: avcodec.Video, Name: "VC2"},
	{Type: avcodec.Video, Name: "VP8"}, {Type: avcodec.Video, Name: "VP9"}, {Type: avcodec.Video, Name: "X-SV3V-ES"},
	{Type: avcodec.Video, Name: "raw", Parameters: []string{"sampling=YCbCr-4:2:2; width=64; height=48; depth=8"}},
}

// FuzzReceiver gives random packets to the receivers. The first byte selects the format. Each packet has one byte with its size before it.
func FuzzReceiver(f *testing.F) {
	for name, s := range samples() {
		packets, _ := s.send(f)
		i := slices.IndexFunc(fuzzFormats, func(format rtp.Format) bool { return format.Name == name })
		data := []byte{byte(max(i, 0))}
		const packetsInSeed = 6 // Short inputs make the test faster.
		for _, p := range packets[:packetsInSeed] {
			p = p[2:min(len(p), 80)]
			data = append(append(data, byte(len(p))), p...)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		format := fuzzFormats[int(data[0])%len(fuzzFormats)]
		if format.Number == 0 {
			format.Number = rtp.FirstDynamic
		}
		const queueSize = 4
		r := newReceiver(t, format, queueSize)
		for data = data[1:]; len(data) > 1; {
			size := min(int(data[0]), len(data)-1)
			packet := append([]byte{0x80, byte(format.Number)}, data[1:1+size]...)
			data = data[1+size:]
			if len(packet) > 5 && packet[4] == 0xFF {
				packet[1] = 200 + packet[5]%6 // Use the packet as a report.
			}
			r.Receive(packet)
			r.Feedback()
			for _, p := range ready(r) {
				p.Release()
			}
		}
		r.Report(1 << 20)
		r.SkipMissing()
		r.Reset()
	})
}

// BenchmarkReceive measures the receivers.
func BenchmarkReceive(b *testing.B) {
	for _, name := range []string{"L16", "H264", "VP9"} {
		s := samples()[name]
		packets, _ := s.send(b)
		b.Run(name, func(b *testing.B) {
			size := 0
			for _, p := range packets {
				size += len(p)
			}
			b.SetBytes(int64(size))
			r := newReceiver(b, rtp.Format{Type: s.Type, Number: int(packets[0][1] & 0x7F), Name: name, Rate: s.rate, Channels: s.Layout.Channels}, 0)
			for b.Loop() {
				r.Reset()
				for _, p := range packets {
					r.Receive(p)
				}
				for _, p := range ready(r) {
					p.Release()
				}
			}
		})
	}
}

// BenchmarkSend measures the muxer.
func BenchmarkSend(b *testing.B) {
	format, err := avformat.MuxerByName("rtp")
	if err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"L16", "H264", "VP9"} {
		s := samples()[name]
		b.Run(name, func(b *testing.B) {
			out := avformat.NewOutput(limited{}, format)
			out.AddStream(s.Parameters, avutil.Rational{Num: 1, Den: s.rate})
			if err := out.WriteHeader(map[string]string{"strict": "experimental"}); err != nil {
				b.Fatal(err)
			}
			packets, size := s.packets(), 0
			for _, p := range packets {
				size += len(p.Data)
			}
			b.SetBytes(int64(size))
			time := int64(0)
			for b.Loop() {
				for _, source := range packets {
					p := &avcodec.Packet{Data: source.Data, Key: source.Key, PTS: time, DTS: time, Duration: s.duration}
					time += s.duration
					if err := out.WritePacket(p); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
