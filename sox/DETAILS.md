# Technical details of the SoX port

The port follows sox_ng 14.9.0.1. The C version of that release decides if the port is correct. The general rules of this repository are in [../DETAILS.md](../DETAILS.md).

## Packages

| Package | Contents |
| --- | --- |
| `effect` | The chain, the interfaces of an effect, the conversion of samples, and the syntax of numbers, times and frequencies |
| `effect/filter` | The recursive filters with one or two poles, such as `bass` and `equalizer`, and the filters with many coefficients, such as `sinc` and `loudness` |
| `effect/level` | Volume, limiters, distortion and compressors |
| `effect/channel` | Mixing, exchange and delay of channels, and `centercut` |
| `effect/edit` | Effects that remove, add, repeat or move samples. `silence` and `vad` find the samples to remove |
| `effect/echo` | `echo`, `echos` and `reverb` |
| `effect/modulation` | Effects with an oscillator, such as `chorus`, `phaser` and `synth` |
| `effect/tempo` | Changes of the speed and the pitch |
| `effect/rate` | Changes of the sample rate |
| `effect/dither` | Reduction of the precision: `dither`, `sdm` and `dop` |
| `effect/noise` | `noiseprof`, `noisered` and `speexdsp` |
| `effect/analysis` | `stat` and `stats`, which measure a sound and do not change it |
| `effect/spectrogram` | `spectrogram`, which draws the frequencies of a sound in a PNG picture |
| `effect/all` | Imports all effects |
| `dolby` | A separate module for the noise reduction of tapes. Refer to [dolby/DETAILS.md](dolby/DETAILS.md) |
| `internal/dsp` | The Fourier transform, the design of filters, convolution, and queues |
| `internal/ctext` | Numbers in the format of the function `printf` in C |
| `internal/spool` | A list of samples in memory. A list with more than 16 million samples goes to a temporary file |
| `internal/speex` | The part of the library SpeexDSP that reduces the noise in speech and controls its level. The file `COPYING` has its licence |
| `internal/soxtest` | Comparison with the C version |

## The chain

A sample is an `int32`, as in SoX. `effect.Chain` moves the samples through the effects in the same order as the function `sox_flow_effects`. The result thus agrees with the C version for all sizes of the buffers.

`Descriptor.New` reads the arguments. `Effect.Start` gets the properties of the input, sets the properties of the output, and makes the processors:

- One processor for each channel, if the channels are independent.
- One processor for all channels, if the effect mixes them. It always gets full frames.
- No processor, if the effect does not change the sound with these arguments.

Some effects write text: `stat`, `stats` and `noiseprof`. The text goes to `Config.Report`. All effects of a chain use the same generator of random numbers, `Context.Random`. It always starts with the same value, as with the option `-R` of SoX.

A processor can also have the method `Drain` to write samples after the end of the input, and the method `Stop` to release its files.

### Add an effect

1. Find the group of the effect, and port the C file to a file in that package. Keep the copyright notice.
2. Call `effect.Register` in an `init` function. Set `Gain` if the C version has the flag `SOX_EFF_GAIN`.
3. If the C version has the flag `SOX_EFF_MODIFY`, copy the precision from the input to the output.
4. Add comparisons to `reference_test.go` in the package, with all options of the effect. Use `soxtest.CompareReports` for an effect that writes text, and `soxtest.ComparePictures` for an effect that draws a picture.
5. Add incorrect arguments and an example to `effect/all/all_test.go`.
6. Change the row in [PARITY.md](PARITY.md).

## Comparison with the C version

Run `make test-sox`. The first run downloads the sources of sox_ng and SpeexDSP and builds them in 30 seconds. It needs a C compiler, `autoconf`, `automake`, `libtool` and the static libraries and development files of `libgsm`, `libpng` and `zlib`. The variable `SOX_REFERENCE` gives the path of the program. If it is not set, the tests are skipped. CI always sets it.

`soxtest.Compare` sends the same sound through the port and the C version. It compares each sample, the number of samples, and the number of samples that were too large. The sound has quiet and loud parts, tones, noise, silence and the largest samples. The samples have 32 bits, and must be equal. `soxtest.CompareReports` compares the text of an effect. `soxtest.ComparePictures` compares each pixel of a picture. A maximum of 3 pixels can have the next color. Some effects have a tolerance of one step because the functions of the C library round differently:

| Effect | Tolerance in steps of 2^-31 |
| --- | ---: |
| `compand`, `riaa` at 96 kHz, `fade l`, some cases of `synth`, `fir` and `sinc` | 1 |
| `rate` with a phase that is not linear | 32 |
| `saturation tanh` | 512, because the last bits of `tanhf` in the C library are different |

## Speed

This table shows the time for 10 seconds of 44.1 kHz stereo audio on one core of a 2.1 GHz Intel Xeon, in milliseconds. The time of the C version includes the start of the program, which is approximately 2 ms. Run `go test ./sox/effect/all -bench .` to measure it again.

