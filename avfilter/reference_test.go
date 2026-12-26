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
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	_ "github.com/avsuite-go/ffmpeg/avcodec/pcm"
	_ "github.com/avsuite-go/ffmpeg/avcodec/png"
	"github.com/avsuite-go/ffmpeg/avfilter"
	_ "github.com/avsuite-go/ffmpeg/avfilter/flow"
	_ "github.com/avsuite-go/ffmpeg/avfilter/movie"
	_ "github.com/avsuite-go/ffmpeg/avfilter/picture"
	_ "github.com/avsuite-go/ffmpeg/avfilter/sound"
	_ "github.com/avsuite-go/ffmpeg/avfilter/source"
	_ "github.com/avsuite-go/ffmpeg/avfilter/visual"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	_ "github.com/avsuite-go/ffmpeg/avformat/pcm"
	_ "github.com/avsuite-go/ffmpeg/avformat/rawvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

// compareSamples runs an audio graph with the two versions and compares the 64-bit samples. It permits a small difference.
//
// Parameters:
//   - text: the description of the graph.
//   - tolerance: the largest permitted difference.
func compareSamples(t *testing.T, text string, tolerance float64) {
	compareReal[float64](t, text, avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDouble)}, tolerance,
		"-c:a", "pcm_f64le", "-f", "f64le")
}

// compareReal runs a graph with the two versions and compares samples with a floating point. It permits a small difference.
//
// Parameters:
//   - text: the description of the graph.
//   - formats: the formats of the output.
//   - tolerance: the largest permitted difference.
//   - args: the arguments for the output of FFmpeg.
func compareReal[T float32 | float64](t *testing.T, text string, formats avfilter.Formats, tolerance float64, args ...string) {
	t.Run(text, func(t *testing.T) {
		t.Parallel()
		command := append([]string{"-filter_complex", text + "[out]", "-map", "[out]"}, args...)
		want := avutil.View[T](reftest.FFmpeg(t, append(command, "-")...))
		g, sink, err := filtertest.NewGraph(text, formats)
		defer g.Close()
		if err != nil {
			t.Fatal(err)
		}
		position := 0
		for {
			frame, err := sink.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range avutil.View[T](filtertest.FrameBytes(t, frame)) {
				if position < len(want) && !(math.Abs(float64(x-want[position])) <= tolerance) {
					t.Fatalf("sample %d: got %v, want %v", position, x, want[position])
				}
				position++
			}
			frame.Release()
		}
		if position != len(want) || position == 0 {
			t.Fatalf("got %d samples, want %d", position, len(want))
		}
	})
}

