// The options of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/base.c in x264 core 165, commit b35605ac.

package x264

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// These are the errors of [Parameters.Parse].
var (
	ErrOptionName  = errors.New("x264: unknown option")
	ErrOptionValue = errors.New("x264: invalid value")
)

// These are the names of the values of some options. An empty name is a value that an option cannot select.
var (
	directNames      = []string{"none", "spatial", "temporal", "auto"}
	motionNames      = []string{"dia", "hex", "umh", "esa", "tesa"}
	pyramidNames     = []string{"none", "strict", "normal"}
	overscanNames    = []string{"undef", "show", "crop"}
	videoFormatNames = []string{"component", "pal", "ntsc", "secam", "mac", "undef"}
	rangeNames       = []string{"off", "on"}
	hrdNames         = []string{"none", "vbr", "cbr"}
	flavorNames      = []string{"panasonic", "sony"}
	primariesNames   = []string{
		"", "bt709", "undef", "", "bt470m", "bt470bg", "smpte170m", "smpte240m", "film", "bt2020", "smpte428", "smpte431", "smpte432",
	}
	transferNames = []string{
		"", "bt709", "undef", "", "bt470m", "bt470bg", "smpte170m", "smpte240m", "linear", "log100", "log316", "iec61966-2-4",
		"bt1361e", "iec61966-2-1", "bt2020-10", "bt2020-12", "smpte2084", "smpte428", "arib-std-b67",
	}
	matrixNames = []string{
		"GBR", "bt709", "undef", "", "fcc", "bt470bg", "smpte170m", "smpte240m", "YCgCo", "bt2020nc", "bt2020c", "smpte2085",
		"chroma-derived-nc", "chroma-derived-c", "ICtCp",
	}
)

// parseInteger reads a number. The prefix 0x is for base 16, and the prefix 0 is for base 8.
//
// Parameters:
//   - text: the number.
func parseInteger(text string) (int, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(text), 0, 64)
	if err != nil {
		return 0, ErrOptionValue
	}
	return int(clip(v, math.MinInt32, math.MaxInt32)), nil
}

// parseFloat reads a number with a fraction.
//
// Parameters:
//   - text: the number.
func parseFloat(text string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, ErrOptionValue
	}
	return v, nil
}

// parseBool reads a condition.
//
// Parameters:
//   - text: the condition.
func parseBool(text string) (bool, error) {
	switch strings.ToLower(text) {
	case "1", "true", "yes":
		return true, nil
	case "0", "false", "no":
		return false, nil
	}
	return false, ErrOptionValue
}

// parseName finds a name in a list. It returns the index.
//
// Parameters:
//   - text: the name. Upper case and lower case are the same.
//   - names: the list.
func parseName(text string, names []string) (int, error) {
	for i, name := range names {
		if name != "" && strings.EqualFold(name, text) {
			return i, nil
		}
	}
	return 0, ErrOptionValue
}

// parseMatrix reads a quantization matrix.
//
// Parameters:
//   - text: the elements with commas between them.
//   - matrix: gets the elements.
func parseMatrix(text string, matrix []uint8) error {
	fields := strings.Split(text, ",")
	if len(fields) < len(matrix) {
		return ErrOptionValue
	}
	for i := range matrix {
		v, err := strconv.Atoi(strings.TrimSpace(fields[i]))
		if err != nil || v < 1 || v > 255 {
			return ErrOptionValue
		}
		matrix[i] = uint8(v)
	}
	return nil
}

// option changes a setting.
type option struct {
	flag bool // The option does not need a value.
	set  func(p *Parameters, value string) error
}

// flagOption returns an option for a condition.
//
// Parameters:
//   - field: returns the setting.
func flagOption(field func(p *Parameters) *bool) option {
	return option{true, func(p *Parameters, value string) (err error) {
		*field(p), err = parseBool(value)
		return err
	}}
}

// integerOption returns an option for a number.
//
// Parameters:
//   - field: returns the setting.
//   - automatic: the number for the text "auto", or 0.
func integerOption[T ~int](field func(p *Parameters) *T, automatic ...int) option {
	return option{false, func(p *Parameters, value string) error {
		if len(automatic) > 0 && strings.EqualFold(value, "auto") {
			*field(p) = T(automatic[0])
			return nil
		}
		v, err := parseInteger(value)
		*field(p) = T(v)
		return err
	}}
}

