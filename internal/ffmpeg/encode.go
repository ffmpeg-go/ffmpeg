// Encoders of the command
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

// Ported to Go from fftools/ffmpeg_enc.c and fftools/ffmpeg_mux_init.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// encodedStream is an output stream that gets frames from a filter graph and encodes them. It implements
// [graphReceiver].
type encodedStream struct {
	streamBase
	output     *graphOutput
	descriptor *avcodec.EncoderDescriptor
	encoder    avcodec.Encoder // It is nil before the first frame.
	frameBase  avutil.Rational // The time base of the frames and of the packets from the encoder.
	frameQueue int             // The number of the stream in the queue before the encoders.
	statistics *os.File        // Gets the statistics of the first pass. It is nil if there is no such pass.
	flushed    bool
}

// fixFrameSize makes the last frame of a stream as large as the other frames. The function has no effect on a stream without
// an encoder.
//
// Parameters:
//   - stream: the position of the stream.
func (f *outputFile) fixFrameSize(stream int) {
	if s, isEncoded := f.streams[stream].(*encodedStream); isEncoded {
		d := *s.descriptor
		d.AnyFrameSize, d.SmallLastFrame = false, false
		s.descriptor = &d
	}
}

// newEncodedStream makes a stream with an encoder.
//
// Parameters:
//   - base: the common part of the stream.
//   - codec: the name of the encoder, or empty for the usual codec of the file format.
//   - input: the input stream, or nil if graph is not nil.
//   - graph: the output of a complex filter graph, or nil.
func newEncodedStream(base streamBase, codec string, input *inputStream, graph *graphOutput) (*encodedStream, error) {
	kind := base.target.Type
	descriptor, err := findEncoder(codec, base.file.format, kind, base.file.options.path)
	if err != nil {
		return nil, err
	}
	s := &encodedStream{streamBase: base, output: graph, descriptor: descriptor}
	s.setEncoderTag(descriptor)
	options, err := s.graphOptions(input)
	if err != nil {
		return nil, err
	}
	filters, hasFilters := base.options.text("filter")
	if input == nil {
		if hasFilters {
			return nil, fmt.Errorf("Filtergraph '%s' was specified for a stream fed from a complex filtergraph. "+
				"Simple and complex filtering cannot be used together for the same stream.", filters)
		}
	} else {
		if err := input.use("encode"); err != nil {
			return nil, err
		}
		s.source = input.Stream
		if !hasFilters {
			filters = map[avcodec.MediaType]string{avcodec.Audio: "anull", avcodec.Video: "null"}[kind]
		}
		g, err := base.file.conversion.newSimpleGraph(filters, input)
		if err != nil {
			return nil, err
		}
		s.output = g.outputs[0]
	}
	s.output.bind(s, options)
	return s, nil
}

// setEncoderTag adds the metadata that shows which encoder made the stream.
//
// Parameters:
//   - d: the encoder.
func (s *streamBase) setEncoderTag(d *avcodec.EncoderDescriptor) {
	program := avcodec.Version
	if s.options.codecFlags().Has(avcodec.FlagBitExact) || s.file.options.bitExact() {
		program = "Lavc"
	}
	s.target.Metadata.Set("encoder", program+" "+d.Name)
}

// findEncoder selects an encoder.
//
// Parameters:
//   - name: the name of the encoder or of the codec, or empty for the usual codec of the file format.
//   - format: the file format.
//   - kind: the type of the stream.
//   - address: the address of the output.
func findEncoder(name string, format *avformat.MuxerDescriptor, kind avcodec.MediaType, address string) (*avcodec.EncoderDescriptor, error) {
	if name == "" {
		usual := format.UsualCodecFor(kind, address)
		if usual == "" {
			return nil, fmt.Errorf("Automatic encoder selection failed. Format %s has no usual codec for %s streams", format.Name, kind)
		}
		return avcodec.FindEncoder(usual)
	}
	descriptor, err := avcodec.EncoderByName(name)
	if err != nil {
		byID, idErr := avcodec.FindEncoder(avcodec.ID(name))
		if idErr != nil {
			return nil, err
		}
		descriptor = byID
	}
	if descriptor.Type != kind {
		return nil, fmt.Errorf("encoder %s is not for %s streams", descriptor.Name, kind)
	}
	return descriptor, nil
}

