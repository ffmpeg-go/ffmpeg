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

package main

import (
	"strings"
	"testing"
)

// TestGenerate converts a small table that has a macro, an alias and a format without components.
func TestGenerate(t *testing.T) {
	const source = `
#define BAYER8_DESC_COMMON \\
        .nb_components= 1, \\
        .comp = {          \\
            { 0, 1, 0, 0, 2 }, \\
        },
static const AVPixFmtDescriptor av_pix_fmt_descriptors[AV_PIX_FMT_NB] = {
    [AV_PIX_FMT_ONE] = {
        .name = "one",
        .nb_components = 1,
        .comp = {
            { 0, 1, 0, 0, 8 },
        },
        .alias = "uno,1",
    },
    [AV_PIX_FMT_BAYER_X] = {
        .name = "bayer_x",
        BAYER8_DESC_COMMON
        .flags = AV_PIX_FMT_FLAG_RGB | AV_PIX_FMT_FLAG_BAYER,
    },
    [AV_PIX_FMT_VDPAU] = {
        .name = "vdpau",
        .flags = AV_PIX_FMT_FLAG_HWACCEL,
    },
};
`
	const header = "\n    AV_PIX_FMT_VDPAU, ///< text\n    AV_PIX_FMT_OTHER,\n    AV_PIX_FMT_ONE,\n    AV_PIX_FMT_BAYER_X,\n"
	table, err := generate(strings.ReplaceAll(source, `\\`, `\`), header)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(table)), " ")
	for _, want := range []string{
		"PixelFormatVDPAU // vdpau PixelFormatONE // one PixelFormatBAYERX // bayer_x",
		`PixelFormatONE: {"one", "uno,1", 1, 0, 0, 0, [4]PixelComponent{{0, 1, 0, 0, 8}}}`,
		`PixelFormatBAYERX: {"bayer_x", "", 1, 0, 0, PixelRGB | PixelBayer, [4]PixelComponent{{0, 1, 0, 0, 2}}}`,
		`PixelFormatVDPAU: {"vdpau", "", 0, 0, 0, PixelHardware, [4]PixelComponent{}}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the table does not contain %s:\n%s", want, table)
		}
	}
	if _, err := generate(strings.Replace(source, "FLAG_HWACCEL", "FLAG_NEW", 1), header); err == nil {
		t.Error("an unknown flag gives no error")
	}
}