// levelOption returns an option for a number that also accepts a condition.
//
// Parameters:
//   - field: returns the setting.
func levelOption[T ~int](field func(p *Parameters) *T) option {
	return option{true, func(p *Parameters, value string) error {
		// The value 1 is both a condition and a number.
		on, err := parseBool(value)
		if err == nil && (!on || value != "1") {
			*field(p) = T(toInt(on))
			return nil
		}
		v, err := parseInteger(value)
		*field(p) = T(v)
		return err
	}}
}

// floatOption returns an option for a number with a fraction.
//
// Parameters:
//   - field: returns the setting.
func floatOption(field func(p *Parameters) *float32) option {
	return option{false, func(p *Parameters, value string) error {
		v, err := parseFloat(value)
		*field(p) = float32(v)
		return err
	}}
}

// textOption returns an option for a text.
//
// Parameters:
//   - fields: returns the settings.
func textOption(fields func(p *Parameters) []*string) option {
	return option{false, func(p *Parameters, value string) error {
		for _, field := range fields(p) {
			*field = value
		}
		return nil
	}}
}

// nameOption returns an option that selects a name from a list.
//
// Parameters:
//   - names: the list.
//   - field: returns the setting.
func nameOption[T ~int](names []string, field func(p *Parameters) *T) option {
	return option{false, func(p *Parameters, value string) error {
		v, err := parseName(value, names)
		if err == nil {
			*field(p) = T(v)
		}
		return err
	}}
}

// matrixOption returns an option for quantization matrices.
//
// Parameters:
//   - fields: returns the matrices.
func matrixOption(fields func(p *Parameters) [][]uint8) option {
	return option{false, func(p *Parameters, value string) error {
		p.Matrix = MatrixCustom
		for _, matrix := range fields(p) {
			if err := parseMatrix(value, matrix); err != nil {
				return err
			}
		}
		return nil
	}}
}

// scan reads the parts of a text. It returns true if all parts are present.
//
// Parameters:
//   - text: the text.
//   - format: the format of the text. Refer to [fmt.Sscanf].
//   - parts: gets the parts.
func scan(text, format string, parts ...any) bool {
	n, _ := fmt.Sscanf(text, format, parts...)
	return n == len(parts)
}

// scanPair reads two parts with one of some separators.
//
// Parameters:
//   - text: the text.
//   - verb: the format of a part.
//   - separators: the separators.
//   - a, b: gets the parts.
func scanPair(text, verb, separators string, a, b any) bool {
	for _, separator := range separators {
		if scan(text, verb+string(separator)+verb, a, b) {
			return true
		}
	}
	return false
}

