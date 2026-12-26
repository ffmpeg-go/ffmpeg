// Copyright (C) 2004 Gildas Bazin, 2004 Benjamin Zores, 2006 Benjamin Larsson, 2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/dca.c, libavcodec/dca.h and libavcodec/dcamath.h in FFmpeg 9.1.

// Package dca contains the decoder, the encoder, the parser and the bitstream filter for DTS audio.
//
// A packet starts with a core frame, with an extension substream, or with a core frame and an extension substream after it.
// The core has a maximum of 6 channels, and its extensions add channels, higher frequencies and a higher bit rate. The
// extension substream can also contain a lossless version of the audio (DTS-HD Master Audio), or a frame of the codec for low
// bit rates (DTS Express).
package dca

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the words at the start of the frames and of their parts.
const (
	syncCore          = 0x7FFE8001
	syncCoreLittle    = 0xFE7F0180
	syncCore14        = 0x1FFFE800 // Each word with 16 bits contains 14 bits of the frame.
	syncCore14Little  = 0xFF1F00E8
	syncExtraChannel  = 0x5A5A5A5A
	syncExtraChannels = 0x47004A03
	syncWideBand      = 0x1D95F262
	syncResolution    = 0x655E315E
	syncExpress       = 0x0A801921
	syncLossless      = 0x41A29547
	syncSubstream     = 0x64582025
	syncAuxiliary     = 0x9A1105A0
	syncObjects       = 0x02000850
	syncObjectsIMAX   = 0xF14000D0
)

// These numbers describe the core.
const (
	headerSize   = 18 // The number of bytes that are necessary for ParseHeader.
	blockSize    = 32 // The number of samples in a block of the output.
	subbandBlock = 8  // The number of samples of a subband that have one code.
	coreSubbands = 32
)

// audioMode is the arrangement of the channels in the core, without the low-frequency channel.
type audioMode uint8

// These are the values of audioMode. The numbers tell how many channels are at the front and at the rear.
const (
	modeMono audioMode = iota
	modeDualMono
	modeStereo
	modeSumDifference // The channels contain the sum and the difference of left and right.
	modeMatrix        // The two channels also contain the surround channel.
	mode3F
	mode2F1R
	mode3F1R
	mode2F2R
	mode3F2R
	modeCount
)

// These are the values of the field Low of a header: the number of samples of the output for one sample of the low-frequency
// channel.
const (
	lowNone = iota
	low128
	low64
	lowInvalid
)

// extension is the type of the data after the usual channels of a core frame.
type extension uint8

// These are the values of extension.
const (
	extensionChannel  extension = 0 // XCH: one more channel.
	extensionWideBand extension = 2 // X96: frequencies above 24 kHz.
	extensionChannels extension = 6 // XXCH: more channels.
)

// speaker is the number of a channel in the masks of DTS.
type speaker int8

// These are the values of speaker.
const (
	center speaker = iota
	left
	right
	surroundLeft
	surroundRight
	lowFrequency
	surroundCenter
	rearLeft
	rearRight
	sideLeft
	sideRight
	speakerCount = 32
	lastSpeaker  = 27 // The speakers after this one are reserved.
)

// mask returns the bit of the speaker in a mask.
func (s speaker) mask() speakerMask { return 1 << s }

// speakerMask is a set of speakers.
type speakerMask uint32

// These are the values of speakerMask for the usual arrangements.
const (
	maskMono     speakerMask = 1 << center
	maskStereo   speakerMask = 1<<left | 1<<right
	mask3F       speakerMask = maskStereo | maskMono
	mask50       speakerMask = mask3F | 1<<surroundLeft | 1<<surroundRight
	mask51       speakerMask = mask50 | 1<<lowFrequency
	mask70Wide   speakerMask = mask50 | 1<<17 | 1<<18
	mask71Wide   speakerMask = mask70Wide | 1<<lowFrequency
	maskAllKnown speakerMask = 1<<(lastSpeaker+1) - 1
)

// has tells if a speaker is in the set.
//
// Parameters:
//   - s: the speaker.
func (m speakerMask) has(s speaker) bool { return s >= 0 && m>>s&1 != 0 }

// count returns the number of speakers.
func (m speakerMask) count() int { return bits.OnesCount32(uint32(m)) }

// speakers calls a function for each speaker in ascending order.
//
// Parameters:
//   - yield: the function. It returns false to stop.
func (m speakerMask) speakers(yield func(speaker) bool) {
	for ; m != 0; m &= m - 1 {
		if !yield(speaker(bits.TrailingZeros32(uint32(m)))) {
			return
		}
	}
}

