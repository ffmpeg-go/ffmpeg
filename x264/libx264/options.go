// Options of the H.264 encoder
// Copyright (C) 2005  Mans Rullgard <mans@mansr.com>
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

// Ported to Go from libavcodec/libx264.c in FFmpeg 9.1.

package libx264

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/x264"
)

// optionNames has the names of all options. The program ffmpeg reads the option "passlogfile" itself.
var optionNames = strings.Fields("preset tune profile fastfirstpass level wpredp a53cc x264opts crf crf_max qp aq-mode aq-strength psy psy-rd " +
	"rc-lookahead weightb weightp ssim intra-refresh bluray-compat b-bias b-pyramid mixed-refs 8x8dct fast-pskip aud mbtree deblock " +
	"cplxblur partitions direct-pred slice-max-size stats nal-hrd avcintra-class me_method motion-est forced-idr coder b_strategy " +
	"chromaoffset sc_threshold noise_reduction udu_sei x264-params mb_info " +
	"flags strict q global_quality b bufsize maxrate bf g i_qfactor b_qfactor qmin qmax qdiff qblur qcomp refs trellis me_range subq " +
	"keyint_min cmp threads thread_type rc_init_occupancy slices sar bitexact")

// options has the options that the encoder needs after its start.
type options struct {
	*avutil.Options

	flags                  avcodec.Flags
	quality, qualityMax    float32 // They are negative if the user did not give them.
	quantizer              int     // It is negative if the user did not give it.
	bitRate                int
	bufferSize, bufferRate int
	avcIntraClass          int  // It is negative if the user did not select the format AVC-Intra.
	forcedIDR              bool // An I-picture that the program selects is always the start of a group.
	captions, userData     bool // Write this information of the frames.
}

// readOptions reads the options that the encoder needs after its start.
//
// Parameters:
//   - o: the options of the user.
func readOptions(o *avutil.Options) options {
	v := options{
		Options: o, flags: avcodec.ReadFlagsFrom(o, avcodec.FlagClosedGroup),
		bitRate: o.Int("b", 0, 0, math.MaxInt), bufferSize: o.Int("bufsize", 0, math.MinInt32, math.MaxInt32),
		bufferRate: o.Int("maxrate", 0, 0, math.MaxInt), avcIntraClass: o.Int("avcintra-class", -1, -1, 480),
		forcedIDR: o.AutoBool("forced-idr") > 0, captions: o.Bool("a53cc", true), userData: o.Bool("udu_sei", false),
	}
	v.quality, v.qualityMax, v.quantizer = v.number("crf"), v.number("crf_max"), v.integer("qp", nil)
	o.Compliance()
	o.String("sar", "") // The frames have the correct value.
	o.Bool("bitexact", false)
	return v
}

// number reads an option that is a positive number. The result is -1 if the user did not give it.
//
// Parameters:
//   - name: the name.
func (o *options) number(name string) float32 {
	return float32(o.Float(name, -1, -math.MaxFloat32, math.MaxFloat32))
}

// integer reads an option that is a positive integer. The result is -1 if the user did not give it.
//
// Parameters:
//   - name: the name.
//   - names: the names of some values, or nil.
func (o *options) integer(name string, names map[string]int) int {
	return o.NamedInt(name, -1, math.MinInt32, math.MaxInt32, names)
}

// setInteger changes a setting if the user gave the option.
//
// Parameters:
//   - o: the options.
//   - name: the name.
//   - names: the names of some values, or nil.
//   - setting: the setting.
func setInteger[T ~int](o *options, name string, names map[string]int, setting *T) {
	if v := o.integer(name, names); v >= 0 {
		*setting = T(v)
	}
}

// setNumber changes a setting if the user gave the option.
//
// Parameters:
//   - name: the name.
//   - setting: the setting.
func (o *options) setNumber(name string, setting *float32) {
	if v := o.number(name); v >= 0 {
		*setting = v
	}
}

// setCondition changes a setting if the user gave the option.
//
// Parameters:
//   - name: the name.
//   - setting: the setting.
func (o *options) setCondition(name string, setting *bool) {
	if v := o.AutoBool(name); v >= 0 {
		*setting = v > 0
	}
}

// setText gives the text of an option to the parser of x264 if the user gave the option.
//
// Parameters:
//   - p: the settings.
//   - name: the name in x264.
//   - text: the text, or an empty string.
func setText(p *x264.Parameters, name, text string) error {
	if text == "" {
		return nil
	}
	if err := p.Parse(name, text); err != nil {
		return fmt.Errorf("Error parsing option '%s' with value '%s'.", name, text)
	}
	return nil
}

