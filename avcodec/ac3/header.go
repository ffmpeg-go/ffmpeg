// Common code for AC-3 and E-AC-3
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2003 Michael Niedermayer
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

// Ported to Go from libavcodec/ac3_parser.c, libavcodec/ac3defs.h, libavcodec/ac3tab.c and
// libavcodec/ac3_channel_layout_tab.h in FFmpeg 9.1.

// Package ac3 contains the decoders, the encoders and the parser for AC-3 and E-AC-3.
//
// A frame has from 1 to 6 blocks of 256 samples for each channel. The indexes of the channels in this package are in the
// order of the stream: 0 is the coupling channel, then come the channels with the full bandwidth, and the low-frequency
// channel is the last one. The coupling channel contains the high frequencies of several channels.
package ac3

import (
	"bytes"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	blockSize  = 256
	maxBlocks  = 6
	headerSize = 7 // The number of bytes that are necessary to find the size of a frame.

	coupling          = 0  // The index of the coupling channel.
	maxChannels       = 7  // The largest number of channels in a frame, with the coupling channel.
	maxOutputChannels = 16 // The largest number of channels in an independent frame and its dependent frame.
	criticalBands     = 50
	maxCouplingBands  = 18
	maxExtensionBands = 17
)

// Mode is the arrangement of the channels with the full bandwidth.
type Mode int

// These are the values of [Mode]. The names give the number of front channels and the number of surround channels.
const (
	ModeDualMono Mode = iota
	ModeMono
	ModeStereo
	Mode3F
	Mode2F1R
	Mode3F1R
	Mode2F2R
	Mode3F2R
)

// FrameType is the relation between a frame and the other frames of an E-AC-3 stream.
type FrameType int

// These are the values of [FrameType]. A frame of AC-3 has the type Converted.
const (
	Independent FrameType = iota
	Dependent             // The frame adds channels to the independent frame before it.
	Converted
	reservedType
)

// These are the bits of a mask for the channels. Refer to [avutil.ChannelLayout].
const (
	frontLeft = 1 << iota
	frontRight
	frontCenter
	lowFrequency
	backLeft
	backRight
	frontLeftOfCenter
	frontRightOfCenter
	backCenter
	sideLeft
	sideRight
	topCenter
	topFrontLeft
	topFrontCenter
	topFrontRight
	topBackLeft
	_
	topBackRight

	wideLeft            = 1 << 31
	wideRight           = 1 << 32
	surroundDirectLeft  = 1 << 33
	surroundDirectRight = 1 << 34
	lowFrequency2       = 1 << 35
)

// modeMasks contains the channels of each [Mode].
var modeMasks = [8]uint64{
	ModeDualMono: frontLeft | frontRight,
	ModeMono:     frontCenter,
	ModeStereo:   frontLeft | frontRight,
	Mode3F:       frontLeft | frontRight | frontCenter,
	Mode2F1R:     frontLeft | frontRight | backCenter,
	Mode3F1R:     frontLeft | frontRight | frontCenter | backCenter,
	Mode2F2R:     frontLeft | frontRight | sideLeft | sideRight,
	Mode3F2R:     frontLeft | frontRight | frontCenter | sideLeft | sideRight,
}

// Layout returns the channels of a mode.
//
// Parameters:
//   - hasLowFrequency: add the low-frequency channel.
func (m Mode) Layout(hasLowFrequency bool) avutil.ChannelLayout {
	mask := modeMasks[m]
	if hasLowFrequency {
		mask |= lowFrequency
	}
	return avutil.LayoutFromMask(mask)
}

// mapLocations contains the channels for each bit of the channel map in a dependent frame. The first element is for the
// highest bit.
var mapLocations = [16]uint64{
	frontLeft, frontCenter, frontRight, sideLeft, sideRight, frontLeftOfCenter | frontRightOfCenter, backLeft | backRight,
	backCenter, topCenter, surroundDirectLeft | surroundDirectRight, wideLeft | wideRight, topFrontLeft | topFrontRight,
	topFrontCenter, topBackLeft | topBackRight, lowFrequency2, lowFrequency,
}

// mapChannels returns the channels in the channel map of a dependent frame.
//
// Parameters:
//   - channels: the map.
func mapChannels(channels uint16) uint64 {
	var mask uint64
	for i, location := range mapLocations {
		if channels&(1<<(15-i)) != 0 {
			mask |= location
		}
	}
	return mask
}

// gainLevels contains the levels to which a stream refers with an index, from +3 dB to -9 dB.
var gainLevels = [9]float32{math.Sqrt2, 1.1892071150027209, 1, 0.8408964152537145, math.Sqrt2 / 2, 0.5946035575013605, 0.5, 0, 0.3535533905932738}

// sampleRates contains the sample rate for each code.
var sampleRates = [3]int{48000, 44100, 32000}