// TestVideoReference compares the video filters and sources with FFmpeg.
func TestVideoReference(t *testing.T) {
	for _, text := range []string{
		"testsrc=d=2:s=322x242",
		"testsrc=d=1:decimals=3:r=30000/1001:sar=4/3",
		"testsrc=s=60x20:d=1",
		"testsrc2=d=2",
		"testsrc2=d=1:s=177x144:alpha=100,format=yuva420p",
		"testsrc2=d=1:s=99x51,format=yuv422p10",
		"testsrc2=d=0.4,format=rgb0",
		"testsrc2=d=0.4,format=gbrp12",
		"testsrc2=d=0.4,format=nv12",
		"testsrc2=d=0.4,format=bgra",
		"color=red:d=0.2",
		"color=c=0x12345678:s=33x17:d=0.2,format=yuva444p",
		"rgbtestsrc=d=0.1",
		"rgbtestsrc=d=0.1:co=1,format=bgr24",
		"rgbtestsrc=d=0.1,format=rgb48",
		"rgbtestsrc=d=0.1,format=bgra64",
		"rgbtestsrc=d=0.1,format=x2rgb10",
		"rgbtestsrc=d=0.1:co=1,format=gbrap10",
		"nullsrc=d=0.2:s=16x16,format=gray",
		"yuvtestsrc=d=0.1",

		"yuvtestsrc=d=0.1:s=99x50,format=yuva444p12",
		"yuvtestsrc=d=0.1,format=vyu444",
		"yuvtestsrc=d=0.1,format=vuyx",
		"yuvtestsrc=d=0.1,format=ayuv64",
		"yuvtestsrc=d=0.1,format=xv30",
		"yuvtestsrc=d=0.1,format=v30x",
		"yuvtestsrc=d=0.1,format=xv36",
		"yuvtestsrc=d=0.1,format=nv42",
		"yuvtestsrc=d=0.1,format=p412",
		"yuvtestsrc=d=0.1,format=yuv444p10msb",
		"pal75bars=d=0.1",
		"pal75bars=d=0.1:s=99x51,format=yuv410p",
		"pal100bars=d=0.1:s=720x576,format=yuv422p",
		"pal100bars=d=0.1,scale=out_range=full",
		"smptebars=d=0.1",
		"smptebars=d=0.1:s=177x143,format=yuv411p",
		"smptebars=d=0.1:s=10x4,format=yuv440p",
		"smptehdbars=d=0.1:s=1280x720",
		"smptehdbars=d=0.1:s=321x201,format=yuv444p",
		"allyuv=d=0.1:r=10",
		"allrgb=d=0.1:r=10",
		"haldclutsrc=d=0.1",
		"haldclutsrc=3:d=0.1,format=abgr",
		"haldclutsrc=3:d=0.1,format=0bgr",
		"haldclutsrc=3:d=0.1,format=rgb0",
		"haldclutsrc=3:d=0.1,format=bgr48",
		"haldclutsrc=3:d=0.1,format=rgba64",
		"haldclutsrc=3:d=0.1,format=gbrap",
		"haldclutsrc=3:d=0.1,format=gbrap12",
		"haldclutsrc=3:d=0.1,format=gbrp9",
		"colorspectrum=d=0.1",
		"colorspectrum=d=0.1:type=white:s=99x51",
		"colorspectrum=d=0.1:type=all:s=99x52",
		"colorchart=d=0.1",
		"colorchart=d=0.1:preset=skintones:patch_size=21x13",
		"zoneplate=d=0.1:ku=512:kv=128:kt2=39:s=99x51",
		"zoneplate=d=0.1:kx2=512:ky2=512:xo=5:yo=-7:to=3:k0=99:precision=12,format=yuv444p10",
		"zoneplate=d=0.1:kx=3:ky=5:kt=7:kxt=11:kyt=13:kxy=1700:kt2=17:s=177x144,format=yuv444p16",
		"zoneplate=d=0.1:kx2=900000:ky2=700000:kxy=123456",

		"testsrc2=d=0.4,crop=100:50",
		"testsrc2=d=0.4,crop=in_w/2:in_h/3:n*5:t*100",
		"testsrc2=d=0.4,crop=101:51:3:3:exact=1",
		"testsrc2=d=0.4,crop=iw-16:ih:keep_aspect=1,format=yuv444p",
		"testsrc=d=0.4,crop=w=77:h=ow/2:x=9:y=11,null",
		"testsrc2=d=0.4,pad=400:300:20:10:red",
		"testsrc2=d=0.4,pad=iw+31:ih+15:-1:-1:blue@0.5,format=yuva422p",
		"testsrc2=d=0.4,pad=aspect=16/9:color=white",
		"testsrc2=d=0.4,pad=w=oh*2:h=ih*2:x=ow-iw:y=oh-ih",
		"testsrc=d=0.4,hflip",
		"testsrc2=d=0.4,hflip,format=yuv420p10",
		"testsrc2=d=0.4,hflip,format=gbrp10",
		"testsrc2=d=0.4,vflip,hflip,format=nv12",
		"testsrc2=d=0.4,vflip,format=gray16",
		"testsrc2=d=1,hflip=enable='between(t,0.2,0.6)'",
		"testsrc2=d=0.4,setsar=4:3,setdar=16/9,pad=aspect=2",

		"testsrc2=d=2,trim=0.5:1.5",
		"testsrc2=d=2,trim=start_frame=3:end_frame=9,setpts=PTS-STARTPTS",
		"testsrc2=d=2,trim=duration=0.3",
		"testsrc2=d=1,setpts=N*3/TB/25",
		"testsrc2=d=1,setpts='if(gt(N,3),PREV_INPTS*2+STARTT,N/3)'",
		"testsrc2=d=1,settb=1/1000,setpts=PTS+T*10",
		"testsrc2=d=1,settb=AVTB",
		"testsrc2=d=1,fps=10",
		"testsrc2=d=1,fps=60:round=up",
		"testsrc2=d=1,fps=30000/1001:start_time=0.5",
		"testsrc2=d=1,fps=7:eof_action=pass",
		"testsrc2=d=1,fps=source_fps/3:round=zero",
		"testsrc2=d=2,select='not(mod(n,3))*gt(t,0.5)'",
		"testsrc2=d=2,select='if(lt(n,9),0,if(eq(prev_selected_n,9),-1,1.5))':n=2[a][b];[a][b]interleave",
		"testsrc2=d=1[a];testsrc2=d=1,vflip[b];[a][b]concat,select='gt(scene,0.05)'",
		"testsrc2=d=1,format=yuv422p10,select=e='gt(scene,0.003)+eq(n,2)'",
		"testsrc=d=4,format=bgra,select='gt(scene,0.001)*prev_pts'",
		"testsrc=d=4,scale=322:242,format=rgb24,select=scene*1000",
		"testsrc2=d=1,framestep=4",
		"testsrc2=d=1,framestep=3:enable='gt(n,6)'",
		"testsrc2=d=1,loop=2:5",
		"testsrc2=d=1,loop=2:5:7",
		"testsrc2=d=1,loop=loop=-1:size=50:start=3,trim=end_frame=99",
		"testsrc2=d=1,loop=1:3:-1:time=0.6",
		"testsrc2=d=1,reverse",
		"testsrc2=d=1,setpts='N*N',reverse",
		"testsrc2=d=0.5[a];testsrc2=d=1.3:r=30,vflip[b];[a][b]interleave",
		"testsrc2=d=0.5[a];testsrc2=d=1.3:r=30,vflip[b];[a][b]interleave=duration=shortest",
		"testsrc2=d=0.5[a];testsrc2=d=1.3:r=30,vflip[b];[b][a]interleave=n=2:duration=first",
		"testsrc2=d=0.4,noformat=yuv420p",
		"testsrc2=d=0.4,noformat=pix_fmts=yuv420p|yuv422p",
		"testsrc2=d=0.4,format=rgb24|yuv444p|gray",

		"testsrc2=d=0.4[a];testsrc2=d=0.8:s=100x240[b];[a][b]hstack",
		"testsrc2=d=0.4:s=33x31[a];testsrc2=d=0.8:s=35x31[b];testsrc2=d=0.3:s=9x31[c];[a][b][c]hstack=3:shortest=1",
		"testsrc2=d=0.4:s=33x31,format=nv12[a];testsrc2=d=0.8:s=33x35,format=nv12[b];[a][b]vstack=inputs=2",
		"testsrc2=d=0.4,format=yuv422p10,split=3,vstack=3",
		"testsrc2=d=0.4[a];color=red:d=0.8:s=320x240[b];[a][b]concat",
		"testsrc2=d=0.4[a];testsrc2=d=0.3:r=7[b];testsrc2=d=0.1:r=30000/1001[c];[a][b][c]concat=3",
		"testsrc2=d=0.4[a];testsrc2=d=0.8:s=64x64[b];[a][b]concat=unsafe=1,scale=100:100:flags=neighbor",
		"testsrc2=d=0.4[a];sine=d=0.1[b];testsrc2=d=0.3[c];sine=d=0.9[d];[a][b][c][d]concat=2:1:1[v][x];[x]anullsink;[v]null",

		"testsrc2=d=0.4,transpose",
		"testsrc2=d=0.4,transpose=clock,format=rgb24",
		"testsrc2=d=0.4:s=99x51,format=rgb24,transpose=cclock",
		"testsrc2=d=0.4:s=99x51,format=nv12,transpose=clock_flip",
		"testsrc2=d=0.4:s=99x51,format=yuva444p10,transpose=1:portrait",
		"testsrc2=d=0.4:s=99x51,format=bgra,transpose=7",
		"testsrc2=d=0.4:s=99x51,format=rgb48,transpose=2",
		"testsrc2=d=0.4:s=99x51,format=rgba64,transpose=1",
		"testsrc2=d=2,fade=in:0:30",
		"testsrc2=d=2,fade=t=out:st=1:d=0.5,format=yuv420p",
		"testsrc2=d=2,format=yuva420p,fade=t=out:st=0.2:d=1.5",
		"testsrc2=d=2,format=yuva420p,fade=t=in:st=0.2:d=1.5:alpha=1",
		"testsrc2=d=2,format=yuva444p10,fade=out:3:9:alpha=1",
		"testsrc2=d=2,format=yuv422p10,fade=in:3:9",
		"testsrc2=d=2,format=yuvj420p,fade=out:s=5:d=1",
		"testsrc2=d=2,format=bgra,fade=in:3:29",
		"testsrc2=d=2,format=bgra,fade=in:3:29:color=red",
		"testsrc2=d=2,format=gbrp,fade=in:st=0.3:n=12:color=0x204060",
		"testsrc2=d=2,format=rgb24,fade=out:enable='lt(t,1)'",
		"testsrc2=d=0.4,drawbox",
		"testsrc2=d=0.4,drawbox=20:30:100:70:red@0.4:7",
		"testsrc2=d=0.4,drawbox=x=-10:y=ih-h+5:w=iw/3:h=w/2:color=invert:t=fill,format=yuv420p",
		"testsrc2=d=0.4,format=yuva422p,drawbox=33:33:55:55:blue@0.3:5:1",
		"testsrc2=d=0.4,format=rgb0,drawbox=33:33:55:55:yellow@0.7:t=3",
		"testsrc2=d=0.4,format=abgr,drawbox=33:33:55:55:yellow@0.7:3:1",
		"testsrc2=d=0.4,format=rgb24,drawbox=w=20:h=30:c=invert:t=100",
		"testsrc2=d=0.4,drawgrid=width=100:height=77:thickness=2:color=red@0.5",
		"testsrc2=d=0.4,drawgrid=x=13:y=-9:w=iw/3:h=ih/3:t=5:c=invert",
		"testsrc2=d=0.4,negate",
		"testsrc2=d=0.4,format=yuva420p,negate=negate_alpha=1",
		"testsrc2=d=0.4:alpha=80,format=bgra,negate",
		"testsrc2=d=0.4,format=rgb24,negate=r+b",
		"testsrc2=d=0.4,format=yuv444p12,negate=y",
		"testsrc2=d=0.4,format=rgb48,negate",
		"testsrc2=d=0.4,format=gray10,negate",
		"testsrc2=d=0.4,lut=c0=negval:c1=val+5",
		"testsrc2=d=0.4,lutyuv='y=gammaval(0.5):u=val*1.3:v=clip(val*2,minval,maxval)'",
		"testsrc2=d=0.4,format=yuv420p10,lutyuv='y=maxval+minval-val:u=(val-512)*2+512:v=(val-512)*2+512'",
		"testsrc2=d=0.4,lutrgb='r=gammaval709(2):g=negval:b=val/2',format=bgr24",
		"testsrc2=d=0.4,format=rgba64,lutrgb='r=gammaval709(2):g=negval:b=val/2'",
		"testsrc2=d=0.4,format=gbrap12,lut='r=gammaval709(2):g=negval:b=val/2:a=val/3'",
		"testsrc2=d=0.4,format=gray,lut=bitand(val\\,240)",

		"testsrc2=d=0.4,setparams=colorspace=bt709:range=pc,scale=100:100,format=rgb24",
		"testsrc2=d=0.4,setparams=range=limited:color_primaries=bt709:color_trc=bt709,hflip",
		"testsrc2=d=0.4,setrange=full,scale=out_range=tv",
		"testsrc2=d=0.4,setfield=tff,select='eq(interlace_type,TOPFIRST)'",
		"testsrc2=d=0.4,setfield=bff,setfield=auto,select='eq(interlace_type,BOTTOMFIRST)'",

		"testsrc2=d=0.4,tpad=start=3:stop=4:color=red",
		"testsrc2=d=0.4,tpad=start_duration=0.3:start_mode=clone:stop_mode=clone:stop_duration=0.5",
		"testsrc2=d=0.4,tpad=stop=-1:stop_mode=clone,trim=end_frame=50",
		"testsrc2=d=0.4,tpad",
		"testsrc2=d=2:s=64x48,tile=3x2",
		"testsrc2=d=2:s=64x48,tile=3x2:5:7:3:red",
		"testsrc2=d=2:s=64x48,tile=2x2:overlap=2:init_padding=1:padding=4",
		"testsrc2=d=0.4,split=4,xstack=4:0_0|w0_0|0_h0|w0_h0",
		"testsrc2=d=0.4,split=4,xstack=4:0_0|w0+10_0|0_h0+6|w0_h0+w1:fill=blue",
		"testsrc2=d=0.4,split=6,xstack=grid=3x2:shortest=1",
		"testsrc2=d=0.4,split,xstack",

		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=20:30",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=x='n*9-50':y='main_h-h/2-t*100':eof_action=pass",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=x=y:y=W-w:shortest=1",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=33:15:eof_action=endall:eval=init",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=33:15:repeatlast=0:enable='gt(t,0.2)'",
		"testsrc2=d=0.6:s=99x51,format=nv12[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=11:-15",
		"testsrc2=d=0.6:s=98x50,format=nv21[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=80:30",
		"testsrc2=d=0.6:alpha=70,format=yuva420p[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=11:-15",
		"testsrc2=d=0.6,format=yuv420p10[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv420p10",
		"testsrc2=d=0.6:alpha=90,format=yuva420p10[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv420p10",
		"testsrc2=d=0.6,format=yuv422p[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv422",
		"testsrc2=d=0.6:alpha=90,format=yuva422p10[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv422p10",
		"testsrc2=d=0.6,format=yuvj444p[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv444",
		"testsrc2=d=0.6:alpha=90,format=yuva444p[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=yuv444",
		"testsrc2=d=0.6,format=yuv444p10[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=-11:-15:format=yuv444p10:alpha=premultiplied",
		"testsrc2=d=0.6,format=yuv420p10[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=-11:-15:format=yuv420p10:alpha=premultiplied",
		"testsrc2=d=0.6,format=rgb24[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=rgb",
		"testsrc2=d=0.6:alpha=90,format=bgra[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=rgb",
		"testsrc2=d=0.6:alpha=90,format=bgra[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=rgb:alpha=premultiplied",
		"testsrc2=d=0.6,format=gbrp[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=gbrp",
		"testsrc2=d=0.6:alpha=90,format=gbrap[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=gbrp",
		"testsrc2=d=0.6:alpha=90[a];testsrc2=d=0.4:s=99x71:alpha=200[b];[a][b]overlay=11:-15:format=auto",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=64x48:r=10,format=yuva420p[b];[a][b]overlay=x=5:ts_sync_mode=nearest",
		"testsrc2=d=0.6[a];testsrc2=d=0.4:s=99x71:alpha=128,format=yuva420p,vflip[b];[a][b]overlay=x=999",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestColorReference compares the filters for colors, transparency and blending with FFmpeg.
func TestColorReference(t *testing.T) {
	const pair = "testsrc2=d=0.2,format=%[1]s[a];testsrc2=d=0.2,hflip,format=%[1]s[b];[a][b]"
	graphs := []string{
		"testsrc2=d=0.2,format=rgba,colorkey=red",
		"testsrc2=d=0.2,format=bgra,colorkey=0x10ff20:0.3:0.2",
		"testsrc2=d=0.2,format=rgba64,colorkey=blue:0.3:0.2",
		"testsrc2=d=0.2,format=argb,colorhold=red:0.2:0.3",
		"testsrc2=d=0.2,format=bgra64,colorhold=red:0.2:0.3",
		"testsrc2=d=0.2,format=abgr,colorhold=green:0.4",
		"testsrc2=d=0.2,format=yuva420p,chromakey=green:0.1:0.2",
		"testsrc2=d=0.2:s=99x71,format=yuva422p,chromakey=green:0.2",
		"testsrc2=d=0.2,format=yuva444p10,chromakey=0x503010:0.2:yuv=1",
		"testsrc2=d=0.2,format=yuva444p10,chromakey=0x806020:0.1:0.2:yuv=1",
		"testsrc2=d=0.2:s=99x71,format=yuv420p,chromahold=red:0.1:0.2",
		"testsrc2=d=0.2,format=yuv422p12,chromahold=red:0.1",
		"testsrc2=d=0.2,format=yuv422p12,chromahold=blue:0.1:0.3",
		"testsrc2=d=0.2:s=99x71,format=yuv420p,extractplanes=u",
		"testsrc2=d=0.2,format=yuv444p,extractplanes=y+v[y][v];[y][v]vstack",
		"testsrc2=d=0.2,format=rgb24,extractplanes=r+b[r][b];[r][b]hstack",
		"testsrc2=d=0.2,format=gbrp12,extractplanes=g",
		"testsrc2=d=0.2,format=rgba64,extractplanes=b",
		"testsrc2=d=0.2:alpha=100,format=yuva420p,alphaextract",
		"testsrc2=d=0.2:alpha=100,format=bgra,alphaextract",
		"testsrc2=d=0.2[a];testsrc2=d=0.4,format=gray,hflip[b];[a][b]alphamerge",
		"testsrc2=d=0.2,format=bgra[a];testsrc2=d=0.1,format=gray,hflip[b];[a][b]alphamerge=eof_action=pass",
		"testsrc2=d=0.2,format=rgb24,colorchannelmixer=.3:.4:.3:0:.3:.4:.3:0:.3:.4:.3",
		"testsrc2=d=0.2,format=bgra,colorchannelmixer=rr=0.5:ra=0.3:gb=-1.2:aa=0.4:ab=0.2",
		"testsrc2=d=0.2,format=gbrp10,colorchannelmixer=rr=0.5:gb=1.2:pc=lum:pa=0.7",
		"testsrc2=d=0.2,format=gbrap,colorchannelmixer=rr=0.5:gb=1.2:pc=max:pa=1",
		"testsrc2=d=0.2,format=rgb48,colorchannelmixer=rr=0.5:gb=1.2:pc=avg:pa=0.4",
		"testsrc2=d=0.2,format=0rgb,colorchannelmixer=rr=0.5:gb=1.2:pc=sum:pa=0.4,format=rgb24",
		"testsrc2=d=0.2,format=rgba,colorchannelmixer=rr=0.5:gb=1.2:pc=nrm:pa=0.4",
		"testsrc2=d=0.2,format=rgba,colorchannelmixer=rr=0.5:gb=1.2:pc=pwr:pa=0.4",
		"testsrc2=d=0.2,format=gbrapf32,colorchannelmixer=rr=0.5:ra=0.1:gb=1.2:pc=lum:pa=0.4",
		"testsrc2=d=0.4,tblend=average",
		"testsrc2=d=0.4,tblend=all_mode=difference:c0_opacity=0.4:enable='gt(t,0.2)'",
		"testsrc2=d=0.2,split[a][b];[b]negate[c];[a][c]blend=c0_mode=normal:c0_opacity=0.3:c1_mode=screen:c2_expr=(A+B)/2+N",
		"testsrc2=d=0.2:s=64x48[a];testsrc2=d=0.4:s=64x48,vflip[b];[a][b]blend=all_expr='if(gte(X/SW,W/2+T*20),A,BOTTOM+Y-H/2)':shortest=1",
		"testsrc2=d=0.2:s=64x48,format=gbrp10[a];testsrc2=d=0.4:s=64x48,vflip[b];[a][b]blend=all_expr='A*(X/W)+B*(1-X/W)'",
		"testsrc2=d=0.2,gblur",
		"testsrc2=d=0.2:s=99x71,gblur=sigma=7.5:steps=3",
		"testsrc2=d=0.2,format=yuv422p10,gblur=sigma=20:sigmaV=3:planes=5",
		"testsrc2=d=0.2,format=gbrp,gblur=0:sigmaV=2",
		"testsrc2=d=0.2,avgblur",
		"testsrc2=d=0.2:s=99x71,avgblur=11:sizeY=4:planes=3",
		"testsrc2=d=0.2:s=35x21,format=gbrp12,avgblur=1024",
		"testsrc2=d=0.2,unsharp",
		"testsrc2=d=0.2:s=99x71,unsharp=7:3:-1.5:3:9:2.2",
		"testsrc2=d=0.2,format=yuva422p10,unsharp=13:13:0.7:aa=1.3",
		"testsrc2=d=0.4,yadif",
		"testsrc2=d=0.4:s=99x71,yadif=send_field:bff",
		"testsrc2=d=0.4,format=yuv422p10,yadif=3:tff",
		"testsrc2=d=0.4,format=gray16,yadif=send_frame_nospatial",
		"testsrc2=d=0.4,setfield=tff,yadif=deint=interlaced",
		"testsrc2=d=0.4,yadif=deint=interlaced",
		"testsrc2=d=0.4,format=gbrp12,yadif=1:enable='gt(t,0.2)'",
		"testsrc2=d=0.4,format=gbrp12,yadif=1",
		"testsrc2=d=0.03,yadif=1",
		"testsrc2=d=0.4,bwdif",
		"testsrc2=d=0.4:s=99x71,bwdif=send_frame:bff",
		"testsrc2=d=0.4,format=yuv422p10,bwdif=parity=tff",
		"testsrc2=d=0.4,format=yuva444p16,bwdif",
		"testsrc2=d=0.4,setfield=bff,bwdif=deint=interlaced",
		"testsrc2=d=0.2,curves=r='0/0.11 .42/.51 1/0.95':g='0/0 0.50/0.48 1/1':b='0/0.22 .49/.44 1/0.8'",
		"testsrc2=d=0.2,format=gbrp10,curves=cross_process:m='0.2/0.7 0.8/0.1'",
		"testsrc2=d=0.2,format=bgra,curves=color_negative:interp=pchip",
		"testsrc2=d=0.2,format=rgb48,curves=all='0.1/0.9 0.5/0.6 0.6/0.61 0.9/0.3':interp=pchip:b=0.2/0.4",
		"testsrc2=d=0.2,format=gbrp12,curves=m='0.2/0.1 0.9/0.8':interp=pchip",
		"testsrc2=d=0.2,hue=s=0",
		"testsrc2=d=0.4,hue=H=2*PI*t:s=sin(2*PI*t)+1",
		"testsrc2=d=0.2,format=yuv422p10,hue=h=77:b=-1.3",
		"testsrc2=d=0.2,hue=h=n*20:b=n/3",
		"testsrc2=d=0.4,rotate=n/5",
		"testsrc2=d=0.4,rotate=PI/6:ow='hypot(iw,ih)':oh=ow:c=red",
		"testsrc2=d=0.2,format=rgb24,rotate=-0.7:ow=rotw(0.7):oh=roth(0.7):bilinear=0",
		"testsrc2=d=0.2,format=yuv420p10,rotate=2.2",
		"testsrc2=d=0.2,format=bgra,rotate=2.2",
		"testsrc2=d=0.2,format=yuv444p,rotate=PI/2:ow=ih:oh=iw",
		"testsrc2=d=0.2,format=rgb24,rotate=PI",
		"testsrc2=d=0.2,format=gbrp,rotate=3*PI/2:ih:iw",
	}
	const videos = "testsrc2=d=0.4:r=30:s=99x71,format=%[1]s[a];testsrc2=d=0.4:r=30:s=99x71,hflip,negate,format=%[1]s[b];[a][b]"
	for transition := range strings.FieldsSeq("fade wipeleft wiperight wipeup wipedown slideleft slideright slideup slidedown " +
		"circlecrop rectcrop distance fadeblack fadewhite radial smoothleft smoothright smoothup smoothdown circleopen circleclose " +
		"vertopen vertclose horzopen horzclose dissolve pixelize diagtl diagtr diagbl diagbr hlslice hrslice vuslice vdslice " +
		"hblur fadegrays wipetl wipetr wipebl wipebr squeezeh squeezev zoomin fadefast fadeslow hlwind hrwind vuwind vdwind " +
		"coverleft coverright coverup coverdown revealleft revealright revealup revealdown") {
		for _, format := range []string{"yuva444p", "gbrp10"} {
			graphs = append(graphs, fmt.Sprintf(videos+"xfade=%[2]s:duration=0.25:offset=0.1", format, transition))
		}
	}
	graphs = append(graphs,
		fmt.Sprintf(videos+"xfade=custom:0.3:expr='if(gt(X/W,P),A,b1(W-X,Y)/2+PLANE*Y)'", "yuv444p"),
		fmt.Sprintf(videos+"xfade=fadegrays:0.3:0", "gray12"),
		"testsrc2=d=0.4:s=64x48,format=yuv444p[a];testsrc2=d=0.1:s=64x48,format=yuv444p[b];[a][b]xfade=radial:0.3:0.1",
	)
	for mode := range strings.FieldsSeq("addition grainmerge and average burn darken difference grainextract divide dodge exclusion extremity " +
		"freeze glow hardlight hardmix heat lighten linearlight multiply multiply128 negation normal or " +
		"overlay phoenix pinlight reflect screen softlight subtract vividlight xor softdifference geometric harmonic " +
		"bleach stain interpolate hardoverlay ") {
		for _, format := range []string{"gbrp", "yuv420p12"} {
			graphs = append(graphs, fmt.Sprintf(pair+"blend=all_mode=%[2]s", format, mode))
		}
		graphs = append(graphs, fmt.Sprintf(pair+"blend=all_mode=%[2]s:all_opacity=0.6", "yuv444p", mode))
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestGradingReference compares the filters that change the colors of each pixel with FFmpeg.
func TestGradingReference(t *testing.T) {
	// The picture has all colors, and also gray and saturated colors.
	const source = "testsrc2=d=0.1:s=99x71,format="
	graphs := []string{
		"rgb24,colorbalance=rs=0.3:gm=-0.4:bh=0.7",
		"bgra,colorbalance=0.3:-0.2:0.5:0.1:0.2:-0.8:-0.1:0.4:0.6:1",
		"gbrp10,colorbalance=rs=-0.3:bm=0.4:gh=0.7:pl=1",
		"rgb48,colorbalance=rm=0.3",
		"rgb24,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2:bomax=0.7",
		"bgra,colorlevels=rimin=-1:gimax=-1:bimax=-0.5:bimin=-0.1:aomax=0.5",
		"gbrp12,colorlevels=rimin=0.01:gomax=0.8:bomin=0.02",
		"rgba64,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2:preserve=lum",
		"0bgr,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2:preserve=pwr,format=rgb24",
		"gbrap,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2:preserve=avg",
		"gbrapf32,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2:preserve=nrm",
		"gbrpf32,colorlevels=rimin=0.1:gimax=0.8:bomin=0.2",
		"rgb24,colorcontrast=rc=0.5:gm=-0.3:by=0.8:rcw=0.4:gmw=0.9:byw=0.2:pl=0.5",
		"gbrp14,colorcontrast=rc=0.5:rcw=0.4",
		"bgr48,colorcontrast=by=1:byw=1:pl=1",
		"rgb24,colorcontrast=rc=1",
		"rgb24,colortemperature=3000",
		"gbrp,colortemperature=1500:pl=1",
		"rgba64,colortemperature=12000:mix=0.6:pl=0.3",
		"gbrpf32,colortemperature=20000",
		"rgb24,vibrance=1.3",
		"argb,vibrance=-1.3:2:-3:0.5:alternate=1",
		"gbrap16,vibrance=0.7:rlum=0.5:glum=0.1:blum=0.9",
		"gbrpf32,exposure=1.2:0.1",
		"gbrapf32,exposure=black=1",
		"gbrpf32,grayworld",
		"gbrapf32,setparams=color_trc=linear,grayworld",
		"yuv420p,colorcorrect=0.2:-0.1:0.3:-0.4:1.5",
		"yuv422p10,colorcorrect=analyze=average",
		"yuva444p,colorcorrect=analyze=minmax:saturation=-2",
		"yuv411p,colorcorrect=analyze=median",
		"yuv420p,colorize=200:0.7:0.3:0.4",
		"yuva422p12,colorize=30:0.7:0.6:0.9",
		"yuvj411p,colorize=300:0",
		"yuv440p10,monochrome=0.5:-0.3:4:0.7",
	}
	for _, text := range graphs {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
}

// TestNeighborReference compares the filters that use the values near a value with FFmpeg.
func TestNeighborReference(t *testing.T) {
	const source = "testsrc2=d=0.1:s=99x71,format="
	var graphs []string
	for _, filter := range strings.Fields("prewitt sobel scharr roberts kirsch erosion dilation deflate inflate") {
		options := "=planes=5:scale=0.4:delta=11"
		switch filter {
		default:
			graphs = append(graphs, "testsrc2=d=0.1:s=1x9,format=gray,"+filter)
		case "erosion", "dilation":
			options = "=coordinates=77:threshold0=9:threshold1=0:threshold2=40"
		case "deflate", "inflate":
			options = "=threshold0=4:threshold2=0"
		}
		for _, format := range []string{"yuv420p", "yuva444p10", "gbrp12", "gray16"} {
			graphs = append(graphs, source+format+","+filter, source+format+","+filter+options)
		}
	}
	for _, format := range []string{"yuv420p", "yuva444p10", "gbrp12", "gray16"} {
		for _, options := range []string{
			"-2 -1 0 -1 1 1 0 1 2",
			"1|1|1|1|1|1|1|1|1:0m='0 0 0 0 0 0 1 1 1 0 0 1 -3 1 0 0 1 1 1 0 0 0 0 0 0':0bias=7:0rdiv=0.31",
			"1 2 3 4 5 6 7 8 9 8 7 6 5 4 3 2 1:0mode=row",
			"1 2 3 4 5 6 7 8 9 8 7 6 5 4 3 2 1:0mode=column:1m='3 1 1':1mode=column:2m=1 1 1:2mode=row",
			strings.Repeat("1 -1 ", 24) + "3",
		} {
			graphs = append(graphs, source+format+",convolution="+options)
		}
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// writeTable writes a file with a table of colors for the filters lut1d and lut3d, and returns its name.
//
// Parameters:
//   - name: the name of the file.
//   - header: the lines before the colors.
//   - count: the number of colors.
//   - factor: the largest value of a color. If it is larger than 1, the values are integers.
func writeTable(t *testing.T, name, header string, count int, factor float64) string {
	t.Helper()
	var text strings.Builder
	text.WriteString(header)
	random := rand.New(rand.NewPCG(1, 2))
	for range count {
		values := [3]string{}
		for i := range values {
			if v := random.Float64() * factor; factor > 1 {
				values[i] = strconv.Itoa(int(v))
			} else {
				values[i] = strconv.FormatFloat(v, 'f', 6, 64)
			}
		}
		text.WriteString(strings.Join(values[:], " ") + "\n")
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestPlanarHald checks that a table with planes gives the same colors as a packed table.
func TestPlanarHald(t *testing.T) {
	for _, method := range []string{"nearest", "trilinear", "pyramid", "prism"} {
		graph := func(format string) string {
			return filtertest.Run(t, "haldclutsrc=4:d=0.1,format="+format+",colorbalance=0.3:0.2:0.7[b];testsrc2=d=0.1:s=99x71,format=rgb48,format="+
				format+"[a];[a][b]haldclut=interp="+method+",format=rgb48", avfilter.Formats{})
		}
		if got, want := graph("gbrp16"), graph("rgb48"); got != want {
			t.Errorf("%s: got %s, want %s", method, got, want)
		}
	}
}

// TestTableReference compares the filters that use tables of colors with FFmpeg.
func TestTableReference(t *testing.T) {
	const curves = "3\n0 0.4 1\n0 0.6 1\n2\n0 1\n0 1.5\n4\n0 0.2 0.3 1.1\n0 0.1 0.8 1\n"
	cube := writeTable(t, "a.cube", "TITLE \"a\"\nLUT_3D_SIZE 5\nDOMAIN_MAX 1.5 2 1.25\n# A comment.\n\n", 125, 1)
	files := []string{
		cube,
		writeTable(t, "a.dat", "3DLUTSIZE 9\n", 729, 1),
		writeTable(t, "b.dat", "# A comment.\n", 33*33*33, 1),
		writeTable(t, "a.3dl", "0 64 128\n", 17*17*17, 4095),
		writeTable(t, "a.m3d", "in 64\nout 1024\nvalues green red blue\n", 64, 1023),
		writeTable(t, "a.csp", "CSPLUTV100\n3D\nBEGIN METADATA\na\nEND METADATA\n2\n0 1.5\n0 0.9\n2\n0 1\n0 1\n2\n0 1\n0 1\n4 4 4\n", 64, 1),
		writeTable(t, "b.csp", "CSPLUTV100\n3D\n"+strings.Replace(curves, "2\n0 1\n0 1.5", "3\n0 0.5 1\n0 1.5 2", 1)+"4 4 4\n", 64, 1),
		writeTable(t, "c.csp", "CSPLUTV100\n3D\n"+curves+"4 4 4\n", 64, 1),
	}
	line := writeTable(t, "b.cube", "LUT_1D_SIZE 17\nLUT_1D_INPUT_RANGE 0 1.4\n", 17, 1)
	csp := writeTable(t, "d.csp", "CSPLUTV100\n1D\n2\n0 1.5\n0 0.9\n2\n0 1\n0 1\n2\n0 1\n0 1\n20\n", 20, 1)
	const source = "testsrc2=d=0.1:s=99x71,format="
	graphs := []string{source + "rgb24,lut3d", source + "gbrp,lut1d", source + "rgb24,lut1d=" + csp}
	for _, file := range files {
		graphs = append(graphs, source+"rgb24,lut3d="+file)
	}
	for i, method := range []string{"nearest", "trilinear", "tetrahedral", "pyramid", "prism"} {
		format := []string{"rgb24", "bgra64", "gbrp10", "gbrap16", "gbrapf32"}[i]
		// FFmpeg exchanges the colors of a table that has planes with integers.
		packed := []string{"rgb24", "bgra64", "rgb48", "rgba64", "gbrapf32"}[i]
		graphs = append(graphs, source+format+",lut3d="+cube+":interp="+method,
			source+"gbrpf32,exposure=2:0.2,lut3d="+cube+":interp="+method,
			"haldclutsrc=4:d=0.1,format="+packed+",colorbalance=0.3:0.2:0.7[b];"+source+packed+"[a];[a][b]haldclut=interp="+method)
	}
	for i, method := range []string{"nearest", "linear", "cosine", "cubic", "spline"} {
		format := []string{"rgb24", "bgra64", "gbrp10", "gbrap16", "gbrp"}[i]
		graphs = append(graphs, source+format+",lut1d="+line+":"+method, source+"gbrpf32,exposure=2:0.2,lut1d="+line+":"+method)
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestMessageReference compares the messages of the filters that show measurements with those of FFmpeg.
func TestMessageReference(t *testing.T) {
	// FFmpeg makes the graph two times. The first graph gets no sound.
	empty := regexp.MustCompile(`\[Parsed_volumedetect_\d\] n_samples: 0\n`)
	sound := "aevalsrc='(mod(n*n,777)/777-0.5)*gt(mod(t,2),0.7)|random(0)*lt(mod(t,3),1)':s=48000:d=5"
	for _, text := range []string{
		"volumedetect", "aformat=s16p,volume=0.01,volumedetect", "atrim=end=0.003,volumedetect", "silencedetect=d=0.1",
		"silencedetect=d=0.0003:m=1:n=-40dB", "aformat=s16p,silencedetect=n=0.01:d=0.01", "aformat=s32,silencedetect=d=0.5",
		"loudnorm=print_format=json", "loudnorm=I=-12:TP=-9:print_format=summary", "atrim=end=2,loudnorm=print_format=json",
		"aformat=cl=5.1,loudnorm=LRA=12:print_format=json", "aformat=cl=mono,loudnorm=dual_mono=1:print_format=json",
	} {
		filtertest.CompareMessages(t, sound+","+text, empty)

	}
}

// TestStatisticsReference compares the statistics of the samples and the loudness with those of FFmpeg.
func TestStatisticsReference(t *testing.T) {
	// The first graph of FFmpeg gets no sound, but the filter ebur128 shows a summary for it.
	empty := regexp.MustCompile(`\[Parsed_ebur128_\d\] Summary:\n\n  Integrated loudness:\n    I:         -70.0 LUFS\n(\n?  .*\n)*`)
	sound := "aevalsrc='(mod(n*n,777)/777-0.5)*gt(mod(t,2),0.7)|random(0)*lt(mod(t,3),1)':s=48000:d=5"
	for _, text := range []string{
		"aformat=s16,astats", "aformat=s32p,astats", "aformat=flt,astats=length=0.3", "astats=reset=20", "atrim=end=0.01,astats",
		"aformat=s64,astats=measure_perchannel=none", "volume=1e-39:precision=double,aformat=fltp,astats=length=0.001",
		"astats=measure_perchannel=Peak_level+Min_level:measure_overall=Max_level", "aformat=s16p,astats=measure_overall=0",
		"aformat=s16,astats=metadata=1,ametadata=print,astats=measure_overall=0:measure_perchannel=0",
		"atrim=end=0.3,astats=metadata=1:reset=3,ametadata=print",
	} {
		filtertest.CompareMessages(t, sound+","+text, empty)
	}
	// Exact silence after sound has a loudness that is only the rounding error. Thus this sound always has some noise.
	music := "aevalsrc='(mod(n*n,777)/777-0.5)*(0.01+gt(mod(t,2),0.7))|random(0)*(0.02+lt(mod(t,3),1))|mod(n,99)/200|mod(n,7)/9" +
		"|random(0)-0.5|random(0)/3':c=5.1:s=44100:d=7"
	for _, text := range []string{
		"ebur128", "ebur128=peak=sample+true", "aformat=cl=mono,ebur128=dualmono=1:scale=LU:target=-18", "astats",
		"ebur128=framelog=quiet", "ebur128=metadata=1:peak=true+sample,ametadata=print",
	} {
		filtertest.CompareMessages(t, music+","+text, empty)
	}
	for _, text := range []string{"ebur128=video=1", "ebur128=video=1:size=800x601:meter=18:gauge=s:scale=LU:target=-14"} {
		t.Run(text, func(t *testing.T) {
			// FFmpeg stops with an error at the end if no output uses the sound. Thus the test ends before.
			graph := music + "," + text + "[v][a];[a]anullsink;[v]"
			want := filtertest.Reference(t, graph+"null", "-frames:v", "60")
			if got := filtertest.Run(t, graph+"trim=end_frame=60", avfilter.Formats{}); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
	filtertest.Compare(t, music+",ebur128=video=1[v][a];[v]nullsink;[a]anull", avfilter.Formats{}, "-c", "pcm_f64le")
}

// TestInformationReference compares the descriptions of frames with those of FFmpeg.
func TestInformationReference(t *testing.T) {
	for _, text := range []string{
		"testsrc2=d=0.3:s=99x55,showinfo", "testsrc=d=0.2,format=yuva420p10,setfield=tff,setsar=4/3,showinfo", "testsrc2=d=0.1,format=yuv422p12be,setfield=bff,showinfo",
		"testsrc=d=0.1,format=pal8,showinfo", "testsrc=d=0.1,format=rgb565be,showinfo", "testsrc2=d=0.1,format=nv12,settb=1/90000,setpts=PTS+0.3/TB,showinfo",
		"testsrc2=d=0.1,format=gbrpf32,setparams=range=full:color_primaries=bt709:color_trc=bt709,showinfo", "color=d=0.1,showinfo=checksum=0", "testsrc=d=0.1,format=monow,showinfo",
	} {
		filtertest.CompareMessages(t, text, nil)
	}
	for _, text := range []string{
		"sine=d=0.1,ashowinfo", "anullsrc=cl=5.1:d=0.1,aformat=fltp,ashowinfo", "sine=d=0.1,asetpts=NAN,ashowinfo", "aevalsrc=n/999|n/500:d=0.2,aformat=s32,asetnsamples=1000:p=0,ashowinfo",
	} {
		filtertest.CompareMessages(t, text, nil)
	}
}

// TestPrecisionReference compares the audio filters that have a version for single and for double precision with FFmpeg.
func TestPrecisionReference(t *testing.T) {
	noise := "aevalsrc='(mod(n*n,777)/777-0.5)*mod(t*7,1)|random(0)-0.5':d=0.5,"
	inexact := []string{"asoftclip", "afreqshift", "dialoguenhance"}
	for _, text := range []string{
		"adenorm", "adenorm=-100:ac", "adenorm=-90:square", "adenorm=-90:pulse:enable='gt(t,0.2)'",
		"asubcut", "asubcut=100:5:0.5", "asupercut", "asupercut=21000:3:enable='lt(t,0.2)'", "asuperpass", "asuperpass=3000:7:5:0.7",
		"asuperstop", "asuperstop=3000:20:0.7:1.2", "atilt", "atilt=9000:-0.7:300:9:2", "atilt=slope=0.4:order=2",
		"asoftclip", "asoftclip=tanh:0.5:0.7:0.8", "asoftclip=atan:0.4", "asoftclip=cubic:0.3", "asoftclip=exp:0.5", "asoftclip=alg:0.3",
		"asoftclip=quintic:0.4", "asoftclip=sin:0.3", "asoftclip=erf:0.6", "asoftclip=hard:0.3:oversample=4", "asoftclip=tanh:0.2:oversample=3",
		"afreqshift=-300", "afreqshift=77.7:0.5:5", "aphaseshift=0.3", "aphaseshift=-0.7:0.9:3",
		"adynamicequalizer=0.1", "adynamicequalizer=0.01:900:2:3000:2:5:50:3:1:20:cutabove:lowpass:lowshelf",
		"adynamicequalizer=0.1:900:2:3000:2:5:50:3:1:20:boostbelow:highpass:highshelf", "adynamicequalizer=0.03:mode=boostabove:dftype=peak:ratio=2",
		"adynamicequalizer=mode=listen", "adynamicequalizer=0.03:auto=disabled:ratio=2", "adynamicequalizer=0.03:auto=on:ratio=2",
		"adynamicequalizer=0.03:auto=adaptive:ratio=2:mode=cutabove:enable='gt(t,0.1)'",
		"dialoguenhance", "dialoguenhance=0.3:3:9:enable='gt(t,0.2)'",
		"speechnorm", "speechnorm=e=5:r=0.01", "speechnorm=e=9:c=3:t=0.2:f=0.1:r=0.05:h=FR", "speechnorm=e=9:t=0.2:i=1:m=0.1",
		"speechnorm=e=9:c=3:t=0.2:f=0.1:r=0.05:l=1", "speechnorm=l=1:e=5:enable='gt(t,0.1)'", "speechnorm=l=1:h=FL:e=20:r=0.3",
	} {
		name, _, _ := strings.Cut(text, "=")
		// On ARM, the C library uses fused operations for tanh, tan and erf. Thus the last bits can be different.
		if runtime.GOARCH == "arm64" && (name == "asoftclip" || name == "adynamicequalizer") {
			compareSamples(t, noise+"aformat=fltp,"+text, 0x1p-18)
			compareSamples(t, noise+"aformat=dblp,"+text, 0x1p-40)
			continue
		}
		filtertest.Compare(t, noise+"aformat=fltp,"+text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
		// With double precision, the last bit of the functions in the C library can be different.
		format, codec := "", "pcm_f64le"
		if slices.Contains(inexact, name) {
			format, codec = ",aformat=flt", "pcm_f32le"
		}
		filtertest.Compare(t, noise+"aformat=dblp,"+text+format, avfilter.Formats{}, "-cpuflags", "0", "-c", codec)
	}
	long := "aevalsrc='(mod(n*n,777)/777-0.5)*mod(t,1)':s=8000:d=4,"
	compareSamples(t, long+"adynamicequalizer=auto=adaptive:ratio=5:precision=float:mode=cutabove", 0x1p-18)
	for _, text := range []string{
		"asubboost", "asubboost=0.7:0.8:5:0.3:0.6:300:0.9:7:FL:enable='gt(t,0.1)'",
		"aexciter", "aexciter=1.2:0.8:3:2:-4:3000:12000", "aexciter=listen=1:blend=5", "aexciter=enable='gt(t,0.1)'",
		"adecorrelate=seed=7", "adecorrelate=2:99:enable='gt(t,0.1)'", "adynamicsmooth", "adynamicsmooth=9:500:enable='gt(t,0.1)'",
	} {
		filtertest.Compare(t, noise+text, avfilter.Formats{}, "-c", "pcm_f64le")
	}
	filtertest.Compare(t, noise+"virtualbass,aformat=flt", avfilter.Formats{}, "-c", "pcm_f32le")
	filtertest.Compare(t, noise+"virtualbass=400:1,aformat=flt", avfilter.Formats{}, "-c", "pcm_f32le")
}

// TestPairReference compares the audio filters that compare two sounds with FFmpeg.
func TestPairReference(t *testing.T) {
	first, second := "aevalsrc='random(0)-0.5|mod(n,70)/99':d=0.3", "aevalsrc='random(0)/2-0.2+mod(n,99)/999|mod(n+9,70)/80':d=0.4:n=700"
	for _, text := range []string{
		"anlms", "anlms=50:0.3:0.5:0.001:n", "anlms=16:out_mode=e:enable='gt(t,0.1)'", "anlms=5:out_mode=i", "anlms=5:out_mode=d",
		"anlmf=100:0.1", "anlmf=40:0.5:out_mode=n:precision=float", "arls", "arls=32:0.999:1:e", "arls=16:precision=float:out_mode=n",
		"axcorrelate", "axcorrelate=100:slow", "axcorrelate=50:fast", "axcorrelate=9000", "axcorrelate=2:best",
		"aap", "aap=5:1:.1:.01", "aap=20:4:0.02:out_mode=n:precision=float", "aap=9:3:.05:out_mode=e:precision=double", "aap=33:9:.5:enable='gt(t,0.1)'",
	} {
		codec := "pcm_f64le"
		if strings.HasPrefix(text, "anlms") || strings.Contains(text, "float") {
			codec = "pcm_f32le"
		}
		filtertest.Compare(t, first+"[a];"+second+"[b];[a][b]"+text, avfilter.Formats{}, "-cpuflags", "0", "-c", codec)
	}
	for _, text := range []string{"asdr", "apsnr", "asisdr"} {
		for _, format := range []string{"fltp", "dblp"} {
			filtertest.CompareMessages(t, fmt.Sprintf("%s,aformat=%s[a];%s[b];[a][b]%s", first, format, second, text), nil)
		}
	}
	for _, text := range []string{"drmeter", "aformat=fltp,drmeter=0.01", "drmeter=0.1"} {
		filtertest.CompareMessages(t, "aevalsrc='(random(0)-0.5)*mod(t,1)|mod(n,70)/99/(2+t)':d=9,"+text, nil)
	}
}

// TestSoundRepairReference compares the filters that remove noise and repair incorrect samples with FFmpeg. The assembly code of FFmpeg adds
// the differences for anlmdn in a different order.
func TestSoundRepairReference(t *testing.T) {
	noise := "aevalsrc='0.3*sin(t*2000)+0.05*random(0)|(random(0)-0.5)*0.1+mod(n,70)/199':d=0.3,aformat=fltp,"
	burst := "aevalsrc='0.3*sin(n/20)+random(0)*0.01-0.005|(mod(n,70)/199+random(1)*0.02)*lt(mod(t,0.5),0.2)':d=1.1,aformat=fltp,"
	clicks := "aevalsrc='sin(n/20)*0.5+0.01*random(0)+if(lt(random(1),0.002),0.6,0)|mod(n,70)/99+if(lt(random(2),0.001),-0.7,0)':d=0.5:n=900,aformat=fltp,"
	clips := "aevalsrc='clip(sin(n/20)+0.01*random(0),-0.8,0.8)|clip(sin(n/9)+0.7*sin(n/31),-0.9,0.9)':d=0.2:n=900,aformat=fltp,"
	for _, text := range []string{
		noise + "anlmdn=10", noise + "anlmdn=0.5:0.005:0.01:n", noise + "anlmdn=s=30:m=3", noise + "anlmdn=p=0.001:r=0.002:o=i",
		burst + "afftdn", burst + "afftdn=nr=30:nf=-30", burst + "afftdn=nt=v:tr=1", burst + "afftdn=nt=s:tn=1",
		burst + "afftdn=nt=c:bn=1|2|3 4 5 -6 7 8 9 9 9 9 9 100|1:gs=5", burst + "afftdn=tn=1:nl=max:om=n", burst + "afftdn=tn=1:nl=average:ad=0.2:fo=0.4:bm=2",
		burst + "afftdn=enable='gt(t,0.6)':sn=start:tn=1:nl=none:nt=v:tr=1:rf=-50",
		noise + "anlmdn=1:enable='gt(t,0.1)'", clicks + "adeclick", clicks + "adeclick=w=30:o=50:m=s", clicks + "adeclick=a=5:t=1.5:b=6",
		clicks + "adeclick=a=0:t=1", clicks + "adeclick=enable='between(t,0.2,0.3)'", clicks + "adeclick=w=100:o=95:a=25",
		clips + "adeclip=n=200:t=3", clips + "adeclip=m=s:a=15", clips + "adeclip=w=20:o=60",
	} {
		filtertest.Compare(t, text+",aformat=fltp", avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	filtertest.CompareMessages(t, clicks+"adeclick", nil)
	filtertest.CompareMessages(t, clips+"adeclip=m=save", nil)
}

// TestEqualizerReference compares the filters that change the gain of frequency bands with FFmpeg.
func TestEqualizerReference(t *testing.T) {
	const source = "aevalsrc='random(0)-0.5|mod(n,70)/199+random(1)*0.1':d=0.9"
	for _, text := range []string{
		"anequalizer='c0 f=1000 w=200 g=6 t=0'", "anequalizer='c0 f=1000 w=200 g=-10 t=1|c1 f=3000 w=1000 g=12 t=1'",
		"anequalizer='c0 f=1000 w=200 g=3 t=2|c1 f=300 w=100 g=-20 t=2'", "anequalizer='c0 f=0 w=900 g=5|c0 f=99999 w=1 g=1|c0 f=8000 w=9 g=0'",
	} {
		filtertest.Compare(t, source+","+text, avfilter.Formats{}, "-c", "pcm_f64le")
	}
	for _, text := range []string{"superequalizer", "superequalizer=1b=3:2b=0:9b=2:18b=0", "asetrate=8000,superequalizer=18b=0:17b=4:16b=3"} {
		filtertest.Compare(t, source+",aformat=fltp,"+text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	for _, options := range []string{
		"", "=gain='if(lt(f,1000),0,-INF)'", "=gain_entry='entry(0,0);entry(250,4);entry(1000,0);entry(4000,-5);entry(16000,0)'",
		"=gain='cubic_interpolate(f)':gain_entry='entry(100,0);entry(250,4);entry(1000,0);entry(4000,-5);entry(16000,3)':zero_phase=1",
		"=gain='if(eq(ch,1),-6,f/2000)':multi=1:wfunc=tukey", "=min_phase=1:gain='-f/1000'",
		"=min_phase=1:multi=1:gain='f/20000-ch*0.1':scale=linlin:delay=0.02", "=scale=loglog:gain='f-chs+sr/48000':accuracy=20:wfunc=nuttall",
		"=delay=0.1:accuracy=2:wfunc=bharris:fixed=1:gain=mod(f/100\\,7)",
	} {
		filtertest.Compare(t, source+",aformat=fltp,firequalizer"+options, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	for _, options := range []string{"", ":min_phase=1", ":zero_phase=1:multi=1:dumpscale=loglin"} {
		file := filepath.Join(t.TempDir(), "response")
		filter := source + ",aformat=fltp,firequalizer=gain=-f/1000" + options + ":dumpfile=" + file
		filtertest.Run(t, filter, avfilter.Formats{})
		got, _ := os.ReadFile(file)
		filtertest.Reference(t, filter, "-cpuflags", "0")
		if want, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
			t.Errorf("firequalizer writes a different file with the options %q", options)
		}
	}
}

// TestRecursiveReference compares the filter aiir with FFmpeg.
func TestRecursiveReference(t *testing.T) {
	const (
		source = "aevalsrc='random(0)-0.5|mod(n,70)/199+random(1)*0.1':d=0.2,aiir="
		roots  = "k=0.5|3:z=0.3+0.4i 0.3-0.4i -1+0i|0.2+0i 0.6+0i 0+0.3i 0-0.3i:p=0.5+0.6i 0.5-0.6i 0.2+0i|0.7+0i 0.1+0i 0+0.3i 0-0.3i:mix=0.8"
	)
	for _, text := range []string{"r=d", "r=d:n=0", "r=s:e=flt", "r=s:n=0:dry=0.7:wet=0.6", "r=p:e=i32", "r=p:e=i16", "r=p:n=0:e=flt", "r=d:e=i16"} {
		filtertest.Compare(t, source+roots+":"+text+",aformat=fltp", avfilter.Formats{}, "-c", "pcm_f32le")
	}
	designs := []string{
		"k=1", "z=1 2 1:p=3 0.5 0.7:f=tf:r=d", "k=2:z=1 2 1:p=3 0.5 0.7:f=tf:r=d:n=0", "k=0.3:f=sf:r=d:z=1 0 0.5:p=1 1.41 1",
		"f=ll:r=d:z=0.3 -0.5 0.1:p=1 0.3 0.2 0.1", "f=pr:z=1+1r 1-1r|0.5+2r 0.5-2r:p=0.5+1r 0.5-1r:n=0", "f=pd:z=1+90 1-90:p=0.8+45 0.8-45",
		"f=sp:z=0+0:p=-0.5+0.6 -0.5-0.6:r=d:channel=2", roots,
	}
	for _, text := range designs {
		filtertest.Compare(t, source+text+",aformat=fltp", avfilter.Formats{}, "-c", "pcm_f32le")
		filtertest.Compare(t, source+text+":response=1:size=500x200[sound][picture];[sound]aformat=fltp,showwaves=s=500x20[waves];[picture][waves]vstack", avfilter.Formats{})
	}
	filtertest.CompareMessages(t, source+"k=9:e=i16", nil)
}

// TestImpulseReference compares the filter afir with FFmpeg.
func TestImpulseReference(t *testing.T) {
	const (
		sound  = "aevalsrc='random(0)-0.5|mod(n,70)/199+random(1)*0.1':d=0.8:n=777,aformat=fltp[a];"
		mono   = "aevalsrc='(random(3)-0.5)*exp(-3*t)':d=0.4,aformat=fltp[b];[a][b]afir"
		stereo = "aevalsrc='(random(3)-0.5)*exp(-3*t)|(random(4)-0.5)*exp(-9*t)':d=0.4,aformat=fltp[b];[a][b]afir"
	)
	for _, text := range []string{
		mono, mono + "=minp=256", mono + "=minp=1024:maxp=4096:wet=0.7", mono + "=minp=8:maxp=65536:irnorm=2", mono + "=minp=2:maxp=16",
		mono + "=irnorm=0:length=0.3:irgain=0.5", mono + "=irnorm=-1", mono + "=minp=500:enable='gt(mod(t,0.2),0.1)'", stereo + "=irnorm=0.7",
		stereo + "=irlink=0:minp=64", stereo + "=precision=double:dry=0.5,aformat=fltp",
	} {
		filtertest.Compare(t, sound+text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	filtertest.Compare(t, "aevalsrc='random(0)-0.5':d=0.3,aformat=fltp[a];afirsrc=t=99[b];afirsrc=t=99:m=1 0[c];[a][b][c]afir=nbirs=2:ir=1:irload=access",
		avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
}

// TestBinauralReference compares the filter headphone with FFmpeg.
func TestBinauralReference(t *testing.T) {
	const sound = "aevalsrc='random(0)-0.5|mod(n,70)/199|random(1)*0.3|sin(n/99)/3|random(2)*0.2|0.3*sin(n/30)':c=5.1:d=0.4:n=777,aformat=flt[a];"
	response := func(count, samples int) (text string) {
		for i := range count {
			text += fmt.Sprintf("aevalsrc='(random(%d)-0.5)*exp(-90*t)|(random(%d)-0.5)*exp(-70*t)',aformat=flt,atrim=end_sample=%d[h%d];", i, i+3, samples, i)
		}
		return text
	}
	const separate, joined = "[a][h0][h1][h2][h3][h4][h5]headphone=map=FL|FR|FC|LFE|BL|BR", "[a][h]headphone=map=FL|FR|FC|LFE|BL|BR:hrir=multich"
	all := response(6, 300) + "[h0][h1][h2][h3][h4][h5]amerge=6[h];"
	for _, text := range []string{
		sound + response(6, 512) + separate, sound + response(6, 512) + separate + ":type=time", sound + response(6, 1) + separate,
		sound + response(6, 2000) + separate + ":gain=9:lfe=3:size=5000", sound + response(6, 1100) + separate + ":gain=9:lfe=3:type=time",
		sound + all + joined, sound + all + joined + ":type=time",
		"aevalsrc='random(0)-0.5|mod(n,70)/199':d=0.4,aformat=flt[a];" + response(2, 300) + "[a][h0][h1]headphone=map=FR|FL:type=time",
	} {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	filtertest.CompareMessages(t, sound+response(6, 512)+separate+":gain=9", nil)
}

// TestOverlappedReference compares the filters that change the spectrum of overlapped blocks with FFmpeg.
func TestOverlappedReference(t *testing.T) {
	const (
		stereo = "aevalsrc='random(0)-0.5|mod(n,70)/199+random(1)*0.1':d=0.5:n=777,aformat=fltp,"
		loud   = "aevalsrc='2*random(0)-1+sin(n/9)|1.4*sin(n/20)+random(1)*0.1':d=0.5:n=777,aformat=fltp,"
	)
	// surround returns a graph with a different sound for each channel.
	surround := func(layout string, channels int, options string) string {
		var parts []string
		for i := range channels {
			parts = append(parts, fmt.Sprintf("(random(%d)-0.5)*(%g+sin(n/%d))", i, float64(i)*0.3, i*7+20))
		}
		return "aevalsrc='" + strings.Join(parts, "|") + "':c=" + layout + ":d=0.4,aformat=fltp,surround=chl_in=" + layout + ":" + options
	}
	for _, text := range []string{
		stereo + "surround", stereo + "surround=chl_out=7.1:angle=60:focus=0.3", stereo + "surround=mono:angle=200:focus=-0.4",
		stereo + "surround=octagonal:smooth=0.7:lfe_mode=sub", stereo + "surround=6.1:lfe_mode=sub:allx=2:ally=0.3:lfe_low=50:lfe_high=300",
		stereo + "surround=3.1:win_size=1024:overlap=0.75:win_func=hamming:fl_out=0.3:fr_in=2", stereo + "surround=quad(side):overlap=1",
		surround("2.1", 3, "chl_out=7.1"), surround("3.0", 3, "chl_out=6.1"), surround("5.0(side)", 5, "chl_out=7.1:slx=2:bly=3"),
		surround("5.1(side)", 6, "chl_out=7.1"), surround("5.1", 6, "chl_out=7.1:lfe_in=2"),
		stereo + "afftfilt", stereo + "afftfilt=re*(1-clip(b/nb\\,0\\,1)):hypot(re\\,im)/(1+ch)|im*sin(pts/9999):win_size=512:overlap=0.5:win_func=hamming",
		stereo + "afftfilt=real(b-3\\,ch):imag=real(b+3\\,ch)-imag(9\\,ch)*(sr/4e6)*chs:win_size=600:overlap=1", stereo + "afftfilt=1:enable='gt(t,0.2)'",
		stereo + "adrc", stereo + "adrc=p/2-20+sin(t)*ch+f/9999+sn/99999", stereo + "adrc=min(p\\,-30):attack=5:release=9:channels=FR:enable='gt(t,0.1)'",
		"aevalsrc='random(0)-0.5':s=96000:d=0.3,aformat=fltp,adrc=min(p\\,-30)",
		loud + "apsyclip", loud + "apsyclip=level_in=3:clip=0.5:level=1:iterations=20:adaptive=0.8:level_out=0.7",
		loud + "apsyclip=clip=0.3:diff=1:enable='gt(t,0.2)'", "aevalsrc='2*random(0)-1':s=96000:d=0.3,aformat=fltp,apsyclip=clip=0.3:adaptive=0:iterations=1",
		"aevalsrc='2*random(0)-1':s=192000:d=0.1,aformat=fltp,apsyclip=clip=0.3",
	} {
		// On ARM, the C library uses fused operations for the angles and distances of surround.
		if runtime.GOARCH == "arm64" && strings.Contains(text, "surround") {
			compareSamples(t, text, 0x1p-12)
			continue
		}
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	for _, text := range []string{
		stereo + "aspectralstats", stereo + "aspectralstats=win_size=1000:measure=flux+mean+spread:overlap=0.8:win_func=blackman",
		"aevalsrc=0:d=0.1,aformat=fltp,aspectralstats=win_size=99",
	} {
		filtertest.CompareMessages(t, text+",ametadata=print", nil, "-cpuflags", "0")
	}
}

// TestWaveletNoiseReference compares the filter afwtdn with FFmpeg.
func TestWaveletNoiseReference(t *testing.T) {
	const sound = "aevalsrc='random(0)-0.5+sin(n/9)|mod(n,70)/199+random(1)*0.1':d=1:n=777,aformat=dblp,"
	for _, text := range []string{
		"afwtdn", "afwtdn=sigma=0.1", "atrim=end_sample=40999,afwtdn=sigma=0.05:wavet=sym2:levels=1:samples=1000:softness=3",
		"atrim=end_sample=41900,afwtdn=sigma=0.05:wavet=rbior68:levels=4:samples=2000", "afwtdn=profile=1:wavet=bl3:samples=600",
		"afwtdn=adaptive=1:wavet=deb10:percent=50", "afwtdn=profile=1:adaptive=1:wavet=coif5:samples=4096",
		"atrim=end_sample=40950,afwtdn=sigma=0.2:wavet=sym4:levels=2:enable='gt(t,0.4)'",
	} {
		filtertest.Compare(t, sound+text+",aformat=fltp", avfilter.Formats{}, "-c", "pcm_f32le")
	}
}

// TestMultibandReference compares the filter mcompand with FFmpeg. The input does not use sine functions,
// because the filters make rounding errors much larger.
func TestMultibandReference(t *testing.T) {
	const (
		stereo = "aevalsrc='random(0)-0.5+mod(n,90)/50|mod(n,70)/199+random(1)*0.1':d=1:n=1024,aformat=dblp,mcompand="
		mono   = "aevalsrc='random(0)-0.5+mod(n,90)/50':d=1:n=777,aformat=dblp,mcompand="
	)
	for _, text := range []string{
		stereo + "0.005\\,0.1 6 -47/-40\\,-34/-34\\,-17/-33 100 | 0.003\\,0.05 6 -47/-40\\,-34/-34\\,-17/-33 400 | 0\\,0.025 6 -38/-31\\,-28/-28\\,-0/-25 22000",
		mono + "0.005\\,0.1\\,0.1\\,0.2 6 -47/-40\\,-34/-34\\,-17/-33 100 | 0.003\\,0.05 3 -47/-60\\,-34/-34\\,-17/-13 8000 0 -10 5 | 0\\,0.05 3 -47/-60\\,-34/-34\\,-17/-13 0",
		mono + "0.005\\,0.1 6 -47/-40\\,-34/-34\\,-17/-33 100 0.005 | 0.003\\,0.05 3 -47/-60\\,-34/-34\\,-17/-13 6000 0.003,atrim=start_sample=221,asetpts=N",
	} {
		filtertest.Compare(t, text+",aformat=fltp", avfilter.Formats{}, "-c", "pcm_f32le")
	}
}

// writeNetwork writes a file with a small neural network for the filter arnndn. The weights are random.
//
// Parameters:
//   - t: the test.
//   - name: the name of the file.
//   - voice, noise, gains: the number of neurons in the layers with a state.
//   - activations: the function of each layer.
func writeNetwork(t *testing.T, name string, voice, noise, gains int, activations [6]int) {
	const features, first = 42, 24
	random := rand.New(rand.NewPCG(1, 2))
	text := []byte("rnnoise-nu model file version 1\n")
	for i, l := range [6]struct{ inputs, neurons, sums int }{
		{features, first, 1}, {first, voice, 3}, {first + voice + features, noise, 3}, {voice + noise + features, gains, 3}, {gains, 22, 1}, {voice, 1, 1},
	} {
		text = fmt.Appendf(text, "%d %d %d\n", l.inputs, l.neurons, activations[i])
		sizes := []int{l.inputs * l.neurons * l.sums, l.neurons * l.neurons * l.sums, l.neurons * l.sums}
		if l.sums == 1 {
			sizes[1] = 0 // This layer has no state.
		}
		for _, size := range sizes {
			for range size {
				text = fmt.Appendf(text, "%d ", int(limit(random.NormFloat64()*40, 127)))
			}
			if size > 0 {
				text = append(text, '\n')
			}
		}
	}
	if err := os.WriteFile(name, text, 0o600); err != nil {
		t.Fatal(err)
	}
}

// limit returns the nearest number between two limits.
//
// Parameters:
//   - x: the number.
//   - most: the upper limit. The lower limit is the negative of it.
func limit(x, most float64) float64 { return max(-most, min(most, x)) }

// TestNetworkReference compares the filter arnndn with FFmpeg.
func TestNetworkReference(t *testing.T) {
	const sound = "aevalsrc='0.3*mod(n/370,1)-0.15+0.1*random(0)|0.4*(mod(n/(200+n/300),1)-0.5)*lt(mod(n,30000),20000)':s=48000:d=1,aformat=fltp,arnndn="
	one, two := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	writeNetwork(t, one, 24, 48, 96, [6]int{0, 2, 2, 2, 1, 1})
	writeNetwork(t, two, 17, 31, 70, [6]int{2, 0, 1, 0, 1, 1})
	for _, options := range []string{"m=" + one, "m=" + two, "m=" + one + ":mix=0.4", "m=" + two + ":mix=-1", "m=" + one + ":enable=gt(t\\,0.4)"} {
		filtertest.Compare(t, sound+options, avfilter.Formats{}, "-c", "pcm_f32le", "-cpuflags", "0")
	}
}

// TestGainReference compares the messages of the filter replaygain with FFmpeg.
func TestGainReference(t *testing.T) {
	for _, rate := range []int{8000, 11025, 44100, 48000, 96000, 192000} {
		filtertest.CompareMessages(t, fmt.Sprintf("aevalsrc='0.3*mod(n/370,1)-0.15+0.1*random(0)|0.4*mod(n/200,1)*lt(mod(n,30000),20000)':s=%d:d=1.23,replaygain", rate), nil)
	}
	filtertest.CompareMessages(t, "anullsrc,atrim=end=1,replaygain", nil)
}

// writePackets writes a file with noise and with packets for the filter hdcd. The samples have 16 bits.
//
// Parameters:
//   - t: the test.
//   - name: the name of the file.
//   - channels: the number of channels.
//   - different: the channels have different gains in some packets.
func writePackets(t *testing.T, name string, channels int, different bool) {
	const length = 30000
	random := rand.New(rand.NewPCG(3, 4))
	samples := make([]uint16, length*channels)
	for channel := range channels {
		bits := make([]uint64, length)
		for i := range bits {
			bits[i] = random.Uint64() & 1
		}
		for start := 200; start < length-100; start += 1500 {
			code := uint64(start/1500*7) & 0x3f
			if different && start%4000 == 200 {
				code ^= uint64(channel)
			}
			packet, size := 0x7e0fa005<<8|code, 40
			if start%1000 == 200 {
				packet, size = 0x7e0fa006<<16|code<<8|^code&255, 48
			}
			for i := range size {
				bits[start+i] = packet >> (size - 1 - i) & 1
			}
		}
		// The decoder removes this scrambling.
		for i := range bits {
			if i >= 23 {
				bits[i] ^= bits[i-5] ^ bits[i-23]
			}
			level := math.Sin(float64(i)/20) * random.Float64() * 32767
			samples[i*channels+channel] = uint16(int16(level))&^1 | uint16(bits[i])
		}
	}
	data := make([]byte, 0, 2*len(samples))
	for _, x := range samples {
		data = binary.LittleEndian.AppendUint16(data, x)
	}
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestPacketReference compares the filter hdcd with FFmpeg.
func TestPacketReference(t *testing.T) {
	// FFmpeg makes the graph two times. The first one gets no samples.
	ignored := regexp.MustCompile(`(?m)^.*(Estimating duration.*|HDCD detected: no)\n`)
	for _, c := range []struct {
		channels  int
		different bool
		options   []string
	}{
		{2, false, []string{"cdt_ms=100", "process_stereo=0", "force_pe=1", "analyze_mode=lle:cdt_ms=100", "analyze_mode=pe", "analyze_mode=cdt:cdt_ms=100"}},
		{2, true, []string{"cdt_ms=100", "analyze_mode=tgm"}},
		{1, false, []string{"cdt_ms=100"}},
	} {
		name := filepath.Join(t.TempDir(), "samples")
		writePackets(t, name, c.channels, c.different)
		for _, options := range c.options {
			graph := fmt.Sprintf("amovie=%s:f=s16le:format_opts='sample_rate=44100\\:ch_layout=%dc',hdcd=%s", name, c.channels, options)
			filtertest.Compare(t, graph, avfilter.Formats{}, "-c", "pcm_s32le")
			if options != "process_stereo=0" { // This finds no packets.
				filtertest.CompareMessages(t, graph, ignored, "-c", "pcm_s32le")
			}
		}
	}
}

// TestCommandReference compares commands of the filters sendcmd and asendcmd with FFmpeg.
func TestCommandReference(t *testing.T) {
	file := filepath.Join(t.TempDir(), "commands.txt")
	commands := "# the first line\n0.3-0.7 [enter] lagfun decay 0.5,\n [leave] lagfun decay 0.9;\n# the end\n0.8 lagfun planes 1;"
	if err := os.WriteFile(file, []byte(commands), 0o600); err != nil {
		t.Fatal(err)
	}
	video := func(commands, rest string) string {
		return "testsrc2=s=160x120:r=10:d=1.5,sendcmd=c='" + commands + "'" + rest
	}
	audio := func(commands, rest string) string {
		return "aevalsrc='0.6*(mod(n/370,1)-0.5)+0.2*random(0)|0.4*(mod(n/(200+n/300),1)-0.5)':s=44100:d=1.5,asendcmd=c='" + commands + "'" + rest + ",aformat=flt"
	}
	for _, graph := range []string{
		"testsrc2=s=160x120:r=10:d=1.5,format=yuv420p,sendcmd=f=" + file + ",lagfun",
		video("0.2-1.1 [expr] rotate angle TI*3,hue h 100*T+N;1.2 all enable 0", ",rotate=0,hue"),
		video("0.2-1.1 [enter+leave] crop x W/3,[expr|leave] crop y N", ",crop=80:60:0:0"),
		video("0.55 blend all_opacity 0.4;1 blend c1_opacity 0.1", ",format=yuv420p[a];smptebars=s=160x120:r=3:d=2[b];[a][b]blend=all_mode=multiply"),
		video("0.55 overlay@me x 20;0.8 overlay@you y 11", "[a];smptebars=s=80x60:r=7:d=1[b];[a][b]overlay@me=y=n"),
		video("0.55 mix weights 1|3", ",format=yuv420p[a];smptebars=s=160x120:r=3:d=2,format=yuv420p[b];[a][b]mix"),
		video("0.55 tmix weights 1|3|9", ",format=yuv420p,tmix"),
		video("0.55 tblend all_opacity 0.4;1 tmedian percentile 0.1", ",format=yuv420p,tblend=all_mode=difference,tmedian=2"),
		video("0.55 streamselect map 0;1 streamselect map 1", "[a];smptebars=s=160x120:r=3:d=2[b];[a][b]streamselect=map=1"),
		video("0.55 setpts expr PREV_OUTPTS+T_CHANGE*10+1", ",setpts=PTS+3"),
		video("0.55 scroll h 0.1;1 median radius 3", ",scroll=h=0.03,format=yuv420p,median=2:radiusV=1"),
		audio("0.4 lowpass f 1200;0.8 lowpass w 2,lowpass c FL", ",lowpass=500"),
		audio("0.4 lowpass f 1200;0.8 lowpass m 0.4", ",lowpass=500:b=4096"),
		audio("0.4 acompressor ratio 9,alimiter limit 0.2;0.8 acompressor makeup 3", ",acompressor=threshold=0.05,alimiter"),
		audio("0.4 stereotools delay 5,aexciter amount 7;0.8 crossfeed strength 0.9", ",stereotools,aexciter,crossfeed"),
		audio("0.4 acrusher samples 7,aemphasis type cd;0.8 stereowiden feedback 0.8", ",acrusher=lfo=1:samples=3,aemphasis=type=riaa,stereowiden"),
		audio("0.4 crossfeed strength 0.9;0.8 virtualbass strength 1", ",crossfeed=block_size=1050,virtualbass"),
		audio("0.2 volume volume 0.5+0.3*sin(9*t);0.8 volume 2dB", ",volume=eval=frame:volume=1"),
		audio("0.41 amix weights 3|1", "[a];sine=d=1:samples_per_frame=700:r=44100,aformat=cl=stereo[b];[a][b]amix"),
		audio("0.41 atempo tempo 0.7;0.9 atempo tempo 1.9", ",atempo=1.2"),
		audio("0.41 silenceremove stop_threshold 0.3", ",silenceremove=start_periods=1:start_threshold=0.01:stop_periods=-1:stop_duration=0.005:stop_threshold=0.05:window=0.003"),
		audio("0.41 asubboost boost 5,adynamicsmooth basefreq 9000;0.9 crystalizer i 5", ",asubboost,crystalizer,adynamicsmooth"),
	} {
		args := []string{"-cpuflags", "0"}
		if strings.HasPrefix(graph, "aevalsrc") {
			args = append(args, "-c:a", "pcm_f32le")
		}
		filtertest.Compare(t, graph, avfilter.Formats{}, args...)
	}
}

// TestSyncTestReference compares the two outputs of the source avsynctest with FFmpeg. A picture shows the sound, because
// FFmpeg stops with an error if the graph ignores one of the outputs.
func TestSyncTestReference(t *testing.T) {
	// FFmpeg writes a part of the mark after the end of the row. A width that is not a multiple of 16 has unused memory there.
	for _, options := range []string{
		"d=3.5:s=408x300:fr=25", "d=9:cycle=1:p=1:s=408x240:fr=8", "d=3:dl=-7:p=2:fr=24000/1001:sr=48000:a=0.33:fg=red:bg=blue@0.5:ag=yellow:s=408x300",
	} {
		filtertest.Compare(t, "avsynctest="+options+"[a][v];[a]showwaves=s=408x200:n=1:mode=p2p,format=rgba[w];[v]format=rgba,[w]vstack=shortest=1", avfilter.Formats{})
	}
}

// TestPictureSoundReference compares the filter spectrumsynth with FFmpeg.
func TestPictureSoundReference(t *testing.T) {
	for _, format := range []string{"gray", "gray16"} {
		pictures := strings.ReplaceAll("testsrc2=s=66x120:d=1,format=F[m];mandelbrot=s=66x120:end_pts=10,trim=end=1,setsar=1,format=F[p];[m][p]", "F", format)
		for _, options := range []string{
			"", "=scale=lin:channels=2:win_func=hann", "=slide=replace:overlap=0.5:win_func=hamming",
			"=slide=scroll:sample_rate=48000:orientation=horizontal:channels=3", "=slide=rscroll:overlap=0.3:win_func=blackman",
		} {
			filtertest.Compare(t, pictures+"spectrumsynth"+options, avfilter.Formats{}, "-c", "pcm_f32le", "-cpuflags", "0")
		}
	}
}

// TestCoefficientReference compares the sources hilbert, afdelaysrc, afirsrc and afireqsrc with FFmpeg.
func TestCoefficientReference(t *testing.T) {
	graphs := []string{"hilbert=48000:99:10", "hilbert", "afdelaysrc", "afdelaysrc=3.7", "afdelaysrc=99.3:8000:77:500:mono", "afdelaysrc=8:t=20"}
	for name := range window.Names {
		graphs = append(graphs, "hilbert=t=201:w="+name)
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{}, "-c", "pcm_f32le")
	}
	for _, text := range []string{
		"afirsrc", "afirsrc=t=99:f=0 0.3 0.3 1:m=1 0.5 0.2 0:p=0 1 2 3:w=hann", "afirsrc=t=1024:r=8000:n=100", "afireqsrc", "afireqsrc=rock",
		"afireqsrc=p=jazz:i=cubic", "afireqsrc=p=metal:h=linear", "afireqsrc=custom:t=256:g=3 5 -7 90:b=100 1k 5000 9000:i=cubic",
		"afireqsrc=custom:t=2048:g=3 5 -7 -200:b=100 1k 5000 9000:r=8000:h=linear", "afireqsrc=custom:t=1024:g=3 5 -7:b=100 1k 5000:r=96000",
	} {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0", "-c", "pcm_f32le")
	}
	// The assembly code of FFmpeg gives a different phase, because this calculation makes rounding errors much larger.
	for _, options := range []string{
		"", "=hp=300", "=lp=5000:r=48000:n=100", "=hp=1000:lp=300", "=hp=300:lp=3000:round=1", "=lp=700:att=55", "=lp=700:att=40:beta=3", "=lp=2000:hptaps=99:lptaps=50:hp=50",
		"=lp=8000:phase=0", "=hp=100:phase=25", "=lp=3000:phase=75:att=80", "=lp=9000:hp=20:phase=100", "=lp=21000:att=180:beta=0",
	} {
		filtertest.Compare(t, "sinc"+options, avfilter.Formats{}, "-c", "pcm_f32le", "-cpuflags", "0")
	}
}

// TestNoiseReference compares the source anoisesrc with FFmpeg.
func TestNoiseReference(t *testing.T) {
	for _, options := range []string{"white:1", "pink:2:n=100", "brown:3:a=0.7", "blue:4:r=8000", "violet:4294967295", "velvet:6:density=0.3:a=0.6"} {
		filtertest.Compare(t, "anoisesrc=d=0.3:c="+options[:strings.Index(options, ":")]+":s="+options[strings.Index(options, ":")+1:], avfilter.Formats{}, "-c", "pcm_f64le")
	}
}

// TestAudioReference compares the audio filters and sources with FFmpeg.
func TestAudioReference(t *testing.T) {
	noise := "aevalsrc='mod(n*n,777)/777-0.5|random(0)-0.5':d=0.5"
	four := "aevalsrc='sin(n/9)|sin(n/7)|sin(n/5)|sin(n/3)':c=quad:d=0.1"
	// The volume of this sound changes, and it has silence.
	steps := "aevalsrc='(mod(n*n,777)/777-0.5)*gt(mod(t,2),0.7)|random(0)*lt(mod(t,3),1)':s=48000:d=5"
	graphs := map[string][]string{
		"pcm_s16le": {
			"sine=d=1",
			"sine=f=1000.7:b=4:r=48000:d=2",
			"sine=d=0.5:samples_per_frame='1602-n'",
			"anullsrc=d=0.3",
			"anullsrc=cl=5.1:r=48000:n=500:d=0.1,aformat=s16",
			"sine=d=1,volume=0.3:precision=fixed",
			"sine=d=1:b=4,volume=8:precision=fixed,equalizer=600:g=9:r=s16",
			"sine=d=1:b=4,volume=8:precision=fixed,aformat=s16p,aecho=1:1:9|70:1|0.7",
			"sine=d=1:b=4,volume=8:precision=fixed,treble=g=9:r=s16:a=tdii:m=0.8",
			"sine=d=1:b=4,volume=4:precision=fixed,equalizer=600:g=9:r=s16:b=700",
			"sine=d=1,volume=20dB:precision=fixed",
			"sine=d=1,volume=-0.3:precision=fixed",
			"sine=d=1,atrim=0.25:0.75",
			"sine=d=1,atrim=start_sample=100:end_sample=5000,asetpts=PTS-STARTPTS",
			"sine=d=1,asetpts=N/SR/TB",
			"sine=d=1,asettb=1/1000",
			"sine=d=1,aresample=48000",
			"sine=d=1,aresample=22050:osf=s16:ochl=stereo",
			"sine=d=1,aformat=r=8000:cl=stereo",
			"sine=d=1,apad=pad_len=3000",
			"sine=d=1,apad=whole_dur=1.5:packet_size=1000",
			"sine=d=1,apad,atrim=end=2",
			"sine=d=0.5[a];sine=d=0.3:f=1000[b];[a][b]concat=v=0:a=1",
			"sine=d=0.1,aformat=cl=stereo,pan=4.0|c0=0.5*c0+0.7*c1|c1=c1-c0|c3<c0+3*c1",
			"sine=d=0.1,aformat=cl=5.1,pan=stereo|FL<FL+0.5*FC+.6e0*SL|FR < FR + 0.5*FC - 0.6*SR",
			"sine=d=0.1,aformat=cl=stereo,pan=5.1|FC=FR|LFE=FL|c0=FL",
			"sine=d=0.1,aformat=cl=stereo,pan=mono|c0=c0 + c7",
			"testsrc2=d=1.3[a];sine=d=0.1[b];testsrc2=d=0.3[c];sine=d=0.9[d];[a][b][c][d]concat=2:1:1[v][x];[v]nullsink;[x]anull",
			"sine=d=2,afade=d=0.5",
			"sine=d=2,afade=t=out:st=1.2:d=0.3:curve=qsin",
			"sine=d=1,afade=out:ss=1000:ns=5000:c=exp:silence=0.1:unity=0.7",
			"sine=d=1,afade=ss=9000:ns=5000:c=cbr:silence=0.1:unity=0.7",
			"sine=d=1,aformat=cl=stereo,afade=in:3000:9000:c=esin:enable='gte(t,0.1)'",
			"sine=d=2[a];sine=d=2:f=600[b];[a][b]acrossfade=d=0.7",
			"sine=d=2[a];sine=d=2:f=600[b];[a][b]acrossfade=ns=20000:o=0:c1=exp:c2=log",
			"sine=d=0.3[a];sine=d=0.4:f=600[b];[a][b]acrossfade=d=0.7:c1=nofade:c2=qua",
			"sine=d=1[a];sine=d=0.7:f=600[b];sine=d=1:f=700[c];[a][b][c]acrossfade=n=3:d=0.5",
			"sine=d=1,aformat=cl=stereo,asetrate=48000",
			"sine=d=1,asettb=1/1000,asetrate=r=22050",
			"sine=d=1,asetnsamples=1500",
			"sine=d=1,asetnsamples=n=700:p=0",
			"sine=d=1,asetnsamples=700:enable='lt(t,0.5)'",
			"sine=d=1,aformat=s16p:cl=stereo,adelay=200|300",
			"sine=d=0.3,aformat=u8p:cl=3.0,adelay=1.5s|500S|10.7",
			"sine=d=0.3,aformat=s16p:cl=5.1,adelay=50|0|20:all=1",
			"sine=d=1,aselect='mod(n,3)'",
			"sine=d=1,aselect='gt(samples_n+t,1024.5)*sample_rate'",
			"sine=d=1,aloop=2:5000",
			"sine=d=1,aloop=2:5000:3333",
			"sine=d=1,aformat=s16p:cl=stereo,aloop=1:99999:3333",
			"sine=d=1,aloop=3:3000:-1:time=0.5",
			"sine=d=1,aloop=2:100:900",
			"sine=d=1,areverse",
			"sine=d=1,aformat=cl=5.1,areverse",
			"sine=d=1,aformat=u8p:cl=stereo,areverse",
			"sine=d=1[a];sine=d=0.6:f=900:samples_per_frame=700[b];[a][b]ainterleave",
			"sine=d=1,atempo=2",
			"sine=d=2,aformat=cl=stereo,atempo=0.7",
			"sine=d=3:r=48000,atempo=1.13",
			"sine=d=3:b=3,atempo=7.3",
			"sine=d=0.4,channelsplit=mono",
			"sine=d=0.4[a];sine=d=0.6:f=900[b];[a][b]amerge",
			"sine=d=0.4,aformat=cl=stereo[a];sine=d=0.6:f=900:samples_per_frame=700[b];[a][b]amerge=layout_mode=reset",
		},
		"pcm_s32le": {
			"sine=d=1,aformat=s32,volume=0.77:precision=fixed",
			"sine=d=1:b=4,aresample=osf=s32p,bass=g=19:r=s32:a=svf",
			"sine=d=1:b=4,aresample=osf=s32p,aecho=1:0.7:9|70:1|0.7",
			"sine=d=1:b=4,aresample=osf=s32p,highpass=r=s32:b=5000",
			"sine=d=1,aresample=osf=s32,volume=30:precision=fixed",
		},
		"pcm_u8": {
			"sine=d=1,aformat=u8,volume=1.77:precision=fixed",
			"anullsrc=d=0.1,aformat=u8",
		},
		"pcm_f32le": {
			"sine=d=1,volume=0.3",
			noise + ",bass=g=7:f=200:p=1:t=h:w=100",
			noise + ",treble=g=-7:t=s:w=0.7:p=1:c=FR",
			noise + ",tiltshelf=g=4:t=k:w=0.6:enable='lt(t,0.3)'",
			noise + ",bass=g=7:t=o:w=2:n=1:a=zdf",
			noise + ",treble=g=7:t=o:w=2:n=1",
			noise + ",bandpass=csg=1:t=h:w=900:m=0.7",
			noise + ",bandpass=csg=1:t=h:w=900:a=zdf",
			noise + ",lowpass=p=1:n=1",
			noise + ",highpass=p=1:a=tdi",
			noise + ",allpass=o=1",
			noise + ",lowpass=0",
			noise + ",biquad=2:0.1:0.2:1:0.5:0.3:n=1",
			noise + ",biquad=0.5:0.1:0.2:1:0.5:0.3:a=zdf",
			noise + ",lowpass=b=1000,highpass=b=20000",
			noise + ",acompressor",
			noise + ",acompressor=level_in=2:threshold=0.05:ratio=9:attack=1:release=5:makeup=2:knee=1:detection=peak:link=maximum",
			noise + ",acompressor=mode=upward:threshold=0.5:ratio=5:mix=0.6",
			noise + ",acompressor=mode=upward:threshold=0.9:attack=5:knee=8",
			noise + "[a];sine=d=1:f=3:samples_per_frame=700[b];[a][b]sidechaincompress=threshold=0.01:attack=0.1:release=1:level_sc=3",
			"sine=d=1:f=300[a];" + noise + ",volume='sin(t*9)':eval=frame[b];[a][b]sidechaingate=threshold=0.2:attack=1:release=2:enable='gt(t,0.1)'",
			"sine=d=1,volume='t':eval=frame,agate=threshold=0.06:release=10",
			"sine=d=1,volume='t':eval=frame,agate=mode=upward:threshold=0.03:release=10:ratio=1.3:enable='gt(t,0.1)'",
			"sine=d=1,volume='t':eval=frame,agate=threshold=0.05:knee=1:detection=peak:range=0:makeup=3",
			"sine=d=1,volume='mod(t*3,1)':eval=frame,aecho",
			noise + ",aecho=0.8:0.9:30|17.3|200:0.5|0.3|0.2",
			noise + ",aecho=0.8:0.9:0.001|3:0.5|0.3",
			noise + ",volume=3,alimiter",
			noise + ",volume='1+sin(9*t)':eval=frame,alimiter=limit=0.4:attack=7:release=20:level=0:latency=1",
			noise + ",volume='1+sin(9*t)':eval=frame,alimiter=limit=0.4:attack=2:asc=1:level_in=2:level_out=0.9:latency=1",
			"sine=d=1,volume='30*t':eval=frame,alimiter=limit=0.7:attack=20:release=9",
			"sine=d=1,volume='t':eval=frame,compand",
			noise + ",volume='t':eval=frame,compand=.3|.2:1|.8:-90/-60|-60/-40|-40/-30|-20/-20:6:0:-90:0.2",
			noise + ",volume='t':eval=frame,compand=0|0:1|1:-90/-900|-70/-70|-30/-9|0/-3:6:3:0:0",
			noise + ",compand=points=-80/-105|-62/-80|-15.4/-15.4|0/-12|20/-7.6:delay=0.6",
			"sine=d=1,volume=0.3:enable='gte(t,0.5)'",
			"sine=d=1,volume='1-t':eval=frame",
			noise + ",volume=volume=-6dB",
			noise + ",afade=c=losi",
			noise + ",afade=out:c=ihsin:ns=20000",
			noise + ",afade=c=hsin2:ns=20000",
			noise + ",afade=c=dese:ns=20000",
			noise + ",afade=c=isinc:ns=20000",
			noise + ",afade=c=quatr:ns=20000",
			noise + ",atempo=1.5",
			noise + "[a];sine=d=0.7[b];[a][b]amix",
			noise + "[a];sine=d=0.7[b];sine=d=1.1:f=99:samples_per_frame=333[c];[a][b][c]amix=3:dropout_transition=0.1",
			noise + "[a];sine=d=0.7[b];[a][b]amix=duration=first:weights='1 -0.3'",
			noise + "[a];sine=d=0.3[b];[a][b]amix=duration=shortest:normalize=0",
			"sine=d=0.3[b];" + noise + "[a];[b][a]amix=weights=3",
			four + "[a];" + four + "[b];[a][b]amerge,pan=stereo|c0=c0+c5|c1=c1+c6",
			four + "[a];sine=d=1[b];[a][b]join=channel_layout=5.0:map=1.0-FC|0.BL-FL",
			four + ",aformat=cl=stereo[a];sine=d=1:samples_per_frame=512[b];[a][b]join=channel_layout=3.0",
			four + ",channelsplit=quad:FL+BR[a][b];[a][b]join",
			four + ",channelsplit=quad[a][b][c][d];[b][a][d][c]amerge=4",
			four + ",channelmap=3|2|1|0",
			four + ",channelmap=0|0|2:3.0",
			four + ",channelmap=map=FL-FR|FR-FL",
			four + ",channelmap=BL|BR",
			four + ",channelmap=1-FC|0-LFE|3-FL",
			four + ",channelmap=channel_layout=stereo",
			four + ",pan=stereo|c0=c3|c1=c2",
			four + ",pan=mono|c0=.25*c0+.25*c1+.25*c2-.25*c3",
		},
		"pcm_f64le": {
			noise,
			"aevalsrc='mod(440*2*PI*t,1)-0.5':s=8000:n=100:d=0.2",
			"aevalsrc='n/100000|ch|nb_out_channels':c=3.0:d=0.1",
			noise + ",volume=0.3:precision=double",
			noise + "[a];aevalsrc='n/70000':d=0.7,aformat=cl=stereo[b];[a][b]amix",
			noise + ",afade=c=par:ns=20000",
			noise + ",aeval='val(0)*0.5|val(1)-val(0)|t'",
			noise + ",aeval='val(ch)/2':c=same",
			noise + ",aeval='val(9)':c=mono",
			noise + ",aecho=0.8:0.9:30|17.3|200:0.5|0.3|0.2",
			noise + ",biquad=1:-0.5:0.3:0.2:0.4:0.1:m=0.6",
			noise + ",equalizer=1000:o:1.5:3:b=3000",
			noise + ",loudnorm=I=-9:TP=-9",
			steps + ",loudnorm=I=-12:TP=-9",
			steps + ",loudnorm=measured_I=-20:measured_LRA=6:measured_TP=-30:measured_thresh=-35",
		},
	}
	for name := range strings.FieldsSeq("equalizer bass lowshelf treble highshelf tiltshelf bandpass bandreject lowpass highpass allpass") {
		for transform := range strings.FieldsSeq("di dii tdi tdii latt svf zdf") {
			options := "=700:a=" + transform
			if strings.HasSuffix(name, "shelf") || name == "equalizer" || name == "bass" || name == "treble" {
				options += ":g=5"
			}
			graphs["pcm_f32le"] = append(graphs["pcm_f32le"], noise+","+name+options)
		}
	}
	for _, options := range []string{
		"f=100:g=5", "f=50:g=9:n=0:b=1:r=0.2:t=0.05", "f=60:g=7:c=1:h=FR", "f=60:g=7:o=0.7",
		"f=60:g=7:v='p*0.8+t/100+ch/10':n=0:enable='mod(floor(t),2)'",
	} {
		// On ARM, the error function of the C library uses fused operations. Thus its last bit can be different.
		if text := steps + ",dynaudnorm=" + options; runtime.GOARCH == "arm64" {
			compareSamples(t, text, 0x1p-46)
		} else {
			graphs["pcm_f64le"] = append(graphs["pcm_f64le"], text)
		}
	}
	for _, text := range []string{
		"acrossover[a][b];[a][b]amerge", "aformat=dblp,acrossover=100 900 5000:6th:0.8:gain=-3dB 0.5 1|2dB[a][b][c][d];[a][b][c][d]amerge=4",
		"acrossover=700|3000:order=2nd:precision=double[a][b][c];[a][b][c]amerge=3", "acrossover=50 200 999.5:16th[a][b][c][d];[a][b][c][d]amerge=4",
		"acrossover=2000:20th:gain=2[a][b];[a][b]amerge",
	} {
		graphs["pcm_f64le"] = append(graphs["pcm_f64le"], noise+","+text)
	}
	limits := ":start_threshold=-30dB:stop_threshold=-25dB"
	for _, options := range []string{
		"start_periods=1", "stop_periods=-1:stop_duration=0.3", "stop_periods=2:stop_silence=0.1:enable='lt(t,3)'",
		"start_periods=3:start_duration=0.01:start_silence=0.02:start_mode=all:timestamp=copy",
	} {
		graphs["pcm_f64le"] = append(graphs["pcm_f64le"], steps+",silenceremove="+options+limits)
	}
	for method := range strings.FieldsSeq("avg rms peak median ptp dev") {
		text := steps + ",silenceremove=start_periods=1:start_duration=0.004:start_silence=0.003:stop_periods=-1:" +
			"stop_duration=0.02:stop_silence=0.01:window=0.005:detection=" + method + limits
		graphs["pcm_f32le"] = append(graphs["pcm_f32le"], text)
		graphs["pcm_f64le"] = append(graphs["pcm_f64le"], text)
	}
	compareSounds(t, graphs)
}

// compareSounds compares the samples of audio graphs with FFmpeg.
//
// Parameters:
//   - t: the test.
//   - graphs: the graphs for each codec. The name of the codec gives the format of the samples.
func compareSounds(t *testing.T, graphs map[string][]string) {
	for codec, graphs := range graphs {
		name := strings.TrimSuffix(strings.TrimPrefix(codec, "pcm_"), "le")
		format, err := avutil.ParseSampleFormat(map[string]string{"f32": "flt", "f64": "dbl"}[name])
		if err != nil {
			if format, err = avutil.ParseSampleFormat(name); err != nil {
				t.Fatal(err)
			}
		}
		for _, text := range graphs {
			filtertest.Compare(t, text, avfilter.Formats{SampleFormats: avfilter.NewList(format)}, "-c:a", codec)
		}
	}
}

// TestEffectReference compares the audio filters that change samples in place with FFmpeg.
func TestEffectReference(t *testing.T) {
	const (
		noise = "aevalsrc='mod(n*n,777)/777-0.5|random(0)*1.4-0.7':d=0.5"
		tones = "aevalsrc='sin(n/9)|0.6*sin(n/70)+0.4*random(0)-0.2':d=1.3"
		off   = ":enable=between(t\\,0.1\\,0.2)"
	)
	graphs := map[string][]string{}
	add := func(codec, source, format string, effects ...string) {
		for _, effect := range effects {
			graphs[codec] = append(graphs[codec], source+",aformat="+format+","+effect)
		}
	}
	for format := range strings.FieldsSeq("dbl dblp flt fltp") {
		add("pcm_f32le", noise, format, "acontrast=70")
		add("pcm_f64le", noise, format, "aphaser", "crystalizer", "crystalizer=-3:c=0", "crystalizer=i=5:c=0"+off)
	}
	for format := range strings.FieldsSeq("s16 s16p s32 s32p") {
		add("pcm_s32le", noise, format, "aphaser=0.9:3:type=s:speed=1.7:decay=0.8")
	}
	add("pcm_s16le", noise, "s16p", "aderivative", "earwax", "aderivative"+strings.Replace(off, ":", "=", 1))
	add("pcm_s32le", noise, "s32p", "volume=2,aderivative", "dcshift=0.3", "dcshift=-0.4", "dcshift=0.5:0.2", "dcshift=-0.5:0.2")
	add("pcm_f32le", noise, "fltp", "aderivative", "aintegral", "chorus=0.5:0.9:50|60|40:0.4|0.32|0.3:0.25|0.4|2.3:2|2.3|1.3",
		"chorus=0.7:0.9:55:0.4:0.25:2", "extrastereo", "extrastereo=-3:0", "extrastereo=1.5"+off, "stereowiden",
		"stereowiden=7:0.8:0.5:0.6", "stereowiden=delay=3"+off)
	add("pcm_f64le", noise, "dblp", "aderivative", "aintegral", "aintegral"+strings.Replace(off, ":", "=", 1), "compensationdelay=3:20:5",
		"compensationdelay=m=1:dry=0.5:wet=0.7:temp=-20"+off, "deesser=0.9:0.8:0.7", "deesser=i=1:m=1:f=1:s=e", "deesser=i=0.5:s=i",
		"deesser=0.7:0.2:0.1:s=o"+off, "haas", "haas=2:0.5:3:left:1:20:0.3:2:1:33:-0.7:0.5:0", "haas=middle_source=side", "haas=middle_source=1",
		"crossfeed", "crossfeed=0.7:0.3:0.9:0.7:0.8", "crossfeed=strength=1"+off, "crossfeed=block_size=1050,asetnsamples=1000", "crossfeed=0.7:0.3:0.9:block_size=70,asetnsamples=1000")
	add("pcm_f32le", tones, "dblp", "tremolo", "tremolo=7.3:0.9", "tremolo=d=1"+off, "vibrato", "vibrato=3:1", "vibrato=0.7:0.3"+off, "flanger",
		"flanger=5:7:50:90:3:t:70:quadratic", "flanger=30:10:-95:interp=quadratic", "flanger=shape=t:phase=100", "apulsator", "apulsator=2:0.5:triangle:0.7:0.1:0.3:0.6",
		"apulsator=mode=square:timing=bpm:bpm=230:width=1.7", "apulsator=mode=sawup:timing=ms:ms=170:width=0", "apulsator=mode=sawdown:hz=7",
		"acrusher", "acrusher=2:0.5:5:0.3:log", "acrusher=bits=3:samples=9:mix=0.8:dc=2:aa=0.9", "acrusher=lfo=1:lforate=7:samples=30:lforange=100",
		"acrusher=bits=6:mode=log:lfo=1:samples=240:dc=0.5"+off, "acrusher=aa=0")
	for kind := range strings.FieldsSeq("col emi bsi riaa cd 50fm 75fm 50kf 75kf") {
		add("pcm_f32le", noise, "dblp", "aemphasis=1.3:0.7:type="+kind, "aemphasis=mode=production:type="+kind)
	}
	add("pcm_f64le", noise, "dblp", "aemphasis=type=cd"+off)
	for mode := range strings.FieldsSeq("lr>lr lr>ms ms>lr lr>ll lr>rr lr>l+r lr>rl ms>ll ms>rr ms>rl lr>l-r") {
		add("pcm_f64le", noise, "dblp", "stereotools=mode="+mode+":mlev=1.3:slev=0.7:sbal=0.3:mpan=-0.4")
	}
	add("pcm_f32le", noise, "dblp", "stereotools=2:0.6:0.3:-0.4:1:1:0:1:sclevel=5")
	add("pcm_f64le", noise, "dblp", "stereotools", "stereotools=muter=1:phaser=1:base=0.7:delay=11.3",
		"stereotools=base=-0.5:delay=-7.3:phase=77", "stereotools=balance_in=0.7:bmode_in=power:balance_out=-0.6:bmode_out=amplitude",
		"stereotools=balance_in=-0.2:bmode_in=power:balance_out=0.6:bmode_out=power"+off)
	graphs["pcm_f32le"] = append(graphs["pcm_f32le"], "sine=d=1[a];sine=d=0.7:f=90:samples_per_frame=700[b];[a][b]amultiply")
	graphs["pcm_f32le"] = append(graphs["pcm_f32le"], noise+"[a];"+tones+"[b];[a][b]amultiply", tones+"[a];"+noise+",aformat=fltp[b];[a][b]amultiply")
	compareSounds(t, graphs)
}

// TestFieldReference compares the filters for the fields of interlaced pictures. The fields are different pictures, because
// the source of most graphs has two times the frame rate.
func TestFieldReference(t *testing.T) {
	const source = "testsrc2=d=0.4:r=50:s=162x124"
	for _, text := range []string{
		source + ",field",
		source + ",field=bottom",
		source + ",format=nv12,field=type=1",
		"testsrc2=d=0.2:s=99x53,format=rgb24,field=0",
		"testsrc2=d=0.4,setfield=tff,separatefields",
		"testsrc2=d=0.4,setfield=bff,format=yuv422p10,separatefields",
		"testsrc2=d=0.4,setfield=tff,separatefields,select='mod(n,4)',weave",
		source + ":rate=50,weave",
		source + ",format=gray,weave=bottom",
		"testsrc2=d=0.2:s=99x53,format=yuv420p,weave=b",
		source + ",doubleweave",
		"testsrc2=d=0.2:s=99x53,format=bgr24,doubleweave=first_field=b",
		"testsrc2=d=0.2,format=yuv422p,setfield=tff,fieldorder=bff",
		"testsrc2=d=0.2,format=yuv444p10,setfield=bff,fieldorder",
		"testsrc2=d=0.2,format=yuv444p,fieldorder",
		source + ",il=d:d",
		source + ",il=i:i:ls=1:cs=1",
		source + ",il=ls=1",
		source + ",format=yuva444p,il=l=d:c=i:a=d:as=1",
		source + ",format=rgba,il=l=i:a=d",
		"testsrc2=d=0.4:r=24,telecine",
		"testsrc2=d=0.4:r=24:s=99x53,format=yuv420p,telecine=b:2332",
		"testsrc2=d=0.4:r=24,telecine=pattern=0150",
		"testsrc2=d=0.4:r=24000/1001,telecine,fps=25",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestMotionReference compares the filters that move planes, parts of a picture and frames.
func TestMotionReference(t *testing.T) {
	const source = "testsrc2=d=0.2:s=99x53"
	for _, text := range []string{
		source + ",format=yuv420p,chromashift=5:-3:-9:4",
		source + ",format=yuv422p10,chromashift=5:-3:-9:4:wrap",
		source + ",format=yuvj444p,chromashift=-200:200:200:-200",
		source + ",format=yuv410p,chromashift=-200:200:200:-200:edge=wrap",
		source + ",format=gbrp,rgbashift=5:-3:-9:4:0:1",
		source + ",format=gbrap12,rgbashift=5:-3:-9:4:0:1:-7:6",
		source + ",format=gbrp10,rgbashift=5:-3:-9:4:100:-60:edge=wrap",
		source + ",format=yuv420p,scroll=0.1:-0.3",
		source + ",format=yuv422p10,scroll=-0.013:0.37:0.3:0.7",
		source + ",format=gbrap,scroll=h=1:v=0.999",
		source + ",format=gray,scroll=hpos=1:vpos=0.01",
		source + ",format=yuv420p,swapuv",
		source + ",format=yuva422p10,swapuv",
		source + ",format=gbrap,shuffleplanes=1:2:0:3",
		source + ",format=yuva444p,shuffleplanes=0:0:1:3,negate",
		source + ",format=yuva420p,shuffleplanes=3:2:1:0",
		source + ",format=yuv420p,swaprect",
		source + ",format=rgb24,swaprect=30:20:5:7:20:11",
		source + ",format=yuv422p10,swaprect=w/2:h/4:n*10:t*50:50*a/dar:30",
		source + ",format=yuv420p,swaprect=50:20:50:7:0:11",
		"testsrc2=d=1,shuffleframes=2 1 0",
		"testsrc2=d=1,shuffleframes=3|-1|-1|1|3",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestPixelReference compares filters that change each pixel or a small area.
func TestPixelReference(t *testing.T) {
	const source = "testsrc2=d=0.12:s=199x103"
	for _, text := range []string{
		source + ",format=yuv420p,vignette",
		source + ",format=yuv410p,vignette=PI/3:30:h-10:dither=0",
		source + ",format=rgb24,setsar=4/3,vignette=a=PI/4:mode=backward:aspect=3/2",
		source + ",format=gray,setsar=3/4,vignette='PI/4+t':w/2+n*10:eval=frame",
		source + ",format=yuv444p,vignette='PI/4+pts/r*tb'",
		source + ",format=yuv420p,noise=alls=20",
		source + ",format=yuv422p16,noise=alls=20:allf=t+u",
		source + ",format=nv12,noise=1234:60:t+a",
		source + ",format=gbrap,noise=c0s=20:c0f=p:c1s=30:c1f=a+p+t:c2s=50:c2f=u+p:c3s=9:c3f=a+u+p",
		source + ",format=yuv444p,noise=c0s=70:c1s=80:c1f=u+a:all_seed=7",
		source + ",format=yuv420p,deband",
		source + ",format=gbrp10,deband=0.1:0.2:0.3:0.4:c=1",
		source + ",format=yuva444p,deband=0.1:0.02:0.03:0.04:-9:-1:0:1",
		source + ",format=yuva422p10,deband=0.1:0.02:0.03:0.04:300:b=0",
		source + ",format=yuv420p,limiter=30:200",
		source + ",format=yuv422p10,limiter=auto:auto:5",
		source + ",format=gbrp12,limiter=300:3000",
		source + ",format=yuv444p,limiter=16:auto",
		source + ",format=yuva420p,lumakey=0.5:0.1:0.2",
		source + ",format=yuva444p12,lumakey=0.3:0.01:0.4",
		source + ",format=yuv420p,pixelize",
		source + ",format=yuv422p10,pixelize=7:5:min",
		source + ",format=gbrap,pixelize=1:200:max:p=9",
		source + ",format=yuv410p,pixelize=2:3",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestPaletteReference compares the filters that make and use a palette.
func TestPaletteReference(t *testing.T) {
	const source = "testsrc2=d=0.2:s=199x103,format=rgb32"
	for _, text := range []string{
		source + ",palettegen",
		source + ",palettegen=20:0",
		source + ",palettegen=stats_mode=single:transparency_color=0x123456",
		source + ",palettegen=stats_mode=diff:max_colors=100",
		"testsrc2=d=0.2,format=gbrp,noise=alls=40:allf=t,format=rgb32,palettegen",
		"testsrc=d=0.1:s=100x60,format=rgb32,palettegen",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	const own = ",split[a][b];[b]palettegen=max_colors="
	for i, dither := range []string{"0", "bayer", "heckbert", "floyd_steinberg", "sierra2", "sierra2_4a", "sierra3", "burkes", "atkinson"} {
		filtertest.Compare(t, source+own+strconv.Itoa(8+i*7)+"[p];[a][p]paletteuse="+dither, avfilter.Formats{})
	}
	for _, text := range []string{
		source + own + "30[p];[a][p]paletteuse=bayer:0",
		source + own + "30[p];[a][p]paletteuse=bayer:5:rectangle",
		source + own + "30[p];[a][p]paletteuse=diff_mode=rectangle",
		source + own + "30:stats_mode=single[p];[a][p]paletteuse=new=1",
		"testsrc2=d=0.2:s=199x103:alpha=100,format=rgb32" + own + "30[p];[a][p]paletteuse=alpha_threshold=101",
		"testsrc2=d=0.2:s=199x103:alpha=100,format=rgb32" + own + "30[p];[a][p]paletteuse=alpha_threshold=90",
		"testsrc2=d=0.2:s=199x103:alpha=100,format=rgb32" + own + "30:reserve_transparent=0[p];[a][p]paletteuse",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestLatticePaletteReference compares the filter latticepal.
func TestLatticePaletteReference(t *testing.T) {
	const source = "testsrc2=d=0.3:s=161x121:r=10:alpha=150,format="
	for _, text := range []string{
		"rgb24,latticepal",
		"bgr24,latticepal=dither=none:density=255",
		"rgba,latticepal=dither=bayer:alpha=1",
		"argb,latticepal=dither=blue_noise:alpha=1:density=30",
		"rgb0,latticepal=dither=blue_noise",
		"0bgr,latticepal=dither=bayer:density=7:max_colors=20",
		"abgr,latticepal=density=1",
		"bgra,latticepal=alpha=1:density=40:max_colors=60:refine=batched",
		"rgb24,noise=alls=40:allf=t,latticepal=density=60",
		"rgb24,noise=alls=40:allf=t,latticepal=density=33:refine=full",
		"rgba,noise=alls=40:allf=t,latticepal=alpha=1:density=20:refine=residual",
		"rgb24,noise=alls=40:allf=t,latticepal=density=90:refine=batched:dither=none",
		"rgb24,latticepal=refine=residual:max_colors=17:dither=bayer",
		"rgb24,latticepal=refine=full:max_colors=2",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
}

// TestSelectReference compares the filters zoompan and thumbnail.
func TestSelectReference(t *testing.T) {
	const zoom = "testsrc2=d=0.2:s=322x242:r=10,format="
	for _, text := range []string{
		zoom + "yuv420p,zoompan=d=4:s=160x120:z='min(pzoom+0.1*frame+0.05*on,3)':x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)+x/10+py'",
		zoom + "yuv422p,zoompan=z=2.3:x=33+px+frame*5+in_time*10+hsub:y=time*100+vsub+a+sar+dar:d=5-in:s=200x300:fps=30",
		zoom + "yuva444p,zoompan=z=1+pduration/2+it:x=ow:y=oh/3:d=3:s=99x77",
		zoom + "gbrp,zoompan=z=20:x=1000:d=0:s=64x64",
		zoom + "yuvj420p,zoompan=z=1+0/0:x=0/0:d=2",
		zoom + "gray,zoompan=1.5:-3:10:2:320x240:24000/1001",
	} {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0")
	}
	for _, format := range []string{"yuv420p", "yuv444p10", "gray", "ya8", "yuva422p", "rgb24", "bgr0", "argb", "0bgr", "gbrap", "gray16", "rgba64", "nv12"} {
		filtertest.Compare(t, "testsrc2=s=161x121:r=10:d=2.3,format="+format+",thumbnail=7", avfilter.Formats{})
	}
}

// inputs returns the description of several videos that are the inputs of a filter.
//
// Parameters:
//   - format: the pixel format.
//   - count: the number of videos.
func inputs(format string, count int) string {
	sources := []string{
		"testsrc2=d=0.5:s=162x122:r=10,format=%s[i0];", "testsrc2=d=0.7:s=162x122:r=15,format=%s,vflip[i1];",
		"testsrc2=d=0.5:s=162x122:r=5,format=%s,hflip[i2];", "testsrc2=d=0.4:s=162x122:r=10,format=%s,hflip,vflip[i3];",
	}
	var text, labels strings.Builder
	for i, source := range sources[:count] {
		text.WriteString(fmt.Sprintf(source, format))
		labels.WriteString(fmt.Sprintf("[i%d]", i))
	}
	return text.String() + labels.String()
}

// TestCombineReference compares the filters that calculate each value from the values of several pictures.
func TestCombineReference(t *testing.T) {
	for _, text := range []string{
		inputs("yuv444p", 3) + "maskedmerge", inputs("yuv444p10", 3) + "maskedmerge=planes=5", inputs("yuv444p16", 3) + "maskedmerge",
		inputs("yuv420p", 3) + "maskedmerge=enable=gt(t\\,0.2)",
		inputs("yuv444p", 3) + "maskedclamp", inputs("yuv422p10", 3) + "maskedclamp=undershoot=100:overshoot=30",
		inputs("yuv440p", 3) + "maskedmin", inputs("yuv444p12", 3) + "maskedmax", inputs("yuv444p", 3) + "maskedmax=2",
		inputs("yuv444p", 2) + "maskedthreshold=20", inputs("yuv420p10", 2) + "maskedthreshold=70:mode=diff", inputs("yuv444p", 2) + "maskedthreshold=planes=2:mode=1",
		inputs("yuv444p", 4) + "threshold", inputs("yuv420p16", 4) + "threshold=planes=6",
		inputs("yuv420p", 2) + "mix", inputs("yuv444p10", 3) + "mix=3:1 -2 3", inputs("yuv422p", 4) + "mix=inputs=4:weights=1|2:scale=0.2:duration=shortest",
		inputs("yuv444p", 2) + "mix=duration=first:planes=3", inputs("yuv444p", 3) + "mix=3:enable=lt(t\\,0.3)",
		"testsrc2=d=0.8,format=yuv420p,tmix", "testsrc2=d=0.8,format=yuv444p10,tmix=5", "testsrc2=d=0.8,format=gbrpf32,tmix=4",
		"testsrc2=d=0.8,format=yuv420p,tmix=4:1 2 3 4:planes=1", "testsrc2=d=0.3,format=rgb24,tmix=3:1 1 1:0.5", "testsrc2=d=0.3,format=gbrpf32,tmix=weights=1 2",
		"testsrc2=d=0.3,format=rgb24,tmix=1",
		inputs("yuv444p", 2) + "premultiply", inputs("yuv444p", 2) + "unpremultiply", inputs("yuv444p16", 2) + "premultiply=planes=3",
		inputs("yuv444p10", 2) + "unpremultiply", inputs("gray", 2) + "premultiply", inputs("yuv444p,setrange=full", 2) + "unpremultiply",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	for _, format := range []string{"yuva444p", "yuva444p12", "gbrap", "gbrap16", "gbrapf32"} {
		const source = "testsrc2=d=0.3:s=162x122:alpha=70,format="
		filtertest.Compare(t, source+format+",premultiply=inplace=1", avfilter.Formats{})
		filtertest.Compare(t, source+format+",setparams=alpha_mode=premultiplied,unpremultiply=inplace=1:planes=9", avfilter.Formats{})
	}
}

// TestRateReference compares the messages of the filter that measures changes of the frame rate with FFmpeg.
func TestRateReference(t *testing.T) {
	// FFmpeg makes a graph without frames first. The processor selects the sign of the result.
	empty := regexp.MustCompile(`(?m)^\[Parsed_vfrdet_\d\] VFR:-?nan \(0/0\)\n`)
	for _, text := range []string{"vfrdet", "select=not(mod(n\\,3))+eq(n\\,4),vfrdet", "setpts=N*N/10/TB,vfrdet"} {
		filtertest.CompareMessages(t, "testsrc2=d=1:s=64x64:r=10,"+text, empty)
	}
}

// TestMeasureReference compares the results of the filters that measure videos. The filter metadata shows them.
func TestMeasureReference(t *testing.T) {
	const still = "testsrc2=d=3:s=162x122:r=1,format=yuv422p,fps=10,"
	const high = "testsrc2=d=0.3:s=192x122:r=10," // For more than 8 bits, the filter xpsnr of FFmpeg needs rows without unused bytes.
	for _, text := range []string{
		inputs("yuv420p", 2) + "psnr", inputs("yuv444p10", 2) + "psnr=shortest=1", inputs("gbrp", 2) + "psnr", inputs("gbrap12", 2) + "psnr",
		inputs("yuv420p", 2) + "ssim", inputs("yuv444p10", 2) + "ssim", inputs("gbrp", 2) + "ssim", inputs("gray", 2) + "ssim",
		inputs("yuv422p", 2) + "identity", inputs("yuv444p16", 2) + "identity", inputs("yuv422p", 2) + "msad", inputs("gbrp10", 2) + "msad",
		"testsrc2=d=0.2:s=162x122,format=yuv420p,split,psnr", "testsrc2=d=0.2:s=162x122,format=yuv420p,split,ssim",
		inputs("yuv420p", 2) + "vif", inputs("yuv422p10", 2) + "vif=shortest=1", inputs("gray16", 2) + "vif", inputs("yuv444p", 2) + "hstack,scale=9:7,split[a],negate[b];[a][b]vif",
		inputs("yuv420p", 2) + "xpsnr", inputs("gray", 2) + "xpsnr",
		"testsrc2=d=0.1:s=700x500:r=50,format=yuv410p,split[a],noise=alls=9:allf=t:all_seed=1[b];[a][b]xpsnr",
		"testsrc2=d=0.2:s=2100x1300:r=10,split[a],noise=alls=9:all_seed=1[b];[a][b]xpsnr", "testsrc2=d=0.1:s=2101x1301:r=50,format=yuv420p,split[a],noise=alls=9:all_seed=1[b];[a][b]xpsnr",
		high + "format=yuv422p10,split[a],hflip[b];[a][b]xpsnr", high + "format=gbrap12,split[a],hflip[b];[a][b]xpsnr", high + "format=yuv420p16,split[a],noise=alls=9[b];[a][b]xpsnr",
		"testsrc2=d=0.2:s=16x12,format=yuv420p,split[a],noise=alls=9:all_seed=1[b];[a][b]xpsnr",
		"color=black:d=1:s=99x99:r=10,format=yuv420p[a];" + inputs("yuv420p", 1) + "null,fps=10,scale=99:99:flags=neighbor,setsar=1[b];[b][a]concat,blackdetect=d=0.3",
		still + "bbox", still + "format=yuv420p10,negate,bbox=700", still + "format=gray,bbox=255",
		still + "entropy", still + "format=gbrp10,entropy=diff", still + "format=gray16,entropy",
		still + "scdet", still + "format=gbrp10,scdet=0.01", still + "format=nv12,scdet=t=0.5:s=1", still + "format=p010,scdet=0.1", "testsrc2=d=1:s=162x122:r=10,format=rgb24,scdet=0.1",
		"color=black:d=1:s=99x99:r=10,format=yuv444p10,blackdetect=0.5:0:0.4", "color=white:d=1:s=99x99:r=10,format=yuv444p,setrange=full,blackdetect=0.5:pix_th=1",
		still + "freezedetect=d=0.4", still + "freezedetect=d=0.4:n=0.5", still + "format=yuv420p10,freezedetect=d=0:n=0",
		still + "metadata=add:a:12,metadata=add:b:x,metadata=modify:a:7,metadata=delete:b:y", still + "metadata=add:a:12,metadata=delete,metadata=add:c:1",
		still + "metadata=add:a:12x,metadata=select:A:13:less,metadata=select:a:12:equal,metadata=select:a:1:starts_with",
		still + "metadata=add:a:1.5,metadata=select:a:2:expr:expr=gte(VALUE1+0.5\\,USERVAL),metadata=print:a:.5:ends_with",
	} {
		filtertest.CompareMessages(t, text+",metadata=print", nil)
	}
}

// TestLineDataReference compares the filters that read data from the lines of the picture. The file has lines with captions and
// noise.
func TestLineDataReference(t *testing.T) {
	const width, height = 720, 32
	random := rand.New(rand.NewPCG(1, 2))
	picture := make([]byte, 0, 2*width*height)
	for y := range 2 * height {
		// Each line has a clock with seven periods, a start code with three bits, and 16 bits of data.
		bits := uint32(random.Uint32())<<3 | 1<<2
		noise := 2*(y%8) + 1
		for x := range width {
			value := 16.0
			switch bit := (float64(x) - 15) / 26.8; {
			case bit >= 0 && bit < 7:
				value += 92 * (1 - math.Cos(2*math.Pi*bit))
			case bit >= 7 && bit < 26 && bits>>int(bit-7)&1 != 0:
				value = 200
			}
			picture = append(picture, byte(value+float64(random.IntN(noise))))
		}
	}
	name := filepath.Join(t.TempDir(), "lines")
	if err := os.WriteFile(name, picture, 0o644); err != nil {
		t.Fatal(err)
	}
	messages := regexp.MustCompile(`(?m)^.* Estimating duration from bitrate.*\n`) // FFmpeg shows the name of the demuxer.
	source := fmt.Sprintf("movie=%s:f=rawvideo:format_opts='pixel_format=gray\\:video_size=%dx%d'", name, width, height)
	for _, text := range []string{
		"readeia608", "readeia608=chp=1:lp=0", "readeia608=2:90:0.5", "format=yuv420p10,readeia608=spw=0.1", "readvitc", "readvitc=-1:0.3:0.31",
	} {
		filtertest.CompareMessages(t, source+","+text+",metadata=print", messages)
	}
}

// TestReportReference compares the files that the filters write.
func TestReportReference(t *testing.T) {
	directory := t.TempDir()
	for number, text := range []string{
		inputs("yuv420p", 2) + "psnr=FILE", inputs("gbrap", 2) + "psnr=FILE:2:1", inputs("yuv420p", 2) + "ssim=f=FILE", inputs("yuv420p", 2) + "ssim360=f=FILE:use_tape=1", "testsrc2=d=0.3:s=192x122:r=10,format=gbrp10,split[a],hflip[b];[a][b]xpsnr=f=FILE", inputs("gray", 2) + "xpsnr=FILE",
		"testsrc2=d=0.2:s=162x122,format=yuv420p,split,psnr=FILE", "testsrc2=d=0.3,metadata=add:a:b,metadata=print:file=FILE",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			var files [2][]byte
			for i, run := range []func(text string){
				func(text string) { filtertest.Reference(t, text) }, func(text string) { filtertest.Run(t, text, avfilter.Formats{}) },
			} {
				name := filepath.Join(directory, fmt.Sprintf("report%d_%d", number, i))
				run(strings.Replace(text, "FILE", name, 1))
				var err error
				if files[i], err = os.ReadFile(name); err != nil {
					t.Fatal(err)
				}
			}
			if want, got := string(files[0]), string(files[1]); got != want || want == "" {
				t.Fatalf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestKeyReference compares the filters that select a range of colors with FFmpeg.
func TestKeyReference(t *testing.T) {
	for _, options := range []string{"hue=200:sat=0.7:val=0.6:similarity=0.4", "hue=-50:sat=-0.4:val=0.9:similarity=0.2:blend=0.4", "sat=0.5:val=-0.5", "hue=300:sat=-1:val=-1:similarity=0.5"} {
		for _, format := range []string{"yuva420p", "yuva422p10", "yuva444p16"} {
			filtertest.Compare(t, "testsrc2=d=0.2:s=99x71,format="+format+",hsvkey="+options, avfilter.Formats{})
		}
		for _, format := range []string{"yuv420p", "yuva444p", "yuv422p10", "yuv444p16"} {
			filtertest.Compare(t, "testsrc2=d=0.2:s=99x71,format="+format+",hsvhold="+options, avfilter.Formats{})
		}
	}
	for _, format := range []string{"yuva420p", "yuva422p", "yuva444p12", "yuva420p16", "gbrap", "gbrap10"} {
		filtertest.Compare(t, "testsrc2=d=2:s=98x70,format="+format+",backgroundkey", avfilter.Formats{})
		filtertest.Compare(t, "testsrc2=d=2:s=98x70,format="+format+",backgroundkey=0.05:0.2:0.7", avfilter.Formats{})
	}
}

// TestBorderReference compares the filters that move pixels with FFmpeg.
func TestBorderReference(t *testing.T) {
	for _, mode := range []string{"smear", "mirror", "fixed", "reflect", "wrap", "fade", "margins"} {
		for _, format := range []string{"yuv420p", "yuva422p10", "gbrap", "gray16"} {
			filtertest.Compare(t, "testsrc2=d=0.1:s=100x71,format="+format+",fillborders=16:23:9:33:"+mode+":0x5080f0a0", avfilter.Formats{})
		}
		filtertest.Compare(t, "testsrc2=d=0.1:s=100x70,format=yuv444p,fillborders=49:49:3:0:"+mode+":red", avfilter.Formats{})
	}
	for _, text := range []string{
		"yuv420p,shear=0.3", "yuv422p10,shear=-0.7:0.4:c=blue", "gbrap,shear=0.1:1.9:interp=nearest", "yuva444p16,shear=1:-1:red", "gray,shear=0:0:interp=0",
		"yuv420p,shear=-0.4:0.6:interp=nearest", "yuv420p,shear=0.4:enable=gt(t\\,0.1)",
		"yuv420p,untile=2x3", "rgb24,untile=7x2", "nv12,untile=1x3,format=yuv420p", "yuva444p10,untile=14x1", "pal8,untile=2x2,format=rgb24",
		"yuv420p,settb=1/1000,untile=2x1", "gray,setpts=N*N,untile=2x1",
	} {
		filtertest.Compare(t, "testsrc2=d=0.4:s=112x84,format="+text, avfilter.Formats{})
	}
}

// TestMedianReference compares the filters that find a median with FFmpeg.
func TestMedianReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,median", "yuv420p,median=2:percentile=0.1", "yuv422p10,median=3:radiusV=1:percentile=1", "gbrp12,median=1:5:2:0",
		"yuv420p,median=9:percentile=0.8", "yuva444p10,median=5:radiusV=17", "yuv444p16,median=6", "gray14,median=4", "yuv420p,median=60", "gray9,median=127",
	} {
		filtertest.Compare(t, "testsrc2=d=0.12:s=99x71,noise=alls=30,format="+text, avfilter.Formats{})
	}
	for _, text := range []string{
		"yuv420p,tmedian", "yuv444p10,tmedian=3:planes=5", "gbrp,tmedian=5:percentile=0.2", "gray16,tmedian=2:percentile=1", "yuv420p,tmedian=enable=gt(t\\,0.5)",
	} {
		filtertest.Compare(t, "testsrc2=d=1:s=99x71,format="+text, avfilter.Formats{})
	}
	for _, text := range []string{
		inputs("yuv420p", 3) + "xmedian", inputs("yuv444p10", 4) + "xmedian=4", inputs("yuv422p", 4) + "xmedian=inputs=4:percentile=0.9:planes=3",
		inputs("yuv444p16", 3) + "xmedian=percentile=0:shortest=1", inputs("yuv420p", 3) + "xmedian=enable=lt(t\\,0.2)",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestToneReference compares other filters that change the values of a video with FFmpeg.
func TestToneReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,lagfun", "yuv422p10,lagfun=0.8:5", "gbrpf32,lagfun=0.9", "gray16,lagfun=0.99:enable=gt(t\\,0.3)",
		"yuv420p,amplify", "yuv444p10,amplify=1:5:300:3:20:50", "gbrpf32,amplify=3:4:0.5:0.01", "gray,amplify=threshold=200:enable=gt(t\\,0.4)", "gbrap,amplify=2:3:100:planes=9",
		"yuv420p,cas", "yuv422p10,cas=0.7", "yuv444p16,cas=1:5", "gbrap,cas=0.3:15", "gray12,cas=0.5",
		"yuv420p,random=5:7", "yuv420p,setpts=N*N,random=30:99", "yuv420p,random=4:0", "yuv420p,null,random=2:4000000000",
	} {
		filtertest.Compare(t, "testsrc2=d=0.8:s=99x71,format="+text, avfilter.Formats{})
	}
}

// TestRemapReference compares the filters that select new colors and new positions, and the filters that show the values, with FFmpeg.
func TestRemapReference(t *testing.T) {
	presets := []string{
		"magma", "inferno", "plasma", "viridis", "turbo", "cividis", "range1", "range2", "shadows", "highlights", "solar", "nominal", "preferred", "total",
		"spectral", "cool", "heat", "fiery", "blues", "green", "helix",
	}
	for i, preset := range presets {
		format := []string{"yuv444p", "gbrp", "yuv422p10", "gbrap12", "yuva420p", "gray"}[i%6]
		filtertest.Compare(t, "testsrc2=d=0.04:s=112x80,format="+format+",pseudocolor=p="+preset, avfilter.Formats{})
		filtertest.Compare(t, "testsrc2=d=0.04:s=112x80,format=gbrp16,pseudocolor=p="+preset+":opacity=0.6", avfilter.Formats{})
	}
	for _, text := range []string{
		"yuv420p,pseudocolor='if(between(val,ymax,amax),lerp(ymin,ymax,(val-ymax)/(amax-ymax)),-1):if(between(val,ymax,amax),lerp(umax,umin,(val-ymax)/(amax-ymax)),-1):val/2:-1'",
		"yuva422p,pseudocolor=c0=255-val:c1=val+w/9:c2=h:c3=vmax-val:i=1", "yuv420p12,pseudocolor=val*2:val:umin:i=2:opacity=0.3", "yuva444p16,pseudocolor=c3=val/2:i=3",
		"rgb24,huesaturation=30", "bgra,huesaturation=-70:0.5:-0.2:lightness=1", "rgb48,huesaturation=100:-0.6:0.3:r+c:4", "argb,huesaturation=179:1:1:y+m+b:100:0.2:0.7:0.1",
		"bgr0,huesaturation=10:-1:strength=100", "bgra64,huesaturation=-20:0.9:0.1:lightness=1:strength=100", "gbrp,format=rgba,huesaturation=saturation=0.4:colors=g:enable=lt(t\\,0.2)",
		"rgba,despill", "bgra,despill=blue:0.3:0.2:0.4:-0.5:-1.5:0.3:1", "argb,despill=mix=1:expand=1:green=-50:brightness=9", "abgr,despill=green:alpha=1:red=2:blue=-3",
		"yuv444p,shufflepixels=s=5", "gbrap,shufflepixels=inverse:w=17:seed=99", "yuv444p10,shufflepixels=m=vertical:h=13:seed=7", "gray16,shufflepixels=1:1:h=9:s=1",
		"yuva444p,shufflepixels=m=block:w=16:h=11:s=77", "gbrp10,shufflepixels=inverse:block:20:7:8", "gray,shufflepixels=m=2:w=3:h=3:s=4000000000",
		"rgba,epx", "argb,epx=2", "bgra,scale=40:30:flags=neighbor,epx=3,epx=2",
		"yuv444p,floodfill=9:9:-1:-1:-1:-1:80:90:100", "gbrap10,floodfill=60:60:-1:-1:-1:-1:900:1000:0:512", "gray,floodfill=x=30:y=30:s0=-1:d0=255", "gray16,floodfill=5000:2", "yuva444p,floodfill=1:1:1:2:3:4:5",
		"yuv420p,maskfun", "yuv422p10,maskfun=300:700:5:sum=2000", "gray,maskfun=100:150:fill=77:sum=120", "gbrap16,maskfun=20000:30000:sum=1:fill=9000", "yuv444p,maskfun=5:9:0:sum=0",
		"yuv420p,histogram", "yuva444p,histogram=display_mode=overlay:levels_mode=logarithmic", "gbrp,histogram=d=parade:c=5:l=coloronblack", "gbrap12,histogram=70:0:c=15:l=grayoncolor:f=0.3:b=0.9",
		"yuv422p10,histogram=99:40:parade:logarithmic:l=whiteoncolor", "gray,histogram=l=blackongray", "yuv411p,histogram=l=coloronwhite", "gbrp9,histogram=l=blackoncolor", "yuv420p12,histogram=l=blackonwhite:c=2",
		"gbrp10,histogram=l=whiteongray:d=overlay", "yuv444p,histogram=l=colorongray", "gbrp,histogram=l=coloronwhite", "gbrp,histogram=l=whiteoncolor",
		"yuv420p,gradfun", "yuv444p,gradfun=20:4", "gray,gradfun=0.6:32", "yuv410p,gradfun=5:30", "gbrp,gradfun=30:9", "yuv440p,gradfun=3:enable=gt(t\\,0.2)",
		"yuv420p,noise=alls=9:allf=t,dedot", "yuv422p10,noise=alls=30:allf=t,dedot=dotcrawl:0.01:0.2", "yuv444p,noise=alls=40:allf=t,dedot=rainbows:tc=0.3:ct=0.01",
		"yuva420p16,noise=alls=20:allf=t,dedot=tl=0.4:tc=0.4:enable=gt(t\\,0.2)", "yuv420p,trim=end_frame=2,dedot",
	} {
		filtertest.Compare(t, "testsrc2=d=0.5:s=112x80:r=20,format="+text, avfilter.Formats{})
	}
	// FFmpeg draws in frames that are already at the output. Thus only the last frame of each picture is always the same.
	for _, text := range []string{
		"yuv420p,thistogram", "yuv444p10,thistogram=w=20:d=parade:e=1:slide=scroll", "gbrp,thistogram=9:slide=frame:levels_mode=logarithmic:e=1",
		"yuva420p,thistogram=30:slide=rscroll:d=overlay:b=0.2:e=1:ec=0x4080C0", "gbrap10,thistogram=10:slide=picture:c=9", "gray,thistogram=w=3:envelope=1",
		"yuv422p12,thistogram=4:e=1:levels_mode=logarithmic", "gbrap12,thistogram=c=15",
	} {
		filtertest.Compare(t, "testsrc2=d=0.5:s=112x80:r=20,format="+text+",reverse,trim=end_frame=1", avfilter.Formats{})
	}
	for _, curve := range []string{"none", "linear:2", "gamma", "gamma:1.2:0.4", "clip:1.5:peak=3", "reinhard", "reinhard:0.3:0.5:20", "hable:desat=0", "mobius:peak=1", "mobius:0.6:1.1:9"} {
		filtertest.Compare(t, "testsrc2=d=0.04:s=99x71,format=gbrpf32,tonemap="+curve, avfilter.Formats{})
	}
	for _, text := range []string{
		inputs("yuv420p", 2) + "framepack", inputs("yuv444p10", 2) + "framepack=tab", inputs("yuv422p", 2) + "framepack=lines", inputs("yuv420p", 2) + "framepack=columns",
		inputs("gbrp12", 2) + "framepack=columns", inputs("gray", 2) + "framepack=frameseq",
		inputs("yuv420p", 2) + "limitdiff", inputs("yuv444p10", 3) + "limitdiff=0.05:5:1", inputs("gbrap", 2) + "limitdiff=0.2:0.5:planes=9:enable=gt(t\\,0.2)", inputs("gray16", 2) + "limitdiff=0.1:4",
	} {
		filtertest.Compare(t, strings.ReplaceAll(strings.ReplaceAll(text, "r=15", "r=10"), "s=162x122", "s=101x71"), avfilter.Formats{})
	}
}

// TestDenoiseReference compares the filters that remove noise or mix frames, and the filter that changes the inks, with FFmpeg.
func TestDenoiseReference(t *testing.T) {
	noise := "noise=alls=20:allf=t,"
	for _, text := range []string{
		"rgb24,selectivecolor=reds=0.5 -0.2 0.3 0.1:blacks=0 0 0.4 -0.5:whites=-1 1 0 0.2", "bgra,selectivecolor=relative:cyans=0.5 0.5:neutrals=-0.3 0.2 1 0.7:yellows=1:greens=0 -1",
		"rgb48,selectivecolor=blues=-1 -1 -1 -1:magentas=0.2 0.4 0.6 0.8:whites=0.3:blacks=0.1:neutrals=0.2", "0rgb,selectivecolor=1:0.3:0.2:-0.1:enable=gt(t\\,0.2)",
		"yuv420p," + noise + "atadenoise", "yuv444p10," + noise + "atadenoise=0.1:0.3:0.05:0.2:s=5:p=5", "gbrap," + noise + "atadenoise=s=7:a=s:p=15:0a=0.2:0b=1",
		"yuv422p12," + noise + "atadenoise=0s=1:1s=0.5:2s=4:0a=0.3:0b=2:s=9", "gray," + noise + "atadenoise=0s=2:a=s:0b=0.5:0a=0.1:enable=lt(t\\,0.3)", "yuv420p,trim=end_frame=3,atadenoise",
		"gray16," + noise + "atadenoise=a=s:0a=0.2:0b=3:s=13", "yuv411p,trim=end_frame=1,atadenoise=s=6",
		"yuv420p," + noise + "trim=end_frame=1,nlmeans=3:r=7", "gbrp," + noise + "trim=end_frame=1,nlmeans=10:p=1:r=5:pc=5:rc=3", "yuv410p," + noise + "trim=end_frame=1,nlmeans=30:r=9:p=9:rc=41",
		"yuv420p,bilateral", "yuv444p10,bilateral=20:0.1:7", "gbrap16,bilateral=3:0.4:planes=9", "yuva422p,bilateral=200:1:15", "gray9,bilateral=0.5:0.01",
		"yuv420p,framerate", "yuv420p10,framerate=30", "yuv444p,framerate=24000/1001:interp_start=0:interp_end=255:scene=100", "yuv422p12,framerate=7:flags=0", "yuv420p,framerate=60:scene=0.5",
		"yuv411p,trim=end_frame=1,framerate=60", "yuv440p,setpts=N*N/20/TB,framerate=33:scene=30", "yuv420p,select=lt(n\\,4)+gt(n\\,7),framerate=50:scene=50",
	} {
		filtertest.Compare(t, "testsrc2=d=0.5:s=112x80:r=20,format="+text, avfilter.Formats{})
	}
}

// TestPatternSourceReference compares the sources that draw patterns and fractals with FFmpeg.
func TestPatternSourceReference(t *testing.T) {
	directory := t.TempDir()
	cells, row := filepath.Join(directory, "cells"), filepath.Join(directory, "row")
	for name, text := range map[string]string{cells: " @\n  @\n@@@\n", row: "@ @@  @"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{
		"life=seed=1", "life=s=71x33:seed=5:mold=10:r=60:ratio=0.3:death_color=#C83232:life_color=#00ff00", "life=s=40x30:seed=7:stitch=0:rule=S23/B36:mold=3:mold_color=blue", "life=s=9x5:seed=2:rule=6152:life_color=red",
		"life=f=" + cells + ":s=20x18", "life=" + cells + ":mold=20",
		"cellauto=seed=3", "cellauto=s=77x40:seed=9:rule=30:stitch=0:start_full=0:scroll=0", "cellauto=p=@@ @ @:s=50x20:rule=18:full=0", "cellauto=p=@  @ @@@:scroll=0", "cellauto=" + row + ":rule=90:s=33x9",
		"sierpinski=seed=1", "sierpinski=s=99x77:seed=4:jump=3", "sierpinski=s=99x77:seed=4:jump=5:type=triangle",
		"perlin=random_mode=ken:s=99x77:r=10", "perlin=s=99x77:r=2:octaves=5:persistence=0.7:xscale=300.5:yscale=0.3:tscale=70:random_mode=seed:seed=7",
		"gradients=seed=1:c0=red:c1=blue:s=160x120", "gradients=seed=2:c0=red:c1=blue@0.3:c2=white:c3=0x102030:n=4:s=99x55:t=radial:speed=0.3,format=rgba64", "gradients=seed=3:c0=red:c1=blue:t=circular:s=99x55:d=0.2",
		"gradients=seed=5:c0=yellow:c1=blue:t=square:s=99x55:speed=1,format=gbrapf32",
	} {
		filtertest.Compare(t, text+",trim=end_frame=12", avfilter.Formats{})
	}
	// On ARM, FFmpeg calculates the angle for this type with fused operations. Thus the last bits can be different.
	spiral := "gradients=c0=yellow:c1=blue:c2=green:n=3:t=spiral:s=99x55:x0=30:y0=20:x1=70:y1=50,format=gbrapf32,trim=end_frame=12"
	if runtime.GOARCH == "arm64" {
		compareReal[float32](t, spiral, avfilter.Formats{}, 0x1p-16, "-f", "rawvideo")
	} else {
		filtertest.Compare(t, spiral, avfilter.Formats{})
	}
	for _, text := range []string{
		"", ":outer=iteration_count:inner=black", ":outer=white:inner=period:end_scale=0.0001:end_pts=5", ":outer=outz:inner=convergence:start_x=-0.5:start_y=0", ":morphamp=0.2:maxiter=200:bailout=3",
		":start_scale=0.01:end_scale=0.00001:end_pts=10:maxiter=1000", ":maxiter=5",
	} {
		filtertest.Compare(t, "mandelbrot=s=120x90"+text+",trim=end_frame=5", avfilter.Formats{})
	}
}

// TestEquationReference compares the filters that change each pixel with an expression or with a table.
func TestEquationReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,geq=lum(X+5*sin(Y/9)\\,Y)", "yuv422p10,geq=p(W-X\\,Y/3):cb(X\\,Y)+N*9:128+T*100", "yuva444p,geq=lum=p(X\\,Y):a=X*2",
		"yuva420p,geq=lum(X\\,H-Y)", "gbrp,geq=r=g(X\\,Y)*SW:b=b(X/2\\,Y/2)", "gbrap12,geq=g=255:i=n", "gbrpf32,geq=r=p(X+0.3\\,Y*1.01)", "gray16,geq=p(X-7.5\\,Y+3.25):i=nearest",
		"yuv444p,geq=lum=(psum(X+5\\,Y+5)-psum(X-5\\,Y+5)-psum(X+5\\,Y-5)+psum(X-5\\,Y-5))/100:cb=psum(X\\,Y)/(X+1)/(Y+1):cr=abs(psum(X*2-9\\,Y*2-9))/9999",
		"yuv420p,geq=random(1)*255+cr(X*SW\\,Y*SH)/9:128", "gray10,geq=st(0\\,ld(0)+1)+alpha(X\\,Y)+cb(1\\,1)", "yuv420p,geq=lum=0/0:enable=gt(t\\,0.2)",
		"rgb24,normalize", "gbrp,normalize=0x102030:0xF0D0A0:3:0.4:0.7", "gbrap12,normalize=smoothing=20:strength=0.5", "bgra,normalize=whitept=gray:enable=gt(t\\,0.2)",
		"rgb48,normalize=white:black:independence=0", "0rgb,normalize=smoothing=1", "gbrp9,normalize=0x010101:0x818181",
		"yuv420p,tlut2=x-y+128:y:x", "gbrp10,tlut2=(x+y)/2:c3=0:enable=lt(t\\,0.2)",
	} {
		filtertest.Compare(t, "testsrc2=d=0.4:s=99x71,format="+text, avfilter.Formats{})
	}
	for _, text := range []string{
		inputs("yuv420p", 2) + "lut2", inputs("yuv420p", 2) + "lut2=(x+y)/2:max(x-y\\,0):y+w", inputs("yuv444p10", 2) + "lut2=abs(x-y):c1=y/bdx:shortest=1",
		inputs("gbrp", 2) + "lut2=x*4+y/bdy:d=10", inputs("yuv422p10", 2) + "lut2=(x+y)/8:d=8:enable=gt(t\\,0.2)", inputs("gray", 2) + "lut2=x*y:d=16",
		"testsrc2=d=0.2:s=99x71,format=yuv420p[a];testsrc2=d=0.2:s=99x71,hflip,format=yuv420p9[b];[a][b]lut2=(x*2+y)/2:d=9",
		"testsrc2=d=0.2:s=99x71,format=gbrp10[a];testsrc2=d=0.2:s=99x71,hflip,format=gbrp[b];[a][b]lut2=max(x-y\\,0):min(y*x\\,65535):d=8",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestEdgeReference compares the filters that find edges, correct the geometry and combine planes with FFmpeg.
func TestEdgeReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,edgedetect", "gbrp,edgedetect=mode=colormix", "yuv422p,edgedetect=0.2:0.05:canny:planes=y+u", "gbrp,edgedetect=mode=canny:high=0.1:low=0.3", "gray,edgedetect=0:0",
		"yuv420p,lenscorrection=k1=-0.2:k2=-0.02", "yuv422p10,lenscorrection=0.3:0.6:0.4:-0.3:i=bilinear", "gbrap,lenscorrection=k1=0.5:fc=orange@0.4:i=bilinear",
		"yuva444p16,lenscorrection=k1=1:k2=1:fc=green", "yuv410p,lenscorrection=k2=0.9:fc=red:enable=gt(t\\,0.1)", "gbrp12,lenscorrection=k1=0.3:fc=blue", "gray14,lenscorrection=k1=-1:i=1",
		"yuv420p,bitplanenoise=filter=1", "yuv444p10,bitplanenoise=3:1", "gbrp,bitplanenoise=8:1", "gray16,bitplanenoise=12:1",
		"yuv420p,deflicker", "yuv422p10,deflicker=9:gm", "gray,deflicker=s=40:m=qm", "yuv444p12,deflicker=4:median", "yuv420p,deflicker=20:bypass=1",
		"yuv422p,signalstats=out=brng:c=red", "yuv444p10,signalstats=out=vrep", "yuv420p,noise=alls=40:allf=t,signalstats=out=tout",
		"yuv420p,mergeplanes=0x000201:yuv420p", "yuv444p,mergeplanes=0x020100:gbrp", "gbrap,mergeplanes=format=yuva444p:map0p=3:map1p=1:map2p=2", "yuv422p10,mergeplanes=0x000102:yuv422p10",
	} {
		filtertest.Compare(t, "testsrc2=d=0.6:s=99x71:r=20,format="+text, avfilter.Formats{})
	}
	for _, text := range []string{
		inputs("yuv420p", 3) + "displace", inputs("yuv422p", 3) + "displace=blank", inputs("rgb24", 3) + "displace=wrap", inputs("bgra", 3) + "displace=mirror",
		inputs("gbrp", 3) + "displace=blank", inputs("yuva444p", 3) + "displace=mirror:enable=gt(t\\,0.2)", inputs("rgba", 3) + "displace=blank",
		inputs("yuv420p", 2) + "hysteresis", inputs("yuv444p", 2) + "hysteresis=threshold=120:planes=1", inputs("gbrap", 2) + "hysteresis=threshold=90:eof_action=pass",
		inputs("yuv420p", 2) + "freezeframes=1:3:2", inputs("yuv444p", 2) + "freezeframes=first=2:last=99:replace=0", inputs("yuv444p", 2) + "freezeframes=9:12:3",
		"testsrc2=d=0.3:s=100x80,format=yuv420p,extractplanes=y+u+v[y][u][v];[y][u][v]mergeplanes=0x001020:yuv420p",
		"testsrc2=d=0.3:s=100x80,format=yuv444p[a];testsrc2=d=0.3:s=50x40,format=yuv444p[b];[a][b]mergeplanes=0x001112:yuv420p",
		"testsrc2=d=0.04:s=100x80,format=yuv444p10,split[a][b];[a][b]hysteresis=threshold=300",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestDetectionReference compares the filters that find or remove frames with a property, and their messages, with FFmpeg.
func TestDetectionReference(t *testing.T) {
	const source = "testsrc2=d=1:s=99x71:r=24,"
	ignored := regexp.MustCompile(`(?m)^.*(Telecine pattern.*|SITI Summary:\nTotal frames: 0|(Neither|TFF):     0 (Top|BFF):     0 (Bottom|Progressive):     0( Undetermined:     0)?)\n`) // The command makes a second graph.
	for _, text := range []string{
		source + "format=yuv420p,decimate", source + "format=yuv444p10,decimate=3:blockx=16:blocky=8:chroma=0",
		source + "format=yuv420p,fps=30,decimate", source + "format=yuv420p,fps=30,decimate=mixed=1",
		source + "format=yuv420p,setpts=PTS+5,decimate=4:mixed=1", source + "format=gray16,fps=36,decimate=3:dupthresh=0:scthresh=0.1",
		source + "format=yuv420p,fps=30,split[a][b];[b]scale=50:40:flags=neighbor[c];[a][c]decimate=ppsrc=1",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	for _, text := range []string{
		"format=yuv420p,idet", "format=yuv422p10,telecine,idet=half_life=5", "format=yuv420p,telecine=bottom,idet=1.01:1.1:1.2", "format=gray,setfield=tff,idet=analyze_interlaced_flag=5",
		"format=yuv420p,telecine,setfield=tff,idet=analyze_interlaced_flag=5", "format=yuv420p,trim=end_frame=1,idet", "format=yuv444p,trim=end_frame=2,idet",
		"format=yuv420p,deflicker=6", "format=yuv420p,deflicker=6:hm:bypass=1", "format=gray10,deflicker=6:cm", "format=yuv420p,deflicker=7:pm", "format=yuv422p,deflicker=11:median",
		"format=yuv420p,trim=end_frame=3,deflicker=9:am", "format=yuv420p,bitplanenoise", "format=gbrp10,bitplanenoise=5", "format=gray,bitplanenoise=16",
		"format=yuv420p,signalstats", "format=yuv422p10,signalstats=tout+vrep+brng", "format=yuv444p16,signalstats=brng:brng", "format=yuv411p,noise=alls=30:allf=t,signalstats=stat=tout",
		"format=yuv420p,blurdetect", "format=gbrap,blurdetect=0.4:0.1:20:50:32:24:planes=7", "format=yuv444p,avgblur=2,blurdetect=block_width=16:block_height=16:planes=7",
		"format=yuv420p,siti", "format=yuv422p10,siti=1", "format=yuvj420p,siti=print_summary=1", "format=yuv420p,setrange=full,siti",
		"format=yuv420p,blockdetect", "format=gbrap,blockdetect=2:40:15", "format=yuv444p,pixelize=w=9:h=9,blockdetect=planes=7", "format=yuv410p,blockdetect=planes=7",
	} {
		filtertest.CompareMessages(t, source+text+",metadata=print", ignored)
	}
}

// TestProbeReference compares the filters that show the values of single pixels.
func TestProbeReference(t *testing.T) {
	for _, graph := range []string{
		"yuv420p,datascope=s=320x240", "yuv420p,datascope=320x240:3:5:color2:1:0.3:dec:5", "rgb24,datascope=s=321x243:mode=color:axis=1:y=90",
		"rgba,datascope=s=320x240:mode=color2", "gbrp10,datascope=s=320x240:x=125:axis=1:mode=color2", "yuva444p12,datascope=s=400x200:format=dec:mode=color:axis=1:x=9",
		"gray,datascope=s=100x90:axis=1", "rgba64,datascope=s=400x200:mode=color2:components=9", "yuv411p,datascope=s=320x240:mode=color2:components=8",
	} {
		filtertest.Compare(t, "testsrc2=s=130x98:d=0.2,format="+graph, avfilter.Formats{})
	}
	for _, graph := range []string{
		"yuv420p,pixscope", "yuv420p,pixscope=x=1:y=0:w=80:h=33:o=0.9", "rgb24,pixscope=x=0.2:y=0.2:w=3:wx=0.1:wy=0.3", "bgra,pixscope=x=0.9:y=0.9:wx=-0.8",
		"gbrp10,pixscope=0.1:0.4:12:12", "yuva444p12,pixscope=wx=-0.4", "gray,pixscope", "bgr48,pixscope=x=0.7",
		"yuv420p,oscilloscope", "yuv422p10,oscilloscope=x=0.2:y=0.7:s=1:t=0.8:o=0.4:c=15", "rgb24,oscilloscope=t=0.1:tx=0:ty=0:tw=1:th=1", "bgra,oscilloscope=c=1:g=0:st=0",
		"gbrp,oscilloscope=sc=0:c=5", "gbrp12,oscilloscope=t=1:s=0.5", "gray,oscilloscope=c=1:tw=0.3", "yuv410p,oscilloscope=c=2:th=0.1",
	} {
		filtertest.Compare(t, "testsrc2=s=900x620:d=0.2,format="+graph, avfilter.Formats{})
	}
}

// TestSmoothingReference compares filters that reduce noise, blur, or equalize the histograms.
func TestSmoothingReference(t *testing.T) {
	source := "testsrc2=s=130x99:d=0.5,noise=alls=30:allf=t+u:all_seed=5,format="
	for _, graph := range []string{
		"yuv420p,chromanr", "yuv444p,chromanr=thres=90:sizew=9:sizeh=2:stepw=3:steph=2", "yuva422p10,chromanr=50:distance=euclidean", "yuv411p,chromanr=60:3:4:threy=20:threu=9:threv=30",
		"yuv420p16,chromanr=distance=euclidean:thres=200:stepw=2", "yuv444p14,chromanr=thres=150:distance=1:threu=40", "yuv420p,chromanr=200:100:100:50:50", "yuv411p,chromanr=100:12:12:5",
		"yuv420p,dblur", "yuva444p10,dblur=angle=120:radius=20", "gbrp,dblur=0:8", "gray16,dblur=200:100:1", "yuv410p,dblur=90:3:planes=5", "gbrpf32,dblur=30:9", "yuv420p,dblur=radius=0",
		"yuv420p,split[a][b];[b]scale=60:40:flags=neighbor,negate[c];[a][c]midequalizer", "yuv444p10,split[a][b];[b]lutyuv=y=val/2[c];[a][c]midequalizer=planes=1",
		"gbrp,split[a][b];[b]lutrgb=r=val/2:g=99[c];[a][c]midequalizer", "gray12,split[a][b];[b]negate[c];[a][c]midequalizer",
		"yuv420p,fade=n=9,tmidequalizer", "yuv444p10,fade=n=9,tmidequalizer=radius=2:sigma=1:planes=3", "gbrp,fade=n=9,tmidequalizer=radius=9:sigma=0.3", "gray12,fade=n=9,tmidequalizer=radius=20:sigma=0.8",
		"gray,fade=n=12,tmidequalizer=radius=6:sigma=0", "gray,trim=end_frame=3,tmidequalizer=radius=2", "gray,trim=end_frame=1,tmidequalizer",
		"rgb24,palettegen,showpalette", "rgb8,format=pal8,showpalette=s=7",
	} {
		filtertest.Compare(t, source+graph, avfilter.Formats{})
	}
}

// TestRemoveGrainReference compares all modes of the filter removegrain.
func TestRemoveGrainReference(t *testing.T) {
	source := "testsrc2=s=130x99:d=0.12,noise=alls=40:allf=t+u:all_seed=5,format="
	for mode := 1; mode <= 24; mode++ {
		filtertest.Compare(t, fmt.Sprintf("%syuv420p,removegrain=m0=%d", source, mode), avfilter.Formats{})
	}
	for _, graph := range []string{"yuva444p,removegrain=2:0:7:22", "gbrp,removegrain=1:13", "gray,removegrain=16:14", "yuv422p,removegrain=0:0:23:0"} {
		filtertest.Compare(t, source+graph, avfilter.Formats{})
	}
}

// TestScopeReference compares the graphs of colors and of brightness.
func TestScopeReference(t *testing.T) {
	source := "testsrc2=s=130x98:d=0.2,"
	for _, graph := range []string{
		"yuv420p,vectorscope", "yuva420p,vectorscope=m=color:g=green:f=white+black+name", "yuv444p,vectorscope=m=color2:g=color:f=7:e=instant",
		"yuva444p,vectorscope=color3:g=invert:o=0.4:f=7:e=peak:i=0.1", "yuv411p,vectorscope=color4:e=peak+instant:b=0.9", "yuv410p,vectorscope=color5:g=color:c=601",
		"yuv422p10,vectorscope=color2:g=color:f=7", "yuva444p12,vectorscope=color5:g=invert:f=7:e=1", "yuv444p9,vectorscope=color:g=green:f=7:c=601:e=3",
		"yuv440p12,vectorscope=color3:g=color:e=2:l=0.2:h=0.7", "yuva422p10,vectorscope=color4:g=color:t0=0.5", "yuv420p,vectorscope=t0=0.5:t1=-0.3:g=color:i=0.02",
		"gbrp,vectorscope", "gbrap,vectorscope=t0=0.5:t1=-0.3:i=0.05:e=3", "gbrp10,vectorscope=color2:x=0:y=1", "gbrap12,vectorscope=color:x=2:y=0", "gbrap10,vectorscope=color3",
		"yuv444p,vectorscope=x=0:y=2:g=color:f=7", "yuv444p,vectorscope=x=1:y=0:m=color:g=invert", "yuv444p10,vectorscope=x=2:y=1:m=color5:g=green",
		"yuv444p,vectorscope=x=1:y=1:m=color3", "gbrp12,vectorscope=x=2:y=2:t0=0.2", "gbrp,vectorscope=color4:l=0.3",
		"yuv420p,waveform", "yuv420p,waveform=c=7:g=green:fl=numbers+dots", "yuv422p,waveform=row:c=7:g=orange:d=parade:s=ire:t0=0.4:t1=-0.2", "yuva444p,waveform=c=15:d=overlay:g=invert:e=3",
		"yuv420p10,waveform=m=row:r=0:c=7:g=invert:s=millivolts:e=instant", "gray,waveform=e=peak:g=green", "gray12,waveform=row:0.2:g=green", "gbrp,waveform=c=7:e=peak:d=parade:g=green",
		"gbrap,waveform=c=5:d=overlay:r=0", "gbrp10,waveform=row:c=6:g=orange:fl=dots:o=0.3", "yuv410p,waveform=c=3:d=parade", "yuv410p,waveform=row:c=7", "yuv440p12,waveform=c=7:r=0:s=ire:g=green",
		"yuv420p,waveform=f=flat:g=green:s=ire:c=7:e=peak+instant", "yuv444p9,waveform=row:f=flat:g=green:s=millivolts", "yuva420p,waveform=f=flat:c=15:r=0:g=orange",
		"yuv422p,waveform=f=aflat:g=green:s=millivolts:e=3", "yuv444p12,waveform=row:f=aflat:g=invert:s=ire:r=0", "yuv420p,waveform=f=xflat:c=3:i=0.1", "yuv420p10,waveform=row:f=yflat:i=0.2:e=1",
		"yuv420p,waveform=f=chroma:g=green", "yuv420p10,waveform=row:f=chroma:g=green:s=ire:r=0", "yuv444p,waveform=f=chroma:s=millivolts:g=orange:c=7:d=parade",
		"yuv420p,waveform=f=color:g=invert:e=2", "yuv422p12,waveform=row:f=color:c=7", "gbrp12,waveform=f=color:c=7:r=0", "yuva422p,waveform=f=acolor:fm=size:b=0.2", "gbrap,waveform=row:f=acolor:d=parade:c=7:fm=size",
		"yuvj420p,waveform=input=all:c=7", "yuv411p,waveform=f=acolor:i=0.5:d=overlay:c=3:e=1",
	} {
		filtertest.Compare(t, source+"format="+graph, avfilter.Formats{})
	}
	for _, graph := range []string{
		"yuv420p,crop=127:95,waveform=c=7:d=parade", "yuv420p10,crop=126:94,format=yuv420p10,waveform=row:c=7:g=green", "yuv410p,crop=125:93,waveform=row:c=6:d=overlay",
		"yuv411p,crop=125:93,waveform=c=2", "yuv420p,crop=127:95,waveform=f=chroma:i=1", "yuv420p,crop=127:95,vectorscope=color3", "yuv420p|yuv444p,waveform",
	} {
		filtertest.Compare(t, source+"format="+graph, avfilter.Formats{})
	}
}

// TestControlReference compares the filters that control the streams of a graph but do not change the pictures or the sound.
func TestControlReference(t *testing.T) {
	const video, audio = "testsrc2=d=1:s=64x48:r=10", "sine=d=1:r=8000,asetnsamples=300"
	for _, text := range []string{
		video + ",segment=frames=3|7[a][b][c];[c][a][b]concat=n=3",
		video + ",segment=frames=2|+3|+4[a][b][c][d];[b][a][d][c]concat=n=4",
		video + ",segment=timestamps=0.25|+0.5[a][b][c];[a][b][c]concat=n=3,setpts=N",
		video + ",split[x][y];[y]crop=32:24,format=gray[z];[x][z]streamselect=inputs=2:map=1",
		video + ",split[x][y];[y]fps=25,hflip[z];[x][z]streamselect=map=1",
		video + ",perms=random:seed=1,perms=rw,hflip,perms=toggle,drawbox=c=red,perms=ro,drawbox=x=9,sidedata=delete,sidedata=delete:DISPLAYMATRIX",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	for _, text := range []string{
		audio + ",asegment=samples=1000|3100[a][b][c];[c][a][b]concat=n=3:v=0:a=1",
		audio + ",asegment=timestamps=0.1|0.1|+0.3[a][b][c][d];[d][c][b][a]concat=n=4:v=0:a=1",
		audio + ",asplit[x][y];[y]volume=0.5,asetnsamples=500[z];[x][z]astreamselect=map=1", audio + ",asplit[x][y];[y]volume=0.5,asetnsamples=500[z];[x][z]astreamselect=map=0",
		audio + ",aperms=random:seed=1,volume=0.5,aperms=rw,aperms=toggle,asidedata=delete",
	} {
		filtertest.Compare(t, text, avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleS16)})
	}
	// FFmpeg makes the graph two times before the stream mapping.
	first := regexp.MustCompile(`(?s)^.*?Stream mapping`)
	for _, text := range []string{
		video + ",perms=seed=77", audio + ",aperms=mode=random:seed=4294967295",
		video + ",tmix=5,latency", video + ",reverse,latency", audio + ",areverse,alatency", video + ",tmix=5,latency=enable='gt(t,0.5)'",
	} {
		filtertest.CompareMessages(t, text, first)
	}
}

// TestRepairReference compares the filters that make blocks, noise and flashes smaller, or that change the colors.
func TestRepairReference(t *testing.T) {
	const noise = "testsrc2=d=0.3:s=160x112:r=10,noise=alls=25:all_seed=9,format="
	var graphs []string
	for _, format := range []string{"yuv420p", "gray", "gbrp", "yuv422p10", "gray16", "yuva444p12"} {
		graphs = append(graphs, noise+format+",deblock", noise+format+",deblock=weak:4:0.3:0.2:0.3:planes=5", noise+format+",deblock=block=16:alpha=1:beta=1:gamma=1:delta=1",
			noise+format+",yaepblur", noise+format+",yaepblur=r=20:p=7:s=3000", noise+format+",guided", noise+format+",guided=radius=9:eps=0.002:mode=fast:sub=3:planes=15",
			noise+format+",split[a][b];[b]hflip[c];[a][c]guided=guidance=on:radius=2:eps=0.1:planes=7",
			noise+format+",split[a][b];[b]negate[c];[a][c]varblur=min_r=2:max_r=30:planes=7", noise+format+",split[a][b];[b]vflip[c];[a][c]varblur")
	}
	graphs = append(graphs,
		noise+"gbrpf32,split[a][b];[b]vflip[c];[a][c]varblur=max_r=20",
		noise+"yuv420p,crop=33:5,yaepblur=r=30", noise+"yuv410p,crop=60:8,guided=radius=20",
		"testsrc2=d=0.3:s=128x96:r=10,greyedge", "testsrc2=d=0.3:s=128x96:r=10,greyedge=0:5:2.3", "testsrc2=d=0.3:s=128x96:r=10,greyedge=2:0:0.7", "testsrc2=d=0.3:s=128x96:r=10,greyedge=1:20:3",
		"testsrc2=d=0.3:s=128x96:r=10,greyedge=0:1:0",
		"testsrc2=d=3:s=99x77:r=10,format=rgb24,negate=enable='mod(n,2)',photosensitivity",
		"testsrc2=d=3:s=99x77:r=10,format=bgr24,negate=enable='lt(mod(n,7),3)',photosensitivity=f=5:t=0.5:skip=3:blend=0.6",
		"testsrc2=d=1:s=99x77:r=10,format=bgr24,negate=enable='lt(mod(n,7),3)',photosensitivity=bypass=1",
	)
	for _, count := range []int{1, 2, 3, 4, 5, 9, 64} {
		graphs = append(graphs, fmt.Sprintf("testsrc2=d=0.2:s=96x80:r=10,format=gbrpf32[v];testsrc=d=0.1:s=320x320,format=gbrpf32,split[s][t];[t]hflip,negate[u];"+
			"[v][s][u]colormap=patch_size=40x40:nb_patches=%d:type=%d:kernel=%d", count, count%2, count/2%2))
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	filtertest.CompareMessages(t, "testsrc2=d=1:s=64x48:r=10,format=rgb24,negate=enable='lt(mod(n,7),3)',photosensitivity,metadata=print", regexp.MustCompile(`(?s)^.*?Stream mapping`))
}

// TestPositionReference compares the filters that take pixels or fields from other positions or other frames.
func TestPositionReference(t *testing.T) {
	const video = "testsrc2=d=1:s=64x48:r=10,format="
	const maps = "nullsrc=s=70x50:r=5:d=1,format=gray16,geq='mod(X*3+N*7,66)'[x];nullsrc=s=70x50:r=5:d=1,format=gray16,geq='mod(Y*2+X/5,48)'[y];"
	var graphs []string
	for _, format := range []string{"yuv444p", "rgb24", "abgr", "gbrap", "bgra64", "yuva444p10", "rgb48"} {
		graphs = append(graphs, maps+video+format+"[v];[v][x][y]remap=fill=0x4080c0a0")
	}
	graphs = append(graphs, maps+video+"gray10[v];[v][x][y]remap=gray:red", maps+video+"gray[v];[v][x][y]remap=format=gray")
	list := filepath.Join(t.TempDir(), "list")
	if err := os.WriteFile(list, []byte("# test\n0,1 +\n0,0 -\n;x\n1,1\n2,3 = b\n3,3 t =\n4,5 b\n5,6\n6,6\n7,8\n8,9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(t.TempDir(), "pattern")
	if err := os.WriteFile(pattern, []byte("-1,1 +\n0,0 - t\n1,-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"yuv420p", "rgb24", "gbrp10"} {
		graphs = append(graphs, video+format+",telecine,fps=25/2,detelecine", video+format+",telecine=bottom:2332,fps=25/2,detelecine=b:2332:start_frame=2", video+format+",detelecine=pattern=0113:start_frame=1",
			video+format+",detelecine=t:55111", video+format+",detelecine=pattern=2332:start_frame=5", video+format+",detelecine=pattern=202:start_frame=2",
			video+format+",fieldhint="+list, video+format+",fieldhint="+pattern+":pattern")
	}
	for _, format := range []string{"yuv420p", "yuv410p", "yuvj444p"} {
		for _, options := range []string{"", "=tilt=0", "=start=black:end=frame", "=start=frame:end=black:hold=5", "=pad=30", "=hold=9:pad=20:end=frame", "=start=black:hold=6"} {
			graphs = append(graphs, "testsrc2=d=6:s=34x26:r=10,format="+format+",tiltandshift"+options)
		}
	}
	filtertest.CompareMessages(t, "testsrc2=d=1:s=64x48:r=10,detelecine=pattern=2332:start_frame=5", regexp.MustCompile(`(?s)^.*?Stream mapping`))
	for _, text := range graphs {
		if strings.Contains(text, "detelecine") {
			text += ",copy" // FFmpeg writes to frames that a different filter still has. The filters copy and fps prevent this.
		}
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestSmallPictures makes sure that filters which look at near pixels accept pictures that are smaller than the area they use.
func TestSmallPictures(t *testing.T) {
	for _, size := range []string{"1x1", "2x1", "1x9", "7x2", "9x9"} {
		for _, format := range []string{"yuv420p", "gray16", "gbrpf32"} {
			for _, filter := range []string{"deblock", "deblock=weak", "yaepblur=r=9", "guided=radius=9", "split,varblur", "greyedge", "greyedge=2:0:3", "photosensitivity",
				"tiltandshift", "detelecine", "split=3,colormap=patch_size=1x1", "split[a][b];[b]format=gray16,split[c][d];[a][c][d]remap", "tile=1x4,w3fdif", "tile=1x4,estdif",
				"xbr=2", "hqx=4", "elbg", "split,multiply", "split,corr", "tile=3x3,vmafmotion", "colordetect",
				"split,convolve", "split,deconvolve", "split[a][b];[a]tile=2x2[c];[c][b]xcorrelate", "tile=3x3,fftfilt=dc_Y=1:weight_U=X", "fftdnoiz=9", "split,morpho", "tile=16x16,dctdnoiz=9",
				"split,vif", "split,xpsnr", "tile=9x9,mestimate=umh:mb_size=8,codecview=mvt=fp+bp", "qp=3,codecview=qp=1", "tile=9x9,fieldmatch=combmatch=full", "pixdesctest"} {
				text := fmt.Sprintf("testsrc=d=0.3:r=10:s=%s,format=%s,%s", size, format, filter)
				graph, sink, err := filtertest.NewGraph(text, avfilter.Formats{})
				if err != nil {
					t.Errorf("%s: %v", text, err)
					continue
				}
				for err == nil {
					var frame *avutil.Frame
					if frame, err = sink.Read(); err == nil {
						frame.Release()
					}
				}
				if err != io.EOF {
					t.Errorf("%s: %v", text, err)
				}
				graph.Close()
			}
		}
	}
}

// TestDeinterlaceReference compares the filters w3fdif and estdif.
func TestDeinterlaceReference(t *testing.T) {
	const video = "testsrc2=d=0.6:s=70x56:r=10,format="
	var graphs []string
	for _, format := range []string{"yuv420p", "yuv410p", "gray", "gbrap", "yuv422p10", "yuva444p12", "yuv420p14", "gray16"} {
		for _, filter := range []string{
			"w3fdif", "w3fdif=simple", "w3fdif=complex:frame:bff", "w3fdif=mode=frame:deint=interlaced",
			"estdif", "estdif=frame:bff", "estdif=rslope=4:redge=3:interp=2p", "estdif=rslope=15:redge=0:ecost=0:interp=6p:mcost=3", "estdif=rslope=2:dcost=0:ecost=1:mcost=0",
		} {
			graphs = append(graphs, video+format+",noise=alls=9:all_seed=4,separatefields,weave=bottom,"+filter)
		}
	}
	for _, filter := range []string{"w3fdif", "estdif"} {
		graphs = append(graphs, video+"yuv420p,"+filter+"=enable='between(n,2,4)'", video+"yuv420p,setfield=bff,"+filter,
			video+"yuv420p,"+filter+"=deint=interlaced", "testsrc2=d=0.1:s=16x4:r=10,"+filter, "testsrc2=d=0.4:s=1x9:r=10,format=yuv444p,"+filter)
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestEnlargeReference compares the filters epx, xbr and hqx.
func TestEnlargeReference(t *testing.T) {
	for _, video := range []string{"testsrc2=d=0.3:s=80x60:r=10", "testsrc=d=0.1:s=320x240:r=10,noise=alls=30:all_seed=7", "mandelbrot=s=99x77:r=5,trim=end_frame=1", "testsrc2=d=0.1:s=1x3:r=10"} {
		for _, filter := range []string{"epx", "xbr", "hqx"} {
			for n := 2; n <= 4; n++ {
				if n < 4 || filter != "epx" {
					filtertest.Compare(t, fmt.Sprintf("%s,format=rgba,colorchannelmixer=ab=0.7,%s=%d", video, filter, n), avfilter.Formats{})
				}
			}
		}
	}
}

// TestColorScoreReference compares filters that measure the properties of a video, and filters with two inputs or a small number of colors.
func TestColorScoreReference(t *testing.T) {
	const video = "testsrc2=d=0.6:s=70x56:r=10,format="
	const noise = ",noise=alls=30:all_seed=7:allf=t"
	const pair = ",split[a][b];[b]noise=alls=40:all_seed=3[c];[a][c]"
	var graphs []string
	for _, format := range []string{"yuv420p", "gray", "gbrap", "yuv422p10", "gray16", "yuva444p16"} {
		graphs = append(graphs, video+format+pair+"corr")
	}
	for _, format := range []string{"gbrpf32", "gbrapf32"} {
		graphs = append(graphs, video+format+",split[a][b];[b]hflip[c];[a][c]multiply", video+format+",split[a][b];[b]hflip[c];[a][c]multiply=scale=3:offset=-0.3:planes=5")
	}
	for _, format := range []string{"rgba", "abgr", "rgb24"} {
		for _, options := range []string{"seed=1", "l=16:seed=2", "l=5:n=9:seed=3", "l=1:seed=4", "l=3000:n=2:seed=5", "l=20:seed=6:use_alpha=1", "pal8=1:l=40:seed=7:use_alpha=1,format=bgra", "pal8=1:seed=9:use_alpha=1", "pal8=1:seed=8:n=3"} {
			if format != "rgb24" || !strings.Contains(options, "use_alpha") {
				graphs = append(graphs, video+format+",geq=r='r(X,Y)':g='g(X,Y)':b='b(X,Y)':a='mod(X*7,256)'"+noise+",elbg="+options)
			}
		}
	}
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	first := regexp.MustCompile(`(?s)^.*?Stream mapping`)
	for _, format := range []string{"yuv420p", "gray", "gbrap", "yuv422p10", "yuva444p16"} {
		filtertest.CompareMessages(t, video+format+pair+"corr,metadata=print", first)
	}
	for _, format := range []string{"yuv420p", "gray", "nv12", "yuv422p10", "p010"} {
		for _, size := range []string{"", ",crop=16:4", ",crop=4:10"} {
			filtertest.CompareMessages(t, video+format+noise+size+",vmafmotion,metadata=print", first)
		}
	}
	for _, format := range []string{"yuv420p", "yuvj420p", "gbrp", "yuva420p", "yuva444p10", "gbrap", "gbrap12", "nv12"} {
		for _, source := range []string{"testsrc2=d=0.3:s=70x56:r=10:alpha=128,format=", "color=0x202020@0.5:d=0.3:s=70x56:r=10,format=", "color=0xF0F0F0@0.5:d=0.3:s=70x56:r=10,premultiply=inplace=1,format=", "color=white@0.99:d=0.3:s=70x56:r=10,format="} {
			filtertest.CompareMessages(t, source+format+",colordetect", first)
		}
	}
}

// TestTimeMapReference compares the filters dejudder, fsync and addroi.
func TestTimeMapReference(t *testing.T) {
	const video = "testsrc2=d=2:s=64x48:r=24,"
	lines := filepath.Join(t.TempDir(), "map")
	if err := os.WriteFile(lines, []byte("0 0 1/25\n0 1 1/25\n\n3 2 1/25\n4 3 1/25\n4 5 1/25\n9 6 1/25\n30 7 1/25\n30 8 1/25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		video + "telecine=pattern=2332,dejudder", video + "telecine=pattern=32,dejudder=5", video + "setpts=PTS*4+mod(N\\,3),dejudder=3", video + "setpts='mod(N,20)*2+mod(N,4)',dejudder=2",
		video + "fsync=" + lines, video + "trim=end_frame=20,fsync=f=" + lines, video + "trim=start_frame=4,fsync=" + lines,
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	first := regexp.MustCompile(`(?s)^.*?Stream mapping|\[Parsed_showinfo_\d+\] \n`)
	for _, text := range []string{
		"addroi=3:4:20:30,showinfo", "addroi=iw/2:0:iw/2:ih/3:0.25,addroi=w=5:h=5:qoffset=-1/3,showinfo", "addroi=w=9:h=9,addroi=x=1:w=2:h=2:clear=1,sidedata=select:REGIONS_OF_INTEREST,showinfo", "setpts='if(gte(N,1),N*2-9*gte(N,5),0)',dejudder=2,showinfo",
	} {
		filtertest.CompareMessages(t, "testsrc2=d=1:s=64x48:r=10,"+text, first)
	}
}

// TestSpectrumReference compares the filters that use a Fourier transform of the picture.
func TestSpectrumReference(t *testing.T) {
	const video = "testsrc2=d=0.5:s=68x52:r=10,format="
	var graphs []string
	for _, format := range []string{"yuv420p", "yuv422p10", "gray16", "yuv444p12"} {
		for _, filter := range []string{
			"fftfilt=dc_Y=0:weight_Y='squish((Y+X)/100-1)'", "fftfilt=dc_Y=30:dc_V=4:weight_Y=1:weight_U='1+gte(X,WS/4)':eval=frame",
			"fftfilt=weight_Y='1+N*0.1+atan(weight_Y(X,Y+1)/W/H)*0.01':weight_V=0.5+weight_U(X\\,Y)/1e7:eval=frame",
			"fftdnoiz", "fftdnoiz=30:0.8:block=16:overlap=0.7:method=hard:planes=3", "fftdnoiz=20:prev=1", "fftdnoiz=20:next=1:window=welch:block=20", "fftdnoiz=20:prev=1:next=1:block=8:overlap=0.2",
		} {
			// If only the filter has the frame, FFmpeg changes it in its memory, and a block gets values of the blocks before it.
			graphs = append(graphs, video+format+",split[a][b];[a]"+filter+"[c];[c][b]hstack")
		}
	}
	for _, format := range []string{"yuv420p", "gbrap10", "yuva422p16", "gray"} {
		for _, filter := range []string{"convolve", "convolve=planes=2:noise=0.1:impulse=first", "deconvolve=noise=0.01", "deconvolve=planes=15"} {
			graphs = append(graphs, video+format+",split[a][b];[b]drawbox=x=20:c=white:t=fill:w=12:h=9,gblur=1[c];[a][c]"+filter)
		}
		for _, filter := range []string{"xcorrelate", "xcorrelate=planes=1:secondary=first"} {
			graphs = append(graphs, video+format+",split[a][b];[b]crop=24:20:20+n:4[c];[a][c]"+filter)
		}
	}
	graphs = append(graphs, video+"yuv420p,fftdnoiz=9:prev=1:next=1:enable='between(n,1,2)'", "testsrc2=d=0.1:s=68x52:r=10,fftdnoiz=9:prev=1:next=1")
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestShapeReference compares the filter morpho.
func TestShapeReference(t *testing.T) {
	var graphs []string
	for _, format := range []string{"yuv420p", "gbrap10", "yuva422p16", "gray"} {
		for mode := range 7 {
			for _, shape := range []string{"s=9x7,format=%s,drawbox=x=2:y=1:w=5:h=1:c=black", "s=20x3,format=%s,negate,hue=b=n", "s=5x90,format=%s", "s=99x6,format=%s,noise=alls=99:all_seed=3:allf=t"} {
				graphs = append(graphs, "testsrc2=d=0.4:s=68x52:r=10,format="+format+"[a];color=white:d=0.4:r=10:"+fmt.Sprintf(shape, format)+"[b];[a][b]morpho="+fmt.Sprint(mode))
			}
		}
	}
	const video, second = "testsrc2=d=0.4:s=68x52:r=10[a];", "=d=0.4:s=12x9:r=10,format=yuv420p[b];[a][b]morpho="
	graphs = append(graphs, video+"testsrc"+second+"mode=close:planes=5:structure=first", video+"color=c=black:"+second[1:]+"open",
		video+"testsrc"+second+"enable='between(n,1,2)'", video+"testsrc"+strings.Replace(second, "0.4", "0.2", 1)+"dilate:repeatlast=0")
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestFieldMatchReference compares the filter fieldmatch.
func TestFieldMatchReference(t *testing.T) {
	const video = "testsrc2=d=1.2:s=168x96:r=24,noise=alls=12:all_seed=5:allf=t,telecine="
	var graphs []string
	for _, format := range []string{"yuv420p", "yuv422p", "yuv411p", "yuv410p", "yuv444p"} {
		for _, options := range []string{"", "=mode=pc", "=mode=pc_u:combmatch=full:chroma=1:combpel=20", "=mode=pc_n_ub:scthresh=0:cthresh=4", "=mode=pcn:combmatch=full:blockx=32:blocky=8:mchroma=0",
			"=mode=pcn_ub:combmatch=full:field=bottom:order=tff:y0=20:y1=50:chroma=1", "=combmatch=none:order=bff"} {
			graphs = append(graphs, video+"top,format="+format+",fieldmatch"+options)
		}
		graphs = append(graphs, video+"bottom,format="+format+",fieldmatch=order=bff", video+"top,format="+format+",fieldmatch=cthresh=-1:combmatch=full")
	}
	graphs = append(graphs, "testsrc2=d=0.1:r=10,fieldmatch", video+"top,fieldmatch,decimate", video+"top,crop=167:93,format=yuv420p,fieldmatch=combmatch=full:chroma=1")
	for _, text := range graphs {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
	ignored := regexp.MustCompile(`(?s)^.*?Stream mapping|\[Parsed_telecine_\d+\][^\n]*\n`)
	filtertest.CompareMessages(t, video+"top,fieldmatch=combmatch=full:combpel=2,showinfo", ignored)
	filtertest.CompareMessages(t, video+"top,fieldmatch=combdbg=pcn", ignored)
	filtertest.CompareMessages(t, video+"top,fieldmatch=combdbg=pcnub", ignored)
	// FFmpeg does not send the last frame if there are two inputs.
	filtertest.Compare(t, video+"top,split[a][b];[b]format=yuv444p12[c];[a]gblur=1[d];[d][c]fieldmatch=ppsrc=1,trim=end_frame=30", avfilter.Formats{})
}

// TestCosineReference compares the filter dctdnoiz.
func TestCosineReference(t *testing.T) {
	for _, format := range []string{"rgb24", "bgr24", "gbrp"} {
		for _, options := range []string{"10", "20:n=4", "9:overlap=3", "30:n=4:overlap=9", "e=c/(20+c)", "n=4:e='gte(c,30)'"} {
			filtertest.Compare(t, "testsrc2=d=0.3:s=70x51:r=10,format="+format+",noise=alls=30:all_seed=3,dctdnoiz="+options, avfilter.Formats{})
		}
	}
}

// TestCodecInformationReference compares the filters that calculate and show information about the blocks of a picture.
func TestCodecInformationReference(t *testing.T) {
	const source = "testsrc2=d=0.6:s=162x122:r=10,format=yuv420p,"
	for _, method := range []string{"esa", "tss", "tdls", "ntss", "fss", "ds", "hexbs", "epzs", "umh"} {
		filtertest.Compare(t, source+"mestimate="+method+",codecview=mvt=fp+bp", avfilter.Formats{})
		filtertest.Compare(t, source+"mestimate="+method+":mb_size=8:search_param=24,codecview=mvt=bp", avfilter.Formats{})
	}
	for _, text := range []string{
		"mestimate,scale=100:80:flags=neighbor,codecview=mvt=fp", "mestimate,showinfo,codecview=mvt=fp:ft=pf", "select=eq(n\\,0),mestimate,codecview=mvt=fp",
		"qp=9,codecview=qp=1:block=1", "qp=x*4+y,codecview=qp=1", "qp='if(known,qp*2,40)',showinfo,codecview=qp=1", "qp,codecview=qp=1",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
	for _, format := range []string{
		"yuv420p", "yuva444p10le", "yuv422p12be", "gbrp16be", "gray10le", "ya16be", "rgb24", "bgra", "rgb48be", "rgb565le", "rgb555be", "bgr444le", "rgb0", "0bgr", "x2rgb10le",
		"nv12", "nv21", "p010le", "p016be", "yuyv422", "uyvy422", "monow", "monob", "rgb8", "bgr4", "rgb4_byte", "pal8", "gbrpf32le", "grayf32be",
		"xyz12le", "ayuv64le", "y210le", "xv30le", "xv36le", "yuv410p",
	} {
		filtertest.Compare(t, "testsrc2=d=0.1:s=61x37:r=10,scale=flags=accurate_rnd+bitexact,format="+format+",pixdesctest", avfilter.Formats{})
	}
}

// TestInterpolateReference compares the filter that calculates frames from the movement with FFmpeg.
func TestInterpolateReference(t *testing.T) {
	const source = "testsrc2=d=0.6:s=165x126:r=10,format="
	for _, text := range []string{
		"yuv420p,minterpolate=mi_mode=dup", "yuv422p,minterpolate=mi_mode=blend", "yuv420p,minterpolate", "yuv411p,minterpolate=fps=24", "gray,minterpolate=fps=7",
		"yuva444p,minterpolate=mc_mode=aobmc", "yuv410p,minterpolate=mc_mode=aobmc:mb_size=8", "yuv420p,minterpolate=me_mode=bidir", "yuv440p,minterpolate=me_mode=bidir:mb_size=4",
		"yuv422p,minterpolate=vsbmc=1:mb_size=8", "yuv420p,minterpolate=vsbmc=1:mc_mode=aobmc:me=umh", "yuv420p,minterpolate=vsbmc=1:me=esa:search_param=8",
		"yuv420p,minterpolate=me=umh:scd=none", "yuv420p,minterpolate=me=hexbs:mc_mode=aobmc:vsbmc=1", "yuv420p,minterpolate=me=tss:me_mode=bidir", "yuv420p,minterpolate=me=umh:me_mode=bidir:mb_size=8",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
	for _, text := range []string{"minterpolate=fps=25", "minterpolate=fps=25:scd=none", "minterpolate=fps=25:scd_threshold=2:mi_mode=blend"} {
		filtertest.Compare(t, "testsrc2=d=0.4:s=128x96:r=10,format=yuv420p[a];color=red:d=0.4:s=128x96:r=10,format=yuv420p[b];[a][b]concat,"+text, avfilter.Formats{})
	}
}

// TestStabilizeReference compares the filter that removes the movement of the camera with FFmpeg.
func TestStabilizeReference(t *testing.T) {
	const source = "testsrc2=d=0.8:s=320x240:r=10,crop=192:160:20+n*7-n*n:20+4*n-mod(n*n\\,11),format="
	for _, text := range []string{
		"yuv420p,deshake", "yuv422p,deshake=edge=blank", "yuv444p,deshake=edge=original:search=less", "yuv440p,deshake=edge=clamp:rx=32:ry=20",
		"yuv410p,deshake=blocksize=32:contrast=40", "yuv411p,deshake=x=17:y=9:w=120:h=100", "yuv420p,deshake=rx=0:ry=5", "yuv420p,rotate=0.02*n,deshake=edge=clamp",
		"yuv420p,rotate=-0.02*n:bilinear=0,deshake=edge=blank:contrast=20",
	} {
		filtertest.CompareNearly(t, source+text, avfilter.Formats{}, 0.001)
	}
}

// TestColorStandardReference compares the filter that converts between color standards with FFmpeg.
func TestColorStandardReference(t *testing.T) {
	const source = "testsrc2=d=0.2:s=162x122:r=10,format="
	for _, format := range []string{"yuv420p", "yuv422p", "yuv444p", "yuv420p10", "yuv422p10", "yuv444p10", "yuv420p12", "yuv422p12", "yuv444p12"} {
		for _, text := range []string{
			"all=bt709:iall=bt601-6-625", "all=bt2020:iall=bt709:format=yuv422p10", "all=bt709:iall=smpte170m:fast=1:format=yuv420p", "all=bt2020:iall=bt709:dither=fsb",
			"all=smpte240m:iall=bt470m:format=yuv444p12:range=pc", "all=bt470bg:iall=bt2020:fast=1:range=pc:irange=tv", "all=bt709:iall=bt2020:format=yuv420p:dither=fsb",
		} {
			filtertest.Compare(t, source+format+",colorspace="+text, avfilter.Formats{})
		}
	}
	for _, text := range []string{
		"yuv420p,colorspace=bt709:iall=bt709", "yuv420p,colorspace=all=bt709:iall=bt470m:wpadapt=vonkries:clipgamut=rgb", "yuv420p,colorspace=all=bt2020:iall=bt470m:wpadapt=identity",
		"yuv420p10,colorspace=space=ycgco:trc=srgb:primaries=smpte431:iall=bt709", "yuv444p,colorspace=all=bt709:iprimaries=bt709:itrc=linear:ispace=ycgco",
		"yuv444p,colorspace=space=gbr:trc=xvycc:primaries=film:iall=bt709:range=pc", "yuv444p,colorspace=all=bt2020:trc=gamma28:primaries=jedec-p22:ispace=bt2020ncl:iprimaries=smpte428:itrc=bt2020-12",
		"yuvj420p,colorspace=all=bt709:iall=bt601-6-525", "yuvj422p,colorspace=all=bt709:iall=bt601-6-525:range=tv:format=yuv422p", "yuv420p12,colorspace=all=bt2020:iall=bt709,showinfo",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
}

// TestVisualReference compares the filters that show sound as pictures with FFmpeg.
func TestVisualReference(t *testing.T) {
	const pair = "aevalsrc='sin(n/9)*(0.6+0.4*sin(t*9))|0.8*sin(n/7.3+t)*random(0)':d=0.5:s=44100,"
	const four = "aevalsrc='sin(n/9)*0.5|sin(n/7)*0.9|random(0)-0.5|sin(n*n/5000)':c=quad:d=0.5:s=8000,"
	const noise = "anoisesrc=d=0.5:s=1:a=0.3,"
	for _, graph := range []string{
		pair + "showwaves", pair + "showwaves=s=130x99:mode=line", pair + "showwaves=s=130x99:mode=p2p:split_channels=1",
		pair + "showwaves=s=130x98:mode=cline:draw=full", pair + "showwaves=s=64x64:mode=p2p:draw=full:scale=log", pair + "showwaves=s=64x64:mode=line:draw=full:scale=sqrt",
		pair + "showwaves=s=130x99:mode=cline:scale=cbrt:split_channels=1", pair + "showwaves=s=130x99:mode=point:scale=log:draw=full:r=30000/1001",
		pair + "showwaves=s=130x99:mode=cline:scale=log", pair + "showwaves=s=130x99:mode=cline:scale=sqrt:colors=0x80402080|white",
		pair + "showwaves=s=130x99:n=3:mode=p2p", pair + "showwaves=s=100x50:n=100:mode=line:scale=cbrt", four + "showwaves=s=640x100:mode=line:colors=red blue",
		four + "showwaves=s=100x101:mode=point:split_channels=1:scale=sqrt", four + "showwaves=s=100x101:mode=p2p,format=gray", pair + "showwaves=s=100x101:mode=line,format=gray",
		pair + "showwaves=s=100x101:mode=point:split_channels=1,format=gray", pair + "showwaves=s=100x101:mode=cline:draw=full,format=gray",
		pair + "showwavespic", pair + "showwavespic=s=99x101:split_channels=1:filter=peak:draw=full", four + "showwavespic=s=333x64:scale=log", four + "showwavespic=s=200x64:scale=sqrt:filter=peak",
		four + "showwavespic=s=200x64:scale=cbrt:colors=0x11223344,format=gray", pair + "showwavespic=split_channels=1:scale=lin",
		pair + "showvolume", pair + "showvolume=o=v:s=2:f=0.5:p=0.4", pair + "showvolume=ds=log:m=r:dm=0.2:b=5:h=33", pair + "showvolume=o=v:ds=log:dm=0.1:dmc=blue:f=0",
		four + "showvolume=f=1:p=0.7:w=80:h=9:s=3:c=0xff00ff00+CHANNEL*100+VOLUME", four + "showvolume=h=7:r=10", four + "showvolume=o=v:w=100:h=10:b=0:t=0",
		pair + "avectorscope", pair + "avectorscope=draw=aaline:zoom=0.5:mode=polar:s=200x133",
		pair + "aformat=s16,avectorscope=scale=sqrt:mirror=x:swap=0:rf=255:gf=255:bf=255", pair + "aformat=flt,avectorscope=scale=cbrt:mirror=y:rf=0:gf=0:bf=0:m=polar",
		pair + "aformat=flt,avectorscope=scale=log:mirror=xy:zoom=0:s=99x98:draw=line:rc=3:gc=5:bc=7:ac=100",
		pair + "aformat=s16p,abitscope", pair + "aformat=u8p,abitscope=s=200x100:colors=white", noise + "aformat=dblp,abitscope=s=300x200", pair + "aformat=s32p,abitscope=m=trace:s=330x8",
		four + "aformat=fltp,abitscope=m=trace:s=600x20:r=30", noise + "aformat=s64p,abitscope",
		pair + "a3dscope", four + "a3dscope=fov=60:roll=30:pitch=-20:yaw=70:xzoom=1.5:yzoom=0.7:zzoom=2:xpos=0.3:ypos=-1:zpos=2:length=3:s=300x200",
		pair + "ahistogram", pair + "ahistogram=dmode=separate:s=300x200:slide=scroll:acount=3", pair + "ahistogram=scale=sqrt:ascale=lin:acount=-1:s=301x200:rheight=0.5",
		four + "ahistogram=scale=cbrt:hmode=sign:s=300x200:dmode=separate:rheight=1", four + "ahistogram=scale=lin:hmode=sign:ascale=lin:slide=scroll:acount=0:s=300x200", pair + "ahistogram=scale=rlog:s=300x60",
		pair + "aphasemeter=s=600x100[a][v];[a]showwaves[w];[v][w]vstack",
		pair + "aphasemeter=s=99x33:mpc=yellow:rc=50:gc=30:bc=1:r=50[a][v];[a]showvolume=w=99:h=8:t=0:r=50[w];[v][w]vstack",
	} {
		filtertest.CompareNearly(t, graph, avfilter.Formats{}, 0.001)
	}
	// These graphs convert negative numbers to unsigned integers, or divide zero by zero. The C language does not define the result,
	// and FFmpeg gives a different one on ARM.
	if runtime.GOARCH == "arm64" {
		return
	}
	for _, graph := range []string{
		pair + "avectorscope=draw=line:zoom=2:mode=lissajous_xy:s=200x133", pair + "aformat=s16,avectorscope=scale=log:draw=aaline:zoom=1.7:rate=50",
		pair + "aformat=cl=mono,a3dscope=yaw=20:s=300x200",
	} {
		filtertest.Compare(t, graph, avfilter.Formats{})
	}
}

// TestFrequencyReference compares the filters that show the spectrum of sound with FFmpeg.
func TestFrequencyReference(t *testing.T) {
	const pair = "aevalsrc='sin(n/9)*(0.6+0.4*sin(t*9))|0.8*sin(n/7.3+t)*random(0)':d=0.5:s=44100,"
	const four = "aevalsrc='sin(n/9)*0.5|sin(n/7)*0.9|random(0)-0.5|sin(n*n/5000)':c=quad:d=0.5:s=8000,"
	for _, graph := range []string{
		pair + "showfreqs", pair + "showfreqs=mode=line:s=333x200:win_size=512:overlap=0.3", pair + "showfreqs=mode=dot:s=333x200:ascale=sqrt:win_func=blackman",
		pair + "showfreqs=s=500x100:ascale=cbrt:cmode=separate:fscale=log:colors=white|gray", pair + "showfreqs=s=501x100:ascale=lin:fscale=rlog:averaging=4",
		four + "showfreqs=s=501x100:mode=line:averaging=0", four + "showfreqs=s=501x100:channels=FL+FR:cmode=separate:minamp=1e-9", pair + "showfreqs=data=phase:mode=line:s=400x200:averaging=3",
		pair + "showfreqs=data=delay:mode=dot:s=400x200:win_size=256,crop=380:200:20:0", pair + "showfreqs=win_size=64:mode=line:s=777x99:fscale=log",
		pair + "showspatial", pair + "asetnsamples=5000,showspatial=s=300x200:win_size=1500:r=10:win_func=kaiser", pair + "volume=0,showspatial=s=99x99",
	} {
		filtertest.Compare(t, graph, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestSpectrogramReference compares the filters that show the spectrum of sound over the time with FFmpeg.
func TestSpectrogramReference(t *testing.T) {
	const pair = "aevalsrc='sin(n/9)*(0.6+0.4*sin(t*9))|0.8*sin(n/7.3+t)*random(0)':d=0.9:s=44100,"
	const four = "aevalsrc='sin(n/9)*0.5|sin(n/7)*0.9|random(0)-0.5|sin(n*n/5000)':c=quad:d=1.1:s=8000,"
	graphs := []string{
		pair + "showspectrum", pair + "showspectrum=s=200x128:slide=scroll:legend=1", pair + "showspectrum=s=30x128:slide=fullframe:legend=1:mode=separate",
		pair + "showspectrum=s=128x100:slide=scroll:legend=1:orientation=horizontal:mode=separate", pair + "showspectrum=s=128x200:slide=rscroll:orientation=horizontal:scale=log",
		pair + "showspectrum=s=200x128:slide=rscroll:overlap=0.7", pair + "showspectrum=s=50x128:slide=lreplace:overlap=1:win_func=blackman",
		pair + "showspectrum=s=256x30:slide=lreplace:orientation=horizontal:fps=10", pair + "showspectrum=s=256x30:slide=fullframe:orientation=horizontal:legend=1",
		pair + "showspectrum=s=100x128:data=phase:scale=lin", pair + "showspectrum=s=100x128:data=uphase:scale=cbrt", pair + "showspectrum=s=100x128:data=uphase:scale=4thrt:mode=separate:slide=scroll",
		pair + "showspectrum=s=100x128:start=1000:stop=9000:legend=1", four + "showspectrum=s=128x100:start=100:stop=9000:orientation=horizontal:fscale=log:legend=1:slide=fullframe",
		pair + "showspectrum=s=100x256:fscale=log:scale=5thrt:saturation=-2:rotation=0.3,format=yuva444p", pair + "showspectrum=s=100x128:gain=5:opacity=0.3:limit=-10:drange=70:scale=log:legend=1,format=yuva444p",
		pair + "showspectrum=s=100x128:legend=1,format=rgb24",
		pair + "showspectrumpic=s=500x256", pair + "showspectrumpic=s=500x256:mode=separate:color=channel:scale=sqrt", four + "showspectrumpic=s=512x130:mode=separate:orientation=horizontal:start=50:stop=3000",
		four + "showspectrumpic=s=333x64:legend=0:fscale=log:gain=3", four + "showspectrumpic=s=10x32:orientation=horizontal:scale=lin:color=channel",
	}
	for _, color := range []string{"rainbow", "moreland", "nebulae", "fire", "fiery", "fruit", "cool", "magma", "green", "viridis", "plasma", "cividis", "terrain"} {
		graphs = append(graphs, pair+"showspectrumpic=s=100x64:rotation=-0.1:color="+color)
	}
	for _, graph := range graphs {
		filtertest.Compare(t, graph, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestWaveletReference compares the filter showcwt with FFmpeg.
func TestWaveletReference(t *testing.T) {
	const pair = "aevalsrc='sin(n/9)*(0.6+0.4*sin(t*9))|0.8*sin(n/7.3+t)*random(0)':d=0.9:s=44100,"
	const four = "aevalsrc='sin(n/9)*0.5|sin(n/7)*0.9|random(0)-0.5|sin(n*n/5000)':c=quad:d=1.1:s=8000,"
	graphs := []string{
		pair + "showcwt", pair + "showcwt=s=100x64:slide=scroll:mode=phase:bar=0.2", pair + "showcwt=s=100x64:slide=scroll:mode=magphase:bar=0.3:direction=rl",
		pair + "showcwt=s=64x100:slide=scroll:mode=channel:bar=0.2:direction=ud:rotation=0.2", pair + "showcwt=s=64x100:slide=scroll:mode=stereo:bar=0.3:direction=du:rotation=-0.3",
		pair + "showcwt=s=30x64:slide=frame:mode=stereo", four + "showcwt=s=30x64:slide=frame:direction=rl:mode=channel", four + "showcwt=s=64x30:slide=frame:direction=ud:bar=0.1", four + "showcwt=s=64x30:slide=frame:direction=du:pps=100",
		pair + "showcwt=s=20x64:direction=rl:pps=300:rate=auto", four + "showcwt=s=64x64:bar=1:mode=magphase", four + "showcwt=s=64x64:deviation=10:pps=200:rate=100:logb=0.01,format=yuva444p",
		pair + "aformat=cl=mono,showcwt=s=64x64:mode=stereo:min=100:max=5000:imin=0.1:imax=0.7",
	}
	for _, scale := range []string{"log", "bark", "mel", "erbs", "sqrt", "cbrt", "qdrt", "fm"} {
		graphs = append(graphs, pair+"showcwt=s=100x64:min=200:scale="+scale)
	}
	for _, scale := range []string{"linear", "sqrt", "cbrt", "qdrt"} {
		graphs = append(graphs, pair+"showcwt=s=100x64:imax=0.8:iscale="+scale)
	}
	for _, graph := range graphs {
		filtertest.Compare(t, graph, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestConstantQReference compares the filter showcqt with FFmpeg.
func TestConstantQReference(t *testing.T) {
	const pair = "aevalsrc='sin(n/9)*(0.6+0.4*sin(t*9))|0.8*sin(n/7.3+t)*random(0)':d=0.5:s=44100,"
	for _, graph := range []string{
		pair + "showcqt", pair + "showcqt=s=960x540:count=3:fps=30,format=rgb24", pair + "showcqt=s=320x180:sono_g=1:bar_g=2:bar_t=0.5,format=yuv422p",
		pair + "showcqt=s=480x270:sono_g=4:bar_g=5:bar_t=0,format=yuv444p", pair + "showcqt=s=640x400:csp=bt709:bar_h=100:axis_h=40:attack=0.05:tc=0.3",
		pair + "showcqt=s=640x400:sono_h=0:fcount=1:sono_v=9*b_weighting(f):bar_v=a_weighting(f)*4+sono_v,format=rgb24", pair + "showcqt=fullhd=0:axis=0:csp=bt2020ncl:cscheme=0.1|0.2|0.3|0.4|0.5|1",
		pair + "showcqt=s=640x400:basefreq=100:endfreq=5000:axis_h=20:count=1:fps=17:tlength=0.05+10/f", pair + "showcqt=s=320x200:bar_h=0:csp=fcc:fontcolor=r(1)+g(midi(f)/128):axis_h=32",
		pair + "aformat=r=8000,showcqt=s=320x200:csp=smpte240m:sono_h=100:tlength=0.2:gamma=7",
	} {
		filtertest.Compare(t, graph, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestPhaseReference compares the messages of the filter aphasemeter with FFmpeg.
func TestPhaseReference(t *testing.T) {
	const sound = "aevalsrc='sin(n/9)|if(lt(mod(t,3),1),sin(n/9),if(lt(mod(t,3),2),-sin(n/9),random(0)))':d=5.5:s=8000,"
	for _, options := range []string{"", ":d=0.3", ":t=0.9:a=91:d=0.01"} {
		filtertest.CompareMessages(t, sound+"aphasemeter=video=0:phasing=1"+options+",ametadata=print", nil)
	}
}

// TestFeedbackReference compares the filter feedback with FFmpeg.
func TestFeedbackReference(t *testing.T) {
	for _, options := range []string{
		"x=20:y=10:w=80:h=60[a][b];[b]negate[c]", "x=21:y=11:w=81:h=61[a][b];[b]hflip,edgedetect,format=yuv420p[c]",
		"x=250:y=200[a][b];[b]gblur=2[c]", "w=900:h=20:x=9[a][b];[b]drawbox=t=4[c]",
	} {
		for _, format := range []string{"yuv420p", "yuva444p", "gbrp"} {
			if format != "yuv420p" && strings.Contains(options, "edgedetect") {
				continue
			}
			filtertest.Compare(t, "testsrc2=d=0.4:s=160x120,format="+format+"[in];[in][c]feedback="+options+";[a]null", avfilter.Formats{})
		}
	}
}

// TestAlphaModeReference compares the conversion between the alpha modes with FFmpeg.
func TestAlphaModeReference(t *testing.T) {
	const source = "testsrc2=d=0.2:s=160x120,format=yuva444p,colorchannelmixer=aa=0.6,"
	for _, filters := range []string{
		"setparams=alpha_mode=straight,premultiply_dynamic,format=alpha_modes=premultiplied",
		"setparams=alpha_mode=premultiplied,premultiply_dynamic,format=alpha_modes=straight",
		"format=gbrap10,setparams=alpha_mode=premultiplied,premultiply_dynamic=planes=3,format=alpha_modes=straight",
		"setparams=alpha_mode=straight,format=alpha_modes=premultiplied", "premultiply_dynamic",
	} {
		filtertest.Compare(t, source+filters, avfilter.Formats{})
	}
}

// TestCurveDiagramReference compares the filters drawgraph and adrawgraph with FFmpeg.
func TestCurveDiagramReference(t *testing.T) {
	const pictures = "testsrc2=d=3:s=160x120,signalstats,drawgraph=m1=lavfi.signalstats.YAVG:m2=lavfi.signalstats.UAVG:max=255:min=0:" +
		"m3=lavfi.signalstats.HUEMED:s=50x100"
	const sound = "aevalsrc='sin(n/9)*mod(t*3,1)|sin(n/7)*random(0)':d=3,asetnsamples=1000,astats=metadata=1:reset=1," +
		"adrawgraph=m1=lavfi.astats.1.RMS_level:m2=lavfi.astats.2.RMS_level:min=-50:max=0:s=64x100:fg1='if(gt(VAL,-20),0xff00ffff,0xffff0000)'"
	for _, mode := range []string{"bar", "dot", "line"} {
		for _, slide := range []string{"frame", "replace", "scroll", "rscroll", "picture"} {
			for _, graph := range []string{pictures, sound} {
				// FFmpeg continues to draw in the pictures that it sent. The filter hflip copies them before that.
				filtertest.Compare(t, graph+":mode="+mode+":slide="+slide+",hflip", avfilter.Formats{})
			}
		}
	}
	filtertest.Compare(t, pictures+":m1=x:m4=lavfi.signalstats.YMIN:s=90x100:r=10:bg=red@0.4,format=rgba,hflip", avfilter.Formats{})
}

// TestGraphMonitorReference compares the filters graphmonitor and agraphmonitor with FFmpeg. It ignores the rows for the end of the
// graph, because the two programs have different filters there. It also ignores the first picture, because FFmpeg calculates
// the differences to the last time from memory without a value.
func TestGraphMonitorReference(t *testing.T) {
	const pictures, sound = "testsrc2=d=0.5:s=160x120,", "sine=d=0.5,"
	for _, test := range []struct {
		graph  string
		height int // The height of the rows for the filters before the monitor.
	}{
		{pictures + "graphmonitor", 26},
		{pictures + "split[a][b];[a]negate,setpts=PTS+0.1/TB[c];[c][b]overlay=enable='gt(t,0.2)',graphmonitor=f=all:s=1900x400", 194},
		{pictures + "tpad=start=3,split[a][b];[b]trim=end=0.1[c];[a][c]vstack=shortest=0,graphmonitor=m=compact:o=0.5", 60},
		{pictures + "fps=50,graphmonitor=f=all:m=nozero+nodisabled:s=1900x400:r=10", 62},
		{pictures + "tpad=stop=5,graphmonitor=f=eof+queue:m=noeof", 26}, {sound + "volume=0.5,agraphmonitor=f=all:s=1600x300", 62},
		{sound + "aformat=s16p:r=8000,agraphmonitor=f=sample_count_in+frame_count_in+rate+size+format+timebase:r=12", 62},
	} {
		filtertest.Compare(t, fmt.Sprintf("%s,crop=iw:%d:0:0,select='gt(n,0)'", test.graph, test.height), avfilter.Formats{})
	}
}

// TestLogoReference compares the filters that read a picture from a file with FFmpeg. FFmpeg reads only picture files. The port
// reads the same data from a Matroska file.
func TestLogoReference(t *testing.T) {
	directory := t.TempDir()
	for _, size := range []string{"160x120", "161x121"} {
		name := filepath.Join(directory, "mask"+size)
		reftest.FFmpeg(t, "-f", "lavfi", "-i", "color=s="+size+",format=gray,geq='255*(lt(hypot(X-60,Y-50),25)+between(X,100,170)*between(Y,5,16)+gt(X+Y,265))'",
			"-frames:v", "1", name+".png")
		reftest.FFmpeg(t, "-i", name+".png", "-c", "copy", name+".mkv")
		for _, filter := range []string{"testsrc=d=0.2:s=" + size + ",format=yuv420p,removelogo=", "sine=d=0.2,showcqt=s=320x180:axisfile="} {
			want := filtertest.Reference(t, filter+name+".png", "-cpuflags", "0")
			if got := filtertest.Run(t, filter+name+".mkv", avfilter.Formats{}); got != want || got == "" {
				t.Errorf("%s%s: got\n%swant\n%s", filter, size, got, want)
			}
		}
	}
}

// TestChromaticityScopeReference compares the filter ciescope with FFmpeg.
//
// It does not compare the format xyz12, because FFmpeg reads the option gamma incorrectly and then shows no colors.
func TestChromaticityScopeReference(t *testing.T) {
	for i, options := range []string{
		"i=0.01", "system=ntsc:cie=ucs:i=0.1:gamuts=ntsc+rec2020+dcip3", "system=ebu:cie=luv:i=1:showwhite=1:gamuts=0xfff", "system=smpte:s=300:contrast=0.3",
		"system=240m:corrgamma=0:cie=luv", "system=apple:fill=0:i=0.02", "system=widergb:s=700:showwhite=1", "system=cie1931:cie=ucs:showwhite=1:s=256",
		"system=uhdtv:cie=ucs", "system=dcip3:gamma=1.5:cie=luv",
	} {
		for _, format := range []string{"rgb24", "rgba", "rgb48", "rgba64"} {
			if i > 1 && i%3+4 != len(format) {
				continue
			}
			filtertest.Compare(t, "testsrc=d=0.08:r=25:s=160x120,format=gbrp,noise=alls=20,format="+format+",ciescope="+options, avfilter.Formats{})
		}
	}
}

// TestSphereSimilarityReference compares the filter ssim360 with FFmpeg for all projections, for pictures of different sizes
// and for weights of the directions.
func TestSphereSimilarityReference(t *testing.T) {
	first := regexp.MustCompile(`(?s)^.*?Stream mapping`)
	const (
		source = "testsrc2=d=0.12:s=320x192,format="
		pair   = ",split[a][b];[b]noise=alls=30,gblur=0.7,format="
	)
	for _, format := range []string{"gray", "yuv420p", "yuvj444p", "yuv411p", "gbrp", "yuv422p10", "gbrp12", "yuv420p16"} {
		for _, options := range []string{"", "=use_tape=1"} {
			if format == "yuv420p16" && options != "" {
				continue // FFmpeg has an overflow of the sums.
			}
			filtertest.CompareMessagesNearly(t, source+format+pair+format+"[b];[a][b]ssim360"+options+",metadata=print", first, 0.05)
		}
	}
	for _, options := range []string{
		"ref_projection=c3x2", "ref_projection=c2x3:ref_pad=0.02", "ref_projection=barrel", "ref_projection=barrelsplit:ref_pad=0.01:use_tape=1",
		"ref_stereo=tb", "ref_projection=c3x2:use_tape=1", "ref_stereo=tb:ref_projection=barrel:compute_chroma=0",
		"ref_projection=c3x2:main_projection=e", "ref_projection=barrel:main_projection=c2x3:main_pad=0.1:ref_stereo=lr",
		"use_tape=1:ref_stereo=tb:main_stereo=lr", "use_tape=1:frame_skip_ratio=1", "main_projection=barrelsplit:main_stereo=tb",
		"use_tape=1:default_heatmap_width=4:default_heatmap_height=2:heatmap_str='title\n0,1,2,3,4,0,0,1,1\n1,.5,.1,1\n2,1,1,1,1,1,1,1,1\n'",
	} {
		filtertest.CompareMessagesNearly(t, source+"yuv420p"+pair+"yuv420p[b];[a][b]ssim360="+options+",metadata=print", first, 0.05)
	}
	filtertest.CompareMessagesNearly(t, source+"yuv420p[a];testsrc2=d=0.12:s=200x100,format=yuv420p[b];[a][b]ssim360,metadata=print", first, 0.05)
}

// TestSphereConverterReference compares the filter v360 with FFmpeg.
func TestSphereConverterReference(t *testing.T) {
	const source = "testsrc2=d=0.04:s=212x132,noise=alls=30,format="
	compare := func(format, options string, arguments ...string) {
		t.Helper()
		filtertest.CompareNearly(t, source+format+",v360="+options, avfilter.Formats{}, 0.04, arguments...)
	}
	for _, name := range []string{
		"e", "c3x2", "c6x1", "eac", "flat", "dfisheye", "barrel", "c1x6", "sg", "mercator", "ball", "hammer", "sinusoidal", "fisheye", "pannini",
		"cylindrical", "tetrahedron", "barrelsplit", "tsp", "he", "equisolid", "og", "octahedron", "cylindricalea",
	} {
		compare("yuv420p", "e:"+name+":yaw=20:pitch=30:roll=5")
		compare("yuv420p", name+":e:yaw=20:pitch=30:interp=cubic")
	}
	compare("yuv420p", "e:perspective:v_fov=100")
	for _, name := range []string{"near", "lagrange9", "lanczos", "spline16", "gauss", "mitchell"} {
		compare("yuv420p", "e:flat:h_fov=100:v_fov=60:w=300:h=200:pitch=70:interp="+name)
	}
	for _, options := range []string{
		"in_stereo=sbs", "in_stereo=tb:out_stereo=sbs", "out_stereo=tb", "h_flip=1:v_flip=1", "d_flip=1", "ih_flip=1", "iv_flip=1:in_trans=1",
		"out_trans=1:in_trans=1", "h_offset=.3:v_offset=-.5:yaw=40", "rorder=ryp:yaw=40:pitch=20:roll=70", "d_fov=100", "w=100:h=60",
	} {
		compare("yuv420p", "e:flat:"+options)
		compare("yuv420p", "c3x2:c3x2:"+options)
	}
	for _, options := range []string{
		"e:c3x2:out_pad=.05:out_forder=fblrud:out_frot=012301", "e:barrel:fout_pad=5", "c6x1:e:in_pad=.05:in_forder=fblrud:in_frot=012301", "eac:e:fin_pad=5",
		"fisheye:e:id_fov=130", "sg:e:ih_fov=200:iv_fov=120", "e:og:d_fov=150", "e:flat:h_fov=80:v_fov=50:w=300", "e:flat:h_fov=80:v_fov=50:h=200",
	} {
		compare("yuv420p", options)
	}
	for _, format := range []string{"gray", "yuv422p", "yuv440p", "gbrp", "yuva444p", "gbrap", "yuv420p10", "yuva444p10", "gbrap12"} {
		compare(format, "e:flat:h_fov=120")
	}
	for _, format := range []string{"yuva420p", "yuva444p", "gbrap", "yuva444p10"} {
		compare(format, "fisheye:e:cubic:alpha_mask=1")
	}
	// The assembly code of FFmpeg does not limit the values that become larger than 16 bits.
	compare("yuv444p16", "fisheye:e", "-cpuflags", "0")
}

// TestGainMapReference compares the filter gainmap with FFmpeg. The filter showinfo shows the parameters of the map.
func TestGainMapReference(t *testing.T) {
	compare := func(primaries, transfer, otherPrimaries, otherTransfer, options string) {
		t.Helper()
		const source, colors = "testsrc2=d=0.08:s=64x48,", "format=gbrpf32,setparams=range=full:color_primaries="
		graph := source + colors + primaries + ":color_trc=" + transfer + "[a];" + source + "noise=alls=20," + colors + otherPrimaries +
			":color_trc=" + otherTransfer + "[b];[a][b]gainmap=" + options
		filtertest.Compare(t, graph, avfilter.Formats{}, "-filter_threads", "1", "-filter_complex_threads", "1")
		filtertest.CompareMessages(t, graph+",showinfo", nil)
	}
	for _, options := range []string{
		"", "luma", "maxrgb", "luma:alternate", "rgb:alternate", "rgb:base:0:1", "min=1/3:gamma=1.5", "maxrgb:gamma=1:max=3",
		"base_nits=100:alt_nits=300:base_offset=1/100", "base_nits=20000/3:alt_nits=100",
	} {
		compare("bt709", "bt709", "bt2020", "arib-std-b67", options)
	}
	for _, transfer := range []string{"bt470m", "bt470bg", "linear", "smpte428", "iec61966-2-1", "smpte2084", "arib-std-b67"} {
		compare("smpte432", transfer, "bt470m", "smpte2084", "")
	}
}

// TestBlockDenoiserReference compares the filter bm3d with FFmpeg.
func TestBlockDenoiserReference(t *testing.T) {
	const source = "testsrc2=d=0.08:s=96x66,noise=alls=30,format="
	for _, options := range []string{
		"", "sigma=10:block=8:bstep=3", "sigma=10:block=12", "sigma=10:block=20:group=4:bstep=30", "sigma=5:range=3:mstep=5:group=4",
	} {
		filtertest.Compare(t, source+"yuv420p,bm3d="+options, avfilter.Formats{})
	}
	for _, format := range []string{"gray", "yuva422p10", "gbrap12", "yuv444p16"} {
		filtertest.Compare(t, source+format+",bm3d=sigma=20:group=4", avfilter.Formats{}, "-cpuflags", "0")
	}
	// The other options use transforms with the same memory for the input and the output. The assembly code of FFmpeg calculates such
	// transforms correctly, but its C code does not.
	if !reftest.UsesAssembly() {
		return
	}
	for _, options := range []string{"sigma=10:group=8:range=20:mstep=3", "sigma=10:group=16:thmse=5000:hdthr=1:planes=5"} {
		filtertest.Compare(t, source+"yuv420p,bm3d="+options, avfilter.Formats{})
	}
	for _, format := range []string{"gray", "yuvj444p", "gbrp"} {
		filtertest.Compare(t, source+format+",split[a][b];[b]bm3d=sigma=10[c];[a][c]bm3d=sigma=20:estim=final:ref=1:group=4:enable='gte(n,1)'", avfilter.Formats{})
	}
}
