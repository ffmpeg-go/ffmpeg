// Audio Frame Queue
// Copyright (c) 2012 Justin Ruggles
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

// Ported to Go from libavcodec/audio_frame_queue.c, libavcodec/decode.c and libavcodec/encode.c in FFmpeg 9.1.

package avcodec

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// SampleQueue changes the number of samples in audio frames. The zero value is an empty queue.
type SampleQueue struct {
	frames  []*avutil.Frame
	bases   []avutil.Rational
	samples int
}

// Push adds a frame, which then belongs to the queue.
//
// Parameters:
//   - frame: the frame.
//   - base: the time base of the frame.
func (q *SampleQueue) Push(frame *avutil.Frame, base avutil.Rational) {
	q.frames, q.bases = append(q.frames, frame), append(q.bases, base)
	q.samples += frame.Samples
}

// Samples returns the number of samples of each channel in the queue.
func (q *SampleQueue) Samples() int { return q.samples }

// First returns the first frame and its time base. The queue must not be empty.
func (q *SampleQueue) First() (*avutil.Frame, avutil.Rational) { return q.frames[0], q.bases[0] }

// Pop removes samples and returns a frame that contains them. The frame has the properties of the first frame in the
// queue, and it belongs to the caller.
//
// Parameters:
//   - count: the number of samples. The queue must have this number.
func (q *SampleQueue) Pop(count int) *avutil.Frame {
	first, base := q.First()
	if first.Samples > count {
		part := first.Share()
		part.Trim(0, count, base)
		first.Trim(count, first.Samples-count, base)
		q.samples -= count
		return part
	}
	if first.Samples == count {
		q.drop()
		return first
	}
	joined := &avutil.Frame{SampleFormat: first.SampleFormat, SampleRate: first.SampleRate, Layout: first.Layout, Samples: count}
	joined.AllocateAudio()
	joined.CopyProperties(first)
	joined.RawBits = first.RawBits
	joined.Duration = avutil.RescaleTime(int64(count), avutil.Rational{Num: 1, Den: first.SampleRate}, base)
	for done := 0; done < count; {
		f, base := q.First()
		n := min(count-done, f.Samples)
		for p, plane := range joined.Data {
			size := len(plane) / count
			copy(plane[done*size:], f.Data[p][:n*size])
		}
		if done += n; n == f.Samples {
			q.drop()
			f.Release()
		} else {
			f.Trim(n, f.Samples-n, base)
			q.samples -= n
		}
	}
	return joined
}

// drop removes the first frame.
func (q *SampleQueue) drop() {
	q.samples -= q.frames[0].Samples
	q.frames, q.bases = q.frames[1:], q.bases[1:]
}

// Release removes all frames.
func (q *SampleQueue) Release() {
	for _, f := range q.frames {
		f.Release()
	}
	*q = SampleQueue{}
}

// framer gives an encoder frames with a constant number of samples. The times of these frames are numbers of samples.
type framer struct {
	Encoder
	queue SampleQueue
	size  int
	pad   bool            // Fill the last frame with silence.
	base  avutil.Rational // The time base of the caller.
}

// OpenEncoder makes an encoder that accepts audio frames of all sizes. If the encoder needs frames of a constant size, the
// result divides and joins the frames.
//
// Parameters:
//   - d: the type of the encoder.
//   - frames: the format of the frames.
//   - base: the time base of the frames and the packets.
//   - options: the options of the encoder.
func OpenEncoder(d *EncoderDescriptor, frames *Parameters, base avutil.Rational, options *avutil.Options) (Encoder, error) {
	if err := d.checkAudio(frames); err != nil {
		return nil, err
	}
	if d.Type == Audio && frames.BitsPerRawSample == 0 {
		complete := *frames
		if complete.BitsPerRawSample = d.ID.BitsPerSample(); complete.BitsPerRawSample == 0 {
			complete.BitsPerRawSample = frames.SampleFormat.Size() * 8
		}
		frames = &complete
	}
	if d.Type == Video {
		complete := *frames
		complete.TimeBase = base
		frames = &complete
	}
	compliance := options.Compliance()
	e, err := d.New(frames, options)
	// A bad option is frequently the cause of the other error. Thus report it first.
	if optionErr := options.Err(); optionErr != nil {
		return nil, optionErr
	}
	if err != nil {
		return nil, err
	}
	if d.Experimental && compliance > avutil.ComplianceExperimental {
		Close(e)
		return nil, fmt.Errorf("the encoder %q is experimental. To use it, give the option -strict experimental: %w", d.Name, avutil.ErrUnsupported)
	}
	if size := e.Parameters().FrameSize; size > 0 && d.Type == Audio {
		return &framer{Encoder: e, size: size, pad: !d.SmallLastFrame, base: base}, nil
	}
	return e, nil
}

// checkAudio examines if the encoder accepts the sample rate and the channels. A layout without loudspeakers must only have the
// correct number of channels.
//
// Parameters:
//   - frames: the format of the frames.
func (d *EncoderDescriptor) checkAudio(frames *Parameters) error {
	if d.Type != Audio {
		return nil
	}
	accepts := func(l avutil.ChannelLayout) bool {
		return l == frames.Layout || !frames.Layout.Known() && l.Channels == frames.Layout.Channels
	}
	switch {
	case len(d.SampleRates) > 0 && !slices.Contains(d.SampleRates, frames.SampleRate):
		return fmt.Errorf("the encoder %q does not support the sample rate %d", d.Name, frames.SampleRate)
	case len(d.Layouts) > 0 && !slices.ContainsFunc(d.Layouts, accepts):
		return fmt.Errorf("the encoder %q does not support the channel layout %v", d.Name, frames.Layout)
	}
	return nil
}

// unit returns the time base for the encoder.
func (e *framer) unit() avutil.Rational {
	return avutil.Rational{Num: 1, Den: e.Encoder.Parameters().SampleRate}
}

// Encode implements [Encoder].
func (e *framer) Encode(frame *avutil.Frame, emit func(*Packet) error) error {
	convert := func(p *Packet) error {
		p.PTS, p.DTS = avutil.RescaleTime(p.PTS, e.unit(), e.base), avutil.RescaleTime(p.DTS, e.unit(), e.base)
		p.Duration = avutil.RescaleTime(p.Duration, e.unit(), e.base)
		return emit(p)
	}
	if frame != nil {
		if p := e.Encoder.Parameters(); frame.SampleFormat != p.SampleFormat || frame.Layout.Channels != p.Layout.Channels {
			return fmt.Errorf("change of the frame format: %w", avutil.ErrUnsupported)
		}
		e.queue.Push(frame.Share(), e.base)
		for e.queue.Samples() >= e.size {
			if err := e.encodeNext(e.size, convert); err != nil {
				return err
			}
		}
		return nil
	}
	if left := e.queue.Samples(); left > 0 {
		if err := e.encodeNext(left, convert); err != nil {
			return err
		}
	}
	return e.Encoder.Encode(nil, convert)
}

// encodeNext encodes the next frame.
//
// Parameters:
//   - count: the number of samples.
//   - emit: the receiver of the packets.
func (e *framer) encodeNext(count int, emit func(*Packet) error) error {
	f := e.queue.Pop(count)
	defer func() { f.Release() }()
	if count < e.size && e.pad {
		short := f
		f = &avutil.Frame{SampleFormat: short.SampleFormat, SampleRate: short.SampleRate, Layout: short.Layout, Samples: e.size}
		f.AllocateAudio()
		f.CopyProperties(short)
		f.RawBits, f.Padding = short.RawBits, e.size-count
		for p, plane := range f.Data {
			f.SampleFormat.Silence(plane[copy(plane, short.Data[p]):])
		}
		short.Release()
	}
	f.PTS, f.Duration = avutil.RescaleTime(f.PTS, e.base, e.unit()), int64(f.Samples)
	return e.Encoder.Encode(f, emit)
}

