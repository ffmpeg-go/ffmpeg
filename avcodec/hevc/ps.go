// HEVC parameter sets
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2013 Vittorio Giovara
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

// Ported to Go from libavcodec/hevc/ps.c, hevc/parse.c and hevc/hevcdec.c in FFmpeg 9.1.

// Package hevc decodes HEVC (H.265) video, and reads and writes its headers.
package hevc

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of NAL units.
const (
	unitTrailing         = 0
	unitTrailingRef      = 1
	unitTemporalSwitch   = 2 // TSA_N
	unitStepSwitch       = 4 // STSA_N
	unitDecodableLeading = 6 // RADL_N
	unitSkippedLeadRef   = 9 // RASL_R, the last picture that is not at a point of random access.
	unitBrokenLink       = 16
	unitBrokenLinkEnd    = 18
	unitInstantRefresh   = 19
	unitInstantLast      = 20
	unitCleanRandom      = 21
	unitKeyLast          = 23
	unitVPS              = 32
	unitSPS              = 33
	unitPPS              = 34
	unitDelimiter        = 35
	unitEndOfSequence    = 36
	unitEndOfBitstream   = 37
	unitFiller           = 38
	unitMessages         = 39
	unitMessagesAfter    = 40 // The messages are after the picture.
	headerSize           = 2  // The number of bytes in the header of a unit.
)

// These are the largest numbers of parameter sets.
const (
	mostVPS             = 16
	mostSPS             = 16
	mostPPS             = 64
	mostLayers          = 7 // The number of temporal layers.
	mostPictures        = 16
	mostShortReferences = 64
)

// profileRangeExtensions is the first profile that permits the extensions of the parameter sets.
const profileRangeExtensions = 4

// These are the types of layers in the extension of a video parameter set.
const (
	scaleViews     = 1 << (15 - 1)
	scaleAuxiliary = 1 << (15 - 3)
	auxiliaryAlpha = 1
)

// invalid returns the error for a parameter set that is not correct.
//
// Parameters:
//   - what: the part that is not correct.
func invalid(what string) error {
	return fmt.Errorf("HEVC: the %s is not correct: %w", what, avutil.ErrInvalidData)
}

// unsupported returns the error for a stream that uses a rare part of the standard.
//
// Parameters:
//   - what: the part of the standard.
func unsupported(what string) error {
	return fmt.Errorf("HEVC: the port does not support %s: %w", what, avutil.ErrUnsupported)
}

// Rate is the duration of a picture, in units of 1/Scale seconds.
type Rate struct {
	Units, Scale uint32
}

// read reads the duration and the values after it.
//
// Parameters:
//   - r: the parameter set.
func (t *Rate) read(r *bitio.Reader) {
	t.Units, t.Scale = r.Bits(32), r.Bits(32)
	if r.Flag() {
		r.UE()
	}
}

// FrameRate returns the frame rate. It is zero if it is not known.
func (t Rate) FrameRate() (rate avutil.Rational) {
	if int32(t.Units) > 0 && int32(t.Scale) > 0 {
		rate, _ = avutil.Reduce(int64(t.Scale), int64(t.Units), 1<<30)
	}
	return rate
}

// VPS is a video parameter set. It contains properties of all layers of a stream.
type VPS struct {
	TemporalLayers int
	Layers         int    // The number of layers with pictures: 1 or 2.
	SecondLayer    uint32 // The number of the second layer in the headers of the units.
	Scalability    uint32 // The types of the layers.
	ViewIDs        [2]uint32
	HasRate        bool
	Rate           Rate
}

// HasAlpha tells if the second layer contains the transparency of the pictures.
func (v *VPS) HasAlpha() bool {
	return v.Layers == 2 && v.SecondLayer != 0 && v.Scalability&scaleAuxiliary != 0
}

// Window is the visible part of a picture. The fields are the numbers of pixels to remove at each side.
type Window struct {
	Left, Right, Top, Bottom int
}

// add returns a window that is in a different window.
//
// Parameters:
//   - o: the other window.
func (w Window) add(o Window) Window {
	return Window{w.Left + o.Left, w.Right + o.Right, w.Top + o.Top, w.Bottom + o.Bottom}
}