// graphOptions reads the options that the filter graph needs.
//
// Parameters:
//   - input: the input stream, or nil if the frames come from a complex filter graph.
func (s *encodedStream) graphOptions(input *inputStream) (outputOptions, error) {
	f, o := s.file, s.options
	g := outputOptions{
		name: s.name(), scale: f.options.scale, resample: f.options.resample, start: f.start, duration: f.duration,
		noScale: !o.flag("autoscale", true),
	}
	switch text, _ := o.text("enc_time_base"); text {
	case "", "0", "-1":
	case "demux":
		g.encoderBase = baseDemuxer
	case "filter":
		g.encoderBase = baseFilter
	default:
		base, err := avutil.ParseRational(text)
		if err != nil {
			return g, fmt.Errorf("Invalid time base: %s", text)
		}
		g.encoderBase, g.fixedBase = baseFixed, base
	}
	if s.target.Type == avcodec.Audio {
		return g, s.audioOptions(&g)
	}
	return g, s.videoOptions(&g, input)
}

// audioOptions reads the options for the format of the audio.
//
// Parameters:
//   - g: gets the options.
func (s *encodedStream) audioOptions(g *outputOptions) error {
	o := s.options
	g.sampleRate = int(o.integer("ar", 0))
	g.sampleFormats, g.sampleRates, g.layouts = s.descriptor.SampleFormats, s.descriptor.SampleRates, s.descriptor.Layouts
	if channels := int(o.integer("ac", 0)); channels > 0 {
		g.layout = avutil.DefaultLayout(channels)
	}
	if text, given := o.text("ch_layout"); given {
		layout, err := avutil.ParseLayout(text)
		if err != nil {
			return fmt.Errorf("Unknown channel layout: %s", text)
		}
		g.layout = layout
	}
	if text, given := o.text("sample_fmt"); given {
		format, err := avutil.ParseSampleFormat(text)
		if err != nil {
			return fmt.Errorf("Invalid sample format '%s'", text)
		}
		g.sampleFormats = []avutil.SampleFormat{format}
	}
	if s.descriptor.ID.BitsPerSample() == 24 {
		// The noise of the dither must have the correct size for the samples in the file.
		g.resample = maps.Clone(g.resample)
		g.resample["output_sample_bits"] = "24"
	}
	return nil
}

// videoOptions reads the options for the format and the frame rate of the video.
//
// Parameters:
//   - g: gets the options.
//   - input: the input stream, or nil if the frames come from a complex filter graph.
func (s *encodedStream) videoOptions(g *outputOptions, input *inputStream) (err error) {
	o := s.options
	if g.rate, g.maxRate, err = s.rates(); err != nil {
		return err
	}
	if text, given := o.text("s"); given {
		if g.width, g.height, err = avutil.ParseImageSize(text); err != nil {
			return fmt.Errorf("Invalid frame size: %s", text)
		}
	}
	if g.video = s.descriptor.VideoSupport; o.flag("force_fps", false) {
		g.video.FrameRates = nil
	}
	if ranges := g.video.UnofficialRanges; ranges != nil && o.forCodec(&s.descriptor.Descriptor, s.file.options).Compliance() <= avutil.ComplianceUnofficial {
		g.video.Ranges = ranges
	}
	var wanted avcodec.Parameters
	corrections := o.streamCorrections([]string{"colorspace", "color_range", "alpha_mode", "chroma_sample_location"})
	wanted.Apply(corrections)
	if err := corrections.Err(); err != nil {
		return err
	}
	g.color = wanted.Color
	if text, given := o.text("pix_fmt"); given {
		if text != "" && text[0] == '+' {
			g.noConversion, text = true, text[1:]
		}
		if text != "" {
			if g.pixelFormat, err = avutil.ParsePixelFormat(text); err != nil {
				return err
			}
		}
	}
	if text, given := o.text("fps_mode"); given {
		method, known := syncMethods[text]
		if !known {
			return fmt.Errorf("Unknown fps_mode: %s", text)
		}
		g.sync = method
	}
	hasRate := g.rate.Num != 0 || g.maxRate.Num != 0
	if hasRate && (g.sync == syncPass || g.sync == syncVariable) {
		return errors.New("One of -r/-fpsmax was specified together a non-CFR -vsync/-fps_mode. This is contradictory.")
	}
	if g.sync == syncAuto {
		g.sync = s.usualSync(hasRate, input)
	}
	return nil
}

