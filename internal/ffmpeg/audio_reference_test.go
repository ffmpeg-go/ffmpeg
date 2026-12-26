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
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/mpegtest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// writeAudio makes the input files for the comparisons of audio codecs: sound.wav (stereo) and many.wav (6 channels).
//
// Parameters:
//   - t: the test.
//   - input: the directory.
func writeAudio(t *testing.T, input string) {
	t.Helper()
	write(t, input, "sound.wav", testmedia.WAVE(44100, 2, testmedia.Audio(44100, 2)))
	write(t, input, "many.wav", testmedia.WAVE(48000, 6, testmedia.Audio(48000, 6)[:1_200_000]))
}

// decodeAll returns the comparisons that read a file: they decode it, and they copy its packets.
//
// Parameters:
//   - file: the name of the file.
//   - format: the format for the copy.
func decodeAll(file, format string) []comparison {
	return []comparison{
		{args: "-i " + file + " -bitexact -f framecrc -", plain: true},
		{args: "-i " + file + " -c copy -bitexact -f framecrc -"},
		{args: "-i " + file + " -c copy -f " + format + " OUT/file", out: "file"},
	}
}

// TestFLACAgainstFFmpeg compares the FLAC encoder with many options, and the decoder.
func TestFLACAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, options := range []string{
		"", "-compression_level 0", "-compression_level 2", "-compression_level 8", "-compression_level 11 -t 1",
		"-lpc_type cholesky", "-lpc_type none", "-ch_mode mid_side", "-exact_rice_parameters 1",
		"-compression_level 3 -multi_dim_quant 1 -t 1", "-prediction_order_method 8level", "-frame_size 1000",
		"-sample_fmt s32", "-metadata title=text -metadata album_artist=name",
	} {
		all = append(all, comparison{args: "-i sound.wav " + options + " OUT/a.flac", out: "a.flac", plain: true})
	}
	all = append(all,
		comparison{args: "-i many.wav OUT/a.flac", out: "a.flac", plain: true},
		comparison{args: "-i sound.wav -c:a flac -bitexact -f framehash -", plain: true},
		comparison{args: "-i sound.wav -c:a flac -bitexact -f streamhash -", plain: true},
	)
	for name, options := range map[string]string{"stereo.flac": "", "wide.flac": "-sample_fmt s32", "exact.flac": "-frame_size 500 -t 1"} {
		arguments := append([]string{"-i", filepath.Join(input, "sound.wav")}, strings.Fields(options)...)
		reftest.FFmpeg(t, append(arguments, filepath.Join(input, name))...)
		all = append(all, decodeAll(name, "flac")...)
	}
	reftest.FFmpeg(t, "-i", filepath.Join(input, "many.wav"), filepath.Join(input, "many.flac"))
	all = append(all, decodeAll("many.flac", "flac")...)
	compareAll(t, input, all)
}

// TestMPEGAudioAgainstFFmpeg compares the decoders for MPEG audio, and the files with this audio.
func TestMPEGAudioAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, s := range mpegtest.Streams {
		name := strings.ReplaceAll(s.Name, " ", "_") + ".mp" + strconv.Itoa(s.Layer)
		write(t, input, name, bytes.Join(s.Frames(40), nil))
		all = append(all, comparison{args: fmt.Sprintf("-c:a mp%d -i %s -bitexact -f framecrc -", s.Layer, name), plain: true})
		all = append(all, decodeAll(name, map[int]string{1: "framecrc", 2: "mp2", 3: "mp3"}[s.Layer])...)
	}
	for _, options := range []string{"-id3v2_version 3", "-id3v2_version 0 -write_id3v1 1", "-write_xing 0 -metadata date=2026-12-25"} {
		all = append(all, comparison{args: "-i layer_3.mp3 -c copy -metadata title=text -metadata comment=näher " + options + " OUT/a.mp3", out: "a.mp3"})
	}
	all = append(all, comparison{args: "-ss 0.4 -i layer_3.mp3 -c copy -bitexact -f framecrc -"})
	reftest.FFmpeg(t, "-i", filepath.Join(input, "sound.wav"), filepath.Join(input, "sound.mp2"))
	all = append(all, decodeAll("sound.mp2", "mp2")...)
	compareAll(t, input, all)
}

