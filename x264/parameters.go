// The parameters of the x264 encoder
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

// Ported to Go from x264.h and common/base.c in x264 core 165, commit b35605ac.

package x264

import (
	"math"
	"strings"
)

// Colorspace is the arrangement of the samples in the input pictures.
type Colorspace int

// These are the values of [Colorspace]. The formats with two planes have pairs of chroma samples in the second plane.
const (
	Gray Colorspace = iota + 1
	YUV420
	YVU420
	NV12
	NV21
	YUV422
	YVU422
	NV16
	YUYV
	UYVY
	V210
	YUV444
	YVU444
	BGR
	BGRA
	RGB
	colorspaceEnd
)

// chroma returns the format of the chroma in the stream.
func (c Colorspace) chroma() chromaFormat {
	switch {
	case c >= YUV444:
		return chroma444
	case c >= YUV422:
		return chroma422
	case c >= YUV420:
		return chroma420
	}
	return chroma400
}

// These are flags for the partitions that the encoder examines.
const (
	PartitionI4x4 uint = 1 << 0 // 4x4 blocks in intra macroblocks.
	PartitionI8x8 uint = 1 << 1 // 8x8 blocks in intra macroblocks. It needs the 8x8 transform.
	PartitionP8x8 uint = 1 << 4 // 16x8, 8x16 and 8x8 blocks in P slices.
	PartitionP4x4 uint = 1 << 5 // 8x4, 4x8 and 4x4 blocks in P slices.
	PartitionB8x8 uint = 1 << 8 // 16x8, 8x16 and 8x8 blocks in B slices.
	partitionsAll      = PartitionI4x4 | PartitionI8x8 | PartitionP8x8 | PartitionP4x4 | PartitionB8x8
)

// DirectMode is the prediction of the vectors that the stream does not contain.
type DirectMode int

// These are the values of [DirectMode].
const (
	DirectNone DirectMode = iota
	DirectSpatial
	DirectTemporal
	DirectAuto
)

// MotionMethod is the method for the search of vectors.
type MotionMethod int

// These are the values of [MotionMethod].
const (
	MotionDiamond MotionMethod = iota
	MotionHexagon
	MotionMultiHexagon
	MotionExhaustive
	MotionTransformExhaustive
)

// MatrixPreset selects the quantization matrices.
type MatrixPreset int

// These are the values of [MatrixPreset].
const (
	MatrixFlat MatrixPreset = iota
	MatrixJVT
	MatrixCustom
)

// RateMethod is the method of the rate control.
type RateMethod int

// These are the values of [RateMethod].
const (
	RateConstantQuantizer RateMethod = iota
	RateConstantQuality
	RateAverage
)

// AQMode is the method that changes the quantizer in a picture.
type AQMode int

// These are the values of [AQMode].
const (
	AQNone AQMode = iota
	AQVariance
	AQAutoVariance
	AQAutoVarianceBiased
)

// AdaptMode is the method that selects the number of B pictures.
type AdaptMode int

// These are the values of [AdaptMode].
const (
	AdaptNone AdaptMode = iota
	AdaptFast
	AdaptTrellis
)

// PyramidMode tells if B pictures can be references.
type PyramidMode int

// These are the values of [PyramidMode].
const (
	PyramidNone PyramidMode = iota
	PyramidStrict
	PyramidNormal
)

// These are the values of the parameter WeightedP.
const (
	weightFake = iota - 1 // Only the rate control uses the weights.
	weightNone
	weightSimple
	weightSmart
)

// HRDMode selects the data for the hypothetical reference decoder.
type HRDMode int

// These are the values of [HRDMode].
const (
	HRDNone HRDMode = iota
	HRDVariable
	HRDConstant
)

// AVCIntraFlavor is the variant of the AVC-Intra format.
type AVCIntraFlavor int

// These are the values of [AVCIntraFlavor].
const (
	FlavorPanasonic AVCIntraFlavor = iota
	FlavorSony
)

// LogLevel is the importance of a message.
type LogLevel int

// These are the values of [LogLevel].
const (
	LogNone LogLevel = iota - 1
	LogError
	LogWarning
	LogInfo
	LogDebug
)

// These are special values of parameters.
const (
	Automatic      = 0       // The encoder selects the value of Threads, LookaheadThreads and KeyframeMin.
	KeyframesNever = 1 << 30 // The encoder writes one keyframe only.
)

