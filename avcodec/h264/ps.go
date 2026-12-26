// Parameter sets of H.264
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_ps.c and h264_parse.c in FFmpeg 9.1.

// Package h264 reads streams of H.264 (MPEG-4 AVC).
package h264

import (
	"fmt"
	"math"
	"reflect"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of NAL units.
const (
	unitSlice          = 1
	unitPartitionA     = 2 // The headers of a slice that has its data in several units.
	unitPartitionB     = 3 // The coefficients of the blocks without motion.
	unitPartitionC     = 4 // The coefficients of the blocks with motion.
	unitKeySlice       = 5 // A slice of a picture that starts a new sequence (IDR).
	unitMessages       = 6
	unitSPS            = 7
	unitPPS            = 8
	unitDelimiter      = 9
	unitEndSequence    = 10
	unitEndStream      = 11
	unitFiller         = 12
	unitSPSExtension   = 13
	unitAuxiliarySlice = 19 // The transparency of a picture.
)

const (
	mostSPS, mostPPS = 32, 256
	mostFrames       = 16 // The largest number of frames in the buffer of a decoder.
)

// These are the profiles that need special operations.
const (
	profileBaseline = 66
	profileMain     = 77
	profileExtended = 88
	profileHigh10   = 110
	profileHigh422  = 122
	profileHigh444  = 244

	profileConstrained = 1 << 9
	profileIntra       = 1 << 11
)

// ScalingLists contains the factors for the quantizers: 6 lists of 16 factors and 6 lists of 64 factors.
type ScalingLists struct {
	Small [6][16]uint8
	Large [6][64]uint8
}

// SPS is a sequence parameter set.
type SPS struct {
	ID          uint32
	Profile     uint8
	Constraints uint8 // The bit i is the flag i.
	Level       uint8

	ChromaFormat    uint8 // 0 is gray, 1 is 4:2:0, 2 is 4:2:2, and 3 is 4:4:4.
	BitDepth        uint8
	TransformBypass bool
	HasScaling      bool
	Scaling         ScalingLists

	FrameNumberBits int

	// OrderType selects how a picture gives its position in the output order. The next fields belong to the types 0 and 1.
	OrderType             uint8
	OrderBits             int
	OrderDeltaAlwaysZero  bool
	OffsetForNonReference int32
	OffsetForBottom       int32
	OffsetsForReference   []int32

	ReferenceFrames int
	GapsAllowed     bool // Frame numbers can be absent.

	WidthInBlocks, HeightInBlocks int  // The size of a frame in blocks of 16 pixels.
	FramesOnly                    bool // No picture is a field.
	AdaptiveFields                bool // Each pair of blocks can use fields.
	Direct8x8                     bool

	CropLeft, CropRight, CropTop, CropBottom int // In pixels.

	Display          nal.Display
	HasTiming        bool
	UnitsInTick      uint32
	TimeScale        uint32
	FixedRate        bool
	HasNALModel      bool // The next fields are for the model of a decoder (HRD). Two models use the same fields.
	HasVCLModel      bool
	BufferCount      int
	InitialDelayBits int
	RemovalDelayBits int
	OutputDelayBits  int
	TimeOffsetBits   int
	HasPictureTiming bool // The messages about the time of a picture contain its structure.
	HasRestrictions  bool // ReorderFrames comes from the stream. If not, it is the largest possible value.
	ReorderFrames    int
	DecodedFrames    int // The size of the buffer of the decoder.
}

// PPS is a picture parameter set.
type PPS struct {
	SPS *SPS

	Arithmetic         bool // The entropy coder is CABAC.
	HasOrderDelta      bool
	ReferenceCounts    [2]int
	Weighted           bool
	WeightedBipred     uint8
	InitialQP          int
	InitialQS          int
	ChromaOffsets      [2]int
	HasDeblocking      bool // The slices contain parameters for the deblocking filter.
	ConstrainedIntra   bool
	HasRedundantSlices bool
	Transform8x8       bool
	Scaling            ScalingLists
}

// ParameterSets contains the parameter sets of a stream.
type ParameterSets struct {
	SPS [mostSPS]*SPS
	PPS [mostPPS]*PPS
}

// invalid returns the error for a damaged parameter set.
//
// Parameters:
//   - what: the part that is not correct.
func invalid(what string) error {
	return fmt.Errorf("H.264: the %s is not correct: %w", what, avutil.ErrInvalidData)
}

// defaultSmall and defaultLarge are the usual scaling lists of the standard, for blocks from the same picture and for
// blocks from other pictures.
var defaultSmall = [2][16]uint8{
	{6, 13, 20, 28, 13, 20, 28, 32, 20, 28, 32, 37, 28, 32, 37, 42},
	{10, 14, 20, 24, 14, 20, 24, 27, 20, 24, 27, 30, 24, 27, 30, 34},
}

var defaultLarge = [2][64]uint8{
	{
		6, 10, 13, 16, 18, 23, 25, 27, 10, 11, 16, 18, 23, 25, 27, 29, 13, 16, 18, 23, 25, 27, 29, 31, 16, 18, 23, 25, 27, 29, 31, 33,
		18, 23, 25, 27, 29, 31, 33, 36, 23, 25, 27, 29, 31, 33, 36, 38, 25, 27, 29, 31, 33, 36, 38, 40, 27, 29, 31, 33, 36, 38, 40, 42,
	},
	{
		9, 13, 15, 17, 19, 21, 22, 24, 13, 13, 17, 19, 21, 22, 24, 25, 15, 17, 19, 21, 22, 24, 25, 27, 17, 19, 21, 22, 24, 25, 27, 28,
		19, 21, 22, 24, 25, 27, 28, 30, 21, 22, 24, 25, 27, 28, 30, 32, 22, 24, 25, 27, 28, 30, 32, 33, 24, 25, 27, 28, 30, 32, 33, 35,
	},
}

// zigzag returns the order of the coefficients in a square block with a diagonal scan.
//
// Parameters:
//   - size: the width of the block.
func zigzag(size int) []uint8 {
	order := make([]uint8, 0, size*size)
	for diagonal := range 2*size - 1 {
		for i := range diagonal + 1 {
			x, y := i, diagonal-i
			if diagonal%2 == 1 {
				x, y = y, x
			}
			if x < size && y < size {
				order = append(order, uint8(y*size+x))
			}
		}
	}
	return order
}

var smallScan, largeScan = zigzag(4), zigzag(8)

// readScalingList reads one list of factors.
//
// Parameters:
//   - r: the parameter set.
//   - factors: the function writes the list here.
//   - scan: the order of the factors.
//   - standard: the list for the special code that selects it.
//   - fallback: the list if the stream does not have it.
func readScalingList(r *bitio.Reader, factors, scan, standard, fallback []uint8) bool {
	if !r.Flag() {
		copy(factors, fallback)
		return true
	}
	last, next := uint8(8), uint8(8)
	for i, position := range scan {
		if next != 0 {
			delta := r.SE()
			if delta < math.MinInt8 || delta > math.MaxInt8 {
				return false
			}
			next = last + uint8(delta)
		}
		if i == 0 && next == 0 {
			copy(factors, standard)
			return true
		}
		if next != 0 {
			last = next
		}
		factors[position] = last
	}
	return true
}

// read reads all lists.
//
// Parameters:
//   - r: the parameter set.
//   - base: the lists for the first list of each group. It is nil to use the lists of the standard.
//   - large: true if the stream can have large lists.
//   - color: true if the chroma planes have large lists.
func (l *ScalingLists) read(r *bitio.Reader, base *ScalingLists, large, color bool) error {
	correct := true
	for i := range l.Small {
		standard := defaultSmall[i/3][:]
		fallback := standard
		if i%3 != 0 {
			fallback = l.Small[i-1][:]
		} else if base != nil {
			fallback = base.Small[i][:]
		}
		correct = readScalingList(r, l.Small[i][:], smallScan, standard, fallback) && correct
	}
	for plane := 0; large && (plane == 0 || color && plane < 3); plane++ {
		for i, standard := range defaultLarge {
			list := plane + 3*i
			fallback := standard[:]
			if plane != 0 {
				fallback = l.Large[list-1][:]
			} else if base != nil {
				fallback = base.Large[list][:]
			}
			correct = readScalingList(r, l.Large[list][:], largeScan, standard[:], fallback) && correct
		}
	}
	if !correct {
		return invalid("scaling list")
	}
	return nil
}

// hasFormat tells if the parameter sets of a profile contain the chroma format.
//
// Parameters:
//   - profile: the profile.
func hasFormat(profile uint8) bool {
	switch profile {
	case 100, profileHigh10, profileHigh422, profileHigh444, 44, 83, 86, 118, 128, 138, 144:
		return true
	}
	return false
}

// AddSPS reads a sequence parameter set and stores it.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
//   - truncated: true to accept a parameter set that is not complete.
func (p *ParameterSets) AddSPS(payload []byte, truncated bool) error {
	r := bitio.NewReader(payload)
	s := &SPS{Profile: uint8(r.Bits(8)), TimeOffsetBits: 24, ChromaFormat: 1, BitDepth: 8}
	for i := range 6 {
		s.Constraints |= uint8(r.Bit()) << i
	}
	r.Skip(2)
	s.Level = uint8(r.Bits(8))
	if s.ID = r.UE(); s.ID >= mostSPS {
		return invalid("number of the SPS")
	}
	for i := range s.Scaling.Small {
		fill(s.Scaling.Small[i][:], 16)
		fill(s.Scaling.Large[i][:], 16)
	}
	if hasFormat(s.Profile) {
		if err := s.readFormat(&r); err != nil {
			return err
		}
	}
	frameNumberBits := r.UE()
	if frameNumberBits > 12 {
		return invalid("size of the frame numbers")
	}
	s.FrameNumberBits = int(frameNumberBits) + 4
	if err := s.readOrder(&r); err != nil {
		return err
	}
	if s.ReferenceFrames = int(r.UE()); s.ReferenceFrames > mostFrames {
		return invalid("number of reference frames")
	}
	s.GapsAllowed = r.Flag()
	if err := s.readSize(&r); err != nil {
		return err
	}

	s.Display.Aspect.Den = 1
	if r.Flag() {
		if err := s.readUsability(&r); err != nil {
			return err
		}
	}
	if r.Left() < 0 && !truncated {
		return invalid("size of the SPS")
	}
	if !s.HasRestrictions && s.ReferenceFrames != 0 {
		s.ReorderFrames = min(mostFrames-1, mostBlocks(s.Level)/(s.WidthInBlocks*s.HeightInBlocks))
	}
	// Many streams repeat their parameter sets. Then the decoder does not have to start again.
	if old := p.SPS[s.ID]; old == nil || !reflect.DeepEqual(old, s) {
		p.SPS[s.ID] = s
	}
	return nil
}

// fill sets all elements of a list.
//
// Parameters:
//   - list: the list.
//   - value: the value.
func fill(list []uint8, value uint8) {
	for i := range list {
		list[i] = value
	}
}

// mostBlocks returns the largest number of blocks in the buffer of a decoder.
//
// Parameters:
//   - level: the level of the stream, multiplied by 10.
func mostBlocks(level uint8) int {
	switch level {
	case 10:
		return 396
	case 11:
		return 900
	case 12, 13, 20:
		return 2376
	case 21:
		return 4752
	case 22, 30:
		return 8100
	case 31:
		return 18000
	case 32:
		return 20480
	case 40, 41:
		return 32768
	case 42:
		return 34816
	case 50:
		return 110400
	case 51, 52:
		return 184320
	}
	return math.MaxInt
}

// readFormat reads the chroma format, the bit depth and the scaling lists.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readFormat(r *bitio.Reader) error {
	chroma := r.UE()
	if chroma > 3 {
		return invalid("chroma format")
	}
	s.ChromaFormat = uint8(chroma)
	if chroma == 3 && r.Flag() {
		return fmt.Errorf("H.264 with independent color planes: %w", avutil.ErrUnsupported)
	}
	luma, chromaDepth := r.UE(), r.UE()
	if luma != chromaDepth {
		return fmt.Errorf("H.264 with different bit depths for luma and chroma: %w", avutil.ErrUnsupported)
	}
	if luma > 6 {
		return invalid("bit depth")
	}
	s.BitDepth = uint8(luma) + 8
	s.TransformBypass = r.Flag()
	if s.HasScaling = r.Flag(); s.HasScaling {
		return s.Scaling.read(r, nil, true, chroma == 3)
	}
	return nil
}

