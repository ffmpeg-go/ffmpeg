# Licensing

ffmpeg-go is a direct port of FFmpeg, so it has the same licences.

| Part | Licence | Text |
| --- | --- | --- |
| Core module and tools | LGPL 2.1 or later | [LICENSE](LICENSE) |
| `gpl` module | GPL 2 or later | [gpl/LICENSE](gpl/LICENSE) |
| `sox` module | GPL 2 or later | [sox/LICENSE](sox/LICENSE) |
| `x264` module | GPL 2 or later | [x264/LICENSE](x264/LICENSE) |
| Gopher images in `branding` | CC BY 4.0 | [branding/README.md](branding/README.md#credit) |

Some files have a different, compatible licence, such as the zlib licence. The top of each such file gives its licence.

## If you distribute a program

- **With the core module only:** you can keep your own source code closed. But Go puts all code in one program file, so you must let your users link your program again with a changed copy of this library. For example, supply your object files or your source code. Refer to section 6 of the LGPL.
- **With the `gpl`, `sox` or `x264` module:** your full program must follow the GPL.

SoX is distributed under the GPL. Most of its source files have more permissive licences, and the ported files keep these notices.

The core module never imports a GPL module.

Codecs such as H.264 and HEVC can have patents in some countries. This licence does not give you rights to those patents.

This page is a summary and not legal advice. The licence texts have priority.

## If you contribute

- Keep the original copyright notice in each file that you port.
- Add a line with the path of the original file and the version of FFmpeg or SoX.
- Put a port of a GPL file only in a GPL module.

FFmpeg marks a few files as LGPL but builds them only with `--enable-gpl`. The parity ledger puts these components in the `gpl` module, the same as FFmpeg does.
