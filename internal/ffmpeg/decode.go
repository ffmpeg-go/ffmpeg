// Decoders of the command
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_dec.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// frameReceiver gets decoded frames.
type frameReceiver interface {
	// live tells if the receiver needs more frames.
	live() bool
	// receive gets a frame, which then belongs to the receiver. The error is errFinished if the receiver needs no
	// more frames.
	receive(frame *avutil.Frame, base avutil.Rational) error
	// end shows that there are no more frames. The time is the end of the last frame.
	end(t instant) error
}

// decoder converts the packets of an input stream to frames with correct times.
type decoder struct {
	stream    *inputStream
	codec     avcodec.Decoder
	receivers []frameReceiver
	findEnds  bool // The first receiver needs the end of each subtitle.

	descriptor *avcodec.DecoderDescriptor
	// These fields are for a decoder that uses a device. The accelerator replaces the usual decoder. It can be nil.
	acceleration acceleration
	accelerator  *avcodec.DecoderDescriptor
	device       *avutil.Device

	// These fields describe the last frame. The time base of audio can represent the times of all sample rates that
	// occurred.
	last       instant
	length     int64
	sampleRate int
	rescaler   avutil.DeltaRescaler
	subtitles  durationLimiter

	frames, errors int
}

// newDecoder makes the decoder for a stream.
//
// Parameters:
//   - s: the stream.
//   - findEnds: refer to [decoder].
func newDecoder(s *inputStream, findEnds bool) (*decoder, error) {
	d := &decoder{stream: s, findEnds: findEnds, last: noInstant, rescaler: avutil.DeltaRescaler{Next: avutil.NoTimestamp}}
	d.subtitles.enabled = s.options.flag("fix_sub_duration", false)
	var err error
	if name, given := s.options.text("c"); given {
		d.descriptor, err = cmdutil.FindDecoder(name)
	} else {
		d.descriptor, err = avcodec.FindDecoder(s.ID)
	}
	if err == nil {
		err = d.selectDevice()
	}
	if err != nil {
		return nil, err
	}
	return d, d.open()
}

// open makes a new decoder without data from earlier packets.
func (d *decoder) open() (err error) {
	d.close()
	parameters := d.stream.Parameters
	parameters.Device = d.device
	if d.accelerator != nil {
		if d.codec, err = avcodec.OpenDecoder(d.accelerator, &parameters, d.stream.TimeBase, d.options(d.accelerator)); err == nil {
			return nil
		}
		d.stopAcceleration(err)
	}
	if d.codec, err = avcodec.OpenDecoder(d.descriptor, &parameters, d.stream.TimeBase, d.options(d.descriptor)); err != nil {
		return fmt.Errorf("decoder %s: %w", d.descriptor.Name, err)
	}
	return nil
}

// options returns the options for a decoder.
func (d *decoder) options(descriptor *avcodec.DecoderDescriptor) *avutil.Options {
	return d.stream.options.forDecoder(&descriptor.Descriptor, d.stream.file.options, d.findEnds)
}

// close releases the resources of the decoder.
func (d *decoder) close() {
	avcodec.Close(d.codec)
	d.codec = nil
}

// live tells if something needs the frames.
func (d *decoder) live() bool { return slices.ContainsFunc(d.receivers, frameReceiver.live) }

// nextTime returns the time of the end of the last frame.
func (d *decoder) nextTime() instant {
	if !d.last.known() {
		return d.last
	}
	return instant{d.last.time + d.length, d.last.base}
}

// receiverError is an error from a receiver of the frames. It stops the conversion, but a damaged packet does not.
type receiverError struct{ error }

