# Parity with SoX

The port follows sox_ng 14.9.0.1. It has 68 of 69 effects.

An effect is `done` when its output agrees with the C version. A test compares this list with the effects in the module, so update the list when you add an effect. These effects are not a part of the [FFmpeg parity report](../parity/README.md).

| Effect | Status | Package | C file | Remarks |
| --- | --- | --- | --- | --- |
| `allpass` | done | `effect/filter` | `biquads.c` |  |
| `band` | done | `effect/filter` | `biquads.c` |  |
| `bandpass` | done | `effect/filter` | `biquads.c` |  |
| `bandreject` | done | `effect/filter` | `biquads.c` |  |
| `bass` | done | `effect/filter` | `biquads.c` |  |
| `bend` | done | `effect/tempo` | `bend.c` |  |
| `biquad` | done | `effect/filter` | `biquads.c` |  |
| `centercut` | done | `effect/channel` | `centercut.c` |  |
| `channels` | done | `effect/channel` | `remix.c` |  |
| `chorus` | done | `effect/modulation` | `chorus.c` |  |
| `compand` | done | `effect/level` | `compand.c` |  |
| `contrast` | done | `effect/level` | `contrast.c` |  |
| `dcshift` | done | `effect/level` | `dcshift.c` |  |
| `deemph` | done | `effect/filter` | `biquads.c` |  |
| `delay` | done | `effect/channel` | `delay.c` |  |
| `dither` | done | `effect/dither` | `dither.c` |  |
| `dolbyb` | done | `dolby/typeb` | `dolbyb.c` | Its licence is GPL 2 only. It is in the [module for tapes](dolby/README.md). |
| `dop` | done | `effect/dither` | `dop.c` |  |
| `downsample` | done | `effect/edit` | `downsample.c` |  |
| `earwax` | done | `effect/channel` | `earwax.c` |  |
| `echo` | done | `effect/echo` | `echo.c` |  |
| `echos` | done | `effect/echo` | `echos.c` |  |
| `equalizer` | done | `effect/filter` | `biquads.c` |  |
| `fade` | done | `effect/edit` | `fade.c` |  |
| `fir` | done | `effect/filter` | `fir.c` |  |
| `firfit` | done | `effect/filter` | `firfit.c` |  |
| `flanger` | done | `effect/modulation` | `flanger.c` |  |
| `gain` | done | `effect/level` | `gain.c` |  |
| `highpass` | done | `effect/filter` | `biquads.c` |  |
| `hilbert` | done | `effect/filter` | `hilbert.c` |  |
| `ladspa` | todo |  | `ladspa.c` | It loads plug-ins that are C libraries. |
| `loudness` | done | `effect/filter` | `loudness.c` |  |
| `lowpass` | done | `effect/filter` | `biquads.c` |  |
| `mcompand` | done | `effect/level` | `mcompand.c` |  |
| `noiseprof` | done | `effect/noise` | `noiseprof.c` |  |
| `noisered` | done | `effect/noise` | `noisered.c` |  |
| `norm` | done | `effect/level` | `gain.c` |  |
| `oops` | done | `effect/channel` | `remix.c` |  |
| `overdrive` | done | `effect/level` | `overdrive.c` |  |
| `pad` | done | `effect/edit` | `pad.c` |  |
| `phaser` | done | `effect/modulation` | `phaser.c` |  |
| `pitch` | done | `effect/tempo` | `pitch.c` |  |
| `rate` | done | `effect/rate` | `rate.c` |  |
| `remix` | done | `effect/channel` | `remix.c` |  |
| `repeat` | done | `effect/edit` | `repeat.c` |  |
| `reverb` | done | `effect/echo` | `reverb.c` |  |
| `reverse` | done | `effect/edit` | `reverse.c` |  |
| `riaa` | done | `effect/filter` | `biquads.c` |  |
| `saturation` | done | `effect/level` | `saturation.c` |  |
| `sdm` | done | `effect/dither` | `sdm.c` |  |
| `silence` | done | `effect/edit` | `silence.c` |  |
| `sinc` | done | `effect/filter` | `sinc.c` |  |
| `softvol` | done | `effect/level` | `softvol.c` |  |
| `spectrogram` | done | `effect/spectrogram` | `spectrogram.c` | The test compares the pixels of the pictures. |
| `speed` | done | `effect/tempo` | `speed.c` |  |
| `speexdsp` | done | `effect/noise` | `speexdsp.c` | It includes a port of a part of the library SpeexDSP. |
| `splice` | done | `effect/edit` | `splice.c` |  |
| `stat` | done | `effect/analysis` | `stat.c` |  |
| `stats` | done | `effect/analysis` | `stats.c` |  |
| `stretch` | done | `effect/tempo` | `stretch.c` |  |
| `swap` | done | `effect/channel` | `swap.c` |  |
| `synth` | done | `effect/modulation` | `synth.c` |  |
| `tempo` | done | `effect/tempo` | `tempo.c` |  |
| `treble` | done | `effect/filter` | `biquads.c` |  |
| `tremolo` | done | `effect/modulation` | `tremolo.c` |  |
| `trim` | done | `effect/edit` | `trim.c` |  |
| `upsample` | done | `effect/edit` | `upsample.c` |  |
| `vad` | done | `effect/edit` | `vad.c` |  |
| `vol` | done | `effect/level` | `vol.c` |  |