// SPS is a sequence parameter set.
type SPS struct {
	VPS            *VPS
	TemporalLayers int
	Profile, Level int

	ChromaFormat   uint32 // The value is 0 for gray, and 1 to 3 for 4:2:0, 4:2:2 and 4:4:4.
	SeparatePlanes bool
	BitDepth       int
	Format         avutil.PixelFormat
	Width, Height  int    // The size of the coded picture.
	Visible        Window // The part of the picture that contains video.
	Recommended    Window // An additional window for the display.

	OrderBits     int // The number of bits for the position in the output order.
	ReorderFrames int // The number of frames that a decoder delays.
	Blocks        int // The number of coding tree blocks in a picture.

	Display      nal.Display
	HasFieldInfo bool // The messages for each picture tell how to show it.
	HasRate      bool
	Rate         Rate
}

// window returns the part of the picture that a decoder supplies.
//
// Parameters:
//   - recommended: true to apply also the additional window for the display.
func (s *SPS) window(recommended bool) Window {
	if !recommended {
		return s.Visible
	}
	if w := s.Visible.add(s.Recommended); w.Left+w.Right < s.Width && w.Top+w.Bottom < s.Height {
		return w
	}
	return Window{}
}

// Size returns the size of the picture that a decoder supplies.
//
// Parameters:
//   - recommended: refer to [SPS.window].
func (s *SPS) Size(recommended bool) (width, height int) {
	w := s.window(recommended)
	return s.Width - w.Left - w.Right, s.Height - w.Top - w.Bottom
}

// FrameRate returns the frame rate of the stream. It is zero if it is not known.
func (s *SPS) FrameRate() avutil.Rational {
	if s.VPS.HasRate {
		return s.VPS.Rate.FrameRate()
	}
	return s.Rate.FrameRate()
}

// PPS is a picture parameter set. It contains only the fields for the first part of a slice header.
type PPS struct {
	SPS              *SPS
	id               uint32 // The number of the sequence parameter set.
	DependentSlices  bool
	HasOutputFlag    bool
	ExtraHeaderBits  int
	HiddenSigns      bool
	HasCABACInit     bool
	ReferenceCounts  [2]int
	InitialQuantizer int
}

// ParameterSets contains the parameter sets of a stream. A set that does not exist is nil.
type ParameterSets struct {
	VPS [mostVPS]*VPS
	SPS [mostSPS]*SPS
	PPS [mostPPS]*PPS
}

// AddVPS reads a video parameter set.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (p *ParameterSets) AddVPS(payload []byte) error {
	r := bitio.NewReader(payload)
	id := r.Bits(4)
	if !r.Flag() || !r.Flag() {
		return unsupported("a base layer in a different stream")
	}
	videoLayers := int(r.Bits(6)) + 1
	v := &VPS{TemporalLayers: int(r.Bits(3)) + 1, Layers: 1}
	r.Skip(1)
	if r.Bits(16) != 0xFFFF || v.TemporalLayers > mostLayers {
		return invalid("video parameter set")
	}
	if _, _, err := readProfile(&r, true, v.TemporalLayers); err != nil {
		return err
	}
	if _, err := readOrdering(&r, v.TemporalLayers); err != nil {
		return err
	}
	largestLayer, sets := int(r.Bits(6)), int64(r.UE())+1
	if sets > 1024 || (sets-1)*int64(largestLayer+1) > int64(r.Left()) {
		return invalid("number of layer sets")
	}
	included := uint64(0) // The layers in the second set.
	if sets > 1 {
		included = r.Bits64(largestLayer + 1)
		r.Skip(int(sets-2) * (largestLayer + 1))
	}
	if v.HasRate = r.Flag(); v.HasRate {
		v.Rate.read(&r)
		count := r.UE()
		if int64(count) > sets {
			return invalid("number of decoder models")
		}
		for i := range count {
			r.UE()
			SkipReferenceDecoder(&r, i == 0 || r.Flag(), v.TemporalLayers-1)
		}
	}
	if videoLayers > 1 && r.Flag() {
		if err := v.readExtension(&r, videoLayers, int(sets), included); errors.Is(err, avutil.ErrInvalidData) {
			return err
		} else if err != nil && !v.HasAlpha() {
			v.Layers = 1 // Decode only the base layer.
		}
	}
	if r.Left() < 0 && p.VPS[id] != nil {
		return invalid("size of the video parameter set")
	}
	p.VPS[id] = v
	return nil
}

