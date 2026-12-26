// Rate control
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ratecontrol.c in FFmpeg 9.1.

package mpegenc

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// maxLambda is the largest Lagrange factor.
const maxLambda = 256*lambdaScale - 1

// pictureKinds is the number of the types of pictures, plus one.
const pictureKinds = 4

// kindIndex returns the number of a type of picture in FFmpeg. The numbers are in the statistics file.
//
// Parameters:
//   - kind: the type.
func kindIndex(kind avutil.PictureType) int { return strings.IndexByte("?IPB", byte(kind)) }

// predictor estimates the size of a picture from its details.
type predictor struct{ factor, count float64 }

// predict returns the number of bits.
//
// Parameters:
//   - q: the quantizer.
//   - noise: the deviation of the pixels.
func (p *predictor) predict(q, noise float64) float64 {
	return float64(p.factor*noise) / float64(q*p.count)
}

// update changes the predictor after the encoder has made a picture.
//
// Parameters:
//   - q, noise: refer to [predictor.predict].
//   - size: the number of bits of the picture.
func (p *predictor) update(q, noise, size float64) {
	if noise < 10 {
		return
	}
	p.count = float64(p.count*0.4) + 1
	p.factor = float64(p.factor*0.4) + float64(size*q)/(noise+1)
}

// rateEntry has the numbers of one picture. They come from the first pass, or from an estimate.
type rateEntry struct {
	kind                             int // Refer to [kindIndex].
	scale                            float32
	intraCount                       int
	forwardCode, backwardCode        int
	vectorBits, intraBits, interBits int
	otherBits, headerBits            int
	expectedBits                     uint64
	newScale                         float32
	differenceSum, varianceSum       int64
}

// size returns the number of bits for the coefficients if the quantizer is 1.
func (r *rateEntry) size() float64 { return float64(r.scale) * float64(r.intraBits+r.interBits+1) }

// setTexture divides an estimate of the size into its parts.
//
// Parameters:
//   - bits: the size.
//   - intra: true if all bits are for intra macroblocks.
//   - macroblocks: the number of macroblocks.
func (r *rateEntry) setTexture(bits float64, intra bool, macroblocks int) {
	if intra {
		r.intraCount, r.intraBits, r.interBits, r.vectorBits = macroblocks, int(bits), 0, 0
	} else {
		r.intraCount, r.intraBits, r.interBits, r.vectorBits = 0, 0, int(bits*0.9), int(bits*0.1)
	}
}

// rateOptions has the options of the rate control.
type rateOptions struct {
	bitRate, largest, smallest int64 // In bits for each second.
	tolerance                  int   // The permitted difference in bits.
	buffer, initialBuffer      int   // The size of the buffer of the decoder in bits, and the bits in it at the start.
	compression, blur          float32
	maxDifference              int
	intraFactor, intraOffset   float32 // The quantizer of an I-picture compared with a P-picture.
	bFactor, bOffset           float32
	bufferUse, overflowUse     float32
	squash                     float32
	modulation                 float32
	modulationPeriod           int
	complexity                 float32
	aggressivity               float32
	equation                   string
	lowest, highest            int // The limits of the Lagrange factor.
	blockLowest, blockHighest  int
	luma, dark                 float32 // These factors change the quantizer of each macroblock.
	temporal, spatial, inter   float32
	border                     float32
	statistics                 string // The statistics of the first pass.
}

// isAdaptive tells if the encoder must select the quantizer of each macroblock.
func (o *rateOptions) isAdaptive() bool {
	return o.luma != 0 || o.dark != 0 || o.temporal != 0 || o.spatial != 0 || o.inter != 0 || o.border != 0
}

// rateControl selects the quantizer of each picture.
type rateControl struct {
	*encoder
	rates *rateOptions
	rate  float64 // The number of pictures for each second.

	entries     []rateEntry
	buffer      float64 // The number of bits in the buffer of the decoder.
	predictors  [pictureKinds]predictor
	recentSum   float64 // The sum of the last quantizers and their number. Older quantizers have less weight.
	recentCount float64
	equationSum float64 // The sum of the results of the equation.
	wantedBits  float64
	lastScale   float64
	lastScales  [pictureKinds]float64
	lastKind    int // The type of the last picture that is not a B-picture.

	lastDifferenceSum, lastVarianceSum int64

	intraSums, interSums [pictureKinds]uint64 // The size of the coefficients multiplied by the quantizer.
	counts               [pictureKinds]int
	equation             *eval.Expression
}

