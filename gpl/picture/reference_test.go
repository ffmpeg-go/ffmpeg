// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package picture_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/avsuite-go/ffmpeg/avcodec/png"
	_ "github.com/avsuite-go/ffmpeg/avcodec/rawvideo"
	"github.com/avsuite-go/ffmpeg/avfilter"
	_ "github.com/avsuite-go/ffmpeg/avfilter/flow"
	_ "github.com/avsuite-go/ffmpeg/avfilter/picture"
	_ "github.com/avsuite-go/ffmpeg/avfilter/source"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	_ "github.com/avsuite-go/ffmpeg/gpl/picture"
	"github.com/avsuite-go/ffmpeg/internal/filtertest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// source is the start of most graphs in the tests. A pixel format must follow it.
const source = "testsrc2=d=0.3:s=161x121:r=10,format="

// TestColorReference compares the filters that change the colors.
func TestColorReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,eq=contrast=1.7:brightness=0.1", "yuv444p,eq=-3:-0.2:2.5", "yuva422p,eq=gamma=2:gamma_weight=0.4", "gray,eq=9:0.3",
		"yuv410p,eq=saturation=1.4:gamma_r=0.6:gamma_g=1.9:gamma_b=3", "yuv411p,eq=eval=frame:contrast=n/2+r/10:brightness=t:gamma=1+t",
		"yuva420p,eq=0/0:gamma=0/0", "yuv420p,eq",
		"yuv420p,colormatrix=bt709:bt601", "yuv444p,colormatrix=fcc:bt2020", "yuv422p,colormatrix=smpte240m:bt709",
		"yuv422p,format=uyvy422,colormatrix=bt470bg:fcc", "yuv444p,setparams=colorspace=bt2020c,colormatrix=dst=smpte240m",
		"yuv420p,delogo=20:30:40:50", "yuv422p,delogo=x=21+n:y=1+10*t:w=33:h=17:show=1", "yuv410p,setsar=16/11,delogo=90:71:69:48",
		"yuva420p,delogo=n*10+1:n*60+1:70:47:enable=gt(n\\,0)", "gray,delogo=1:1:5:7",
		"rgb24,histeq", "bgra,histeq=0.7:0.5:weak", "argb,colorkey=red,histeq=1:1:strong", "abgr,histeq=0.1:0.255:strong", "bgr24,histeq=0.255:0.255:weak",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
}

// TestShapeReference compares the filters that move or enlarge the picture.
func TestShapeReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,perspective", "yuv444p,perspective=20:-10:W-30:7:-25:H-9:W:H+40", "yuva422p,perspective=20:-10:W-30:7:-25:H-9:W:H+40:cubic",
		"yuv410p,perspective=x0=30:y0=20:y3=H*0.7:sense=destination:eval=frame:x1=W-in*9-on", "gbrap,perspective=9:8:W/2:3:5:H:W-20:H-5:1:1",
		"gray,perspective=0:0:0:0:0:0:0:0", "yuv440p,perspective=W:H:0:H:W:0:0:0:cubic:enable=gt(n\\,0)",
		"rgba,super2xsai", "bgr24,super2xsai", "rgb565,super2xsai", "bgr565be,super2xsai", "rgb555be,super2xsai", "bgr555,super2xsai",
		"argb,crop=3:2,super2xsai",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestBlurReference compares the filters that make a picture smooth.
func TestBlurReference(t *testing.T) {
	for _, text := range []string{
		"yuv420p,boxblur", "yuv422p,boxblur=20:1:cr=5:cp=3", "yuva444p,boxblur=3:4:ar=min(w\\,h)/4:ap=1", "gbrp10,boxblur=59:1",
		"yuv444p16,boxblur=9:5", "yuv440p,boxblur=lr=vsub:lp=3:cr=hsub+cw/20:cp=0", "gray16,boxblur=0", "gray,boxblur=2:7",
		"yuv420p,hqdn3d", "yuv422p,hqdn3d=1:20:3:9", "yuv444p9,hqdn3d", "yuv440p10,hqdn3d=30", "yuv420p12,hqdn3d=chroma_tmp=4",
		"yuv444p14,hqdn3d=300", "yuv422p16,hqdn3d=8", "yuv410p,noise=alls=30:allf=t,hqdn3d=enable=gt(n\\,1)",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{})
	}
}

