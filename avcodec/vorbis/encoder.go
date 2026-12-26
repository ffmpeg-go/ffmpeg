// Native Vorbis encoder
// Copyright (c) 2006 Oded Shimon <ods15@ods15.dyndns.org>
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

// Ported to Go from libavcodec/vorbisenc.c in FFmpeg 9.1.

package vorbis

import (
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "vorbis", LongName: longName, ID: avcodec.Vorbis, Type: avcodec.Audio, Experimental: true,
			Options: []string{"q", "strict"},
		},
		SampleFormats: []avutil.SampleFormat{avutil.SampleFloatPlanar},
		New:           newEncoder,
	})
}

const (
	encoderChannels = 2
	frameSize       = 1024 // The number of samples in a frame. All blocks are long and have two times this size.
	frameBits       = 10   // The logarithm of frameSize.
	maxPacketBits   = 8 * 8192
	heightLimit     = 128 // The number of heights that a point of the floor can have.
	multiplier      = 2   // The multiplier for the heights.
	qualityUnit     = 118 // The number of steps between two values of the option q.
)

// encoder converts frames to packets.
type encoder struct {
	parameters avcodec.Parameters
	times      avcodec.FrameTimes
	quality    float32
	codebooks  []*encoderCodebook
	floor      *curve
	weights    []float64 // The factor for the height of each point. The highest frequencies have the largest one.
	limits     [len(residueBooks)][encoderChannels]float32
	window     []float32
	transform  *tx.Transform[float32]

	channels [encoderChannels]encoderChannel
	residue  [encoderChannels * frameSize]float32 // The values of the channels in turn.
	memory   []byte
}

// encoderChannel is the memory for one channel.
type encoderChannel struct {
	saved    [frameSize]float32     // The samples of the last frame.
	samples  [2 * frameSize]float32 // The block.
	spectrum [frameSize]float32
	floor    [frameSize]float32
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	if frames.Layout.Channels != encoderChannels {
		return nil, fmt.Errorf("the Vorbis encoder needs %d channels: %w", encoderChannels, avutil.ErrUnsupported)
	}
	e := &encoder{parameters: *frames, times: avcodec.NewFrameTimes(frameSize), window: newWindow(2 * frameSize), quality: 8}
	if q := options.Float("q", -1, -math.MaxFloat32, math.MaxFloat32); q >= 0 {
		e.quality = float32(int(qualityUnit*q)) / qualityUnit // As in FFmpeg, the quality is a multiple of 1/118.
	}
	e.quality *= e.quality
	for i := range codebookTables {
		b, err := newEncoderCodebook(&codebookTables[i])
		if err != nil {
			return nil, err
		}
		e.codebooks = append(e.codebooks, b)
	}
	e.setLimits()
	var err error
	if e.floor, err = newCurve(floorPositions); err != nil {
		return nil, err
	}
	for _, index := range e.floor.order {
		position := float32(floorPositions[index])
		e.weights = append(e.weights, math.Pow(1.25, float64(float32(position*0.005))))
	}
	if e.transform, err = tx.New[float32](tx.MDCT, frameSize, false, 1, 0); err != nil {
		return nil, err
	}

	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = avcodec.Vorbis, 0, 0, frameSize, frameSize
	p.Extradata = xiph.Join([3][]byte{e.identification(), e.comment(), e.setup()})
	return e, nil
}

// setLimits calculates the largest values that each class of residues can have. The first codebook of a class gives them.
func (e *encoder) setLimits() {
	for i, books := range residueBooks {
		for _, number := range books {
			if number == 0 {
				continue
			}
			b := e.codebooks[number]
			for channel := range e.limits[i] {
				for _, v := range b.columns[channel*b.stride:][:len(b.numbers)] {
					e.limits[i][channel] = max(e.limits[i][channel], float32(math.Abs(float64(v))))
				}
			}
			break
		}
		for channel := range e.limits[i] {
			e.limits[i][channel] = float32(float64(e.limits[i][channel]) + 0.8)
		}
	}
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder].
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