// decode sends the frames of a packet to the receivers.
//
// Parameters:
//   - p: the packet, or nil to get the frames that the decoder still has.
func (d *decoder) decode(p *avcodec.Packet) error {
	if p != nil && p.Frame == nil && len(p.Data) == 0 {
		return nil
	}
	if p != nil && d.stream.Type != avcodec.Subtitle && !d.stream.file.in.HasTimes() {
		// These times are only an estimate from the headers. The durations of the frames give better times.
		untimed := *p
		untimed.PTS, untimed.DTS = avutil.NoTimestamp, avutil.NoTimestamp
		p = &untimed
	}
	emit := func(frame *avutil.Frame) error {
		if frame.Surface() == nil && d.stream.options.flag("apply_cropping", true) {
			frame.ApplyCrop(true) // The filters do not need aligned rows.
		}
		frame, err := d.retrieve(frame.Take())
		if err != nil {
			return err
		}
		if err := d.emit(frame); err != nil {
			return receiverError{err}
		}
		return nil
	}
	err := d.codec.Decode(p, emit)
	if d.accelerator != nil && errors.Is(err, avutil.ErrUnsupported) {
		d.stopAcceleration(err)
		if err := d.open(); err != nil {
			return err
		}
		err = d.codec.Decode(p, emit)
	}
	if output, ok := err.(receiverError); ok {
		if output.error == errFinished {
			return nil
		}
		return output.error
	}
	if err != nil {
		d.errors++
		c := d.stream.file.conversion
		c.log.Print(cmdutil.LogError, "Error while decoding a packet: %v", err)
		if c.command.flag("xerror", false) {
			return err
		}
	}
	return nil
}

// hasClock tells if a receiver needs the times of all packets of the file.
func (d *decoder) hasClock() bool {
	return slices.ContainsFunc(d.receivers, func(r frameReceiver) bool { _, ok := r.(clock); return ok })
}

// tick sends the time of a packet to the receivers that need it.
//
// Parameters:
//   - t: the time.
func (d *decoder) tick(t instant) error {
	for _, receiver := range d.receivers {
		if c, ok := receiver.(clock); ok && c.live() {
			if err := c.tick(t); err != nil {
				return err
			}
		}
	}
	return nil
}

// emit gives a frame to the receivers.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
func (d *decoder) emit(frame *avutil.Frame) error {
	var base avutil.Rational
	d.frames++
	switch d.stream.Type {
	case avcodec.Audio:
		base = d.setAudioTime(frame)
	case avcodec.Subtitle:
		base = avutil.Microseconds
		p := d.codec.Parameters()
		frame.Width, frame.Height = p.Width, p.Height
		if frame = d.subtitles.next(frame); frame == nil {
			return nil
		}
	default:
		base = d.setVideoTime(frame)
	}
	live := slices.DeleteFunc(slices.Clone(d.receivers), func(r frameReceiver) bool { return !r.live() })
	if len(live) == 0 {
		frame.Release()
		return errFinished
	}
	for i, receiver := range live {
		own := frame
		if i < len(live)-1 {
			own = frame.Share()
		}
		if err := receiver.receive(own, base); err != nil && err != errFinished {
			if i < len(live)-1 {
				frame.Release()
			}
			return err
		}
	}
	return nil
}

// setAudioTime sets the time and the duration of an audio frame.
//
// Parameters:
//   - frame: the frame.
//
// The result is the time base, which is one sample.
func (d *decoder) setAudioTime(frame *avutil.Frame) avutil.Rational {
	from := d.stream.TimeBase
	d.updateSampleRate(frame.SampleRate, from)
	base := d.last.base
	next := int64(0)
	if d.last.known() {
		next = d.last.time + d.length
	}
	if frame.PTS == avutil.NoTimestamp {
		frame.PTS, from = next, base
	} else if d.last.known() && frame.PTS > avutil.Rescale(next, int64(base.Num)*int64(from.Den), int64(base.Den)*int64(from.Num), avutil.RoundUp) {
		// There is a gap, thus the calculation starts again.
		d.rescaler.Next = avutil.NoTimestamp
	}
	unit := avutil.Rational{Num: 1, Den: frame.SampleRate}
	d.last.time = d.rescaler.Rescale(frame.PTS, from, int64(frame.Samples), base, base)
	d.length = avutil.RescaleTime(int64(frame.Samples), unit, base)
	frame.PTS, frame.Duration = avutil.RescaleTime(d.last.time, base, unit), int64(frame.Samples)
	return unit
}

