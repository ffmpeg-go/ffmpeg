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

package mpegenc

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

const testFrames = 8

// encoderTests has the encoders, the options and the checksums of the packets. FFmpeg 9.1 makes the same packets with
// "-cpuflags 0 -threads 1".
var encoderTests = []struct {
	name, format, options string
	checksum              uint32
}{
	{"mpeg1video", "yuv420p", "", 0xe196a86d},
	{"mpeg1video", "yuv420p", "-bf 2 -mbd bits -b 1000000", 0x0ad5b497},
	{"mpeg2video", "yuv420p", "", 0x7242258f},
	{"mpeg2video", "yuv420p", "-bf 2 -flags +ildct+ilme -b 2000000", 0x36c35e2d},
	{"mpeg2video", "yuv422p", "-bf 1 -mbd rd -trellis 1 -intra_vlc 1 -non_linear_quant 1 -qmax 28", 0x6877c0dc},
	{"mpeg2video", "yuv420p", "-cmp satd -subcmp satd -mbcmp satd -quantizer_noise_shaping 2 -g 4", 0x50802ee0},
	{"mpeg4", "yuv420p", "", 0xea0e044e},
	{"mpeg4", "yuv420p", "-bf 2 -flags +mv4+aic+qpel -mbd rd -trellis 1", 0x4cea326e},
	{"mpeg4", "yuv420p", "-bf 2 -flags +mv4+aic+ildct+ilme -b 2000000", 0x0017408e},
	{"mpeg4", "yuv420p", "-bf 1 -data_partitioning 1 -ps 200 -flags +aic+mv4 -mpeg_quant 1", 0x023903dd},
	{"mpeg4", "yuv420p", "-cmp rd -subcmp bit -mbcmp nsse -lumi_mask 0.2 -noise_reduction 100", 0xdfa37180},
	{"h261", "yuv420p", "", 0x8d18ea78},
	{"h261", "yuv420p", "-flags +loop -mbd rd -trellis 1 -b 400000", 0xe663380a},
	{"h263", "yuv420p", "-ps 300", 0xb66bf674},
	{"h263", "yuv420p", "-obmc 1 -flags +mv4 -q 6", 0x10a5d30a},
	{"h263p", "yuv420p", "-umv 1 -aiv 1 -flags +aic+loop+mv4 -mbd rd -trellis 1", 0x9effc6ae},
	{"h263p", "yuv420p", "-structured_slices 1 -ps 200 -slices 3", 0x12ebbd4e},
	{"flv", "yuv420p", "-flags +mv4 -b 1000000", 0x528b948e},
	{"rv10", "yuv420p", "", 0x9daf57b5},
	{"rv20", "yuv420p", "-flags +loop -b 500000", 0x3ae11ba4},
	{"msmpeg4v2", "yuv420p", "", 0xeabf9fe8},
	{"msmpeg4", "yuv420p", "-trellis 1 -mbd bits", 0x880d28d8},
	{"wmv1", "yuv420p", "-flags +loop -cmp satd", 0xa03d48e3},
	{"wmv2", "yuv420p", "-mbd rd -b 1000000", 0xce54d3a3},
	{"mjpeg", "yuvj420p", "", 0x63cb909b},
	{"mjpeg", "yuvj422p", "-huffman default -trellis 1 -q 3", 0x5c856ab2},
	{"mjpeg", "yuvj444p", "-trellis 1 -intra_dc_precision 2", 0x757f8a12},
	{"mjpeg", "yuvj420p", "-slices 4 -b 2000000", 0x55d368f8},
	{"amv", "yuvj420p", "-trellis 1", 0x8028d16a},
	{"speedhq", "yuv420p", "", 0x2b686a23},
	{"speedhq", "yuv422p", "-trellis 1 -q 4", 0x216891ef},
	{"speedhq", "yuv444p", "-noise_reduction 300", 0x5626a009},
}

// testSize returns the size of the test pictures for an encoder. H.261 and H.263 have only a small number of sizes.
//
// Parameters:
//   - name: the name of the encoder.
func testSize(name string) (width, height int) {
	if name == "h261" || name == "h263" {
		return 176, 144
	}
	return 160, 96
}

