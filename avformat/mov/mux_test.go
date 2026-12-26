// Tests of MP4 and QuickTime files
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
package mov_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

var milliseconds = avutil.Rational{Num: 1, Den: 1000}

// h264Sets contains the parameter sets of an H.264 stream with start codes.
const h264Sets = "0000000167640028ac2b603c0113f200000168ee3cb0"

// movie returns a file with one H.264 stream, one AAC stream and one text stream.
//
// Parameters:
//   - pictures: the number of pictures.
//   - options: the options of the muxer.
func movie(pictures int, options ...string) formattest.File {
	noise := testmedia.Noise(3000)
	sets, _ := hex.DecodeString(h264Sets)
	f := formattest.File{
		Options: map[string]string{},
		Setup: func(out *avformat.Output) {
			out.Metadata.Set("title", "A title")
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: avcodec.H264, Width: 64, Height: 48, FrameRate: avutil.Rational{Num: 25, Den: 1}, Extradata: sets,
			}, milliseconds)
			s.Metadata.Set("language", "ger")
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "aac", SampleRate: 8000, Layout: avutil.Mono, FrameSize: 1024, Extradata: []byte{0x15, 0x88},
			}, milliseconds)
			out.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: "mov_text"}, milliseconds)
			out.AddChapter(1, milliseconds, 0, 200, "A chapter")
		},
	}
	for _, option := range options {
		name, value, _ := strings.Cut(option, "=")
		f.Options[name] = value
	}
	// The packets have start codes. The noise must not contain more of them.
	content := bytes.ReplaceAll(noise, []byte{0, 0}, []byte{0, 1})
	f.Packets = formattest.Packets(0, pictures, 40, func(i int) ([]byte, bool) {
		if i%10 == 0 {
			return slices.Concat([]byte{0, 0, 0, 1, 0x65, 0x80}, content), true
		}
		return slices.Concat([]byte{0, 0, 0, 1, 0x41, 0x80}, content[:200+i%100]), false
	})
	f.Packets = append(f.Packets, formattest.Packets(1, pictures, 40, func(i int) ([]byte, bool) { return noise[i%100:][:640], true })...)
	f.Packets = append(f.Packets, formattest.Packets(2, pictures/10, 400, func(int) ([]byte, bool) { return []byte("\x00\x04Text"), true })...)
	slices.SortStableFunc(f.Packets, func(a, b avcodec.Packet) int { return int(a.DTS - b.DTS) })
	return f
}

// checkMovie compares the contents of a file with those of [movie].
//
// Parameters:
//   - t: the test.
//   - want: the packets.
//   - in: the file.
//   - packets: the packets in the file.
func checkMovie(t *testing.T, want []avcodec.Packet, in *avformat.Input, packets []*avcodec.Packet) {
	t.Helper()
	title, _ := in.Metadata.Get("title")
	language, _ := in.Streams[0].Metadata.Get("language")
	if title != "A title" || language != "ger" {
		t.Errorf("got the title %q and the language %q", title, language)
	}
	var got, expected [3][]byte
	for _, p := range packets {
		if !bytes.Equal(p.Data, []byte{0, 0}) { // The muxer adds empty texts, as FFmpeg does.
			got[p.Stream] = append(got[p.Stream], p.Data...)
		}
	}
	for _, p := range want {
		data := slices.Clone(p.Data)
		if p.Stream == 0 {
			copy(data, []byte{0, 0, byte((len(data) - 4) >> 8), byte(len(data) - 4)})
		}
		expected[p.Stream] = append(expected[p.Stream], data...)
	}
	for i := range got {
		if !bytes.Equal(got[i], expected[i]) {
			t.Errorf("stream %d: the data is different: %d and %d bytes", i, len(got[i]), len(expected[i]))
		}
	}
	videos := slices.DeleteFunc(packets, func(p *avcodec.Packet) bool { return p.Stream != 0 })
	want = slices.DeleteFunc(slices.Clone(want), func(p avcodec.Packet) bool { return p.Stream != 0 })
	if len(videos) != len(want) {
		t.Fatalf("got %d pictures, want %d", len(videos), len(want))
	}
	for i, p := range videos {
		if time := avutil.RescaleTime(p.PTS, in.Streams[0].TimeBase, milliseconds); time != want[i].PTS || p.Key != want[i].Key {
			t.Errorf("picture %d: got the time %d and the key flag %t", i, time, p.Key)
		}
	}
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	const key = "00112233445566778899aabbccddeeff"
	encryption := []string{"encryption_scheme=cenc-aes-ctr", "encryption_key=" + key, "encryption_kid=" + key}
	for _, options := range [][]string{
		nil, {"movflags=faststart"}, {"movflags=frag_keyframe"}, {"movflags=empty_moov+default_base_moof", "frag_size=5000"},
		{"movflags=dash+delay_moov+global_sidx+frag_keyframe"}, {"movflags=cmaf+separate_moof+frag_keyframe"},
		{"movflags=hybrid_fragmented"}, {"moov_size=20000"}, encryption, append(encryption[:3:3], "movflags=frag_keyframe"),
		append(encryption[:3:3], "movflags=hybrid_fragmented"),
	} {
		t.Run(strings.Join(options, " "), func(t *testing.T) {
			file := movie(60, options...)
			var secret map[string]string
			if _, ok := file.Options["encryption_key"]; ok {
				secret = map[string]string{"decryption_key": key}
			}
			for _, format := range []string{"mov", "mp4"} {
				in, packets := formattest.Read(t, "", formattest.Write(t, format, file), secret)
				checkMovie(t, file.Packets, in, packets)
			}
		})
	}
}

