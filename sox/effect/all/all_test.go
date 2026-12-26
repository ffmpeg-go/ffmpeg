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

package all_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/all"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// examples has at least one use of each type of processing.
var examples = []string{
	"bass 6",
	"vol .5",
	"vol 2 amplitude .05",
	"dcshift .1",
	"gain -3",
	"gain -n",
	"gain -l 6",
	"contrast",
	"softvol 8 .5 3",
	"saturation",
	"saturation sqrt",
	"overdrive",
	"compand .3,1 6:-70,-60,-20 -5 -90 0.2",
	`mcompand ".1,.2 -47,-40,-34,-34,-17,-33" 400 ".1,.2 -47,-40,-34,-34,-15,-33" 1600 ".1,.2 -38,-31,-28,-28,-0,-25"`,
	"remix 1,2 2v.3",
	"swap",
	"earwax",
	"delay 0 1000s",
	"trim 1 8",
	"fade q 5 0 5",
	"repeat",
	"reverse",
	"upsample 4",
	"downsample 4",
	"echo 0.8 0.9 1000 0.3 1800 0.25",
	"echos 0.8 0.7 700 0.25 900 0.3",
	"reverb",
	"chorus 0.6 0.9 50 0.4 0.25 2 -t 60 0.32 0.4 1.3 -s",
	"flanger",
	"phaser",
	"tremolo 6",
	"synth sine 440",
	"synth pinknoise mix",
	"sinc 300-3k",
	"fir 0.1 0.2 0.4 0.2 0.1",
	"firfit 20 0 1k 6 20k -10",
	"hilbert",
	"loudness",
	"centercut -w 256",
	"rate 48k",
	"rate -v 96k",
	"rate -l 22050",
	"rate 48001",
	"speed 1.1",
	"tempo 1.2",
	"pitch 200",
	"stretch 1.3",
	"bend .1,300,.3",
	"dither",
	"dither -s -p 16",
	"splice .02,.002",
	"silence 1 100 1% -1 100 1%",
	"vad",
	"stat",
	"stats",
	"spectrogram -o " + os.DevNull,
	"noiseprof",
	"noisered testdata/noise.txt",
	"speexdsp",
}

// BenchmarkEffects measures the examples.
func BenchmarkEffects(b *testing.B) { soxtest.Benchmark(b, examples) }

// TestBufferSize checks that the output does not depend on the size of the buffers, also for very short sounds.
func TestBufferSize(t *testing.T) {
	for _, text := range append(examples, "upsample 64 , sdm , dop") {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			for _, frames := range []int{1, 2, 3000} {
				c := soxtest.Case{Effects: text, Frames: frames}
				if strings.HasPrefix(text, "trim") || strings.HasPrefix(text, "fade") {
					if frames < 10 {
						continue // These examples need ten seconds.
					}
					c.Rate = frames / 10
				}
				soxtest.CheckBufferSizes(t, c)
			}
			if !strings.HasPrefix(text, "fade") {
				soxtest.Run(t, soxtest.Case{Effects: text}, nil) // A sound without samples must not cause a failure.
			}
		})
	}
}