// options has the options by name. Aliases are in optionAliases.
var options = map[string]option{
	"asm": {true, func(*Parameters, string) error { return nil }},

	"threads":           integerOption(func(p *Parameters) *int { return &p.Threads }, Automatic),
	"lookahead-threads": integerOption(func(p *Parameters) *int { return &p.LookaheadThreads }, Automatic),
	"sliced-threads":    flagOption(func(p *Parameters) *bool { return &p.SlicedThreads }),
	"sync-lookahead":    integerOption(func(p *Parameters) *int { return &p.SyncLookahead }, -1),
	"deterministic":     flagOption(func(p *Parameters) *bool { return &p.Deterministic }),
	"cpu-independent":   flagOption(func(p *Parameters) *bool { return &p.PortableChoices }),
	"level":             {false, setLevel},
	"bluray-compat":     flagOption(func(p *Parameters) *bool { return &p.Bluray }),
	"avcintra-class":    integerOption(func(p *Parameters) *int { return &p.AVCIntraClass }),
	"avcintra-flavor":   nameOption(flavorNames, func(p *Parameters) *AVCIntraFlavor { return &p.AVCIntraFlavor }),
	"sar": {false, func(p *Parameters, value string) error {
		if !scanPair(value, "%d", ":/", &p.Usability.SampleWidth, &p.Usability.SampleHeight) {
			return ErrOptionValue
		}
		return nil
	}},
	"overscan":    nameOption(overscanNames, func(p *Parameters) *int { return &p.Usability.Overscan }),
	"videoformat": nameOption(videoFormatNames, func(p *Parameters) *int { return &p.Usability.VideoFormat }),
	"fullrange":   nameOption(rangeNames, func(p *Parameters) *int { return &p.Usability.FullRange }),
	"colorprim":   nameOption(primariesNames, func(p *Parameters) *int { return &p.Usability.Primaries }),
	"transfer":    nameOption(transferNames, func(p *Parameters) *int { return &p.Usability.Transfer }),
	"colormatrix": nameOption(matrixNames, func(p *Parameters) *int { return &p.Usability.Matrix }),
	"chromaloc": {false, func(p *Parameters, value string) (err error) {
		p.Usability.ChromaLocation, err = parseInteger(value)
		if p.Usability.ChromaLocation < 0 || p.Usability.ChromaLocation > 5 {
			return ErrOptionValue
		}
		return err
	}},
	"mastering-display":    {false, setMasteringDisplay},
	"cll":                  {false, setContentLight},
	"alternative-transfer": nameOption(transferNames, func(p *Parameters) *int { return &p.AlternativeTransfer }),
	"fps":                  {false, setRate},
	"ref":                  integerOption(func(p *Parameters) *int { return &p.References }),
	"dpb-size":             integerOption(func(p *Parameters) *int { return &p.DecodedBufferSize }),
	"keyint": {false, func(p *Parameters, value string) (err error) {
		if strings.Contains(value, "infinite") {
			p.KeyframeMax = KeyframesNever
			return nil
		}
		p.KeyframeMax, err = parseInteger(value)
		return err
	}},
	"min-keyint": {false, func(p *Parameters, value string) (err error) {
		p.KeyframeMin, err = parseInteger(value)
		p.KeyframeMax = max(p.KeyframeMax, p.KeyframeMin)
		return err
	}},
	"scenecut":      levelOption(func(p *Parameters) *int { return &p.SceneCut }),
	"intra-refresh": flagOption(func(p *Parameters) *bool { return &p.IntraRefresh }),
	"bframes":       integerOption(func(p *Parameters) *int { return &p.BFrames }),
	"b-adapt":       levelOption(func(p *Parameters) *AdaptMode { return &p.BAdapt }),
	"b-bias":        integerOption(func(p *Parameters) *int { return &p.BBias }),
	"b-pyramid": {false, func(p *Parameters, value string) error {
		v, err := parseName(value, pyramidNames)
		if err != nil {
			v, err = parseInteger(value)
		}
		p.BPyramid = PyramidMode(v)
		return err
	}},
	"open-gop": flagOption(func(p *Parameters) *bool { return &p.OpenGOP }),
	"nf": {true, func(p *Parameters, value string) error {
		off, err := parseBool(value)
		p.Deblock = !off
		return err
	}},
	"filter": {true, func(p *Parameters, value string) (err error) {
		switch {
		case scanPair(value, "%d", ":,", &p.DeblockAlpha, &p.DeblockBeta):
			p.Deblock = true
		case scan(value, "%d", &p.DeblockAlpha):
			p.Deblock, p.DeblockBeta = true, p.DeblockAlpha
		default:
			p.Deblock, err = parseBool(value)
		}
		return err
	}},
	"slice-max-size": integerOption(func(p *Parameters) *int { return &p.SliceMaxSize }),
	"slice-max-mbs":  integerOption(func(p *Parameters) *int { return &p.SliceMaxMacroblocks }),
	"slice-min-mbs":  integerOption(func(p *Parameters) *int { return &p.SliceMinMacroblocks }),
	"slices":         integerOption(func(p *Parameters) *int { return &p.Slices }),
	"slices-max":     integerOption(func(p *Parameters) *int { return &p.SlicesMax }),
	"cabac":          flagOption(func(p *Parameters) *bool { return &p.CABAC }),
	"cabac-idc":      integerOption(func(p *Parameters) *int { return &p.CABACInit }),
	"interlaced":     flagOption(func(p *Parameters) *bool { return &p.Interlaced }),
	"tff": {true, func(p *Parameters, value string) (err error) {
		p.Interlaced, err = parseBool(value)
		p.TopFieldFirst = p.Interlaced
		return err
	}},
	"bff": {true, func(p *Parameters, value string) (err error) {
		p.Interlaced, err = parseBool(value)
		p.TopFieldFirst = !p.Interlaced
		return err
	}},
	"constrained-intra": flagOption(func(p *Parameters) *bool { return &p.ConstrainedIntra }),
	"cqm": {false, func(p *Parameters, value string) error {
		switch {
		case strings.Contains(value, "flat"):
			p.Matrix = MatrixFlat
		case strings.Contains(value, "jvt"):
			p.Matrix = MatrixJVT
		default:
			p.MatrixFile = value
		}
		return nil
	}},
	"cqmfile": textOption(func(p *Parameters) []*string { return []*string{&p.MatrixFile} }),
	"cqm4": matrixOption(func(p *Parameters) [][]uint8 {
		return [][]uint8{p.Matrices4[0][:], p.Matrices4[1][:], p.Matrices4[2][:], p.Matrices4[3][:]}
	}),
	"cqm8": matrixOption(func(p *Parameters) [][]uint8 {
		return [][]uint8{p.Matrices8[0][:], p.Matrices8[1][:], p.Matrices8[2][:], p.Matrices8[3][:]}
	}),
	"cqm4i":  matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[0][:], p.Matrices4[2][:]} }),
	"cqm4p":  matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[1][:], p.Matrices4[3][:]} }),
	"cqm4iy": matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[0][:]} }),
	"cqm4ic": matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[2][:]} }),
	"cqm4py": matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[1][:]} }),
	"cqm4pc": matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices4[3][:]} }),
	"cqm8i":  matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices8[0][:], p.Matrices8[2][:]} }),
	"cqm8p":  matrixOption(func(p *Parameters) [][]uint8 { return [][]uint8{p.Matrices8[1][:], p.Matrices8[3][:]} }),

	"log":      integerOption(func(p *Parameters) *LogLevel { return &p.LogLevel }),
	"dump-yuv": textOption(func(p *Parameters) []*string { return []*string{&p.DumpFile} }),
	"analyse":  {false, setPartitions},

	"8x8dct":           flagOption(func(p *Parameters) *bool { return &p.Analysis.Transform8x8 }),
	"weightb":          flagOption(func(p *Parameters) *bool { return &p.Analysis.WeightedB }),
	"weightp":          integerOption(func(p *Parameters) *int { return &p.Analysis.WeightedP }),
	"direct":           nameOption(directNames, func(p *Parameters) *DirectMode { return &p.Analysis.Direct }),
	"chroma-qp-offset": integerOption(func(p *Parameters) *int { return &p.Analysis.ChromaOffset }),
	"me":               nameOption(motionNames, func(p *Parameters) *MotionMethod { return &p.Analysis.Motion }),
	"merange":          integerOption(func(p *Parameters) *int { return &p.Analysis.MotionRange }),
	"mvrange":          integerOption(func(p *Parameters) *int { return &p.Analysis.VectorRange }),
	"mvrange-thread":   integerOption(func(p *Parameters) *int { return &p.Analysis.VectorRangeThread }),
	"subme":            integerOption(func(p *Parameters) *int { return &p.Analysis.Subpixel }),
	"psy-rd": {false, func(p *Parameters, value string) error {
		a := &p.Analysis
		if !scanPair(value, "%f", ":,|", &a.PsyRD, &a.PsyTrellis) {
			a.PsyTrellis = 0
			if !scan(value, "%f", &a.PsyRD) {
				a.PsyRD = 0
			}
		}
		return nil
	}},
	"psy":            flagOption(func(p *Parameters) *bool { return &p.Analysis.Psy }),
	"chroma-me":      flagOption(func(p *Parameters) *bool { return &p.Analysis.ChromaMotion }),
	"mixed-refs":     flagOption(func(p *Parameters) *bool { return &p.Analysis.MixedReferences }),
	"trellis":        integerOption(func(p *Parameters) *int { return &p.Analysis.Trellis }),
	"fast-pskip":     flagOption(func(p *Parameters) *bool { return &p.Analysis.FastSkip }),
	"dct-decimate":   flagOption(func(p *Parameters) *bool { return &p.Analysis.Decimate }),
	"deadzone-inter": integerOption(func(p *Parameters) *int { return &p.Analysis.DeadZone[0] }),
	"deadzone-intra": integerOption(func(p *Parameters) *int { return &p.Analysis.DeadZone[1] }),
	"nr":             integerOption(func(p *Parameters) *int { return &p.Analysis.NoiseReduction }),
	"bitrate": {false, func(p *Parameters, value string) (err error) {
		p.Rate.Bitrate, err = parseInteger(value)
		p.Rate.Method = RateAverage
		return err
	}},
	"qp": {false, func(p *Parameters, value string) (err error) {
		p.Rate.Quantizer, err = parseInteger(value)
		p.Rate.Method = RateConstantQuantizer
		return err
	}},
	"crf": {false, func(p *Parameters, value string) error {
		v, err := parseFloat(value)
		p.Rate.Quality, p.Rate.Method = float32(v), RateConstantQuality
		return err
	}},
	"crf-max":      floatOption(func(p *Parameters) *float32 { return &p.Rate.QualityMax }),
	"rc-lookahead": integerOption(func(p *Parameters) *int { return &p.Rate.Lookahead }),
	"qpmin":        integerOption(func(p *Parameters) *int { return &p.Rate.QuantizerMin }),
	"qpmax":        integerOption(func(p *Parameters) *int { return &p.Rate.QuantizerMax }),
	"qpstep":       integerOption(func(p *Parameters) *int { return &p.Rate.QuantizerStep }),
	"ratetol": {false, func(p *Parameters, value string) error {
		if strings.HasPrefix(value, "inf") {
			p.Rate.Tolerance = 1e9
			return nil
		}
		v, err := parseFloat(value)
		p.Rate.Tolerance = float32(v)
		return err
	}},
	"vbv-maxrate": integerOption(func(p *Parameters) *int { return &p.Rate.BufferRate }),
	"vbv-bufsize": integerOption(func(p *Parameters) *int { return &p.Rate.BufferSize }),
	"vbv-init":    floatOption(func(p *Parameters) *float32 { return &p.Rate.BufferStart }),
	"ipratio":     floatOption(func(p *Parameters) *float32 { return &p.Rate.IPFactor }),
	"pbratio":     floatOption(func(p *Parameters) *float32 { return &p.Rate.PBFactor }),
	"aq-mode":     integerOption(func(p *Parameters) *AQMode { return &p.Rate.AQ }),
	"aq-strength": floatOption(func(p *Parameters) *float32 { return &p.Rate.AQStrength }),
	"pass": {false, func(p *Parameters, value string) error {
		pass, err := parseInteger(value)
		pass = clip(pass, 0, 3)
		p.Rate.WriteStatistics, p.Rate.ReadStatistics = pass&1 != 0, pass&2 != 0
		return err
	}},
	"stats":    textOption(func(p *Parameters) []*string { return []*string{&p.Rate.StatisticsIn, &p.Rate.StatisticsOut} }),
	"qcomp":    floatOption(func(p *Parameters) *float32 { return &p.Rate.Compress }),
	"mbtree":   flagOption(func(p *Parameters) *bool { return &p.Rate.MacroblockTree }),
	"qblur":    floatOption(func(p *Parameters) *float32 { return &p.Rate.QuantizerBlur }),
	"cplxblur": floatOption(func(p *Parameters) *float32 { return &p.Rate.ComplexityBlur }),
	"zones":    textOption(func(p *Parameters) []*string { return []*string{&p.Rate.ZoneText} }),
	"crop-rect": {false, func(p *Parameters, value string) error {
		if !scan(value, "%d,%d,%d,%d", &p.Crop.Left, &p.Crop.Top, &p.Crop.Right, &p.Crop.Bottom) {
			return ErrOptionValue
		}
		return nil
	}},
	"psnr":   flagOption(func(p *Parameters) *bool { return &p.Analysis.PSNR }),
	"ssim":   flagOption(func(p *Parameters) *bool { return &p.Analysis.SSIM }),
	"aud":    flagOption(func(p *Parameters) *bool { return &p.Delimiters }),
	"sps-id": integerOption(func(p *Parameters) *int { return &p.SetID }),
	"global-header": {true, func(p *Parameters, value string) error {
		global, err := parseBool(value)
		p.RepeatHeaders = !global
		return err
	}},
	"repeat-headers": flagOption(func(p *Parameters) *bool { return &p.RepeatHeaders }),
	"annexb":         flagOption(func(p *Parameters) *bool { return &p.AnnexB }),
	"force-cfr": {true, func(p *Parameters, value string) error {
		constant, err := parseBool(value)
		p.VariableRate = !constant
		return err
	}},
	"nal-hrd":         nameOption(hrdNames, func(p *Parameters) *HRDMode { return &p.HRD }),
	"filler":          flagOption(func(p *Parameters) *bool { return &p.Rate.Filler }),
	"pic-struct":      flagOption(func(p *Parameters) *bool { return &p.PictureStructure }),
	"fake-interlaced": flagOption(func(p *Parameters) *bool { return &p.FakeInterlaced }),
	"frame-packing":   integerOption(func(p *Parameters) *int { return &p.FramePacking }),
	"stitchable":      flagOption(func(p *Parameters) *bool { return &p.Stitchable }),

	// This port does not use OpenCL. The options have no effect.
	"opencl":        {true, func(*Parameters, string) error { return nil }},
	"opencl-clbin":  {false, func(*Parameters, string) error { return nil }},
	"opencl-device": {false, func(*Parameters, string) error { return nil }},
}

