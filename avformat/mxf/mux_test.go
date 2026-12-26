// Tests for the MXF muxers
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

package mxf_test

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/avcodec/bsf"
	_ "github.com/avsuite-go/ffmpeg/avcodec/smpte436"
	_ "github.com/avsuite-go/ffmpeg/avformat/avi"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	_ "github.com/avsuite-go/ffmpeg/avformat/mov"
	_ "github.com/avsuite-go/ffmpeg/avformat/wav"
)

// sources is an archive with small files that FFmpeg made. Each file has a different codec or type of picture.
const sources = "files.zip"

// decoded returns a function that sets the properties of the video. A decoder usually finds them, but this package does not have
// the decoders.
//
// Parameters:
//   - format: the name of the pixel format.
//   - color: the properties of the colors.
func decoded(format string, color avutil.Color) func(*avformat.Input) {
	return func(in *avformat.Input) {
		s := in.Streams[0]
		s.PixelFormat, _ = avutil.ParsePixelFormat(format)
		s.Color = color
		if s.ID == "prores" {
			s.FieldOrder, s.Profile = avcodec.FieldProgressive, avcodec.KnownGrade(3)
		}
	}
}

// TestWrite compares the files that the muxers make with earlier results, which were equal to the files of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, sources, []formattest.Rewrite{
		{File: "mpeg2.mov", Format: "mxf", Sum: "54e5f514b88dc221d49bc1f51238c130"},
		{File: "fields.mov", Format: "mxf", Sum: "374f2d722b287be9d0faeab64fcce809"},
		{File: "d10.mov", Format: "mxf", Sum: "4c0e7109a91d54bd9658b00bbb120a8d"},
		{File: "d10.mov", Format: "mxf_d10", Sum: "abfe314cc4c1c6b3976bec8418bdc4a9"},
		{File: "h264.mp4", Format: "mxf", Sum: "f888f96d7dc8b8948c117dbb76c916de", Prepare: decoded("yuv420p", avutil.Color{Location: avutil.ChromaLeft})},
		{File: "h264.mp4", Format: "mxf_opatom", Sum: "f5d16865bfe3c68c49f45b211a99e5ce", Prepare: decoded("yuv420p", avutil.Color{Location: avutil.ChromaLeft})},
		{File: "class50.mxf", Format: "mxf", Sum: "29d8e5ef5e0993fa8fb2eef444cc2fe9", Prepare: decoded("yuv422p10le", avutil.Color{Location: avutil.ChromaLeft})},
		{File: "class100.mxf", Format: "mxf", Sum: "2d1ed53594d0d34bc904839692963783", Prepare: decoded("yuv420p", avutil.Color{Location: avutil.ChromaLeft})},
		{File: "captions.mov", Format: "mxf", Sum: "5d57be89818c986e08bc3fef633ee506"},
		{File: "ancillary.mxf", Format: "mxf", Sum: "798066b75a672831bb2355e658b7d973"},
		{File: "sound.wav", Format: "mxf_opatom", Sum: "4a9603fe7b5a9e3d9bb356a2d9d84d0b"},
		{File: "dv.avi", Format: "mxf", Sum: "1e2d83f7342606e3c27367f1141ba4e7", Prepare: decoded("yuv420p", avutil.Color{Location: avutil.ChromaTopleft})},
		{File: "dv.avi", Format: "mxf_opatom", Sum: "d236c6fe8ff833ba917551ab3c2f6e61", Prepare: decoded("yuv420p", avutil.Color{Location: avutil.ChromaTopleft})},
		{File: "dnxhd.mov", Format: "mxf", Sum: "cf3300f9829409951f1efcdb45d7b850", Prepare: decoded("yuv422p", avutil.Color{Range: avutil.RangeLimited, Space: avutil.SpaceBT709})},
		{File: "dnxhd.mov", Format: "mxf_opatom", Sum: "3f9d3367119cb58edc71aa3a45b47012", Prepare: decoded("yuv422p", avutil.Color{Range: avutil.RangeLimited, Space: avutil.SpaceBT709})},
		{File: "dnxhr.mov", Format: "mxf", Sum: "8dee2b8e7ad9269b5bd671573be266ea", Prepare: decoded("yuv422p", avutil.Color{Range: avutil.RangeLimited, Space: avutil.SpaceBT709})},
		{File: "dnxhr.mov", Format: "mxf_opatom", Sum: "650ff62082c95063c6a60e72cf967295", Prepare: decoded("yuv422p", avutil.Color{Range: avutil.RangeLimited, Space: avutil.SpaceBT709})},
		{File: "prores.mov", Format: "mxf", Sum: "63c82099c3e160c10daed8b1770d86f9", Prepare: decoded("yuv422p10le", avutil.Color{Range: avutil.RangeLimited})},
		{File: "prores.mov", Format: "mxf_opatom", Sum: "da325f0f25cfa1f5c44be3e60846f80a", Prepare: decoded("yuv422p10le", avutil.Color{Range: avutil.RangeLimited})},
		{File: "ffv1.mkv", Format: "mxf", Sum: "fab68c499b8cd59a1cfc7c43ca92459b", Prepare: decoded("yuv420p", avutil.Color{Range: avutil.RangeLimited})},
		{File: "ffv1.mkv", Format: "mxf_opatom", Sum: "f27a10e7977182771fb7a37b7238a80d", Prepare: decoded("yuv420p", avutil.Color{Range: avutil.RangeLimited})},
		{File: "ffv1old.mkv", Format: "mxf", Sum: "fc98ef235b72430ab3b5109219f40489", Prepare: decoded("yuv444p", avutil.Color{Range: avutil.RangeLimited})},
		{File: "ffv1old.mkv", Format: "mxf_opatom", Sum: "af69fa88990854a87910296b2a1a1911", Prepare: decoded("yuv444p", avutil.Color{Range: avutil.RangeLimited})},
		{File: "jpeg2000.mkv", Format: "mxf", Sum: "b7483eb161be335cad8bfe2905e557dc", Prepare: decoded("yuv420p", avutil.Color{Range: avutil.RangeLimited})},
		{File: "jpeg2000.mkv", Format: "mxf_opatom", Sum: "263a08a9085311f8a678bf9899f153fb", Prepare: decoded("yuv420p", avutil.Color{Range: avutil.RangeLimited})},
	})
}

