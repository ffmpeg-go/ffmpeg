// AC-3 decoder
// Copyright (c) 2006 Kartikey Mahendra BHATT (bhattkm at gmail dot com)
// Copyright (c) 2007-2008 Bartlomiej Wolowiec <bartek.wolowiec@gmail.com>
// Copyright (c) 2007 Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/ac3dec.c, libavcodec/ac3dec_float.c, libavcodec/ac3dec_fixed.c and libavcodec/ac3dec.h in
// FFmpeg 9.1.

package ac3

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

func init() {
	d := avcodec.Descriptor{Type: avcodec.Audio, Options: []string{"cons_noisegen", "drc_scale", "heavy_compr", "downmix"}}
	register := func(name, longName string, id avcodec.ID, newDecoder func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error)) {
		d := d
		d.Name, d.LongName, d.ID = name, longName, id
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, ChannelsFromData: true, New: newDecoder})
	}
	register("ac3_fixed", "ATSC A/52A (AC-3)", avcodec.AC3, newDecoder[int32, int16])
	d.Options = append(d.Options, "target_level")
	register("ac3", "ATSC A/52A (AC-3)", avcodec.AC3, newDecoder[float32, float32])
	register("eac3", "ATSC A/52B (AC-3, E-AC-3)", avcodec.EAC3, newDecoder[float32, float32])
}

// coefficient is the type of the numbers in a decoder: float32, or int32 for the fixed-point decoder.
type coefficient interface{ float32 | int32 }

// sample is the type of the output samples: float32, or int16 for the fixed-point decoder.
type sample interface{ float32 | int16 }

// isFixed tells if T is an integer. The compiler calculates the result.
func isFixed[T coefficient]() bool { return T(1)/2 == 0 }

// profileObjects is the profile of a stream with Dolby Atmos objects.
const profileObjects = 30

// decoder converts packets to frames.
type decoder[T coefficient, O sample] struct {
	parameters avcodec.Parameters
	frame      avutil.Frame
	swapped    []byte // The data of a packet whose bytes were in the opposite order.

	// These fields contain the options.
	repeatNoise bool
	heavyRange  bool
	rangeScale  float32
	targetLevel int // In dB, or zero to keep the level.
	downmix     int // The largest number of channels in the output: 1, 2, or zero to keep all channels.

	short, long *tx.Transform[T] // The transforms for 128 and 256 coefficients.
	window      [blockSize]T
	matrix      [2][maxChannels]O // The levels of the channels for a mix to mono or stereo.
	state[T, O]
}