// Zone changes the rate control for a part of the video.
type Zone struct {
	Start, End     int         // The numbers of the first and the last picture.
	ForceQuantizer bool        // Use Quantizer. If false, use BitrateFactor.
	Quantizer      int         // The quantizer.
	BitrateFactor  float32     // The factor for the bit rate.
	Parameters     *Parameters // Other parameters for the zone, or nil.
}

// Usability describes the video for a player.
type Usability struct {
	SampleWidth, SampleHeight int // The aspect ratio of a sample, or zero.
	Overscan                  int // 0 for not known, 1 to show all of the picture, 2 to crop it.
	VideoFormat               int // The index in the table of the standard.
	FullRange                 int // 1 if the samples use the full range, or -1 for the default.
	Primaries                 int // The index in the table of the standard.
	Transfer                  int // The index in the table of the standard.
	Matrix                    int // The index in the table of the standard, or -1 for the default.
	ChromaLocation            int // The position of the chroma samples.
}

// AnalysisParameters control the decisions for the macroblocks.
type AnalysisParameters struct {
	Intra, Inter      uint         // The partitions for I slices and for other slices.
	Transform8x8      bool         // Use the 8x8 transform.
	WeightedP         int          // The weights for P slices: 0 for none, 1 for simple, 2 for smart.
	WeightedB         bool         // Use implicit weights for B slices.
	Direct            DirectMode   // The prediction of vectors.
	ChromaOffset      int          // The offset of the quantizer for the chroma.
	Motion            MotionMethod // The method for the search of vectors.
	MotionRange       int          // The range of the search, in pixels.
	VectorRange       int          // The longest vector in pixels, or -1 for the limit of the level.
	VectorRangeThread int          // The space between two threads, or -1 for the default.
	Subpixel          int          // The quality of the search between the pixels and of the decisions, from 0 to 11.
	ChromaMotion      bool         // The search uses the chroma.
	MixedReferences   bool         // Each partition can have its own reference picture.
	Trellis           int          // The trellis quantization: 0 for none, 1 for the final macroblock, 2 for all decisions.
	FastSkip          bool         // Find macroblocks without data early.
	Decimate          bool         // Remove blocks with only small coefficients.
	NoiseReduction    int          // The strength of the noise reduction.
	PsyRD             float32      // The strength of the decisions that keep detail.
	PsyTrellis        float32      // The strength of the trellis that keeps detail.
	Psy               bool         // Permit the two parameters above.
	Hints             bool         // Use the hints for the macroblocks in the pictures.
	UpdateHints       bool         // Change the hints to the result.
	DeadZone          [2]int       // The dead zones for the luma in inter and in intra macroblocks.
	PSNR, SSIM        bool         // Calculate the quality.
}

// RateParameters control the size of the stream.
type RateParameters struct {
	Method          RateMethod // The method.
	Quantizer       int        // The quantizer for the method RateConstantQuantizer. Zero is lossless.
	QuantizerMin    int        // The smallest quantizer.
	QuantizerMax    int        // The largest quantizer.
	QuantizerStep   int        // The largest difference between two pictures.
	Bitrate         int        // The bit rate in kilobits each second.
	Quality         float32    // The quality for the method RateConstantQuality. A small number is a good quality.
	QualityMax      float32    // The worst quality that the buffer can cause.
	Tolerance       float32    // The permitted difference from the bit rate.
	BufferRate      int        // The bit rate that fills the buffer of the decoder, in kilobits each second.
	BufferSize      int        // The size of the buffer of the decoder, in kilobits.
	BufferStart     float32    // The initial content of the buffer: a fraction, or kilobits if it is more than one.
	IPFactor        float32    // The ratio between the quantizers of I and P pictures.
	PBFactor        float32    // The ratio between the quantizers of P and B pictures.
	Filler          bool       // Write filler data to keep a constant bit rate.
	AQ              AQMode     // The change of the quantizer in a picture.
	AQStrength      float32    // The strength of this change.
	MacroblockTree  bool       // Use better quantizers for blocks that later pictures use.
	Lookahead       int        // The number of pictures for the lookahead.
	WriteStatistics bool       // Write the file StatisticsOut.
	StatisticsOut   string     // The file for the first pass.
	ReadStatistics  bool       // Read the file StatisticsIn.
	StatisticsIn    string     // The file for the second pass.
	Compress        float32    // The change of the quantizer with the complexity. 0 is a constant bit rate, and 1 is a constant quantizer.
	QuantizerBlur   float32    // The filter for the quantizers in the second pass.
	ComplexityBlur  float32    // The filter for the complexity in the second pass.
	Zones           []Zone     // Changes for parts of the video.
	ZoneText        string     // The same as text.
}

