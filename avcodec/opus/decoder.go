// Opus decoder
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/dec.c in FFmpeg 9.1.

package opus

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/swresample"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "opus", LongName: longName, ID: avcodec.Opus, Type: avcodec.Audio, Options: []string{"apply_phase_inv"},
		},
		New: newDecoder,
	})
}

const (
	longName       = "Opus"
	overlapSamples = shortBlock // The number of samples during which one method replaces another one.
)

// decoder converts packets to frames. A packet contains one packet for each stream, and each stream has one or two channels.
type decoder struct {
	parameters avcodec.Parameters
	header     *header
	gain       float32
	streams    []*streamDecoder
	unused     [2][]float32 // Memory for the channels that are not in the output.
	pts        int64        // The time of the last packet.
	duration   int64        // The duration of the last packet.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	h, err := parseHeader(stream.Extradata, stream.Layout.Channels)
	if err != nil {
		return nil, err
	}
	d := &decoder{parameters: *stream, header: h, gain: 1, pts: avutil.NoTimestamp}
	d.parameters.SampleFormat, d.parameters.SampleRate, d.parameters.Layout = avutil.SampleFloatPlanar, SampleRate, h.layout
	if h.gain != 0 {
		d.gain = float32(math.Exp2(math.Log2(10) * float64(h.gain) / (20 * 256)))
	}
	keepPhase := !options.Bool("apply_phase_inv", true)
	for i := range h.streams {
		channels := 1
		if i < h.stereoStreams {
			channels = 2
		}
		s, err := newStreamDecoder(channels, keepPhase)
		if err != nil {
			return nil, err
		}
		d.streams = append(d.streams, s)
	}
	return d, nil
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// Delay implements [avcodec.Delayer].
func (d *decoder) Delay() int { return d.header.delay }

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	d.pts, d.duration = avutil.NoTimestamp, 0
	for _, s := range d.streams {
		s.flush()
	}
}

// Decode makes a frame from one packet. The streams can have different delays. The decoder keeps the samples that not all
// streams have.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	var data []byte
	size, delay := 0, 0
	for _, s := range d.streams {
		delay = max(delay, s.delay+s.kept.size())
	}
	if packet != nil && len(packet.Data) > 0 {
		data = packet.Data
		first := &d.streams[0].packet
		if err := first.parse(data, len(d.streams) > 1); err != nil {
			return err
		}
		size = len(first.frames) * first.duration
		d.pts, d.duration = packet.PTS, packet.Duration
	}
	if size+delay == 0 {
		return nil
	}

	// As in FFmpeg, the samples at the end of the input have the time of the last packet.
	p := &d.parameters
	frame := &avutil.Frame{
		PTS: d.pts, Duration: d.duration, Key: true,
		SampleFormat: p.SampleFormat, SampleRate: p.SampleRate, Layout: p.Layout, Samples: size + delay,
	}
	frame.AllocateAudio()
	defer frame.Release()
	outputs := d.outputs(frame)
	samples, err := d.decodeStreams(data, size, outputs)
	if err != nil {
		return err
	}
	frame.Samples = samples
	for i, source := range d.header.sources {
		frame.Data[i] = frame.Data[i][:4*samples]
		plane := avutil.View[float32](frame.Data[i])
		switch {
		case source.isSilent:
			clear(plane)
		case source.copyOf >= 0:
			// As in FFmpeg, the samples get the gain two times.
			copy(plane, avutil.View[float32](frame.Data[source.copyOf]))
		}
		if d.header.gain != 0 {
			audiodsp.Scale.Best(plane, plane, d.gain)
		}
	}
	if samples == 0 {
		return nil
	}
	return emit(frame)
}