// TestChapters makes sure that a player finds the chapters in the metadata and in the track for the chapters.
func TestChapters(t *testing.T) {
	for _, flags := range []string{"disable_chpl", "faststart"} {
		in, _ := formattest.Read(t, "", formattest.Write(t, "mov", movie(10, "movflags="+flags)), nil)
		if len(in.Chapters) != 1 {
			t.Fatalf("%s: got %d chapters", flags, len(in.Chapters))
		}
		if title, _ := in.Chapters[0].Metadata.Get("title"); title != "A chapter" || in.Chapters[0].End == 0 {
			t.Errorf("%s: got the chapter %q with the end %d", flags, title, in.Chapters[0].End)
		}
	}
}

// picture returns a file with AV1 pictures.
//
// Parameters:
//   - count: the number of pictures in each stream.
//   - alpha: true to add a stream with the transparency.
func picture(count int, alpha bool) formattest.File {
	sequence, _ := hex.DecodeString("0a1d040000000400000061780000000a530000035f915f90bbb77e33efe601")
	streams := 1
	if alpha {
		streams = 2
	}
	f := formattest.File{Setup: func(out *avformat.Output) {
		for i := range streams {
			format := avutil.PixelFormatYUV420P
			if i == 1 {
				format, _ = avutil.ParsePixelFormat("gray")
			}
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: avcodec.AV1, Width: 240, Height: 100, PixelFormat: format, FrameRate: avutil.Rational{Num: 25, Den: 1}, Extradata: sequence,
			}, milliseconds)
		}
	}}
	for i := range count {
		for s := range streams {
			data := slices.Concat(sequence, []byte{0x32, 3, 5, byte(i), byte(s)})
			f.Packets = append(f.Packets, avcodec.Packet{Stream: s, PTS: int64(i) * 40, DTS: int64(i) * 40, Duration: 40, Key: true, Data: data})
		}
	}
	return f
}

// TestAVIF writes one picture and an animation, with and without transparency.
func TestAVIF(t *testing.T) {
	for _, count := range []int{1, 5} {
		for _, alpha := range []bool{false, true} {
			file := picture(count, alpha)
			data := formattest.Write(t, "avif", file)
			in, packets := formattest.Read(t, "", data, nil)
			// The first pictures of an animation are also in the file as one picture.
			want := len(file.Packets)
			if count > 1 {
				want += len(file.Packets) / count
			}
			if len(packets) != want || in.Streams[0].ID != avcodec.AV1 || in.Streams[0].Width != 240 {
				t.Fatalf("%d pictures, transparency %t: got %d packets and the format %+v", count, alpha, len(packets), in.Streams[0].Parameters)
			}
			brand := "avif"
			if count > 1 {
				brand = "avis"
			}
			if got := string(data[8:12]); got != brand {
				t.Errorf("%d pictures: got the brand %s, want %s", count, got, brand)
			}
		}
	}
}

// openMuxer writes the start of a file with one stream.
//
// Parameters:
//   - format: the name of the format.
//   - stream: the format of the stream.
//   - options: the options of the muxer.
func openMuxer(format string, stream avcodec.Parameters, options map[string]string) (*avformat.Output, error) {
	descriptor, err := avformat.MuxerByName(format)
	if err != nil {
		return nil, err
	}
	out := avformat.NewOutput(&testmedia.Memory{}, descriptor)
	out.Strict = avutil.ComplianceExperimental
	out.AddStream(stream, milliseconds)
	return out, out.WriteHeader(options)
}

// TestRefused makes sure that the muxers do not accept streams and options that they cannot write.
func TestRefused(t *testing.T) {
	video := avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MPEG4, Width: 64, Height: 48}
	large := video
	large.Width = 70000
	for _, c := range []struct {
		name, format string
		stream       avcodec.Parameters
		options      map[string]string
	}{
		{"no size", "mp4", avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MPEG4}, nil},
		{"too large", "mp4", large, nil},
		{"codec", "mp4", avcodec.Parameters{Type: avcodec.Video, ID: "cinepak", Width: 64, Height: 48}, nil},
		{"no sample rate", "mp4", avcodec.Parameters{Type: avcodec.Audio, ID: "aac"}, nil},
		{"flag", "mp4", video, map[string]string{"movflags": "nosuch"}},
		{"key", "mp4", video, map[string]string{"encryption_scheme": "cenc-aes-ctr", "encryption_key": "00"}},
		{"scheme", "mp4", video, map[string]string{"encryption_scheme": "nosuch"}},
		{"hints", "mp4", video, map[string]string{"movflags": "rtphint"}},
	} {
		if out, err := openMuxer(c.format, c.stream, c.options); err == nil {
			t.Errorf("%s: there is no error", c.name)
			_ = out.Close()
		}
	}
}

// FuzzMuxer writes packets with random contents, because some codecs need a change of the packets or a configuration from
// the packets.
func FuzzMuxer(f *testing.F) {
	const videos, texts = 13, 4 // The first codecs are for video and for text.
	codecs := []avcodec.ID{
		avcodec.H264, avcodec.HEVC, "vvc", avcodec.AV1, "vp9", "evc", "apv", "lcevc", "dnxhd", "vc1", "dirac", "mjpeg", avcodec.MPEG4,
		"mov_text", "ttml", "eia_608", "dvd_subtitle",
		"aac", "ac3", "eac3", "dts", "truehd", "opus", "alac", "flac", "mp3", "amr_nb", "pcm_s16le",
	}
	const paragraph = "<p begin=\"00:00:00.000\" end=\"00:00:01.000\">a</p>"
	f.Add(byte(slices.Index(codecs, "ttml")), byte(1), true, []byte(ttmlConfiguration), []byte(paragraph))
	options := []map[string]string{
		nil, {"movflags": "frag_every_frame+delay_moov"}, {"movflags": "cmaf+dash+global_sidx"},
		{"encryption_scheme": "cenc-aes-ctr", "encryption_key": strings.Repeat("ab", 16), "encryption_kid": strings.Repeat("cd", 16)},
	}
	sets, _ := hex.DecodeString(h264Sets)
	for i := range codecs {
		f.Add(byte(i), byte(i%len(options)), i%2 == 0, sets, append(sets, sets...))
	}
	f.Fuzz(func(t *testing.T, codec, option byte, quickTime bool, extradata, data []byte) {
		number := int(codec) % len(codecs)
		stream := avcodec.Parameters{ID: codecs[number], Extradata: extradata}
		switch {
		case number < videos:
			stream.Type = avcodec.Video
			stream.Width, stream.Height, stream.PixelFormat = 64, 48, avutil.PixelFormatYUV420P
		case number < videos+texts:
			stream.Type = avcodec.Subtitle
		default:
			stream.Type = avcodec.Audio
			stream.SampleRate, stream.Layout, stream.FrameSize, stream.BlockAlign = 48000, avutil.Stereo, 1024, 4
		}
		format := "mp4"
		if quickTime {
			format = "mov"
		}
		out, err := openMuxer(format, stream, options[int(option)%len(options)])
		if err != nil {
			return
		}
		for i := range 3 {
			part := data[i*len(data)/3:]
			p := avcodec.Packet{PTS: int64(i) * 40, DTS: int64(i) * 40, Duration: 40, Data: slices.Clone(part), Key: i == 0}
			if out.WritePacket(&p) != nil {
				break
			}
		}
		_ = out.Close()
	})
}

// BenchmarkWrite measures the speed of the muxer for a usual file, a file with fragments and an encrypted file.
func BenchmarkWrite(b *testing.B) {
	key := strings.Repeat("ab", 16)
	for _, options := range [][]string{
		nil, {"movflags=frag_keyframe"}, {"encryption_scheme=cenc-aes-ctr", "encryption_key=" + key, "encryption_kid=" + key},
	} {
		b.Run(strings.Join(options, " "), func(b *testing.B) { formattest.BenchmarkWrite(b, "mp4", movie(10_000, options...)) })
	}
}

// ttmlConfiguration is the extradata of the TTML encoder. It tells the muxer that the packets are paragraphs.
const ttmlConfiguration = "lavc-ttmlenc\x00\x00"

