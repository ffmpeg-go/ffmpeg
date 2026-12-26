// Tests of still pictures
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
	"encoding/binary"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// cameraData returns EXIF metadata with a rotation, and with the private data that gives the strength of a gain map of Apple.
func cameraData() []byte {
	value := func(tag uint16, num, den uint32) exif.Entry {
		data := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, num), den)
		return exif.Entry{Tag: tag, Type: exif.SignedRational, Data: data}
	}
	directory := func(tag uint16, entries ...exif.Entry) exif.Entry {
		return exif.Entry{Tag: tag, Type: exif.Subdirectory, Directory: &exif.Directory{Entries: entries}}
	}
	private := directory(exif.MakerNote, value(0x21, 3, 2), value(0x30, 1, 2))
	private.Lead = []byte("Apple iOS\x00\x00\x01MM")
	d := &exif.Directory{Entries: []exif.Entry{
		{Tag: exif.Orientation, Type: exif.Short, Data: []byte{6, 0}}, directory(exif.Camera, private),
	}}
	return d.Append(nil, exif.Offset)
}

// pictureFile returns a file with these still pictures:
//
//   - 1 is a picture in the tiles 2 and 3. It is the primary picture, and it has metadata and an alpha channel.
//   - 4 is the alpha channel, and 5 is a gain map as in the files of Apple.
//   - 6 is a picture on which the picture 2 lies two times.
//   - 7 is made from the picture 2 and the gain map 8, as in ISO 21496-1.
//   - 9 is EXIF metadata.
func pictureFile() []byte {
	gain, err := (&avcodec.GainMap{
		BaseRoom: avcodec.SideRational{Num: 0, Den: 1}, AlternateRoom: avcodec.SideRational{Num: 5, Den: 2}, ChannelCount: 1,
		Channels: [3]avcodec.GainMapChannel{{
			Min: avcodec.SideRational{Num: -1, Den: 2}, Max: avcodec.SideRational{Num: 5, Den: 2}, Gamma: avcodec.SideRational{Num: 1, Den: 1},
			BaseOffset: avcodec.SideRational{Num: 1, Den: 64}, AlternateOffset: avcodec.SideRational{Num: 1, Den: 64},
		}},
	}).Append([]byte{0})
	if err != nil {
		panic(err)
	}
	items := []struct {
		kind, name string
		data       []byte
		inside     uint16
		hidden     uint32
	}{
		{"grid", "main", []byte{0, 0, 0, 1, 0, 120, 0, 40}, 1, 0},
		{"jpeg", "left", testmedia.Noise(50), 0, 0},
		{"jpeg", "", testmedia.Noise(60), 0, 1},
		{"jpeg", "alpha", testmedia.Noise(70), 0, 1},
		{"jpeg", "", testmedia.Noise(80), 0, 1},
		{"iovl", "", []byte{0, 0, 0, 1, 0, 2, 0, 3, 0, 4, 1, 0, 0, 200, 0, 0, 0, 0, 0, 70, 0, 5}, 1, 0},
		{"tmap", "", gain, 0, 0},
		{"jpeg", "", testmedia.Noise(90), 0, 1},
		{"Exif", "", cameraData(), 0, 1},
	}
	kind := atom("ftyp", "mif1", uint32(0), "mif1jpeg")
	var inner, media, locations, infos []byte
	for i, item := range items {
		id, position := uint16(i+1), &media
		if item.inside != 0 {
			position = &inner
		}
		base := 0
		if item.inside == 0 {
			base = len(kind) + 8
		}
		locations = slices.Concat(locations,
			atom("", id, item.inside, uint16(0), uint16(1), uint32(base+len(*position)), uint32(len(item.data)))[4:])
		infos = append(infos, atom("infe", 2<<24|item.hidden, id, uint16(0), item.kind, item.name, zeros(1))...)
		*position = append(*position, item.data...)
	}
	reference := func(kind string, from uint16, to ...uint16) []byte { return atom(kind, from, uint16(len(to)), to) }
	size := func(width, height uint32) []byte { return atom("ispe", uint32(0), width, height) }
	purpose := func(name string) []byte { return atom("auxC", uint32(0), name, zeros(1)) }
	return slices.Concat(kind, atom("mdat", media), atom("meta", uint32(0),
		atom("hdlr", uint32(0), uint32(0), "pict", zeros(13)),
		atom("pitm", uint32(0), uint16(1)),
		atom("iloc", uint32(1<<24), uint16(0x4400), uint16(len(items)), locations),
		atom("iinf", uint32(0), uint16(len(items)), infos),
		atom("iref", uint32(0),
			reference("dimg", 1, 2, 3), reference("dimg", 6, 2, 2), reference("dimg", 7, 2, 8), reference("cdsc", 9, 1),
			reference("auxl", 4, 1), reference("auxl", 5, 1), reference("auxl", 8, 2)),
		atom("iprp",
			atom("ipco", size(120, 40), size(70, 40), size(50, 40), purpose("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"),
				purpose("urn:com:apple:photo:2020:aux:hdrgainmap"), atom("irot", []byte{1}), atom("imir", []byte{1}),
				atom("colr", "prof", "profile"), atom("colr", "nclx", uint16(1), uint16(13), uint16(6), []byte{0x80})),
			atom("ipma", uint32(0), uint32(8),
				uint16(1), []byte{4, 1, 6, 7, 8}, uint16(2), []byte{2, 2, 9}, uint16(3), []byte{2, 3, 9},
				uint16(4), []byte{2, 1, 4}, uint16(5), []byte{2, 2, 5}, uint16(6), []byte{1, 1},
				uint16(7), []byte{1, 2}, uint16(8), []byte{2, 3, 5})),
		atom("idat", inner)))
}