// newRateControl prepares the rate control.
//
// Parameters:
//   - e: the encoder.
//   - o: the options.
func newRateControl(e *encoder, o *rateOptions) (*rateControl, error) {
	r := &rateControl{encoder: e, rates: o, rate: e.frameRate.Float()}
	if o.bufferUse == 0 && o.buffer != 0 {
		o.bufferUse = 1
		if o.largest != 0 {
			o.bufferUse = min(max(float32(float64(o.largest)/float64(float64(o.buffer)*r.rate)), 1.0/3), 1)
		}
	}
	var err error
	r.equation, err = eval.Parse(o.equation, []string{
		"PI", "E", "iTex", "pTex", "tex", "mv", "fCode", "iCount", "mcVar", "var", "isI", "isP", "isB", "avgQP", "qComp",
		"avgIITex", "avgPITex", "avgPPTex", "avgBPTex", "avgTex",
	}, eval.Function{Name: "bits2qp", Parameters: 1, Call: convertSize},
		eval.Function{Name: "qp2bits", Parameters: 1, Call: convertSize})
	if err != nil {
		return nil, fmt.Errorf("rc_eq %q: %w", o.equation, err)
	}
	for i := range pictureKinds {
		r.predictors[i] = predictor{factor: qpToLambda * 7, count: 1}
		r.intraSums[i], r.interSums[i], r.counts[i] = 1, 1, 1
		r.lastScales[i] = qpToLambda * 5
	}
	if r.buffer = float64(o.initialBuffer); r.buffer == 0 {
		r.buffer = float64(o.buffer * 3 / 4)
	}
	if e.options.flags.Has(avcodec.FlagSecondPass) {
		if err := r.readStatistics(); err != nil {
			return nil, err
		}
		return r, r.planPictures()
	}
	r.recentSum, r.recentCount, r.equationSum, r.wantedBits = 0.001, 0.001, 0.001, 0.001
	if o.blur > 1 {
		return nil, errors.New("qblur too large")
	}
	if o.complexity != 0 {
		return r, r.simulate()
	}
	return r, nil
}

// convertSize converts a number of bits to a quantizer, or a quantizer to a number of bits.
//
// Parameters:
//   - entry: the picture, which is a *rateEntry.
//   - v: the value to convert.
func convertSize(entry any, v, _ float64) float64 { return entry.(*rateEntry).size() / v }

// simulate starts the rate control as if it had encoded pictures with the complexity that the user gives.
func (r *rateControl) simulate() error {
	for i := range 60 * 30 {
		macroblocks := r.mbCount
		bits := float64(float64(r.rates.complexity)*(float64(i)/10000+1)) * float64(macroblocks)
		entry := rateEntry{
			kind: 2, scale: qpToLambda * 2, forwardCode: 2, backwardCode: 1, otherBits: 1,
			differenceSum: int64(bits * float64(macroblocks) / 100000), varianceSum: int64(macroblocks),
		}
		if i%((r.options.pictureGroup+3)/4) == 0 {
			entry.kind = 1
		} else if i%(r.options.bPictures+1) != 0 {
			entry.kind = 3
		}
		entry.setTexture(bits, false, macroblocks)
		r.addEntry(&entry)
		if _, err := r.estimate(&entry, r.wantedBits/r.equationSum); err != nil {
			return err
		}
		r.wantedBits += float64(r.rates.bitRate) / r.rate
	}
	return nil
}

// addEntry adds the size of a picture to the sums.
//
// Parameters:
//   - entry: the picture.
func (r *rateControl) addEntry(entry *rateEntry) {
	add := func(sum *uint64, bits int) { *sum = uint64(float32(*sum) + float32(float32(bits)*entry.scale)) }
	add(&r.intraSums[entry.kind], entry.intraBits)
	add(&r.interSums[entry.kind], entry.interBits)
	r.counts[entry.kind]++
}

