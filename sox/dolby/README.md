# Noise reduction for tapes

Many cassette tapes were recorded with Dolby B noise reduction. If you play such a tape without the matching decoder, it sounds too bright and has more noise. This module decodes a digital copy of the tape. It can also encode a sound before you record it on a tape.

**This is not a Dolby product.** Dolby Laboratories does not make or endorse it. "Dolby" is a trademark of Dolby Laboratories.

## Use it in a program

Import the module together with [SoX for Go](../README.md). The effect has the same name and the same options as in SoX:

```go
import _ "github.com/ffmpeg-go/ffmpeg/sox/dolby"

err = chain.Add("dolbyb")       // Decode a tape.
err = chain.Add("dolbyb", "-e") // Encode before a recording.
```

The level of the copy must be correct, or the decoder changes the wrong sounds. Set the level with the option `-t`.

## Licence

The licence is the GPL, **version 2 only**. You cannot use this module together with code that needs version 3. This is the reason for a separate module: the other parts of SoX for Go do not need it.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
