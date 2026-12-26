// channel mixing
// Copyright (C) 2011-2013 Michael Niedermayer (michaelni@gmx.at)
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

// Ported to Go from libswresample/rematrix.c in FFmpeg 9.1.

package swresample

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// maxChannels is the largest number of channels that can have a loudspeaker.
const maxChannels = 64

// These are the numbers of the loudspeakers. Each number is a bit in the mask of a layout. The function right
// gives the loudspeaker on the other side.
const (
	frontLeft         = 0
	frontCenter       = 2
	lowFrequency      = 3
	backLeft          = 4
	centerLeft        = 6 // Between the front left and the front center.
	backCenter        = 8
	sideLeft          = 9
	topCenter         = 11
	topFrontLeft      = 12
	topFrontCenter    = 13
	topBackLeft       = 15
	topBackCenter     = 16
	downmixLeft       = 29
	lowFrequency2     = 35
	topSideLeft       = 36
	bottomFrontCenter = 38
	bottomFrontLeft   = 39
)

// These masks contain more than one loudspeaker.
const (
	maskStereo  = 0b11 << frontLeft
	maskDownmix = 0b11 << downmixLeft
)

// These are the gains that more than one rule uses.
const (
	half  = 0.5 // The square root of 1/4.
	root2 = math.Sqrt2 / 2
	root3 = 0.57735026918962576451 // The square root of 1/3.
	root6 = 0.81649658092772603273 // The square root of 2/3.
	// The square root of 3/2. It should be 3/4, but the port must agree with FFmpeg.
	rootDPLII = 1.22474487139158904909
)

// right returns the loudspeaker that is opposite to a loudspeaker on the left side.
func right(left int) int {
	if left == topFrontLeft || left == topBackLeft {
		return left + 2
	}
	return left + 1
}

// matrixBuilder calculates the gains from the layouts.
type matrixBuilder struct {
	in, out uint64 // The masks of the layouts.
	options *Options
	gains   [maxChannels][maxChannels]float64 // The gain for each output and input loudspeaker.
}

// has tells if the output has all given loudspeakers.
func (b *matrixBuilder) has(speakers ...int) bool {
	for _, s := range speakers {
		if b.out>>s&1 == 0 {
			return false
		}
	}
	return true
}

// missing tells if the input has a loudspeaker that the output does not have.
func (b *matrixBuilder) missing(speaker int) bool { return b.in&^b.out>>speaker&1 != 0 }

// pair adds the left and the right input to the left and the right output.
//
// Parameters:
//   - out, in: the loudspeakers on the left side.
//   - gain: the gain.
func (b *matrixBuilder) pair(out, in int, gain float64) {
	b.gains[out][in] += gain
	b.gains[right(out)][right(in)] += gain
}

// split adds one input to the left and the right output.
//
// Parameters:
//   - out: the output on the left side.
//   - in: the input.
//   - gain: the gain.
func (b *matrixBuilder) split(out, in int, gain float64) {
	b.gains[out][in] += float64(gain)
	b.gains[right(out)][in] += float64(gain)
}

// join adds the left and the right input to one output.
//
// Parameters:
//   - out: the output.
//   - in: the input on the left side.
//   - gain: the gain.
func (b *matrixBuilder) join(out, in int, gain float64) {
	b.gains[out][in] += float64(gain)
	b.gains[out][right(in)] += float64(gain)
}