// encodeFrame makes one packet from the last frame and the present one.
//
// Parameters:
//   - frame: the frame, or nil after the last frame.
//   - emit: the receiver of the packet.
func (e *encoder) encodeFrame(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	for i := range e.channels {
		var input []float32
		if frame != nil {
			input = avutil.View[float32](frame.Data[i])[:frame.Samples]
		}
		e.channels[i].addSamples(input)
		e.channels[i].analyze(e.window, e.transform)
	}

	w := bitio.NewLittleWriter(e.memory)
	w.Bits(1, 0) // An audio packet.
	w.Bits(1, 1) // The mode for long blocks.
	w.Bits(2, 3) // The blocks before and after this one are also long.
	for i := range e.channels {
		e.encodeFloor(&w, &e.channels[i])
	}
	e.couple()
	e.encodeResidue(&w)
	if w.Len() > maxPacketBits {
		return fmt.Errorf("a Vorbis packet is too large: %w", avutil.ErrUnsupported)
	}
	e.memory = w.Bytes()

	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(len(e.memory))
	copy(packet.Data, e.memory)
	e.times.Remove(&packet, frameSize)
	return emit(&packet)
}

// addSamples moves the samples of the last frame to the start of the block and adds a frame.
//
// Parameters:
//   - input: the samples. If it is empty, the second half of the block keeps its last contents, as in FFmpeg. They are very
//     quiet, because analyze changed them.
func (c *encoderChannel) addSamples(input []float32) {
	copy(c.samples[:], c.saved[:])
	copy(c.samples[frameSize:], input)
	copy(c.saved[:], input)
}

// analyze calculates the spectrum. It changes the samples of the block.
//
// Parameters:
//   - window: the first half of the window.
//   - transform: the transform.
func (c *encoderChannel) analyze(window []float32, transform *tx.Transform[float32]) {
	samples := c.samples[:]
	audiodsp.Window.Best(samples, samples[:frameSize], samples[frameSize:], window)
	audiodsp.Scale.Best(samples, samples, 2.0/frameSize)
	transform.Real(c.spectrum[:], samples, 1)
}

// fitFloor selects the heights of the points of the floor.
//
// Parameters:
//   - heights: the function fills it.
//   - spectrum: the spectrum of the channel.
func (e *encoder) fitFloor(heights []uint16, spectrum []float32) {
	order := e.floor.order
	last := len(order) - 1
	averages := make([]float32, len(order))
	total := float32(0)
	for i := range order {
		// Use all coefficients between the point before this one and the point after it.
		first, end := e.floor.points[order[max(i-1, 0)]].x, e.floor.points[order[min(i+1, last)]].x
		sum := float32(0)
		for _, v := range spectrum[first:end] {
			sum += float32(math.Abs(float64(v)))
		}
		averages[i] = sum / float32(end-first)
		total += averages[i]
	}
	total = total / float32(len(order)) / e.quality
	for i, index := range order {
		level := float32(math.Sqrt(float64(total*averages[i])) * e.weights[i])
		height := sort.Search(heightLimit-1, func(j int) bool { return decibels[j*multiplier] > level })
		heights[index] = uint16(height)
	}
}

