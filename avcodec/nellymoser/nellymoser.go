// Nellymoser Asao decoder
// Copyright (c) 2007 a840bda5870ba11f19698ff6eb9581dfb0f95fa5,
//                    539459aeb7d425140b62a3ec7dbf6dc8e408a306, and
//                    520e17cd55896441042b14df2566a6eb610ed444
// Copyright (c) 2007 Loic Minier <lool at dooz.org>
//                    Benjamin Larsson
//
// Permission is hereby granted, free of charge, to any person obtaining a
// copy of this software and associated documentation files (the "Software"),
// to deal in the Software without restriction, including without limitation
// the rights to use, copy, modify, merge, publish, distribute, sublicense,
// and/or sell copies of the Software, and to permit persons to whom the
// Software is furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL
// THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING
// FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
// DEALINGS IN THE SOFTWARE.

// Ported to Go from libavcodec/nellymoserdec.c and libavcodec/nellymoser.c in FFmpeg 9.1.

// Package nellymoser contains the decoder for Nellymoser Asao, which Flash Video files use for speech.
package nellymoser

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	blockSize       = 64  // The number of bytes in a block.
	headerBits      = 116 // The number of bits for the levels of the bands.
	detailBits      = 198 // The number of bits for the coefficients of one transform.
	bufferSize      = 128 // The number of coefficients in a transform.
	usedSize        = 124 // The number of coefficients that are not always zero.
	bandCount       = 23
	levelsPerOctave = 2048 // The levels are logarithms with the base 2. This is their scale.
	blockSamples    = 2 * bufferSize
	mostBits        = 6 // The largest number of bits for a coefficient.
	baseFactor      = 4228
	baseShift       = 19
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "nellymoser", LongName: "Nellymoser Asao", New: newDecoder, ChannelsFromData: true})
}

// decoder decodes the blocks of a stream.
type decoder struct {
	audiodec.Base
	random       lfg.Generator
	transform    *tx.Transform[float32]
	window       [bufferSize]float32
	coefficients [bufferSize]float32
	output       [bufferSize]float32
	last         [bufferSize / 2]float32  // The second half of the last output.
	powers       [levelsPerOctave]float64 // The results that power calculated. Zero shows that there is no result.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	if stream.SampleRate <= 0 {
		return nil, audiodec.ErrHeader
	}
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat), random: lfg.New(0)}
	d.Stream.Layout = avutil.DefaultLayout(1)
	audiodsp.SineWindow(d.window[:])
	var err error
	d.transform, err = tx.New[float32](tx.MDCT, bufferSize, true, 1, 0)
	return d, err
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(func(data []byte) error {
		blocks := len(data) / blockSize
		if blocks == 0 {
			return audiodec.ErrPacket
		}
		samples := audiodec.Planes[float32](d.NewFrame(blocks * blockSamples))[0]
		for i := range blocks {
			d.decodeBlock(samples[i*blockSamples:][:blockSamples], data[i*blockSize:][:blockSize])
		}
		return nil
	}))
}

// decodeBlock decodes one block, which contains two transforms.
//
// Parameters:
//   - samples: the function writes the samples here.
//   - block: the block.
func (d *decoder) decodeBlock(samples []float32, block []byte) {
	const volume = 1.0 / (32768 * 8)
	r := bitio.NewLittleReader(block)
	var levels [bandCount]float32
	var factors [usedSize]float32
	level := float32(firstLevels[r.Bits(6)])
	start := 0
	for i, size := range bandSizes {
		if i > 0 {
			level += float32(levelChanges[r.Bits(5)])
		}
		levels[i] = level
		factor := float32(-d.power(int(level)) * volume)
		for j := start; j < start+size; j++ {
			factors[j] = factor
		}
		start += size
	}
	sizes := allocateBits(&levels)
	for i := range 2 {
		r.SetPosition(headerBits + i*detailBits)
		for j, n := range sizes {
			if n > 0 {
				d.coefficients[j] = values[1<<n-1+r.Bits(int(n))] * factors[j]
				continue
			}
			v := float32(math.Sqrt2 / 2 * float64(factors[j]))
			if d.random.Next()&1 != 0 {
				v = -v
			}
			d.coefficients[j] = v
		}
		d.transform.Real(d.output[:], d.coefficients[:], 1)
		audiodsp.Overlap.Best(samples[i*bufferSize:][:bufferSize], d.last[:], d.output[:bufferSize/2], d.window[:])
		copy(d.last[:], d.output[bufferSize/2:])
	}
}