// CropRectangle has the number of pixels to remove at each side.
type CropRectangle struct{ Left, Top, Right, Bottom int }

// MasteringDisplay describes the display of the author. The units of the colors are 0.00002, and the units of the luminance are
// 0.0001 candela for each square meter.
type MasteringDisplay struct {
	Present                      bool
	GreenX, GreenY, BlueX, BlueY int
	RedX, RedY, WhiteX, WhiteY   int
	LuminanceMax, LuminanceMin   int64
}

// ContentLight has the light levels of the video.
type ContentLight struct {
	Present                     bool
	MaxContentLevel, MaxAverage int
}

// Parameters has the settings of the encoder. Get the initial values from [DefaultParameters] or [PresetParameters].
type Parameters struct {
	Threads          int  // The number of pictures or slices to encode at the same time.
	LookaheadThreads int  // The number of threads for the lookahead.
	SlicedThreads    bool // Each thread encodes a slice of the same picture.
	Deterministic    bool // The output does not change between runs.
	PortableChoices  bool // The output does not change between computers. This port always operates in this mode.
	SyncLookahead    int  // The number of pictures between the lookahead and the encoder, or -1 for the default.

	Width, Height int
	Format        Colorspace
	Depth         int // The number of bits in a sample: 8 or 10.
	Level         int // The level times ten, 9 for the level 1b, or -1 for the default.
	PictureTotal  int // The number of pictures if it is known.
	HRD           HRDMode
	Usability     Usability

	References          int // The number of reference pictures.
	DecodedBufferSize   int // The smallest size of the buffer for decoded pictures.
	KeyframeMax         int // The largest distance between two keyframes.
	KeyframeMin         int // The smallest distance between two keyframes.
	SceneCut            int // The sensitivity for scene cuts.
	IntraRefresh        bool
	BFrames             int
	BAdapt              AdaptMode
	BBias               int
	BPyramid            PyramidMode
	OpenGOP             bool
	Bluray              bool
	AVCIntraClass       int
	AVCIntraFlavor      AVCIntraFlavor
	Deblock             bool
	DeblockAlpha        int
	DeblockBeta         int
	CABAC               bool
	CABACInit           int
	Interlaced          bool
	ConstrainedIntra    bool
	Matrix              MatrixPreset
	MatrixFile          string
	Matrices4           [4][16]uint8 // For the luma and the chroma of intra and inter blocks: luma intra, luma inter, chroma intra, chroma inter.
	Matrices8           [4][64]uint8 // The same for the 8x8 transform.
	Log                 func(level LogLevel, message string)
	LogLevel            LogLevel
	FullReconstruction  bool   // Finish the decoded pictures also if the encoder does not need them.
	DumpFile            string // The file for the decoded pictures.
	Analysis            AnalysisParameters
	Rate                RateParameters
	Crop                CropRectangle
	FramePacking        int // The arrangement of stereo pictures, or -1.
	MasteringDisplay    MasteringDisplay
	ContentLight        ContentLight
	AlternativeTransfer int
	Delimiters          bool // Write access unit delimiters.
	RepeatHeaders       bool // Write the parameter sets before each keyframe.
	AnnexB              bool // Write start codes. If false, write the size of each unit.
	SetID               int
	VariableRate        bool // Use the timestamps for the rate control.
	Pulldown            bool
	RateNum, RateDen    uint32 // The number of pictures each second.
	TimeNum, TimeDen    uint32 // The unit of the timestamps.
	TopFieldFirst       bool
	PictureStructure    bool // Write the structure of each picture.
	FakeInterlaced      bool
	Stitchable          bool
	SliceMaxSize        int
	SliceMaxMacroblocks int
	SliceMinMacroblocks int
	Slices              int
	SlicesMax           int

	lossless bool // The stream has no loss of information.
}

// flatMatrix4 and flatMatrix8 are matrices without weights.
var (
	flatMatrix4 = [16]uint8{16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16}
	flatMatrix8 = func() (m [64]uint8) {
		for i := range m {
			m[i] = 16
		}
		return m
	}()
)

