# SoX for Go

This module is a port of [SoX](https://codeberg.org/sox_ng/sox_ng), the audio tool, to the Go language. It adds effects to a sound: filters, echoes, volume changes, compressors, cuts, fades and more. It needs no C compiler and no separate programs.

**This is not the official SoX project.** The SoX project does not make or endorse it.

## Status

The port has 37 of the 69 effects. They give the same sound as the C version. The [list of effects](PARITY.md) shows which ones are ready. The effects for speed, pitch, reverb and noise come next, and the `sox` command and the file formats after that.

## Use it in a program

Name the effects as you do on the command line of SoX:

```go
import (
	"github.com/ffmpeg-go/ffmpeg/sox/effect"
	_ "github.com/ffmpeg-go/ffmpeg/sox/effect/all"
)

chain, err := effect.NewChain(effect.Signal{Rate: 44100, Channels: 2, Length: effect.UnknownLength}, effect.Config{})
err = chain.Add("bass", "+6")
err = chain.Add("fade", "0.5")
err = chain.Run(source, destination)
```

## Licence

The licence is the GPL, version 2 or later. A program that includes this module must follow it. The other parts of ffmpeg-go do not need this module.

## More information

[DETAILS.md](DETAILS.md) has the technical information for developers.