// state is the part of a decoder that a flush clears.
type state[T coefficient, O sample] struct {
	bits    bitio.Reader
	noise   lfg.Generator
	header  Header
	isValid bool // The decoder found a correct header.

	// size is the size of the frames for the present output frame. It is zero if there was no correct header.
	size                  int
	extraBitRate          int64 // The bit rate of the independent frame, for a dependent frame.
	outputMode, firstMode Mode  // The arrangement of the output, and that of the independent frame.
	outputLow, firstLow   bool  // The output and the independent frame have a low-frequency channel.
	outputChannels        int
	isMixed               bool // The overlap contains the mixed channels.

	programs [2]program[T]
	syntax
	channels [maxChannels]channel[T]
	overlap  [maxOutputChannels][blockSize]T // The end of the last block of each channel.
	scratch  [blockSize]T
	sums     [2][blockSize]float32 // Memory to mix the channels.

	// targets contains the output of the next block for each channel of the stream. last contains the output of the last
	// block for each output channel.
	targets, last [maxChannels][]O
	lastBlock     [maxOutputChannels][blockSize]O // It replaces the first block if a frame is damaged.
	samples       [maxOutputChannels][maxBlocks * blockSize]O

	overlapBits [2]int // The number of extra bits in the overlap for the independent and the dependent frame.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the private options.
func newDecoder[T coefficient, O sample](stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder[T, O]{
		parameters:  *stream,
		repeatNoise: options.Bool("cons_noisegen", false),
		heavyRange:  options.Bool("heavy_compr", false),
		rangeScale:  float32(options.Float("drc_scale", 1, 0, 6)), // As in FFmpeg, the fixed-point decoder ignores it.
	}
	d.parameters.SampleFormat = avutil.SampleS16Planar
	if !isFixed[T]() {
		d.parameters.SampleFormat = avutil.SampleFloatPlanar
		d.targetLevel = options.Int("target_level", 0, -31, 0)
	}
	switch avutil.Option(options, "downmix", avutil.ChannelLayout{}, avutil.ParseLayout) {
	case avutil.Mono:
		d.downmix = 1
	case avutil.Stereo:
		d.downmix = 2
	}
	d.mixLayout()

	var err error
	if d.short, err = tx.New[T](tx.MDCT, blockSize/2, true, 1, 0); err != nil {
		return nil, err
	}
	if d.long, err = tx.New[T](tx.MDCT, blockSize, true, 1, 0); err != nil {
		return nil, err
	}
	audiodsp.KBDWindow(d.window[:], 5)
	d.Flush()
	return d, nil
}

// mixLayout changes the layout of the output if the user wants fewer channels.
func (d *decoder[T, O]) mixLayout() {
	if p := &d.parameters; d.downmix != 0 && p.Layout.Channels > d.downmix {
		p.Layout = avutil.Stereo
		if d.downmix == 1 {
			p.Layout = avutil.Mono
		}
	}
}

// Parameters returns the format of the frames.
func (d *decoder[T, O]) Parameters() *avcodec.Parameters { return &d.parameters }

// Exported implements [avcodec.Exporter]. The fixed-point decoder has no values.
func (d *decoder[T, O]) Exported() []avcodec.ExportedValue {
	if isFixed[T]() {
		return nil
	}
	var info avutil.DownmixInfo
	if d.isValid {
		info = d.header.Mix.info()
	}
	values := []avcodec.ExportedValue{{Name: "dmix_mode", Value: strconv.Itoa(int(info.Preferred))}}
	for _, level := range []struct {
		name  string
		value float64
	}{
		{"ltrt_cmixlev", info.CenterLtRt}, {"ltrt_surmixlev", info.SurroundLtRt}, {"loro_cmixlev", info.Center}, {"loro_surmixlev", info.Surround},
	} {
		values = append(values, avcodec.ExportedValue{Name: level.name, Value: strconv.FormatFloat(level.value, 'f', 6, 64)})
	}
	return values
}

// Flush implements [avcodec.Flusher].
func (d *decoder[T, O]) Flush() {
	d.state = state[T, O]{}
	d.noise, d.isMixed = lfg.New(0), true
}

// Decode makes a frame from each frame in a packet. The frames after the first one have no time.
func (d *decoder[T, O]) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	f := &d.frame
	pts := packet.PTS
	for data := packet.Data; len(data) > 0; {
		used, err := d.decodeFrame(data)
		if err != nil && !errors.Is(err, errSkip) {
			return err
		}
		if err == nil {
			f.PTS, f.Duration, f.Key = pts, packet.Duration, true
			err := emit(f)
			f.Release()
			if err != nil {
				return err
			}
		}
		if used <= 0 {
			break
		}
		data, pts = data[min(used, len(data)):], avutil.NoTimestamp
	}
	return nil
}

// errSkip tells that some data gives no frame, but that it is not an error.
var errSkip = errors.New("the decoder ignores the frame")

// decodeFrame makes one output frame from an independent frame, and from the dependent frame if there is one.
//
// Parameters:
//   - data: the data.
//
// The result is the number of bytes that the function used.
func (d *decoder[T, O]) decodeFrame(data []byte) (int, error) {
	size := len(data)
	start := findSync(data)
	if start < 0 {
		return 0, errSync
	}
	if start > 10 {
		return start, errSkip
	}
	data = data[start:]
	if data[0] == swappedWord[0] {
		d.swapped = SwapBytes(d.swapped, data)
		data = d.swapped
	}
	if d.repeatNoise {
		d.noise = lfg.FromData(data)
	}

	d.size = 0
	hasIndependent, skip := false, 0
	var err error
	for {
		if err = d.readFrameHeader(data); err != nil && !d.canConceal(err) {
			return 0, err
		}
		if d.header.FrameType == Dependent && !hasIndependent {
			return min(size, d.header.FrameSize), errSkip
		}
		if formatErr := d.setOutputFormat(err == nil); formatErr != nil {
			return 0, formatErr
		}
		err = d.decodeBlocks(err)

		rest := len(data) - d.header.FrameSize
		if rest <= 0 {
			break
		}
		if rest <= 16 {
			skip = rest
			break
		}
		next, headerErr := ParseHeader(data[d.header.FrameSize:])
		if headerErr != nil {
			return 0, headerErr
		}
		if next.FrameType != Dependent || next.Blocks != d.header.Blocks || next.SampleRate != d.header.SampleRate {
			break
		}
		data = data[d.header.FrameSize:]
		d.firstMode, d.firstLow, d.extraBitRate = d.outputMode, d.outputLow, d.header.BitRate
		hasIndependent = true
	}

	if err == nil {
		p := &d.parameters
		p.SampleRate, p.BitRate, p.Profile = d.header.SampleRate, d.header.BitRate+d.extraBitRate, avcodec.Grade{}
		if d.header.HasObjects {
			p.Profile = avcodec.KnownGrade(profileObjects)
		}
	}
	if err := d.writeFrame(); err != nil {
		return 0, err
	}
	if d.size == 0 {
		d.size = d.header.FrameSize
	}
	return min(size, d.size+skip), nil
}

// canConceal tells if the decoder can use the last block to hide an error in a header.
//
// Parameters:
//   - err: the error.
func (d *decoder[T, O]) canConceal(err error) bool {
	return !errors.Is(err, errSync) && !errors.Is(err, errChannelMap) && !errors.Is(err, avutil.ErrUnsupported)
}

// readFrameHeader reads the header of a frame.
//
// Parameters:
//   - data: the frame, and the data after it.
//
// If the header is not correct, the decoder keeps the values of the last frame.
func (d *decoder[T, O]) readFrameHeader(data []byte) error {
	d.bits = bitio.NewReader(data)
	h, err := readHeader(&d.bits)
	if err != nil {
		return err
	}
	if !h.IsEnhanced() {
		// FFmpeg ignores the information of the version 6 about a mix.
		h.Mix = MixLevels{Center: h.Mix.Center, Surround: h.Mix.Surround, CenterLtRt: 4, SurroundLtRt: 4}
		h.SurroundEX, h.Headphone = 0, 0
	}
	d.header, d.isValid = h, true
	d.size += h.FrameSize
	d.allocation.rateCode, d.allocation.rateShift = h.SampleRateCode, h.SampleRateShift
	if h.HasLowFrequency {
		low := &d.channels[d.lowChannel()]
		low.start, low.end, low.exponentGroups, low.isCoupled = 0, 7, 2, false
	}
	if h.IsEnhanced() && h.SampleRateCode == 3 {
		return fmt.Errorf("a reduced sampling rate is not supported: %w", avutil.ErrUnsupported)
	}
	for i := range h.programs() {
		d.programs[i].set(&h.Programs[i], d.targetLevel, h.IsEnhanced())
	}
	if h.IsEnhanced() {
		err = d.readEnhancedFrame()
	} else {
		d.setPlainSyntax()
	}
	if err == nil && h.FrameSize > len(data) {
		err = errFrameSize
	}
	return err
}

// lowChannel returns the index of the low-frequency channel.
func (d *decoder[T, O]) lowChannel() int { return int(fullChannels[d.header.Mode]) + 1 }

// mixes tells if the output has fewer channels with the full bandwidth than the stream.
func (d *decoder[T, O]) mixes() bool {
	return d.header.Channels != d.outputChannels && !(d.outputLow && int(fullChannels[d.header.Mode]) == d.outputChannels)
}

// setOutputFormat calculates the format of the output for one frame of the stream.
//
// Parameters:
//   - isCorrect: true if the header of the frame has no error.
func (d *decoder[T, O]) setOutputFormat(isCorrect bool) error {
	h, p := &d.header, &d.parameters
	if !d.isValid {
		return fmt.Errorf("unable to determine channel mode: %w", avutil.ErrInvalidData)
	}
	if isCorrect || d.outputChannels != h.Channels {
		d.outputChannels, d.outputMode, d.outputLow = h.Channels, h.Mode, h.HasLowFrequency
		if d.downmix != 0 && h.Channels > d.downmix {
			d.outputChannels, d.outputMode, d.outputLow = d.downmix, Mode(d.downmix), false
		}
		if d.mixes() {
			d.setMatrix()
		}
	}
	p.Layout = avutil.LayoutFromMask(outputMask(d.outputMode, d.outputLow))
	p.Service = h.AudioService()
	return nil
}

// outputMask returns the channels of an arrangement.
//
// Parameters:
//   - mode: the channels with the full bandwidth.
//   - hasLow: true if there is a low-frequency channel.
func outputMask(mode Mode, hasLow bool) uint64 {
	mask := modeMasks[mode]
	if hasLow {
		mask |= lowFrequency
	}
	return mask
}

// outputOrder converts the index of an output channel to the index of the channel in the stream, which starts at 0 here.
// The indexes are the mode and the low-frequency channel.
var outputOrder = [8][2][6]uint8{
	ModeDualMono: {{0, 1}, {0, 1, 2}},
	ModeMono:     {{0}, {0, 1}},
	ModeStereo:   {{0, 1}, {0, 1, 2}},
	Mode3F:       {{0, 2, 1}, {0, 2, 1, 3}},
	Mode2F1R:     {{0, 1, 2}, {0, 1, 3, 2}},
	Mode3F1R:     {{0, 2, 1, 3}, {0, 2, 1, 4, 3}},
	Mode2F2R:     {{0, 1, 2, 3}, {0, 1, 4, 2, 3}},
	Mode3F2R:     {{0, 2, 1, 3, 4}, {0, 2, 1, 5, 3, 4}},
}

// order returns the order of the output channels for the present frame. Refer to outputOrder.
func (d *decoder[T, O]) order() *[6]uint8 {
	if d.header.HasLowFrequency {
		return &outputOrder[d.outputMode][1]
	}
	return &outputOrder[d.outputMode][0]
}

// firstBuffer returns the index of the first output buffer for the present frame. A dependent frame has its own buffers.
func (d *decoder[T, O]) firstBuffer() int {
	if d.header.FrameType == Dependent {
		return maxChannels
	}
	return 0
}

// decodeBlocks decodes all blocks of a frame. After an error, it repeats the last correct block.
//
// Parameters:
//   - err: the error in the header, or nil.
func (d *decoder[T, O]) decodeBlocks(err error) error {
	order, base := d.order(), d.firstBuffer()
	if err == nil && isFixed[T]() {
		// The overlap from the last frame has a different scale if the stream changes between AC-3 and E-AC-3.
		if used := &d.overlapBits[base/maxChannels]; *used != d.extraBits() {
			clear(d.overlap[base:][:maxChannels])
			*used = d.extraBits()
		}
	}
	for i := range d.targets {
		d.targets[i], d.last[i] = d.lastBlock[base+i][:], d.lastBlock[base+i][:]
	}
	for i := range d.outputChannels {
		d.targets[order[i]] = d.samples[base+i][:]
	}
	for block := range d.header.Blocks {
		if err == nil {
			err = d.decodeBlock(block, base)
		}
		if err != nil {
			for i := range d.outputChannels {
				copy(d.samples[base+i][block*blockSize:], d.last[i])
			}
		}
		for i := range d.outputChannels {
			d.last[i] = d.targets[order[i]][:blockSize]
		}
		// In a damaged stream, the channels of the header and of the output can be different. Then the list has too many zeros.
		for i := range d.outputChannels {
			if target := &d.targets[order[i]]; i == 0 || order[i] != 0 {
				*target = (*target)[blockSize:]
			}
		}
	}
	for i := range d.outputChannels {
		copy(d.lastBlock[base+i][:], d.last[i])
	}
	return err
}

// writeFrame puts the samples into the output frame.
func (d *decoder[T, O]) writeFrame() error {
	p, f := &d.parameters, &d.frame
	if p.SampleRate == 0 {
		return fmt.Errorf("could not determine the sample rate: %w", avutil.ErrInvalidData)
	}
	var sources [maxOutputChannels]int
	for i := range sources {
		sources[i] = i
	}
	if d.header.FrameType == Dependent {
		mask := outputMask(d.firstMode, d.firstLow) | mapChannels(d.header.ChannelMap)
		if bits.OnesCount64(mask) > maxOutputChannels {
			return fmt.Errorf("too many channels: %w", avutil.ErrInvalidData)
		}
		d.addDependent(&sources, mask)
		p.Layout = avutil.LayoutFromMask(mask)
		d.mixLayout()
	}
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = p.SampleFormat, p.SampleRate, p.Layout, d.header.Blocks*blockSize
	f.AllocateAudio()
	for i := range f.Layout.Channels {
		copy(avutil.View[O](f.Data[i])[:f.Samples], d.samples[sources[i]][:])
	}
	f.SideData = d.sideData()
	return nil
}

// sideData returns the information about the channels of the present frame.
func (d *decoder[T, O]) sideData() (list avutil.FrameDataList) {
	h := &d.header
	encoding := avutil.MatrixEncodingNone
	switch {
	case h.Mode != d.outputMode: // The output is a mix.
	case h.Mode == ModeStereo && h.Surround == 2:
		encoding = avutil.MatrixEncodingDolby
	case h.Mode == ModeStereo && h.Headphone == 2:
		encoding = avutil.MatrixEncodingDolbyHeadphone
	case h.Mode >= Mode2F2R && h.SurroundEX == 2:
		encoding = avutil.MatrixEncodingDolbyEX
	case h.Mode >= Mode2F2R && h.SurroundEX == 3:
		encoding = avutil.MatrixEncodingDPLIIz
	}
	if encoding != avutil.MatrixEncodingNone {
		list = append(list, encoding)
	}
	if min(h.Mode, d.outputMode) > ModeStereo {
		list = append(list, h.Mix.info())
	}
	return list
}

// addDependent replaces and adds the channels of a dependent frame.
//
// Parameters:
//   - sources: the index of the buffer for each output channel. The function changes it.
//   - mask: the output channels.
func (d *decoder[T, O]) addDependent(sources *[maxOutputChannels]int, mask uint64) {
	order := d.order()
	count := bits.OnesCount64(outputMask(d.outputMode, d.header.HasLowFrequency))
	next := 0
	for i, location := range mapLocations {
		if d.header.ChannelMap&(1<<(15-i)) == 0 {
			continue
		}
		for ; location != 0 && next < count; location &= location - 1 {
			lower := location&-location - 1
			sources[bits.OnesCount64(mask&lower)] = maxChannels + int(order[next])
			next++
		}
	}
}
