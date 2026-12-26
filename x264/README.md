# x264 for Go

This module is a port of [x264](https://www.videolan.org/developers/x264.html), the H.264 video encoder, to the Go language. H.264 is the video format that almost all phones, browsers and televisions can play. The module needs no C compiler and no separate library.

**This is not the official x264 project.** The x264 project does not make or endorse it.

## Status

The port is complete. It has all presets, tunes and profiles, and the tests compare its output with x264, byte for byte. It is as fast as x264 without its assembly code. The usual builds of x264 have this code and are approximately three times as fast.

## Try it

Build the `ffmpeg` command that includes the encoder, and convert a video:

```
GOEXPERIMENT=simd go build -o ffmpeg-gpl ./gpl/cmd/ffmpeg
./ffmpeg-gpl -i in.mov out.mp4
```

Select the quality (a smaller number is better) and the speed:

```
./ffmpeg-gpl -i in.mov -crf 18 -preset slow out.mp4
```

Make a file with a known bit rate in two passes:

```
./ffmpeg-gpl -i in.mov -b:v 2M -pass 1 -f null -
./ffmpeg-gpl -i in.mov -b:v 2M -pass 2 out.mp4
```

## Licence

The licence is the GPL, version 2 or later. A program that includes this module must follow it. The other parts of ffmpeg-go do not need this module.

H.264 can have patents in some countries. This licence does not give you rights to those patents.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
