# ffmpeg-go

ffmpeg-go is a port of [FFmpeg](https://ffmpeg.org) to the Go language. Its goal is the full FFmpeg feature set in one program that needs no C compiler and no separate libraries.

**This is not the official FFmpeg project.** The FFmpeg project does not make or endorse it. FFmpeg is a trademark of Fabrice Bellard.

## Status

The project is at its start. The first version of the `ffmpeg` command converts WAV files, raw PCM audio and raw video. Its output is the same as from FFmpeg, byte for byte. The [parity report](parity/README.md) shows which parts of FFmpeg are complete.

## Try it

Install [Go](https://go.dev/dl) 1.27 or later, and then build the command:

```
GOEXPERIMENT=simd go build ./cmd/ffmpeg
```

Convert a sound to 24-bit samples, or keep 10 seconds of it:

```
./ffmpeg -i in.wav -c:a pcm_s24le out.wav
./ffmpeg -ss 0:30 -t 10 -i in.wav out.wav
```

`./ffmpeg -h` shows all options.

## Why use it

- **Easy to install:** one program, with nothing else to set up.
- **Easy to include:** Go programs can use only the parts that they need.
- **Same results:** each part is tested against the C version of FFmpeg.

## Licence

The licence is the same as FFmpeg's: LGPL 2.1 or later. Some optional parts use the GPL. [LICENSING.md](LICENSING.md) tells you what this means for your product.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