// Close implements [Closer].
func (e *framer) Close() {
	e.queue.Release()
	Close(e.Encoder)
}

// SetAudioTimes sets the times of a packet for an audio encoder that makes one packet from each frame, but whose decoder has
// a delay. If the frame contains padding, the packet tells the decoder to remove it.
//
// Parameters:
//   - f: the frame.
//   - delay: the field InitialPadding of the parameters of the encoder.
func (p *Packet) SetAudioTimes(f *avutil.Frame, delay int) {
	p.SetTimes(f)
	p.Shift(-int64(delay))
	if f.Padding > 0 {
		p.Duration = int64(min(f.Samples-f.Padding+delay, f.Samples))
		p.SkipEnd = f.Samples - int(p.Duration)
	}
}

// FrameTimes calculates the times of the packets for an audio encoder that has a delay. It is AudioFrameQueue in FFmpeg.
// All times are numbers of samples.
type FrameTimes struct {
	frames []timedSamples
	after  int64 // The time of a packet that has no samples of a frame.
	delay  int64 // The delay to add to the next frame.
	skip   int64 // The number of samples that a decoder must still ignore.
}

// timedSamples is the time and the length of a frame.
type timedSamples struct{ pts, duration int64 }

// NewFrameTimes makes a queue.
//
// Parameters:
//   - padding: the number of samples that the encoder adds before the first sample.
func NewFrameTimes(padding int) FrameTimes {
	return FrameTimes{after: avutil.NoTimestamp, delay: int64(padding), skip: int64(padding)}
}

// Add adds a frame that the encoder got.
func (q *FrameTimes) Add(f *avutil.Frame) {
	t := timedSamples{f.PTS, int64(f.Samples) + q.delay}
	if f.Padding > 0 && f.Padding < f.Samples {
		t.duration -= int64(f.Padding)
	}
	if f.PTS != avutil.NoTimestamp {
		t.pts -= q.delay
	}
	q.delay = 0
	q.frames = append(q.frames, t)
}

// Empty tells if all samples are in packets.
func (q *FrameTimes) Empty() bool { return len(q.frames) == 0 }

// Remove sets the times of the next packet, and the number of samples that a decoder must ignore.
//
// Parameters:
//   - p: the packet.
//   - samples: the number of samples in the packet.
func (q *FrameTimes) Remove(p *Packet, samples int) {
	p.PTS = q.after
	if len(q.frames) > 0 {
		p.PTS = q.frames[0].pts
	}
	left, used := int64(samples), 0 // used is the number of frames that have no more samples.
	for i := 0; i < len(q.frames) && left > 0; i++ {
		f := &q.frames[i]
		n := min(f.duration, left)
		f.duration -= n
		left -= n
		if f.pts != avutil.NoTimestamp {
			f.pts += n
		}
		if f.duration == 0 {
			used++
		}
	}
	if len(q.frames) > 0 {
		q.after = q.frames[0].pts
	}
	q.frames = q.frames[:copy(q.frames, q.frames[used:])]
	if q.after != avutil.NoTimestamp {
		q.after += left
	}
	removed := int64(samples) - left
	p.DTS, p.Duration, p.Key = p.PTS, removed, true
	p.SkipStart, p.SkipEnd = int(min(q.skip, removed)), int(left)
	q.skip = max(q.skip-removed, 0)
}

// trimmer removes the samples that a packet marks.
type trimmer struct {
	Decoder
	base   avutil.Rational // The time base of the packets.
	skip   int             // The number of samples to remove from the next frames.
	manual bool            // The program removes the samples.
}

// Delayer is an audio decoder whose first samples have no meaning.
type Delayer interface{ Delay() int }

// DelayFinder is an audio decoder that can find a delay of the encoder in the packets.
type DelayFinder interface {
	// TakeDelay returns the number of samples to remove from the present frame and the next frames. The result is zero if the
	// decoder found no delay after the last call.
	TakeDelay() int
}