// TestMessageReference compares the messages of the filters that measure the video.
func TestMessageReference(t *testing.T) {
	const bordered = "testsrc2=d=1:s=161x121:r=10,pad=211:175:23:31,format="
	for _, text := range []string{
		"yuv420p,cropdetect", "yuv444p,cropdetect=round=1:skip=0", "yuv422p10,cropdetect=0.2:7:reset=3", "gray,cropdetect=100:2:0:max_outliers=20",
		"rgb24,cropdetect=skip=8", "bgra,cropdetect=round=4", "nv12,cropdetect=limit=1", "yuv420p16,cropdetect=limit=20000",
	} {
		filtertest.CompareMessages(t, bordered+text, nil)
	}
	filtertest.CompareMessages(t, "color=black:d=1:s=100x100:r=10,cropdetect", nil)
	for _, text := range []string{"yuv420p,blackframe=20", "nv12,blackframe=1:80", "gray,setpts=2*PTS,blackframe=0"} {
		filtertest.CompareMessages(t, bordered+text, nil)
	}
}

// TestFieldReference compares the filters for interlaced video. The width and the height must be even for some of them.
func TestFieldReference(t *testing.T) {
	const fields = "testsrc2=d=0.6:s=162x124:r=20,format="
	const telecine = ",telecine=pattern=23,"
	const interlaced = fields + "yuv420p" + telecine
	const packed = fields + "yuv420p,scale=flags=accurate_rnd+bitexact,format=yuyv422" + telecine
	for _, text := range []string{
		interlaced + "phase", interlaced + "phase=p", interlaced + "phase=t", interlaced + "phase=b", interlaced + "phase=T", interlaced + "phase=B",
		interlaced + "phase=u", interlaced + "phase=U", interlaced + "setfield=tff,phase=a:enable=mod(n\\,3)", interlaced + "setfield=bff,phase=A",
		interlaced + "format=yuv422p10,phase=U", fields + "gbrp" + telecine + "phase=U",
		interlaced + "kerndeint", interlaced + "kerndeint=order=1:sharp=1", interlaced + "kerndeint=0:twoway=1", interlaced + "kerndeint=5:sharp=1:twoway=1",
		interlaced + "kerndeint=20:map=1", packed + "kerndeint=20", packed + "kerndeint=20:map=1:order=1",
		fields + "bgr0" + telecine + "kerndeint", fields + "argb" + telecine + "kerndeint=map=1",
		interlaced + "setfield=tff,repeatfields", interlaced + "setfield=bff,repeatfields,setpts=N",
		fields + "yuv420p,tinterlace", fields + "yuva422p,tinterlace=drop_even", fields + "yuv420p10,tinterlace=drop_odd", fields + "yuv440p,tinterlace=pad",
		fields + "yuvj420p,tinterlace=pad", fields + "yuva444p10,tinterlace=pad",
		fields + "yuv420p,tinterlace=interleave_top", fields + "yuv444p,tinterlace=interleave_bottom:flags=vlpf", fields + "yuv422p12,tinterlace=4:vlpf",
		fields + "yuva420p,tinterlace=interleave_top:cvlpf", fields + "yuv420p10,tinterlace=interleave_top:cvlpf+exact_tb",
		fields + "yuv411p,setfield=tff,tinterlace=interlacex2", fields + "yuv410p,setfield=bff,tinterlace=interlacex2", fields + "gray,tinterlace=mergex2",
		fields + "yuv420p,setfield=tff,tinterlace=interleave_top:bypass_il", fields + "yuv420p,settb=1/50,interlace", fields + "yuv444p,interlace=bff:off",
		fields + "yuv422p,fps=50,interlace=lowpass=complex",
	} {
		filtertest.Compare(t, text, avfilter.Formats{})
	}
}

// TestDuplicateReference compares the filter that removes frames.
func TestDuplicateReference(t *testing.T) {
	const repeated = "testsrc2=d=2:s=320x240:r=5,format="
	for _, text := range []string{
		"yuv420p,mpdecimate", "yuv444p,mpdecimate=max=1", "gbrp,mpdecimate=max=-3", "yuva422p,mpdecimate=keep=1", "yuv410p,mpdecimate=mode=1",
		"yuv420p,mpdecimate=mode=1:min=2", "yuv422p,noise=alls=9:allf=t,mpdecimate=hi=400:lo=200:frac=0.1", "yuv420p,noise=alls=9:allf=t,mpdecimate=hi=300",
	} {
		filtertest.Compare(t, repeated+strings.Replace(text, ",", ",fps=15,", 1), avfilter.Formats{})
	}
}