// These tables convert codes in the header of AC-3 to indexes into gainLevels.
var (
	centerLevels   = [4]int{4, 5, 6, 5}
	surroundLevels = [4]int{4, 6, 7, 6}
)

// blockCounts contains the number of blocks for each code in E-AC-3.
var blockCounts = [4]int{1, 2, 3, 6}

// These are the possible errors in a header.
var (
	errSync       = fmt.Errorf("frame sync error: %w", avutil.ErrInvalidData)
	errVersion    = fmt.Errorf("invalid bitstream id: %w", avutil.ErrInvalidData)
	errSampleRate = fmt.Errorf("invalid sample rate: %w", avutil.ErrInvalidData)
	errFrameSize  = fmt.Errorf("invalid frame size: %w", avutil.ErrInvalidData)
	errFrameType  = fmt.Errorf("invalid frame type: %w", avutil.ErrInvalidData)
	errChannelMap = fmt.Errorf("invalid channel map: %w", avutil.ErrInvalidData)
)

// Program contains the levels of one program. Only a stream with two mono programs has a second one.
type Program struct {
	Dialog        int   // The level of the dialog in dB relative to full scale. It is zero if it is not known.
	HasHeavyRange bool  // HeavyRange is valid.
	HeavyRange    uint8 // The code of the gain for a small dynamic range.
}

// MixLevels tells how to mix the channels to stereo. The levels are indexes into a table of the standard.
type MixLevels struct {
	Preferred                int // 1 is Lt/Rt, 2 is Lo/Ro, 3 is Dolby Pro Logic II, and 0 is not indicated.
	Center, Surround         int // The levels for Lo/Ro.
	CenterLtRt, SurroundLtRt int
	LowFrequency             int
	HasLowFrequency          bool // LowFrequency is valid.
}

// info converts the levels to factors.
func (m *MixLevels) info() avutil.DownmixInfo {
	info := avutil.DownmixInfo{
		Preferred: [4]avutil.DownmixType{avutil.DownmixUnknown, avutil.DownmixLtRt, avutil.DownmixLoRo, avutil.DownmixDPLII}[m.Preferred],
		Center:    float64(gainLevels[m.Center]), Surround: float64(gainLevels[m.Surround]),
		CenterLtRt: float64(gainLevels[m.CenterLtRt]), SurroundLtRt: float64(gainLevels[m.SurroundLtRt]),
	}
	if m.HasLowFrequency {
		info.LowFrequency = float64(lowFrequencyLevels[m.LowFrequency])
	}
	return info
}

// Header contains the information at the start of a frame.
type Header struct {
	Version         int // The bitstream identification. A value larger than 10 is E-AC-3.
	FrameType       FrameType
	FrameSize       int // In bytes.
	Blocks          int // The number of blocks.
	SampleRate      int
	SampleRateCode  int
	SampleRateShift int   // The sample rate was divided by two this number of times.
	BitRateCode     int   // The index of the bit rate in AC-3, or -1.
	BitRate         int64 // In bits for each second.
	Service         int   // The code of the purpose of the stream.
	Mode            Mode
	HasLowFrequency bool // The frame has a low-frequency channel.
	Channels        int
	Layout          avutil.ChannelLayout
	Programs        [2]Program
	Mix             MixLevels
	Surround        int    // The code for Dolby Surround in a stereo stream. The value 2 means that it is in use.
	SurroundEX      int    // The code for Dolby Surround EX.
	Headphone       int    // The code for Dolby Headphone.
	ChannelMap      uint16 // The channels in a dependent frame, or zero.
	HasObjects      bool   // The stream has Dolby Atmos objects.
	Complexity      int    // The complexity of the objects.
}

// IsEnhanced tells if the frame is E-AC-3.
func (h *Header) IsEnhanced() bool { return h.Version > 10 }

// AudioService returns the purpose of the stream.
func (h *Header) AudioService() avcodec.AudioService {
	if h.Service == 7 && h.Channels > 1 {
		return avcodec.ServiceKaraoke
	}
	return avcodec.AudioService(h.Service)
}

// programs returns the number of programs in the frame.
func (h *Header) programs() int {
	if h.Mode == ModeDualMono {
		return 2
	}
	return 1
}

// ParseHeader reads the header of a frame.
//
// Parameters:
//   - data: the start of the frame.
func ParseHeader(data []byte) (Header, error) {
	r := bitio.NewReader(data)
	return readHeader(&r)
}