// outputs returns the memory for the samples of each stream.
//
// Parameters:
//   - frame: the frame.
func (d *decoder) outputs(frame *avutil.Frame) [][2][]float32 {
	outputs := make([][2][]float32, len(d.streams))
	for i, source := range d.header.sources {
		if !source.isSilent && source.copyOf < 0 {
			outputs[source.stream][source.channel] = avutil.View[float32](frame.Data[i])[:frame.Samples]
		}
	}
	for i := range outputs {
		for j := range outputs[i] {
			if outputs[i][j] == nil {
				if len(d.unused[j]) < frame.Samples {
					d.unused[j] = make([]float32, frame.Samples)
				}
				outputs[i][j] = d.unused[j][:frame.Samples]
			}
		}
	}
	return outputs
}

// decodeStreams decodes the packet of each stream.
//
// Parameters:
//   - data: the packets, or nil at the end of the input.
//   - size: the number of samples in each packet.
//   - outputs: the memory for the samples of each stream.
//
// The result is the number of new samples that all streams have. As in FFmpeg, this number does not include the samples that
// were kept from the last packet. Thus some samples are lost if the delays of the streams become equal again.
func (d *decoder) decodeStreams(data []byte, size int, outputs [][2][]float32) (samples int, err error) {
	counts := make([]int, len(d.streams))
	samples = math.MaxInt
	for i, s := range d.streams {
		kept := s.kept.read(&outputs[i])
		outputs[i][0], outputs[i][1] = outputs[i][0][kept:], outputs[i][1][kept:]
	}
	for i, s := range d.streams {
		if i > 0 && data != nil {
			if err := s.packet.parse(data, i < len(d.streams)-1); err != nil {
				return 0, err
			}
			if len(s.packet.frames)*s.packet.duration != size {
				return 0, fmt.Errorf("the streams of an Opus packet have different durations: %w", avutil.ErrInvalidData)
			}
		}
		if counts[i], err = s.decode(data, outputs[i]); err != nil {
			return 0, err
		}
		samples = min(samples, counts[i])
		if data != nil {
			data = data[s.packet.size:]
		}
	}
	for i, s := range d.streams {
		s.kept.write(&outputs[i], samples, counts[i])
	}
	return samples, nil
}

// fifo keeps samples of one or two channels.
type fifo struct{ samples [2][]float32 }

// size returns the number of samples in each channel.
func (f *fifo) size() int { return len(f.samples[0]) }

// read moves all samples to the start of dst, and returns their number.
//
// Parameters:
//   - dst: the memory for the samples.
func (f *fifo) read(dst *[2][]float32) int {
	size := f.size()
	for i, samples := range f.samples {
		copy(dst[i], samples)
		f.samples[i] = samples[:0]
	}
	return size
}

// write adds samples.
//
// Parameters:
//   - src: the samples.
//   - from, to: the first sample, and the sample after the last one.
func (f *fifo) write(src *[2][]float32, from, to int) {
	for i, samples := range src {
		f.samples[i] = append(f.samples[i], samples[from:to]...)
	}
}

// reset removes all samples.
func (f *fifo) reset() { f.samples[0], f.samples[1] = f.samples[0][:0], f.samples[1][:0] }

// streamDecoder decodes one stream.
type streamDecoder struct {
	channels int // The number of channels of the output.
	packet   packetInfo
	silk     *silkDecoder
	celt     *celtDecoder
	kept     fifo // The samples that the other streams do not have.

	// The output of the resampler has a delay. A part of the samples comes later. The CELT samples for the same time must also
	// wait.
	resampler *swresample.Context
	rate      int // The sample rate of the input of the resampler.
	delay     int
	resampled fifo // The samples from the resampler that were too many for the last frame.
	celtDelay fifo

	voice      [2][960]float32 // The output of the SILK decoder.
	mixed      [2][960]float32 // The output of the CELT decoder for a hybrid frame.
	redundancy [2][960]float32 // The samples of the additional frame at a change of the method.
	redundant  int             // The first sample of the last additional frame that is not in the output, or 0.
}