// hasChroma reads the option "cmp" for the comparison of blocks. The encoder uses only the flag for the chroma.
//
// Parameters:
//   - setting: the setting to change if the user gave the option.
func (o *options) hasChroma(setting *bool) {
	const chroma = 256
	value := o.String("cmp", "")
	if value == "" {
		return
	}
	if number, err := strconv.Atoi(value); err == nil {
		if number >= 0 {
			*setting = number&chroma != 0
		}
		return
	}
	*setting = strings.Contains(value, "chroma")
}

// The names of the values of some options.
var (
	quantizerModes = map[string]int{"none": 0, "variance": 1, "autovariance": 2, "autovariance-biased": 3}
	weightModes    = map[string]int{"none": 0, "simple": 1, "smart": 2}
	pyramidModes   = map[string]int{"none": 0, "strict": 1, "normal": 2}
	directModes    = map[string]int{"none": 0, "spatial": 1, "temporal": 2, "auto": 3}
	bufferModes    = map[string]int{"none": 0, "vbr": 1, "cbr": 2}
	motionModes    = map[string]int{"dia": 0, "hex": 1, "umh": 2, "esa": 3, "tesa": 4}
	coders         = map[string]int{"default": -1, "cavlc": 0, "cabac": 1, "vlc": 0, "ac": 1}
	threadTypes    = map[string]int{"slice": threadSlices, "frame": 1}
)

// threadSlices is the value of the option "thread_type" for threads that encode slices.
const threadSlices = 2

// configure makes the settings of x264 from the options and from the format of the frames. The sequence is important, because some
// options change several settings.
func (e *encoder) configure() (*x264.Parameters, error) {
	o := &e.options
	if o.integer("global_quality", nil) > 0 || o.number("q") >= 0 {
		e.warnings("-qscale is ignored, -crf is recommended.")
	}
	preset, tune := o.String("preset", "medium"), o.String("tune", "")
	p, err := x264.PresetParameters(preset, tune)
	if err != nil {
		return nil, fmt.Errorf("Error setting preset/tune %s/%s. Possible presets: %s. Possible tunes: %s", preset, tune,
			strings.Join(x264.Presets(), " "), strings.Join(x264.Tunes(), " "))
	}
	p.Format, p.Depth = colorspaces[e.parameters.PixelFormat], e.format.Component[0].Depth
	if p.Format == 0 {
		return nil, fmt.Errorf("the pixel format %s: %w", e.parameters.PixelFormat, avutil.ErrUnsupported)
	}
	if err := setText(p, "weightp", o.String("wpredp", "")); err != nil {
		return nil, err
	}
	if err := o.setRates(p); err != nil {
		return nil, err
	}
	if err := setText(p, "level", o.String("level", "")); err != nil {
		return nil, err
	}
	if err := e.setAnalysis(p); err != nil {
		return nil, err
	}
	if err := o.setStructure(p); err != nil {
		return nil, err
	}
	e.describe(p)
	if err := o.setOwn(p); err != nil {
		return nil, err
	}
	p.Analysis.Hints = o.Bool("mb_info", false)
	return p, o.Err()
}

// setRates changes the settings of the rate control.
//
// Parameters:
//   - p: the settings.
func (o *options) setRates(p *x264.Parameters) error {
	r := &p.Rate
	if o.bitRate != 0 {
		if o.bitRate/1000 > math.MaxInt32 || o.bufferRate/1000 > math.MaxInt32 {
			return fmt.Errorf("bit_rate and rc_max_rate > %d000 not supported by libx264", math.MaxInt32)
		}
		r.Bitrate, r.Method = o.bitRate/1000, x264.RateAverage
	}
	r.BufferSize, r.BufferRate = o.bufferSize/1000, o.bufferRate/1000
	r.WriteStatistics = o.flags.Has(avcodec.FlagFirstPass)
	if o.flags.Has(avcodec.FlagSecondPass) {
		r.ReadStatistics = true
	} else {
		if o.quality >= 0 {
			r.Method, r.Quality = x264.RateConstantQuality, o.quality
		} else if o.quantizer >= 0 {
			r.Method, r.Quantizer = x264.RateConstantQuantizer, o.quantizer
		}
		if o.qualityMax >= 0 {
			r.QualityMax = o.qualityMax
		}
	}
	if start := o.integer("rc_init_occupancy", nil); o.bufferSize != 0 && start > 0 && start <= o.bufferSize {
		r.BufferStart = float32(start) / float32(o.bufferSize)
	}
	return nil
}