// TestStereoReference compares all combinations of the formats for stereoscopic video.
func TestStereoReference(t *testing.T) {
	const small, tall = "testsrc2=d=0.5:s=164x120:r=10,format=", "testsrc2=d=0.2:s=48x720:r=10,format="
	const options = ",stereo3d="
	formats := []string{"yuv420p", "rgb24", "yuva444p10", "bgra", "gbrp12", "bgr48be"}
	outputs := strings.Fields("ml mr irl irr sbsl sbsr sbs2l sbs2r abl abr ab2l ab2r al ar chl chr icl icr")
	colors := strings.Fields("arcg arch arcc arcd agmg agmh agmc agmd aybg aybh aybc aybd arbg argg")
	for i, in := range strings.Fields("irl irr sbsl sbsr sbs2l sbs2r abl abr ab2l ab2r al ar icl icr") {
		for j, out := range outputs {
			filtertest.Compare(t, small+formats[(i+j)%len(formats)]+options+in+":"+out, avfilter.Formats{}, "-cpuflags", "0")
		}
		for j, out := range colors {
			filtertest.Compare(t, small+[]string{"rgb24", "bgr24"}[(i+j)%2]+options+in+":"+out, avfilter.Formats{}, "-cpuflags", "0")
		}
	}
	for _, text := range []string{
		"yuv420p,stereo3d=sbsl:hdmi", "yuv420p,stereo3d=sbsr:hdmi", "rgb24,stereo3d=al:hdmi", "yuv420p,stereo3d=icr:hdmi",
		"yuv422p,scale=48:1440,stereo3d=abl:hdmi", "yuv422p,scale=48:1440,stereo3d=irr:hdmi",
	} {
		filtertest.Compare(t, tall+strings.Replace(text, "scale=48:1440", "pad=48:1440", 1), avfilter.Formats{})
	}
}