// readStatistics reads the results of the first pass.
func (r *rateControl) readStatistics() error {
	lines := strings.Split(r.rates.statistics, ";")
	lines = lines[:len(lines)-1]
	r.entries = make([]rateEntry, len(lines)+r.options.bPictures)
	if len(r.entries) == 0 {
		return errors.New("the statistics of the first pass are missing")
	}
	for i := range r.entries {
		r.entries[i] = rateEntry{
			kind: 2, scale: qpToLambda * 2, newScale: qpToLambda * 2, otherBits: r.mbCount + 10, varianceSum: int64(r.mbCount) * 100,
		}
	}
	for i, line := range lines {
		var in, out int
		var v rateEntry
		count, _ := fmt.Sscanf(strings.TrimSpace(line),
			"in:%d out:%d type:%d q:%g itex:%d ptex:%d mv:%d misc:%d fcode:%d bcode:%d mc-var:%d var:%d icount:%d hbits:%d",
			&in, &out, &v.kind, &v.scale, &v.intraBits, &v.interBits, &v.vectorBits, &v.otherBits,
			&v.forwardCode, &v.backwardCode, &v.differenceSum, &v.varianceSum, &v.intraCount, &v.headerBits)
		if count != 14 || in < 0 || in >= len(r.entries) {
			return fmt.Errorf("statistics are damaged at line %d, parser out=%d", i, max(count-1, 0))
		}
		if v.kind < 1 || v.kind > 3 {
			return fmt.Errorf("invalid picture type %d at line %d", v.kind, i)
		}
		if uint(v.forwardCode) > maxCode || uint(v.backwardCode) > maxCode {
			return fmt.Errorf("invalid fcode %d / bcode %d at line %d", v.forwardCode, v.backwardCode, i)
		}
		v.newScale = qpToLambda * 2
		r.entries[in] = v
	}
	return nil
}

// planPictures selects the quantizer of all pictures from the statistics of the first pass.
func (r *rateControl) planPictures() error {
	fixedBits := uint64(0) // The bits that do not change with the quantizer.
	for i := range r.entries {
		r.addEntry(&r.entries[i])
		fixedBits += uint64(r.entries[i].vectorBits + r.entries[i].otherBits)
	}
	available := uint64(avutil.Rescale(r.rates.bitRate*int64(len(r.entries)), int64(r.frameRate.Den), int64(r.frameRate.Num), avutil.RoundNearest))
	if available < fixedBits {
		return errors.New("requested bitrate is too low")
	}

	// Each step adds one bit to the precision of the factor.
	factor, expected, tooLarge := 0.0, 0.0, 0
	scales := make([]float64, len(r.entries))
	for step := 256.0 * 256; step > 0.0000001; step *= 0.5 {
		factor += step
		r.buffer = float64(r.rates.buffer / 2)
		for i := range r.entries {
			entry := &r.entries[i]
			var err error
			if scales[i], err = r.estimate(entry, factor); err != nil {
				return err
			}
			r.lastScales[entry.kind] = scales[i]
		}
		for i := max(0, len(scales)-300); i < len(scales); i++ {
			scales[i] = r.limitDifference(r.entries[i].kind, scales[i])
		}
		for i := len(scales) - 1; i >= 0; i-- {
			scales[i] = r.limitDifference(r.entries[i].kind, scales[i])
		}
		expected = 0
		for i, scale := range r.blurScales(scales) {
			entry := &r.entries[i]
			entry.newScale = float32(r.protectBuffer(entry, scale, i))
			bits := entry.size()/float64(entry.newScale) + float64(entry.vectorBits) + float64(entry.otherBits)
			bits += float64(8 * r.updateBuffer(int(bits)))
			entry.expectedBits = uint64(expected)
			expected += bits
		}
		if expected > float64(available) {
			factor -= step
			tooLarge++
		}
	}
	switch {
	case tooLarge == 0:
		r.warn("Using all of requested bitrate is not necessary for this video with these parameters.")
	case tooLarge == 40:
		return errors.New("bitrate too low for this video with these parameters")
	case math.Abs(expected/float64(available)-1) > 0.01:
		return errors.New("2pass curve failed to converge")
	}
	return nil
}

// blurScales makes the changes of the quantizer smoother.
//
// Parameters:
//   - scales: the quantizer of each picture.
func (r *rateControl) blurScales(scales []float64) []float64 {
	blurred := make([]float64, len(scales))
	blur := r.rates.blur
	size := int(blur*4) | 1
	for i := range scales {
		sum, weights := 0.0, 0.0
		for j := max(i-size/2, 0); j < min(i+size-size/2, len(scales)); j++ {
			if r.entries[i].kind != r.entries[j].kind {
				continue
			}
			weight := 1.0
			if d := float64(j - i); blur != 0 {
				weight = libm.Exp(-d * d / float64(blur*blur))
			}
			sum += float64(scales[j] * weight)
			weights += weight
		}
		blurred[i] = sum / weights
	}
	return blurred
}

