# SoX for Go

This module is a port of [SoX](https://codeberg.org/sox_ng/sox_ng), the audio tool, to the Go language. It adds effects to a sound: filters, echoes, reverb, volume changes, speed and pitch changes, noise reduction, cuts, fades and more. It also changes the sample rate, measures sounds, and draws their frequencies in a picture. It needs no C compiler and no separate programs.

**This is not the official SoX project.** The SoX project does not make or endorse it.

## Status

The port has 68 of the 69 effects. They give the same sound as the C version. The [list of effects](PARITY.md) shows which ones are ready. The `sox` command and the file formats come next.

## Use it in a program

Name the effects as you do on the command line of SoX:

```go
import (
	"github.com/avsuite-go/ffmpeg/sox/effect"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/all"
)

chain, err := effect.NewChain(effect.Signal{Rate: 44100, Channels: 2, Length: effect.UnknownLength}, effect.Config{})
err = chain.Add("bass", "+6")
err = chain.Add("fade", "0.5")
err = chain.Run(source, destination)
```

## Licence

The licence is the GPL, version 2 or later. A program that includes this module must follow it. The other parts of ffmpeg-go do not need this module.

The [Dolby noise reduction for tapes](dolby/README.md) is a separate module with the GPL, version 2 only.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