// CountChannels returns the number of speakers for a mask in an extension substream. One bit can represent a pair of speakers.
//
// Parameters:
//   - mask: the mask.
func CountChannels(mask uint32) int {
	const pairs = 0xAE66 // The bits that represent two speakers.
	return bits.OnesCount32(mask&0xFFFF) + bits.OnesCount32(mask&pairs)
}

// SampleRates contains the sample rates for the codes in the header of a core frame. A reserved code has the value zero.
var SampleRates = [16]int{0, 8000, 16000, 32000, 0, 0, 11025, 22050, 44100, 0, 0, 12000, 24000, 48000, 96000, 192000}

// sampleBits contains the number of bits in the source samples for the codes in the header of a core frame.
var sampleBits = [8]uint8{16, 16, 20, 20, 0, 24, 24, 0}

// Header is the start of a core frame.
type Header struct {
	HasChecksum bool
	Blocks      int // The number of blocks with 32 samples.
	FrameSize   int // In bytes.
	SampleRate  int
	BitRate     int64

	mode                  audioMode
	hasRange              bool // There is a level for the dynamic range.
	hasTime               bool // There is a time stamp.
	hasAuxiliary          bool
	extension             extension
	hasExtension          bool
	hasAllSyncs           bool // Each part of a subframe has a synchronization word, not only the subframe.
	low                   int  // For example low64.
	keepsHistory          bool // The predictors use the samples of the last frame.
	isPerfect             bool // The filter bank must have a perfect reconstruction.
	sourceBits            int
	isExtendedSurround    bool // The surround channels contain the signal of the center surround channel.
	hasFrontDifference    bool // Left and right contain a sum and a difference.
	hasSurroundDifference bool
}

// errSync is the error for data that does not start with a frame.
var errSync = fmt.Errorf("no DTS frame: %w", avutil.ErrInvalidData)

// invalid returns the error for data that is not correct.
//
// Parameters:
//   - what: the part of the frame that has the error.
func invalid(what string) error { return fmt.Errorf("invalid %s: %w", what, avutil.ErrInvalidData) }

// unsupported returns the error for data that the decoder cannot use.
//
// Parameters:
//   - what: the property that is not supported.
func unsupported(what string) error {
	return fmt.Errorf("%s in DTS: %w", what, avutil.ErrUnsupported)
}

// ParseHeader reads the header of a core frame in each of the four orders of the bits.
//
// Parameters:
//   - data: the frame. It must have at least 18 bytes.
func ParseHeader(data []byte) (Header, error) {
	if len(data) < headerSize {
		return Header{}, errSync
	}
	data, err := normalize(nil, data[:headerSize])
	if err != nil {
		return Header{}, err
	}
	r := bitio.NewReader(data)
	return readHeader(&r)
}

// readHeader reads the header of a core frame.
//
// Parameters:
//   - r: the frame.
func readHeader(r *bitio.Reader) (h Header, err error) {
	if r.Bits(32) != syncCore {
		return h, errSync
	}
	isUsual := r.Flag()
	reserved := func(what string) error { // An unusual frame can have this value, but the decoder does not support it.
		if isUsual {
			return invalid(what)
		}
		return unsupported(what)
	}
	if r.Bits(5)+1 != blockSize {
		return h, reserved("number of missing samples")
	}
	h.HasChecksum = r.Flag()
	if h.Blocks = int(r.Bits(7)) + 1; h.Blocks%subbandBlock != 0 {
		return h, reserved("number of blocks")
	}
	if h.FrameSize = int(r.Bits(14)) + 1; h.FrameSize < 96 {
		return h, invalid("size of the DTS frame")
	}
	if h.mode = audioMode(r.Bits(6)); h.mode >= modeCount {
		return h, unsupported("channel arrangement")
	}
	if h.SampleRate = SampleRates[r.Bits(4)]; h.SampleRate == 0 {
		return h, invalid("sample rate")
	}
	h.BitRate = bitRates[r.Bits(5)]
	if r.Flag() {
		return h, invalid("reserved bit")
	}
	h.hasRange, h.hasTime, h.hasAuxiliary = r.Flag(), r.Flag(), r.Flag()
	r.Skip(1) // The source is an HDCD.
	h.extension, h.hasExtension = extension(r.Bits(3)), r.Flag()
	h.hasAllSyncs = r.Flag()
	if h.low = int(r.Bits(2)); h.low == lowInvalid {
		return h, invalid("type of the low-frequency channel")
	}
	h.keepsHistory = r.Flag()
	if h.HasChecksum {
		r.Skip(16)
	}
	h.isPerfect = r.Flag()
	r.Skip(4 + 2) // The version of the encoder and the permission to copy.
	resolution := r.Bits(3)
	h.sourceBits, h.isExtendedSurround = int(sampleBits[resolution]), resolution&1 != 0
	if h.sourceBits == 0 {
		return h, invalid("resolution of the source")
	}
	h.hasFrontDifference, h.hasSurroundDifference = r.Flag(), r.Flag()
	r.Skip(4) // The level of the dialog.
	return h, nil
}

