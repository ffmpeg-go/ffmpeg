// libSoX effect: splice audio   Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/splice.c in sox_ng 14.9.0.1.

package edit

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "splice", Usage: "[-h|-t|-q] {position(=)[,excess[,leeway]]}", New: newSplice})
}

// crossfade returns the levels of the first and the second sound at a point of a splice.
//
// Parameters:
//   - i: the number of the sample.
//   - length: the number of samples in the splice.
type crossfade func(i, length int) (first, second float64)

// halfSine keeps the sum of the levels constant.
//
// Parameters: refer to [crossfade].
func halfSine(i, length int) (first, second float64) {
	second = .5 - float64(.5*libm.Cos(float64(i)*(math.Pi/float64(length))))
	return 1 - second, second
}

// quarterSine keeps the sum of the powers constant.
//
// Parameters: refer to [crossfade].
func quarterSine(i, length int) (first, second float64) {
	angle := float64(i) * (math.Pi / 2 / float64(length))
	return libm.Cos(angle), libm.Sin(angle)
}

// linear keeps the sum of the levels constant.
//
// Parameters: refer to [crossfade].
func linear(i, length int) (first, second float64) {
	second = float64(1 / float64(length) * float64(i))
	return 1 - second, second
}

// joint is the place of one splice. The lengths are in frames.
type joint struct {
	start   int64 // The first frame that the splice reads.
	overlap int   // The length of the crossfade. It is a multiple of 8.
	search  int   // The number of positions to compare.
}

// size returns the number of frames that a splice reads.
func (j *joint) size() int { return 2*j.overlap + j.search }

// splice is the effect "splice".
type splice struct {
	texts     []string
	fade      crossfade
	hasSearch bool // The usual value for the leeway is not 0.
}

// newSplice makes the effect "splice".
func newSplice(args []string) (effect.Effect, error) {
	s := &splice{fade: halfSine, hasSearch: true}
	if len(args) > 0 {
		switch args[0] {
		case "-t":
			s.fade = linear
		case "-q":
			s.fade, s.hasSearch = quarterSine, false
		}
		if args[0] == "-t" || args[0] == "-q" || args[0] == "-h" {
			args = args[1:]
		}
	}
	s.texts = args
	for _, text := range args {
		if _, _, err := s.parse(text, 1e5); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// maxOverlap is the maximum length of a crossfade or a leeway in frames.
const maxOverlap = 1 << 26

// parse reads the argument for one splice. It returns the position and the lengths.
//
// Parameters:
//   - text: the argument.
//   - rate: the sample rate.
func (s *splice) parse(text string, rate float64) (effect.Position, joint, error) {
	overlap := int64(float64(rate*.01) + .5)
	search := int64(0)
	if s.hasSearch {
		search = overlap
	}
	position, rest, err := effect.ParsePosition(text, '=')
	for _, length := range []*int64{&overlap, &search} {
		if after, ok := strings.CutPrefix(rest, ","); ok && err == nil {
			*length, rest, err = effect.ParseSamples(after, rate)
			*length *= 2
		}
	}
	if err == nil && (rest != "" || overlap > maxOverlap || search > maxOverlap) {
		err = fmt.Errorf("the splice %q is not correct", text)
	}
	return position, joint{overlap: int(max(overlap+4, 16) &^ 7), search: int(search)}, err
}

// Start implements [effect.Effect].
func (s *splice) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Length = effect.UnknownLength
	var latest int64
	list := make([]joint, len(s.texts))
	for i, text := range s.texts {
		position, j, err := s.parse(text, c.In.Rate)
		if err != nil {
			return nil, err
		}
		start, err := position.Resolve(&c.In, latest)
		if err != nil {
			return nil, err
		}
		if start = known(start); i > 0 && start <= latest {
			return nil, fmt.Errorf("the splice %q is not after the splice before it", text)
		}
		if start < int64(j.overlap) {
			return nil, fmt.Errorf("the excess of the splice %q is longer than the sound before it", text)
		}
		j.start, latest = start-int64(j.overlap), start
		list[i] = j
	}
	if len(list) == 0 {
		return nil, nil
	}
	if c.In.Headroom != nil && !s.hasSearch {
		*c.In.Headroom *= math.Sqrt(.5)
	}
	return effect.Together(&splicer{context: c, fade: s.fade, joints: list}), nil
}

// splicer is the processor for the effect "splice". It copies the frames between the splices. For each splice, it collects
// the frames around the position, and writes the result.
type splicer struct {
	context  *effect.Context
	fade     crossfade
	joints   []joint // The splices that are not complete.
	position int64   // The number of frames that the effect read.
	buffer   []int32 // The samples for the current splice.
	ready    []int32 // The output of the last splice that is not written.
}

// Flow implements [effect.Processor].
func (s *splicer) Flow(in, out []int32) (read, written int, err error) {
	channels := s.context.In.Channels
	for {
		n := copy(out[written:], s.ready)
		written, s.ready = written+n, s.ready[n:]
		if len(s.ready) > 0 || read == len(in) {
			return read, written, nil
		}
		if len(s.joints) > 0 && s.joints[0].start == s.position {
			size := s.joints[0].size() * channels
			n := min(size-len(s.buffer), len(in)-read)
			s.buffer = append(s.buffer, in[read:][:n]...)
			read += n
			if read == len(in) {
				return read, written, nil // SoX makes the splice only if there is one more frame.
			}
			s.position += int64(size / channels)
			s.ready = s.join(&s.joints[0], channels)
			s.buffer, s.joints = s.buffer[:0], s.joints[1:]
			continue
		}
		n = min(len(in)-read, len(out)-written)
		if len(s.joints) > 0 && s.joints[0].start > s.position {
			n = int(min(int64(n), (s.joints[0].start-s.position)*int64(channels)))
		}
		if n == 0 {
			return read, written, nil
		}
		copy(out[written:], in[read:][:n])
		read, written, s.position = read+n, written+n, s.position+int64(n/channels)
	}
}

// Drain implements [effect.Drainer].
func (s *splicer) Drain(out []int32) (int, error) {
	_, n, err := s.Flow(nil, out)
	return n, err
}

// Stop implements [effect.Stopper].
func (s *splicer) Stop() error {
	if len(s.joints) > 0 {
		s.context.Warn("the sound is too short for %d splices", len(s.joints))
	}
	return nil
}

// join mixes the two parts in the buffer and returns the output.
//
// Parameters:
//   - j: the splice.
//   - channels: the number of channels.
func (s *splicer) join(j *joint, channels int) []int32 {
	first, rest := s.buffer[:j.overlap*channels], s.buffer[j.overlap*channels:]
	rest = rest[bestMatch(first, rest, j.search, channels)*channels:]
	for i := range j.overlap {
		a, b := s.fade(i, j.overlap)
		for k := i * channels; k < (i+1)*channels; k++ {
			rest[k] = effect.Round(float64(float64(first[k])*a)+float64(float64(rest[k])*b), &s.context.Clips)
		}
	}
	return rest
}

// bestMatch returns the position, in frames, where a sound is most equal to a reference.
//
// Parameters:
//   - reference: the reference.
//   - sound: the sound.
//   - search: the number of positions.
//   - channels: the number of channels.
func bestMatch(reference, sound []int32, search, channels int) int {
	best, least := 0, math.Inf(1)
	for i := range search {
		var sum float64
		for k, v := range sound[i*channels:][:len(reference)] {
			d := float64(v) - float64(reference[k])
			sum += float64(d * d)
		}
		if sum < least {
			best, least = i, sum
		}
	}
	return best
}
