# Technical information about the x264 module

The module is a port of x264, core 165, revision r3222 (commit `b35605a`). The package `libx264` is a port of the file `libavcodec/libx264.c` of FFmpeg 9.1.

## Packages

| Package | Contents |
| --- | --- |
| `x264` | The encoder. Its functions agree with the functions of the C library |
| `x264/libx264` | Registers the encoders `libx264` and `libx264rgb`, and reads the options of FFmpeg |
| `x264/internal/x264test` | Runs the C version for the tests |

To use the encoder without FFmpeg's options, do these steps:

1. Call `x264.PresetParameters`, and change the settings. `Parameters.Parse` accepts the names and values of the command `x264`.
2. Call `x264.NewEncoder`.
3. Call `Encode` for each picture. Then call it with `nil` until `Delayed` is zero.
4. Call `Close`. This also completes the file with the statistics.

## The encoder

Most types are generic for the size of a sample: `uint8` for 8 bits, and `uint16` for 10 bits. Thus one program has the two depths.

| Files | Function |
| --- | --- |
| `encoder.go`, `engine.go`, `open.go`, `threads.go` | Accept pictures, divide the work between threads, and return packets |
| `parameters.go`, `options.go`, `validate.go`, `reconfigure.go` | The settings: presets, names, limits, and changes during the encoding |
| `frame.go`, `references.go`, `weights.go` | The pictures, the lists of references, and the weights for fades |
| `lookahead.go`, `lookaheadcost.go`, `slicetype.go`, `macroblocktree.go` | Examine the next pictures, select their types, and find the blocks that later pictures use |
| `ratecontrol.go`, `rateestimate.go`, `ratebuffer.go`, `raterows.go`, `ratepasses.go`, `ratestatistics.go`, `rateoffsets.go` | Select the quantizers of the pictures, of the rows and of the macroblocks |
| `decide.go`, `analysis*.go`, `cost.go` | Select the type of each macroblock |
| `motion.go`, `motionrefine.go`, `vectors.go`, `move.go` | Find and predict the vectors, and move the blocks |
| `encode.go`, `encodechroma.go`, `predict.go`, `transform.go`, `quantize.go`, `trellis.go`, `lossless.go` | Encode a macroblock |
| `cabac.go`, `cavlc.go`, `entropy.go`, `arithmeticcoder.go`, `runtables.go` | Write the macroblocks with one of the two codes |
| `deblock.go`, `filterrow.go` | Filter the decoded pictures, and calculate the samples between the pixels |
| `sets.go`, `sliceheader.go`, `messages.go`, `units.go`, `avcintra.go` | Write the headers and the messages |
| `kernels.go`, `kernels_simd_amd64.go` | The functions that have a version with vector code |

### Threads

The two methods of x264 are available. With frame threads, which are the default, each goroutine encodes a different picture and waits until the necessary rows of its references are ready. With slice threads, the goroutines encode slices of the same picture. The number of threads changes the output, the same as in x264.

### Vector code

`kernels_simd_amd64.go` has AVX2 code for pictures with 8 bits: the comparison of blocks, the motion compensation, the weights, and the samples between the pixels. `TestKernels` compares it with the plain code. Pictures with 10 bits use only the plain code.

## Speed

The table shows the time in seconds to encode 60 frames of 640x360 pixels with one thread, on a 2.3 GHz Intel Xeon. The values for `veryfast` and `medium` are the median of three runs. The values for `slower` are from one run.

| Preset | x264 with assembly code | x264 without assembly code | Port, vector code | Port, plain Go |
| --- | ---: | ---: | ---: | ---: |
| `veryfast` | 0.25 | 1.03 | 0.94 | 1.90 |
| `medium` | 0.80 | 3.45 | 2.87 | 5.86 |
| `slower` | 2.89 | 11.2 | 9.44 | 21.8 |

## Comparison with the C version

`make test-x264` builds FFmpeg with x264 one time, and then compares the port with it. The build needs a C compiler and `git`. It took 72 seconds on 4 processor cores. The build does not use the assembly code of x264, or the compiler option `-ffast-math`. With the assembly code, x264 makes the same stream only with the option `--cpu-independent`.

The tests in `x264/libx264` compare the packets for approximately 130 groups of options, full files in the usual containers, and the statistics of several passes. They also have checksums from the C version. Thus a test without the C program is still useful.

## Differences from x264

- There is no code for OpenCL. The encoder accepts the options for OpenCL and for the instructions of the processor, but they have no effect.
- The option `cpu-independent` of x264 is always on, thus the output does not depend on the processor. The usual output of x264 with assembly code is a little different.
- The port does the calculations with fractions in the order of the C source. The usual build of x264 uses the compiler option `-ffast-math`, which lets the compiler change this order in a different way for each processor. This option changed 12 of 93 test streams, which had random options for the rate control. The build for the tests does not use it. Thus the port makes the same stream on amd64 and arm64.
- With slice threads, x264 without assembly code sometimes makes a different stream: 13 of 400 runs on a computer with a high load. The port made the same stream in all runs.
- If threads and a limit for the buffer (`-bufsize`) are used together, the output of x264 can be different each time. The output of the port can also change then.
- The command shows the warnings of x264 when the encoder starts. It does not show the other messages, such as the table with the statistics at the end.
- FFmpeg stops with a failure for gray pictures with `-flags +psnr`. The port calculates the quality of the luma.
- `libx264` does not have FFmpeg's options for programs that use its library: a copy of the decoded pictures (`-flags +recon_frame`), the time of the producer, and the hints for macroblocks that do not change.
