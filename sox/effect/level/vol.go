// Copyright (c) 2000 Fabien COELHO <fabien@coelho.net>
// This source code is freely redistributable and may be used for any purpose.

// Ported to Go from src/vol.c in sox_ng 14.9.0.1.

package level

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "vol", Usage: "gain [amplitude|power|dB [limiter-gain]]", Gain: true, New: newVolume})
}

// limiter counts the samples that a simple limiter changed. An effect with a limiter embeds it.
type limiter struct {
	gain, threshold float64
	limited, total  int64
	context         *effect.Context
}

// Stop implements [effect.Stopper].
func (l *limiter) Stop() error {
	if l.limited > 0 {
		l.context.Warn("limited %d samples (%d percent)", l.limited, l.limited*100/l.total)
	}
	return nil
}

// volume is the effect "vol", which multiplies the samples with a constant.
type volume struct {
	limiter
	factor float64
}

// newVolume makes the effect "vol".
func newVolume(args []string) (effect.Effect, error) {
	if len(args) == 0 {
		return nil, effect.ErrUsage
	}
	factor, unit, ok := effect.ScanNumber(args[0])
	if !ok {
		return nil, effect.ErrUsage
	}
	args = args[1:]
	if unit == "" && len(args) > 0 {
		unit, args = args[0], args[1:]
	}
	if unit != "" {
		switch effect.FindName(unit, "amplitude", "dB", "power") {
		case 0:
		case 1:
			factor = effect.FromDecibels(factor)
		case 2: // Keep the sign, which changes the phase.
			factor = math.Copysign(math.Sqrt(math.Abs(factor)), factor)
		default:
			return nil, errors.New("the unit of the gain must be amplitude, power or dB")
		}
	}
	v := &volume{factor: factor}
	if len(args) > 1 {
		return nil, effect.ErrUsage
	}
	if len(args) == 1 {
		gain, err := effect.ParseNumber("gain of the limiter", args[0])
		if err != nil {
			return nil, err
		}
		if math.Abs(factor) < 1 || gain <= 0 || gain >= 1 {
			return nil, errors.New("the gain of the limiter must be between 0 and 1, and the volume must not decrease")
		}
		// With this value, a sample at the threshold has the same output with and without the limiter.
		v.gain, v.threshold = gain, effect.MaxSample*(1-gain)/(math.Abs(factor)-gain)
	}
	return v, nil
}

// Start implements [effect.Effect].
func (v *volume) Start(c *effect.Context) ([]effect.Processor, error) {
	if v.factor == 1 {
		return nil, nil
	}
	v.context = c
	return effect.Together(v), nil
}

// Flow implements [effect.Processor].
func (v *volume) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	in, out = in[:n], out[:n]
	if v.gain == 0 {
		for i, s := range in {
			out[i] = effect.Truncate(v.factor*float64(s), &v.context.Clips)
		}
		return n, n, nil
	}
	v.total += int64(n)
	for i, s := range in {
		sample := float64(s)
		switch {
		case sample > v.threshold:
			sample = effect.MaxSample - float64(v.gain*(effect.MaxSample-sample))
			v.limited++
		case sample < -v.threshold:
			sample = max(effect.MinSample, -(effect.MaxSample - float64(v.gain*(effect.MaxSample+sample))))
			v.limited++
		default:
			sample *= v.factor
		}
		out[i] = effect.Truncate(sample, &v.context.Clips)
	}
	return n, n, nil
}