// TestMP2EncoderAgainstFFmpeg compares the two MP2 encoders.
func TestMP2EncoderAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, encoder := range []string{"mp2", "mp2fixed"} {
		for _, options := range []string{
			"", "-b:a 128k", "-ac 1 -b:a 48k", "-ar 22050 -ac 1 -b:a 64k", "-ar 32000 -b:a 96k", "-ar 16000 -b:a 160k",
		} {
			// The resampler of FFmpeg gives other samples without its vector code.
			c := comparison{args: "-i sound.wav -c:a " + encoder + " " + options + " OUT/a.mp2", out: "a.mp2", plain: !strings.Contains(options, "-a")}
			all = append(all, c)
		}
		all = append(all, comparison{args: "-i sound.wav -c:a " + encoder + " -bitexact -f framecrc -", plain: true})
	}
	compareAll(t, input, all)
}

// TestLAMEAgainstFFmpeg compares the MP3 encoder. The usual reference does not contain LAME. Refer to DETAILS.md.
func TestLAMEAgainstFFmpeg(t *testing.T) {
	if !bytes.Contains(reftest.FFmpeg(t, "-encoders"), []byte("libmp3lame")) {
		t.Skip("the reference does not contain LAME")
	}
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, options := range []string{
		"", "-b:a 320k", "-b:a 192k -compression_level 0", "-abr 1 -b:a 160k", "-q:a 0", "-q:a 4", "-q:a 7 -compression_level 9",
		"-joint_stereo 0 -reservoir 0", "-cutoff 12000", "-sample_fmt s32p", "-sample_fmt fltp", "-copyright 1 -original 0",
	} {
		all = append(all, comparison{args: "-i sound.wav " + options + " OUT/a.mp3", out: "a.mp3", plain: true})
	}
	all = append(all, comparison{args: "-i sound.wav -c:a libmp3lame -bitexact -f framecrc -", plain: true})
	compareAll(t, input, all)
}

// TestAC3AgainstFFmpeg compares the decoders for AC-3 and E-AC-3, and the files with this audio.
func TestAC3AgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, format := range []string{"ac3", "eac3"} {
		for _, options := range []string{
			"-i sound.wav", "-i many.wav", "-i sound.wav -ac 1", "-i many.wav -ar 32000 -af pan=5.0|c0=c0|c1=c1|c2=c2|c3=c4|c4=c5",
			"-i many.wav -center_mixlev 0.5 -surround_mixlev 0.5 -dsurex_mode on -dmix_mode ltrt -ltrt_cmixlev 1.0",
		} {
			name := fmt.Sprintf("%d.%s", len(all), format)
			encode := reftest.Command(t, append(strings.Fields(options), name)...)
			encode.Dir = input
			if message, err := encode.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v: %s", options, err, message)
			}
			all = append(all, decodeAll(name, format)...)
			for _, decode := range []string{
				"-c:a %s -downmix stereo -drc_scale 0.5 -i %s", "-c:a %s -target_level -20 -heavy_compr 1 -i %s", "-c:a ac3_fixed -i %[2]s",
				"-c:a %s -i %s -ac 2",
			} {
				all = append(all, comparison{args: fmt.Sprintf(decode, format, name) + " -bitexact -f framecrc -", plain: true})
			}
		}
	}
	compareAll(t, input, all)
}

// TestAC3EncodersAgainstFFmpeg compares the encoders for AC-3 and E-AC-3.
func TestAC3EncodersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, encoder := range []string{"ac3", "ac3_fixed", "eac3"} {
		output := "a." + strings.TrimSuffix(encoder, "_fixed")
		for _, options := range []string{
			"-i sound.wav", "-i many.wav", "-i sound.wav -b:a 128k -stereo_rematrixing 0", "-i sound.wav -b:a 96k -cpl_start_band 5 -cutoff 14000",
			"-i many.wav -b:a 640k -channel_coupling 0", "-i many.wav -b:a 256k -dmix_mode loro -loro_surmixlev 0.5 -dsurex_mode on",
			"-i sound.wav -mixing_level 100 -room_type large -dsur_mode on -copyright 1 -audio_service_type ef -dialnorm -20",
		} {
			all = append(all, comparison{args: options + " -c:a " + encoder + " OUT/" + output, out: output, plain: true})
		}
		all = append(all, comparison{args: "-i sound.wav -c:a " + encoder + " -bitexact -f framecrc -", plain: true})
	}
	all = append(all, comparison{args: "-i sound.wav -c:a eac3 -b:a 3000k OUT/short.eac3", out: "short.eac3", plain: true})
	compareAll(t, input, all)
}