// build applies the rules for each input loudspeaker that the output does not have.
func (b *matrixBuilder) build() {
	center, surround := float64(b.options.CenterMixLevel), float64(b.options.SurroundMixLevel)
	encoding := b.options.MatrixEncoding
	for s := range maxChannels {
		if b.in&b.out>>s&1 != 0 {
			b.gains[s][s] = 1
		}
	}
	if b.missing(frontCenter) {
		if b.in&maskStereo != 0 {
			b.split(frontLeft, frontCenter, center)
		} else {
			b.split(frontLeft, frontCenter, root2)
		}
	}
	if b.missing(frontLeft) {
		b.join(frontCenter, frontLeft, root2)
		if b.in>>frontCenter&1 != 0 {
			b.gains[frontCenter][frontCenter] = center * math.Sqrt2
		}
	}
	if b.missing(backCenter) {
		switch {
		case b.has(backLeft):
			b.split(backLeft, backCenter, root2)
		case b.has(sideLeft):
			b.split(sideLeft, backCenter, root2)
		case b.has(frontLeft) && encoding != avutil.MatrixEncodingNone:
			gain := surround
			if b.missing(backLeft) || b.missing(sideLeft) {
				gain *= root2
			}
			b.gains[frontLeft][backCenter] -= gain
			b.gains[right(frontLeft)][backCenter] += gain
		case b.has(frontLeft):
			b.split(frontLeft, backCenter, surround*root2)
		case b.has(frontCenter):
			b.gains[frontCenter][backCenter] += float64(surround * root2)
		}
	}
	if b.missing(backLeft) {
		switch {
		case b.has(backCenter):
			b.join(backCenter, backLeft, root2)
		case b.has(sideLeft):
			b.pair(sideLeft, backLeft, b.shared(sideLeft))
		default:
			b.surround(backLeft)
		}
	}
	if b.missing(sideLeft) {
		switch {
		case b.has(backLeft):
			b.pair(backLeft, sideLeft, b.shared(backLeft))
		case b.has(backCenter):
			b.join(backCenter, sideLeft, root2)
		default:
			b.surround(sideLeft)
		}
	}
	if b.missing(centerLeft) {
		if b.has(frontLeft) {
			b.pair(frontLeft, centerLeft, 1)
		} else {
			b.join(frontCenter, centerLeft, root2)
		}
	}
	b.buildHeight(center, surround)

	lfe := float64(b.options.LFEMixLevel)
	for _, s := range []int{lowFrequency, lowFrequency2} {
		switch {
		case !b.missing(s):
		case s == lowFrequency2 && b.has(lowFrequency):
			b.gains[lowFrequency][s] += root2
		case b.has(frontCenter):
			b.gains[frontCenter][s] += lfe
		default:
			b.split(frontLeft, s, lfe*root2)
		}
	}
}

// shared returns the gain for channels that go to a pair of loudspeakers.
//
// Parameters:
//   - out: the left loudspeaker of the pair. If the input also has it, the gain is smaller.
func (b *matrixBuilder) shared(out int) float64 {
	if b.in>>out&1 != 0 {
		return root2
	}
	return 1
}

// surround puts the back or side channels in the front channels.
//
// Parameters:
//   - in: the loudspeaker on the left side.
func (b *matrixBuilder) surround(in int) {
	level := float64(b.options.SurroundMixLevel)
	near := root2
	switch encoding := b.options.MatrixEncoding; {
	case !b.has(frontLeft):
		b.join(frontCenter, in, level*root2)
	case encoding == avutil.MatrixEncodingNone:
		b.pair(frontLeft, in, level)
	default:
		if encoding == avutil.MatrixEncodingDPLII {
			near = rootDPLII
		}
		b.gains[frontLeft][in] -= float64(level * near)
		b.gains[frontLeft][right(in)] -= float64(level * root2)
		b.gains[right(frontLeft)][in] += float64(level * root2)
		b.gains[right(frontLeft)][right(in)] += float64(level * near)
	}
}