// DefaultParameters returns the default settings.
func DefaultParameters() *Parameters {
	return &Parameters{
		Deterministic: true, SyncLookahead: -1,
		Format: YUV420, Depth: 8, Level: -1,
		Usability:  Usability{VideoFormat: 5, FullRange: -1, Primaries: 2, Transfer: 2, Matrix: -1},
		References: 3, KeyframeMax: 250, BFrames: 3, SceneCut: 40, BAdapt: AdaptFast, BPyramid: PyramidNormal,
		Deblock: true, CABAC: true,
		Matrices4: [4][16]uint8{flatMatrix4, flatMatrix4, flatMatrix4, flatMatrix4},
		Matrices8: [4][64]uint8{flatMatrix8, flatMatrix8, flatMatrix8, flatMatrix8},
		LogLevel:  LogInfo,
		Rate: RateParameters{
			Method: RateConstantQuality, Tolerance: 1, BufferStart: 0.9, Quantizer: -1, Quality: 23,
			QuantizerMax: math.MaxInt32, QuantizerStep: 4, IPFactor: 1.4, PBFactor: 1.3, AQ: AQVariance, AQStrength: 1, Lookahead: 40,
			StatisticsOut: "x264_2pass.log", StatisticsIn: "x264_2pass.log",
			Compress: 0.6, QuantizerBlur: 0.5, ComplexityBlur: 20, MacroblockTree: true,
		},
		Analysis: AnalysisParameters{
			Intra: PartitionI4x4 | PartitionI8x8, Inter: PartitionI4x4 | PartitionI8x8 | PartitionP8x8 | PartitionB8x8,
			Direct: DirectSpatial, Motion: MotionHexagon, PsyRD: 1, Psy: true, MotionRange: 16, Subpixel: 7,
			MixedReferences: true, ChromaMotion: true, VectorRangeThread: -1, VectorRange: -1, FastSkip: true, WeightedB: true,
			WeightedP: weightSmart, Decimate: true, Transform8x8: true, Trellis: 1, DeadZone: [2]int{21, 11},
		},
		RepeatHeaders: true, AnnexB: true, VariableRate: true, TopFieldFirst: true,
		RateNum: 25, RateDen: 1, FramePacking: -1, AlternativeTransfer: 2,
	}
}

// preset is a named group of settings.
type preset struct {
	name  string
	apply func(p *Parameters)
}

// presets has the settings that select the speed, from the fastest to the slowest.
var presets = []preset{
	{"ultrafast", func(p *Parameters) {
		p.References, p.SceneCut, p.Deblock, p.CABAC, p.BFrames, p.BAdapt = 1, 0, false, false, 0, AdaptNone
		a := &p.Analysis
		a.Intra, a.Inter, a.Transform8x8, a.Motion, a.Subpixel = 0, 0, false, MotionDiamond, 0
		a.MixedReferences, a.Trellis, a.WeightedP, a.WeightedB = false, 0, weightNone, false
		p.Rate.AQ, p.Rate.MacroblockTree, p.Rate.Lookahead = AQNone, false, 0
	}},
	{"superfast", func(p *Parameters) {
		p.References = 1
		a := &p.Analysis
		a.Inter, a.Motion, a.Subpixel = PartitionI8x8|PartitionI4x4, MotionDiamond, 1
		a.MixedReferences, a.Trellis, a.WeightedP = false, 0, weightSimple
		p.Rate.MacroblockTree, p.Rate.Lookahead = false, 0
	}},
	{"veryfast", func(p *Parameters) {
		p.References = 1
		p.Analysis.Subpixel, p.Analysis.MixedReferences, p.Analysis.Trellis, p.Analysis.WeightedP = 2, false, 0, weightSimple
		p.Rate.Lookahead = 10
	}},
	{"faster", func(p *Parameters) {
		p.References = 2
		p.Analysis.MixedReferences, p.Analysis.Subpixel, p.Analysis.WeightedP = false, 4, weightSimple
		p.Rate.Lookahead = 20
	}},
	{"fast", func(p *Parameters) {
		p.References = 2
		p.Analysis.Subpixel, p.Analysis.WeightedP = 6, weightSimple
		p.Rate.Lookahead = 30
	}},
	{"medium", func(*Parameters) {}},
	{"slow", func(p *Parameters) {
		p.References = 5
		p.Analysis.Subpixel, p.Analysis.Direct, p.Analysis.Trellis = 8, DirectAuto, 2
		p.Rate.Lookahead = 50
	}},
	{"slower", func(p *Parameters) {
		p.References = 8
		slowSettings(p, MotionMultiHexagon, 9)
	}},
	{"veryslow", func(p *Parameters) {
		p.References, p.BFrames, p.Analysis.MotionRange = 16, 8, 24
		slowSettings(p, MotionMultiHexagon, 10)
	}},
	{"placebo", func(p *Parameters) {
		p.References, p.BFrames, p.Analysis.MotionRange, p.Analysis.FastSkip = 16, 16, 24, false
		slowSettings(p, MotionTransformExhaustive, 11)
	}},
}