// isSync tells if a word is the start of a core frame or of an extension substream.
//
// Parameters:
//   - word: the first 32 bits.
func isSync(word uint32) bool {
	switch word {
	case syncCore, syncCoreLittle, syncCore14, syncCore14Little, syncSubstream:
		return true
	}
	return false
}

// HeaderCounts counts the headers of core frames in a file for each order of the bits and each sample rate.
type HeaderCounts [4 * len(SampleRates)]int

// Add examines some data and counts it if it is a correct header.
//
// Parameters:
//   - data: the bytes. They can be the end of a file.
func (c *HeaderCounts) Add(data []byte) {
	if len(data) < 6 {
		return
	}
	word := coreMarker(binary.BigEndian.Uint32(data), binary.BigEndian.Uint16(data[4:]))
	order := slices.Index([]uint32{syncCore, syncCoreLittle, syncCore14, syncCore14Little}, word)
	if order < 0 {
		return
	}
	if h, err := ParseHeader(data); err == nil {
		c[order+4*slices.Index(SampleRates[:], h.SampleRate)]++
	}
}

// Most returns the largest count and the sum of all counts.
func (c *HeaderCounts) Most() (most, total int) {
	for _, n := range c {
		most, total = max(most, n), total+n
	}
	return most, total
}

// normalize converts a frame to the big-endian order with 16 bits in each word.
//
// Parameters:
//   - buffer: memory for the result. The function uses it only if a conversion is necessary.
//   - data: the frame. It must have at least 4 bytes.
func normalize(buffer, data []byte) ([]byte, error) {
	word := binary.BigEndian.Uint32(data)
	var order binary.ByteOrder = binary.BigEndian
	switch word {
	case syncCore, syncSubstream:
		return data, nil
	case syncCoreLittle, syncCore14Little:
		order = binary.LittleEndian
	case syncCore14:
	default:
		return nil, errSync
	}
	// at returns one word. An additional byte at the end is the first byte of a word.
	at := func(i int) uint16 {
		if i+1 < len(data) {
			return order.Uint16(data[i:])
		}
		return order.Uint16([]byte{data[i], 0})
	}
	if word == syncCoreLittle {
		buffer = buffer[:0]
		for i := 0; i < len(data); i += 2 {
			buffer = binary.BigEndian.AppendUint16(buffer, at(i))
		}
		return buffer[:len(data)], nil
	}
	w := bitio.NewWriter(buffer)
	for i := 0; i < len(data); i += 2 {
		w.Bits(14, uint32(at(i))&(1<<14-1))
	}
	return w.Bytes(), nil
}

// seek moves a reader forward.
//
// Parameters:
//   - r: the reader.
//   - position: the new position in bits. The result is false if it is before the present position or after the end.
func seek(r *bitio.Reader, position int) bool {
	ahead := position - r.Position()
	if ahead < 0 || ahead > r.Left() {
		return false
	}
	r.SetPosition(position)
	return true
}

// round removes bits from a number and rounds the result.
//
// Parameters:
//   - v: the number.
//   - bits: the number of bits. If it is zero, the number does not change.
func round(v int64, bits uint) int32 { return int32((v + 1<<bits>>1) >> bits) }

// multiply returns a product with a rounded result.
//
// Parameters:
//   - a, b: the factors.
//   - bits: the number of bits after the point.
func multiply(a, b int32, bits uint) int32 { return round(int64(a)*int64(b), bits) }

// limit limits a sample to 24 bits.
//
// Parameters:
//   - v: the sample.
func limit(v int32) int32 { return min(max(v, -1<<23), 1<<23-1) }

// logarithm returns the largest number n such that 1<<n is not more than v. The result for zero is zero.
//
// Parameters:
//   - v: the number.
func logarithm(v uint32) int { return bits.Len32(v|1) - 1 }