// readOrder reads the parameters for the output order.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readOrder(r *bitio.Reader) error {
	kind := r.UE()
	switch s.OrderType = uint8(kind); kind {
	case 0:
		size := r.UE()
		if size > 12 {
			return invalid("size of the output order")
		}
		s.OrderBits = int(size) + 4
	case 1:
		s.OrderDeltaAlwaysZero = r.Flag()
		s.OffsetForNonReference, s.OffsetForBottom = r.SE(), r.SE()
		count := r.UE()
		if count > 255 {
			return invalid("output order")
		}
		s.OffsetsForReference = make([]int32, count)
		for i := range s.OffsetsForReference {
			s.OffsetsForReference[i] = r.SE()
		}
	case 2:
	default:
		return invalid("type of the output order")
	}
	return nil
}

// readSize reads the size of the pictures.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readSize(r *bitio.Reader) error {
	width, height := int(r.UE())+1, int(r.UE())+1
	fields := 1
	if s.FramesOnly = r.Flag(); !s.FramesOnly {
		fields = 2
		s.AdaptiveFields = r.Flag()
	}
	s.WidthInBlocks, s.HeightInBlocks = width, height*fields
	if avutil.CheckImageSize(16*s.WidthInBlocks, 16*s.HeightInBlocks) != nil {
		return invalid("size of the picture")
	}
	s.Direct8x8 = r.Flag()
	if !r.Flag() {
		return nil
	}
	var crop [4]int
	for i := range crop {
		crop[i] = int(r.UE())
	}
	stepX, stepY := 1, fields
	if s.ChromaFormat == 1 || s.ChromaFormat == 2 {
		stepX = 2
	}
	if s.ChromaFormat == 1 {
		stepY *= 2
	}
	if (crop[0]+crop[1])*stepX >= 16*s.WidthInBlocks || (crop[2]+crop[3])*stepY >= 16*s.HeightInBlocks {
		return invalid("visible part of the picture")
	}
	s.CropLeft, s.CropRight, s.CropTop, s.CropBottom = crop[0]*stepX, crop[1]*stepX, crop[2]*stepY, crop[3]*stepY
	return nil
}