// newStreamDecoder makes a decoder for one stream.
//
// Parameters:
//   - channels: the number of channels.
//   - keepPhase: refer to newCeltDecoder.
func newStreamDecoder(channels int, keepPhase bool) (*streamDecoder, error) {
	celt, err := newCeltDecoder(channels, keepPhase)
	return &streamDecoder{channels: channels, silk: &silkDecoder{outputChannels: channels}, celt: celt}, err
}

// flush prepares for a packet that does not follow the last one.
func (s *streamDecoder) flush() {
	s.packet, s.delay, s.resampler = packetInfo{}, 0, nil
	s.celtDelay.reset()
	s.resampled.reset()
	s.kept.reset()
	s.silk.flush()
	s.celt.flush()
}

// silkRate returns the sample rate of the voice part of a packet.
func (s *streamDecoder) silkRate() int { return 8000 + 4000*int(min(s.packet.bandwidth, wideBand)) }

// silkDelays contains the number of zeros at the start of the input of the resampler for each bandwidth.
var silkDelays = [...]int{4, 8, 11, 11, 11}

// decode decodes a packet.
//
// Parameters:
//   - data: the packet, or nil at the end of the input. More data can follow the packet.
//   - output: the memory for the samples.
//
// The result is the number of samples.
func (s *streamDecoder) decode(data []byte, output [2][]float32) (samples int, err error) {
	advance := func(count int) {
		samples += count
		for i := range output {
			output[i] = output[i][count:]
		}
	}
	if s.resampler != nil && (data == nil || s.packet.mode == modeCelt || s.rate != s.silkRate()) {
		if data == nil && s.delay == 0 {
			return 0, nil
		}
		if err := s.finishResampler(output); err != nil {
			return 0, err
		}
		advance(s.delay)
		s.delay = 0
	}
	if data == nil {
		return samples, nil
	}
	for _, f := range s.packet.frames {
		count, err := s.decodeFrame(data[max(f.offset, 0):], f.size, output)
		if err != nil {
			// As in FFmpeg, a damaged frame is silent.
			count = s.packet.duration
			for i := range output[:s.channels] {
				clear(output[i][:count])
			}
		}
		advance(count)
	}
	return samples, nil
}

// newResampler makes a resampler for the present packet.
func (s *streamDecoder) newResampler() error {
	layout := vorbis.Layout(s.channels)
	s.resampled.reset()
	s.rate = s.silkRate()
	options := swresample.DefaultOptions()
	options.FilterSize = 16
	var err error
	s.resampler, err = swresample.New(
		swresample.Format{Sample: avutil.SampleFloatPlanar, Rate: SampleRate, Layout: layout},
		swresample.Format{Sample: avutil.SampleFloatPlanar, Rate: s.rate, Layout: layout},
		avutil.Rational{Num: 1, Den: s.rate}, options)
	if err != nil {
		return err
	}
	_, err = s.resample(make([]float32, 16), make([]float32, 16), silkDelays[s.packet.bandwidth], [2][]float32{})
	return err
}

// resample converts samples to the sample rate of the output. The samples that do not go into the output wait for the next
// call.
//
// Parameters:
//   - left, right: the samples.
//   - size: the number of samples in each channel, or 0 at the end of the input.
//   - output: the memory for the new samples.
//
// The result is the number of new samples.
func (s *streamDecoder) resample(left, right []float32, size int, output [2][]float32) (int, error) {
	var converted avutil.Frame
	defer converted.Release()
	var input *avutil.Frame
	if size > 0 {
		input = &avutil.Frame{
			SampleFormat: avutil.SampleFloatPlanar, SampleRate: s.rate, Layout: vorbis.Layout(s.channels), Samples: size,
			PTS: avutil.NoTimestamp,
		}
		input.AllocateAudio()
		defer input.Release()
		copy(avutil.View[float32](input.Data[0]), left[:size])
		if s.channels > 1 {
			copy(avutil.View[float32](input.Data[1]), right[:size])
		}
	}
	if err := s.resampler.Convert(&converted, input); err != nil {
		return 0, err
	}
	count := 0
	for i := range s.channels {
		samples := s.resampled.samples[i]
		if converted.Samples > 0 {
			samples = append(samples, avutil.View[float32](converted.Data[i])[:converted.Samples]...)
		}
		count = copy(output[i], samples)
		s.resampled.samples[i] = append(samples[:0], samples[count:]...)
	}
	return count, nil
}