// TestAACEncoderAgainstFFmpeg compares the encoder for AAC.
func TestAACEncoderAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, coder := range []string{"fast", "twoloop", "nmr"} {
		for _, options := range []string{
			"-i sound.wav", "-i many.wav -b:a 200k", "-i sound.wav -ac 1 -b:a 24k", "-i sound.wav -q:a 0.6 -cutoff 12000",
			"-i many.wav -ac 8 -aac_pce 1 -aac_tns 0", "-i sound.wav -b:a 320k -aac_is 0 -aac_pns 0 -aac_ms 1",
		} {
			all = append(all, comparison{args: options + " -c:a aac -aac_coder " + coder + " OUT/a.aac", out: "a.aac", plain: true})
		}
	}
	all = append(all,
		comparison{args: "-i sound.wav -c:a aac -aac_rc abr -aac_nmr_speed 0 -b:a 96k OUT/a.latm", out: "a.latm", plain: true},
		comparison{args: "-i sound.wav -c:a aac -bitexact -f framecrc -", plain: true},
	)
	compareAll(t, input, all)
}

// TestSPDIFAgainstFFmpeg compares the files with compressed audio for S/PDIF cables, and the WAV files with their contents.
func TestSPDIFAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for _, codec := range []string{"ac3", "eac3", "mp2", "aac"} {
		format := codec
		if codec == "aac" {
			format = "adts"
		}
		source, name := codec+"."+format, codec+".spdif"
		reftest.FFmpeg(t, "-i", filepath.Join(input, "many.wav"), "-ac", "2", "-c:a", codec, "-f", format, filepath.Join(input, source))
		reftest.FFmpeg(t, "-i", filepath.Join(input, source), "-c", "copy", filepath.Join(input, name))
		for _, options := range []string{"", "-spdif_flags +be "} {
			all = append(all, comparison{args: "-i " + source + " -c copy " + options + "OUT/" + name, out: name})
		}
		// The samples of the WAV file are the contents of the other file.
		contents, err := os.ReadFile(filepath.Join(input, name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, input, codec+".wav", testmedia.WAVE(48000, 2, contents))
		for _, file := range []string{name, codec + ".wav"} {
			all = append(all,
				comparison{args: "-i " + file + " -c copy -bitexact -f framecrc -"},
				comparison{args: "-ss 1.1 -i " + file + " -c copy -bitexact -f framecrc -"},
				comparison{args: "-i " + file + " -bitexact -f framecrc -", plain: true},
			)
		}
	}
	compareAll(t, input, all)
}

// TestVorbisAgainstFFmpeg compares the encoder and the decoder for Vorbis. The encoder of FFmpeg makes the streams for the decoder.
func TestVorbisAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for i, options := range []string{"-i sound.wav -ac 2", "-i sound.wav -ac 2 -q:a 3"} {
		name := fmt.Sprintf("%d.ogg", i)
		encode := reftest.Command(t, append(strings.Fields(options), "-c:a", "vorbis", "-strict", "-2", name)...)
		encode.Dir = input
		if message, err := encode.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", options, err, message)
		}
		for _, start := range []string{"", "-ss 1.2 "} {
			all = append(all, comparison{args: start + "-i " + name + " -bitexact -c:a pcm_f32le -f framecrc -", plain: true})
		}
		all = append(all, comparison{args: options + " -c:a vorbis -strict -2 -bitexact OUT/" + name, out: name, plain: true})
	}
	compareAll(t, input, all)
}