// estimate selects a quantizer for a picture with the equation of the user.
//
// Parameters:
//   - entry: the picture.
//   - factor: the factor for the number of bits.
func (r *rateControl) estimate(entry *rateEntry, factor float64) (float64, error) {
	o, count, scale := r.rates, float64(r.mbCount), entry.scale
	average := func(sum uint64, kind int) float64 { return float64(sum) / float64(r.counts[kind]) }
	code := float64(entry.forwardCode)
	is := [pictureKinds]float64{}
	is[entry.kind] = 1
	if entry.kind == 3 {
		code = float64(entry.forwardCode+entry.backwardCode) * 0.5
	}
	bits := r.equation.EvalWith([]float64{
		math.Pi, math.E,
		float64(float32(entry.intraBits) * scale), float64(float32(entry.interBits) * scale),
		float64(entry.intraBits+entry.interBits) * float64(scale),
		float64(entry.vectorBits) / count, code, float64(entry.intraCount) / count,
		float64(entry.differenceSum) / count, float64(entry.varianceSum) / count,
		is[1], is[2], is[3],
		average(1, entry.kind), float64(o.compression),
		average(r.intraSums[1], 1), average(r.intraSums[2], 2), average(r.interSums[2], 2), average(r.interSums[3], 3),
		average(r.intraSums[entry.kind]+r.interSums[entry.kind], entry.kind),
	}, entry)
	if math.IsNaN(bits) {
		return 0, fmt.Errorf("Error evaluating rc_eq %q", o.equation)
	}
	r.equationSum += bits
	bits = max(float64(bits*factor), 0) + 1
	q := entry.size() / bits
	if entry.kind == 1 && o.intraFactor < 0 {
		q = float64(-q*float64(o.intraFactor)) + float64(o.intraOffset)
	} else if entry.kind == 3 && o.bFactor < 0 {
		q = float64(-q*float64(o.bFactor)) + float64(o.bOffset)
	}
	return max(q, 1), nil
}

// limitDifference limits the change of the quantizer between two pictures.
//
// Parameters:
//   - kind: the type of the picture. Refer to [kindIndex].
//   - q: the quantizer.
func (r *rateControl) limitDifference(kind int, q float64) float64 {
	o := r.rates
	if kind == 1 && (o.intraFactor > 0 || r.lastKind == 2) {
		q = float64(r.lastScales[2]*math.Abs(float64(o.intraFactor))) + float64(o.intraOffset)
	} else if kind == 3 && o.bFactor > 0 {
		q = float64(r.lastScales[r.lastKind]*float64(o.bFactor)) + float64(o.bOffset)
	}
	q = max(q, 1)
	if r.lastKind == kind || kind != 1 {
		last, limit := r.lastScales[kind], float64(qpToLambda*o.maxDifference)
		if q > last+limit {
			q = last + limit
		} else if q < last-limit {
			q = last - limit
		}
	}
	r.lastScales[kind] = q
	if kind != 3 {
		r.lastKind = kind
	}
	return q
}

// limits returns the smallest and the largest quantizer.
//
// Parameters:
//   - kind: the type of the picture. Refer to [kindIndex].
func (r *rateControl) limits(kind int) (low, high int) {
	o := r.rates
	low, high = o.lowest, o.highest
	convert := func(v int, factor, offset float32) int {
		return int(float64(float32(float32(v)*max(factor, -factor))+offset) + 0.5)
	}
	switch kind {
	case 3:
		low, high = convert(low, o.bFactor, o.bOffset), convert(high, o.bFactor, o.bOffset)
	case 1:
		low, high = convert(low, o.intraFactor, o.intraOffset), convert(high, o.intraFactor, o.intraOffset)
	}
	low = min(max(low, 1), maxLambda)
	return low, max(min(max(high, 1), maxLambda), low)
}