// finishResampler gets the last samples from the resampler, and removes it.
//
// Parameters:
//   - output: the memory for the samples.
func (s *streamDecoder) finishResampler(output [2][]float32) error {
	for i := range output {
		output[i] = output[i][:s.delay]
	}
	count, err := s.resample(nil, nil, 0, output)
	if err != nil {
		return err
	}
	if count != s.delay {
		return fmt.Errorf("the Opus resampler has %d samples, not %d: %w", count, s.delay, avutil.ErrInvalidData)
	}
	s.resampler = nil
	s.addDelayed(output)
	s.fadeRedundancy(output)
	return nil
}

// addDelayed adds the CELT samples that waited for the output of the resampler, and returns their number.
//
// Parameters:
//   - output: the output of the resampler.
func (s *streamDecoder) addDelayed(output [2][]float32) int {
	size := s.celtDelay.read(&[2][]float32{s.mixed[0][:], s.mixed[1][:]})
	for i := range output[:s.channels] {
		audiodsp.MulAdd.Best(output[i][:size], s.mixed[i][:size], 1)
	}
	return size
}

// fadeRedundancy adds the end of an additional frame that waited for the output of the resampler.
//
// Parameters:
//   - output: the output of the resampler.
func (s *streamDecoder) fadeRedundancy(output [2][]float32) {
	if first := s.redundant; first > 0 {
		for i, samples := range output[:s.channels] {
			fade(samples, samples, s.redundancy[i][overlapSamples+first:], celtWindowSquare[first:])
		}
	}
	s.redundant = 0
}

// fade replaces one signal by another one.
//
// Parameters:
//   - dst: the result.
//   - from, to: the signals.
//   - window: the factors for the second signal. They also give the number of samples.
func fade(dst, from, to, window []float32) {
	for i, w := range window {
		dst[i] = float32(float64(float32(to[i]*w)) + float64(float64(from[i])*(1-float64(w))))
	}
}

// decodeRedundancy decodes an additional frame of 5 ms. It makes a smooth change between two methods.
//
// Parameters:
//   - data: the bytes from the start of the frame.
//   - size: the number of bytes in the frame.
func (s *streamDecoder) decodeRedundancy(data []byte, size int) {
	r := newRangeDecoder(data, size)
	r.startRaw(size)
	s.decodeCelt(&r, [2][]float32{s.redundancy[0][:], s.redundancy[1][:]}, 240, 0)
}

// decodeCelt decodes a CELT frame.
//
// Parameters:
//   - r: the reader.
//   - output: the memory for the samples.
//   - size: the number of samples.
//   - startBand: the first band.
func (s *streamDecoder) decodeCelt(r *rangeDecoder, output [2][]float32, size, startBand int) {
	channels := 1
	if s.packet.isStereo {
		channels = 2
	}
	s.celt.decode(r, output, channels, size, startBand, int(celtBandEnd[s.packet.bandwidth]))
}

