// The filter speechnorm, which gives speech a constant volume.
// Copyright (c) 2020 Paul B Mahol
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavfilter/af_speechnorm.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "speechnorm", Description: "Speech Normalizer.",
		Options: []string{"peak", "expansion", "compression", "threshold", "raise", "fall", "channels", "invert", "link", "rms"},
		Aliases: map[string]string{
			"p": "peak", "e": "expansion", "c": "compression", "t": "threshold", "r": "raise", "f": "fall", "h": "channels", "i": "invert",
			"l": "link", "m": "rms",
		},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &speechNormalizer{
				context: c, peak: o.Float("peak", 0.95, 0, 1), expansion: o.Float("expansion", 2, 1, 50), compression: o.Float("compression", 2, 1, 50),
				threshold: o.Float("threshold", 0, 0, 1), raise: o.Float("raise", 0.001, 0, 1), fall: o.Float("fall", 0.001, 0, 1),
				names: o.String("channels", "all"), invert: o.Bool("invert", false), link: o.Bool("link", false), rms: o.Float("rms", 0, 0, 1), last: 1,
			}, nil
		},
	})
}

// speechNormalizer changes the volume between two half waves only. Thus it causes almost no distortion.
type speechNormalizer struct {
	context                                              *avfilter.Context
	peak, expansion, compression, threshold, raise, fall float64
	rms                                                  float64
	names                                                string
	invert                                               bool // The volume increases below the threshold, not above it.
	link                                                 bool // All channels get the same gain.

	channels []speechChannel
	last     float64         // The gain at the end of the previous part, for linked channels.
	longest  int             // The largest number of samples in a half wave.
	queue    []*avutil.Frame // The frames that wait for the end of a half wave.
	ended    bool
	pts      int64

	analyze func(c *speechChannel, plane []byte)
	filter  func(frame *avutil.Frame)
}

// mostHalfWaves is the number of half waves that a channel can keep.
const mostHalfWaves = 882000

// halfWave has the properties of the samples between two changes of the sign.
type halfWave struct {
	size      int
	peak, sum float64 // The largest absolute value, and the sum of the squares.
}

// speechChannel is the state of a channel. The half waves are in a ring that grows until it has [mostHalfWaves] items.
type speechChannel struct {
	selected bool
	waves    []halfWave
	next     int // The position of the half wave after the current one.
	open     int // The position of the half wave that is not complete.
	complete int // The number of samples in the complete half waves that start at next.
	left     int // The number of samples of the current half wave that did not get a gain.
	gain     float64
	started  bool
	positive bool
}

