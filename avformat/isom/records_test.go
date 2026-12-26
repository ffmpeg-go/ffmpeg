// Tests for the configuration records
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

package isom

import (
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestRecords compares configuration records with the records of the C version. The parameter sets come from the samples of
// its test suite.
func TestRecords(t *testing.T) {
	for _, c := range []struct {
		name          string
		write         func(dst, extradata []byte, complete bool) ([]byte, error)
		complete      bool
		input, output string
	}{
		{
			"hevc", AppendHEVC, false,
			"0000000140010c01ffff0160000003000003000003000003005a949024000000000142010101600000030000030000030000" +
				"03005aa0068201e1fe59499246d861622aa4c4c32fb3ebcdf967d7851189cbb200000000014401c1a5581120",
			"0101600000000000000000005af000fcfdf8f800000f03200001001940010c01ffff0160000003000003000003000003005a" +
				"94902421000100304201010160000003000003000003000003005aa0068201e1fe59499246d861622aa4c4c32fb3ebcdf967" +
				"d7851189cbb222000100074401c1a5581120",
		},
		{
			"hevc with a clock", AppendHEVC, false,
			"0000000140010c01ffff0160000003000003000003000003003f970240000000000142010101600000030000030000030000" +
				"03003fa00d080f1fe5979246d871792493f9e7f3cbffffff3f9fcfcfe778001f80041eb000cdfe603d88f62333ca5e009240" +
				"2be014d0049300492015f00a6802499000000000014401c19097c089",
			"0101600000000000000000003ff000fcfdf8f800000f03200001001940010c01ffff0160000003000003000003000003003f" +
				"97024021000100524201010160000003000003000003000003003fa00d080f1fe5979246d871792493f9e7f3cbffffff3f9f" +
				"cfcfe778001f80041eb000cdfe603d88f62333ca5e0092402be014d0049300492015f00a6802499022000100074401c19097" +
				"c089",
		},
		{
			"hevc with two layers", AppendHEVC, false,
			"0000000140010c11ffff016000000300000300000300000300009491941700200028c46970602000000300f8800000030000" +
				"08d00800080a01f85293d2000000000142010101600000030000030000030000030000a01020207f96526491b61a588aa931" +
				"30cbecfaf37e59f5e1446272eda80800000000014401c5a55811500a0000000142310e859246d869622aa4c4c32fb3ebcdf9" +
				"67d7851189cbb6a06000000000014431485b75813500a0",
			"01016000000000000000000000f000fcfdf8f800000f03200001003940010c11ffff01600000030000030000030000030000" +
				"9491941700200028c46970602000000300f880000003000008d00800080a01f85293d2210001003142010101600000030000" +
				"030000030000030000a01020207f96526491b61a588aa93130cbecfaf37e59f5e1446272eda80822000100084401c5a55811" +
				"500a",
		},
		{
			"hevc record with transparency", AppendHEVC, false,
			"010160000000b000000000005df000fcfdf8f800000f04a00001002840010c11ffff016000000300b0000003000003005d17" +
				"02ff5d08000830285280f00088500f5c5e90a100020029420101016000000300b0000003000003005da00f080447d6205ee4" +
				"5914bff2e7f13fac05a8101010040029420901016000000300b0000003000003005d4803c20111f58817b916452ffcb9fc4f" +
				"eb016e04040401a2000200074401c072f053240008440948063860a64827000100094e01a50410007f9080",
			"010160000000b000000000005df000fcfdf8f800000f04200001002840010c11ffff016000000300b0000003000003005d17" +
				"02ff5d08000830285280f00088500f5c5e902100010029420101016000000300b0000003000003005da00f080447d6205ee4" +
				"5914bff2e7f13fac05a81010100422000100074401c072f0532427000100094e01a50410007f9080",
		},
		{
			"vvc", AppendVVC, false,
			"000000010079000d02308000c00d0403c23500bd11ba211a214991984d958c10209e116b5ad6b5ad6b5b8fefaec620400000" +
				"000001008100000d0403c22e031ec08000",
			"ff00155f0102308000034001e00000020f0001002c0079000d02308000c00d0403c23500bd11ba211a214991984d958c1020" +
				"9e116b5ad6b5ad6b5b8fefaec62040100001000d008100000d0403c22e031ec080",
		},
		{
			"vvc with layers", AppendVVC, false,
			"0000000100711040004c0180802233800033808a150068201e159000000000010079010d2223c000c03440f235005f446e88" +
				"4688526466136563040827821a2e2222225f11112ea22225dc4444b9222225cb11112e68888973c44456fc9f97fcbfa97f72" +
				"fe497f2cbf9a5fcf2fe225f5112fb8897c9112f96225f3444be788b8fefaec62040000000001008100003440f229080167b0" +
				"2000",
			"ff00155f012233800000d000780000030e0001001700711040004c0180802233800033808a150068201e15900f0001006500" +
				"79010d2223c000c03440f235005f446e884688526466136563040827821a2e2222225f11112ea22225dc4444b9222225cb11" +
				"112e68888973c44456fc9f97fcbfa97f72fe497f2cbf9a5fcf2fe225f5112fb8897c9112f96225f3444be788b8fefaec6204" +
				"100001000d008100003440f229080167b020",
		},
		{
			"av1", AppendAV1, true,
			"0a1d040000000400000061780000000a530000035f915f90bbb77e33efe601",
			"81000c000a1d040000000400000061780000000a530000035f915f90bbb77e33efe601",
		},
		{
			"h264", func(dst, extradata []byte, _ bool) ([]byte, error) { return AppendAVC(dst, extradata) }, false,
			"0000000167640028ac2b603c0113f200000168ee3cb0",
			"01640028ffe1000b67640028ac2b603c0113f201000468ee3cb0fdf8f800",
		},
		{
			"evc", AppendEVC, true,
			"000000143200808f008101820283038420208316c001a020000000043400fb02",
			"01011e01020304050607085200400030030298000100143200808f008101820283038420208316c001a02099000100043400fb02",
		},
		{
			"lcevc", func(dst, extradata []byte, _ bool) ([]byte, error) { return AppendLCEVC(dst, extradata) }, false,
			"000000017bffe5070004b400500002400140a10843d0800080",
			"01000140ff0000028000000168ff011d000100157bffe5070004b400500002400140a10843d0800080",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, err := hex.DecodeString(c.input)
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.write([]byte{1, 2}, input, c.complete)
			if err != nil || hex.EncodeToString(got) != "0102"+c.output {
				t.Errorf("got %x and the error %v, want %s", got, err, c.output)
			}
			// Damaged parameter sets must not cause a panic.
			for i := range input {
				input[i] ^= 0x55
				_, _ = c.write(nil, input, c.complete)
				_, _ = c.write(nil, input[:i], c.complete)
				input[i] ^= 0x55
			}
		})
	}
}