// OpenDecoder makes a decoder. An audio decoder obeys the fields SkipStart, SkipEnd and Discard of the packets. If the option
// "skip_manual" is on, it only adds [avutil.SkipSamples] to the frames. A video decoder adds the side data of the stream to the
// frames. A subtitle decoder gives frames that have their times in [avutil.Microseconds], and it also reads the options in
// [SubtitleOptions]. Use [DecoderAs] to find the other interfaces of the decoder.
//
// Parameters:
//   - d: the type of the decoder.
//   - stream: the format of the stream.
//   - base: the time base of the packets. If it is zero, the decoder removes samples but does not correct the times.
//   - options: the options of the decoder.
func OpenDecoder(d *DecoderDescriptor, stream *Parameters, base avutil.Rational, options *avutil.Options) (Decoder, error) {
	manual := d.Type == Audio && options.Bool("skip_manual", false)
	var recoding recoding
	if d.Type == Subtitle {
		recoding = readRecoding(options)
	}
	if d.Type == Video {
		parameters := *stream
		parameters.TimeBase = base
		if s := &parameters; s.Width > 0 && s.Height > 0 && avutil.CheckAspect(s.Width, s.Height, s.SampleAspect) != nil {
			s.SampleAspect = avutil.Rational{Num: 0, Den: 1} // The container gives a shape that is not possible.
		}
		stream = &parameters
	}
	decoder, err := d.New(stream, options)
	if optionErr := options.Err(); optionErr != nil {
		return nil, optionErr
	}
	if err != nil {
		return nil, err
	}
	switch d.Type {
	case Audio:
	case Subtitle:
		return newSubtitleDecoder(decoder, d.ID, base, recoding)
	default:
		return describe(decoder, stream.SideData), nil
	}
	t := &trimmer{Decoder: decoder, base: base, manual: manual}
	if delayer, ok := decoder.(Delayer); ok {
		t.skip = delayer.Delay()
	}
	return t, nil
}

// Decode implements [Decoder].
func (d *trimmer) Decode(packet *Packet, emit func(*avutil.Frame) error) error {
	finder, _ := d.Decoder.(DelayFinder)
	return d.Decoder.Decode(packet, func(f *avutil.Frame) error {
		if finder != nil {
			if delay := finder.TakeDelay(); delay > 0 {
				d.skip = delay
			}
		}
		end := 0
		if packet != nil {
			if packet.SkipStart > 0 {
				d.skip = packet.SkipStart
			}
			if packet.SkipEnd <= f.Samples {
				end = packet.SkipEnd
			}
			if data := packet.SideData.Get(SideStrings); data != nil {
				f.Metadata, _ = UnpackStrings(data) // The samples are correct without the metadata.
			}
		}
		if d.manual {
			if packet != nil && (d.skip > 0 || packet.SkipEnd > 0) {
				f.SideData = avutil.SetFrameData(f.SideData, avutil.SkipSamples{Start: d.skip, End: packet.SkipEnd})
				d.skip = 0
			}
			return emit(f)
		}
		if packet != nil && packet.Discard {
			d.skip = max(d.skip-f.Samples, 0)
			return nil
		}
		f.Removed = 0
		if d.skip == 0 && end == 0 {
			return emit(f)
		}
		start := min(d.skip, f.Samples)
		d.skip -= start
		if left := f.Samples - start - end; left > 0 {
			f.Trim(start, left, d.base)
			if d.base.Num == 0 {
				return emit(f)
			}
			f.Removed = avutil.RescaleTime(int64(start), avutil.Rational{Num: 1, Den: f.SampleRate}, d.base)
			return emit(f)
		}
		return nil
	})
}

// Unwrap implements [wrapper].
func (d *trimmer) Unwrap() Decoder { return d.Decoder }

// Close implements [Closer].
func (d *trimmer) Close() { Close(d.Decoder) }
