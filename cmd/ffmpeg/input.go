// Input files of the command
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

// Ported to Go from fftools/ffmpeg_demux.c and fftools/ffmpeg_opt.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// errFinished shows that the receiver of the data needs no more of it.
var errFinished = errors.New("output is complete")

// instant is a time together with its time base.
type instant struct {
	time int64 // It can be avutil.NoTimestamp.
	base avutil.Rational
}

// noInstant is a time that is not known.
var noInstant = instant{avutil.NoTimestamp, avutil.Rational{Num: 1, Den: 1}}

// known tells if the time is known.
func (t instant) known() bool { return t.time != avutil.NoTimestamp }

// in converts the time to a different time base.
//
// Parameters:
//   - base: the time base of the result.
func (t instant) in(base avutil.Rational) int64 {
	if !t.known() {
		return t.time
	}
	return avutil.RescaleTime(t.time, t.base, base)
}

// before tells if the time is before a different time.
//
// Parameters:
//   - o: the other time.
func (t instant) before(o instant) bool {
	return avutil.CompareTimes(t.time, t.base, o.time, o.base) < 0
}

// packetReceiver gets packets that the program does not decode.
type packetReceiver interface {
	// live tells if the receiver needs more packets.
	live() bool
	// receive gets a packet. The packet stays the property of the caller. The error is errFinished if the receiver
	// needs no more packets.
	receive(p *avcodec.Packet, base avutil.Rational, dts int64) error
	// end shows that there are no more packets.
	end() error
}

// inputFile is an input file and its streams.
type inputFile struct {
	conversion *conversion
	index      int
	options    *fileOptions
	in         *avformat.Input
	parameters []*avcodec.Parameters
	streams    []*inputStream

	// These times are in microseconds.
	start     int64 // The value of the option -ss, or avutil.NoTimestamp.
	recording int64 // The longest duration to read, or unlimited.
	offset    int64 // The value to add to each time.

	loops       int   // The number of times to read the file again. A negative number has no end.
	loopLength  int64 // The time to add to each packet, because of the earlier loops.
	loopBase    avutil.Rational
	first, last instant // The limits of the times of the packets.
	finished    bool
}

// inputStream is one stream of an input file.
type inputStream struct {
	*avformat.Stream
	file    *inputFile
	index   int
	options optionSet
	rate    avutil.Rational // The frame rate that replaces the times in the file. Usually zero.
	scale   float64         // Each time is multiplied by this value.
	off     bool            // The user disabled the stream.

	decoder *decoder // It is nil if nothing needs the decoded frames.
	copies  []packetReceiver

	// These times are in microseconds. They are avutil.NoTimestamp before the first packet.
	dts, nextDTS int64
}

// openInput opens an input file and goes to the start time.
//
// Parameters:
//   - o: the options of the file.
func (c *conversion) openInput(o *fileOptions) error {
	f := &inputFile{
		conversion: c, index: len(c.inputs), options: o, start: o.time("ss", avutil.NoTimestamp),
		loops: int(o.integer("stream_loop", 0)), loopBase: avutil.Rational{Num: 1, Den: 1}, first: noInstant, last: noInstant,
	}
	var err error
	if f.recording, err = o.length(c.warner(o)); err != nil {
		return err
	}
	options := avformat.InputOptions{Private: maps.Clone(o.private), Hints: map[string]string{}, Warn: c.warner(o)}
	if name, given := o.text("f"); given {
		if options.Format, err = avformat.DemuxerByName(name); err != nil {
			return err
		}
	}
	// As in FFmpeg, two of the options cause an error if the format of the file does not have them.
	for _, translation := range []struct {
		option, name, suffix string
		target               map[string]string
	}{
		{"ar", "sample_rate", "", options.Private},
		{"s", "video_size", "", options.Private},
		{"ac", "ch_layout", "C", options.Hints},
		{"ch_layout", "ch_layout", "", options.Hints},
		{"r", "framerate", "", options.Hints},
		{"pix_fmt", "pixel_format", "", options.Hints},
	} {
		value, given := o.text(translation.option)
		// The demuxer gets the frame rate only if the user gave the format of the file.
		if given && (translation.option != "r" || options.Format != nil) {
			translation.target[translation.name] = value + translation.suffix
		}
	}
	path := o.path
	if path == "-" {
		path = "fd:"
	}
	if f.in, err = avformat.OpenInput(path, options); err != nil {
		return err
	}
	c.inputs = append(c.inputs, f)
	for _, s := range f.in.Streams {
		f.parameters = append(f.parameters, &s.Parameters)
	}
	for index, s := range f.in.Streams {
		if err := f.addStream(s, index); err != nil {
			return err
		}
	}
	return f.goToStart()
}