// optionAliases has other names of options.
var optionAliases = map[string]string{
	"n-deterministic": "deterministic", "level-idc": "level", "frameref": "ref", "keyint-min": "min-keyint", "deblock": "filter",
	"partitions": "analyse", "weight-b": "weightb", "direct-pred": "direct", "me-range": "merange", "mv-range": "mvrange",
	"mv-range-thread": "mvrange-thread", "subq": "subme", "qp-constant": "qp", "qp-min": "qpmin", "qp-max": "qpmax",
	"qp-step": "qpstep", "ip-factor": "ipratio", "pb-factor": "pbratio", "cplx-blur": "cplxblur",
}

// Parse changes the setting with a name. The names and values are the same as for the command x264.
//
// Parameters:
//   - name: the name. The prefix "no" inverts a condition.
//   - value: the value, or an empty string for an option that does not need one.
func (p *Parameters) Parse(name, value string) error {
	empty := value == ""
	if empty {
		value = "true"
	}
	value = strings.TrimPrefix(value, "=")
	name = strings.ReplaceAll(name, "_", "-")
	if inverse, ok := strings.CutPrefix(name, "no"); ok {
		name = strings.TrimPrefix(inverse, "-")
		on, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%w: %s", err, name)
		}
		value = strconv.FormatBool(!on)
	}
	if alias, ok := optionAliases[name]; ok {
		name = alias
	}
	o, ok := options[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrOptionName, name)
	}
	err := o.set(p, value)
	if err == nil && empty && !o.flag {
		err = ErrOptionValue
	}
	if err != nil {
		return fmt.Errorf("%w: %s=%s", err, name, value)
	}
	return nil
}