// readUsability reads the usability information.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readUsability(r *bitio.Reader) error {
	s.Display = nal.ReadDisplay(r)
	if r.Peek(1) == 1 && r.Left() < 10 {
		return nil // The information is not complete.
	}
	if s.HasTiming = r.Flag(); s.HasTiming {
		s.UnitsInTick, s.TimeScale = r.Bits(32), r.Bits(32)
		s.HasTiming = s.UnitsInTick != 0 && s.TimeScale != 0
		s.FixedRate = r.Flag()
	}
	for _, model := range []*bool{&s.HasNALModel, &s.HasVCLModel} {
		if *model = r.Flag(); *model && !s.readModel(r) {
			return invalid("model of the decoder")
		}
	}
	if s.HasNALModel || s.HasVCLModel {
		r.Skip(1) // The stream has a low delay.
	}
	s.HasPictureTiming = r.Flag()
	if r.Left() == 0 {
		return nil
	}
	if s.HasRestrictions = r.Flag(); s.HasRestrictions {
		r.Skip(1)
		for range 4 {
			r.UE() // The largest sizes and motion vectors.
		}
		reorder := r.UE()
		s.DecodedFrames = int(r.UE())
		if r.Left() < 0 {
			reorder, s.HasRestrictions = 0, false
		}
		if s.ReorderFrames = int(reorder); reorder > mostFrames {
			return invalid("number of reordered frames")
		}
	}
	return nil
}