// TestPictures reads a file with still pictures. FFmpeg gives the same groups.
func TestPictures(t *testing.T) {
	in, packets := formattest.Read(t, "", pictureFile(), nil)
	const want = `1 Tile Grid {CodedWidth:120 CodedHeight:40 Tiles:[{Entry:0 Horizontal:0 Vertical:0} {Entry:1 Horizontal:70 Vertical:0}] Background:[0 0 0 0] HorizontalOffset:0 VerticalOffset:0 Width:120 Height:40 SideData:[]}, disposition 1, entries 2 3, EXIF metadata (104), Display Matrix (36), ICC Profile (7)
6 Tile Grid {CodedWidth:256 CodedHeight:200 Tiles:[{Entry:0 Horizontal:0 Vertical:0} {Entry:0 Horizontal:70 Vertical:5}] Background:[1 2 3 4] HorizontalOffset:0 VerticalOffset:0 Width:256 Height:200 SideData:[]}, disposition 0, entries 2
7 Gain Map (Split base rendition and gain map) {Kind:2 Enhancement:1 Width:70 Height:40}, disposition 0, entries 2 8
4 Alpha (Split color and alpha channels) {Kind:3 Enhancement:1 Width:120 Height:40}, disposition 0, entries group 1 4, EXIF metadata (104), Display Matrix (36), ICC Profile (7)
5 Gain Map (Split base rendition and gain map) {Kind:2 Enhancement:1 Width:120 Height:40}, disposition 0, entries group 1 5, Display Matrix (36), ICC Profile (7)
`
	if got := formattest.DescribeGroups(in); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	var sizes []int
	for _, p := range packets {
		sizes = append(sizes, len(p.Data))
	}
	if !slices.Equal(sizes, []int{50, 60, 70, 80, 90}) {
		t.Errorf("the packets have the sizes %v", sizes)
	}
	gain, _ := avcodec.UnpackSideData[avcodec.GainMap](in.Streams[3].SideData.Get(avcodec.SideGainMap))
	if want := (avcodec.SideRational{Num: 4303, Den: 2000}); gain.AlternateRoom != want || gain.Channels[0].Max != want {
		t.Errorf("the gain map of Apple is %+v", gain)
	}
	d, err := exif.Parse(in.Groups[0].SideData.Get(avcodec.SideEXIF), exif.TIFF)
	if err != nil || d.Get(exif.Orientation) != nil || d.Find(exif.Camera, exif.MakerNote) == nil {
		t.Errorf("the EXIF metadata is %+v, error %v", d, err)
	}
}

// TestTrackGroups reads files with tracks that refer to other tracks.
func TestTrackGroups(t *testing.T) {
	// second returns a file with two tracks. The second track has no samples, and it refers to the first track.
	second := func(reference, format string, configuration ...byte) []byte {
		description := atom(format, zeros(6), uint16(1), zeros(16), uint16(32), uint16(24), zeros(50), configuration)
		tables := atom("stbl", atom("stsd", uint32(0), uint32(1), description), atom("stts", zeros(8)), atom("stsc", zeros(8)),
			atom("stsz", zeros(12)), atom("stco", zeros(8)))
		return videoFile(nil, nil, atom("trak",
			atom("tkhd", uint32(3), uint32(0), uint32(0), uint32(2), uint32(0), uint32(0), zeros(16), matrix, zeros(8)),
			atom("tref", atom(reference, uint32(1))),
			atom("mdia", atom("mdhd", uint32(0), uint32(0), uint32(0), uint32(1000), uint32(0), uint16(0x55C4), uint16(0)),
				atom("hdlr", uint32(0), "mhlr", "vide", zeros(12), zeros(1)), atom("minf", tables))))
	}
	enhancement := atom("dvcC", []byte{1, 0, 7<<1 | 0, 1<<3 | 6}, zeros(20)) // Profile 7 with a reference layer and no base layer.
	for _, c := range []struct {
		file []byte
		want string
	}{
		{second("cdsc", "avc1"), "1 Track Reference {Metadata:1}, disposition 0, entries 1 2\n"},
		{second("sbas", "lvc1"), "2 LCEVC (Split video and enhancement) {Kind:0 Enhancement:1 Width:32 Height:24}, disposition 0, entries 1 2\n"},
		{second("vdep", "dvh1", append(enhancement, atom("hvcC", zeros(23))...)...),
			"2 Dolby Vision (Split base and enhancement layer) {Kind:1 Enhancement:1 Width:64 Height:48}, disposition 0, entries 1 2\n"},
		{second("vdep", "hvc1"), ""},
	} {
		in, _ := formattest.Read(t, "", c.file, nil)
		if got := formattest.DescribeGroups(in); got != c.want {
			t.Errorf("got\n%swant\n%s", got, c.want)
		}
	}
}