// TestOpusAgainstFFmpeg compares the encoder, the decoder and the parser for Opus. The encoder of FFmpeg makes the streams for the
// decoder.
func TestOpusAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for i, options := range []string{"-i sound.wav -ac 2 -ar 48000", "-i sound.wav -ac 1 -ar 48000 -b:a 24k", "-i sound.wav -ac 2 -ar 48000 -opus_delay 5"} {
		for _, format := range []string{"ogg", "mka", "ts"} {
			name := fmt.Sprintf("%d.%s", i, format)
			encode := reftest.Command(t, append(strings.Fields(options), "-c:a", "opus", "-strict", "-2", name)...)
			encode.Dir = input
			if message, err := encode.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v: %s", options, err, message)
			}
			for _, args := range []string{"-i " + name, "-ss 1.2 -i " + name, "-apply_phase_inv 0 -i " + name} {
				all = append(all, comparison{args: args + " -bitexact -c:a pcm_f32le -f framecrc -", plain: true})
			}
			all = append(all, comparison{args: "-i " + name + " -c copy -bsf:a opus_metadata=gain=-300 -f framecrc -", plain: true})
		}
	}
	// These files have the sample rate of Opus, because the vector code of the resampler gives other samples than the C version.
	for channels := 1; channels <= 2; channels++ {
		write(t, input, fmt.Sprintf("%d.wav", channels), testmedia.WAVE(48000, channels, testmedia.Audio(48000, channels)))
	}
	for i, options := range []string{
		"-i 2.wav -b:a 96k", "-i 1.wav -b:a 6k -opus_delay 60", "-f lavfi -i anullsrc=r=48000:cl=stereo -t 1 -opus_delay 10",
	} {
		for _, format := range []string{"opus", "mka", "ts"} {
			name := fmt.Sprintf("encoded%d.%s", i, format)
			all = append(all, comparison{args: options + " -c:a opus -strict -2 -bitexact OUT/" + name, out: name, plain: true})
		}
	}
	compareAll(t, input, all)
}

// TestAACAgainstFFmpeg compares the decoders for AAC, and the files with this audio. The encoder of FFmpeg makes the streams.
func TestAACAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for i, options := range []string{
		"-i sound.wav -metadata title=text -write_id3v2 1", "-i many.wav", "-i sound.wav -ac 1 -b:a 48k -metadata title=text -write_apetag 1",
		"-i many.wav -ac 8 -aac_pce 1", "-i sound.wav -c:a aac -strict experimental -f latm",
	} {
		format, decoder := "adts", "aac_fixed"
		if strings.HasSuffix(options, "latm") {
			format, decoder = "latm", "aac_latm"
		}
		name := fmt.Sprintf("%d.%s", i, format)
		encode := reftest.Command(t, append(strings.Fields(options), name)...)
		encode.Dir = input
		if message, err := encode.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", options, err, message)
		}
		all = append(all, decodeAll(name, format)...)
		all = append(all,
			comparison{args: "-c:a " + decoder + " -i " + name + " -bitexact -f framecrc -", plain: true},
			comparison{args: "-i " + name + " -c copy -bitexact -smc-interval 3 -f latm OUT/a.latm", out: "a.latm"},
		)
	}
	all = append(all,
		comparison{args: "-i 0.adts -c copy -bsf:a aac_adtstoasc -metadata b=c -write_apetag 1 -write_mpeg2 1 OUT/a.aac", out: "a.aac"},
		comparison{args: "-i 0.adts -c copy -bsf:a aac_adtstoasc -bitexact OUT/adts.ts", out: "adts.ts"},
		comparison{args: "-i 0.adts -c copy -bsf:a aac_adtstoasc -bitexact -mpegts_flags +latm OUT/latm.ts", out: "latm.ts"},
	)
	compareAll(t, input, all)
}

// TestDTSAgainstFFmpeg compares the DTS encoder, and the decoder with the files that the C version makes. The tests of
// [github.com/avsuite-go/ffmpeg/avcodec/dca] contain the checksums for the formats that no encoder can make.
func TestDTSAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	var all []comparison
	for i, options := range []string{
		"-i sound.wav", "-i many.wav", "-i sound.wav -ac 1 -b:a 320k", "-i many.wav -ar 32000 -b:a 1024k", "-i sound.wav -t 2 -dca_adpcm 1",
		"-i many.wav -af pan=quad(side)|c0=c0|c1=c1|c2=c4|c3=c5 -b:a 640k",
	} {
		name := fmt.Sprintf("%d.dts", i)
		arguments := options + " -c:a dca -strict -2 "
		encode := reftest.Command(t, append(strings.Fields(arguments), name)...)
		encode.Dir = input
		if message, err := encode.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", options, err, message)
		}
		all = append(all, comparison{args: arguments + "OUT/a.dts", out: "a.dts"})
		all = append(all, decodeAll(name, "dts")...)
		for _, decode := range []string{"-flags bitexact -i %s", "-downmix stereo -i %s", "-i %s -ac 2", "-ss 1 -i %s"} {
			all = append(all, comparison{args: fmt.Sprintf(decode, name) + " -bitexact -f framecrc -", plain: true})
		}
	}
	all = append(all,
		comparison{args: "-i sound.wav -c:a dca -f null -", failure: true}, // The encoder is experimental.
		comparison{args: "-i sound.wav -c:a dca -strict -2 -ar 96000 -f null -", failure: true},
	)
	compareAll(t, input, all)
}