// encodeFloor writes the floor of a channel, and divides the spectrum by it.
//
// Parameters:
//   - w: the writer for the packet.
//   - c: the channel.
func (e *encoder) encodeFloor(w *bitio.LittleWriter, c *encoderChannel) {
	var heights [maxPoints]uint16
	var numbers [maxPoints]int
	var used [maxPoints]bool
	count := len(floorPositions)
	e.fitFloor(heights[:count], c.spectrum[:])
	w.Bits(1, 1) // The channel is not silent.
	for i := range 2 {
		w.Bits(widthOf(heightLimit-1), uint32(heights[i]))
		used[i] = true
	}
	for i := 2; i < count; i++ {
		if difference := int(heights[i]) - e.floor.predict(i, heights[:]); difference != 0 {
			numbers[i] = differenceNumber(int(heights[i])-difference, difference)
			used[i], used[e.floor.points[i].low], used[e.floor.points[i].high] = true, true, true
		}
	}

	rest := numbers[2:]
	for _, number := range floorPartitions {
		class := &floorClasses[number]
		e.encodeGroup(w, class, rest[:class.points])
		rest = rest[class.points:]
	}
	e.floor.render(c.floor[:], heights[:], used[:], multiplier)
	for i, v := range c.floor {
		c.spectrum[i] /= v
	}
}

// encodeGroup writes the numbers of a group of points.
//
// Parameters:
//   - w: the writer for the packet.
//   - class: the class of the group.
//   - numbers: the numbers. Zero shows that a point has the predicted height.
func (e *encoder) encodeGroup(w *bitio.LittleWriter, class *floorClass, numbers []int) {
	selected := make([]int, len(numbers))
	if class.bits > 0 {
		code := 0
		for i, v := range numbers {
			// Use the first codebook that contains the number.
			selected[i] = slices.IndexFunc(class.books, func(book int) bool {
				return v == 0 || book >= 0 && v < e.codebooks[book].entries
			})
			code |= selected[i] << (i * class.bits)
		}
		e.codebooks[class.selector].write(w, code)
	}
	for i, v := range numbers {
		if book := class.books[selected[i]]; book >= 0 {
			e.codebooks[book].write(w, v)
		}
	}
}

// differenceNumber converts the difference between a height and its prediction to a positive number. It is the opposite of
// the function move of the decoder.
//
// Parameters:
//   - predicted: the predicted height.
//   - difference: the difference. It is not zero.
func differenceNumber(predicted, difference int) int {
	above, below := heightLimit-predicted, predicted
	room := min(above, below)
	switch {
	case difference > room:
		return difference + below
	case difference > 0:
		return 2 * difference
	case -difference > room:
		return -difference + above - 1
	}
	return -2*difference - 1
}

// couple converts the spectra of the two channels to magnitudes and angles, and puts them in one vector.
func (e *encoder) couple() {
	left, right := &e.channels[0].spectrum, &e.channels[1].spectrum
	for i, first := range left {
		second := right[i]
		magnitude, angle := first, second-first
		if first > 0 {
			angle = -angle
		}
		if angle < 0 {
			magnitude = second
		}
		e.residue[2*i], e.residue[2*i+1] = magnitude, angle
	}
}

// encodeResidue writes the vector with the magnitudes and the angles.
//
// Parameters:
//   - w: the writer for the packet.
func (e *encoder) encodeResidue(w *bitio.LittleWriter) {
	var classes [residueSize / partitionSize]int
	for i := range classes {
		var largest [encoderChannels]float32
		for j, v := range e.residue[i*partitionSize:][:partitionSize] {
			largest[j%encoderChannels] = max(largest[j%encoderChannels], float32(math.Abs(float64(v))))
		}
		class := 0
		for class < len(e.limits)-1 && !(largest[0] < e.limits[class][0] && largest[1] < e.limits[class][1]) {
			class++
		}
		classes[i] = class
	}
	for pass := range passes {
		for i, class := range classes {
			if pass == 0 && i%2 == 0 {
				// One code contains the classes of two partitions.
				e.codebooks[classBook].write(w, class*len(residueBooks)+classes[i+1])
			}
			number := residueBooks[class][pass]
			if number == 0 {
				continue
			}
			book := e.codebooks[number]
			for rest := e.residue[i*partitionSize:][:partitionSize]; len(rest) > 0; rest = rest[book.dimensions:] {
				book.writeNearest(w, rest[:book.dimensions])
			}
		}
	}
}