// setLevel changes the level.
//
// Parameters:
//   - p: the settings.
//   - value: the level, such as 4.1, 41 or 1b.
func setLevel(p *Parameters, value string) (err error) {
	if value == "1b" {
		p.Level = 9
		return nil
	}
	v, err := parseFloat(value)
	if v < 7 {
		p.Level = int(float64(10*v) + 0.5)
		return err
	}
	p.Level, err = parseInteger(value)
	return err
}

// setMasteringDisplay changes the description of the display.
//
// Parameters:
//   - p: the settings.
//   - value: the description, or "undef".
func setMasteringDisplay(p *Parameters, value string) error {
	m := &p.MasteringDisplay
	if strings.EqualFold(value, "undef") {
		m.Present = false
		return nil
	}
	m.Present = scan(
		value, "G(%d,%d)B(%d,%d)R(%d,%d)WP(%d,%d)L(%d,%d)", &m.GreenX, &m.GreenY, &m.BlueX, &m.BlueY, &m.RedX, &m.RedY,
		&m.WhiteX, &m.WhiteY, &m.LuminanceMax, &m.LuminanceMin,
	)
	if !m.Present {
		return ErrOptionValue
	}
	return nil
}

// setContentLight changes the light levels.
//
// Parameters:
//   - p: the settings.
//   - value: the two levels, or "undef".
func setContentLight(p *Parameters, value string) error {
	c := &p.ContentLight
	if strings.EqualFold(value, "undef") {
		c.Present = false
		return nil
	}
	c.Present = scan(value, "%d,%d", &c.MaxContentLevel, &c.MaxAverage)
	if !c.Present {
		return ErrOptionValue
	}
	return nil
}