// TestErrors checks arguments that are not correct.
func TestErrors(t *testing.T) {
	for _, text := range []string{
		"band", "band 1000 1q 3", "bass", "bass x", "bass 3 1k 1q 1", "biquad 1 2 3", "biquad 1 2 3 0 1 2", "lowpass", "lowpass 99k",
		"lowpass 0", "lowpass 1k 0q", "equalizer 1000 1q", "deemph 3",
		"vol", "vol x", "vol 1 volume", "dcshift", "dcshift 3", "gain -q", "gain -e -b", "gain -r", "gain -nr", "gain -lh 3", "norm 1 2",
		"contrast 101", "contrast 1 2", "softvol -1", "saturation tanh 2", "saturation tanh 1 0 .5", "overdrive 200",
		"compand", "compand 1 -60,-20", "compand -1,1 -60,-20", "compand 1,1 -60,x", "compand 1,1 -20,-20,-20,-10", "compand 1,1 10",
		"compand 1,1 ,", "compand 1,1 -20 0 3", "compand 1,1 -20 0 0 -1", "compand 1,1 -20 0 0 1e9", "compand x,1 -20", "compand 1,1 x:-20",
		"mcompand", `mcompand "1,1 -20" 100`, `mcompand "1,1 -20" 0 "1,1 -20"`, `mcompand "1,1 -20" 99k "1,1 -20"`,
		`mcompand "1,1 -20 0 0 1"`, `mcompand "1,1 -20" 300 "1,1 -20" 200 "1,1 -20"`, `mcompand "1,1"`,
		"remix", "remix 3", "remix 0-1", "remix 1-0", "remix 1,0", "remix x", "remix 1vx", "remix 1-99999999999", "remix 1-9999999",
		"channels 0", "channels x", "channels 1 2", "oops 1", "swap 1", "earwax 1", "delay 1 1 1", "delay x", "delay 1e99s",
		"trim x", "trim 1 =.5", "pad x", "pad 1@", "pad 1x", "pad 1@.5 1@.2", "pad 1@5", "pad 1@1 1", "fade", "fade q", "fade x",
		"fade .6 1 .6", "fade 0 1 2", "fade 0 1 2 3", "fade 1x", "repeat -1", "repeat x", "reverse 1", "upsample 257", "downsample 0",
		"echo", "echo 1 1 1", "echo 1 1 -1 1", "echo 1 1 x 1", "echo 1 1 1e30 1", "echos 1 1 1 2", "echos 1 1 0 1",
		"reverb 101", "reverb x", "chorus 1 1 1 1 1 1 -x", "tremolo", "synth oops", "synth -x",
		"sinc", "sinc 99k", "sinc -a 1 1k", "fir testdata/missing.txt", "firfit 1", "hilbert -n 4", "loudness 1 1 1 1",
		"centercut -w 7", "rate 0", "rate -x 48k", "rate -b 10 48k", "speed", "speed -1", "speed 1x", "tempo", "tempo 0", "tempo 1 1 1 1 1",
		"pitch", "pitch x", "stretch 0", "bend 1", "bend 1,2", "bend x,1,1", "bend -f 5 .1,1,.1", "dither -f oops", "dither -p 30",
		"sdm -f oops", "dop 1", "splice x", "splice .5,x", "splice .001", "splice .5 .4", "silence", "silence -1", "silence 1", "silence 1 1",
		"silence 1 x 1%", "silence 1 1 x", "silence 1 1 1x", "silence 1 1 101%", "silence 1 1 1d", "silence 0 1 1", "silence 0 x 1 1",
		"silence 0 1 1 1% 5", "vad -t 21", "vad -h 1", "vad 1", "vad -x 1", "vad -H 5k", "stat -x", "stat -s", "stat -s x", "stats -b 1",
		"stats 1", "stats -w",
		"spectrogram 1", "spectrogram -k", "spectrogram -x 99", "spectrogram -x 200 -X 9 -d 1", "spectrogram -y 100 -Y 300",
		"spectrogram -L -R 0:9k", "spectrogram -R 100", "spectrogram -R 9:x", "spectrogram -R 9:8", "spectrogram -w H", "spectrogram -d x",
		"spectrogram -S x", "spectrogram -S 2", "spectrogram -f 44100", "spectrogram -Z 101", "noiseprof 1 2", "noiseprof testdata/missing/file", "noisered testdata/missing.txt", "noisered testdata/noise.txt 2",
		"speexdsp 1", "speexdsp -x", "speexdsp -agc 0", "speexdsp -denoise 101", "speexdsp -spf", "speexdsp -spf -agc", "speexdsp -fps x",
	} {
		args := soxtest.Split(text)[0]
		chain := soxtest.NewChain(t, soxtest.Case{}, 88200)
		if err := chain.Add(args[0], args[1:]...); err == nil {
			t.Errorf("%s: want an error", text)
		}
	}
}

// TestLedger checks that the ledger shows the effects that this module has.
func TestLedger(t *testing.T) {
	text, err := os.ReadFile("../../PARITY.md")
	if err != nil {
		t.Fatal(err)
	}
	done, total, separate := 0, 0, 0
	for _, row := range regexp.MustCompile(`(?m)^\| `+"`(\\w+)`"+` \| (\w+) \| (.*?) \|`).FindAllStringSubmatch(string(text), -1) {
		total++
		if row[2] == "done" {
			done++
		}
		if strings.HasPrefix(row[3], "`dolby/") {
			separate++ // A separate module has this effect.
			continue
		}
		if registered := effect.Find(row[1]) != nil; registered != (row[2] == "done") {
			t.Errorf("%s: the ledger shows %q, but the effect is registered: %t", row[1], row[2], registered)
		}
	}
	if registered := len(slices.Collect(effect.All())); done-separate != registered {
		t.Errorf("the ledger has %d effects of this module that are done, but %d are registered", done-separate, registered)
	}
	if summary := fmt.Sprintf("%d of %d effects", done, total); !strings.Contains(string(text), summary) {
		t.Errorf("the summary of the ledger must contain %q", summary)
	}
}