// readModel reads the parameters of one model of a decoder.
//
// Parameters:
//   - r: the parameter set.
func (s *SPS) readModel(r *bitio.Reader) bool {
	count := r.UE() + 1
	if count > 32 {
		return false
	}
	s.BufferCount = int(count)
	r.Skip(8)
	for range count {
		r.UE() // The bit rate and the size of the buffer.
		r.UE()
		r.Skip(1)
	}
	s.InitialDelayBits, s.RemovalDelayBits, s.OutputDelayBits = int(r.Bits(5))+1, int(r.Bits(5))+1, int(r.Bits(5))+1
	s.TimeOffsetBits = int(r.Bits(5))
	return true
}

// AddPPS reads a picture parameter set and stores it. Its sequence parameter set must exist.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (p *ParameterSets) AddPPS(payload []byte) error {
	r := bitio.NewReader(payload)
	id, spsID := r.UE(), r.UE()
	if id >= mostPPS || spsID >= mostSPS || p.SPS[spsID] == nil {
		return invalid("number of the PPS")
	}
	s := p.SPS[spsID]
	if s.BitDepth == 11 || s.BitDepth == 13 {
		return fmt.Errorf("H.264 with %d bits: %w", s.BitDepth, avutil.ErrUnsupported)
	}
	pps := &PPS{SPS: s, Arithmetic: r.Flag(), HasOrderDelta: r.Flag(), Scaling: s.Scaling}
	if r.UE() != 0 {
		return fmt.Errorf("H.264 with groups of slices: %w", avutil.ErrUnsupported)
	}
	for i := range pps.ReferenceCounts {
		count := r.UE()
		if count > 31 {
			return invalid("number of references")
		}
		pps.ReferenceCounts[i] = int(count) + 1
	}
	pps.Weighted, pps.WeightedBipred = r.Flag(), uint8(r.Bits(2))
	base := 26 + 6*(int(s.BitDepth)-8)
	pps.InitialQP, pps.InitialQS = int(r.SE())+base, int(r.SE())+base
	pps.ChromaOffsets[0] = int(r.SE())
	pps.HasDeblocking, pps.ConstrainedIntra, pps.HasRedundantSlices = r.Flag(), r.Flag(), r.Flag()

	pps.ChromaOffsets[1] = pps.ChromaOffsets[0]
	simple := s.Profile == profileBaseline || s.Profile == profileMain || s.Profile == profileExtended
	if r.Position() < nal.BitLength(payload) && !(simple && s.Constraints&7 != 0) {
		pps.Transform8x8 = r.Flag()
		if r.Flag() {
			var base *ScalingLists
			if s.HasScaling {
				base = &s.Scaling
			}
			if err := pps.Scaling.read(&r, base, pps.Transform8x8, s.ChromaFormat == 3); err != nil {
				return err
			}
		}
		pps.ChromaOffsets[1] = int(r.SE())
	}
	for _, offset := range pps.ChromaOffsets {
		if offset < -12 || offset > 12 {
			return invalid("quantizer of the chroma planes")
		}
	}
	p.PPS[id] = pps
	return nil
}

