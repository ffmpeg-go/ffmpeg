// This file is part of ffmpeg-go.
//
// libSoX compander effect
//
// Written by Nick Bailey (nick@bailey-family.org.uk or n.bailey@elec.gla.ac.uk)
//
// Copyright 1999 Chris Bagwell And Nick Bailey
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Chris Bagwell And Nick Bailey are not responsible for
// the consequences of using this software.

// Ported to Go from src/compand.c in sox_ng 14.9.0.1.

package level

import (
	"errors"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "compand",
		Usage: "attack,decay{,attack,decay} [soft-knee-dB:]in-dB1[,out-dB1]{,in-dB2,out-dB2} [gain [initial-volume-dB [delay]]]",
		Gain:  true, New: newCompand})
}

// compressor changes the level of a sound. The change depends on the volume, which a follower measures for each channel
// or for all channels together.
type compressor struct {
	function  *transfer
	full      float64    // The sample for the full level.
	delay     float64    // In seconds.
	followers []follower // One for each channel, or one for all channels.
	gains     []float64  // The gain that each follower gives.
}

// follower measures the volume. Its reaction to louder and to quieter samples can have different speeds.
type follower struct {
	attack, decay float64 // First the times in seconds, then the part of a change that each sample makes.
	volume        float64
}

// update changes the volume.
//
// Parameters:
//   - level: the absolute value of the sample. 1 is the full level.
func (f *follower) update(level float64) {
	speed := f.decay
	if level > f.volume {
		speed = f.attack
	}
	f.volume += float64((level - f.volume) * speed)
}

// newCompressor reads the arguments of the effect "compand".
//
// Parameters:
//   - args: the arguments.
//   - full: the sample for the full level.
func newCompressor(args []string, full float64) (*compressor, error) {
	if len(args) < 2 || len(args) > 5 {
		return nil, effect.ErrUsage
	}
	// These are the gain, the initial volume and the delay.
	var numbers [3]float64
	for i, text := range args[2:] {
		var err error
		if numbers[i], err = effect.ParseNumber([]string{"gain", "initial volume", "delay"}[i], text); err != nil {
			return nil, err
		}
	}
	gain, volume, delay := numbers[0], numbers[1], numbers[2]
	if volume > 0 {
		return nil, errors.New("the initial volume must not be more than 0 dB")
	}
	if delay < 0 {
		return nil, errors.New("the delay must not be negative")
	}

	times := strings.Split(args[0], ",")
	if len(times)%2 != 0 {
		return nil, errors.New("each attack time must have a decay time")
	}
	c := &compressor{full: full, delay: delay}
	for i := 0; i < len(times); i += 2 {
		attack, err := parseSeconds("attack time", times[i])
		if err != nil {
			return nil, err
		}
		decay, err := parseSeconds("decay time", times[i+1])
		if err != nil {
			return nil, err
		}
		c.followers = append(c.followers, follower{attack, decay, effect.FromDecibels(volume)})
	}
	c.gains = make([]float64, len(c.followers))
	var err error
	c.function, err = parseTransfer(args[1], gain)
	return c, err
}

// parseSeconds reads a time that is not negative.
//
// Parameters:
//   - what: the name of the time, for the error.
//   - text: the text.
func parseSeconds(what, text string) (float64, error) {
	value, err := effect.ParseNumber(what, text)
	if err == nil && value < 0 {
		err = errors.New("the " + what + " must not be negative")
	}
	return value, err
}

// start changes the times to speeds.
//
// Parameters:
//   - signal: the input.
func (c *compressor) start(signal *effect.Signal) error {
	if n := len(c.followers); n > 1 && n < signal.Channels {
		return errors.New("there must be one pair of times for all channels, or one pair for each channel")
	}
	for i := range c.followers {
		f := &c.followers[i]
		for _, time := range []*float64{&f.attack, &f.decay} {
			if *time > 1/signal.Rate {
				*time = 1 - libm.Exp(-1/(signal.Rate**time))
			} else {
				*time = 1
			}
		}
	}
	return nil
}

// measure updates the followers and the gains.
//
// Parameters:
//   - frame: one sample for each channel.
func (c *compressor) measure(frame []int32) {
	if len(c.followers) == 1 {
		var peak float64
		for _, v := range frame {
			peak = max(peak, math.Abs(float64(v)))
		}
		c.followers[0].update(peak / c.full)
	} else {
		for i, v := range frame {
			c.followers[i].update(math.Abs(float64(v)) / c.full)
		}
	}
	for i := range min(len(c.followers), len(frame)) {
		c.gains[i] = c.function.gain(c.followers[i].volume)
	}
}

// apply multiplies a frame with the gains.
//
// Parameters:
//   - frame: the samples.
//   - out: the destination.
//   - clips: counts the samples that are too large.
func (c *compressor) apply(frame, out []int32, clips *int64) {
	gain := c.gains[0]
	for i, v := range frame {
		if len(c.gains) > 1 {
			gain = c.gains[i]
		}
		out[i] = effect.Truncate(float64(v)*gain, clips)
	}
}

// compand is the effect "compand". It can delay the sound, so that the volume changes before the sound does.
type compand struct {
	*compressor
	context *effect.Context
	history []int32 // The delayed samples, as a ring.
	next    int     // The position in the ring for the next frame.
	stored  int     // The number of samples in the ring.
}

// newCompand makes the effect "compand".
func newCompand(args []string) (effect.Effect, error) {
	c, err := newCompressor(args, effect.Scale)
	return &compand{compressor: c}, err
}

// Start implements [effect.Effect].
func (c *compand) Start(context *effect.Context) ([]effect.Processor, error) {
	c.context = context
	in := &context.In
	size := c.delay * in.Rate * float64(in.Channels)
	if size > math.MaxInt32 {
		return nil, errors.New("the delay is too long")
	}
	c.history = make([]int32, int(size)/in.Channels*in.Channels)
	return effect.Together(c), c.start(in)
}

// Flow implements [effect.Processor].
func (c *compand) Flow(in, out []int32) (read, written int, err error) {
	channels := c.context.In.Channels
	for n := min(len(in), len(out)); read+channels <= n; read += channels {
		frame := in[read:][:channels]
		c.measure(frame)
		if len(c.history) == 0 {
			c.apply(frame, out[written:], &c.context.Clips)
			written += channels
			continue
		}
		place := c.history[c.next:][:channels]
		if c.stored == len(c.history) {
			c.apply(place, out[written:], &c.context.Clips)
			written += channels
		} else {
			c.stored += channels
		}
		copy(place, frame)
		c.next = (c.next + channels) % len(c.history)
	}
	return read, written, nil
}

// Drain implements [effect.Drainer]. The gains stay constant.
func (c *compand) Drain(out []int32) (int, error) {
	channels, written := c.context.In.Channels, 0
	for ; c.stored > 0 && written+channels <= len(out); written += channels {
		oldest := (c.next - c.stored + len(c.history)) % len(c.history)
		c.apply(c.history[oldest:][:channels], out[written:], &c.context.Clips)
		c.stored -= channels
	}
	if c.stored == 0 {
		return written, io.EOF
	}
	return written, nil
}