// readHeader reads the header of a frame. If the function returns an error, the header is not complete.
//
// Parameters:
//   - r: the source. After the call, its position is after the header.
func readHeader(r *bitio.Reader) (Header, error) {
	if r.Bits(16) != 0x0B77 {
		return Header{}, errSync
	}
	h := Header{Version: int(r.Peek(29) & 0x1F), Blocks: maxBlocks, BitRateCode: -1}
	if h.Version > 16 {
		return h, errVersion
	}
	h.Mix.Center, h.Mix.Surround = 5, 6
	read, readRest := h.readStart, h.readRest
	if h.IsEnhanced() {
		read, readRest = h.readEnhancedStart, h.readEnhancedRest
	}
	if err := read(r); err != nil {
		return h, err
	}
	h.Channels = int(fullChannels[h.Mode])
	mask := modeMasks[h.Mode]
	if h.HasLowFrequency {
		h.Channels++
		mask |= lowFrequency
	}
	h.Layout = avutil.LayoutFromMask(mask)
	return h, readRest(r)
}

// readStart reads the first part of a header of AC-3.
//
// Parameters:
//   - r: the source.
func (h *Header) readStart(r *bitio.Reader) error {
	r.Skip(16) // A check.
	if h.SampleRateCode = int(r.Bits(2)); h.SampleRateCode == 3 {
		return errSampleRate
	}
	size := int(r.Bits(6))
	if size >= len(frameSizes) {
		return errFrameSize
	}
	r.Skip(5) // The version.
	h.BitRateCode, h.FrameType = size>>1, Converted
	h.FrameSize = 2 * int(frameSizes[size][h.SampleRateCode])
	h.SampleRateShift = max(h.Version, 8) - 8
	h.SampleRate = sampleRates[h.SampleRateCode] >> h.SampleRateShift
	h.BitRate = int64(bitRates[h.BitRateCode]) * 1000 >> h.SampleRateShift

	h.Service, h.Mode = int(r.Bits(3)), Mode(r.Bits(3))
	switch {
	case h.Mode == ModeStereo:
		h.Surround = int(r.Bits(2))
	default:
		if h.Mode&1 != 0 && h.Mode != ModeMono {
			h.Mix.Center = centerLevels[r.Bits(2)]
		}
		if h.Mode&4 != 0 {
			h.Mix.Surround = surroundLevels[r.Bits(2)]
		}
	}
	h.HasLowFrequency = r.Flag()
	return nil
}

// readRest reads the second part of a header of AC-3.
//
// Parameters:
//   - r: the source.
func (h *Header) readRest(r *bitio.Reader) error {
	for i := range h.programs() {
		h.Programs[i].read(r)
		skipOptional(r, 8) // The language.
		skipOptional(r, 7) // Information about the production.
	}
	r.Skip(2) // The bits for the copyright and the original.
	if h.Version != 6 {
		skipOptional(r, 14) // The two parts of the time.
		skipOptional(r, 14)
	} else {
		if r.Flag() {
			h.Mix.Preferred, h.Mix.CenterLtRt, h.Mix.SurroundLtRt = int(r.Bits(2)), int(r.Bits(3)), max(int(r.Bits(3)), 3)
			h.Mix.Center, h.Mix.Surround = int(r.Bits(3)), max(int(r.Bits(3)), 3)
		}
		if r.Flag() {
			h.SurroundEX, h.Headphone = int(r.Bits(2)), int(r.Bits(2))
			r.Skip(10)
		}
	}
	if r.Flag() {
		r.Skip(8 * (int(r.Bits(6)) + 1))
	}
	return nil
}

// read reads the levels of a program.
//
// Parameters:
//   - r: the source.
func (p *Program) read(r *bitio.Reader) {
	p.Dialog = -int(r.Bits(5))
	if p.HasHeavyRange = r.Flag(); p.HasHeavyRange {
		p.HeavyRange = uint8(r.Bits(8))
	}
}

// skipOptional ignores data that comes after a bit which tells if the data is there.
//
// Parameters:
//   - r: the source.
//   - n: the number of bits.
func skipOptional(r *bitio.Reader, n int) {
	if r.Flag() {
		r.Skip(n)
	}
}

// readEnhancedStart reads the first part of a header of E-AC-3.
//
// Parameters:
//   - r: the source.
func (h *Header) readEnhancedStart(r *bitio.Reader) error {
	if h.FrameType = FrameType(r.Bits(2)); h.FrameType == reservedType {
		return errFrameType
	}
	substream := r.Bits(3)
	if h.FrameSize = 2 * (int(r.Bits(11)) + 1); h.FrameSize < headerSize {
		return errFrameSize
	}
	if h.SampleRateCode = int(r.Bits(2)); h.SampleRateCode == 3 {
		code := r.Bits(2)
		if code == 3 {
			return errSampleRate
		}
		h.SampleRate, h.SampleRateShift = sampleRates[code]/2, 1
	} else {
		h.Blocks, h.SampleRate = blockCounts[r.Bits(2)], sampleRates[h.SampleRateCode]
	}
	h.Mode, h.HasLowFrequency = Mode(r.Bits(3)), r.Flag()
	h.BitRate = 8 * int64(h.FrameSize) * int64(h.SampleRate) / int64(h.Blocks*blockSize)
	if substream != 0 {
		return errFrameType // Only the first program of a stream is supported, as in FFmpeg.
	}
	r.Skip(5) // The version.
	return nil
}