// setRate changes the number of pictures each second.
//
// Parameters:
//   - p: the settings.
//   - value: a fraction or a number.
func setRate(p *Parameters, value string) error {
	var num, den int64
	if scan(value, "%d/%d", &num, &den) {
		if num < 1 || num > math.MaxUint32 || den < 1 || den > math.MaxUint32 {
			return ErrOptionValue
		}
		p.RateNum, p.RateDen = uint32(num), uint32(den)
		return nil
	}
	rate, err := parseFloat(value)
	switch {
	case err != nil:
		return err
	case rate < 0.0005 || rate > math.MaxInt32:
		return ErrOptionValue
	case rate <= math.MaxInt32/1000.0:
		p.RateNum, p.RateDen = uint32(float64(rate*1000)+0.5), 1000
	default:
		p.RateNum, p.RateDen = uint32(rate), 1
	}
	return nil
}

// setPartitions changes the partitions that the encoder examines.
//
// Parameters:
//   - p: the settings.
//   - value: the names of the partitions.
func setPartitions(p *Parameters, value string) error {
	p.Analysis.Inter = 0
	if strings.Contains(value, "all") {
		p.Analysis.Inter = math.MaxUint32
	}
	names := map[string]uint{
		"i4x4": PartitionI4x4, "i8x8": PartitionI8x8, "p8x8": PartitionP8x8, "p4x4": PartitionP4x4, "b8x8": PartitionB8x8,
	}
	for name, bit := range names {
		if strings.Contains(value, name) {
			p.Analysis.Inter |= bit
		}
	}
	return nil
}