// buildHeight applies the rules for the loudspeakers above and below the listener. The gains come from
// ITU-R BS.2127-1 and from the IAMF specification.
//
// Parameters:
//   - center, surround: the mix levels.
func (b *matrixBuilder) buildHeight(center, surround float64) {
	if b.missing(topFrontLeft) {
		switch {
		case b.has(topFrontCenter):
			b.join(topFrontCenter, topFrontLeft, root2)
			if b.in>>topFrontCenter&1 != 0 {
				b.gains[topFrontCenter][topFrontCenter] = center * math.Sqrt2
			}
		case b.has(frontLeft):
			b.pair(frontLeft, topFrontLeft, 1)
		default:
			b.join(frontCenter, topFrontLeft, root2)
		}
	}
	if b.missing(topFrontCenter) {
		switch {
		case b.has(topFrontLeft):
			b.split(topFrontLeft, topFrontCenter, root2)
		case b.has(frontCenter):
			b.gains[frontCenter][topFrontCenter] += 1
		default:
			b.split(frontLeft, topFrontCenter, center)
		}
	}
	if b.missing(topBackLeft) {
		switch {
		case b.has(topBackCenter):
			b.join(topBackCenter, topBackLeft, root2)
		case b.has(topFrontLeft):
			b.pair(topFrontLeft, topBackLeft, root2)
		case b.has(backLeft):
			b.pair(backLeft, topBackLeft, 1)
		case b.has(sideLeft):
			b.pair(sideLeft, topBackLeft, 1)
		case b.has(frontLeft):
			b.pair(frontLeft, topBackLeft, surround)
		default:
			b.join(frontCenter, topBackLeft, surround*root2)
		}
	}
	if b.missing(topBackCenter) {
		switch {
		case b.has(topBackLeft):
			b.split(topBackLeft, topBackCenter, root2)
		case b.has(backLeft):
			b.split(backLeft, topBackCenter, root2)
		case b.has(sideLeft):
			b.split(sideLeft, topBackCenter, root2)
		case b.has(frontLeft):
			b.split(frontLeft, topBackCenter, half)
		default:
			b.gains[frontCenter][topBackCenter] += half
		}
	}
	if b.missing(topSideLeft) {
		switch {
		case b.has(topFrontLeft, topBackCenter):
			b.pair(topFrontLeft, topSideLeft, root6)
			b.join(topBackCenter, topSideLeft, root3)
		case b.has(topFrontLeft, topBackLeft):
			b.pair(topFrontLeft, topSideLeft, root2)
			b.pair(topBackLeft, topSideLeft, root2)
		case b.has(topFrontLeft, backLeft):
			b.pair(topFrontLeft, topSideLeft, root2)
			b.pair(backLeft, topSideLeft, root2)
		case b.has(topFrontLeft, sideLeft):
			b.pair(topFrontLeft, topSideLeft, root2)
			b.pair(sideLeft, topSideLeft, root2)
		case b.has(sideLeft):
			b.pair(sideLeft, topSideLeft, 1)
		case b.has(frontLeft):
			b.pair(frontLeft, topSideLeft, surround)
			if b.has(backLeft) {
				b.pair(backLeft, topSideLeft, root2)
			}
		default:
			b.join(frontCenter, topSideLeft, surround*root2)
		}
	}
	if b.missing(topCenter) {
		// The channel goes to the front and to the back.
		front := topFrontLeft
		switch {
		case b.has(topFrontLeft, topBackLeft):
			b.split(front, topCenter, half)
			b.split(topBackLeft, topCenter, half)
		case b.has(topFrontLeft, topBackCenter):
			b.split(front, topCenter, root3)
			b.gains[topBackCenter][topCenter] += root3
		case b.has(topFrontLeft, backLeft), b.has(topFrontLeft, sideLeft), b.has(frontLeft):
			if !b.has(topFrontLeft) || !b.has(backLeft) && !b.has(sideLeft) {
				front = frontLeft
			}
			b.split(front, topCenter, half)
			if b.has(backLeft) {
				b.split(backLeft, topCenter, half)
			} else if b.has(sideLeft) {
				b.split(sideLeft, topCenter, half)
			}
		default:
			b.gains[frontCenter][topCenter] += half
		}
	}
	if b.missing(bottomFrontCenter) {
		if b.has(frontCenter) {
			b.gains[frontCenter][bottomFrontCenter] += 1
		} else {
			b.split(frontLeft, bottomFrontCenter, center)
		}
	}
	if b.missing(bottomFrontLeft) {
		switch {
		case b.has(bottomFrontCenter):
			b.join(bottomFrontCenter, bottomFrontLeft, root2)
			if b.in>>bottomFrontCenter&1 != 0 {
				b.gains[bottomFrontCenter][bottomFrontCenter] = center * math.Sqrt2
			}
		case b.has(frontLeft):
			b.pair(frontLeft, bottomFrontLeft, 1)
		default:
			b.join(frontCenter, bottomFrontLeft, root2)
		}
	}
}