// usualSync selects the method for the times of the frames from the file format.
//
// Parameters:
//   - hasRate: true if the user gave a frame rate.
//   - input: the input stream, or nil.
func (s *encodedStream) usualSync(hasRate bool, input *inputStream) syncMethod {
	format := s.file.format
	switch {
	case !hasRate && format.Name == "avi":
		return syncVariable // The muxer writes empty packets if there is a gap between two frames.
	case hasRate || !format.VariableRate:
		only := input != nil && len(input.file.streams) == 1 && input.file.options.time("itsoffset", 0) == 0
		if only || s.file.conversion.command.flag("copyts", false) {
			return syncLateConstant
		}
		return syncConstant
	case format.NoTimestamps:
		return syncPass
	}
	return syncVariable
}

// advance implements [outputStream].
func (s *encodedStream) advance() error {
	g := s.output.graph
	if err := g.advance(); err != nil {
		return err
	}
	if g.done && !s.done {
		// The graph had no configuration, thus the stream did not get its end.
		return s.finish()
	}
	return nil
}

// initialize implements [graphReceiver].
func (s *encodedStream) initialize(p avfilter.Properties) error { return s.open(p, &avutil.Frame{}) }

// open starts the encoder.
//
// Parameters:
//   - p: the properties of the frames.
//   - first: the first frame, or an empty frame if there is no frame.
func (s *encodedStream) open(p avfilter.Properties, first *avutil.Frame) error {
	s.frameBase = p.TimeBase
	rawBits := min(first.RawBits, first.SampleFormat.Size()*8)
	rawBits = int(s.options.number("bits_per_raw_sample", float64(rawBits)))
	frames := avcodec.Parameters{
		Type: p.Type, SampleFormat: p.SampleFormat, SampleRate: p.SampleRate, Layout: p.Layout,
		PixelFormat: p.PixelFormat, Width: p.Width, Height: p.Height, SampleAspect: p.SampleAspect,
		FrameRate: p.FrameRate, Color: p.Color, BitsPerRawSample: rawBits,
	}
	s.setAspect(&frames)
	if p.Type == avcodec.Video {
		frames.SideData.AddFrameData(first.SideData)
		usesFields := first.Interlaced || s.options.codecFlags()&(avcodec.FlagFieldTransform|avcodec.FlagFieldMotion) != 0
		frames.FieldOrder = fieldOrder(s.descriptor.ID, usesFields, first.TopFieldFirst)
	}
	if !s.descriptor.AnyFrameSize {
		frames.FrameSize = first.Samples
	}
	if p.Pool != nil && p.Pool.Format == p.PixelFormat {
		frames.Pool, frames.Device = p.Pool, p.Pool.Device
	} else {
		frames.Device = s.file.conversion.devices.forCodec(&s.descriptor.Descriptor)
	}
	options := s.options.forCodec(&s.descriptor.Descriptor, s.file.options)
	flags := s.encoderFlags()
	if err := s.setPass(options, &flags); err != nil {
		return err
	}
	if flags != "" && slices.Contains(s.descriptor.Options, "flags") {
		options.Set("flags", flags)
	}
	var err error
	if s.encoder, err = avcodec.OpenEncoder(s.descriptor, &frames, p.TimeBase, options); err != nil {
		if frames.Pool != nil && len(s.descriptor.Devices) == 0 {
			err = fmt.Errorf("%w; the frames are in a device of type %s, and the filter hwdownload can copy them to the program",
				err, frames.Device.Type.Name)
		}
		return fmt.Errorf("encoder %s: %w", s.descriptor.Name, err)
	}
	for _, message := range options.Warnings {
		s.file.conversion.log.Print(cmdutil.LogWarning, "encoder %s: %s", s.descriptor.Name, message)
	}
	s.useEncoder(s.encoder)
	if p.Type == avcodec.Video {
		s.target.SideData.AddFrameData(first.SideData) // For the encoders that do not copy the side data of the frames.
	}
	s.target.AverageRate = s.target.FrameRate
	if size := s.target.FrameSize; size > 0 && s.file.frames != nil {
		s.file.frames.streams[s.frameQueue].store = &sampleStore{size: size}
	}
	return s.setReady(p.TimeBase)
}