// power returns 2 to the power of a level. The exact function is slow, thus the decoder keeps the results.
//
// Parameters:
//   - level: the level.
func (d *decoder) power(level int) float64 {
	fraction := level & (levelsPerOctave - 1)
	p := &d.powers[fraction]
	if *p == 0 {
		*p = libm.Exp2(float64(fraction) / levelsPerOctave)
	}
	return math.Ldexp(*p, (level-fraction)/levelsPerOctave)
}

// shifted returns a number times a power of two.
//
// Parameters:
//   - v: the number.
//   - n: the exponent. It can be negative.
func shifted(v int32, n int) int32 {
	if n > 0 {
		return v << n
	}
	return v >> -n
}

// normalize shifts a number to the left until it uses all bits. It returns the number and the number of bits.
//
// Parameters:
//   - v: the number.
func normalize(v int32) (result int32, shift int) {
	if v == 0 {
		return 0, 31
	}
	shift = bits.LeadingZeros32(uint32(max(v, -v))) - 1
	return v << shift, shift
}

// allocation contains the levels of the bands of a block as integers. All coefficients of a band have the same level.
type allocation struct {
	levels [bandCount]int16
	shift  int // The number of bits after the point.
}

// size returns the number of bits for one coefficient.
//
// Parameters:
//   - level: the level of the coefficient.
//   - offset: the level for which there are no bits.
func (a *allocation) size(level int16, offset int32) int32 {
	return min(max(((int32(level)-offset)>>(a.shift-1)+1)>>1, 0), mostBits)
}

// sum returns the number of bits for all coefficients.
//
// Parameters:
//   - offset: refer to [allocation.size].
func (a *allocation) sum(offset int) (sum int) {
	for i, level := range a.levels {
		sum += bandSizes[i] * int(a.size(level, int32(int16(offset))))
	}
	return sum
}

// allocateBits calculates the number of bits for each coefficient. The sum is not more than detailBits.
//
// Parameters:
//   - levels: the levels of the bands.
func allocateBits(levels *[bandCount]float32) (sizes [usedSize]int32) {
	var a allocation
	largest := int32(0)
	for _, v := range levels {
		largest = int32(max(float32(largest), v))
	}
	_, room := normalize(largest)
	shift := room - 16
	sum := int32(0)
	for i, v := range levels {
		level := int16(shifted(int32(v), shift))
		a.levels[i] = int16(3 * int32(level) >> 2)
		sum += int32(a.levels[i]) * int32(bandSizes[i])
	}
	a.shift = shift + 11
	sum, room = normalize(sum - detailBits<<a.shift)

	// The first estimate uses the mean level.
	low := int(shifted(baseFactor*(sum>>16)>>15, 31-baseShift-room))
	total := a.sum(low)
	if total != detailBits {
		low, total = a.search(low, total)
	}
	start := 0
	for i, level := range a.levels {
		n := a.size(level, int32(low))
		for j := start; j < start+bandSizes[i]; j++ {
			sizes[j] = n
		}
		start += bandSizes[i]
	}
	if total > detailBits { // The last coefficients get no bits.
		used := int32(0)
		for i := range sizes {
			sizes[i] = min(sizes[i], detailBits-used)
			used += sizes[i]
		}
	}
	return sizes
}

// search finds an offset for which the number of bits is as near as possible to detailBits. It returns the offset and the
// number of bits.
//
// Parameters:
//   - low: the first estimate.
//   - total: the number of bits for this estimate.
func (a *allocation) search(low, total int) (offset, sum int) {
	const mostSteps = 19
	difference := total - detailBits
	// The number of bits decreases almost in proportion to the offset. Make steps until the value is between two offsets.
	n := 0
	for ; max(difference, -difference) <= 16383; n++ {
		difference *= 2
	}
	step := int(shifted(int32(difference*baseFactor>>15), a.shift-baseShift-n+15))
	high, highTotal := low, total
	count := 1
	for ; count <= mostSteps; count++ {
		high, highTotal = low, total
		low += step
		total = a.sum(low)
		if (total-detailBits)*(highTotal-detailBits) <= 0 {
			break
		}
	}
	// From here, high is the offset that gives too many bits.
	lowTotal := total
	if total > detailBits {
		low, high, lowTotal, highTotal = high, low, highTotal, total
	}
	for ; total != detailBits && count <= mostSteps; count++ {
		middle := (high + low) >> 1
		if total = a.sum(middle); total > detailBits {
			high, highTotal = middle, total
		} else {
			low, lowTotal = middle, total
		}
	}
	if max(highTotal-detailBits, detailBits-highTotal) >= max(lowTotal-detailBits, detailBits-lowTotal) {
		return low, lowTotal
	}
	return high, highTotal
}
