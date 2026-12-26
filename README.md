# ffmpeg-go

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="branding/logo-dark.svg">
  <img src="branding/logo-light.svg" alt="ffmpeg-go logo" width="420">
</picture>

<img src="branding/gopher.svg" alt="The ffmpeg-go gopher, with headphones and a play button" width="150" align="right">

ffmpeg-go is a port of [FFmpeg](https://ffmpeg.org) to the Go language. Its goal is the full FFmpeg feature set in one program that needs no C compiler and no separate libraries.

**This is not the official FFmpeg project.** The FFmpeg project does not make or endorse it. FFmpeg is a trademark of Fabrice Bellard.

## Status

The project is at an early stage. The `ffmpeg` command converts WAV, FLAC, MP3, MP2, AAC, AC-3, E-AC-3 (Dolby Digital), DTS, Vorbis, Opus and ADPCM files, raw PCM audio and raw video. It also reads H.264, HEVC, AV1, VP9, VP8, VP6, VP3, Theora, MPEG-4 (DivX and Xvid), H.263, H.261, WMV 7, 8 and 9 (VC-1), Flash, RealVideo 1 and 2, and Motion JPEG video. It reads the editing formats ProRes, DNxHD, DNxHR, DV, Canopus HQ, FFV1, HuffYUV, Ut Video and MagicYUV. It reads older formats such as Cinepak, Indeo, Sorenson Video and QuickTime Animation, and the formats of many screen recorders. It writes MPEG-1, MPEG-2, MPEG-4, H.263, WMV, Flash, RealVideo and Motion JPEG video. It reads HE-AAC and xHE-AAC files, with their tags and cover pictures. It also reads the lossless formats ALAC, TTA, WavPack, Monkey's Audio and Dolby TrueHD in the containers below. It also reads Windows Media Audio (WMA 1, WMA 2, WMA Pro, WMA Lossless and XMA) in WAV and AVI files. It has decoders for all other sound formats that FFmpeg itself can decode, such as AMR, Speex, ATRAC, RealAudio, Musepack, TAK, aptX and the sound of many old games. The readers for some of their file types come later. It reads and writes MP4, MOV, 3GP, Matroska, WebM, Ogg, MPEG transport stream, IVF, CAF, NUT and IAMF (immersive audio) files, and copies their streams without a change. It reads FLV, AVI, raw DV and MPEG program stream (MPG and VOB) files. It also shows the contents of HEIC and AVIF pictures, and reads JPEG, PNG, GIF and BMP pictures. It converts between SRT, WebVTT and ASS subtitles, also inside MKV files. It converts the closed captions of American television (NTSC line 21 and digital captions) and teletext to subtitles. It can change the sample rate, the channels, the picture size and the colors, and it can apply filters. The `ffprobe` command shows information about these files. The decoders for other video, such as VVC, come later. The output is the same as from FFmpeg. The [parity report](parity/README.md) shows which parts of FFmpeg are complete.

The program also sends and receives live streams over TCP, UDP and encrypted (TLS) connections.

The project also includes a port of [x264](https://www.videolan.org/developers/x264.html), the H.264 encoder. The [x264 page](x264/README.md) tells you how to write H.264 video.

The project also includes a port of [SoX](https://codeberg.org/sox_ng/sox_ng), the audio tool. Almost all of its effects are ready for Go programs. The [SoX page](sox/README.md) tells you more.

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

Read a video, make its pictures smaller, and save them without compression:

```
./ffmpeg -i in.mp4 -vf scale=640:360 out.yuv
```

Write H.264 video, which almost all devices can play. This needs the command with the GPL parts:

```
GOEXPERIMENT=simd go build -o ffmpeg-gpl ./gpl/cmd/ffmpeg
./ffmpeg-gpl -i in.mov -crf 20 out.mp4
```

Send a video over the network as it plays, and receive it on a different computer:

```
./ffmpeg -re -i in.mp4 -c copy -f mpegts udp://192.168.1.20:5000
./ffmpeg -i udp://:5000 -c copy out.mkv
```

Convert subtitles to a different format:

```
./ffmpeg -i in.srt out.vtt
```

Get the closed captions from an H.264 video:

```
./ffmpeg -f lavfi -i "movie=in.ts[out0+subcc]" -map 0:1 captions.srt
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
- **Same results:** each part from FFmpeg is tested against the C version.
- **More formats:** some captions and subtitles that FFmpeg cannot read, such as TTML and EBU STL, with code from VLC.

## Licence

The licence is the same as FFmpeg's: LGPL 2.1 or later. Some optional parts use the GPL. [LICENSING.md](LICENSING.md) tells you what this means for your product.

The gopher is based on the Go gopher by [Renee French](https://reneefrench.blogspot.com/), [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). The [branding](branding/README.md) page has the logo files.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
