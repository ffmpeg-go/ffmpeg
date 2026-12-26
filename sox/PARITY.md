# Parity with SoX

The port follows sox_ng 14.9.0.1. It has 37 of 69 effects.

An effect is `done` when its output agrees with the C version. A test compares this list with the effects in the module, so update the list when you add an effect. These effects are not a part of the [FFmpeg parity report](../parity/README.md).

| Effect | Status | Package | C file | Remarks |
| --- | --- | --- | --- | --- |
| `allpass` | done | `effect/filter` | `biquads.c` |  |
| `band` | done | `effect/filter` | `biquads.c` |  |
| `bandpass` | done | `effect/filter` | `biquads.c` |  |
| `bandreject` | done | `effect/filter` | `biquads.c` |  |
| `bass` | done | `effect/filter` | `biquads.c` |  |
| `bend` | todo |  | `bend.c` |  |
| `biquad` | done | `effect/filter` | `biquads.c` |  |
| `centercut` | todo |  | `centercut.c` |  |
| `channels` | done | `effect/channel` | `remix.c` |  |
| `chorus` | todo |  | `chorus.c` |  |
| `compand` | done | `effect/level` | `compand.c` |  |
| `contrast` | done | `effect/level` | `contrast.c` |  |
| `dcshift` | done | `effect/level` | `dcshift.c` |  |
| `deemph` | done | `effect/filter` | `biquads.c` |  |
| `delay` | done | `effect/channel` | `delay.c` |  |
| `dither` | todo |  | `dither.c` |  |
| `dolbyb` | todo |  | `dolbyb.c` | Its licence is GPL 2 only. It needs its own module. |
| `dop` | todo |  | `dop.c` |  |
| `downsample` | done | `effect/edit` | `downsample.c` |  |
| `earwax` | done | `effect/channel` | `earwax.c` |  |
| `echo` | done | `effect/echo` | `echo.c` |  |
| `echos` | done | `effect/echo` | `echos.c` |  |
| `equalizer` | done | `effect/filter` | `biquads.c` |  |
| `fade` | done | `effect/edit` | `fade.c` |  |
| `fir` | todo |  | `fir.c` |  |
| `firfit` | todo |  | `firfit.c` |  |
| `flanger` | todo |  | `flanger.c` |  |
| `gain` | done | `effect/level` | `gain.c` |  |
| `highpass` | done | `effect/filter` | `biquads.c` |  |
| `hilbert` | todo |  | `hilbert.c` |  |
| `ladspa` | todo |  | `ladspa.c` | It loads plug-ins that are C libraries. |
| `loudness` | todo |  | `loudness.c` |  |
| `lowpass` | done | `effect/filter` | `biquads.c` |  |
| `mcompand` | done | `effect/level` | `mcompand.c` |  |
| `noiseprof` | todo |  | `noiseprof.c` |  |
| `noisered` | todo |  | `noisered.c` |  |
| `norm` | done | `effect/level` | `gain.c` |  |
| `oops` | done | `effect/channel` | `remix.c` |  |
| `overdrive` | done | `effect/level` | `overdrive.c` |  |
| `pad` | done | `effect/edit` | `pad.c` |  |
| `phaser` | todo |  | `phaser.c` |  |
| `pitch` | todo |  | `pitch.c` |  |
| `rate` | todo |  | `rate.c` |  |
| `remix` | done | `effect/channel` | `remix.c` |  |
| `repeat` | done | `effect/edit` | `repeat.c` |  |
| `reverb` | todo |  | `reverb.c` |  |
| `reverse` | done | `effect/edit` | `reverse.c` |  |
| `riaa` | done | `effect/filter` | `biquads.c` |  |
| `saturation` | done | `effect/level` | `saturation.c` |  |
| `sdm` | todo |  | `sdm.c` |  |
| `silence` | todo |  | `silence.c` |  |
| `sinc` | todo |  | `sinc.c` |  |
| `softvol` | done | `effect/level` | `softvol.c` |  |
| `spectrogram` | todo |  | `spectrogram.c` | It writes a PNG picture. |
| `speed` | todo |  | `speed.c` |  |
| `speexdsp` | todo |  | `speexdsp.c` | It needs the library SpeexDSP. |
| `splice` | todo |  | `splice.c` |  |
| `stat` | todo |  | `stat.c` |  |
| `stats` | todo |  | `stats.c` |  |
| `stretch` | todo |  | `stretch.c` |  |
| `swap` | done | `effect/channel` | `swap.c` |  |
| `synth` | todo |  | `synth.c` |  |
| `tempo` | todo |  | `tempo.c` |  |
| `treble` | done | `effect/filter` | `biquads.c` |  |
| `tremolo` | todo |  | `tremolo.c` |  |
| `trim` | done | `effect/edit` | `trim.c` |  |
| `upsample` | done | `effect/edit` | `upsample.c` |  |
| `vad` | todo |  | `vad.c` |  |
| `vol` | done | `effect/level` | `vol.c` |  |