// readExtension reads the properties of the second layer. The supported streams have two layers: two views of a scene, or
// a picture and its transparency.
//
// Parameters:
//   - r: the parameter set.
//   - videoLayers: the number of layers.
//   - sets: the number of layer sets.
//   - included: a bit for each layer in the second set.
func (v *VPS) readExtension(r *bitio.Reader, videoLayers, sets int, included uint64) error {
	if videoLayers > 2 || sets > 2 {
		return unsupported("more than two layers")
	}
	r.Align()
	v.Layers = 2
	if _, _, err := readProfile(r, false, v.TemporalLayers); err != nil {
		return err
	}
	if err := v.readDimensions(r); err != nil {
		return err
	}
	if idBits := int(r.Bits(4)); idBits > 0 {
		views := 1
		if v.Scalability&scaleViews != 0 {
			views = 2
		}
		for i := range views {
			v.ViewIDs[i] = r.Bits(idBits)
		}
	}
	isDependent := r.Flag()
	if !isDependent {
		added := r.UE()
		if added > 1 || added == 1 && !r.Flag() {
			return unsupported("additional layer sets")
		}
		sets += int(added)
	}
	if sets != 2 {
		return unsupported("a different number of output layer sets")
	}
	layers := 1 // The largest number of temporal layers.
	if r.Flag() {
		layers = max(int(r.Bits(3)), int(r.Bits(3))) + 1
	}
	if r.Flag() {
		r.Skip(3)
	}
	r.Skip(1)
	profiles := int(r.UE()) + 1
	for i := 2; i < profiles; i++ {
		if _, _, err := readProfile(r, r.Flag(), v.TemporalLayers); err != nil {
			return err
		}
	}
	if r.UE() != 0 || r.Bits(2) != 0 {
		return unsupported("additional output layer sets")
	}
	if second := uint64(1)<<v.SecondLayer | 1; included != 0 && included != second {
		return unsupported("a layer that is not in the layer set")
	}
	if sets-1 == 0 {
		r.Skip(1)
	}
	outputs := 1 // The number of layers in the second output set.
	if included != 0 {
		outputs = 2
	}
	if profiles > 1 {
		for range outputs {
			if int(r.Bits(bits.Len(uint(profiles-1)))) >= profiles {
				return invalid("number of a profile")
			}
		}
	}
	if err := v.readFormat(r); err != nil {
		return err
	}
	return v.readBuffers(r, isDependent, layers, outputs)
}

// readDimensions reads the meaning of the second layer.
//
// Parameters:
//   - r: the parameter set.
func (v *VPS) readDimensions(r *bitio.Reader) error {
	split := r.Flag() // The number of the layer contains the dimensions.
	v.Scalability = r.Bits(16)
	count := bits.OnesCount32(v.Scalability)
	if count == 0 {
		return invalid("set of layer types")
	}
	if v.Scalability&(scaleViews|scaleAuxiliary) == 0 {
		return unsupported("layers of this type")
	}
	coded := count
	if split {
		coded--
	}
	var sizes [16]int
	for i := range coded {
		sizes[i] = int(r.Bits(3)) + 1
	}
	v.SecondLayer = 1
	if r.Flag() {
		v.SecondLayer = r.Bits(6)
	}
	if v.SecondLayer >= 63 {
		return invalid("number of the second layer")
	}
	if split {
		return nil
	}
	var values [16]uint32
	for i := range count {
		values[i] = r.Bits(sizes[i])
	}
	auxiliary := 0 // The position of the auxiliary type in the list.
	if v.Scalability&scaleViews != 0 {
		auxiliary = 1
	}
	if v.Scalability&scaleAuxiliary != 0 && values[auxiliary] != auxiliaryAlpha {
		return unsupported("auxiliary layers that are not transparency")
	}
	return nil
}

// readFormat examines the format of the pictures in the second layer.
//
// Parameters:
//   - r: the parameter set.
func (v *VPS) readFormat(r *bitio.Reader) error {
	if r.UE() != 0 {
		return unsupported("more than one format")
	}
	width, height := int(r.Bits(16)), int(r.Bits(16))
	if !r.Flag() {
		return invalid("format of the second layer")
	}
	chroma := r.Bits(2)
	if chroma == 3 {
		r.Skip(1)
	}
	if luma, color := r.Bits(4), r.Bits(4); luma > 8 || luma != color {
		return unsupported("this bit depth")
	}
	if r.Flag() {
		if _, correct := readWindow(r, chroma, width, height); !correct {
			return invalid("window of the second layer")
		}
	}
	return nil
}