// TestVP9 finds the format from the stream and from the first frame.
func TestVP9(t *testing.T) {
	stream := avcodec.Parameters{Width: 352, Height: 288, PixelFormat: avutil.PixelFormatYUV420P}
	frame := []byte{0x82, 0x49, 0x83, 0x42, 0x20} // Profile 0 with the matrix of BT.601 and the usual range.
	for _, c := range []struct {
		rate   int
		format avutil.PixelFormat
		want   VP9Features
	}{
		{0, avutil.PixelFormatYUV420P, VP9Features{Level: 20, Chroma: 1, BitDepth: 8}},
		{60, avutil.PixelFormatYUV420P, VP9Features{Level: 21, Chroma: 1, BitDepth: 8}},
		{30, avutil.PixelFormatYUV444P, VP9Features{Level: 20, BitDepth: 8, Chroma: 3}},
	} {
		stream.PixelFormat = c.format
		got, err := FindVP9Features(&stream, frame, avutil.Rational{Num: c.rate, Den: 1})
		if err != nil || got != c.want {
			t.Errorf("%s at %d frames each second: got %+v and the error %v, want %+v", c.format, c.rate, got, err, c.want)
		}
	}
	stream.PixelFormat = avutil.PixelNone
	if _, err := FindVP9Features(&stream, frame, avutil.Rational{}); err == nil {
		t.Error("there is no error for a stream without a pixel format")
	}
}

// TestAPV collects the formats of the frames. A format must occur only one time in the record.
func TestAPV(t *testing.T) {
	packet, err := hex.DecodeString("61507631" + "0000001a01000100" + "21216000014000" + "00b422000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	var record APVRecord
	for range 2 {
		if err := record.Add(packet); err != nil {
			t.Fatal(err)
		}
	}
	const want = "0101" + "0101" + "01212103" + "00000140" + "000000b4" + "2200"
	if got := hex.EncodeToString(record.AppendTo(nil)); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	for i := range packet {
		if record.Add(packet[:i]) == nil && i != 4 {
			t.Errorf("there is no error for a packet of %d bytes", i)
		}
	}
}

// FuzzRecords writes configuration records from random parameter sets.
func FuzzRecords(f *testing.F) {
	f.Add([]byte("\x00\x00\x00\x01\x40\x01\x0c\x01"), true)
	f.Add([]byte("\x00\x00\x01\x00\x79\x00\x8d\x02"), false)
	f.Fuzz(func(_ *testing.T, data []byte, complete bool) {
		for _, write := range []func([]byte, []byte, bool) ([]byte, error){AppendHEVC, AppendLayeredHEVC, AppendVVC, AppendAV1, AppendEVC} {
			_, _ = write(nil, data, complete)
		}
		_, _ = AppendAVC(nil, data)
		_, _ = AppendLCEVC(nil, data)
		_, _ = FindVP9Features(&avcodec.Parameters{PixelFormat: avutil.PixelFormatYUV420P}, data, avutil.Rational{})
		_ = new(APVRecord).Add(data)
	})
}