// protectBuffer changes a quantizer if the buffer of the decoder is almost empty or almost full.
//
// Parameters:
//   - entry: the picture.
//   - q: the quantizer.
//   - number: the number of the picture.
func (r *rateControl) protectBuffer(entry *rateEntry, q float64, number int) float64 {
	o := r.rates
	low, high := r.limits(entry.kind)
	if o.modulationPeriod != 0 && number%o.modulationPeriod == 0 && entry.kind == 2 {
		q *= float64(o.modulation)
	}
	if size := float64(o.buffer); size != 0 {
		factor := func(level float64) float64 {
			return libm.Pow(min(max(2*level/size, 0.0001), 1), 1/float64(o.aggressivity))
		}
		if smallest := float64(o.smallest) / r.rate; smallest != 0 {
			q *= factor(size - r.buffer)
			q = min(q, entry.size()/max(float64((smallest-size+r.buffer)*float64(o.overflowUse)), 1))
		}
		if o.largest != 0 {
			q /= factor(r.buffer)
			q = max(q, entry.size()/max(float64(r.buffer*float64(o.bufferUse)), 1))
		}
	}
	if o.squash == 0 || low == high {
		return min(max(q, float64(low)), float64(high))
	}
	start := libm.Log(float64(low))
	size := libm.Log(float64(high)) - start
	q = (libm.Log(q)-start)/size - 0.5
	q = 1 / (1 + libm.Exp(q*-4))
	return libm.Exp(float64(q*size) + start)
}

// updateBuffer updates the level of the buffer of the decoder after a picture.
//
// Parameters:
//   - size: the number of bits of the picture.
//
// It returns the number of bytes that the encoder must add to the picture.
func (r *rateControl) updateBuffer(size int) (stuffing int) {
	o := r.rates
	if o.buffer == 0 {
		return 0
	}
	smallest, largest := float64(o.smallest)/r.rate, float64(o.largest)/r.rate
	if r.buffer -= float64(size); r.buffer < 0 {
		r.warn("rc buffer underflow")
		if float64(size) > largest && r.base.qscale == r.options.largestQuantizer {
			r.warn("max bitrate possibly too small or try trellis with large lmax or increase qmax")
		}
		r.buffer = 0
	}
	left := int(float64(o.buffer) - r.buffer - 1)
	r.buffer += float64(min(max(left, int(smallest)), int(largest)))
	if excess := r.buffer - float64(o.buffer); excess > 0 {
		stuffing = int(math.Ceil(excess / 8))
		if r.isMPEG4 {
			stuffing = max(stuffing, 4)
		}
		r.buffer -= float64(8 * stuffing)
	}
	return stuffing
}

// selectScale selects the Lagrange factor for the current picture.
//
// Parameters:
//   - isEstimate: true if the encoder calls the function again for the same picture.
func (r *rateControl) selectScale(isEstimate bool) (int, error) {
	o, kind := r.rates, kindIndex(r.kind)
	hasStatistics := r.entries != nil
	if r.pictureNumber > 2 && !isEstimate {
		last := r.lastDifferenceSum
		if r.lastPictureKind == avutil.PictureI {
			last = r.lastVarianceSum
		}
		r.predictors[kindIndex(r.lastPictureKind)].update(r.lastScale, math.Sqrt(float64(last)), float64(r.frameBits-r.stuffingBits))
	}

	wanted := int64(0)
	if hasStatistics {
		wanted = int64(r.entries[r.pictureNumber].expectedBits)
	} else {
		reference, number := r.previous, int64(r.pictureNumber)
		if r.kind == avutil.PictureB || r.lowDelay {
			reference = r.current
		}
		if reference != nil && reference.pts != avutil.NoTimestamp {
			number = reference.pts
		}
		wanted = int64(float64(float64(o.bitRate)*float64(number)) / r.rate)
	}
	difference := float64(r.totalBits) - float64(wanted)
	compensation := float32((float64(o.tolerance) - difference) / float64(o.tolerance))
	if compensation <= 0 {
		compensation = 0.001
	}

	var q float32
	if hasStatistics {
		q = r.entries[r.pictureNumber].newScale / compensation
	} else {
		var err error
		if q, err = r.continuePass(kind, compensation); err != nil {
			return 0, err
		}
	}
	low, high := r.limits(kind)
	q = min(max(q, float32(low)), float32(high))
	if r.adaptive {
		r.selectBlockScales(float64(q))
	} else {
		q = float32(int(float64(q) + 0.5))
	}
	if !isEstimate {
		r.lastScale, r.lastDifferenceSum, r.lastVarianceSum = float64(q), r.differenceSum, r.varianceSum
	}
	return int(q), nil
}

