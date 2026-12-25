# Technical details

The port follows FFmpeg 9.1. The C version of that release decides if the port is correct.

## Modules

One repository contains several Go modules. The file `go.work` connects them.

| Directory | Contents | Licence |
| --- | --- | --- |
| `.` | Core: all LGPL components | LGPL 2.1 or later |
| `gpl` | Components that need `--enable-gpl` in FFmpeg | GPL 2 or later |
| `x264` | Go port of x264, which registers as `libx264` | GPL 2 or later |
| `wrappers/*` | Connections to external libraries. One module for each library | Depends on the library |
| `gpu/*` | Hardware acceleration. One module for each GPU interface | LGPL 2.1 or later |
| `tools` | Programs for development and CI | LGPL 2.1 or later |

Obey these rules:

- The core module must not import another module in this repository, and must not use cgo.
- To add a module, make its `go.mod` file and add its directory to `go.work`. CI then finds it automatically.
- Core packages use the FFmpeg library names without `lib`. For example, `avutil/adler32` is the port of `libavutil/adler32.c`.

## Build and test

Install the Go version that `go.work` gives. Then use these commands:

| Command | Function |
| --- | --- |
| `make build` | Build all modules |
| `make test` | Examine and test all modules |
| `make test-reference` | Test all modules and compare them with the C version |
| `make bench` | Run the benchmarks |
| `make parity` | Update the parity report |

`make test-reference` builds the C version on the first run. This took 4 minutes on 4 processor cores. It needs a C compiler, `nasm`, and the zlib and bzip2 development files.

## Acceleration levels

| Level | How to select it |
| --- | --- |
| Go vector package | `GOEXPERIMENT=simd`. The Makefile and CI set this variable |
| Plain Go | Automatic, if the build or the processor does not support the vector code |

Go 1.27 enables its vector package only when `GOEXPERIMENT=simd` is set. If your program imports this library, set the variable in your own build. Without it, the library still operates, but it uses the slower plain Go code.

Assembly and cgo will be opt-in build tags. No component uses them now.

### Add an accelerated function

1. Write the plain Go function first. Make sure that it agrees with the C version.
2. Put it in a table from `internal/kernel`.
3. Write the vector function in a file with the build constraint `goexperiment.simd`. Add it to the table from an `init` function.
4. Use the portable `simd` package if it has the necessary operations. Then one function operates on amd64 and arm64. Use `simd/archsimd` only if it does not.
5. Test and measure all versions with the `All` method of the table.

`avutil/adler32` is a complete example. These are the median speeds of three methods for one CIF video frame of 152,064 bytes. The test used Go 1.27.5 on one core of a 2.1 GHz Intel Xeon with AVX-512.

| Method | Speed (GB/s) |
| --- | ---: |
| One byte in each step | 2.5 |
| 8 bytes in each step, as in FFmpeg (the plain Go version) | 4.7 |
| AVX2 dot products from `simd/archsimd` | 9.8 |
| Portable vectors (the vector version) | 19.1 |

## Comparison with the C version

A test calls `reftest.FFmpeg` to run the C program and get its output. The variable `FFMPEG_REFERENCE` gives the path of the program. If the variable is not set, the test is skipped. CI always sets it for these tests.

`scripts/build-reference.sh` downloads the FFmpeg source, checks its SHA-256 value and builds it. The build includes GPL parts. Use it only for tests, and do not distribute it.

## Parity ledger

`parity/components.csv` has one row for each of the 2,338 FFmpeg components.

| Column | Meaning |
| --- | --- |
| `kind`, `name` | The component, with the name from FFmpeg's `configure` script |
| `module` | The part of this repository where the port belongs |
| `builtin` | `yes` if FFmpeg on Linux needs no external library except zlib and bzip2 |
| `status` | `todo`, `in_progress` or `done` |
| `go_package` | The directory of the port. Necessary when work starts |
| `upstream_files` | The C files to port. Empty if the component uses the files of a related component |
| `upstream_deps` | Other parts of FFmpeg that the component needs |

A component is `done` when its output agrees with the C version for its FATE samples. FATE is the regression test suite of FFmpeg.

After a change to the ledger, run `make parity`. CI fails if the report does not agree with the ledger.

To move to a new FFmpeg release, build that release and run `go run ./tools/cmd/parity import SOURCE CONFIG`. `CONFIG` is the `config_components.h` file from the build. The command keeps the recorded progress.

## Continuous integration

- **Pull requests:** `tools/cmd/affected` finds the changed packages and all packages that import them. CI tests only those packages, with vector code and with plain Go code.
- **Main branch:** CI builds and tests all modules on amd64 and arm64, at both levels. It also builds them for Windows and macOS.
- **Caches:** CI keeps the Go build output and the C version of FFmpeg. It builds the C version again only when `scripts/build-reference.sh` changes.

A change to `go.work` affects all packages, because it can change the Go version.