// setAnalysis changes the settings for the types of the pictures, for the quantizers, and for the decisions.
//
// Parameters:
//   - p: the settings.
func (e *encoder) setAnalysis(p *x264.Parameters) error {
	o, r, a := &e.options, &p.Rate, &p.Analysis
	if v := o.number("i_qfactor"); v > 0 {
		r.IPFactor = float32(1 / float64(v))
	}
	if v := o.number("b_qfactor"); v > 0 {
		r.PBFactor = v
	}
	if v := o.Int("chromaoffset", 0, math.MinInt32, math.MaxInt32); v != 0 {
		a.ChromaOffset = v
	}
	setInteger(o, "g", nil, &p.KeyframeMax)
	setInteger(o, "bf", nil, &p.BFrames)
	setInteger(o, "sc_threshold", nil, &p.SceneCut)
	setInteger(o, "qmin", nil, &r.QuantizerMin)
	setInteger(o, "qmax", nil, &r.QuantizerMax)
	setInteger(o, "qdiff", nil, &r.QuantizerStep)
	o.setNumber("qblur", &r.QuantizerBlur)
	o.setNumber("qcomp", &r.Compress)
	if v := o.integer("refs", nil); v >= 0 {
		p.References = v
	} else if p.Level > 0 {
		p.LimitReferences(e.parameters.Width, e.parameters.Height)
	}
	setInteger(o, "trellis", nil, &a.Trellis)
	setInteger(o, "me_range", nil, &a.MotionRange)
	setInteger(o, "noise_reduction", nil, &a.NoiseReduction)
	setInteger(o, "subq", nil, &a.Subpixel)
	setInteger(o, "keyint_min", nil, &p.KeyframeMin)
	o.hasChroma(&a.ChromaMotion)
	setInteger(o, "aq-mode", quantizerModes, &r.AQ)
	o.setNumber("aq-strength", &r.AQStrength)
	for _, name := range []string{"psy-rd", "deblock", "partitions", "stats"} {
		if err := setText(p, name, o.String(name, "")); err != nil {
			return err
		}
	}
	o.setCondition("psy", &a.Psy)
	setInteger(o, "rc-lookahead", nil, &r.Lookahead)
	setInteger(o, "weightp", weightModes, &a.WeightedP)
	o.setCondition("weightb", &a.WeightedB)
	o.setNumber("cplxblur", &r.ComplexityBlur)
	o.setCondition("ssim", &a.SSIM)
	return nil
}

// setStructure changes the settings for the structure of the stream, and then applies the profile.
//
// Parameters:
//   - p: the settings.
func (o *options) setStructure(p *x264.Parameters) error {
	r, a := &p.Rate, &p.Analysis
	o.setCondition("intra-refresh", &p.IntraRefresh)
	if v := o.AutoBool("bluray-compat"); v >= 0 {
		p.Bluray, p.VariableRate = v > 0, false
	}
	if o.avcIntraClass >= 0 {
		p.AVCIntraClass = o.avcIntraClass
	}
	if o.avcIntraClass > 200 {
		p.AVCIntraFlavor = x264.FlavorSony // Only this variant has the large classes.
	}
	if v := o.Int("b-bias", math.MinInt32, math.MinInt32, math.MaxInt32); v != math.MinInt32 {
		p.BBias = v
	}
	setInteger(o, "b-pyramid", pyramidModes, &p.BPyramid)
	o.setCondition("mixed-refs", &a.MixedReferences)
	o.setCondition("8x8dct", &a.Transform8x8)
	o.setCondition("fast-pskip", &a.FastSkip)
	o.setCondition("aud", &p.Delimiters)
	o.setCondition("mbtree", &r.MacroblockTree)
	setInteger(o, "direct-pred", directModes, &a.Direct)
	setInteger(o, "slice-max-size", nil, &p.SliceMaxSize)
	if o.Bool("fastfirstpass", true) {
		p.ApplyFastFirstPass()
	}
	setInteger(o, "nal-hrd", bufferModes, &p.HRD)
	setInteger(o, "me_method", motionModes, &a.Motion)
	setInteger(o, "motion-est", motionModes, &a.Motion)
	if v := o.NamedInt("coder", -1, -1, 1, coders); v >= 0 {
		p.CABAC = v > 0
	}
	setInteger(o, "b_strategy", nil, &p.BAdapt)
	if profile := o.String("profile", ""); profile != "" {
		if err := p.ApplyProfile(profile); err != nil {
			return fmt.Errorf("Error setting profile %s: %w", profile, err)
		}
	}
	return nil
}