// slowSettings applies the settings that the three slowest presets share.
//
// Parameters:
//   - p: the settings to change.
//   - motion, subpixel: refer to [AnalysisParameters].
func slowSettings(p *Parameters, motion MotionMethod, subpixel int) {
	p.BAdapt = AdaptTrellis
	p.Analysis.Motion, p.Analysis.Subpixel = motion, subpixel
	p.Analysis.Direct, p.Analysis.Trellis = DirectAuto, 2
	p.Analysis.Inter |= PartitionP4x4
	p.Rate.Lookahead = 60
}

// tunes has the settings for a type of video. The first group contains the settings that exclude each other.
var tunes = [2][]preset{
	{
		{"film", func(p *Parameters) {
			p.DeblockAlpha, p.DeblockBeta, p.Analysis.PsyTrellis = -1, -1, 0.15
		}},
		{"animation", func(p *Parameters) {
			doubleReferences(p)
			p.DeblockAlpha, p.DeblockBeta, p.Analysis.PsyRD, p.Rate.AQStrength = 1, 1, 0.4, 0.6
			p.BFrames += 2
		}},
		{"grain", func(p *Parameters) {
			p.DeblockAlpha, p.DeblockBeta = -2, -2
			p.Analysis.PsyTrellis, p.Analysis.Decimate, p.Analysis.DeadZone = 0.25, false, [2]int{6, 6}
			p.Rate.PBFactor, p.Rate.IPFactor, p.Rate.AQStrength, p.Rate.Compress = 1.1, 1.1, 0.5, 0.8
		}},
		{"stillimage", func(p *Parameters) {
			p.DeblockAlpha, p.DeblockBeta = -3, -3
			p.Analysis.PsyRD, p.Analysis.PsyTrellis, p.Rate.AQStrength = 2, 0.7, 1.2
		}},
		{"psnr", func(p *Parameters) { p.Rate.AQ, p.Analysis.Psy = AQNone, false }},
		{"ssim", func(p *Parameters) { p.Rate.AQ, p.Analysis.Psy = AQAutoVariance, false }},
		{"touhou", func(p *Parameters) {
			doubleReferences(p)
			p.DeblockAlpha, p.DeblockBeta, p.Analysis.PsyTrellis, p.Rate.AQStrength = -1, -1, 0.2, 1.3
			if p.Analysis.Inter&PartitionP8x8 != 0 {
				p.Analysis.Inter |= PartitionP4x4
			}
		}},
	},
	{
		{"fastdecode", func(p *Parameters) {
			p.Deblock, p.CABAC, p.Analysis.WeightedB, p.Analysis.WeightedP = false, false, false, weightNone
		}},
		{"zerolatency", func(p *Parameters) {
			p.Rate.Lookahead, p.SyncLookahead, p.BFrames = 0, 0, 0
			p.SlicedThreads, p.VariableRate, p.Rate.MacroblockTree = true, false, false
		}},
	},
}

// doubleReferences increases the number of reference pictures.
//
// Parameters:
//   - p: the settings to change.
func doubleReferences(p *Parameters) {
	if p.References > 1 {
		p.References *= 2
	} else {
		p.References = 1
	}
}

// findPreset returns the settings with a name, or nil.
//
// Parameters:
//   - list: the settings.
//   - name: the name. Upper case and lower case are the same.
func findPreset(list []preset, name string) *preset {
	for i := range list {
		if strings.EqualFold(list[i].name, name) {
			return &list[i]
		}
	}
	return nil
}

// Presets returns the names of the presets, from the fastest to the slowest.
func Presets() (names []string) {
	for _, p := range presets {
		names = append(names, p.name)
	}
	return names
}

// Tunes returns the names of the tunes.
func Tunes() (names []string) {
	for _, group := range tunes {
		for _, p := range group {
			names = append(names, p.name)
		}
	}
	return names
}

