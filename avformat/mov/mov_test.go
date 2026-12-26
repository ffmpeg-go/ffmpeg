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
// Lesser General Public License for more details.

package mov_test

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestRead compares the results with those of FFmpeg, which made the files. They contain MPEG-4 video with AAC audio,
// uncompressed video and audio, or one track with four streams of immersive audio.
func TestRead(t *testing.T) {
	for _, name := range []string{"movie.mp4", "fragments.mp4", "cmaf.mp4", "quicktime.mov", "immersive.mp4"} {
		formattest.CheckReference(t, "", name)
	}
}

// TestDecrypt reads an encrypted file with a correct key, with no key, and with an incorrect key. The checksums are the results
// of the command
//
//	ffmpeg -decryption_key KEY -i encrypted.mp4 -map 0:STREAM -c copy -f md5 -
func TestDecrypt(t *testing.T) {
	const key = "00112233445566778899aabbccddeeff"
	file := formattest.Load(t, "encrypted.mp4")
	for _, options := range []map[string]string{{"decryption_key": key}, {"decryption_keys": "aa=bb:" + key + "=" + key}} {
		_, packets := formattest.Read(t, "", file, options)
		var data [2][]byte
		for _, p := range packets {
			data[p.Stream] = append(data[p.Stream], p.Data...)
		}
		for i, want := range []string{"71ae3c4f7d45cc78704934d9040ed5f6", "dbdba71357a26be766f29bc4cc86d1c0"} {
			if sum := md5.Sum(data[i]); hex.EncodeToString(sum[:]) != want {
				t.Errorf("options %v: the data of stream %d is different", options, i)
			}
		}
	}

	_, packets := formattest.Read(t, "", file, nil)
	info := packets[0].SideData.Get(avcodec.SideEncryption)
	if !bytes.HasPrefix(info, []byte("cenc")) || hex.EncodeToString(info[24:40]) != key {
		t.Errorf("the information about the encryption is %x", info)
	}

	format, err := avformat.DemuxerByName("mov")
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []map[string]string{{"decryption_key": "0011"}, {"decryption_keys": "aa=bb"}} {
		in, err := avformat.NewInput(&testmedia.Memory{Data: file}, "", avformat.InputOptions{Format: format, Private: wrong})
		if err != nil {
			t.Fatal(err)
		}
		if in.ReadPacket(new(avcodec.Packet)) == nil {
			t.Errorf("options %v: no error", wrong)
		}
	}
}

// atom returns an atom.
//
// Parameters:
//   - kind: the name.
//   - parts: the contents. A string and a slice of bytes give their bytes. An integer gives the number of bytes of its type.
func atom(kind string, parts ...any) []byte {
	data := append(make([]byte, 4), kind...)
	for _, part := range parts {
		switch part := part.(type) {
		case string:
			data = append(data, part...)
		case []byte:
			data = append(data, part...)
		default:
			var err error
			if data, err = binary.Append(data, binary.BigEndian, part); err != nil {
				panic(err)
			}
		}
	}
	binary.BigEndian.PutUint32(data, uint32(len(data)))
	return data
}

// zeros returns a number of bytes with the value zero.
func zeros(count int) []byte { return make([]byte, count) }

// Values that many atoms contain.
const one = uint32(0x10000) // The number 1 with 16 bits after the point.

var matrix = []uint32{one, 0, 0, 0, one, 0, 0, 0, 1 << 30}