// useEncoder gives the format of the packets from the encoder to the stream. The code from the option -tag does not change.
//
// Parameters:
//   - encoder: the encoder.
func (s *streamBase) useEncoder(encoder avcodec.Encoder) {
	tag := s.target.Tag
	s.target.Parameters = *encoder.Parameters()
	s.target.Pool, s.target.Device = nil, nil
	if tag != 0 {
		s.target.Tag = tag
	}
}

// close implements [outputStream].
func (s *encodedStream) close() { avcodec.Close(s.encoder) }

// encoderFlags returns the option "flags" for the encoder. It contains the flags that the format of the file needs.
func (s *encodedStream) encoderFlags() string {
	flags, _ := s.options.text("flags")
	if s.file.format.GlobalHeader {
		flags += "+global_header"
	}
	return flags
}

// setPass opens the file with the statistics if the user selected one of two passes. It does not open the file if the encoder does
// that.
//
// Parameters:
//   - options: gets the options of the pass.
//   - flags: gets the flags of the pass.
func (s *encodedStream) setPass(options *avutil.Options, flags *string) error {
	const first, second = 1, 2
	pass := s.options.integer("pass", 0)
	if pass&(first|second) == 0 || s.target.Type != avcodec.Video {
		return nil
	}
	prefix, given := s.options.text("passlogfile")
	if !given {
		prefix = "ffmpeg2pass"
	}
	index := s.index
	for _, f := range s.file.conversion.outputs {
		if f == s.file {
			break
		}
		index += len(f.streams)
	}
	path := fmt.Sprintf("%s-%d.log", prefix, index)
	if s.descriptor.StatisticsFile {
		for bit, name := range map[int64]string{first: "+pass1", second: "+pass2"} {
			if pass&bit != 0 {
				*flags += name
			}
		}
		options.Set("stats", path)
		return nil
	}
	if pass&second != 0 {
		*flags += "+pass2"
		text, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("Error reading log file '%s' for pass-2 encoding: %w", path, err)
		}
		options.Set("stats", string(text))
	}
	if pass&first != 0 {
		*flags += "+pass1"
		file, err := os.Create(path)
		if err != nil {
			return fmt.Errorf("Cannot write log file '%s' for pass-1 encoding: %w", path, err)
		}
		s.statistics = file
	}
	return nil
}

// fieldOrder returns the order of the fields that FFmpeg writes for an encoder.
//
// Parameters:
//   - id: the codec.
//   - usesFields: true if the stream is interlaced.
//   - topFirst: true if the top field of the first frame is first.
func fieldOrder(id avcodec.ID, usesFields, topFirst bool) avcodec.FieldOrder {
	switch {
	case !usesFields:
		return avcodec.FieldProgressive
	case id == avcodec.MJPEG && topFirst:
		return avcodec.FieldTopTop
	case id == avcodec.MJPEG:
		return avcodec.FieldBottomBottom
	case topFirst:
		return avcodec.FieldTopBottom
	}
	return avcodec.FieldBottomTop
}

// receive implements [frameReceiver].
func (s *encodedStream) receive(frame *avutil.Frame, base avutil.Rational) error {
	if s.encoder == nil {
		err := s.open(avfilter.Properties{
			Type: s.target.Type, TimeBase: base, FrameRate: s.output.frameTiming.rate,
			SampleFormat: frame.SampleFormat, SampleRate: frame.SampleRate, Layout: frame.Layout,
			PixelFormat: frame.PixelFormat, Width: frame.Width, Height: frame.Height, SampleAspect: frame.SampleAspect, Color: frame.Color,
			Pool: frame.Pool(),
		}, frame)
		if err != nil {
			frame.Release()
			return err
		}
	}
	end := instant{frame.PTS + frame.Duration, base}
	s.progress = end
	var err error
	if queue := s.file.frames; queue == nil {
		if err = s.encode(frame); err == errFinished {
			err = s.flush()
			s.done = true
		}
	} else if err = queue.send(s.frameQueue, frame, end); err == nil {
		err = s.file.encodeQueued()
	}
	if err == errFinished {
		s.done = true
	}
	if err == nil && s.done {
		return errFinished
	}
	return err
}