// readBuffers examines the last part of the extension.
//
// Parameters:
//   - r: the parameter set.
//   - isDependent: true if the second layer uses the pictures of the first layer.
//   - layers: the largest number of temporal layers.
//   - outputs: the number of layers in the second output set.
func (v *VPS) readBuffers(r *bitio.Reader, isDependent bool, layers, outputs int) error {
	r.Skip(2)
	if !isDependent {
		r.Skip(1)
	}
	hasFlags := r.Flag()
	for layer := range layers {
		if layer == 0 || !hasFlags || r.Flag() {
			nal.SkipCodes(r, outputs+2)
		}
	}
	size := r.UE() + 2
	if size > 32 {
		return invalid("size of a dependency type")
	}
	if r.Flag() && r.Bits(int(size)) > 2 {
		return unsupported("this dependency between layers")
	}
	extension := r.UE()
	if extension > 4096 {
		return invalid("size of the extension")
	}
	r.Skip(int(extension)*8 + 1)
	return nil
}

// readProfile reads the profile and the level of a stream. The result is zero if they are not in the data.
//
// Parameters:
//   - r: the parameter set.
//   - hasProfile: true if the data contains the profile.
//   - layers: the number of temporal layers.
func readProfile(r *bitio.Reader, hasProfile bool, layers int) (profile, level int, err error) {
	if hasProfile {
		r.Skip(3)
		profile = int(r.Bits(5))
		compatible := r.Bits(32)
		if other := bits.LeadingZeros32(compatible &^ (1 << 31)); profile == 0 && other < 32 {
			profile = other
		}
		r.Skip(48)
	}
	level = int(r.Bits(8))
	SkipLayerProfiles(r, layers-1)
	if r.Left() < 0 {
		return 0, 0, invalid("profile")
	}
	return profile, level, nil
}

// readOrdering reads the sizes of the buffers for the temporal layers. The result is the number of frames that a decoder
// must delay for the last layer.
//
// Parameters:
//   - r: the parameter set.
//   - layers: the number of temporal layers.
func readOrdering(r *bitio.Reader, layers int) (delay int, err error) {
	first := layers - 1
	if r.Flag() {
		first = 0
	}
	for range layers - first {
		size := r.UE() + 1
		reorder := r.UE()
		r.UE()
		if size == 0 || size > mostPictures || reorder > mostPictures-1 {
			return 0, invalid("size of the picture buffer")
		}
		delay = int(reorder)
	}
	return delay, nil
}

// readWindow reads the visible part of a picture. If it is not correct, the result is the full picture and false.
//
// Parameters:
//   - r: the parameter set.
//   - chroma: the chroma format. The unit of the numbers is one chroma pixel.
//   - width, height: the size of the picture.
func readWindow(r *bitio.Reader, chroma uint32, width, height int) (w Window, correct bool) {
	x, y := 1, 1
	if chroma == 1 || chroma == 2 {
		x = 2
	}
	if chroma == 1 {
		y = 2
	}
	w = Window{Left: int(r.UE()) * x, Right: int(r.UE()) * x, Top: int(r.UE()) * y, Bottom: int(r.UE()) * y}
	if width <= w.Left+w.Right || height <= w.Top+w.Bottom {
		return Window{}, false
	}
	return w, true
}

// formats gives the pixel formats for each bit depth, for gray, 4:2:0, 4:2:2, 4:4:4 and RGB.
var formats = map[int][5]avutil.PixelFormat{
	8: {
		avutil.PixelFormatGRAY8, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P,
		avutil.PixelFormatGBRP,
	},
	9: {
		avutil.PixelFormatGRAY9LE, avutil.PixelFormatYUV420P9LE, avutil.PixelFormatYUV422P9LE, avutil.PixelFormatYUV444P9LE,
		avutil.PixelFormatYUV444P9LE,
	},
	10: {
		avutil.PixelFormatGRAY10LE, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE,
		avutil.PixelFormatYUV444P10LE, avutil.PixelFormatGBRP10LE,
	},
	12: {
		avutil.PixelFormatGRAY12LE, avutil.PixelFormatYUV420P12LE, avutil.PixelFormatYUV422P12LE,
		avutil.PixelFormatYUV444P12LE, avutil.PixelFormatGBRP12LE,
	},
}