// add reads a NAL unit if it is a parameter set. Some files contain parameter sets without the bytes that prevent an
// incorrect start code, or parameter sets that are not complete.
//
// Parameters:
//   - unit: the NAL unit.
func (p *ParameterSets) add(unit []byte) {
	if len(unit) < 2 {
		return
	}
	payload, raw := nal.Payload(unit, 1)[1:], unit[1:]
	switch unit[0] & 0x1F {
	case unitSPS:
		if p.AddSPS(payload, false) != nil && p.AddSPS(raw, false) != nil {
			_ = p.AddSPS(payload, true)
		}
	case unitPPS:
		if p.AddPPS(payload) != nil {
			_ = p.AddPPS(raw)
		}
	}
}

// AddExtradata reads the parameter sets in the extradata of a stream. The function ignores damaged parameter sets,
// because the packets can contain them too.
//
// Parameters:
//   - data: the extradata.
//
// The result is the number of bytes in the size of each NAL unit. It is zero if the stream has start codes.
func (p *ParameterSets) AddExtradata(data []byte) (sizeBytes int) {
	if len(data) == 0 || data[0] != 1 {
		for unit := range nal.Units(data) {
			p.add(unit)
		}
		return 0
	}
	if len(data) < 7 {
		return 0
	}
	sizeBytes = int(data[4]&3) + 1
	rest := data[6:]
	for _, count := range []int{int(data[5] & 0x1F), -1} {
		if count < 0 { // The number of picture parameter sets.
			if len(rest) == 0 {
				break
			}
			count, rest = int(rest[0]), rest[1:]
		}
		for unit := range nal.SizedUnits(rest, 2) {
			if count == 0 {
				break
			}
			p.add(unit)
			rest = rest[2+len(unit):]
			count--
		}
		if count > 0 {
			break // The record is damaged.
		}
	}
	return sizeBytes
}

// Grade returns the profile for the parameters of a stream.
func (s *SPS) Grade() avcodec.Grade {
	profile := int(s.Profile)
	switch s.Profile {
	case profileBaseline:
		profile |= int(s.Constraints>>1&1) * profileConstrained
	case profileHigh10, profileHigh422, profileHigh444:
		profile |= int(s.Constraints>>3&1) * profileIntra
	}
	return avcodec.KnownGrade(profile)
}

// Size returns the size of the visible part of a picture.
func (s *SPS) Size() (width, height int) {
	return 16*s.WidthInBlocks - s.CropLeft - s.CropRight, 16*s.HeightInBlocks - s.CropTop - s.CropBottom
}