// Negotiate implements [avfilter.Negotiator].
func (s *speechNormalizer) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(realFormats...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *speechNormalizer) ConfigureInput(in *avfilter.Link) error {
	selected, err := selectChannels(s.names, in.Layout)
	if err != nil {
		return err
	}
	s.longest = in.SampleRate / 10
	s.channels = make([]speechChannel, in.Layout.Channels)
	for i := range s.channels {
		s.channels[i] = speechChannel{selected: selected[i], waves: make([]halfWave, 1), gain: s.expansion}
	}
	if in.SampleFormat == avutil.SampleDoublePlanar {
		s.analyze, s.filter = analyzeSpeech[float64](s), filterSpeech[float64](s)
	} else {
		s.analyze, s.filter = analyzeSpeech[float32](s), filterSpeech[float32](s)
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (s *speechNormalizer) Activate() error {
	c := s.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if s.ready() {
		frame := s.queue[0]
		s.queue = s.queue[1:]
		if err := frame.MakeWritable(); err != nil {
			frame.Release()
			return err
		}
		s.filter(frame)
		s.pts = frame.PTS + avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
		return out.Push(frame)
	}
	// FFmpeg reads only a half of the frames. This has an effect on the gain of linked channels.
	for range (in.Queued() + 1) / 2 {
		frame := in.Next()
		s.queue = append(s.queue, frame)
		for i := range s.channels {
			s.analyze(&s.channels[i], frame.Data[i])
		}
	}
	if status, _ := in.Status(); status != nil {
		s.ended = true
		if len(s.queue) == 0 {
			out.Finish(status, s.pts)
			return nil
		}
	}
	if s.ready() {
		c.SetReady()
		return nil
	}
	return c.ForwardRequest()
}

// Close releases the frames.
func (s *speechNormalizer) Close() {
	for _, frame := range s.queue {
		frame.Release()
	}
}

// ready tells if the filter knows the gain for all samples of the first frame.
func (s *speechNormalizer) ready() bool {
	if len(s.queue) == 0 || s.ended {
		return len(s.queue) > 0
	}
	for i := range s.channels {
		c := &s.channels[i]
		available := c.left
		if c.next != c.open {
			available += c.complete - c.waves[c.next].size // FFmpeg does not include the next half wave.
		}
		if available < s.queue[0].Samples {
			return false
		}
	}
	return true
}

// analyzeSpeech returns the function that finds the half waves in the samples of a channel.
//
// Parameters:
//   - s: the filter.
func analyzeSpeech[F real](s *speechNormalizer) func(c *speechChannel, plane []byte) {
	const least = 1. / 32768 // A half wave with a smaller peak is a part of the next one.
	return func(c *speechChannel, plane []byte) {
		samples := avutil.View[F](plane)
		if !c.started {
			c.started, c.positive = true, samples[0] >= 0
		}
		for len(samples) > 0 {
			wave := &c.waves[c.open]
			if positive := samples[0] >= 0; positive != c.positive || wave.size > s.longest {
				same := positive == c.positive
				c.positive = positive
				if wave.peak >= least || wave.size > s.longest {
					next := halfWave{}
					if same {
						next.peak, next.sum = wave.peak, wave.sum
					}
					wave = c.append(next)
				}
			}
			peak, sum, count := F(wave.peak), F(wave.sum), 0
			for count < len(samples) && samples[count] >= 0 == c.positive {
				x := samples[count]
				peak = max(peak, x, -x)
				sum += F(x * x)
				count++
			}
			wave.peak, wave.sum = float64(peak), float64(sum)
			wave.size += count
			samples = samples[count:]
		}
	}
}

// append completes a half wave and starts the next one.
//
// Parameters:
//   - next: the first properties of the next one.
func (c *speechChannel) append(next halfWave) *halfWave {
	c.complete += c.waves[c.open].size
	if c.open++; c.open == mostHalfWaves {
		c.open = 0
	}
	if c.open == len(c.waves) {
		c.waves = append(c.waves, next)
	}
	c.waves[c.open] = next
	return &c.waves[c.open]
}

// nextGain returns the gain for a half wave.
//
// Parameters:
//   - wave: the half wave.
//   - gain: the gain of the previous one.
func (s *speechNormalizer) nextGain(wave halfWave, gain float64) float64 {
	most := min(s.expansion, s.peak/wave.peak)
	if s.rms > 0x1p-52 {
		if limit := s.rms / math.Sqrt(wave.sum/float64(wave.size)); limit <= most {
			most = limit
		}
	}
	loud := wave.peak >= s.threshold
	if s.invert {
		loud = wave.peak <= s.threshold
	}
	if loud {
		return min(most, gain+s.raise)
	}
	return min(most, max(1/s.compression, gain-s.fall))
}

// advance starts the next half wave if the current one has no more samples.
//
// Parameters:
//   - c: the channel.
func (s *speechNormalizer) advance(c *speechChannel) {
	if c.left > 0 {
		return
	}
	wave := c.waves[c.next]
	if c.next != c.open {
		c.complete -= wave.size
	}
	c.left = wave.size
	c.next = wrap(c.next+1, mostHalfWaves)
	if c.selected {
		c.gain = s.nextGain(wave, c.gain)
	} else {
		c.gain = 1
	}
}

// filterSpeech returns the function that changes the volume of a frame.
//
// Parameters:
//   - s: the filter.
func filterSpeech[F real](s *speechNormalizer) func(frame *avutil.Frame) {
	if s.link {
		return func(frame *avutil.Frame) { filterLinkedSpeech[F](s, frame) }
	}
	return func(frame *avutil.Frame) {
		eachChannel(frame, func(i int, samples []F, _ int) {
			for c := &s.channels[i]; len(samples) > 0; {
				s.advance(c)
				size := min(len(samples), c.left)
				c.left -= size
				if gain := F(c.gain); !s.context.Disabled {
					for n, x := range samples[:size] {
						samples[n] = F(x * gain)
					}
				}
				samples = samples[size:]
			}
		})
	}
}

// filterLinkedSpeech gives all channels the smallest gain.
//
// Parameters:
//   - s: the filter.
//   - frame: the frame.
func filterLinkedSpeech[F real](s *speechNormalizer, frame *avutil.Frame) {
	views, _ := channelViews[F](frame)
	for start := 0; start < frame.Samples; {
		size, gain := frame.Samples-start, F(s.expansion)
		for i := range s.channels {
			s.advance(&s.channels[i])
			size = min(size, s.channels[i].left)
		}
		for i := range s.channels {
			if s.channels[i].selected {
				gain = F(min(float64(gain), s.leastGain(&s.channels[i], size)))
			}
		}
		last := F(s.last)
		for i := range s.channels {
			s.channels[i].left -= size
			if !s.channels[i].selected || s.context.Disabled {
				continue
			}
			part := views[i][start:][:size]
			for n, x := range part {
				part[n] = F(x * (last + F((gain-last)*(F(n)/F(size)))))
			}
		}
		s.last = float64(gain)
		start += size
	}
}

// leastGain returns the smallest gain for the next samples of a channel.
//
// Parameters:
//   - c: the channel.
//   - samples: the number of samples.
func (s *speechNormalizer) leastGain(c *speechChannel, samples int) float64 {
	gain := c.gain
	least := min(s.expansion, gain)
	for i, size := c.next, c.left; size <= samples && i != c.open; i = wrap(i+1, mostHalfWaves) {
		if i >= len(c.waves) {
			// After the last half wave, FFmpeg continues with the empty part of its list.
			next := s.nextGain(halfWave{}, gain)
			if least = min(least, next); next == gain {
				i = mostHalfWaves - 1
			}
			gain = next
			continue
		}
		gain = s.nextGain(c.waves[i], gain)
		least = min(least, gain)
		size += c.waves[i].size
	}
	return least
}