| Effect | C version | Port |
| --- | ---: | ---: |
| `bass 6` | 8 | 8 |
| `gain -3` | 5 | 4 |
| `gain -n` | 8 | 8 |
| `contrast` | 26 | 25 |
| `saturation` | 23 | 27 |
| `saturation sqrt` | 12 | 23 |
| `overdrive` | 11 | 13 |
| `compand` with 3 points | 30 | 22 |
| `mcompand` with 3 bands | 172 | 176 |
| `remix 1,2 2v.3` | 7 | 9 |
| `earwax` | 55 | 56 |
| `fade q 5 0 5` | 14 | 8 |
| `repeat` | 6 | 14 |
| `upsample 4` | 71 | 38 |
| `echo` with 2 delays | 24 | 12 |
| `echos` with 2 delays | 21 | 14 |
| `reverb` | 35 | 49 |
| `chorus` with 2 delays | 22 | 33 |
| `flanger` | 19 | 40 |
| `phaser` | 16 | 40 |
| `tremolo 6` | 27 | 22 |
| `synth sine 440` | 23 | 17 |
| `sinc 300-3k` | 16 | 15 |
| `firfit` with 3 points | 85 | 85 |
| `hilbert` | 22 | 18 |
| `loudness` | 18 | 47 |
| `centercut -w 256` | 19 | 35 |
| `rate 48k` | 38 | 41 |
| `rate -v 96k` | 66 | 74 |
| `rate -l 22050` | 16 | 16 |
| `rate 48001` | 168 | 177 |
| `tempo 1.2` | 51 | 22 |
| `stretch 1.3` | 6 | 11 |
| `bend` for 0.3 s | 544 | 856 |
| `dither -s -p 16` | 27 | 28 |
| `silence` | 8 | 7 |
| `vad` | 12 | 10 |
| `stat` | 6 | 8 |
| `stats` | 7 | 8 |
| `spectrogram` | 845 | 117 |
| `noiseprof` | 11 | 17 |
| `noisered` | 84 | 73 |
| `speexdsp` | 86 | 123 |

The effects with an oscillator, `loudness` and `centercut` need up to 25 ms at the start for tables. The accurate functions `libm.Sin` and `libm.Cos` make these tables. They use a series with less precision first, and calculate again only if the last bit is not sure.

The C version of `spectrogram` calculates each frequency separately if the length of a block is not a power of two, which is so for the usual size of the picture. The port changes the calculation to a convolution (the algorithm of Bluestein, in `dsp.PowerMeter`) and uses the fast transform for all lengths.

`speexdsp` has its own Fourier transform, although the transform in `dsp` is faster. The rounding errors of a different transform would change some samples.

The compressors calculate an exponential for each frame. `libm.FastExp` does this with a table of 128 powers of two. It is 3 times as fast as `math.Exp`, and a loop that Go preempts does not make it slower.

## Differences from SoX

- It is not possible to change the arguments of an effect while the chain runs, and there is no plot output (`--plot`).
- SoX has undefined results if a sample is -2^31 or if the output of some effects is too large (`softvol`, `mcompand`, and the end of `compand` with a delay). The port limits the output to the largest sample.
- `mcompand` with a delay stops SoX. The port gives an error at the start.
- `mcompand` with a frequency above half of the sample rate also gives an error at the start.
- If the last part of `fade` is longer than the sound, SoX ignores it. The port gives an error.
- `pad %length` also operates if the length of the sound is not known.
- The length that `echo`, `echos` and `downsample` announce to the subsequent effects is correct for all numbers of channels.
- The filters `shibata-A0` and `shibata-A1` of `dither` stop SoX at the rates for which they have 6, 7 or 8 coefficients. The port has these filters.
- `centercut` loses samples in SoX if the window is short and the sound is long. The port writes all samples.
- `rate` does not stop in SoX for some short sounds. If the two rates have only a small common divisor, such as 44100 Hz and 48001 Hz, SoX can also give an incorrect number of samples at the end.
- `vad` cuts frames in SoX if the size of the buffer is not a multiple of the number of channels.
- `silence` gives an error for arguments after the last one that it uses. SoX ignores them.
- `spectrogram -L -i` stops SoX with a memory error, because it calculates the range of the frequencies incorrectly. The port draws the correct picture. With `-i` and a linear axis, the port draws the same picture as SoX.
- `spectrogram -i` reads memory after the end of a list in SoX for the highest frequencies. The port uses the highest frequency that it has.
- `spectrogram` gives an error if it cannot write the picture. SoX only shows a message.
- `spectrogram -f` with a frequency that is so high that a block has less than 4 samples is an error in the port.
- `stat -d` writes 6 samples in each line. SoX also starts a new count of the samples for each buffer.
- `speexdsp -dereverb` does not reduce the reverberation, also in SoX, because the library has no code for it. The library also does not switch off a function that is not selected: it then uses a level of 24 % or an attenuation of 15 dB. The port does the same.
- `speexdsp -spf` permits a maximum of 10 million samples for each frame. Larger frames need too much memory.
- `stat -e` and `stat -h`, which measure the loudness, are not available. SoX has them only if it is built with the library libebur128.
