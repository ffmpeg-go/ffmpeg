# ffmpeg-go

ffmpeg-go is a port of [FFmpeg](https://ffmpeg.org) to the Go language. Its goal is the full FFmpeg feature set in one program that needs no C compiler and no separate libraries.

**This is not the official FFmpeg project.** The FFmpeg project does not make or endorse it. FFmpeg is a trademark of Fabrice Bellard.

## Status

The project is at an early stage. The `ffmpeg` command converts WAV, FLAC, MP2, AAC, AC-3 and E-AC-3 (Dolby Digital) files, raw PCM audio and raw video. It also reads MP3, HE-AAC, xHE-AAC and Vorbis files, with their tags and cover pictures. It reads and writes Ogg, Matroska, WebM, MPEG transport stream and IAMF (immersive audio) files, and copies their streams without a change. It also reads MP4 and MOV files, and shows the contents of HEIC and AVIF pictures. It can change the sample rate, the channels, the picture size and the colors, and it can apply filters. The `ffprobe` command shows information about these files. The output to MP4 files and the decoders for video such as H.264 come later. The output is the same as from FFmpeg. The [parity report](parity/README.md) shows which parts of FFmpeg are complete.

## Try it

Install [Go](https://go.dev/dl) 1.27 or later, and then build the commands:

```
GOEXPERIMENT=simd go build ./cmd/ffmpeg
GOEXPERIMENT=simd go build ./cmd/ffprobe
```

Compress a sound without a loss, convert it to 24-bit samples, or keep 10 seconds of it:

```
./ffmpeg -i in.wav out.flac
./ffmpeg -i in.wav -c:a pcm_s24le out.wav
./ffmpeg -ss 0:30 -t 10 -i in.wav out.wav
```

Make a sound louder and change its sample rate, or join two sounds:

```
./ffmpeg -i in.wav -af volume=2 -ar 48000 out.wav
./ffmpeg -i a.wav -i b.wav -filter_complex concat=v=0:a=1 out.wav
```

Show information about a file, as text or as JSON:

```
./ffprobe -show_format -show_streams in.wav
./ffprobe -show_streams -of json in.wav
```

`./ffmpeg -h` and `./ffprobe -h` show all options.

## Why use it

- **Easy to install:** one program, with nothing else to set up.
- **Easy to include:** Go programs can use only the parts that they need.
- **Same results:** each part is tested against the C version of FFmpeg.

## Licence

The licence is the same as FFmpeg's: LGPL 2.1 or later. Some optional parts use the GPL. [LICENSING.md](LICENSING.md) tells you what this means for your product.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
