// Options of the encoders
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegvideo_enc.c, libavcodec/mpegvideoenc.h, and libavcodec/options_table.h in FFmpeg 9.1.

package mpegenc

import (
	"errors"
	"fmt"
	"math"
	"runtime"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// encoderFlags has the bits of the option "mpv_flags".
type encoderFlags int

// These are the bits of [encoderFlags].
const (
	flagRateSkip      encoderFlags = 1 << iota // Try macroblocks without coefficients.
	flagStrictGroup                            // Do not make larger groups of pictures.
	flagRateQuantizer                          // Try different quantizers for each macroblock.
	flagRatePattern                            // Remove blocks if the picture is better without them.
	flagNormalize                              // Keep the mean value of the quantizers of the macroblocks.
	flagMoveZero                               // Always try the vector zero.
)

// flagNames has the names of the bits.
var flagNames = map[string]encoderFlags{
	"skip_rd": flagRateSkip, "strict_gop": flagStrictGroup, "qp_rd": flagRateQuantizer, "cbp_rd": flagRatePattern,
	"naq": flagNormalize, "mv0": flagMoveZero,
}

// decision is the method to select the type of a macroblock.
type decision int

// These are the values of [decision].
const (
	decideSimple decision = iota // Compare the pixels.
	decideBits                   // Use the type with the smallest number of bits.
	decideRate                   // Compare the bits and the errors.
)

// searchMethod is the method to find vectors.
type searchMethod int

// These are the values of [searchMethod].
const (
	methodZero searchMethod = iota // All vectors are zero.
	methodZones
	methodOne
)

// options has the options of an encoder.
type options struct {
	flags      avcodec.Flags
	own        encoderFlags
	compliance avutil.Compliance

	quality           int // The Lagrange factor for the constant quality.
	smallestQuantizer int
	largestQuantizer  int
	pictureGroup      int // The largest distance between two I-pictures.
	bPictures         int // The largest number of B-pictures between two other pictures.
	bStrategy         int
	bSensitivity      int
	bScale            uint
	sceneThreshold    int
	slices, threads   int
	gray              bool

	decision                                        decision
	compareFull, compareSub, compareFinal           comparison
	comparePre, compareFields, compareSkip          comparison
	diameter, preDiameter, prePass                  int
	predictors, subQuality, searchRange, refineBoth int
	method                                          searchMethod
	penaltyScale, intraPenalty, stillThreshold      int
	noiseWeight                                     int

	trellis                                 bool
	noiseShaping, noiseReduction            int
	removeLuma, removeChroma                int
	errorRate, packetSize                   int
	skipThreshold, skipFactor, skipExponent int
	intraMatrix, interMatrix                []uint16
	rates                                   rateOptions
}

// has tells if a flag is set.
//
// Parameters:
//   - flag: the flag.
func (o *options) has(flag encoderFlags) bool { return o.own&flag != 0 }

// optionNames has the options that all encoders of the package have.
var optionNames = []string{
	"flags", "strict", "q", "global_quality", "qmin", "qmax", "g", "bf", "b", "bt", "maxrate", "minrate", "bufsize", "rc_init_occupancy",
	"qcomp", "qblur", "qdiff", "i_qfactor", "i_qoffset", "b_qfactor", "b_qoffset", "rc_max_vbv_use", "rc_min_vbv_use",
	"lumi_mask", "dark_mask", "tcplx_mask", "scplx_mask", "p_mask", "mblmin", "mblmax", "slices", "threads",
	"mbd", "cmp", "subcmp", "mbcmp", "precmp", "ildctcmp", "skip_cmp", "dia_size", "pre_dia_size", "mepre", "last_pred", "subq",
	"me_range", "bidir_refine", "motion_est", "mepc", "intra_penalty", "mv0_threshold", "nssew", "trellis",
	"quantizer_noise_shaping", "noise_reduction", "luma_elim_threshold", "chroma_elim_threshold", "error_rate", "ps",
	"skip_threshold", "skip_factor", "skip_exp", "b_strategy", "b_sensitivity", "brd_scale", "sc_threshold", "mpv_flags",
	"qsquish", "rc_qmod_amp", "rc_qmod_freq", "rc_eq", "rc_init_cplx", "rc_buf_aggressivity", "border_mask", "lmin", "lmax",
	"intra_matrix", "inter_matrix", "stats", "sar", "bitexact", "dct", "idct",
}

// readOptions reads the options that all encoders of the package have.
//
// Parameters:
//   - o: the options of the user.
func readOptions(o *avutil.Options) (v options) {
	const largest = math.MaxInt32
	integer := func(name string, value int) int { return o.Int(name, value, math.MinInt32, largest) }
	number := func(name string, value float64) float32 {
		return float32(o.Float(name, value, -math.MaxFloat32, math.MaxFloat32))
	}
	method := func(name string, value comparison) comparison {
		return avutil.Flags(o, name, value, comparisonNames) // The user can add "chroma" to a method.
	}
	v = options{
		flags: avcodec.ReadFlags(o), own: avutil.Flags(o, "mpv_flags", 0, flagNames), compliance: o.Compliance(),
		quality:           integer("global_quality", 0),
		smallestQuantizer: o.Int("qmin", 2, -1, 69), largestQuantizer: o.Int("qmax", 31, -1, 1024),
		pictureGroup: integer("g", 12), bPictures: o.Int("bf", 0, -1, largest),
		bStrategy: o.Int("b_strategy", 0, 0, 2), bSensitivity: o.Int("b_sensitivity", 40, 1, largest), bScale: uint(o.Int("brd_scale", 0, 0, 3)),
		sceneThreshold: integer("sc_threshold", 0), slices: o.Int("slices", 0, 0, largest),
		threads: o.NamedInt("threads", 0, 0, largest, map[string]int{"auto": 0}),

		decision:    decision(o.NamedInt("mbd", 0, 0, 2, map[string]int{"simple": 0, "bits": 1, "rd": 2})),
		compareFull: method("cmp", compareSAD), compareSub: method("subcmp", compareSAD), compareFinal: method("mbcmp", compareSAD),
		comparePre: method("precmp", compareSAD), compareFields: method("ildctcmp", compareVSAD), compareSkip: method("skip_cmp", compareDCTMax),
		diameter: integer("dia_size", 0), preDiameter: integer("pre_dia_size", 0), prePass: integer("mepre", 0),
		predictors: integer("last_pred", 0), subQuality: integer("subq", 8), searchRange: integer("me_range", 0),
		refineBoth: o.Int("bidir_refine", 1, 0, 4),
		method:     searchMethod(o.NamedInt("motion_est", 1, 0, 2, map[string]int{"zero": 0, "epzs": 1, "xone": 2})),

		penaltyScale: integer("mepc", 256), intraPenalty: o.Int("intra_penalty", 0, 0, largest/2),
		stillThreshold: o.Int("mv0_threshold", 256, 0, largest), noiseWeight: integer("nssew", 8),

		trellis: integer("trellis", 0) != 0, noiseShaping: o.Int("quantizer_noise_shaping", 0, 0, largest),
		noiseReduction: integer("noise_reduction", 0),
		removeLuma:     integer("luma_elim_threshold", 0), removeChroma: integer("chroma_elim_threshold", 0),
		errorRate: o.Int("error_rate", 0, 0, 100), packetSize: integer("ps", 0),
		skipThreshold: integer("skip_threshold", 0), skipFactor: integer("skip_factor", 0), skipExponent: integer("skip_exp", 0),
		intraMatrix: readMatrix(o, "intra_matrix"), interMatrix: readMatrix(o, "inter_matrix"),

		rates: rateOptions{
			bitRate:   int64(o.Int("b", 200000, 0, math.MaxInt)),
			largest:   int64(o.Int("maxrate", 0, 0, math.MaxInt)),
			smallest:  int64(o.Int("minrate", 0, math.MinInt32, math.MaxInt)),
			tolerance: o.Int("bt", 200000*20, 0, largest), buffer: integer("bufsize", 0), initialBuffer: integer("rc_init_occupancy", 0),
			compression: number("qcomp", 0.5), blur: number("qblur", 0.5), maxDifference: integer("qdiff", 3),
			intraFactor: number("i_qfactor", -0.8), intraOffset: number("i_qoffset", 0),
			bFactor: number("b_qfactor", 1.25), bOffset: number("b_qoffset", 1.25),
			bufferUse: number("rc_max_vbv_use", 0), overflowUse: number("rc_min_vbv_use", 3),
			squash:     float32(o.Float("qsquish", 0, 0, 99)),
			modulation: number("rc_qmod_amp", 0), modulationPeriod: integer("rc_qmod_freq", 0), complexity: number("rc_init_cplx", 0),
			aggressivity: number("rc_buf_aggressivity", 1), equation: o.String("rc_eq", "tex^qComp"),
			lowest: o.Int("lmin", 2*qpToLambda, 0, largest), highest: o.Int("lmax", 31*qpToLambda, 0, largest),
			blockLowest: o.Int("mblmin", 236, 1, maxLambda), blockHighest: o.Int("mblmax", 3658, 1, maxLambda),
			luma: number("lumi_mask", 0), dark: number("dark_mask", 0), temporal: number("tcplx_mask", 0),
			spatial: number("scplx_mask", 0), inter: number("p_mask", 0), border: number("border_mask", 0),
			statistics: o.String("stats", ""),
		},
	}
	if q := o.Float("q", -1, -1, math.MaxFloat32); q >= 0 {
		v.flags |= avcodec.FlagQuality
		v.quality = int(qpToLambda * q)
	}
	if o.Bool("bitexact", false) {
		v.flags |= avcodec.FlagBitExact
	}
	o.String("sar", "") // The frames have the correct value.
	v.gray = v.flags.Has(avcodec.FlagGray)
	checkTransforms(o)
	return v
}

// The names of the transforms in FFmpeg. The value is true if the package has a transform with the same results.
var (
	forwardNames = map[string]bool{
		"auto": true, "int": true, "mmx": true, "altivec": true, "neon": true, "fastint": false, "faan": false,
	}
	inverseNames = map[string]bool{
		"auto": true, "simple": true, "simplemmx": true, "arm": true, "altivec": true, "simplearm": true, "simplearmv5te": true,
		"simplearmv6": true, "simpleneon": true, "simpleauto": true, "int": false, "xvid": false, "xvidmmx": false, "faani": false,
	}
)

// checkTransforms adds a warning if the user selects a transform that the package does not have.
//
// Parameters:
//   - o: the options.
func checkTransforms(o *avutil.Options) {
	for name, transforms := range map[string]map[string]bool{"dct": forwardNames, "idct": inverseNames} {
		if value := o.String(name, "auto"); !transforms[value] {
			o.Warnings = append(o.Warnings, fmt.Sprintf("the transform -%s %s is not available. The encoder uses the usual transform", name, value))
		}
	}
}

// readMatrix reads a matrix for the quantizer. The result is nil if the user did not give one.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
func readMatrix(o *avutil.Options, name string) []uint16 {
	return avutil.List(o, name, ",", func(text string) (uint16, error) {
		var v uint16
		_, err := fmt.Sscan(text, &v)
		return v, err
	})
}

// check finds options that the format does not support, and corrects some values.
//
// Parameters:
//   - o: the options.
func (e *encoder) check() error {
	o := &e.options
	if o.pictureGroup > 600 && o.compliance > avutil.ComplianceExperimental {
		e.warn(fmt.Sprintf("keyframe interval too large!, reducing it from %d to %d", o.pictureGroup, 600))
		o.pictureGroup = 600
	}
	if o.bPictures > maxBCount {
		e.warn(fmt.Sprintf("Too many B-frames requested, maximum is %d.", maxBCount))
		o.bPictures = maxBCount
	}
	e.intraOnly = o.pictureGroup <= 1
	if e.intraOnly {
		o.pictureGroup = 12
	}
	usesFields := o.flags.Has(avcodec.FlagFieldTransform) || o.flags.Has(avcodec.FlagFieldMotion)
	isMPEG2 := e.parameters.ID == avcodec.MPEG2Video
	switch {
	case o.bPictures < 0:
		return errors.New("max b frames must be 0 or positive for mpegvideo based encoders")
	case o.bPictures != 0 && !e.hasB:
		return errors.New("B-frames not supported by codec")
	case o.flags.Has(avcodec.FlagFourVectors) && !e.hasFourVectors:
		return errors.New("4MV not supported by codec")
	case e.overlapsMotion && o.decision != decideSimple:
		return errors.New("OBMC is only supported with simple mb decision")
	case e.quarter && !e.isMPEG4:
		return errors.New("qpel not supported by codec")
	case usesFields && !e.isMPEG4 && !isMPEG2:
		return errors.New("interlacing not supported by codec")
	case o.slices > 1 && !e.hasSlices:
		return errors.New("Multiple slices are not supported by this codec")
	case o.has(flagRatePattern) && !o.trellis:
		return errors.New("CBP RD needs trellis quant")
	case o.has(flagRateQuantizer) && o.decision != decideRate:
		return errors.New("QP RD needs mbd=rd")
	case o.sceneThreshold < 1000000000 && o.flags.Has(avcodec.FlagClosedGroup):
		return errors.New("closed gop with scene change detection are not supported yet, set threshold to 1000000000")
	case o.smallestQuantizer > o.largestQuantizer || o.smallestQuantizer <= 0:
		return errors.New("qmin and or qmax are invalid, they must be 0 < min <= max")
	case min(o.diameter, o.preDiameter) < -min(mapSize, 2*mapSize):
		return errors.New("ME_MAP size is too small for SAB diamond")
	}
	if o.flags.Has(avcodec.FlagLowDelay) {
		if !isMPEG2 && o.compliance >= avutil.ComplianceNormal {
			return errors.New("low delay forcing is only available for mpeg2, " +
				"set strict_std_compliance to 'unofficial' or lower in order to allow it")
		}
		if o.bPictures != 0 {
			return errors.New("B-frames cannot be used with low delay")
		}
	}
	if o.bStrategy != 0 && o.flags.Has(avcodec.FlagSecondPass) {
		e.warn("notice: b_frame_strategy only affects the first pass")
		o.bStrategy = 0
	}
	return e.checkRates()
}

// checkRates corrects the options of the rate control.
func (e *encoder) checkRates() error {
	o := &e.options.rates
	if o.largest != 0 && o.buffer == 0 && e.usualBuffer != nil {
		o.buffer = e.usualBuffer(o.largest)
		e.warn(fmt.Sprintf("Automatically choosing VBV buffer size of %d kbyte", o.buffer/8192))
	}
	switch {
	case (o.largest == 0) != (o.buffer == 0):
		return errors.New("Either both buffer size and max rate or neither must be specified")
	case o.smallest != 0 && o.smallest > o.bitRate:
		return errors.New("bitrate below min bitrate")
	case o.largest != 0 && o.largest < o.bitRate:
		return errors.New("bitrate above max bitrate")
	case o.buffer != 0 && o.bitRate*int64(e.timeBase.Num) > int64(o.buffer)*int64(e.timeBase.Den):
		return errors.New("VBV buffer too small for bitrate")
	}
	if o.smallest != 0 && o.largest != o.smallest {
		e.warn("Warning min_rate > 0 but min_rate != max_rate isn't recommended!")
	}
	if o.largest != 0 && o.largest == o.bitRate && o.largest != o.smallest {
		e.warn("impossible bitrate constraints, this will fail")
	}
	if size := float64(float64(o.bitRate) * e.timeBase.Float()); !e.fixedScale && size > float64(o.tolerance) {
		e.warn(fmt.Sprintf("bitrate tolerance %d too small for bitrate %d, overriding", o.tolerance, o.bitRate))
		o.tolerance = int(min(size*5, math.MaxInt32))
	}
	if o.lowest > o.highest {
		e.warn(fmt.Sprintf("Clipping lmin value to %d", o.highest))
		o.lowest = o.highest
	}
	return nil
}

// usualMPEGBuffer returns the size of the buffer of an MPEG-1 or MPEG-2 decoder in bits.
//
// Parameters:
//   - rate: the largest bit rate.
func usualMPEGBuffer(rate int64) int { return int(max(rate, 15000000) * 112 / 15000000 * bufferUnit) }

// usualMPEG4Buffer is similar to [usualMPEGBuffer], but for MPEG-4 and MS MPEG-4.
func usualMPEG4Buffer(rate int64) int {
	size := int64(40)
	for _, step := range [3]struct{ rate, end, size, endSize int64 }{
		{15000000, 38400000, 320, 760}, {2000000, 15000000, 80, 320}, {384000, 2000000, 40, 80},
	} {
		if rate >= step.rate {
			size = step.size + (rate-step.rate)*(step.endSize-step.size)/(step.end-step.rate)
			break
		}
	}
	return int(size * bufferUnit)
}

// bufferUnit is the unit of the size of a buffer in the standards.
const bufferUnit = 16384

// setComparers finds the functions of the methods that the user selected.
func (e *encoder) setComparers() error {
	o := &e.options
	for _, c := range []struct {
		comparer *comparer
		method   comparison
	}{{&e.compareFull, o.compareFull}, {&e.comparePre, o.comparePre}, {&e.compareSub, o.compareSub}, {&e.compareFinal, o.compareFinal}} {
		var ok bool
		if *c.comparer, ok = newComparer(c.method); !ok {
			return errors.New("invalid cmp function selection")
		}
	}
	e.comparePre.chroma = e.compareFull.chroma
	e.compareQuarter = e.compareFull
	e.compareQuarter.chroma = e.compareSub.chroma

	var ok bool
	if e.compareSkip, ok = comparisons[o.compareSkip.method()]; !ok {
		return errors.New("invalid cmp function selection")
	}
	if e.compareFields, ok = comparisons[o.compareFields.method()]; o.flags.Has(avcodec.FlagFieldTransform) && (!ok || e.compareFields.single[blocks.Size16] == nil) {
		return errors.New("invalid cmp function selection")
	}
	e.compareResult = comparisons[compareSSE]
	if o.compareFinal == compareNSSE {
		e.compareResult = comparisons[compareNSSE]
	}
	return nil
}

// sliceCount returns the number of slices.
func (e *encoder) sliceCount() int {
	switch {
	case e.interleaved != 0:
		return min(e.interleaved, e.mbHeight)
	case !e.hasSlices && !e.joinsSlices:
		return 1
	}
	count := e.options.slices
	if count == 0 {
		count = e.options.threads
	}
	if count == 0 {
		if count = min(runtime.NumCPU(), (e.height+15)/16); count > 1 {
			count = min(count+1, 16)
		}
	}
	if limit := min(maxSlices, e.mbHeight); count > limit {
		if e.joinsSlices {
			return limit
		}
		e.warn(fmt.Sprintf("too many threads/slices (%d), reducing to %d", count, limit))
		count = limit
	}
	return count
}

// setUp prepares the encoder. The format must have set its properties, except the factors of the quantizer.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: gets the warnings.
func (e *encoder) setUp(frames *avcodec.Parameters, o *avutil.Options) error {
	e.messages = o
	flags := e.options.flags
	e.width, e.height = frames.Width, frames.Height
	e.timeBase, _ = avutil.Reduce(int64(frames.TimeBase.Num), int64(frames.TimeBase.Den), math.MaxInt32)
	if e.timeBase.Num <= 0 || e.timeBase.Den <= 0 {
		if e.timeBase = frames.FrameRate.Inverse(); e.timeBase.Num <= 0 || e.timeBase.Den <= 0 {
			return errors.New("the time base is not known")
		}
	}
	if e.frameRate = frames.FrameRate; e.frameRate.Num <= 0 || e.frameRate.Den <= 0 {
		e.frameRate = e.timeBase.Inverse()
	}
	e.fixedScale = flags.Has(avcodec.FlagQuality)
	e.quarter = flags.Has(avcodec.FlagQuarterPixel)
	if e.vectorShift = 1; e.quarter {
		e.vectorShift = 2
	}
	if err := e.check(); err != nil {
		return err
	}
	e.adaptive = !e.fixedScale && (e.options.rates.isAdaptive() || e.options.has(flagRateQuantizer))
	e.hasPackets = e.hasPackets || e.options.packetSize != 0

	e.mbWidth, e.mbHeight = (e.width+15)/16, (e.height+15)/16
	if e.parameters.ID == avcodec.MPEG2Video && !e.progressive {
		e.mbHeight = (e.height + 31) / 32 * 2
	}
	e.mbCount, e.mbStride, e.blockStride = e.mbWidth*e.mbHeight, e.mbWidth+1, 2*e.mbWidth+1
	d := frames.PixelFormat.Descriptor()
	e.chromaColumnShift, e.chromaShift = uint(d.ChromaShiftX), uint(d.ChromaShiftY)
	e.blockCount = 4 + 8>>(e.chromaColumnShift+e.chromaShift)
	luma, chroma := newPlane(16*e.mbWidth, 1), newPlane(16*e.mbWidth>>e.chromaColumnShift, 1)
	e.stride, e.chromaStride = luma.stride, chroma.stride
	if e.interScan == nil {
		e.interScan = e.scan
	}
	if e.inverse == nil {
		e.inverse = blocks.Inverse
	}
	e.filtersEdges = e.filtersEdges || e.family == familyH263 && flags.Has(avcodec.FlagLoopFilter)

	e.quantize, e.hasPlainQuantizer = quantizeBlock, true
	if e.options.trellis {
		e.quantize, e.hasPlainQuantizer = quantizeTrellis, false
	}
	e.keepsAll = flags.Has(avcodec.FlagPSNR) || e.options.decision == decideRate || e.options.skipThreshold != 0 || e.options.skipFactor != 0
	if err := e.setComparers(); err != nil {
		return err
	}
	if err := e.setMatrices(); err != nil {
		return err
	}
	e.forwardCode, e.backwardCode = 1, 1
	if e.rangeLimit == 0 {
		e.rangeLimit = math.MaxInt32
	}
	e.lastTime = avutil.NoTimestamp
	e.allocate(e.sliceCount())
	if len(e.slices) > 1 && !e.joinsSlices && e.interleaved == 0 {
		e.hasPackets = true
	}
	var err error
	if e.rates, err = newRateControl(e, &e.options.rates); err != nil {
		return err
	}
	e.setParameters(frames)
	return nil
}

// setMatrices copies the matrices of the user and calculates the factors of the quantizer.
func (e *encoder) setMatrices() error {
	matrices := &e.options
	if e.family == familyJPEG {
		matrices = &options{} // The limits for the values depend on the quantizer.
	}
	for _, m := range [2]struct {
		values []uint16
		matrix *[64]uint16
	}{{matrices.intraMatrix, &e.tables.intraMatrix}, {matrices.interMatrix, &e.tables.interMatrix}} {
		if m.values == nil {
			continue
		}
		if len(m.values) != 64 {
			return errors.New("a matrix must have 64 values")
		}
		for i, v := range m.values {
			if v < 1 || v > 255 {
				return fmt.Errorf("matrix coefficient %d is %d, but it must be in the range from 1 to 255", i, v)
			}
			m.matrix[i] = v
		}
	}
	if e.mpegMatrix {
		e.tables.intraBias = 3 << (biasShift - 3)
	} else {
		e.tables.interBias = -(1 << (biasShift - 2))
	}
	first := e.options.smallestQuantizer
	if e.family == familyJPEG {
		first = len(e.tables.scales) // The matrix is different for each picture. Refer to [motionJPEG.prepareQuantizer].
	}
	e.tables.prepare(first)
	return nil
}

// setParameters makes the description of the packets.
//
// Parameters:
//   - frames: the format of the frames.
func (e *encoder) setParameters(frames *avcodec.Parameters) {
	p, o := &e.parameters, &e.options.rates
	id, profile, level := p.ID, p.Profile, p.Level
	*p = *frames
	p.ID, p.Profile, p.Level, p.Type = id, profile, level, avcodec.Video
	p.TimeBase = avutil.Rational{}
	p.Device, p.Pool = nil, nil
	if !e.lowDelay {
		p.VideoDelay = 1
	}
	p.BitRate = o.bitRate
	p.RateLimits = avcodec.RateLimits{Min: o.smallest, Max: o.largest, Buffer: int64(o.buffer)}
	p.SideData.Set(avcodec.SideCPBProperties, avcodec.PackSideData(avcodec.CodedPicture{
		MaxRate: p.RateLimits.Max, MinRate: p.RateLimits.Min, AverageRate: p.BitRate, BufferSize: p.RateLimits.Buffer, Delay: math.MaxUint64,
	}))
}

// Parameters implements [avcodec.Encoder].
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }
