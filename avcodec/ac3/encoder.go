// AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2011 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c, libavcodec/ac3enc.h and libavcodec/eac3enc.c in FFmpeg 9.1.

package ac3

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register := func(name, longName string, id avcodec.ID, format avutil.SampleFormat, newAnalyzer func(*encoder) (analyzer, error)) {
		options := slices.Concat([]string{"b", "cutoff", "per_frame_metadata", "stereo_rematrixing", "channel_coupling", "cpl_start_band"}, metadataOptions)
		if id == avcodec.AC3 {
			options = append(options, levelOptions...)
		}
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
			Descriptor:     avcodec.Descriptor{Name: name, LongName: longName, ID: id, Type: avcodec.Audio, Options: options},
			SampleFormats:  []avutil.SampleFormat{format},
			SampleRates:    sampleRates[:],
			Layouts:        encoderLayouts,
			SmallLastFrame: true,
			New: func(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
				return newEncoder(id, frames, options, newAnalyzer)
			},
		})
	}
	register("ac3", "ATSC A/52A (AC-3)", avcodec.AC3, avutil.SampleFloatPlanar, newAnalysis[float32, float32])
	register("ac3_fixed", "ATSC A/52A (AC-3)", avcodec.AC3, avutil.SampleS32Planar, newAnalysis[int32, int64])
	register("eac3", "ATSC A/52 E-AC-3", avcodec.EAC3, avutil.SampleFloatPlanar, newAnalysis[float32, float32])
}

// encoderLayouts contains the layouts for the encoders.
var encoderLayouts = func() (layouts []avutil.ChannelLayout) {
	const front = frontLeft | frontRight
	masks := []uint64{
		frontCenter, front, front | backCenter, front | frontCenter, front | sideLeft | sideRight, front | backLeft | backRight,
		front | frontCenter | backCenter, front | frontCenter | sideLeft | sideRight, front | frontCenter | backLeft | backRight,
	}
	for _, mask := range masks {
		layouts = append(layouts, avutil.LayoutFromMask(mask))
	}
	for i, mask := range masks {
		if i != 4 && i != 5 { // FFmpeg does not have the layouts with four corners and a low-frequency channel.
			layouts = append(layouts, avutil.LayoutFromMask(mask|lowFrequency))
		}
	}
	return layouts
}()

// channelFormat is the arrangement of the channels in the input of an encoder.
type channelFormat struct {
	mode   Mode
	hasLow bool // The input has a low-frequency channel.
	full   int  // The number of channels with the full bandwidth.
	count  int  // The number of all channels.
}

// newChannelFormat finds the arrangement of a layout.
//
// Parameters:
//   - layout: one of encoderLayouts.
func newChannelFormat(layout avutil.ChannelLayout) (channelFormat, error) {
	const front, side, back = frontLeft | frontRight, sideLeft | sideRight, backLeft | backRight
	mask := layout.Mask
	f := channelFormat{hasLow: mask&lowFrequency != 0, count: layout.Channels}
	mask &^= lowFrequency
	if mask&back == back {
		mask = mask&^back | side
	}
	mode := slices.Index(modeMasks[ModeMono:], mask)
	if mode < 0 {
		return f, fmt.Errorf("the channel layout %v is not possible: %w", layout, avutil.ErrUnsupported)
	}
	f.mode = Mode(mode) + ModeMono
	f.full = int(fullChannels[f.mode])
	return f, nil
}

// hasCenter tells if there is a center channel and other channels.
func (f *channelFormat) hasCenter() bool { return f.mode&1 != 0 && f.mode != ModeMono }

// hasSurround tells if there are surround channels.
func (f *channelFormat) hasSurround() bool { return f.mode&4 != 0 }

// order converts the index of an input channel to the index of the channel in the stream. Refer to outputOrder.
func (f *channelFormat) order() []uint8 {
	if f.hasLow {
		return outputOrder[f.mode][1][:f.count]
	}
	return outputOrder[f.mode][0][:f.count]
}

// analyzer converts samples to coefficients. It is the only part of the encoders that depends on the type of the samples.
type analyzer interface {
	// analyze calculates the fixed-point coefficients and the parameters for coupling and rematrixing.
	//
	// Parameters:
	//   - frame: the samples, or nil for silence.
	analyze(frame *avutil.Frame)
}

// encoder converts frames to packets.
type encoder struct {
	analyzer
	channelFormat
	metadata
	parameters avcodec.Parameters
	options    *avutil.Options // The options, if the encoder examines the metadata again for each frame.
	times      avcodec.FrameTimes
	packets    int    // The number of complete packets.
	memory     []byte // The memory of the packets.

	isEnhanced     bool
	version        int // The identification of the bitstream.
	rateCode       int // The code of the sample rate.
	blockCountCode int
	blockCount     int
	bitRateCode    int // The index of the nearest bit rate of AC-3.

	// The size of the frames can change between two values, because the mean bit rate must be correct. All sizes are in bytes.
	smallSize, size             int
	writtenBits, writtenSamples int64
	inverses                    [2]uint32 // Factors for the first check of each size.

	bandwidthCode   int
	usesCoupling    bool
	couplingBands   []int  // The number of coefficients in each band of the coupling channel.
	usesPhases      bool   // At least one element of phases is true.
	phases          []bool // The coupling channel is the difference of the two channels in this band.
	usesRematrixing bool
	rematrixCount   int // The number of bands for rematrixing.

	masking allocation
	offset  int // The ratio of the signal to the noise in the last frame, from 0 to 1023.
	best    int // The index of the pointers to use. Refer to encoderChannel.

	usesFrameCodes bool // One code gives the strategies for the exponents of a channel in all blocks.
	blocks         [maxBlocks]encoderBlock
	channels       [maxChannels]encoderChannel
	sequence       []int                          // The channels in the order of the mantissas in the stream.
	mantissas      [maxChannels][blockSize]uint16 // The mantissas of the present block.
}

// encoderBlock contains the parameters of one block.
type encoderBlock struct {
	sendsRematrix bool // The block has new flags.
	rematrix      [4]bool
	sendsCoupling [maxChannels]bool // The block has new coordinates for the channel.
	coordinates   [maxChannels]coordinates
}

// coordinates contains the levels of a channel relative to the coupling channel, with one level for each band.
type coordinates struct {
	common               uint8 // The part of the exponents that all bands have, divided by 3.
	exponents, mantissas [maxEncoderBands]uint8
}

// maxEncoderBands is the largest number of coupling bands in the encoder.
const maxEncoderBands = 16

// newEncoder makes an encoder.
//
// Parameters:
//   - id: the codec.
//   - frames: the format of the frames.
//   - options: the options of the encoder.
//   - newAnalyzer: a function that makes the first stage.
func newEncoder(id avcodec.ID, frames *avcodec.Parameters, options *avutil.Options, newAnalyzer func(*encoder) (analyzer, error)) (avcodec.Encoder, error) {
	f, err := newChannelFormat(frames.Layout)
	if err != nil {
		return nil, err
	}
	e := &encoder{channelFormat: f, isEnhanced: id == avcodec.EAC3, version: 8, parameters: *frames}
	e.metadata = newMetadata(options, e.isEnhanced)
	bitRate := int64(options.Int("b", 0, 0, math.MaxInt32))
	cutoff := min(options.Int("cutoff", 0, 0, math.MaxInt32), frames.SampleRate/2)
	couplingMode := options.NamedInt("channel_coupling", absent, absent, 1, map[string]int{"auto": absent})
	couplingStart := options.NamedInt("cpl_start_band", absent, absent, 15, map[string]int{"auto": absent})
	e.usesRematrixing = options.Bool("stereo_rematrixing", true) && e.mode == ModeStereo
	if options.Bool("per_frame_metadata", false) {
		e.options = options
	}
	if e.rateCode = slices.Index(sampleRates[:], frames.SampleRate); e.rateCode < 0 {
		return nil, fmt.Errorf("the sample rate %d is not possible: %w", frames.SampleRate, avutil.ErrUnsupported)
	}
	if bitRate, err = e.setBitRate(bitRate); err != nil {
		return nil, err
	}
	if err := e.metadata.complete(&e.channelFormat, e.isEnhanced, options); err != nil {
		return nil, err
	}
	switch {
	case e.isEnhanced:
		e.version = 16
	case e.hasMixing || e.hasInformation:
		e.version = 6
	}

	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = id, 0, bitRate, blockSize*e.blockCount, blockSize
	e.times = avcodec.NewFrameTimes(blockSize)
	e.setBandwidth(cutoff, couplingMode, couplingStart)
	e.setMasking()
	for i := range e.inverses {
		e.inverses[i] = inverseForCheck(e.size + 2*i)
	}
	e.analyzer, err = newAnalyzer(e)
	return e, err
}

// setBitRate selects the size of the frames. For E-AC-3, it also selects the number of blocks.
//
// Parameters:
//   - bitRate: the bit rate that the user wants, or zero.
//
// The result is the bit rate that the encoder uses.
func (e *encoder) setBitRate(bitRate int64) (int64, error) {
	rate := e.parameters.SampleRate
	if bitRate == 0 {
		bitRate = [...]int64{96000, 192000, 320000, 384000, 448000}[e.full-1]
	}
	nearest := int64(math.MaxInt64)
	for i, v := range bitRates {
		if distance := max(int64(v)*1000-bitRate, bitRate-int64(v)*1000); distance < nearest {
			nearest, e.bitRateCode = distance, i
		}
	}
	if !e.isEnhanced {
		e.blockCountCode, e.blockCount = 3, maxBlocks
		e.size = 2 * int(frameSizes[e.bitRateCode*2][e.rateCode])
		e.smallSize = e.size
		return int64(bitRates[e.bitRateCode]) * 1000, nil
	}

	// Use the largest number of blocks for which the frame is not too large.
	var samples int
	var least, most int64
	for e.blockCountCode = 3; ; e.blockCountCode-- {
		e.blockCount = blockCounts[e.blockCountCode]
		samples = blockSize * e.blockCount
		most = int64(2048 * rate / samples * 16)
		least = int64((rate + samples - 1) / samples * 16)
		if bitRate <= most || e.blockCountCode == 0 {
			break
		}
	}
	if bitRate < least || bitRate > most {
		return 0, fmt.Errorf("invalid bit rate. must be %d to %d for this sample rate", least, most)
	}
	words := int(bitRate/16) * samples / rate
	// The smaller of the two sizes must not be larger than the mean size.
	for words > 1 && int64(words*rate/(maxBlocks*blockSize)*16) > bitRate {
		words--
	}
	e.size = 2 * words
	e.smallSize = e.size
	return bitRate, nil
}