// String returns the name of the mode.
func (m PyramidMode) String() string { return pyramidNames[m] }

// optionText collects a text with options.
type optionText struct{ strings.Builder }

// add writes an option.
//
// Parameters:
//   - format, args: refer to [fmt.Fprintf].
func (t *optionText) add(format string, args ...any) {
	values := make([]any, len(args))
	for i, arg := range args {
		values[i] = arg
		if condition, ok := arg.(bool); ok {
			values[i] = toInt(condition)
		}
	}
	fmt.Fprintf(t, format, values...)
}

// interlacedName returns the name of the order of the fields.
func (p *Parameters) interlacedName() string {
	switch {
	case p.Interlaced:
		return pick(p.TopFieldFirst, "tff", "bff")
	case p.FakeInterlaced:
		return "fake"
	}
	return "0"
}

// keyframeName returns the largest distance between two keyframes.
func (p *Parameters) keyframeName() string {
	if p.KeyframeMax == KeyframesNever {
		return "infinite"
	}
	return strconv.Itoa(p.KeyframeMax)
}

// text returns the settings as a text. The text is the same as the text of the C version, because the encoder writes it to the
// stream and to the file with statistics.
//
// Parameters:
//   - resolution: also write the size of the pictures.
func (p *Parameters) text(resolution bool) string {
	var t optionText
	a, r := &p.Analysis, &p.Rate
	if resolution {
		t.add("%dx%d fps=%d/%d timebase=%d/%d bitdepth=%d ", p.Width, p.Height, p.RateNum, p.RateDen, p.TimeNum, p.TimeDen, p.Depth)
	}
	t.add("cabac=%d ref=%d deblock=%d:%d:%d", p.CABAC, p.References, p.Deblock, p.DeblockAlpha, p.DeblockBeta)
	// The format of C does not write the prefix before a zero.
	hex := func(v uint) string {
		if v == 0 {
			return "0"
		}
		return fmt.Sprintf("%#x", v)
	}
	t.add(" analyse=%s:%s me=%s subme=%d psy=%d", hex(a.Intra), hex(a.Inter), motionNames[a.Motion], a.Subpixel, a.Psy)
	if a.Psy {
		t.add(" psy_rd=%.2f:%.2f", float64(a.PsyRD), float64(a.PsyTrellis))
	}
	t.add(" mixed_ref=%d me_range=%d chroma_me=%d trellis=%d", a.MixedReferences, a.MotionRange, a.ChromaMotion, a.Trellis)
	t.add(" 8x8dct=%d cqm=%d deadzone=%d,%d fast_pskip=%d", a.Transform8x8, p.Matrix, a.DeadZone[0], a.DeadZone[1], a.FastSkip)
	t.add(" chroma_qp_offset=%d threads=%d lookahead_threads=%d", a.ChromaOffset, p.Threads, p.LookaheadThreads)
	t.add(" sliced_threads=%d", p.SlicedThreads)
	slices := []struct {
		name  string
		value int
	}{
		{"slices", p.Slices}, {"slices_max", p.SlicesMax}, {"slice_max_size", p.SliceMaxSize},
		{"slice_max_mbs", p.SliceMaxMacroblocks}, {"slice_min_mbs", p.SliceMinMacroblocks},
	}
	for _, s := range slices {
		if s.value != 0 {
			t.add(" %s=%d", s.name, s.value)
		}
	}
	t.add(" nr=%d decimate=%d interlaced=%s bluray_compat=%d", a.NoiseReduction, a.Decimate, p.interlacedName(), p.Bluray)
	if p.Stitchable {
		t.add(" stitchable=1")
	}
	t.add(" constrained_intra=%d bframes=%d", p.ConstrainedIntra, p.BFrames)
	if p.BFrames != 0 {
		t.add(" b_pyramid=%d b_adapt=%d b_bias=%d direct=%d", p.BPyramid, p.BAdapt, p.BBias, a.Direct)
		t.add(" weightb=%d open_gop=%d", a.WeightedB, p.OpenGOP)
	}
	t.add(" weightp=%d", max(a.WeightedP, 0))
	t.add(" keyint=%s", p.keyframeName())
	t.add(" keyint_min=%d scenecut=%d intra_refresh=%d", p.KeyframeMin, p.SceneCut, p.IntraRefresh)
	p.rateText(&t, r)
	if p.Crop != (CropRectangle{}) {
		t.add(" crop_rect=%d,%d,%d,%d", p.Crop.Left, p.Crop.Top, p.Crop.Right, p.Crop.Bottom)
	}
	if m := &p.MasteringDisplay; m.Present {
		t.add(" mastering-display=G(%d,%d)B(%d,%d)", m.GreenX, m.GreenY, m.BlueX, m.BlueY)
		t.add("R(%d,%d)WP(%d,%d)L(%d,%d)", m.RedX, m.RedY, m.WhiteX, m.WhiteY, m.LuminanceMax, m.LuminanceMin)
	}
	if p.ContentLight.Present {
		t.add(" cll=%d,%d", p.ContentLight.MaxContentLevel, p.ContentLight.MaxAverage)
	}
	if p.FramePacking >= 0 {
		t.add(" frame-packing=%d", p.FramePacking)
	}
	if r.Method != RateConstantQuantizer || r.Quantizer != 0 {
		t.add(" ip_ratio=%.2f", float64(r.IPFactor))
		if p.BFrames != 0 && !r.MacroblockTree {
			t.add(" pb_ratio=%.2f", float64(r.PBFactor))
		}
		t.add(" aq=%d", r.AQ)
		if r.AQ != AQNone {
			t.add(":%.2f", float64(r.AQStrength))
		}
		if r.ZoneText != "" {
			t.add(" zones=%s", r.ZoneText)
		} else if len(r.Zones) > 0 {
			t.add(" zones")
		}
	}
	return t.String()
}

