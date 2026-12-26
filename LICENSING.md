# Licensing

ffmpeg-go is a direct port of FFmpeg, so it has the same licences. Some decoders for subtitles and captions are ports of VLC and libbluray files that have the same licence, LGPL 2.1 or later.

| Part | Licence | Text |
| --- | --- | --- |
| Core module and tools | LGPL 2.1 or later | [LICENSE](LICENSE) |
| `gpl` module | GPL 2 or later | [gpl/LICENSE](gpl/LICENSE) |
| `sox` module | GPL 2 or later | [sox/LICENSE](sox/LICENSE) |
| `sox/dolby` module | GPL 2 only | [sox/dolby/LICENSE](sox/dolby/LICENSE) |
| `x264` module | GPL 2 or later | [x264/LICENSE](x264/LICENSE) |
| Gopher images in `branding` | CC BY 4.0 | [branding/README.md](branding/README.md#credit) |

Some files have a different, compatible licence, such as the zlib licence. The top of each such file gives its licence. The AV1 decoder is a port of dav1d and has the BSD 2-clause licence, [avcodec/dav1d/COPYING](avcodec/dav1d/COPYING).

## If you distribute a program

- **With the core module only:** you can keep your own source code closed. But Go puts all code in one program file, so you must let your users link your program again with a changed copy of this library. For example, supply your object files or your source code. Refer to section 6 of the LGPL.
- **With the `gpl`, `sox`, `sox/dolby` or `x264` module:** your full program must follow the GPL.

SoX is distributed under the GPL. Most of its source files have more permissive licences, and the ported files keep these notices.

The `sox/dolby` module does not permit a later version of the GPL. If your program uses it, the full program must follow version 2. Thus you cannot use it together with code that needs version 3. No other module imports it.

The core module never imports a GPL module.

Codecs such as H.264 and HEVC can have patents in some countries. This licence does not give you rights to those patents. For AV1, the members of the Alliance for Open Media give a patent licence with no charge, [avcodec/dav1d/PATENTS](avcodec/dav1d/PATENTS).

This page is a summary and not legal advice. The licence texts have priority.

## If you contribute

- Keep the original copyright notice in each file that you port.
- Add a line with the path of the original file and the version of FFmpeg, SoX, VLC, libbluray or dav1d.
- Put a port of a GPL file only in a GPL module.

FFmpeg marks a few files as LGPL but builds them only with `--enable-gpl`. The parity ledger puts these components in the `gpl` module, the same as FFmpeg does.
