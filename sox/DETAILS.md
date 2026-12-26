# Technical details of the SoX port

The port follows sox_ng 14.9.0.1. The C version of that release decides if the port is correct. The general rules of this repository are in [../DETAILS.md](../DETAILS.md).

## Packages

| Package | Contents |
| --- | --- |
| `effect` | The chain, the interfaces of an effect, the conversion of samples, and the syntax of numbers, times and frequencies |
| `effect/filter` | The recursive filters with one or two poles, such as `bass` and `equalizer` |
| `effect/level` | Volume, limiters, distortion and compressors |
| `effect/channel` | Mixing, exchange and delay of channels |
| `effect/edit` | Effects that remove, add, repeat or move samples |
| `effect/echo` | `echo` and `echos` |
| `effect/all` | Imports all effects |
| `internal/spool` | A list of samples in memory. A list with more than 16 million samples goes to a temporary file |
| `internal/soxtest` | Comparison with the C version |

## The chain

A sample is an `int32`, as in SoX. `effect.Chain` moves the samples through the effects in the same order as the function `sox_flow_effects`. The result thus agrees with the C version for all sizes of the buffers.

`Descriptor.New` reads the arguments. `Effect.Start` gets the properties of the input, sets the properties of the output, and makes the processors:

- One processor for each channel, if the channels are independent.
- One processor for all channels, if the effect mixes them. It always gets full frames.
- No processor, if the effect does not change the sound with these arguments.

A processor can also have the method `Drain` to write samples after the end of the input, and the method `Stop` to release its files.

### Add an effect

1. Find the group of the effect, and port the C file to a file in that package. Keep the copyright notice.
2. Call `effect.Register` in an `init` function. Set `Gain` if the C version has the flag `SOX_EFF_GAIN`.
3. If the C version has the flag `SOX_EFF_MODIFY`, copy the precision from the input to the output.
4. Add comparisons to `reference_test.go` in the package, with all options of the effect.
5. Add incorrect arguments and an example to `effect/all/all_test.go`.
6. Change the row in [PARITY.md](PARITY.md).

## Comparison with the C version

Run `make test-sox`. The first run downloads the source of sox_ng and builds it in 20 seconds. It needs a C compiler, `autoconf`, `automake`, `libtool` and the development files of `libgsm`. The variable `SOX_REFERENCE` gives the path of the program. If it is not set, the tests are skipped. CI always sets it.

`soxtest.Compare` sends the same sound through the port and the C version. It compares each sample, the number of samples, and the number of samples that were too large. The sound has quiet and loud parts, tones, noise, silence and the largest samples. The samples have 32 bits, and must be equal. Some effects have a tolerance of one step because the functions of the C library round differently:

| Effect | Tolerance in steps of 2^-31 |
| --- | ---: |
| `compand`, `riaa` at 96 kHz, `fade l` | 1 |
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

The compressors calculate an exponential for each frame. `libm.FastExp` does this with a table of 128 powers of two. It is 3 times as fast as `math.Exp`, and a loop that Go preempts does not make it slower.

## Differences from SoX

- It is not possible to change the arguments of an effect while the chain runs, and there is no plot output (`--plot`).
- SoX has undefined results if a sample is -2^31 or if the output of some effects is too large (`softvol`, `mcompand`, and the end of `compand` with a delay). The port limits the output to the largest sample.
- `mcompand` with a delay stops SoX. The port gives an error at the start.
- `mcompand` with a frequency above half of the sample rate also gives an error at the start.
- If the last part of `fade` is longer than the sound, SoX ignores it. The port gives an error.
- `pad %length` also operates if the length of the sound is not known.
- The length that `echo`, `echos` and `downsample` announce to the subsequent effects is correct for all numbers of channels.