// goToStart goes to the start time that the user gave, and calculates the offset of the times.
func (f *inputFile) goToStart() error {
	o, in, warn := f.options, f.in, f.conversion.warner(f.options)
	if fromEnd := o.time("sseof", avutil.NoTimestamp); fromEnd != avutil.NoTimestamp {
		length := int64(0)
		for _, s := range in.Streams {
			length = max(length, avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Microseconds))
		}
		switch {
		case f.start != avutil.NoTimestamp:
			warn("cannot use -ss and -sseof both, using -ss")
		case fromEnd >= 0:
			return errors.New("the value of -sseof must be negative")
		case length == 0:
			warn("cannot use -sseof, file duration not known")
		case fromEnd+length < 0:
			warn("-sseof value seeks to before start of file; ignored")
		default:
			f.start = fromEnd + length
		}
	}
	position := orZero(f.start)
	if o.number("seek_timestamp", 0) == 0 {
		position += in.Start
	}
	if f.start != avutil.NoTimestamp {
		if err := in.SeekTo(position); err != nil {
			warn(fmt.Sprintf("could not seek to position %.3f: %v", float64(position)/1e6, err))
		}
	}
	f.offset = o.time("itsoffset", 0)
	switch c := f.conversion.command; {
	case !c.flag("copyts", false):
		f.offset -= position
	case c.flag("start_at_zero", false):
		f.offset -= in.Start
	}
	return nil
}

// addStream reads the options of a stream.
//
// Parameters:
//   - s: the stream.
//   - index: the number of the stream.
func (f *inputFile) addStream(s *avformat.Stream, index int) error {
	o := f.options.forStream(f.parameters, index)
	i := &inputStream{
		Stream: s, file: f, index: index, options: o, scale: o.number("itsscale", 1), off: f.options.disabled(s.Type),
		dts: avutil.NoTimestamp, nextDTS: avutil.NoTimestamp,
	}
	f.streams = append(f.streams, i)
	if name, given := o.text("c"); given {
		decoder, err := findDecoder(name)
		if err != nil {
			return err
		}
		if decoder.Type != s.Type {
			return fmt.Errorf("invalid decoder type '%s' for a %s stream", name, s.Type)
		}
		s.ID = decoder.ID
	}
	if o.number("drop_changed", 0) != 0 && o.number("reinit_filter", -1) > 0 {
		return errors.New("the options -drop_changed and -reinit_filter are mutually exclusive")
	}
	if s.Type == avcodec.Video {
		if text, given := o.text("r"); given {
			var err error
			i.rate, err = avutil.ParseFrameRate(text)
			return err
		}
		return nil
	}
	if text, given := o.text("ch_layout"); given {
		layout, err := avutil.ParseLayout(text)
		if err != nil {
			return err
		}
		if s.Layout.Channels > 0 && s.Layout.Channels != layout.Channels {
			return fmt.Errorf("specified channel layout '%s' has %d channels, but the input has %d channels",
				text, layout.Channels, s.Layout.Channels)
		}
		s.Layout = layout
	} else if s.Layout.Mask == 0 && s.Layout.Channels <= int(o.integer("guess_layout_max", 1<<30)) {
		s.Layout = avutil.DefaultLayout(s.Layout.Channels)
	}
	return nil
}

// findDecoder finds a decoder from its name or from the name of its codec.
//
// Parameters:
//   - name: the name.
func findDecoder(name string) (*avcodec.DecoderDescriptor, error) {
	decoder, err := avcodec.DecoderByName(name)
	if err != nil {
		if byID, idErr := avcodec.FindDecoder(avcodec.ID(name)); idErr == nil {
			return byID, nil
		}
	}
	return decoder, err
}

// synchronize changes the offsets of the files for the option -isync.
func (c *conversion) synchronize() error {
	for _, f := range c.inputs {
		reference := int(f.options.integer("isync", -1))
		if reference == -1 || reference == f.index {
			continue
		}
		if reference < -1 || reference >= len(c.inputs) {
			return fmt.Errorf("-isync for input %d references non-existent input %d", f.index, reference)
		}
		if c.command.flag("copyts", false) && !c.command.flag("start_at_zero", false) {
			return errors.New("use of -isync requires that start_at_zero be set if copyts is set")
		}
		r := c.inputs[reference]
		if other := int(r.options.integer("isync", -1)); other != -1 && other != reference {
			c.log.print(logError, "-isync for input %d references a resynced input %d. Sync not set.", f.index, reference)
			continue
		}
		change := f.in.Start - r.in.Start + r.options.time("itsoffset", 0)
		if !c.command.flag("copyts", false) {
			change += orZero(f.start) - orZero(r.start)
		}
		f.offset += change
		c.log.print(logInfo, "Adjusted ts offset for Input #%d by %d us to sync with Input #%d.", f.index, change, reference)
	}
	return nil
}

// orZero replaces a time that is not known by zero.
//
// Parameters:
//   - time: the time, or avutil.NoTimestamp.
func orZero(time int64) int64 {
	if time == avutil.NoTimestamp {
		return 0
	}
	return time
}

// use examines if an output can use a stream.
//
// Parameters:
//   - operation: the name of the operation for the message.
func (s *inputStream) use(operation string) error {
	if s.off {
		return fmt.Errorf("cannot %s a disabled input stream", operation)
	}
	return nil
}

// decodeFor adds a receiver for the decoded frames of the stream.
//
// Parameters:
//   - receiver: the receiver.
func (s *inputStream) decodeFor(receiver frameReceiver) error {
	if err := s.use("decode"); err != nil {
		return err
	}
	if s.decoder == nil {
		d, err := newDecoder(s)
		if err != nil {
			return err
		}
		s.decoder = d
	}
	s.decoder.receivers = append(s.decoder.receivers, receiver)
	return nil
}

// live tells if something needs the packets of the stream.
func (s *inputStream) live() bool {
	return s.decoder != nil && s.decoder.live() || slices.ContainsFunc(s.copies, packetReceiver.live)
}

// step reads one packet and sends it to its receivers.
func (f *inputFile) step() error {
	if !slices.ContainsFunc(f.streams, (*inputStream).live) {
		f.finished = true
		return nil
	}
	var p avcodec.Packet
	defer p.Release()
	c := f.conversion
	if err := f.in.ReadPacket(&p); err != nil {
		if err != io.EOF {
			// FFmpeg also keeps the part of the file that it could read.
			c.log.print(logError, "%s: %v", f.options.path, err)
			if c.command.flag("xerror", false) {
				return err
			}
		}
		if f.loops != 0 {
			return f.restart()
		}
		return f.end()
	}
	s := f.streams[p.Stream]
	if !s.live() {
		return nil
	}
	if p.Corrupt {
		c.log.print(logWarning, "%s: corrupt input packet in stream %d", f.options.path, p.Stream)
		if c.command.flag("xerror", false) {
			return errors.New("the packet is corrupt")
		}
	}
	s.fixTimes(&p)
	return s.send(&p)
}

// send gives a packet to all receivers of the stream.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) send(p *avcodec.Packet) error {
	f := s.file
	limit := f.recording
	if limit != unlimited && f.conversion.command.flag("copyts", false) {
		limit += orZero(f.start)
		if !f.conversion.command.flag("start_at_zero", false) {
			limit += f.in.Start
		}
	}
	for _, receiver := range s.copies {
		if !receiver.live() {
			continue
		}
		var err error
		if s.dts >= limit {
			err = receiver.end()
		} else {
			err = receiver.receive(p, s.TimeBase, s.dts)
		}
		if err != nil && err != errFinished {
			return err
		}
	}
	if s.decoder == nil || !s.decoder.live() {
		return nil
	}
	return s.decoder.decode(p)
}

// end tells all receivers that the file is at its end.
func (f *inputFile) end() error {
	f.finished = true
	for _, s := range f.streams {
		for _, receiver := range s.copies {
			if receiver.live() {
				if err := receiver.end(); err != nil && err != errFinished {
					return err
				}
			}
		}
		if s.decoder != nil {
			if err := s.decoder.finish(); err != nil {
				return err
			}
		}
	}
	return nil
}