// TestOptions compares the comments, the timecode and the other values of the options with an earlier result, which was equal to
// the file of FFmpeg.
func TestOptions(t *testing.T) {
	formattest.CheckArchiveRemux(t, sources, []formattest.Rewrite{{
		File: "mpeg2.mov", Format: "mxf", Options: map[string]string{"store_user_comments": "0", "signal_standard": "smpte274m"}, Sum: "6469b1e812718cb398c381a4f0751aae",
		Prepare: addTags,
	}, {
		File: "mpeg2.mov", Format: "mxf", Sum: "63fdb2a4540d1d0d2722bf81262e100d", Prepare: addTags,
	}})
}

// addTags adds tags that have a special function in the files.
//
// Parameters:
//   - in: the input.
func addTags(in *avformat.Input) {
	for name, value := range map[string]string{"timecode": "01:02:03:04", "reel_name": "tape", "company_name": "A", "comment_take": "\u00e9t\u00e9\U0001F600"} {
		in.Metadata.Set(name, value)
	}
}

// TestDamagedPackets writes packets with errors. The muxers can return an error, but they must not panic.
func TestDamagedPackets(t *testing.T) {
	const copies = 40
	random := rand.New(rand.NewPCG(1, 2))
	files := formattest.Archive(t, sources)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		in, packets := formattest.Read(t, "", files[name], nil)
		for _, s := range in.Streams {
			if s.Type == avcodec.Video && s.PixelFormat == avutil.PixelNone {
				s.PixelFormat, _ = avutil.ParsePixelFormat("yuv420p")
			}
		}
		for i := range copies {
			format := []string{"mxf", "mxf_opatom"}[i%2]
			f := formattest.Copy(in, packets[:min(len(packets), 6)], nil)
			for j := range f.Packets {
				f.Packets[j] = *damagePacket(random, packets[j])
			}
			tryWrite(t, format, f)
		}
	}
}

// damagePacket returns a copy of a packet with changes in some bytes at its start. Some copies are shorter.
//
// Parameters:
//   - random: the source of the changes.
//   - p: the packet.
func damagePacket(random *rand.Rand, p *avcodec.Packet) *avcodec.Packet {
	const header, changes = 700, 8
	data := slices.Clone(p.Data)
	if random.IntN(3) == 0 {
		data = data[:random.IntN(min(len(data), header)+1)]
	}
	for range random.IntN(changes) {
		if len(data) > 0 {
			data[random.IntN(min(len(data), header))] = byte(random.Uint32())
		}
	}
	damaged := &avcodec.Packet{PTS: p.PTS, DTS: p.DTS, Duration: p.Duration, Stream: p.Stream, Key: p.Key}
	damaged.SetBuffer(nil, data)
	return damaged
}

// tryWrite writes a file and ignores the errors.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the format.
//   - f: the contents.
func tryWrite(tb testing.TB, format string, f formattest.File) {
	descriptor, err := avformat.MuxerByName(format)
	if err != nil {
		tb.Fatal(err)
	}
	out := avformat.NewOutput(&testmedia.Memory{}, descriptor)
	f.Setup(out)
	if out.WriteHeader(nil) == nil {
		for i := range f.Packets {
			if out.WritePacket(f.Packets[i].Share()) != nil {
				break
			}
		}
	}
	_ = out.Close()
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "", formattest.Archive(b, sources)["fields.mov"], nil)
	formattest.BenchmarkWrite(b, "mxf", formattest.Copy(in, packets, nil))
}