// encodeQueued encodes the frames that are ready in the queue before the encoders.
//
// The error is errFinished if the queue is at its end. Then all its encoders are complete.
func (f *outputFile) encodeQueued() error {
	for {
		frame, index, err := f.frames.receive()
		switch err {
		case nil:
			s := f.queuedEncoder(index)
			if err := s.encode(frame); err == errFinished {
				f.frames.finish(index)
			} else if err != nil {
				return err
			}
		case errWait:
			return nil
		default:
			for _, stream := range f.streams {
				if s, ok := stream.(*encodedStream); ok && s.encoder != nil {
					if err := s.flush(); err != nil && err != errFinished {
						return err
					}
				}
			}
			return err
		}
	}
}

// queuedEncoder returns the stream that has a number in the queue before the encoders.
//
// Parameters:
//   - index: the number.
func (f *outputFile) queuedEncoder(index int) *encodedStream {
	for _, stream := range f.streams {
		if s, ok := stream.(*encodedStream); ok && s.frameQueue == index {
			return s
		}
	}
	return nil
}

// encode sends a frame to the encoder and its packets to the file.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
//
// The error is errFinished if the stream needs no more frames.
func (s *encodedStream) encode(frame *avutil.Frame) error {
	defer frame.Release()
	if d := s.file.duration; d != unlimited && avutil.CompareTimes(frame.PTS, s.frameBase, d, avutil.Microseconds) >= 0 {
		return errFinished
	}
	if s.target.Type == avcodec.Video {
		frame.Picture = avutil.PictureUnknown // The encoder selects the type.
	}
	return s.encoder.Encode(frame, s.writeEncoded)
}

// writeEncoded sends a packet from the encoder to the file.
//
// Parameters:
//   - p: the packet.
func (s *encodedStream) writeEncoded(p *avcodec.Packet) error {
	if err := s.writeStatistics(); err != nil {
		return err
	}
	own := p.Take()
	own.TimeBase = s.frameBase
	return s.write(own)
}

// writeStatistics writes the results of the last picture to the file for the second pass.
func (s *encodedStream) writeStatistics() error {
	source, hasStatistics := s.encoder.(avcodec.StatisticsEncoder)
	if s.statistics == nil || !hasStatistics {
		return nil
	}
	_, err := s.statistics.WriteString(source.Statistics())
	return err
}

// finish implements [graphReceiver].
func (s *encodedStream) finish() error {
	s.done = true
	if queue := s.file.frames; queue != nil {
		queue.finish(s.frameQueue)
		return s.file.encodeQueued()
	}
	return s.flush()
}

// end implements [frameReceiver].
func (s *encodedStream) end(instant) error { return s.finish() }

// flush implements [outputStream].
func (s *encodedStream) flush() error {
	if s.flushed {
		return nil
	}
	s.flushed = true
	if s.encoder == nil {
		return fmt.Errorf("stream %s: could not open encoder before EOF", s.name())
	}
	if err := s.encoder.Encode(nil, s.writeEncoded); err != nil {
		return err
	}
	if s.statistics != nil {
		if err := s.statistics.Close(); err != nil {
			return err
		}
	}
	return s.write(nil)
}

// copiedStream is an output stream that gets its packets from an input file. It implements [packetReceiver].
type copiedStream struct {
	streamBase
	input   *inputStream
	first   int64 // The time in microseconds before which the stream does not start.
	started bool
}

