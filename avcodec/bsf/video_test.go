// Tests for the filters of video streams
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

package bsf

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// fromHex returns bytes. The digits can have spaces between them.
//
// Parameters:
//   - text: the hexadecimal digits.
func fromHex(text string) []byte {
	data, err := hex.DecodeString(strings.ReplaceAll(text, " ", ""))
	if err != nil {
		panic(err)
	}
	return data
}

// These are the extradata records of an H.264 stream and of an HEVC stream, with short parameter sets. The sizes of the
// units have 4 bytes.
const (
	recordH264 = "01 42001E FF E1 0003 674201 01 0002 6811"
	recordHEVC = "01 000000000000000000000000000000000000000000 03 20 0001 0003 400101 21 0001 0003 420101 22 0001 0003 440101"
)

// TestVideoFilters compares the packets with the result of FFmpeg. The slice 6588 is the first one of a picture that starts
// a sequence, and the slice 4188 is the first one of a different picture.
func TestVideoFilters(t *testing.T) {
	record := strings.Replace(recordHEVC, "0000000000 03 20", "0000000003 03 20", 1)
	for _, c := range []struct {
		name, filter string
		codec        avcodec.ID
		options      map[string]string
		extradata    string
		in, want     []string
		header       string // The extradata of the output, or the new extradata that the first packet has.
	}{
		{
			name: "H.264 without parameter sets in the packets", filter: "h264_mp4toannexb", codec: avcodec.H264, extradata: recordH264,
			in:     []string{"00000002 6588 00000002 6508", "00000002 4188"},
			want:   []string{"00000001 674201 00000001 6811 000001 6588 000001 6508", "00000001 4188"},
			header: "00000001 674201 00000001 6811",
		},
		{
			name: "H.264 with parameter sets in the packets", filter: "h264_mp4toannexb", codec: avcodec.H264, extradata: recordH264,
			in:     []string{"00000003 674202 00000002 6812 00000002 6588"},
			want:   []string{"00000001 674202 00000001 6812 000001 6588"},
			header: "00000001 674201 00000001 6811",
		},
		{
			name: "H.264 with start codes", filter: "h264_mp4toannexb", codec: avcodec.H264, extradata: "00000001 674201",
			in: []string{"00000001 6588"}, want: []string{"00000001 6588"}, header: "00000001 674201",
		},
		{
			name: "HEVC", filter: "hevc_mp4toannexb", codec: avcodec.HEVC, extradata: record,
			in:     []string{"00000003 260188", "00000003 020188"},
			want:   []string{"00000001 400101 00000001 420101 00000001 440101 00000001 260188", "00000001 020188"},
			header: "00000001 400101 00000001 420101 00000001 440101",
		},
		{
			name: "H.264 header", filter: "extract_extradata", codec: avcodec.H264, options: map[string]string{"remove": "1"},
			in:     []string{"00000001 674201 00000001 6811 000001 6588", "000001 4188"},
			want:   []string{"00000001 6588", "000001 4188"},
			header: "00000001 674201 00 00000001 6811",
		},
		{
			name: "MPEG-4 header", filter: "extract_extradata", codec: avcodec.MPEG4, options: map[string]string{"remove": "1"},
			in: []string{"000001B0 01 000001B6 5588"}, want: []string{"000001B6 5588"}, header: "000001B0 01",
		},
		{
			name: "MPEG-2 header", filter: "remove_extra", codec: avcodec.MPEG2Video, options: map[string]string{"freq": "all"},
			in: []string{"000001B3 11 000001B5 22 00000100 33"}, want: []string{"00000100 33"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			format := &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: c.codec, Extradata: fromHex(c.extradata)}}
			f, err := avcodec.NewBitstreamFilter(c.filter, format, c.options)
			if err != nil {
				t.Fatal(err)
			}
			got, header := []string{}, format.Extradata
			for i, data := range c.in {
				p := &avcodec.Packet{Data: fromHex(data), Key: i == 0}
				if err := f.Filter(p, func(p *avcodec.Packet) error {
					if side := p.SideData.Get(avcodec.SideNewExtradata); side != nil {
						header = side
					}
					got = append(got, hex.EncodeToString(p.Data))
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			for i, want := range c.want {
				if i >= len(got) || got[i] != hex.EncodeToString(fromHex(want)) {
					t.Errorf("got the packets %v, want %v", got, c.want)
					break
				}
			}
			if !bytes.Equal(header, fromHex(c.header)) {
				t.Errorf("got the extradata %x, want %s", header, c.header)
			}
		})
	}
}

// FuzzVideoFilters gives records and packets that the fuzzer makes to the filters.
func FuzzVideoFilters(f *testing.F) {
	f.Add(fromHex(recordH264), fromHex("00000002658800000002418800000001"), uint8(0))
	f.Add(fromHex(recordHEVC), fromHex("0000000326018800000003020188"), uint8(1))
	f.Add(fromHex(recordHEVC), fromHex("000001674201000001681100000165880000014188"), uint8(3))
	filters := []struct {
		name  string
		codec avcodec.ID
	}{
		{"h264_mp4toannexb", avcodec.H264}, {"hevc_mp4toannexb", avcodec.HEVC}, {"vvc_mp4toannexb", avcodec.VVC},
		{"extract_extradata", avcodec.H264}, {"extract_extradata", avcodec.HEVC}, {"extract_extradata", avcodec.VVC},
		{"extract_extradata", "lcevc"}, {"extract_extradata", avcodec.AV1}, {"extract_extradata", avcodec.VC1},
		{"extract_extradata", avcodec.MPEG2Video}, {"remove_extra", avcodec.H264}, {"remove_extra", avcodec.HEVC},
		{"remove_extra", avcodec.AV1}, {"remove_extra", avcodec.VC1},
	}
	f.Fuzz(func(_ *testing.T, extradata, packet []byte, kind uint8) {
		c := filters[int(kind)%len(filters)]
		format := &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: c.codec, Extradata: extradata}}
		filter, err := avcodec.NewBitstreamFilter(c.name, format, nil)
		if err != nil {
			return
		}
		_ = filter.Filter(&avcodec.Packet{Data: packet, Key: true}, func(*avcodec.Packet) error { return nil })
	})
}