// AddSPS reads a sequence parameter set of the base layer.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (p *ParameterSets) AddSPS(payload []byte) error {
	r := bitio.NewReader(payload)
	s := &SPS{VPS: p.VPS[r.Bits(4)]}
	s.TemporalLayers = int(r.Bits(3)) + 1
	if s.VPS == nil || s.TemporalLayers > s.VPS.TemporalLayers {
		return invalid("video parameter set of a sequence")
	}
	r.Skip(1)
	var err error
	if s.Profile, s.Level, err = readProfile(&r, true, s.TemporalLayers); err != nil {
		return err
	}
	id := r.UE()
	if id >= mostSPS {
		return invalid("number of the sequence parameter set")
	}
	if err = s.readFormat(&r); err != nil {
		return err
	}
	if s.OrderBits = int(r.UE()) + 4; s.OrderBits > 16 {
		return invalid("size of the picture number")
	}
	if s.ReorderFrames, err = readOrdering(&r, s.TemporalLayers); err != nil {
		return err
	}
	if err = s.readBlocks(&r); err != nil {
		return err
	}
	s.Display.Aspect.Den = 1
	if s.ChromaFormat == 1 {
		s.Display.Color.Location = avutil.ChromaLeft
	}
	if r.Flag() {
		s.readUsability(&r)
	}
	if r.Left() < 0 {
		return invalid("size of the sequence parameter set")
	}
	if s.Width&(1<<3-1) != 0 || s.Height&(1<<3-1) != 0 {
		return invalid("size of the picture")
	}
	if old := p.SPS[id]; old == nil || *old != *s {
		// The picture parameter sets are only correct for the old set.
		for i, pps := range p.PPS {
			if pps != nil && pps.id == id {
				p.PPS[i] = nil
			}
		}
		p.SPS[id] = s
	}
	return nil
}

// readFormat reads the format and the size of the pictures.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readFormat(r *bitio.Reader) error {
	if s.ChromaFormat = r.UE(); s.ChromaFormat > 3 {
		return invalid("chroma format")
	}
	if s.ChromaFormat == 3 && r.Flag() {
		s.SeparatePlanes, s.ChromaFormat = true, 0
	}
	s.Width, s.Height = int(r.UE()), int(r.UE())
	if avutil.CheckImageSize(s.Width, s.Height) != nil {
		return invalid("size of the picture")
	}
	if r.Flag() {
		window, correct := readWindow(r, s.ChromaFormat, s.Width, s.Height)
		if !correct {
			return invalid("visible part of the picture")
		}
		s.Visible = window
	}
	depth, chromaDepth := r.UE(), r.UE()
	list, known := formats[int(min(depth, 8))+8]
	if !known || chromaDepth > 8 || s.ChromaFormat != 0 && depth != chromaDepth {
		return invalid("bit depth")
	}
	s.BitDepth, s.Format = int(depth)+8, list[s.ChromaFormat]
	return nil
}

// readBlocks reads the sizes of the blocks and the tools of the codec.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readBlocks(r *bitio.Reader) error {
	block, blockRange := uint64(r.UE())+3, uint64(r.UE())
	transform, transformRange := uint64(r.UE())+2, uint64(r.UE())
	inter, intra := uint64(r.UE()), uint64(r.UE())
	largest := block + blockRange // The logarithm of the size of the largest block.
	switch {
	case transform >= block, largest > 6, largest < 4, max(inter, intra) > largest-transform,
		transform+transformRange > min(largest, 5):
		return invalid("size of a block")
	case s.Width&(1<<block-1) != 0, s.Height&(1<<block-1) != 0:
		return invalid("size of the picture")
	}
	blocks := func(size int) int { return (size + 1<<largest - 1) >> largest }
	s.Blocks = blocks(s.Width) * blocks(s.Height)

	if r.Flag() && r.Flag() {
		SkipScalingLists(r)
	}
	r.Skip(2)
	if r.Flag() { // Blocks without compression.
		if max(r.Bits(4), r.Bits(4))+1 > uint32(s.BitDepth) {
			return invalid("bit depth of the blocks without compression")
		}
		nal.SkipCodes(r, 2)
		r.Skip(1)
	}
	if !SkipReferenceSets(r, s.OrderBits) {
		return invalid("set of reference pictures")
	}
	r.Skip(2)
	return nil
}