// PresetParameters returns the settings for a preset and a tune.
//
// Parameters:
//   - name: the name or the number of the preset, or an empty string.
//   - tune: the names of the tunes with commas between them, or an empty string.
func PresetParameters(name, tune string) (*Parameters, error) {
	p := DefaultParameters()
	if name != "" {
		if i, err := parseInteger(name); err == nil && i >= 0 && i < len(presets) {
			name = presets[i].name
		}
		found := findPreset(presets, name)
		if found == nil {
			return nil, parameterError("invalid preset '" + name + "'")
		}
		found.apply(p)
	}
	exclusive := false
	for _, name := range strings.FieldsFunc(tune, func(r rune) bool { return strings.ContainsRune(",./-+", r) }) {
		if found := findPreset(tunes[0], name); found != nil {
			// The encoder uses only the first tune of the group.
			if !exclusive {
				found.apply(p)
			}
			exclusive = true
		} else if found := findPreset(tunes[1], name); found != nil {
			found.apply(p)
		} else {
			return nil, parameterError("invalid tune '" + name + "'")
		}
	}
	return p, nil
}

// LimitReferences reduces the number of reference pictures to the limit of the level.
//
// Parameters:
//   - width, height: the size of the pictures.
func (p *Parameters) LimitReferences(width, height int) {
	size := ((width + 15) >> 4) * ((height + 15) >> 4)
	for i := range levels {
		if levels[i].number == p.Level {
			p.References = max(1, min(p.References, levels[i].buffer/size))
		}
	}
}

// ApplyFastFirstPass selects faster settings if the encoder only writes statistics.
func (p *Parameters) ApplyFastFirstPass() {
	if !p.Rate.WriteStatistics || p.Rate.ReadStatistics {
		return
	}
	p.References = 1
	a := &p.Analysis
	a.Transform8x8, a.Inter, a.Motion, a.Subpixel = false, 0, MotionDiamond, min(2, a.Subpixel)
	a.Trellis, a.FastSkip = 0, true
}

// These are the numbers of the profiles in the stream.
const (
	profileBaseline = 66
	profileMain     = 77
	profileHigh     = 100
	profileHigh10   = 110
	profileHigh422  = 122
	profileHigh444  = 244
)

// profileNames has the numbers of the profiles.
var profileNames = map[string]int{
	"baseline": profileBaseline, "main": profileMain, "high": profileHigh, "high10": profileHigh10, "high422": profileHigh422,
	"high444": profileHigh444,
}

// ApplyProfile changes the settings to obey the limits of a profile.
//
// Parameters:
//   - name: the name of the profile, or an empty string.
func (p *Parameters) ApplyProfile(name string) error {
	if name == "" {
		return nil
	}
	profile, ok := profileNames[strings.ToLower(name)]
	if !ok {
		return parameterError("invalid profile: " + name)
	}
	offset := float32(6 * (p.Depth - 8))
	lossless := p.Rate.Method == RateConstantQuantizer && p.Rate.Quantizer <= 0 ||
		p.Rate.Method == RateConstantQuality && int(p.Rate.Quality+offset) <= 0
	chroma := p.Format.chroma()
	unsupported := ""
	switch {
	case profile < profileHigh444 && lossless:
		unsupported = "lossless"
	case profile < profileHigh444 && chroma == chroma444:
		unsupported = "4:4:4"
	case profile < profileHigh422 && chroma == chroma422:
		unsupported = "4:2:2"
	case profile < profileHigh10 && p.Depth > 8:
		unsupported = "a bit depth of 10"
	case profile < profileHigh && chroma == chroma400:
		unsupported = "4:0:0"
	case profile == profileBaseline && p.Interlaced:
		unsupported = "interlacing"
	case profile == profileBaseline && p.FakeInterlaced:
		unsupported = "fake interlacing"
	}
	if unsupported != "" {
		return parameterError(name + " profile doesn't support " + unsupported)
	}
	if profile <= profileMain {
		p.Analysis.Transform8x8, p.Matrix, p.MatrixFile = false, MatrixFlat, ""
	}
	if profile == profileBaseline {
		p.CABAC, p.BFrames, p.Analysis.WeightedP = false, 0, weightNone
	}
	return nil
}

// parameterError is an error in the settings.
type parameterError string

// Error returns the message.
func (e parameterError) Error() string { return "x264: " + string(e) }
