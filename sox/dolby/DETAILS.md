# Technical details of the noise reduction for tapes

The general rules are in [../DETAILS.md](../DETAILS.md).

## Packages

| Package | Contents |
| --- | --- |
| `dolby` | Imports all effects of this module |
| `typea` | `dolbya`, a new implementation |
| `typeb` | `dolbyb`, a port of the effect of sox_ng and of its library libdolbyb |
| `typec` | `dolbyc`, a new implementation |
| `types` | `dolbys`, a new implementation |
| `typesr` | `dolbysr`, a new implementation |
| `internal/compander` | The parts of the new implementations: filters, side paths, stages and the effect |
| `internal/tapetest` | Tests that compare a new implementation with published values |

## The effect `dolbyb`

The package simulates the parts of the electronic circuit of a cassette recorder. A side path has a filter that slides: a loud sound moves the filter to a higher frequency. The encoder adds the side path to the sound. The decoder must find the sample that the encoder would change into its input. `bracket` does this search, which stops at the accuracy of the option `-a`.

| Option | Function | Usual value |
| --- | --- | --- |
| `-d`, `-e` | Decode or encode | `-d` |
| `-t` | The adjustment of the threshold in dB, for a sound with a different level | 0 |
| `-u` | The sliding filter uses the sample rate multiplied by this number | A rate of 200 kHz or more |
| `-h` | Use the higher rate for all filters | No |
| `-a` | The accuracy of the decoder in dB, compared with one step of 16 bits | -5 |
| `-f` | The order of the filters, 1 to 4 | 4 |

All calculations use 64-bit integers. Only the design of the filters uses floating-point numbers. The samples have 16 bits, as in the C version.

### Calibration

At the start, the effect measures its own response to two sine waves, and adjusts the gain and the level of the side path. This takes up to one second. `known.go` has the results for 44.1, 48 and 96 kHz with the usual options. The test `TestKnown` calculates them again. The program keeps other results in memory until it stops.

### Comparison with the C version

`reference_test.go` compares all options with the C version. All samples are equal.

There are these differences:

- The C version writes the results of the calibration to the file `.libdolbyb` in the home directory. If it finds the results there, it uses the usual gain and not the measured gain, thus the second run gives a different sound from the first run. The port writes no file. It always gives the sound of the first run.
- The C version permits only one or two channels. The port permits all numbers of channels.

## New implementations

There is no open source code for the types other than Dolby B. These effects use the published structure of each system. The values that are not published come from a calculation that brings the response of the encoder as near as possible to published measurements.

Each system is a list of stages (`compander.Stage`). The encoder uses the stages in their order, and the decoder uses them in the opposite order. A stage adds a side path to the main path. The control of the side path depends only on the samples before the current one. Thus the output of the encoder is a linear function of the current input, and the decoder can calculate the input without a search. The two diodes that limit each side path change this function into a line with bends. The decoder finds the correct part of the line. The decoder is the exact opposite of the encoder, except for rounding errors.

| Option | Function | Usual value |
| --- | --- | --- |
| `-d`, `-e` | Decode or encode | `-d` |
| `-t` | The adjustment of the threshold in dB, for a sound with a different level | 0 |

The reference level of the tape ("Dolby level") is a sine wave with a peak 7.7 dB below full scale. This is the same as for `dolbyb`.

### The effect `dolbya`

The effect calculates the circuit of the module "Cat. No. 22". The drawing of the module gives the frequencies of the filters, the ratios of the gains and the time constants. There are four side paths:

| Band | Filter |
| --- | --- |
| 1 | Low-pass, 81 Hz |
| 2 | The input without the bands 1 and 3 |
| 3 | High-pass, 3 kHz |
| 4 | High-pass, 9.6 kHz. A sample rate of 19 kHz or less does not have this band |

In each side path, two transistors decrease the gain. The factory adjusted them, thus the drawing does not have their values. The effect uses the values for which a compressor gives the voltages of the factory test:

| Test | Output of the module | `dolbya` | Control voltage of the module | `dolbya` |
| --- | ---: | ---: | ---: | ---: |
| 2 mV | 16 to 18 mV | 16.9 mV | 0 V | 0.00 V |
| 10 mV | 55 to 63 mV | 59.1 mV | 0.4 V | 0.38 V |
| 40 mV | 67 to 77 mV | 71.9 mV | 0.6 V | 0.64 V |

The manual also has values for the complete module. The design did not use the last two values, thus they are an independent check:

| Property | Module | `dolbya` |
| --- | ---: | ---: |
| Quiet sound, 30 Hz to 5 kHz | 10 dB | 9.4 to 10.1 dB |
| Quiet sound, 15 kHz | 15 dB | 15.2 dB |
| Tone of 850 Hz at the reference level | -0.5 dB | -0.7 dB |
| Change at other frequencies at the reference level | About 0.5 dB | -0.7 to 0.6 dB |

The manual of the later Model 363 has a second test: a sine wave 24 dB below the reference level. The design did not use these values. The columns for the effect are for a sample rate of 96 kHz. At 44.1 and 48 kHz, the error at 8 kHz is up to 0.7 dB.

| Frequency | Encoder of the device | `dolbya -e` | Decoder of the device | `dolbya` |
| --- | ---: | ---: | ---: | ---: |
| 80 Hz | 5.2 dB | 5.3 dB | -8.6 dB | -8.6 dB |
| 800 Hz | 5.0 dB | 4.9 dB | -8.9 dB | -8.9 dB |
| 8 kHz | 6.9 dB | 6.7 dB | -11.3 dB | -11.1 dB |
A sudden sound at full scale becomes less than 2 dB louder, which is the limit in the manual. The manual does not give the level for this limit. At the reference level, a sudden high frequency can become 4 dB louder for approximately 1 ms.

These are the sources:

- Dolby Laboratories, *Model 361 Instruction Manual*, 1972 to 1975. The circuit description in section 10 and the tests in section 12.
- Dolby Laboratories, drawing AOC 441, *Cat. 22 Noise Reduction Module Circuit*, 1971.
- Dolby Laboratories, *Model 363 Two-Channel SR/A-Type Processor Users' Manual*, 1998, page 7-2.
- R. Dolby, US patent 3846719.

### The effect `dolbyc`

These are the stages of the encoder:

1. A filter with a notch at 20.6 kHz ("spectral skewing"). The frequency comes from the parts in the test circuit of the HA12141.
2. A stage with a sliding filter for a high level.
3. A stage with a sliding filter for a low level. Its main path has a filter that decreases high frequencies by 3 dB ("antisaturation").

`typec_test.go` compares the encoder with 49 values at 44.1, 48, 96 and 192 kHz. The mean error is 0.6 dB, and the largest error is less than 2 dB. The data sheets permit an error of 1.5 to 2 dB for an integrated circuit. These are the sources:

- Hitachi, *HA12141NT, HA12142NT, HA12170NT, HA12161FP, HA12162FP*, ADE-207-036B, 1999. The table of the electrical characteristics and the figure "Encode Boost vs. Frequency (NR-C)".
- Philips Semiconductors, *TEA0665, TEA0665T*, 1992. The table of the characteristics.
- R. Dolby, US patent 5185806, which describes a later system with a similar antisaturation filter and similar limits for the side paths.

The data sheets do not show the speed of the control. The effect uses the parts of the control circuit of Dolby B. A sudden change of the level can thus have a small error on a real tape.

### The effect `dolbys`

US patent 5185806 gives the equations of the filters, the attenuators and the time constants. These are the stages of the encoder:

1. A stage for a high level. It has a side path for high frequencies and one for low frequencies. Its main path decreases very low and very high frequencies.
2. A stage for a low level, with a side path for high frequencies.
3. The modulation control. It measures the output of the encoder and does not change it. A loud sound outside of a band decreases the sensitivity of that band. This keeps the noise reduction at the other frequencies.

A side path for high frequencies has two parts that operate together ("action substitution"): a band with a variable gain and a filter that slides. At each frequency, the output is approximately that of the part with the larger output.

The control has two integrators. Usually it changes slowly, which prevents distortion. A sudden loud sound goes to the last integrator directly. During the first 0.25 ms of such a sound, high frequencies can become up to 18 dB louder. Keep the level of the input of the encoder low enough, or the effect must clip these samples.

The patent does not give some of the gains. They come from a calculation that brings the response as near as possible to 784 points of the figures 16 and 19 in the paper of S. Cossette. The patent gives the time constants of the integrators, but not the speed of the control for sudden changes. The effect uses the time constant of Dolby B for them (0.27 ms). The levels at which this fast control starts are estimates. A sudden change of the level can thus have a small error on a real tape.

This is the mean error of the encoder, compared with the two figures:

| Test | 44.1 kHz | 48 kHz | 96 kHz |
| --- | ---: | ---: | ---: |
| One sine wave, 25 Hz to 16 kHz, -60 to 0 dB (figure 16) | 0.5 dB | 0.5 dB | 0.3 dB |
| A quiet sine wave beside a loud one (figure 19) | | 0.8 dB | 0.8 dB |