// restart goes to the start of the file for the option -stream_loop.
func (f *inputFile) restart() error {
	end := noInstant
	for _, s := range f.streams {
		if s.decoder == nil || !s.decoder.live() {
			continue
		}
		if err := s.decoder.reset(); err != nil {
			return err
		}
		if t := s.decoder.nextTime(); s.Type == avcodec.Audio && t.known() && (!end.known() || end.before(t)) {
			end = t
		}
	}
	if err := f.in.SeekTo(f.in.Start); err != nil {
		return err
	}
	if end.known() && (!f.last.known() || f.last.before(end)) {
		f.last = end
	}
	if f.last.known() {
		first := int64(0)
		if f.first.known() {
			first = f.first.in(f.last.base)
		}
		f.loopLength, f.loopBase = f.last.time-first, f.last.base
	}
	if f.loops > 0 {
		f.loops--
	}
	return nil
}

// hasAudioDecoder tells if the program decodes audio of the file.
func (f *inputFile) hasAudioDecoder() bool {
	return slices.ContainsFunc(f.streams, func(s *inputStream) bool { return s.decoder != nil && s.Type == avcodec.Audio })
}

// fixTimes applies the options that change times, and calculates the decoding time of the stream.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) fixTimes(p *avcodec.Packet) {
	f, base := s.file, s.TimeBase
	offset := avutil.RescaleTime(f.offset, avutil.Microseconds, base)
	loop := avutil.RescaleTime(f.loopLength, f.loopBase, base)
	for _, t := range []*int64{&p.PTS, &p.DTS} {
		if *t != avutil.NoTimestamp {
			if *t += offset; s.scale != 1 {
				*t = int64(float64(*t) * s.scale)
			}
			*t += loop
		}
	}
	if p.PTS != avutil.NoTimestamp {
		// The end of the audio from the decoder is more accurate than the duration of the packets.
		start, end := instant{p.PTS, base}, instant{p.PTS, base}
		if !f.hasAudioDecoder() {
			end.time += p.Duration
		}
		if !f.last.known() || f.last.before(end) {
			f.last = end
		}
		if !f.first.known() || start.before(f.first) {
			f.first = start
		}
	}
	s.dropBadTimes(p)
	s.updateDTS(p)
}

// dropBadTimes removes times that are very far from the time that the stream must have now.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) dropBadTimes(p *avcodec.Packet) {
	c := s.file.conversion
	if p.DTS == avutil.NoTimestamp || s.nextDTS == avutil.NoTimestamp || c.command.flag("copyts", false) {
		return
	}
	limit := int64(c.errorThreshold()) * 1_000_000
	for _, t := range []*int64{&p.DTS, &p.PTS} {
		if *t == avutil.NoTimestamp {
			continue
		}
		difference := avutil.RescaleTime(*t, s.TimeBase, avutil.Microseconds) - s.nextDTS
		if difference > limit || difference < -limit {
			c.log.print(logWarning, "time %d, next:%d st:%d invalid dropping", *t, s.nextDTS, p.Stream)
			*t = avutil.NoTimestamp
		}
	}
}

// updateDTS calculates the decoding times of this packet and the next packet.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) updateDTS(p *avcodec.Packet) {
	if s.nextDTS == avutil.NoTimestamp {
		s.nextDTS = 0
		if p.PTS != avutil.NoTimestamp {
			s.nextDTS = avutil.RescaleTime(p.PTS, s.TimeBase, avutil.Microseconds)
		}
	}
	if p.DTS != avutil.NoTimestamp {
		s.nextDTS = avutil.RescaleTime(p.DTS, s.TimeBase, avutil.Microseconds)
	}
	s.dts = s.nextDTS
	if s.Type == avcodec.Audio && s.SampleRate > 0 {
		// None of the present codecs has a constant frame size, thus FFmpeg adds no duration here.
		return
	}
	if s.rate.Num > 0 {
		frame := s.rate.Inverse()
		next := avutil.RescaleTime(s.nextDTS, avutil.Microseconds, frame)
		s.nextDTS = avutil.RescaleTime(next+1, frame, avutil.Microseconds)
		return
	}
	s.nextDTS += avutil.RescaleTime(p.Duration, s.TimeBase, avutil.Microseconds)
}