// newCopiedStream makes a stream without an encoder.
//
// Parameters:
//   - base: the common part of the stream.
//   - input: the input stream, or nil if the user selected the output of a filter graph.
func newCopiedStream(base streamBase, input *inputStream) (*copiedStream, error) {
	if input == nil {
		return nil, errors.New("Streamcopy requested for output stream fed from a complex filtergraph. " +
			"Filtering and streamcopy cannot be used together.")
	}
	if filters, given := base.options.text("filter"); given {
		return nil, fmt.Errorf("Filtergraph '%s' was specified, but codec copy was selected. "+
			"Filtering and streamcopy cannot be used together.", filters)
	}
	if err := input.use("copy"); err != nil {
		return nil, err
	}
	s := &copiedStream{streamBase: base, input: input, first: avutil.NoTimestamp}
	s.copied, s.ready, s.source = true, true, input.Stream
	tag := s.target.Tag
	if s.target.Parameters = input.Parameters; tag != 0 {
		s.target.Tag = tag
	} else if tables := base.file.format.Tags; len(tables) > 0 && tables.Codec(input.Tag) != input.ID {
		// The code can have a different meaning in this file. Keep it only if the muxer cannot select a better one.
		if _, known := tables.Tag(input.ID); known {
			s.target.Tag = 0
		}
	}
	corrections := base.options.streamCorrections(avcodec.StreamOptions)
	s.target.Apply(corrections)
	if err := corrections.Err(); err != nil {
		return nil, err
	}
	rate, _, err := base.rates()
	if err != nil {
		return nil, err
	}
	if rate.Num == 0 {
		rate = input.rate
	}
	timeBase := input.TimeBase
	if s.target.AverageRate = input.AverageRate; rate.Num != 0 {
		s.target.AverageRate = rate
		if s.target.Type == avcodec.Video {
			timeBase = rate.Inverse()
		}
	}
	if input.Aspect.Num != 0 {
		s.target.SampleAspect = input.Aspect
	}
	if s.target.ID == avcodec.AC3 || s.target.ID == avcodec.MP3 && slices.Contains([]int{1, 576, 1152}, s.target.BlockAlign) {
		s.target.BlockAlign = 0
	}
	if s.target.Type == avcodec.Video {
		s.target.BaseRate = input.BaseRate
	}
	f := base.file
	if s.options.number("copypriorss", -1) == 0 {
		s.first = orZero(f.start)
		if f.conversion.command.flag("copyts", false) {
			s.first = max(s.first, orZero(input.file.in.Start)+input.file.offset)
		}
	}
	if s.done = input.Type == avcodec.Attachment; !s.done {
		input.copies = append(input.copies, s)
	}
	return s, s.setReady(timeBase)
}

// advance implements [outputStream].
func (s *copiedStream) advance() error { return s.input.file.step() }

// receive implements [packetReceiver].
func (s *copiedStream) receive(p *avcodec.Packet, base avutil.Rational, dts int64) error {
	f := s.file
	start := orZero(f.start)
	if f.duration != unlimited && dts >= f.duration+start {
		return s.end()
	}
	if !s.started {
		key := p.Key || s.options.flag("copyinkf", false)
		early := p.PTS != avutil.NoTimestamp && p.PTS < avutil.RescaleTime(s.first, avutil.Microseconds, base) ||
			p.PTS == avutil.NoTimestamp && dts < s.first
		if !key || s.first != avutil.NoTimestamp && early || f.start != avutil.NoTimestamp && dts < f.start {
			return nil
		}
		s.started = true
	}
	own := p.Share()
	own.TimeBase = base
	offset := avutil.RescaleTime(start, avutil.Microseconds, base)
	if own.DTS == avutil.NoTimestamp {
		own.DTS = avutil.RescaleTime(dts, avutil.Microseconds, base)
	} else if s.target.Type == avcodec.Audio {
		own.PTS = own.DTS
	}
	own.DTS -= offset
	if own.PTS != avutil.NoTimestamp {
		own.PTS -= offset
	}
	s.progress = instant{own.DTS + own.Duration, base}
	err := s.write(own)
	if err == errFinished {
		s.done = true
	}
	return err
}

// end implements [packetReceiver].
func (s *copiedStream) end() error {
	if s.done {
		return nil
	}
	s.done = true
	return s.write(nil)
}

// flush implements [outputStream].
func (s *copiedStream) flush() error { return s.end() }