// setBandwidth sets the limits of the frequencies in each channel.
//
// Parameters:
//   - cutoff: the highest frequency in Hz, or zero for the usual one.
//   - couplingMode: 0 for no coupling, 1 for coupling, and absent if the encoder selects.
//   - couplingStart: the first band of the coupling channel, or absent.
func (e *encoder) setBandwidth(cutoff, couplingMode, couplingStart int) {
	e.bandwidthCode = int(bandwidthCodes[e.full-1][e.rateCode][e.bitRateCode])
	if cutoff > 0 {
		e.bandwidthCode = min(max((cutoff*2*blockSize/e.parameters.SampleRate-73)/3, 0), 60)
	}
	for i := 1; i <= e.full; i++ {
		e.channels[i].end = e.bandwidthCode*3 + 73
	}
	if e.hasLow {
		e.channels[e.count].end = 7
	}
	e.rematrixCount = 4
	e.usesCoupling = couplingMode != 0 && e.mode >= ModeStereo
	if e.usesCoupling && couplingStart == absent {
		couplingStart = int(couplingStarts[e.mode-ModeStereo][e.rateCode][e.bitRateCode])
		if couplingStart < 0 {
			e.usesCoupling = couplingMode != absent
			couplingStart = 15
		}
	}
	for i := 1; i <= e.count; i++ {
		e.sequence = append(e.sequence, i)
	}
	if !e.usesCoupling {
		return
	}

	// The mantissas of the coupling channel come after the first channel that uses it. In this encoder, all channels with
	// the full bandwidth use coupling in all blocks.
	e.sequence = slices.Insert(e.sequence, 1, coupling)
	end := e.bandwidthCode/4 + 3
	start := min(max(couplingStart, 0), end-1, 15)
	for i := start; i < end; i++ {
		if i > start && usualCouplingBands[i] != 0 {
			e.couplingBands[len(e.couplingBands)-1] += 12
		} else {
			e.couplingBands = append(e.couplingBands, 12)
		}
	}
	e.phases = make([]bool, len(e.couplingBands))
	c := &e.channels[coupling]
	c.start, c.end = start*12+37, end*12+37
	for i := 1; i <= e.full; i++ {
		e.channels[i].end = c.start
	}
	if c.start <= 61 {
		e.rematrixCount--
	}
	if c.start == 37 {
		e.rematrixCount--
	}
}

// firstChannel returns the index of the first channel in a frame: the coupling channel if it is in use.
func (e *encoder) firstChannel() int {
	if e.usesCoupling {
		return coupling
	}
	return coupling + 1
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder]. Each frame gives one packet. At the end, there can be one more packet.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		e.times.Add(frame)
		return e.encodeFrame(frame, emit)
	}
	for !e.times.Empty() {
		if err := e.encodeFrame(nil, emit); err != nil {
			return err
		}
	}
	return nil
}

// encodeFrame makes one packet.
//
// Parameters:
//   - frame: the frame, or nil for silence.
//   - emit: the receiver of the packet.
func (e *encoder) encodeFrame(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if e.options != nil {
		if err := e.metadata.complete(&e.channelFormat, e.isEnhanced, e.options); err != nil {
			return err
		}
	}
	e.selectSize()
	e.analyze(frame)
	e.applyRematrixing()
	e.calculateExponents()

	// The size of all parts except the mantissas does not depend on their contents.
	w := bitio.NewWriter(e.memory)
	e.write(&w, false)
	bits := 8*e.size - w.Len() - 18 // The end of the frame has a flag for more data and the second check with its flag.
	if e.usesFrameCodes {
		bits -= (2*maxBlocks - 5) * e.full // As in FFmpeg, keep the space for separate strategies.
	}
	if err := e.allocate(bits); err != nil {
		return err
	}

	w = bitio.NewWriter(e.memory)
	e.write(&w, true)
	e.memory = w.Bytes()
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(e.size)
	clear(packet.Data[copy(packet.Data, e.memory):])
	e.addChecks(packet.Data)
	e.times.Remove(&packet, e.parameters.FrameSize)
	e.packets++
	return emit(&packet)
}

// selectSize selects the size of the next frame. The size changes if the sample rate is 44100 Hz, and in E-AC-3.
func (e *encoder) selectSize() {
	bitRate, rate := e.parameters.BitRate, int64(e.parameters.SampleRate)
	if rate != 44100 && !e.isEnhanced {
		return
	}
	for e.writtenBits >= bitRate && e.writtenSamples >= rate {
		e.writtenBits -= bitRate
		e.writtenSamples -= rate
	}
	e.size = e.smallSize
	if e.writtenBits*rate < e.writtenSamples*bitRate {
		e.size += 2
	}
	e.writtenBits += int64(e.size * 8)
	e.writtenSamples += int64(e.parameters.FrameSize)
}

// errTooSmall is the error for a frame that has not sufficient space.
var errTooSmall = errors.New("bit allocation failed. Try increasing the bitrate")