// describe changes the settings that tell the format of the frames, and the settings that depend on the flags of the codec.
//
// Parameters:
//   - p: the settings.
func (e *encoder) describe(p *x264.Parameters) {
	o, f := &e.options, &e.parameters
	p.Width, p.Height = f.Width, f.Height
	aspect, _ := avutil.Reduce(int64(f.SampleAspect.Num), int64(f.SampleAspect.Den), 4096)
	u := &p.Usability
	u.SampleWidth, u.SampleHeight = aspect.Num, aspect.Den
	p.TimeNum, p.TimeDen = uint32(f.TimeBase.Num), uint32(f.TimeBase.Den)
	p.RateNum, p.RateDen = p.TimeDen, p.TimeNum
	if f.FrameRate.Num > 0 && f.FrameRate.Den > 0 {
		p.RateNum, p.RateDen = uint32(f.FrameRate.Num), uint32(f.FrameRate.Den)
	}

	p.Analysis.PSNR = o.flags.Has(avcodec.FlagPSNR)
	p.Threads = o.NamedInt("threads", 0, 0, math.MaxInt32, map[string]int{"auto": 0})
	if types := avutil.Flags(o.Options, "thread_type", 0, threadTypes); types != 0 {
		p.SlicedThreads = types == threadSlices
	}
	p.Interlaced, p.OpenGOP = o.flags.Has(avcodec.FlagFieldTransform), !o.flags.Has(avcodec.FlagClosedGroup)
	p.Slices = o.Int("slices", 0, 0, math.MaxInt32)

	if c := &f.Color; c.Range != avutil.RangeUnknown {
		u.FullRange = 0
		if c.Range == avutil.RangeFull {
			u.FullRange = 1
		}
	} else if e.format.ForcedFullRange() {
		u.FullRange = 1
	}
	if f.Color.Space != avutil.SpaceUnspecified {
		u.Matrix = avutil.ColorCode(f.Color.Space)
	}
	if f.Color.Primaries != avutil.PrimariesUnspecified {
		u.Primaries = avutil.ColorCode(f.Color.Primaries)
	}
	if f.Color.Transfer != avutil.TransferUnspecified {
		u.Transfer = avutil.ColorCode(f.Color.Transfer)
	}
	if f.Color.Location != avutil.ChromaUnspecified {
		u.ChromaLocation = int(f.Color.Location) - 1
	}
	e.describeLight(p)
	if o.flags.Has(avcodec.FlagGlobalHeader) {
		p.RepeatHeaders = false
	}
}

// describeLight copies the properties of the display and the light levels.
//
// Parameters:
//   - p: the settings.
func (e *encoder) describeLight(p *x264.Parameters) {
	list := e.parameters.SideData
	if light, found := avcodec.UnpackSideData[avcodec.ContentLight](list.Get(avcodec.SideContentLightLevel)); found {
		p.ContentLight = x264.ContentLight{Present: true, MaxContentLevel: int(light.Max), MaxAverage: int(light.MaxAverage)}
	}
	display, found := avcodec.UnpackSideData[avcodec.MasteringDisplay](list.Get(avcodec.SideMasteringDisplay))
	if !found || display.HasPrimaries == 0 && display.HasLuminance == 0 {
		return
	}
	// scale converts a value to a number of small units.
	scale := func(v avcodec.SideRational, unit int) int64 {
		return avutil.RescaleTime(1, avutil.Rational{Num: int(v.Num), Den: int(v.Den)}, avutil.Rational{Num: 1, Den: unit})
	}
	m := &p.MasteringDisplay
	m.Present = true
	if display.HasPrimaries != 0 {
		points := [][2]*int{{&m.RedX, &m.RedY}, {&m.GreenX, &m.GreenY}, {&m.BlueX, &m.BlueY}, {&m.WhiteX, &m.WhiteY}}
		for i, point := range append(display.Primaries[:], display.WhitePoint) {
			*points[i][0], *points[i][1] = int(scale(point[0], 50000)), int(scale(point[1], 50000))
		}
	}
	if display.HasLuminance != 0 {
		m.LuminanceMax, m.LuminanceMin = scale(display.MaxLuminance, 10000), scale(display.MinLuminance, 10000)
	}
}

// setOwn applies the options that have the names of the command x264.
//
// Parameters:
//   - p: the settings.
func (o *options) setOwn(p *x264.Parameters) error {
	if text := o.String("x264opts", ""); text != "" {
		for option := range strings.SplitSeq(text, ":") {
			name, value, _ := strings.Cut(option, "=")
			if value == "" {
				value = "1"
			}
			if err := p.Parse(name, value); errors.Is(err, x264.ErrOptionName) {
				return fmt.Errorf("bad option '%s': '%s'", name, value)
			} else if err != nil {
				return fmt.Errorf("bad value for '%s': '%s'", name, value)
			}
		}
	}
	if o.avcIntraClass >= 0 {
		p.RepeatHeaders = true // This format has no separate header.
	}
	pairs, err := avutil.ParsePairs(o.String("x264-params", ""), "=", ":")
	if err != nil {
		return fmt.Errorf("x264-params: %w", err)
	}
	for _, pair := range pairs {
		if err := p.Parse(pair[0], pair[1]); err != nil {
			o.Warnings = append(o.Warnings, fmt.Sprintf("Error parsing option '%s = %s'.", pair[0], pair[1]))
		}
	}
	return nil
}