// speech returns a file with TTML paragraphs from an encoder and pictures. Each paragraph starts in the middle of the one
// before it.
//
// Parameters:
//   - count: the number of paragraphs. There is one for each second.
//   - flags: the option movflags.
func speech(count int, flags string) formattest.File {
	f := formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MPEG4, Width: 64, Height: 48}, milliseconds)
			out.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: "ttml", Extradata: []byte(ttmlConfiguration)}, milliseconds)
		},
		Options: map[string]string{"movflags": flags},
	}
	picture := []byte{0, 0, 1, 0xb6, 0x10}
	f.Packets = append(formattest.Packets(0, count+1, 1000, func(int) ([]byte, bool) { return picture, true }),
		formattest.Packets(1, count, 1000, func(i int) ([]byte, bool) { return fmt.Appendf(nil, "Text %d", i), true })...)
	for i := range f.Packets[count+1:] {
		f.Packets[count+1+i].Duration = 1500
	}
	slices.SortStableFunc(f.Packets, func(a, b avcodec.Packet) int { return int(a.DTS - b.DTS) })
	return f
}

// TestParagraphs makes sure that a file has one TTML document, and that a file with fragments has one in each of them. A
// paragraph that continues in the next fragment must be in the two documents.
func TestParagraphs(t *testing.T) {
	for flags, want := range map[string][]string{
		"":                         {"Text 0 Text 1 Text 2"},
		"frag_keyframe+empty_moov": {"Text 0", "Text 0 Text 1", "Text 1 Text 2", "Text 2"},
	} {
		_, packets := formattest.Read(t, "", formattest.Write(t, "mp4", speech(3, flags)), nil)
		var documents []*avcodec.Packet
		for _, p := range packets {
			if p.Stream == 1 {
				documents = append(documents, p)
			}
		}
		if len(documents) != len(want) {
			t.Errorf("%q: got %d documents, want %d", flags, len(documents), len(want))
			continue
		}
		for i, p := range documents {
			for number := range 3 {
				text := fmt.Sprintf("Text %d", number)
				if got := bytes.Contains(p.Data, []byte(text)); got != strings.Contains(want[i], text) {
					t.Errorf("%q, document %d: %q: got %t\n%s", flags, i, text, got, p.Data)
				}
			}
			if !bytes.HasSuffix(bytes.TrimSpace(p.Data), []byte("</tt>")) {
				t.Errorf("%q, document %d is not complete:\n%s", flags, i, p.Data)
			}
		}
	}
}

// BenchmarkParagraphs measures the speed for TTML paragraphs in one document and in many fragments.
func BenchmarkParagraphs(b *testing.B) {
	for _, flags := range []string{"", "frag_keyframe"} {
		b.Run(flags, func(b *testing.B) { formattest.BenchmarkWrite(b, "mp4", speech(10_000, flags)) })
	}
}

// TestEncryptedAV1 encrypts and decrypts AV1 packets. Only the data of the tiles can change.
func TestEncryptedAV1(t *testing.T) {
	const key = "00112233445566778899aabbccddeeff"
	units := cbstest.AV1(t, 3, 5)
	file := formattest.File{
		Setup: func(out *avformat.Output) {
			sequence := units[0][1].Data
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.AV1, Width: 64, Height: 48, Extradata: sequence}, milliseconds)
		},
		Options: map[string]string{"encryption_scheme": "cenc-aes-ctr", "encryption_key": key, "encryption_kid": key},
	}
	file.Packets = formattest.Packets(0, len(units), 40, func(i int) ([]byte, bool) { return cbs.Concatenate(units[i]), true })
	data := formattest.Write(t, "mp4", file)
	_, encrypted := formattest.Read(t, "mov", data, nil)
	_, decrypted := formattest.Read(t, "mov", data, map[string]string{"decryption_key": key})
	if len(encrypted) != len(units) || len(decrypted) != len(units) {
		t.Fatalf("got %d and %d packets, want %d", len(encrypted), len(decrypted), len(units))
	}
	changed := false
	for i, packet := range units {
		want, err := av1.AppendStored(nil, cbs.Concatenate(packet))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(decrypted[i].Data, want) {
			t.Errorf("packet %d is not the same after the decryption", i)
		}
		if len(encrypted[i].Data) != len(want) {
			t.Errorf("packet %d: got %d encrypted bytes, want %d", i, len(encrypted[i].Data), len(want))
		}
		changed = changed || !bytes.Equal(encrypted[i].Data, want)
	}
	if !changed {
		t.Error("the packets in the file are not encrypted")
	}
}