// readEnhancedRest reads the second part of a header of E-AC-3.
//
// Parameters:
//   - r: the source.
func (h *Header) readEnhancedRest(r *bitio.Reader) error {
	for i := range h.programs() {
		h.Programs[i].read(r)
	}
	if h.FrameType == Dependent && r.Flag() {
		channels := uint16(r.Bits(16))
		if bits.OnesCount64(mapChannels(channels)) > maxOutputChannels {
			return errChannelMap
		}
		h.ChannelMap = channels
	}
	if r.Flag() {
		h.readMix(r)
	}
	if r.Flag() {
		h.Service = int(r.Bits(3))
		r.Skip(2) // The bits for the copyright and the original.
		if h.Mode == ModeStereo {
			h.Surround, h.Headphone = int(r.Bits(2)), int(r.Bits(2))
		}
		if h.Mode >= Mode2F2R {
			h.SurroundEX = int(r.Bits(2))
		}
		for range h.programs() {
			skipOptional(r, 8) // Information about the production.
		}
		if h.SampleRateCode != 3 {
			r.Skip(1) // The sample rate of the source.
		}
	}
	if h.FrameType == Independent && h.Blocks != maxBlocks {
		r.Skip(1) // A bit for the conversion to AC-3.
	}
	if h.FrameType == Converted && (h.Blocks == maxBlocks || r.Flag()) {
		r.Skip(6) // The code of the size in AC-3.
	}
	if r.Flag() {
		size := int(r.Bits(6)) + 1
		r.Skip(7)
		if h.HasObjects = r.Flag(); h.HasObjects {
			h.Complexity = int(r.Bits(8))
			size = max(size, 2) // FFmpeg reads the second byte although the size can be 1.
			size--
		}
		r.Skip(8 * (size - 1))
	}
	return nil
}

// readMix reads the information about the mix of the channels and of several programs.
//
// Parameters:
//   - r: the source.
func (h *Header) readMix(r *bitio.Reader) {
	if h.Mode > ModeStereo {
		h.Mix.Preferred = int(r.Bits(2))
		if h.Mode&1 != 0 {
			h.Mix.CenterLtRt, h.Mix.Center = int(r.Bits(3)), int(r.Bits(3))
		}
		if h.Mode&4 != 0 {
			h.Mix.SurroundLtRt, h.Mix.Surround = max(int(r.Bits(3)), 3), max(int(r.Bits(3)), 3)
		}
	}
	if h.HasLowFrequency {
		if h.Mix.HasLowFrequency = r.Flag(); h.Mix.HasLowFrequency {
			h.Mix.LowFrequency = int(r.Bits(5))
		}
	}
	if h.FrameType != Independent {
		return
	}
	for range h.programs() {
		skipOptional(r, 6) // The level of the program.
	}
	skipOptional(r, 6) // The level of the other program.
	switch r.Bits(2) {
	case 1:
		r.Skip(5)
	case 2:
		r.Skip(12)
	case 3:
		r.Skip(8 * (int(r.Bits(5)) + 2))
	}
	if h.Mode < ModeStereo {
		for range h.programs() {
			skipOptional(r, 14) // The position of a mono program.
		}
	}
	if r.Flag() {
		for range h.Blocks {
			if h.Blocks == 1 || r.Flag() {
				r.Skip(5)
			}
		}
	}
}

// These are the two bytes at the start of a frame, in the usual order and in the opposite order.
var (
	syncWord    = []byte{0x0B, 0x77}
	swappedWord = []byte{0x77, 0x0B}
)

// findSync returns the position of the first frame, or -1 if there is none. The frame can have its bytes in the opposite
// order.
//
// Parameters:
//   - data: the data.
func findSync(data []byte) int {
	first := bytes.Index(data, syncWord)
	if first >= 0 {
		data = data[:first+1]
	}
	if swapped := bytes.Index(data, swappedWord); swapped >= 0 {
		return swapped
	}
	return first
}

// SwapBytes exchanges the two bytes of each pair. A last single byte is lost.
//
// Parameters:
//   - dst: the output. The function uses its memory if it is sufficient.
//   - src: the input.
func SwapBytes(dst, src []byte) []byte {
	dst = dst[:0]
	for i := 0; i+1 < len(src); i += 2 {
		dst = append(dst, src[i+1], src[i])
	}
	return dst
}

// CheckFrame tells if the check at the end of a frame is correct.
//
// Parameters:
//   - frame: the frame.
func CheckFrame(frame []byte) bool { return crc.ANSI16.Update(0, frame[2:]) == 0 }