// updateSampleRate selects a time base that can represent the times of all sample rates that occurred.
//
// Parameters:
//   - rate: the sample rate of the next frame.
//   - packets: the time base of the packets.
func (d *decoder) updateSampleRate(rate int, packets avutil.Rational) {
	if rate == d.sampleRate {
		return
	}
	d.sampleRate = rate
	old := d.last.base
	common, exact := avutil.Reduce(int64(old.Den), int64(rate), 1<<31-1)
	base := avutil.Rational{Num: 1, Den: 28224000} // This represents all usual sample rates.
	if exact && int64(common.Num)*int64(rate) < 1<<31-1 {
		base.Den = common.Num * rate
	}
	if packets.Num == 1 && packets.Den > base.Den && packets.Den%base.Den == 0 {
		base = packets
	}
	d.length = avutil.RescaleTime(d.length, old, base)
	d.last = instant{d.last.in(base), base}
}

// setVideoTime sets the time and the duration of an image.
//
// Parameters:
//   - frame: the frame.
//
// The result is the time base.
func (d *decoder) setVideoTime(frame *avutil.Frame) avutil.Rational {
	s := d.stream
	base := s.TimeBase
	if s.rate.Num > 0 {
		frame.PTS, frame.Duration, base = avutil.NoTimestamp, 1, s.rate.Inverse()
	}
	if frame.PTS == avutil.NoTimestamp {
		frame.PTS = 0
		if d.last.known() {
			frame.PTS = d.last.time + d.length
		}
	}
	d.length = d.estimateDuration(frame, base)
	d.last = instant{frame.PTS, base}
	if s.Aspect.Num != 0 {
		frame.SampleAspect = s.Aspect
	}
	return base
}

// estimateDuration returns the best value for the duration of an image.
//
// Parameters:
//   - frame: the frame with its time.
//   - base: the time base of the frame.
func (d *decoder) estimateDuration(frame *avutil.Frame, base avutil.Rational) int64 {
	s := d.stream
	difference := int64(-1)
	if d.last.known() {
		difference = frame.PTS - d.last.time
	}
	// A duration of one unit is usually not from the file, thus it is not correct if the frames are far apart.
	doubtful := frame.Duration == 1 && difference > 2
	hasTimes := s.file.in.HasTimes()
	if s.rate.Num > 0 || frame.Duration > 0 && hasTimes && !doubtful {
		return frame.Duration
	}
	codecDuration := int64(0)
	if rate := s.FrameRate; rate.Num > 0 && rate.Den > 0 {
		codecDuration = avutil.RescaleTime(int64(frame.ExtraFields+2), rate.Mul(avutil.Rational{Num: 2, Den: 1}).Inverse(), base)
	}
	if codecDuration > 0 && !hasTimes {
		return codecDuration
	}
	if difference > 0 {
		return difference
	}
	if frame.Duration > 0 {
		return frame.Duration
	}
	if codecDuration > 0 {
		return codecDuration
	}
	if rate := s.AverageRate; rate.Num > 0 && rate.Den > 0 {
		if duration := avutil.RescaleTime(1, rate.Inverse(), base); duration > 0 {
			return duration
		}
	}
	return max(d.length, 1)
}

// reset gets the last frames from the decoder and prepares it for a new start of the stream.
func (d *decoder) reset() error {
	if err := d.decode(nil); err != nil {
		return err
	}
	return d.open()
}

// finish gets the last frames from the decoder and tells the receivers that there are no more frames.
func (d *decoder) finish() error {
	if !d.live() {
		return nil
	}
	if err := d.decode(nil); err != nil {
		return err
	}
	for _, receiver := range d.receivers {
		if receiver.live() {
			if err := receiver.end(d.nextTime()); err != nil && err != errFinished {
				return err
			}
		}
	}
	return nil
}

// errorRate returns the part of the packets that the decoder could not decode.
func (d *decoder) errorRate() float64 {
	if d.errors == 0 {
		return 0
	}
	return float64(d.errors) / float64(d.errors+d.frames)
}