// testVideo returns raw frames. A picture with some noise moves, and a square moves in a different direction.
//
// Parameters:
//   - format: the pixel format.
//   - width, height: the size.
//   - count: the number of frames.
func testVideo(format avutil.PixelFormat, width, height, count int) (frames []*avutil.Frame) {
	random := lfg.New(1)
	noise := make([]byte, 1<<16)
	for i := range noise {
		noise[i] = byte(random.Next() >> 28)
	}
	widths, err := avutil.ImageLinesizes(format, width)
	if err != nil {
		panic(err)
	}
	for n := range count {
		f := &avutil.Frame{}
		f.PixelFormat, f.Width, f.Height = format, width, height
		if err := f.AllocateImage(); err != nil {
			panic(err)
		}
		for plane := range f.Data {
			w, h := widths[plane], format.Descriptor().PlaneHeight(plane, height)
			for y := range h {
				for x := range w {
					u, v := x+2*n, y+n
					value := 60 + u*v/64%97 + int(noise[(v*251+u)&0xFFFF])
					if x-5*n >= 8 && x-5*n < 30 && y >= 10 && y < 34 {
						value = 200 - 40*plane + x&3
					}
					f.Data[plane][y*f.Linesize[plane]+x] = byte(value)
				}
			}
		}
		f.PTS = int64(n)
		frames = append(frames, f)
	}
	return frames
}

// encodeVideo encodes frames.
//
// Parameters:
//   - tb: the test.
//   - name, options: refer to [openVideo].
//   - frames: the frames.
func encodeVideo(tb testing.TB, name, options string, frames []*avutil.Frame) []avcodec.Packet {
	tb.Helper()
	packets, _ := encodePass(tb, name, options, "", frames)
	return packets
}

// encodePass encodes frames and returns the packets and the statistics of the packets.
//
// Parameters:
//   - statistics: the statistics of the first pass, for the second pass.
//   - others: refer to [encodeVideo].
func encodePass(tb testing.TB, name, options, statistics string, frames []*avutil.Frame) (packets []avcodec.Packet, result string) {
	tb.Helper()
	e, err := openVideo(name, options, statistics, frames[0])
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(e)
	keep := func(p *avcodec.Packet) error {
		packets = append(packets, *p.Share())
		result += e.(avcodec.StatisticsEncoder).Statistics()
		return nil
	}
	for _, f := range append(frames[:len(frames):len(frames)], nil) {
		if err := e.Encode(f, keep); err != nil {
			tb.Fatal(err)
		}
	}
	return packets, result
}

// openVideo opens an encoder for 25 frames in one second.
//
// Parameters:
//   - name: the name of the encoder.
//   - options: the options, as in the command.
//   - statistics: the statistics of the first pass, for the second pass.
//   - frame: gives the format of the frames.
func openVideo(name, options, statistics string, frame *avutil.Frame) (avcodec.Encoder, error) {
	d, err := avcodec.EncoderByName(name)
	if err != nil {
		return nil, err
	}
	values, words := map[string]string{}, strings.Fields(options)
	for i := 0; i+1 < len(words); i += 2 {
		values[words[i][1:]] = words[i+1]
	}
	if statistics != "" {
		values["stats"] = statistics
	}
	rate := avutil.Rational{Num: 25, Den: 1}
	return avcodec.OpenEncoder(d, &avcodec.Parameters{
		Type: avcodec.Video, PixelFormat: frame.PixelFormat, Width: frame.Width, Height: frame.Height, FrameRate: rate,
	}, rate.Inverse(), avutil.NewOptions(values))
}

// joinPackets returns the data of all packets.
//
// Parameters:
//   - packets: the packets.
func joinPackets(packets []avcodec.Packet) (stream []byte) {
	for _, p := range packets {
		stream = append(stream, p.Data...)
	}
	return stream
}

