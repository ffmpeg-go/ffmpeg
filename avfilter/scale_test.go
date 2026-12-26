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

package avfilter_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
)

// TestScaleReference compares the filters scale and scale2ref with FFmpeg.
func TestScaleReference(t *testing.T) {
	const exact = ":flags=bicubic+accurate_rnd+bitexact"
	for _, text := range []string{
		"testsrc2=d=0.4,scale=640:480",
		"testsrc2=d=0.4,scale=qcif",
		"testsrc2=d=0.4,scale=s=100x80" + exact,
		"testsrc2=d=0.4,scale=w=100:h=-1" + exact,
		"testsrc2=d=0.4,scale=-4:101" + exact,
		"testsrc2=d=0.4,scale=-1:-16" + exact,
		"testsrc2=d=0.4,scale=iw/2:ow*3/4+hsub+ovsub" + exact,
		"testsrc2=d=0.4,scale=oh*dar:120" + exact,
		"testsrc2=d=0.4:sar=4/3,scale=200:-1,setsar=sar*2,scale=100:100:reset_sar=1" + exact,
		"testsrc2=d=0.4,setsar=4/3,scale=200:-2:reset_sar=1" + exact,
		"testsrc2=d=0.4,scale=200:200:force_original_aspect_ratio=decrease" + exact,
		"testsrc2=d=0.4,scale=200:200:force_original_aspect_ratio=increase:force_divisible_by=7" + exact,
		"testsrc2=d=0.4,scale=200:200:force_original_aspect_ratio=decrease:force_divisible_by=7" + exact,
		"testsrc2=d=0.4,scale=0:0,format=rgb24",
		"testsrc2=d=0.4,format=pal8",
		"testsrc2=d=0.4,scale=120:90" + exact + ",format=pal8,scale=60:60" + exact,
		"testsrc=d=0.4,format=yuv420p",
		"testsrc=d=0.4,format=yuv444p10,format=gray",
		"testsrc=d=0.4,scale=out_color_matrix=bt709:out_range=full" + exact + ",format=yuv444p",
		"testsrc=d=0.4,scale=out_color_matrix=bt2020:out_range=tv" + exact + ",format=yuv422p",
		"testsrc2=d=0.4,scale=in_color_matrix=bt709:in_range=pc" + exact + ",format=rgb24",
		"testsrc2=d=0.4,scale=in_range=pc:out_range=tv" + exact,
		"testsrc2=d=0.4,scale=100:100:in_chroma_loc=topleft:out_chroma_loc=bottom" + exact,
		"testsrc2=d=0.4,scale=100:100:in_h_chr_pos=0:in_v_chr_pos=128:out_h_chr_pos=64" + exact,
		"testsrc2=d=0.4,scale=100:100:interl=1" + exact,
		"testsrc2=d=0.4,scale=100:100:interl=-1" + exact,
		"testsrc2=d=0.4,scale=100:100:param0=0:param1=0.5" + exact,
		"testsrc2=d=0.4,scale=100:100:scaler=bilinear:scaler_sub=point:sws_flags=accurate_rnd+bitexact",
		"testsrc2=d=0.4,scale=100:100:sws_dither=ed" + exact + ",format=rgb8",
		"testsrc2=d=0.4,scale='100+n*8':'80+t*100':eval=frame,scale=100:100" + exact,
		"testsrc2=d=0.4:alpha=100,scale=100:100:alphablend=checkerboard" + exact + ",format=rgb24",
		"testsrc2=d=0.4,scale=in_primaries=bt2020:in_transfer=smpte2084:out_primaries=bt709:out_transfer=bt709:intent=saturation" + exact,
		"testsrc=d=0.4,scale=100:100:out_primaries=bt2020:out_transfer=arib-std-b67:intent=saturation" + exact + ",format=yuv420p10",
		"testsrc=d=0.4,scale=out_primaries=smpte432:in_transfer=iec61966-2-1:out_transfer=bt709" + exact + ",format=gray",
		"color=s=64x48:d=1[r];testsrc2=d=1[a];[a][r]scale=rw:rh" + exact,
		"color=s=64x48:d=0.3:sar=3/2[r];testsrc2=d=1[a];[a][r]scale=rh*ref_dar:ref_h*2" + exact,
		"color=s=64x48:d=1[r];testsrc2=d=1[a];[a][r]scale=rw+ref_n:rh:eval=frame,scale=50:50" + exact,
		"color=s=64x48:d=0.3[r];testsrc2=d=1[a];[a][r]scale=rw:rh:shortest=1" + exact,
		"color=s=64x48:d=1[r];testsrc2=d=1[a];[a][r]scale2ref=" + exact[1:] + "[b][c];[c]nullsink;[b]null",
		"color=s=64x48:d=1[r];testsrc2=d=1[a];[a][r]scale2ref=w=oh*mdar:h=ih/2" + exact + "[b][c];[b]nullsink;[c]null",
		"color=s=64x48:d=1[r];testsrc2=d=1[a];[a][r]scale2ref=w=oh*mdar:h=ih/2" + exact + "[b][c];[c]nullsink;[b]null",
	} {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestScaleErrors uses incorrect options.
func TestScaleErrors(t *testing.T) {
	for _, options := range []string{
		"ow:10", "10:oh", "main_w:10", "n:10", "size=10x10:h=5", "w=0/0:h=5", "in_color_matrix=ycgco", "in_transfer=9",
		"in_primaries=3", "interl=2", "w=x:h=5",
	} {
		g, _, err := filtertest.NewGraph("testsrc2=d=0.4,scale="+options, avfilter.Formats{})
		g.Close()
		if err == nil {
			t.Errorf("%s: no error", options)
		}
	}
}