// canMix returns an error if there are no rules for a layout.
//
// Parameters:
//   - l: the layout.
//   - mask: the mask of the layout after the changes in [buildMatrix].
func canMix(l avutil.ChannelLayout, mask uint64) error {
	bad := fmt.Errorf("mixing of channel layout %s: %w", l, avutil.ErrUnsupported)
	if mask&(maskStereo|1<<frontCenter) == 0 {
		return bad
	}
	for _, left := range []int{frontLeft, sideLeft, backLeft, centerLeft, topFrontLeft, topBackLeft, topSideLeft, bottomFrontLeft} {
		if mask>>left&1 != mask>>right(left)&1 {
			return bad
		}
	}
	return nil
}

// buildMatrix returns the gain for each output and input channel.
//
// Parameters:
//   - out, in: the layouts.
//   - maximum: the largest permitted sum of the gains for one output channel.
//   - o: the options.
func buildMatrix(out, in avutil.ChannelLayout, maximum float64, o *Options) ([][]float64, error) {
	if out.Mask == 0 || in.Mask == 0 {
		return nil, fmt.Errorf("mixing of channel layout %s to %s: %w", in, out, avutil.ErrUnsupported)
	}
	b := matrixBuilder{in: in.Mask, out: out.Mask, options: o}
	for _, mask := range []*uint64{&b.in, &b.out} {
		if bits.OnesCount64(*mask) == 1 {
			*mask = 1 << frontCenter // Each layout with one channel is the same as mono.
		}
	}
	// A stereo signal from a mix is the same as stereo, unless the other side also has these channels.
	if b.out == maskDownmix && b.in&maskDownmix != maskDownmix {
		b.out = maskStereo
	}
	if b.in == maskDownmix && b.out&maskDownmix != maskDownmix {
		b.in = maskStereo
	}
	if b.in != b.out {
		if err := canMix(in, b.in); err != nil {
			return nil, err
		}
		if err := canMix(out, b.out); err != nil {
			return nil, err
		}
	}
	b.build()

	matrix := make([][]float64, 0, out.Channels)
	largest := 0.0
	for o := range maxChannels {
		if b.out>>o&1 == 0 {
			continue
		}
		row, sum := make([]float64, 0, in.Channels), 0.0
		for i := range maxChannels {
			if b.in>>i&1 != 0 {
				row = append(row, b.gains[o][i])
				sum += math.Abs(b.gains[o][i])
			}
		}
		matrix = append(matrix, row)
		largest = max(largest, sum)
	}
	volume := float64(o.Volume)
	if volume < 0 {
		largest = -volume
	}
	divisor, gain := 1.0, 1.0
	if largest > maximum || volume < 0 {
		divisor = largest / maximum
	}
	if volume > 0 {
		gain = volume
	}
	for _, row := range matrix {
		for i := range row {
			row[i] = row[i] / divisor * gain
		}
	}
	return matrix, nil
}

// onlyCopies tells if each output channel is silent or is the same as one input channel.
//
// Parameters:
//   - matrix: the gain for each output and input channel.
func onlyCopies(matrix [][]float64) bool {
	for _, row := range matrix {
		sources := 0
		for _, gain := range row {
			if gain != 0 {
				sources++
			}
			if gain != 0 && gain != 1 || sources > 1 {
				return false
			}
		}
	}
	return true
}