// TestEncode compares the packets with the checksums. If the C version is available, it also compares all bytes.
func TestEncode(t *testing.T) {
	for _, test := range encoderTests {
		t.Run(test.name+" "+test.options, func(t *testing.T) {
			t.Parallel()
			format, err := avutil.ParsePixelFormat(test.format)
			if err != nil {
				t.Fatal(err)
			}
			width, height := testSize(test.name)
			frames := testVideo(format, width, height, testFrames)
			packets := encodeVideo(t, test.name, test.options+" -threads 1", frames)
			got := joinPackets(packets)
			if checksum := crc32.ChecksumIEEE(got); checksum != test.checksum {
				t.Errorf("the checksum is %#08x, not %#08x", checksum, test.checksum)
			}
			if len(packets) != testFrames || !packets[0].Key {
				t.Errorf("got %d packets, and the first one has the key flag %v", len(packets), packets[0].Key)
			}
			if os.Getenv(reftest.EnvFFmpeg) == "" {
				return
			}
			input := filepath.Join(t.TempDir(), "in.yuv")
			size, err := avutil.ImageSize(format, width, height)
			if err != nil {
				t.Fatal(err)
			}
			raw := make([]byte, size*len(frames))
			for i, f := range frames {
				if err := f.CopyImage(raw[i*size:]); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(input, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			args := strings.Fields(fmt.Sprintf("-cpuflags 0 -f rawvideo -s %dx%d -r 25 -pix_fmt %s -i %s -c:v %s -threads 1 %s -map 0 -f data -",
				width, height, test.format, input, test.name, strings.NewReplacer("-b ", "-b:v ", "-q ", "-q:v ").Replace(test.options)))
			if want := reftest.FFmpeg(t, args...); !bytes.Equal(got, want) {
				t.Errorf("got %d bytes with the checksum %#08x, but FFmpeg gives %d bytes with the checksum %#08x",
					len(got), crc32.ChecksumIEEE(got), len(want), crc32.ChecksumIEEE(want))
			}
		})
	}
}

// TestThreads examines that the number of threads does not change the output if the number of slices is constant.
func TestThreads(t *testing.T) {
	frames := testVideo(avutil.PixelFormatYUV420P, 160, 96, testFrames)
	for _, name := range []string{"mpeg2video", "mpeg4"} {
		var first []byte
		for _, threads := range []string{"1", "2", "4"} {
			packets := encodeVideo(t, name, "-slices 4 -bf 1 -mbd rd -threads "+threads, frames)
			if stream := joinPackets(packets); first == nil {
				first = stream
			} else if !bytes.Equal(stream, first) {
				t.Errorf("%s: the stream is different with %s threads", name, threads)
			}
		}
	}
}

// TestJoinedSlices examines that the number of threads does not change the pictures of the formats that join the slices.
func TestJoinedSlices(t *testing.T) {
	for _, test := range []struct {
		name, options string
		format        avutil.PixelFormat
	}{
		{"mjpeg", "-trellis 1", avutil.PixelFormatYUVJ444P}, {"mjpeg", "-huffman default -noise_reduction 100", avutil.PixelFormatYUVJ422P},
		{"amv", "-b 1000000", avutil.PixelFormatYUVJ420P}, {"speedhq", "", avutil.PixelFormatYUV420P},
	} {
		frames := testVideo(test.format, 160, 96, testFrames)
		want := joinPackets(encodeVideo(t, test.name, test.options+" -threads 1", frames))
		for _, threads := range []string{"2", "5", "40"} {
			if got := joinPackets(encodeVideo(t, test.name, test.options+" -threads "+threads, frames)); !bytes.Equal(got, want) {
				t.Errorf("%s %s: the stream is different with %s threads", test.name, test.options, threads)
			}
		}
	}
}

// TestTimes examines the times of the packets. A B-picture comes after the picture that follows it.
func TestTimes(t *testing.T) {
	packets := encodeVideo(t, "mpeg4", "-bf 2", testVideo(avutil.PixelFormatYUV420P, 64, 48, 7))
	var got []string
	for _, p := range packets {
		got = append(got, fmt.Sprintf("%d/%d", p.DTS, p.PTS))
	}
	if want := "-1/0 0/3 1/1 2/2 3/6 4/4 5/5"; strings.Join(got, " ") != want {
		t.Errorf("the times are %s, not %s", strings.Join(got, " "), want)
	}
}

// TestSecondPass encodes video with the statistics of a first pass. The size must be near the bit rate.
func TestSecondPass(t *testing.T) {
	const options = "-b 400000 -bf 1 -flags "
	frames := testVideo(avutil.PixelFormatYUV420P, 160, 96, 50)
	_, statistics := encodePass(t, "mpeg4", options+"+pass1", "", frames)
	if lines := strings.Count(statistics, "\n"); lines != len(frames) {
		t.Fatalf("the statistics have %d lines, not %d", lines, len(frames))
	}
	packets, _ := encodePass(t, "mpeg4", options+"+pass2", statistics, frames)
	size := len(joinPackets(packets))
	if want := 400000 * 2 / 8; size < want*8/10 || size > want*12/10 {
		t.Errorf("the size is %d bytes, not approximately %d", size, want)
	}
}

// TestBadOptions examines the errors for options that the formats do not support.
func TestBadOptions(t *testing.T) {
	frame := testVideo(avutil.PixelFormatYUV420P, 64, 48, 1)[0]
	for _, test := range []struct{ name, options, message string }{
		{"mpeg2video", "-flags +mv4", "4MV not supported"},
		{"mpeg1video", "-flags +ildct", "interlacing not supported"},
		{"mpeg2video", "-flags +qpel", "qpel not supported"},
		{"mpeg4", "-mpv_flags +cbp_rd", "CBP RD needs trellis quant"},
		{"mpeg4", "-mpv_flags +qp_rd", "QP RD needs mbd=rd"},
		{"mpeg4", "-flags +cgop", "closed gop"},
		{"mpeg4", "-qmin 10 -qmax 5", "qmin and or qmax are invalid"},
		{"mpeg4", "-b 1000 -minrate 2000", "bitrate below min bitrate"},
		{"mpeg4", "-b 3000 -maxrate 2000", "bitrate above max bitrate"},
		{"mpeg4", "-flags +pass2", ""},
		{"mpeg4", "-mbd bogus", "mbd"},
		{"h261", "", "The specified picture size of 64x48 is not valid"},
		{"h263", "", "The specified picture size of 64x48 is not valid"},
		{"flv", "-bf 1", "B-frames not supported"},
		{"wmv2", "-slices 2", "Multiple slices are not supported"},
		{"mjpeg", "", "Non full-range YUV is non-standard"},
		{"mjpeg", "-strict -1 -mpv_flags +qp_rd -mbd rd", "QP RD is no longer compatible"},
		{"mjpeg", "-strict -1 -intra_matrix 1,2", "a matrix must have 64 values"},
		{"speedhq", "-mpv_flags +qp_rd -mbd rd", "QP RD is not compatible"},
	} {
		e, err := openVideo(test.name, test.options, "", frame)
		if err == nil {
			avcodec.Close(e)
			t.Errorf("%s %s: no error", test.name, test.options)
		} else if !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s %s: the error is %q", test.name, test.options, err)
		}
	}
}

// BenchmarkEncode measures the time for one frame of 640x352 pixels with one thread.
func BenchmarkEncode(b *testing.B) {
	format := avutil.PixelFormatYUV420P
	common := []string{"-b 2000000", "-b 2000000 -bf 2", "-b 2000000 -bf 2 -mbd rd -trellis 1"}
	noB := []string{"-b 2000000", "-b 2000000 -mbd rd -trellis 1"}
	intra := []string{"-strict -1 -b 8000000", "-strict -1 -b 8000000 -trellis 1"}
	for _, test := range []struct {
		name string
		list []string
	}{
		{"mpeg1video", common}, {"mpeg2video", common}, {"mpeg4", common}, {"h263p", noB}, {"flv", noB}, {"msmpeg4", noB}, {"wmv2", noB},
		{"mjpeg", intra}, {"speedhq", intra},
	} {
		name, frames := test.name, testVideo(format, 640, 352, 10)
		for _, options := range test.list {
			b.Run(name+" "+options, func(b *testing.B) {
				e, err := openVideo(name, options+" -threads 1", "", frames[0])
				if err != nil {
					b.Fatal(err)
				}
				defer avcodec.Close(e)
				time := int64(0)
				for b.Loop() {
					f := frames[time%int64(len(frames))]
					f.PTS = time
					time++
					if err := e.Encode(f, func(*avcodec.Packet) error { return nil }); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