// TestAdaptiveReference compares the filters that blur only some areas of the picture.
func TestAdaptiveReference(t *testing.T) {
	const noise = ",noise=alls=9:allf=t,"
	for _, text := range []string{
		"yuv420p,smartblur", "yuva422p" + noise + "smartblur=2.5:-0.7:4", "yuv410p,smartblur=lr=5:ls=1:lt=-9:cr=0.4:cs=0.3:ct=12",
		"yuva444p" + noise + "smartblur=3:0.5:-20:ar=0.1:as=-1:at=30", "gray,smartblur=0.1:1", "yuv440p" + noise + "smartblur=5:-1:-3",
		"yuv420p,sab", "yuv410p" + noise + "sab=4:2:100", "yuv444p" + noise + "sab=2.2:0.1:3.3:cr=0.5:cpfr=1.7:cs=0.1", "yuv411p,sab=0.1:2:40",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestWaveletReference compares the filters that remove noise with wavelets.
func TestWaveletReference(t *testing.T) {
	const noise = ",noise=alls=9:allf=t,"
	for _, text := range []string{
		"yuv420p,owdenoise", "yuva422p" + noise + "owdenoise=9:4:7", "yuv410p" + noise + "owdenoise=ls=0:cs=30", "yuv444p10" + noise + "owdenoise=ls=20:cs=0",
		"yuv440p12,owdenoise=16:1000:300",
		"yuv420p,vaguedenoiser", "yuva422p" + noise + "vaguedenoiser=9:hard:3:50", "gbrp" + noise + "vaguedenoiser=20:soft:planes=5",
		"yuv444p10" + noise + "vaguedenoiser=4:type=bayes", "gray" + noise + "vaguedenoiser=30:soft:2:30:type=bayes", "yuv410p,vaguedenoiser=planes=1",
		"yuv440p12,vaguedenoiser=method=hard:type=bayes:threshold=1:nsteps=32", "yuv420p,crop=9:11,vaguedenoiser=planes=9:nsteps=1:type=1",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestPullupReference compares the filter that finds the initial frames in telecined video. The vector code of FFmpeg has
// different results for this filter.
func TestPullupReference(t *testing.T) {
	const long = "testsrc2=d=1.6:s=162x124:r=20,format="
	for _, text := range []string{
		long + "yuv420p,telecine=pattern=23,pullup", long + "yuv422p,telecine=pattern=2332:first_field=bottom,setfield=bff,pullup=sb=1", long + "gray,telecine=pattern=23,pullup=0:0:1:1:-1",
		long + "yuv444p,telecine=pattern=222222222223,noise=alls=5:allf=t,pullup=mp=u", long + "yuv410p,pullup=jl=2:jt=9:mp=0",
		long + "yuvj420p,setfield=tff,telecine=pattern=32,setfield=bff,pullup", long + "yuv440p,fps=40,interlace,pullup=sb=-1",
	} {
		filtertest.Compare(t, text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestPostProcessReference compares the filters that remove the noise of a video codec. The filter qp supplies the quantizers.
func TestPostProcessReference(t *testing.T) {
	const noise = ",noise=alls=9:allf=t,"
	const blocks = noise + "qp=9+mod(x*3+y*5\\,40),"
	for _, text := range []string{
		"yuv420p" + blocks + "spp", "yuv422p" + blocks + "spp=6:mode=soft", "yuv410p" + noise + "spp=1:20", "yuv440p" + noise + "spp=2:63:soft",
		"yuv444p10" + blocks + "spp=4", "yuv420p9" + noise + "spp=5:12:soft", "gbrp10" + noise + "spp=3:33", "gray" + noise + "spp=0:33", "yuv420p,spp",
		"yuv420p" + blocks + "pp7", "yuv411p" + noise + "pp7=7:hard", "gbrp" + blocks + "pp7=mode=soft", "gray" + noise + "pp7=64", "yuv420p,crop=17:9,qp=20,pp7",
		"yuv420p,pad=354:290:20:30" + blocks + "fspp", "yuv444p,pad=352:270" + noise + "fspp=5:30:12",
	} {
		filtertest.Compare(t, source+text, avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestCodecTesterReference compares all patterns of the filter mptestsrc.
func TestCodecTesterReference(t *testing.T) {
	filtertest.Compare(t, "mptestsrc=m=3,trim=end_frame=35", avfilter.Formats{})
	filtertest.Compare(t, "mptestsrc=r=10:d=0.95:t=ring1:m=300", avfilter.Formats{})
	for _, name := range []string{"dc_luma", "freq_chroma", "amp_luma", "cbp", "mv", "ring2"} {
		filtertest.Compare(t, "mptestsrc=t="+name+",trim=end_frame=33", avfilter.Formats{})
	}
}

// writeNeuralWeights writes a file with pseudorandom weights for the filter nnedi, and returns its name.
func writeNeuralWeights(t *testing.T) string {
	const size = 13574928
	random := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, 0, size)
	for len(data) < size {
		data = binary.LittleEndian.AppendUint32(data, math.Float32bits(float32(random.NormFloat64()*0.2)))
	}
	name := filepath.Join(t.TempDir(), "weights")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// TestNeuralDeinterlacerReference compares the filter nnedi. The weights are not the usual ones, which FFmpeg does not contain.
func TestNeuralDeinterlacerReference(t *testing.T) {
	weights := writeNeuralWeights(t)
	for _, options := range []string{
		"yuv420p,nnedi=W", "gray10,nnedi=W:field=bf:pscrn=none:nsize=s8x4:nns=n16", "yuv444p,nnedi=W:field=tf:nsize=s8x6:planes=5",
		"yuv420p,setfield=bff,nnedi=W:field=af:pscrn=new2:qual=slow:nns=n64:nsize=s16x4", "yuv410p,nnedi=W:pscrn=new3:etype=s:nns=n256:nsize=s48x6:field=b",
		"yuv420p16,setfield=tff,nnedi=W:nsize=s16x6:nns=n128:qual=slow:deint=interlaced", "gray,nnedi=W:deint=interlaced", "gray,crop=9:1,nnedi=W:field=bf",
	} {
		filtertest.Compare(t, source+strings.Replace(options, "W", "weights="+weights, 1), avfilter.Formats{}, "-cpuflags", "0")
	}
}

// TestObjectReference compares the filters find_rect and cover_rect. FFmpeg reads only picture files. The port reads the same pictures from
// Matroska files.
func TestObjectReference(t *testing.T) {
	directory := t.TempDir()
	write := func(name, size, codec, filter string) string {
		name = filepath.Join(directory, name)
		reftest.FFmpeg(t, "-f", "lavfi", "-i", "color=red:s="+size+","+filter, "-frames:v", "1", name)
		reftest.FFmpeg(t, "-i", name, "-c:v", codec, name+".mkv")
		return name
	}
	for _, object := range []struct{ size, options string }{
		{"21x21", "threshold=0.6"}, {"24x17", "mipmaps=1:threshold=0.8:xmin=30:ymax=70"}, {"40x32", "mipmaps=4:discard=1:threshold=0.55"},
	} {
		picture := write("object"+object.size+".png", object.size, "png", "format=gray,geq='if(eq(X,Y)+eq(X,H-1-Y)+eq(floor(X*3/W),1),220,30+X)'")
		cover := write("cover"+object.size+".jpg", object.size, "rawvideo", "format=yuvj420p")
		for _, options := range []string{"", "=mode=cover:cover=" + cover} {
			graph := "testsrc2=d=0.6:s=160x121:r=10,format=yuv420p,find_rect=" + picture + ":" + object.options + ",cover_rect" + options
			want := filtertest.Reference(t, graph)
			got := filtertest.Run(t, strings.NewReplacer(picture, picture+".mkv", cover, cover+".mkv").Replace(graph), avfilter.Formats{})
			if got != want || got == "" {
				t.Errorf("%s: got\n%s\nwant\n%s", graph, got, want)
			}
		}
	}
}

// TestSignatureReference compares the files and the messages of the filter signature.
func TestSignatureReference(t *testing.T) {
	directory := t.TempDir()
	for i, test := range []struct{ graph, options string }{
		{"testsrc2=d=10:s=161x121", "format=xml"}, {"testsrc2=d=7:s=320x128,format=gray", "format=binary"}, {"mandelbrot=s=33x47,format=nv12,trim=end_frame=3", "format=xml"},
		{"color=red:s=8192x4320:r=1:d=3,format=yuv420p,noise=alls=40:all_seed=3", "format=binary"},
	} {
		want, got := filepath.Join(directory, fmt.Sprint("want", i)), filepath.Join(directory, fmt.Sprint("got", i))
		filtertest.Reference(t, test.graph+",signature=filename="+want+":"+test.options)
		filtertest.Run(t, test.graph+",signature=filename="+got+":"+test.options, avfilter.Formats{})
		wantData, wantError := os.ReadFile(want)
		gotData, gotError := os.ReadFile(got)
		if err := errors.Join(wantError, gotError); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(wantData, gotData) {
			t.Errorf("%s: the files are different", test.graph)
		}
	}
	const start = "testsrc2=d=20:s=160x120,split[a][b];[b]"
	for _, graph := range []string{
		"trim=start=3,setpts=PTS-STARTPTS,eq=1.1[c];[a][c]signature=nb_inputs=2:detectmode=full", "setpts=PTS/2,fps=25,noise=alls=9:all_seed=1[c];[a][c]signature=nb_inputs=2:detectmode=2",
		"negate[c];[a][c]signature=nb_inputs=2:detectmode=full",
		"tpad=start=60:start_mode=add,trim=end=20[c];[a][c]signature=nb_inputs=2:detectmode=full:th_di=30:th_d=20000:th_dc=90000",
	} {
		filtertest.CompareMessages(t, start+graph, nil)
	}
}

// TestCommandReference compares the filters that get new options while they run.
func TestCommandReference(t *testing.T) {
	for _, test := range [][2]string{
		{"0.2 eq contrast 1.3;0.35 eq gamma 2,eq brightness 0.1", "eq=saturation=1.5"},
		{"0.2 hqdn3d luma_spatial 9;0.4 hqdn3d chroma_tmp 20", "hqdn3d=3"},
		{"0.2 phase mode t;0.4 phase mode B", "phase=b"},
		{"0.2 spp quality 5;0.4 spp quality 1", "spp=2:9"},
		{"0.2 nnedi planes 1;0.4 nnedi deint interlaced", "nnedi=planes=6"},
	} {
		if strings.HasPrefix(test[1], "nnedi") {
			test[1] += ":weights=" + writeNeuralWeights(t)
		}
		filtertest.Compare(t, "testsrc2=d=0.7:s=161x121:r=10,format=yuv420p,sendcmd=c='"+test[0]+"',"+test[1], avfilter.Formats{}, "-cpuflags", "0")
	}
	filtertest.CompareMessages(t, "testsrc2=d=1:s=160x120:r=10,format=yuv420p,pad=200:180:10:20:gray,sendcmd=c='0.5 cropdetect limit 140',cropdetect", nil)
}
