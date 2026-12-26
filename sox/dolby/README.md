# Noise reduction for tapes

Many tapes were recorded with Dolby noise reduction. If you play such a tape without the matching decoder, it sounds too bright and has more noise. This module decodes a digital copy of the tape. It can also encode a sound before you record it on a tape.

| Type | Effect | Usual tapes | Correctness |
| --- | --- | --- | --- |
| Dolby A | `dolbya` | Professional tapes from 1966 | New. It agrees with the manual of the original device. No test with a real tape yet |
| Dolby B | `dolbyb` | Most cassettes from 1970 | The same sound as SoX |
| Dolby C | `dolbyc` | Cassettes from good recorders from 1980 | New. It agrees with the data sheets of two integrated circuits. No test with a real tape yet |
| Dolby S | `dolbys` | Cassettes from the best recorders from 1990 | New. It agrees with the published curves of Dolby Laboratories. No test with a real tape yet |
| Dolby SR | `dolbysr` | Professional tapes from 1986 | New. It agrees with the published curves of Dolby Laboratories and with the manual of an original device. No test with a real tape yet |

**This is not a Dolby product.** Dolby Laboratories does not make or endorse it. "Dolby" is a trademark of Dolby Laboratories.

## Use it in a program

Import the module together with [SoX for Go](../README.md). The effect `dolbyb` has the same options as in SoX:

```go
import _ "github.com/avsuite-go/ffmpeg/sox/dolby"

err = chain.Add("dolbyb")       // Decode a tape.
err = chain.Add("dolbyb", "-e") // Encode before a recording.
err = chain.Add("dolbyc")       // Decode a tape with Dolby C.
err = chain.Add("dolbys")       // Decode a tape with Dolby S.
err = chain.Add("dolbya")       // Decode a professional tape with Dolby A.
err = chain.Add("dolbysr")      // Decode a professional tape with Dolby SR.
```

The level of the copy must be correct, or the decoder changes the wrong sounds. Set the level with the option `-t`.

## Licence

The licence is the GPL, **version 2 only**. You cannot use this module together with code that needs version 3. This is the reason for a separate module: the other parts of SoX for Go do not need it.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