// rateText writes the settings of the rate control.
//
// Parameters:
//   - t: gets the text.
//   - r: the settings.
func (p *Parameters) rateText(t *optionText, r *RateParameters) {
	if r.MacroblockTree || r.BufferSize != 0 {
		t.add(" rc_lookahead=%d", r.Lookahead)
	}
	method := "cqp"
	switch r.Method {
	case RateAverage:
		switch {
		case r.ReadStatistics:
			method = "2pass"
		case r.BufferRate == r.Bitrate:
			method = "cbr"
		default:
			method = "abr"
		}
	case RateConstantQuality:
		method = "crf"
	}
	t.add(" rc=%s mbtree=%d", method, r.MacroblockTree)
	if r.Method == RateConstantQuantizer {
		t.add(" qp=%d", r.Quantizer)
	} else {
		if r.Method == RateConstantQuality {
			t.add(" crf=%.1f", float64(r.Quality))
		} else {
			t.add(" bitrate=%d ratetol=%.1f", r.Bitrate, float64(r.Tolerance))
		}
		t.add(" qcomp=%.2f qpmin=%d qpmax=%d qpstep=%d", float64(r.Compress), r.QuantizerMin, r.QuantizerMax, r.QuantizerStep)
		if r.ReadStatistics {
			t.add(" cplxblur=%.1f qblur=%.1f", float64(r.ComplexityBlur), float64(r.QuantizerBlur))
		}
		if r.BufferSize != 0 {
			t.add(" vbv_maxrate=%d vbv_bufsize=%d", r.BufferRate, r.BufferSize)
			if r.Method == RateConstantQuality {
				t.add(" crf_max=%.1f", float64(r.QualityMax))
			}
		}
	}
	if r.BufferSize != 0 {
		t.add(" nal_hrd=%s filler=%d", hrdNames[p.HRD], r.Filler)
	}
}