// videoFile returns a file with one MPEG-4 video stream of 4 frames.
//
// Parameters:
//   - description: atoms for the description of the samples.
//   - track: atoms for the track.
//   - movie: atoms for the movie.
func videoFile(description, track, movie []byte) []byte {
	samples := atom("stbl",
		atom("stsd", uint32(0), uint32(1), atom("mp4v", zeros(6), uint16(1), zeros(16), uint16(64), uint16(48),
			uint32(72)<<16, uint32(72)<<16, uint32(0), uint16(1), zeros(32), uint16(24), int16(-1), description)),
		atom("stts", uint32(0), uint32(1), uint32(4), uint32(40)),
		atom("stsc", uint32(0), uint32(1), uint32(1), uint32(4), uint32(1)),
		atom("stsz", uint32(0), uint32(10), uint32(4)),
		atom("stco", uint32(0), uint32(1), uint32(8+8)))
	media := atom("mdia",
		atom("mdhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(160), uint16(0x55C4), uint16(0)),
		atom("hdlr", uint32(0), "mhlr", "vide", zeros(12), "\x05Video"),
		atom("minf", samples))
	header := atom("tkhd", uint32(3), uint32(0), uint32(0), uint32(1), uint32(0), uint32(160), zeros(16), matrix, 64*one, 48*one)
	return slices.Concat(
		atom("mdat", testmedia.Noise(48)),
		atom("moov", atom("mvhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(160), one, uint16(0x100), zeros(10),
			matrix, zeros(24), uint32(2)), atom("trak", header, track, media), movie))
}

// describedFile returns a file with the atoms that describe the pictures and the movie.
func describedFile() []byte {
	projection := atom("sv3d", atom("svhd", uint32(0), "maker\x00"), atom("proj",
		atom("prhd", uint32(0), 90*one, -45*int32(one), 10*one),
		atom("equi", uint32(0), uint32(1)<<30, uint32(1)<<30, uint32(0), uint32(0))))
	mastering := atom("mdcv", []uint16{13250, 34500, 7500, 3000, 34000, 16000, 15635, 16450}, uint32(10_000_000), uint32(50))
	description := slices.Concat(
		atom("pasp", uint32(4), uint32(3)),
		atom("colr", "nclx", uint16(9), uint16(16), uint16(9), uint8(0x80)),
		atom("clap", uint32(60), uint32(1), uint32(40), uint32(1), uint32(0), uint32(1), uint32(0), uint32(1)),
		mastering,
		atom("clli", uint16(1000), uint16(400)),
		atom("amve", uint32(3_140_000), uint16(15635), uint16(16450)),
		atom("st3d", uint32(0), uint8(1)),
		projection)
	text := func(name, value string) []byte { return atom(name, atom("data", uint32(1), uint32(0), value)) }
	list := atom("ilst",
		text("\xa9nam", "The title"),
		atom("trkn", atom("data", uint32(0), uint32(0), []uint16{0, 3, 9, 0})),
		atom("----", atom("mean", uint32(0), "com.apple.iTunes"), atom("name", uint32(0), "NOTE"), atom("data", uint32(1), uint32(0), "A note")),
		atom("covr", atom("data", uint32(14), uint32(0), "\x89PNG\r\n\x1a\n", testmedia.Noise(30))))
	meta := atom("meta", uint32(0), atom("hdlr", uint32(0), "\x00\x00\x00\x00mdirappl", zeros(9)), list)
	chapters := atom("chpl", uint32(0x01000000), uint32(0), uint8(2), uint64(0), "\x05First", uint64(1_000_000), "\x06Second")
	return videoFile(description, nil, atom("udta", meta, chapters))
}

// TestDescription checks the side data and the metadata of a file.
func TestDescription(t *testing.T) {
	in, packets := formattest.Read(t, "", describedFile(), nil)
	s := in.Streams[0]
	if len(in.Streams) != 2 || len(packets) != 5 {
		t.Fatalf("got %d streams and %d packets", len(in.Streams), len(packets))
	}
	if s.Aspect != (avutil.Rational{Num: 4, Den: 3}) || s.Color.Primaries != avutil.PrimariesBT2020 || s.Color.Range != avutil.RangeFull {
		t.Errorf("the sample aspect is %v and the color is %+v", s.Aspect, s.Color)
	}
	for _, kind := range []avcodec.SideDataType{
		avcodec.SideMasteringDisplay, avcodec.SideContentLightLevel, avcodec.SideAmbientViewing, avcodec.SideStereo3D,
		avcodec.SideSpherical, avcodec.SideFrameCropping,
	} {
		if !s.SideData.Has(kind) {
			t.Errorf("the side data %v is missing", kind)
		}
	}
	for name, want := range map[string]string{"title": "The title", "track": "3/9", "NOTE": "A note"} {
		if got, _ := in.Metadata.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if cover := in.Streams[1]; cover.ID != avcodec.PNG || cover.Disposition&avformat.DispositionAttachedPicture == 0 {
		t.Errorf("the cover has the codec %s and the disposition %v", cover.ID, cover.Disposition)
	}
	if len(in.Chapters) != 2 || in.Chapters[1].Start != 1_000_000 {
		t.Errorf("the chapters are %+v", in.Chapters)
	}
}

// TestCassette reads a track with DV frames that contain the sound.
func TestCassette(t *testing.T) {
	const size = 120000
	frame := zeros(size)
	copy(frame, "\x1F\x07\x00\x3F")
	for segment := 0; segment < size; segment += 12000 {
		copy(frame[segment+6*80+3*16*80+3:], "\x50\x14\x00\x00\x00") // 48 kHz with 16 bits.
	}
	track := func(number uint32) []byte {
		samples := atom("stbl",
			atom("stsd", uint32(0), uint32(1), atom("dvca", zeros(6), uint16(1), zeros(8), uint16(2), uint16(16), zeros(4), uint32(48000)<<16)),
			atom("stts", uint32(0), uint32(1), uint32(2), uint32(1001)),
			atom("stsc", uint32(0), uint32(1), uint32(1), uint32(2), uint32(1)),
			atom("stsz", uint32(0), uint32(size), uint32(2)),
			atom("stco", uint32(0), uint32(1), uint32(8)))
		return atom("trak",
			atom("tkhd", uint32(3), uint32(0), uint32(0), number, uint32(0), uint32(66), zeros(16), matrix, uint32(0), uint32(0)),
			atom("mdia", atom("mdhd", uint32(0), uint32(0), uint32(0), uint32(30000), uint32(2002), uint32(0)),
				atom("hdlr", uint32(0), "mhlr", "soun", zeros(13)), atom("minf", samples)))
	}
	header := atom("mvhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(66), one, uint16(0x100), zeros(10), matrix, zeros(24), uint32(2))
	in, packets := formattest.Read(t, "", slices.Concat(atom("mdat", frame, frame), atom("moov", header, track(1))), nil)
	if len(in.Streams) != 1 || in.Streams[0].ID != "pcm_s16le" || len(packets) != 2 || len(packets[1].Data) != 1600*4 || packets[1].DTS != 1001 {
		t.Errorf("the streams are %+v and the packets are %+v", in.Streams, packets)
	}
}

// TestEdits reads a file with an edit list. The first part is empty, and the second part starts at the third frame.
func TestEdits(t *testing.T) {
	edits := atom("edts", atom("elst", uint32(0), uint32(2), uint32(100), int32(-1), one, uint32(80), int32(80), one))
	_, packets := formattest.Read(t, "", videoFile(nil, edits, nil), nil)
	var times []int64
	for _, p := range packets {
		if !p.Discard {
			times = append(times, p.PTS)
		}
	}
	if !slices.Equal(times, []int64{100, 140}) {
		t.Errorf("the times are %d", times)
	}
	_, packets = formattest.Read(t, "", videoFile(nil, edits, nil), map[string]string{"ignore_editlist": "1"})
	if len(packets) != 4 || packets[0].PTS != 0 {
		t.Errorf("the program does not ignore the edit list")
	}
}

// TestSeek goes to a time in each file and reads the next packet of the video.
func TestSeek(t *testing.T) {
	for _, name := range []string{"movie.mp4", "fragments.mp4", "cmaf.mp4"} {
		for _, together := range []string{"0", "1"} {
			in, packets := formattest.Read(t, "", formattest.Load(t, name), map[string]string{"seek_streams_individually": together})
			for _, time := range []int64{12800 * 9 / 10, 0, 12800 / 2} {
				if err := in.Seek(in.Streams[0], time, avformat.SeekBackward); err != nil {
					t.Fatal(err)
				}
				// Find the last key frame before the time.
				want := int64(math.MinInt64)
				for _, p := range packets {
					if p.Stream == 0 && p.Key && p.DTS <= time {
						want = max(want, p.DTS)
					}
				}
				var p avcodec.Packet
				for {
					if err := in.ReadPacket(&p); err != nil {
						t.Fatal(err)
					}
					if p.Stream == 0 {
						break
					}
				}
				if p.DTS != want {
					t.Errorf("%s: a seek to %d gives the time %d, want %d", name, time, p.DTS, want)
				}
			}
		}
	}
}

// TestPipe reads a file from an input that is not seekable.
func TestPipe(t *testing.T) {
	data := formattest.Load(t, "fragments.mp4")
	_, want := formattest.Read(t, "", data, nil)
	in, err := avformat.NewInput(&testmedia.Memory{Data: data, Pipe: true}, "", avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range want {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			t.Fatal(err)
		}
		if p.PTS != w.PTS || !bytes.Equal(p.Data, w.Data) {
			t.Fatalf("packet %d is different", i)
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	for _, name := range []string{"movie.mp4", "fragments.mp4", "cmaf.mp4", "encrypted.mp4", "quicktime.mov", "immersive.mp4"} {
		formattest.Damage(t, "mov", formattest.Load(t, name), nil)
	}
	formattest.Damage(t, "mov", describedFile(), nil)
	formattest.Damage(t, "mov", pictureFile(), nil)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	files := [][]byte{describedFile(), pictureFile()}
	for _, name := range []string{"movie.mp4", "fragments.mp4", "cmaf.mp4", "encrypted.mp4", "immersive.mp4"} {
		files = append(files, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "mov", nil, files...)
}

// BenchmarkRead measures the speed of the demuxer for a file with 100 000 samples of 1000 bytes.
func BenchmarkRead(b *testing.B) {
	const count, size = 100_000, 1000
	samples := atom("stbl",
		atom("stsd", uint32(0), uint32(1), atom("mjpg", zeros(6), uint16(1), zeros(16), uint16(64), uint16(48), zeros(50))),
		atom("stts", uint32(0), uint32(1), uint32(count), uint32(40)),
		atom("stsc", uint32(0), uint32(1), uint32(1), uint32(count), uint32(1)),
		atom("stsz", uint32(0), uint32(0), uint32(count), slices.Repeat([]uint32{size}, count)),
		atom("stco", uint32(0), uint32(1), uint32(8)))
	media := atom("mdia", atom("mdhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(count*40), uint32(0)),
		atom("hdlr", uint32(0), "mhlr", "vide", zeros(13)), atom("minf", samples))
	header := atom("tkhd", uint32(3), uint32(0), uint32(0), uint32(1), uint32(0), uint32(count*40), zeros(16), matrix, 64*one, 48*one)
	formattest.BenchmarkRead(b, "mov", slices.Concat(atom("mdat", zeros(count*size)), atom("moov",
		atom("mvhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(count*40), zeros(80)), atom("trak", header, media))))
}