// channelMixer applies a matrix to the samples.
type channelMixer[T sample] struct {
	rows []mixRow[T]
	clip bool // True if the sum of integer samples can be too large.
}

// mixRow calculates one output channel.
type mixRow[T sample] struct {
	channels []int     // The input channels. If there are none, the output is silent.
	mix      mixer[T]  // If nil, the output is the same as the input channel.
	sources  planes[T] // Memory for the arguments of mix.
}

// newChannelMixer makes a mixer.
//
// Parameters:
//   - a: the operations for the samples.
//   - out, in: the layouts.
//   - matrix: the gain for each output and input channel.
func newChannelMixer[T sample](a *arithmetic[T], out, in avutil.ChannelLayout, matrix [][]float64) *channelMixer[T] {
	m := &channelMixer[T]{}
	integers := make([][]int32, len(matrix))
	for o, row := range matrix {
		// Each weight also corrects the error of rounding of the weights before it.
		sum, remainder := 0, 0.0
		for _, gain := range row {
			target := float64(gain*32768) + remainder
			w := math.RoundToEven(float64(float32(target)))
			remainder += target - w
			integers[o] = append(integers[o], int32(w))
			sum += int(math.Abs(w))
		}
		m.clip = m.clip || sum > 32768
	}
	order := stereoOrder(out, in, matrix)
	for o, row := range matrix {
		var r mixRow[T]
		for i, gain := range row {
			if gain != 0 {
				r.channels = append(r.channels, i)
			}
		}
		many := len(r.channels) > 2 && order == nil
		if order != nil {
			r.channels = order[o]
		}
		if len(r.channels) > 1 || len(r.channels) == 1 && row[r.channels[0]] != 1 {
			details := mix{channels: r.channels, many: many, clip: m.clip && !many}
			for n, c := range r.channels {
				weight := integers[o][c]
				if many {
					weight = int32(math.RoundToEven(float64(float32(row[c] * 32768))))
				} else if order != nil && n < 2 {
					weight = integers[0][c] // FFmpeg calculates this part only for the left channel.
				}
				details.weights = append(details.weights, row[c])
				details.integers = append(details.integers, weight)
			}
			r.mix = a.mix(details)
			r.sources = make(planes[T], len(r.channels))
		}
		m.rows = append(m.rows, r)
	}
	return m
}

// stereoOrder returns the order of the additions for the usual conversions from surround to stereo. For
// these, FFmpeg has special functions. The result is nil for all other conversions.
//
// Parameters:
//   - out, in: the layouts.
//   - matrix: the gain for each output and input channel.
func stereoOrder(out, in avutil.ChannelLayout, matrix [][]float64) [][]int {
	if out != avutil.Stereo {
		return nil
	}
	order := [][]int{{2, 3, 0, 4}, {2, 3, 1, 5}}
	switch in.Mask {
	case 0x3f, 0x60f: // 5.1 with back or side channels.
	case 0x63f: // 7.1
		order = [][]int{{2, 3, 0, 4, 6}, {2, 3, 1, 5, 7}}
	default:
		return nil
	}
	left, right := matrix[0], matrix[1]
	if left[2] != right[2] || left[3] != right[3] {
		return nil
	}
	for i := 4; i < len(left); i += 2 {
		if left[i+1] != 0 || right[i] != 0 {
			return nil
		}
	}
	if left[1] != 0 || right[0] != 0 {
		return nil
	}
	return order
}

// apply calculates all output channels.
//
// Parameters:
//   - dst: the output. All channels already have the correct length.
//   - src: the input.
func (m *channelMixer[T]) apply(dst, src planes[T]) {
	for o := range m.rows {
		r := &m.rows[o]
		switch {
		case len(r.channels) == 0:
			clear(dst[o])
		case r.mix == nil:
			copy(dst[o], src[r.channels[0]])
		default:
			for i, c := range r.channels {
				r.sources[i] = src[c]
			}
			r.mix(dst[o], r.sources)
		}
	}
}