// decodeFrame decodes one frame of a packet.
//
// Parameters:
//   - data: the bytes from the start of the frame. More bytes can follow the frame.
//   - size: the number of bytes in the frame.
//   - output: the memory for the samples.
//
// The result is the number of samples. It is different from the usual number if the delay of the resampler changes.
func (s *streamDecoder) decodeFrame(data []byte, size int, output [2][]float32) (int, error) {
	if size < 0 {
		return 0, errPacket
	}
	p, samples, delay := &s.packet, s.packet.duration, s.delay
	r := newRangeDecoder(data, size)
	if p.mode == modeCelt {
		s.silk.flush()
	} else {
		var err error
		if samples, err = s.decodeVoice(&r, output); err != nil {
			return 0, err
		}
	}

	// Find out if there is an additional frame.
	hasRedundancy, isBefore, redundancySize := false, false, 0
	switch consumed := r.tell(); {
	case p.mode == modeHybrid && consumed+37 <= size*8:
		if hasRedundancy = r.flag(false, 12); hasRedundancy {
			isBefore = r.flag(false, 1)
			redundancySize = int(r.uniform(0, 256)) + 2
		}
	case p.mode == modeSilk && consumed+17 <= size*8:
		hasRedundancy, isBefore = true, r.flag(false, 1)
		redundancySize = size - (consumed+7)/8
	}
	if size -= redundancySize; size < 0 {
		return 0, fmt.Errorf("the additional frame of an Opus packet is too large: %w", avutil.ErrInvalidData)
	}
	if hasRedundancy && isBefore {
		s.decodeRedundancy(data[size:], redundancySize)
		s.celt.flush()
	}

	switch p.mode {
	case modeSilk:
		s.celt.flush()
	case modeHybrid:
		r.startRaw(size)
		s.addHybrid(&r, output, samples)
	case modeCelt:
		s.celtDelay.reset()
		r.startRaw(size)
		s.decodeCelt(&r, output, p.duration, 0)
	}

	s.fadeRedundancy(output)
	switch {
	case hasRedundancy && isBefore:
		for i, dst := range output[:s.channels] {
			dst = dst[delay:]
			copy(dst[:overlapSamples], s.redundancy[i][:])
			dst = dst[overlapSamples:]
			fade(dst, s.redundancy[i][overlapSamples:], dst, celtWindowSquare[:])
		}
	case hasRedundancy:
		s.celt.flush()
		s.decodeRedundancy(data[size:], redundancySize)
		count := overlapSamples - delay
		for i, dst := range output[:s.channels] {
			dst = dst[samples-count:]
			fade(dst, dst, s.redundancy[i][overlapSamples:], celtWindowSquare[:count])
		}
		if delay > 0 {
			s.redundant = count
		}
	}
	return samples, nil
}

// decodeVoice decodes the SILK part of a frame.
//
// Parameters:
//   - r: the reader.
//   - output: the memory for the samples.
//
// The result is the number of samples that the resampler gives.
func (s *streamDecoder) decodeVoice(r *rangeDecoder, output [2][]float32) (int, error) {
	if s.resampler == nil {
		if err := s.newResampler(); err != nil {
			return 0, err
		}
	}
	p, channels := &s.packet, 1
	if p.isStereo {
		channels = 2
	}
	count := s.silk.decode(r, &s.voice, min(p.bandwidth, wideBand), channels, p.duration*1000/SampleRate)
	samples, err := s.resample(s.voice[0][:], s.voice[1][:], count, [2][]float32{output[0][:p.duration], output[1][:p.duration]})
	s.delay += p.duration - samples
	return samples, err
}

// addHybrid decodes the CELT part of a hybrid frame, and adds it to the output of the resampler. The samples for the time
// after this output wait for the next frame.
//
// Parameters:
//   - r: the reader.
//   - output: the output of the resampler.
//   - samples: the number of samples in it.
func (s *streamDecoder) addHybrid(r *rangeDecoder, output [2][]float32, samples int) {
	delayed := s.addDelayed(output)
	mixed := [2][]float32{s.mixed[0][:], s.mixed[1][:]}
	s.decodeCelt(r, mixed, s.packet.duration, 17)
	count := samples - delayed
	for i := range output[:s.channels] {
		audiodsp.MulAdd.Best(output[i][delayed:samples], mixed[i][:count], 1)
	}
	s.celtDelay.write(&mixed, count, s.packet.duration)
}
