// Tests that compare the bitstream filters with the C version of FFmpeg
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

package ffmpeg

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/dovi"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"
	"github.com/avsuite-go/ffmpeg/internal/dovitest"
	"github.com/avsuite-go/ffmpeg/internal/evctest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestBitstreamFiltersAgainstFFmpeg compares the packets that the bitstream filters make. The checksums of framecrc include
// the global header and the side data.
func TestBitstreamFiltersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "a.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "s.srt", []byte("1\n00:00:00,100 --> 00:00:00,500\nHello\n\n2\n00:00:00,600 --> 00:00:00,900\n<i>World</i>\n"))
	in := func(name string) string { return filepath.Join(input, name) }
	picture := func(size string) []string { return []string{"-f", "lavfi", "-i", "testsrc=d=1:s=" + size} }
	for name, options := range map[string][]string{
		"b.mov":      append(picture("64x48"), "-c:v", "mpeg4", "-g", "8", "-bf", "2"),
		"imx.mov":    append(picture("720x608"), "-c:v", "mpeg2video", "-g", "0"),
		"jpeg.mkv":   append(picture("64x48"), "-c:v", "mjpeg"),
		"prores.mov": append(picture("64x48"), "-c:v", "prores_ks"),
		"dv.mov":     append(picture("720x576"), "-r", "25", "-pix_fmt", "yuv420p", "-c:v", "dvvideo"),
		"alaw.mov":   {"-i", in("a.wav"), "-c:a", "pcm_alaw"},
		"a.m4a":      {"-i", in("a.wav"), "-c:a", "aac"},
		"text.mov":   {"-i", in("s.srt"), "-c:s", "mov_text"},
	} {
		reftest.FFmpeg(t, append(options, "-bitexact", in(name))...)
	}
	var all []comparison
	add := func(file string, filters ...string) {
		for _, filter := range filters {
			all = append(all, comparison{args: "-i " + file + " -map 0:0 -c copy -bsf " + filter + " -f framecrc -"})
		}
	}
	add("b.mov",
		"trim=5000", "trim=start=3000:preroll=1", "trim=start=3000:preroll=1:preroll_size=2", "trim=start=2:start_type=pkt_index:end=9:end_type=pkt_index",
		"trim=start=200:start_type=msec_pt:end=600:end_type=msec_pt", "trim=start=200:start_type=msec_dt:end=300:end_type=dur_t_msec:preroll=1",
		"trim=end=5:end_type=pkt_index:end_rel=1", "null,trim=end=4000,setts=N", "trim=end=4000,trim=start=1000,null",
		"mpeg4_unpack_bframes", "side_data", "side_data=remove=cpb_properties+displaymatrix", "side_data=select=skip_samples",
	)
	add("a.m4a", "trim=start=1500", "trim=start=1500:end=4000:trim_packets=1", "trim=start=2000:end=5000:preroll=1:preroll_size=1024", "side_data=select=skip_samples", "side_data=remove=skip_samples")
	for _, file := range []string{"a.wav", "alaw.mov"} {
		add(file, "pcm_rechunk", "pcm_rechunk=100", "pcm_rechunk=n=3000:p=0", "pcm_rechunk=r=30000/1001", "pcm_rechunk=frame_rate=25:pad=0", "pcm_rechunk=n=5000,pcm_rechunk=n=7")
	}
	const sidecar = "jpegapp=sidecar="
	add("jpeg.mkv",
		"mjpeg2jpeg", "mjpegadump", "mjpegadump,mjpegadump", "mjpeg2jpeg,mjpegadump", sidecar+strings.Repeat("00000006FFE100046162"+"00000000"+"00000006FFE000046162", 9),
	)
	add("imx.mov", "imxdump")
	add("prores.mov", "prores_metadata", "prores_metadata=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", "prores_metadata=color_trc=7")
	add("dv.mov", "noise=5000,dv_error_marker", "noise=5000,dv_error_marker=sta=Aa+b:color=0x123456", "dv_error_marker=color=red:sta=ok")
	add("text.mov", "mov2textsub", "mov2textsub,text2movsub", "text2movsub")
	for _, c := range []struct{ file, filter string }{
		{"b.mov", "side_data=remove=nosuch"}, {"b.mov", "mjpeg2jpeg"}, {"b.mov", "trim=start=a"}, {"jpeg.mkv", "jpegapp"}, {"a.wav", "pcm_rechunk=n=0"},
	} {
		all = append(all, comparison{args: "-i " + c.file + " -c copy -bsf " + c.filter + " -f framecrc -", failure: true})
	}
	compareAll(t, input, all)
}

// TestDolbyVisionAgainstFFmpeg compares the filters for Dolby Vision. They get random metadata.
func TestDolbyVisionAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	var all []comparison
	add := func(name, filter string) {
		all = append(all, comparison{args: "-i " + name + " -c copy -bsf " + filter + " -f framecrc -"})
	}
	for _, profile := range []uint8{4, 5, 7, 8, 10} {
		packings := []uint8{dovi.PackingNone}
		if profile >= 8 {
			packings = append(packings, dovi.PackingLimited, dovi.PackingExtended)
		}
		for _, packing := range packings {
			config := avcodec.DolbyVision{Major: 1, Profile: profile, Level: 6, HasRPU: 1, HasBase: 1, MetadataPacking: packing}
			if profile == 7 {
				config.HasEnhancement = 1
			}
			name := fmt.Sprintf("%d-%d.mkv", profile, packing)
			write(t, input, name, dovitest.File(t, uint64(profile+packing), config, 100))
			for _, output := range packings {
				add(name, fmt.Sprintf("dovi_rpu=compression=%d", output))
			}
			add(name, "dovi_rpu=strip=1")
			if profile != 10 {
				for _, mode := range []string{"bl", "bl_rpu", "el", "el_rpu"} {
					add(name, "dovi_split="+mode)
				}
			}
		}
	}
	for _, filter := range []string{"dovi_rpu", "dovi_rpu=compression=2", "dovi_rpu=compression=extended"} {
		all = append(all, comparison{args: "-i 7-0.mkv -c copy -bsf " + filter + " -f framecrc -", failure: true})
	}
	compareAll(t, input, all)
}