// continuePass selects the quantizer if there are no statistics from a first pass.
//
// Parameters:
//   - kind: the type of the picture. Refer to [kindIndex].
//   - compensation: a factor that corrects the errors of the pictures before.
func (r *rateControl) continuePass(kind int, compensation float32) (float32, error) {
	entry := rateEntry{
		kind: kind, differenceSum: r.differenceSum, varianceSum: r.varianceSum, scale: qpToLambda * 2,
		forwardCode: r.forwardCode, backwardCode: r.backwardCode, otherBits: 1,
	}
	noise := entry.differenceSum
	if kind == 1 {
		noise = entry.varianceSum
	}
	entry.setTexture(r.predictors[kind].predict(float64(entry.scale), math.Sqrt(float64(noise))), kind == 1, r.mbCount)
	r.addEntry(&entry)
	estimate, err := r.estimate(&entry, float64(r.wantedBits/r.equationSum*float64(compensation)))
	if err != nil {
		return 0, err
	}
	q := float32(r.limitDifference(kind, float64(float32(estimate))))
	if kind == 2 || r.intraOnly {
		blur := float64(r.rates.blur)
		r.recentSum = float64(r.recentSum*blur) + float64(q)
		r.recentCount = float64(r.recentCount*blur) + 1
		q = float32(r.recentSum / r.recentCount)
	}
	q = float32(r.protectBuffer(&entry, float64(q), r.pictureNumber))
	r.wantedBits += float64(r.rates.bitRate) / r.rate
	return q, nil
}

// selectBlockScales selects the Lagrange factor of each macroblock.
//
// Parameters:
//   - q: the factor of the picture.
func (r *rateControl) selectBlockScales(q float64) {
	o := r.rates
	luma, dark := float32(float64(o.luma)/(128*128)), float32(float64(o.dark)/(128*128))
	complexities, sizes := make([]float32, r.mbCount), make([]float32, r.mbCount)
	var complexitySum, sizeSum float32
	noise := func(v uint16) float32 { return max(float32(math.Sqrt(float64(v))), 4) }
	i := 0
	for y := range r.mbHeight {
		for x := range r.mbWidth {
			xy := r.mbIndex(x, y)
			complexity, factor := noise(r.variances[xy]), float32(1+float64(o.inter))
			spatial := complexity
			if r.candidates[xy]&candidateIntra == 0 {
				complexity = noise(r.differences[xy])
				factor = float32(libm.Pow(float64(complexity), float64(-o.temporal)))
			}
			factor = float32(float64(factor) * libm.Pow(float64(spatial), float64(-o.spatial)))
			brightness, weight := int(r.means[xy]), dark
			if brightness > 127 {
				weight = luma
			}
			factor = float32(float64(factor) * (1 - float64(float32(square(brightness-128))*weight)))
			distance := max(borderDistance(x, r.mbWidth), borderDistance(y, r.mbHeight))
			factor = float32(float64(factor) * (1 - float64(o.border*distance)))
			if float64(factor) < 0.00001 {
				factor = 0.00001
			}
			complexities[i], sizes[i] = complexity, complexity*factor
			complexitySum += complexity
			sizeSum += float32(complexity * factor)
			i++
		}
	}

	low, high := o.blockLowest, o.blockHighest
	normalize := r.options.has(flagNormalize)
	if normalize {
		factor := sizeSum / complexitySum
		for i, size := range sizes {
			scale := float32(q*float64(complexities[i])/float64(size)) * factor
			limit := 0
			if scale > float32(high) {
				limit = high
			} else if scale < float32(low) {
				limit = low
			} else {
				continue
			}
			sizeSum -= size
			complexitySum = float32(float64(complexitySum) - float64(complexities[i])*q/float64(limit))
		}
		sizeSum, complexitySum = max(sizeSum, 0.001), max(complexitySum, 0.001)
	}
	i = 0
	for y := range r.mbHeight {
		for x := range r.mbWidth {
			scale := float32(q * float64(complexities[i]) / float64(sizes[i]))
			if normalize {
				scale *= sizeSum / complexitySum
			}
			r.lambdas[r.mbIndex(x, y)] = max(min(int(float64(scale)+0.5), high), low)
			i++
		}
	}
}

// borderDistance returns a value between 0 and 1 that is larger near the border of the picture.
//
// Parameters:
//   - position: the column or the row of the macroblock.
//   - size: the number of columns or rows.
func borderDistance(position, size int) float32 {
	part := size / 5
	switch {
	case position < part:
		return float32(part-position) / float32(part)
	case position > 4*size/5:
		return float32(position-4*size/5) / float32(part)
	}
	return 0
}
