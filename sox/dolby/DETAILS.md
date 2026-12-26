# Technical details of the noise reduction for tapes

The general rules are in [../DETAILS.md](../DETAILS.md).

## Packages

| Package | Contents |
| --- | --- |
| `dolby` | Imports all effects of this module |
| `typeb` | `dolbyb`, a port of the effect of sox_ng and of its library libdolbyb |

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

## Speed

This table shows the time for 10 seconds of 44.1 kHz stereo audio on one core of a 2.1 GHz Intel Xeon, in milliseconds. Run `go test ./sox/dolby/typeb -bench .` to measure it again.

| Effect | C version | Port |
| --- | ---: | ---: |
| `dolbyb -e` | 176 | 90 |
| `dolbyb` | 278 | 266 |