The largest error is less than 1 dB for one sine wave below 10 kHz, and less than 2 dB in the other tests. At a sample rate of 96 kHz, the filters are more accurate above 10 kHz.

These are the sources:

- R. Dolby, US patent 5185806, the preferred embodiment in the figures 17 to 21.
- S. Cossette, *A New Analog Recording Process for Use with Consumer Recording Formats*, preprint 3004 of the Audio Engineering Society, 1990.

### The effect `dolbysr`

The paper of R. Dolby from 1987 gives the block diagrams with the frequencies of the filters and the time constants. The encoder has five bands:

1. Two bands for a high level, one for high and one for low frequencies. Before them, a filter decreases very low and very high frequencies ("spectral skewing").
2. Two bands for a middle level, one for high and one for low frequencies.
3. A band for a low level, only for high frequencies.

Each band has a part with a variable gain and a filter that slides, as in `dolbys`. The last amplifier adds the sound and the bands, and decreases loud sounds at low and high frequencies ("antisaturation"). The modulation control uses the sound before this amplifier. Thus the bands are not separate stages: the complete encoder is one filter (`compander.Linear`), which the decoder reverses.

A drawing in the manual of the Model 363 gives the parts of the two filters. One resistor has a different value in the effect, because the published curves agree better with it. The paper does not give the gains. They come from a calculation that brings the response as near as possible to the figures 12 and 14 to 16, and to the values for the encoder in the manual.

This is the mean error of the encoder, compared with the figures:

| Test | 44.1 kHz | 48 kHz | 96 kHz |
| --- | ---: | ---: | ---: |
| One sine wave, 25 Hz to 16 kHz, -70 to 0 dB (figure 12) | 0.6 dB | 0.6 dB | 0.5 dB |
| A quiet sine wave beside a loud one (figures 14 to 16) | | 0.7 dB | 0.8 dB |

The largest error is less than 2 dB for one sine wave up to 10 kHz, and approximately 3 dB in the other tests. At a sample rate of 96 kHz, the filters are more accurate above 10 kHz.

The manual has a test for the service of the device: a sine wave 24 dB below the reference level. The design used the values for the encoder, but not those for the decoder. The columns for the effect are for a sample rate of 48 kHz.

| Frequency | Encoder of the device | `dolbysr -e` | Decoder of the device | `dolbysr` |
| --- | ---: | ---: | ---: | ---: |
| 80 Hz | 5.0 dB | 5.0 dB | -9.9 dB | -9.2 dB |
| 800 Hz | 9.1 dB | 9.1 dB | -17.1 dB | -16.8 dB |
| 8 kHz | 5.5 dB | 5.4 dB | -10.1 dB | -10.8 dB |

The manual permits an error of 0.3 dB for the encoder and 0.9 dB for the decoder.

The paper gives the time constants of the integrators, but not the exact speed of the control for sudden changes. The effect uses the time constant of Dolby B for them (0.27 ms). The levels at which this fast control starts are estimates. The effect does not have the slower suppressor for sudden sounds below 200 Hz. A sudden change of the level can thus have a small error on a real tape.

A sudden sound at the reference level can become up to 20 dB louder for some samples. After 1 ms, the difference is less than 7 dB. Keep the level of the input of the encoder low enough, or the effect must clip these samples.

These are the sources:

- R. Dolby, *The Spectral Recording Process*, Journal of the Audio Engineering Society, volume 35, number 3, 1987.
- Dolby Laboratories, *Model 363 Two-Channel SR/A-Type Processor Users' Manual*, 1998. The page 7-2 and the circuit of the module Cat. No. 300.
- R. Dolby, US patent 4922535.

## Speed

This table shows the time for 10 seconds of 44.1 kHz stereo audio on one core of a 2.1 GHz Intel Xeon, in milliseconds. Run `go test ./sox/dolby/... -bench .` to measure it again. SoX does not have the types other than Dolby B.

| Effect | C version | Port |
| --- | ---: | ---: |
| `dolbyb -e` | 176 | 90 |
| `dolbyb` | 278 | 266 |
| `dolbya -e` | | 118 |
| `dolbya` | | 105 |
| `dolbyc -e` | | 92 |
| `dolbyc` | | 143 |
| `dolbys -e` | | 235 |
| `dolbys` | | 230 |
| `dolbysr -e` | | 200 |
| `dolbysr` | | 270 |