// TestReorderAgainstFFmpeg compares the presentation times that the filter dts2pts calculates for streams with random headers.
func TestReorderAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	var all []comparison
	for seed := range uint64(12) {
		for _, stream := range []struct {
			format string
			id     avcodec.ID
			make   func(testing.TB, uint64, int) [][]cbs.Unit
		}{{"h264", avcodec.H264, cbstest.H264}, {"hevc", avcodec.HEVC, cbstest.HEVC}} {
			if stream.id == avcodec.HEVC && seed == 5 {
				continue // FFmpeg cannot open this stream.
			}
			name := fmt.Sprintf("%d.%s", seed, stream.format)
			write(t, input, name, cbstest.Reorder(t, stream.id, stream.make(t, seed, 40)))
			all = append(all, comparison{
				args: "-i " + name + " -c copy -copyinkf -bsf setts=dts=N*48000:pts=NOPTS:duration=48000,dts2pts -f framecrc -",
			})
		}
	}
	compareAll(t, input, all)
}

// TestEVCAgainstFFmpeg compares the packets that the demuxer and the filter for EVC find in streams with random headers. The
// Matroska files also contain the key frames and the configuration record.
func TestEVCAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	var all []comparison
	for seed := range uint64(16) {
		name := fmt.Sprintf("%d.evc", seed)
		write(t, input, name, evctest.Stream(seed, 60))
		for _, output := range []string{"", "-bsf evc_frame_merge ", "-ss 1 "} {
			all = append(all, comparison{args: "-i " + name + " -c copy " + output + "-f framecrc -"})
		}
		all = append(all, comparison{args: "-i " + name + " -c copy -bitexact -f matroska -"})
		reftest.FFmpeg(t, "-i", filepath.Join(input, name), "-c", "copy", filepath.Join(input, name+".mp4"))
		all = append(all, comparison{args: "-i " + name + ".mp4 -c copy -f framecrc -"})
	}
	compareAll(t, input, all)
}

// TestCaptionsAgainstFFmpeg compares the filters that change closed captions to ancillary data and back.
func TestCaptionsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	noise := testmedia.Noise(4000)
	for i := 0; i < len(noise); i += 3 {
		noise[i] = 0xFC // The muxer keeps only the captions with this type.
	}
	write(t, input, "c.mov", formattest.Write(t, "mov", formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: "eia_608"}, avutil.Rational{Num: 1, Den: 25})
		},
		// The first packets have a small number of captions, and the last packets have more than the filter permits.
		Packets: formattest.Packets(0, 40, 1, func(i int) ([]byte, bool) { return noise[3*i:][:3*(i*i/15+1)], true }),
	}))
	const write, read = "eia608_to_smpte436m", "smpte436m_to_eia608"
	var all []comparison
	for _, filter := range []string{
		write, write + "," + read, write + "=cdp_frame_rate=60000/1001:initial_cdp_sequence_cntr=65535:line_number=11",
		write + "=wrapping_type=vanc_field_2:sample_coding=8bit_color_diff_parity_error:cdp_frame_rate=film",
		write + "=wrapping_type=77", write + "=wrapping_type=77," + read, write + "=wrapping_type=18:sample_coding=5:cdp_frame_rate=pal," + read,
	} {
		all = append(all, comparison{args: "-i c.mov -map 0 -c copy -bsf " + filter + " -f framecrc -"})
	}
	for _, filter := range []string{
		write + "=sample_coding=1", write + "=sample_coding=10bit_luma", write + "=cdp_frame_rate=26", read,
	} {
		all = append(all, comparison{args: "-i c.mov -map 0 -c copy -bsf " + filter + " -f framecrc -", failure: true})
	}
	compareAll(t, input, all)
}

// TestHeadersAgainstFFmpeg finds the global header in packets with random start codes.
func TestHeadersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	noise := testmedia.Noise(20_000)
	// These bytes are the types of the units that start, contain or end a header.
	kinds := []byte{0xB0, 0xB1, 0xB2, 0xB3, 0xB5, 0xB6, 0xB7, 0xB8, 0x00, 0x01, 0x0D, 0x0E, 0x0F, 0x20}
	var all []comparison
	for _, id := range []avcodec.ID{avcodec.MPEG4, "cavs", "avs2", "avs3"} {
		name := string(id) + ".ts"
		write(t, input, name, formattest.Write(t, "mpegts", formattest.File{
			Setup: func(out *avformat.Output) {
				out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id, Width: 64, Height: 48}, avutil.Rational{Num: 1, Den: 90000})
			},
			Packets: formattest.Packets(0, 60, 3600, func(i int) (data []byte, isKey bool) {
				for j := range 1 + i%6 {
					random := noise[i*60+j*10:]
					data = append(append(data, 0, 0, 1, kinds[int(random[0])%len(kinds)]), random[1:][:3+random[0]%5]...)
				}
				return data, true
			}),
		}))
		for _, filter := range []string{"extract_extradata", "extract_extradata=remove=1", "remove_extra=all"} {
			all = append(all, comparison{args: "-fflags noparse -i " + name + " -map 0 -c copy -copyinkf -bsf " + filter + " -f framecrc -"})
		}
	}
	compareAll(t, input, all)
}