// readUsability reads the information about the display of the video.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readUsability(r *bitio.Reader) {
	s.Display = nal.ReadDisplay(r)
	if s.ChromaFormat != 1 {
		s.Display.Color.Location = avutil.ChromaUnspecified
	}
	if s.Display.Color.Range == avutil.RangeFull && s.Format == avutil.PixelFormatYUV420P {
		s.Format = avutil.PixelFormatYUVJ420P
	}
	if s.Display.Color.Space == avutil.SpaceRGB && s.ChromaFormat == 3 {
		s.Format = formats[s.BitDepth][4]
	}
	r.Skip(2)
	s.HasFieldInfo = r.Flag()

	// Some encoders do not write the window.
	start := r.Position()
	if (r.Left() < 68 || r.Peek(21) != 1<<20) && r.Flag() {
		s.Recommended, _ = readWindow(r, s.ChromaFormat, s.Width, s.Height)
	}
	if s.HasRate = r.Flag(); s.HasRate {
		if r.Left() < 66 {
			// The information about the time can be at the position of the window.
			r.SetPosition(start)
			s.Recommended = Window{}
			if s.HasRate = r.Flag(); !s.HasRate {
				return
			}
		}
		s.Rate.read(r)
		if r.Flag() {
			SkipReferenceDecoder(r, true, s.TemporalLayers-1)
		}
	}
	if r.Flag() { // The limits of the stream.
		r.Skip(3)
		nal.SkipCodes(r, 5)
	}
}

// first returns the sequence parameter set with the lowest number, or nil.
func (p *ParameterSets) first() *SPS {
	for _, s := range p.SPS {
		if s != nil {
			return s
		}
	}
	return nil
}

// AddPPS reads a picture parameter set.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (p *ParameterSets) AddPPS(payload []byte) error {
	r := bitio.NewReader(payload)
	id, sps := r.UE(), r.UE()
	if id >= mostPPS || sps >= mostSPS || p.SPS[sps] == nil {
		return invalid("number of the picture parameter set")
	}
	pps := &PPS{SPS: p.SPS[sps], id: sps}
	pps.DependentSlices, pps.HasOutputFlag = r.Flag(), r.Flag()
	pps.ExtraHeaderBits = int(r.Bits(3))
	pps.HiddenSigns, pps.HasCABACInit = r.Flag(), r.Flag()
	pps.ReferenceCounts = [2]int{int(r.UE()) + 1, int(r.UE()) + 1}
	if max(pps.ReferenceCounts[0], pps.ReferenceCounts[1]) >= mostPictures {
		return invalid("number of reference pictures")
	}
	pps.InitialQuantizer = int(r.SE())
	if r.Left() < 0 {
		return invalid("size of the picture parameter set")
	}
	p.PPS[id] = pps
	return nil
}

// Add reads a NAL unit if it is a parameter set.
//
// Parameters:
//   - unit: the NAL unit.
func (p *ParameterSets) Add(unit []byte) error {
	if len(unit) < headerSize {
		return nil
	}
	read := map[byte]func([]byte) error{unitVPS: p.AddVPS, unitSPS: p.AddSPS, unitPPS: p.AddPPS}[unitType(unit)]
	if read == nil {
		return nil
	}
	return read(nal.Payload(unit, headerSize)[headerSize:])
}

// unitType returns the type of a unit.
//
// Parameters:
//   - unit: the unit.
func unitType(unit []byte) byte { return unit[0] >> 1 & 0x3F }

// unitLayer returns the number of the layer of a unit.
//
// Parameters:
//   - unit: the unit.
func unitLayer(unit []byte) byte { return unit[0]&1<<5 | unit[1]>>3 }

// AddExtradata reads the parameter sets in the extradata of a stream.
//
// Parameters:
//   - data: the extradata.
//   - add: the function that reads a unit. Refer to [ParameterSets.Add].
//
// The result is the number of bytes in the size of each NAL unit. It is zero if the stream has start codes.
func AddExtradata(data []byte, add func(unit []byte) error) (sizeBytes int) {
	const recordSize = 23
	// The first byte is the version. Some old files have version 0.
	isRecord := len(data) >= recordSize && (data[0] == 1 || data[0] == 0 && (data[1] != 0 || data[2] > 1))
	if !isRecord {
		for unit := range nal.Units(data) {
			if add(unit) != nil {
				break
			}
		}
		return 0
	}
	rest := data[recordSize:]
	for range data[recordSize-1] {
		if len(rest) < 3 {
			break
		}
		count := int(rest[1])<<8 | int(rest[2])
		rest = rest[3:]
		if count == 0 {
			continue
		}
		for unit := range nal.SizedUnits(rest, 2) {
			_ = add(unit) // The packets can contain correct parameter sets.
			rest = rest[2+len(unit):]
			if count--; count == 0 {
				break
			}
		}
		if count > 0 {
			break // The record is damaged.
		}
	}
	return int(data[21]&3) + 1
}