// TestADPCMAgainstFFmpeg compares the files that the ADPCM encoders make, and the samples of the decoders.
func TestADPCMAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(22050, 2, testmedia.Audio(22050, 2)))
	var all []comparison
	// The encoders for IMA AMV and Westwood make streams that a WAV file cannot contain.
	for _, c := range []struct{ name, options string }{
		{"ms.wav", "-c:a adpcm_ms"}, {"ms.caf", "-c:a adpcm_ms -ac 1 -block_size 256"}, {"ms.nut", "-c:a adpcm_ms -trellis 2"},
		{"ima.wav", "-c:a adpcm_ima_wav"}, {"ima.mov", "-c:a adpcm_ima_wav -ac 1 -trellis 3"}, {"ima.mkv", "-c:a adpcm_ima_wav -block_size 512"},
		{"qt.mov", "-c:a adpcm_ima_qt"}, {"qt.caf", "-c:a adpcm_ima_qt -trellis 1 -ac 1"}, {"yamaha.wav", "-c:a adpcm_yamaha"},
		{"swf.wav", "-c:a adpcm_swf"}, {"amv.wav", "-c:a adpcm_ima_amv -strict -2"}, {"ima_ws.wav", "-c:a adpcm_ima_ws"},
		{"out.adx", ""}, {"mono.adx", "-ac 1"}, {"out.g722", "-ar 16000"}, {"g722.wav", "-c:a g722 -ar 16000 -ac 1"},
		{"g722.mkv", "-c:a g722 -ar 16000 -ac 1 -trellis 3"}, {"g726.wav", "-c:a g726 -ar 8000 -ac 1 -b:a 24k"},
		{"g726.mkv", "-c:a g726 -strict unofficial -ac 1"},
	} {
		// The C version makes the input of the decoder test.
		arguments := append([]string{"-i", filepath.Join(input, "in.wav")}, strings.Fields(c.options)...)
		if c.name != "amv.wav" && c.name != "ima_ws.wav" {
			reftest.FFmpeg(t, append(arguments, "-bitexact", filepath.Join(input, c.name))...)
			all = append(all, comparison{args: "-i " + c.name + " -f framecrc -"}, comparison{args: "-ss 1.3 -i " + c.name + " -t 0.5 -f framecrc -"})
			if !strings.HasSuffix(c.name, ".mov") {
				all = append(all, comparison{args: "-i pipe: -c copy -f framecrc -", stdin: c.name, failure: strings.HasSuffix(c.name, ".g722")})
			}
		}
		all = append(all, comparison{
			args: "-i in.wav " + c.options + " -bitexact OUT/" + c.name, out: c.name, failure: c.name == "amv.wav" || c.name == "ima_ws.wav",
		})
	}
	all = append(all,
		comparison{args: "-i in.wav -c:a g726 -ar 8000 -ac 1 -b:a 40k -bitexact -f g726 -"}, comparison{args: "-i in.wav -c:a g726le -ar 8000 -ac 1 -code_size 5 -bitexact -f g726le -"},
		comparison{args: "-i in.wav -c:a g726 -f null -", failure: true},
		comparison{args: "-i in.wav -c:a adpcm_argo -trellis 1 -f null -", failure: true}, comparison{args: "-f g726le -code_size 3 -i in.wav -f framecrc -"},
		comparison{args: "-f g726 -sample_rate 16000 -i in.wav -f framecrc -"}, comparison{args: "-bits_per_codeword 6 -i out.g722 -f framecrc -"},
	)
	compareAll(t, input, all)
}
