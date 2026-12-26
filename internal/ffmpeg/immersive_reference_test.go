// Tests of IAMF sound against the C version of FFmpeg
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
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// These options make groups of streams. The names of the constants tell which streams the audio element contains.
const (
	stereoElement = "type=iamf_audio_element:id=1:st=0:default_w=10,demixing=dmixp_mode=1:parameter_id=998,recon_gain=parameter_id=101,layer=ch_layout=stereo"
	stereoMix     = "type=iamf_mix_presentation:id=2:stg=0:annotations=en-us=Mix,submix=parameter_id=100:parameter_rate=8000:default_mix_gain=1.0" +
		"|element=stg=0:parameter_id=100:headphones_rendering_mode=binaural:annotations=en-us=Sub|layout=sound_system=stereo:integrated_loudness=1.0|layout=layout_type=binaural"
	quadElement = "type=iamf_audio_element:id=5:st=0:st=1,demixing=parameter_id=998,recon_gain=parameter_id=101,layer=ch_layout=stereo," +
		"layer=ch_layout=5.1(side):flags=recon_gain:output_gain_flags=FL+BR:output_gain=0.5"
	surroundElement = "type=iamf_audio_element:id=5:st=0:st=1:st=2:st=3,demixing=parameter_id=998,recon_gain=parameter_id=101,layer=ch_layout=stereo," +
		"layer=ch_layout=5.1(side):flags=recon_gain:output_gain_flags=FL+BR:output_gain=0.5"
	sceneElement = "type=iamf_audio_element:id=1:st=0:st=1:st=2:st=3:audio_element_type=scene,layer=ch_layout=ambisonic 1:ambisonics_mode=mono"
	otherMix     = "type=iamf_mix_presentation:id=9:stg=0,submix=parameter_id=100:parameter_rate=8000|element=stg=0:parameter_id=100|layout=sound_system=stereo"
)

// surround divides the sound into the streams that a 5.1 element needs: front, sides, center and low frequencies.
const surround = "-filter_complex [0]pan=5.1(side)|c0=c0|c1=c1|c2=.5*c0+.5*c1|c3=.1*c0|c4=.3*c1|c5=.7*c0,asplit=4[a][b][c][d];[a]channelmap=0|1:stereo[w];" +
	"[b]channelmap=4|5:stereo[x];[c]channelmap=2:mono[y];[d]channelmap=3:mono[z] -map [w] -map [x] -map [y] -map [z] " +
	"-streamid 0:0 -streamid 1:1 -streamid 2:2 -streamid 3:3 "

// TestImmersiveAgainstFFmpeg writes and reads IAMF files, and reads IAMF sound in MP4 files.
func TestImmersiveAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "scene.txt", []byte(sceneElement)) // The name of the layout has a space.
	in := func(name string) string { return filepath.Join(input, name) }
	groups := "-stream_group " + surroundElement + " -stream_group " + otherMix + " "
	reftest.FFmpeg(t, append(append([]string{"-i", in("in.wav")}, strings.Fields(surround+groups+"-c:a flac -bitexact")...), in("in.iamf"))...)
	reftest.FFmpeg(t, append(append([]string{"-i", in("in.wav")}, strings.Fields(surround+groups+"-c:a flac -bitexact")...), in("in.mp4"))...)

	var all []comparison
	stereo := "-stream_group " + stereoElement + " -stream_group " + stereoMix + " -streamid 0:0"
	mono := "-filter_complex asplit=4[a][b][c][d];[a]pan=mono|c0=c0[w];[b]pan=mono|c0=c1[x];[c]pan=mono|c0=.5*c0-.5*c1[y];[d]pan=mono|c0=.2*c0[z] " +
		"-map [w] -map [x] -map [y] -map [z] -streamid 0:0 -streamid 1:1 -streamid 2:2 -streamid 3:3 "
	const copied = "-map 0 -c copy -stream_group map=0=0:st=0:st=1:st=2:st=3 -stream_group map=0=1:stg=0 -streamid 0:0 -streamid 1:1 -streamid 2:2 -streamid 3:3"
	for _, options := range []string{
		"-i in.wav -c:a flac " + stereo, "-i in.wav -c:a pcm_s16le " + stereo, "-i in.wav -c:a pcm_s24be " + stereo, "-i in.wav -c:a flac -frame_size 1000 " + stereo,
		"-i in.wav " + surround + groups + "-c:a flac", "-i in.wav " + mono + "-/stream_group scene.txt -stream_group " + otherMix + " -c:a flac",
		"-i in.iamf " + copied, "-i in.mp4 " + copied,
	} {
		all = append(all, comparison{args: options + " -bitexact OUT/out.iamf", out: "out.iamf"},
			comparison{args: options + " -bitexact OUT/out.mp4", out: "out.mp4"},
			comparison{args: options + " -movflags +frag_every_frame+empty_moov -bitexact OUT/out.mp4", out: "out.mp4"})
	}
	for _, options := range []string{
		"-i in.wav -c:a flac", "-i in.wav -c:a flac -stream_group " + stereoElement, "-i in.wav -c:a flac -streamid 0:0 -stream_group " + quadElement,
		"-i in.wav -c:a flac -stream_group id=1:st=0", "-i in.wav -c:a flac -stream_group type=nosuch:st=0", "-i in.wav -c:a flac -stream_group type=iamf_audio_element:st=0",
		"-i in.wav -c:a flac -stream_group type=iamf_audio_element:st=7,layer=ch_layout=stereo", "-i in.wav -c:a flac -stream_group type=iamf_audio_element:st=0,bad=ch_layout=stereo",
		"-i in.wav -c:a flac -stream_group type=iamf_audio_element:st=0,layer=nosuch=1", "-i in.wav -c:a flac -stream_group map=0=0", "-i in.iamf -map 0 -c copy -stream_group map=0=9",
		"-i in.iamf -map 0 -c copy -stream_group map=5=0", "-i in.iamf -map 0 -c copy -stream_group map=0=1", "-i in.iamf -map 0 -c copy -stream_group map=0=0,layer=ch_layout=stereo",
		"-i in.wav -c:a flac -stream_group " + stereoElement + " -stream_group type=iamf_mix_presentation:stg=0,submix=parameter_id=1",
		"-i in.wav -c:a flac -stream_group " + stereoElement + " -stream_group type=iamf_mix_presentation:stg=0,submix=parameter_id=1|element=parameter_id=1",
	} {
		all = append(all, comparison{args: options + " -bitexact OUT/out.iamf", out: "out.iamf", failure: true})
	}
	for _, file := range []string{"in.iamf", "in.mp4"} {
		for _, options := range []string{"-map 0", "-map 0:g:0", "-map 0:g:i:9", "-map 0 -t 0.4", "-map 0 -frames:a:1 2"} {
			all = append(all, comparison{args: "-i " + file + " " + options + " -c copy -f framecrc -"})
		}
	}
	all = append(all, comparison{args: "-ss 0.6 -i in.mp4 -map 0 -c copy -f framecrc -"}, comparison{args: "-i in.mp4 -map 0 -f framecrc -"})
	compareAll(t, input, all)
}
