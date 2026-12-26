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

package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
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
	streams    []*inputStream

	// These times are in microseconds.
	start     int64 // The value of the option -ss, or avutil.NoTimestamp.
	begin     int64 // The first time of the streams that the program uses, or avutil.NoTimestamp.
	recording int64 // The longest duration to read, or unlimited.
	offset    int64 // The value to add to each time.

	loops       int   // The number of times to read the file again. A negative number has no end.
	loopLength  int64 // The time to add to each packet, because of the earlier loops.
	loopBase    avutil.Rational
	first, last instant // The limits of the times of the packets.
	shift       int64   // The value that corrects the sudden changes of the times, in microseconds.
	lastTime    int64   // The last decoding time in microseconds. Before the first packet, it is zero as in FFmpeg.
	finished    bool
	rate        *readRate // The speed limit, or nil.

	newStreams int // The number of streams, with those that the demuxer found after the start and for which there was a warning.
}

// inputStream is one stream of an input file.
type inputStream struct {
	*avformat.Stream
	file    *inputFile
	index   int
	start   avcodec.Parameters // The format at the start. Damaged data after a seek can change the format of the stream.
	options optionSet
	rate    avutil.Rational // The frame rate that replaces the times in the file. Usually zero.
	scale   float64         // Each time is multiplied by this value.
	off     bool            // The user disabled the stream.
	discard avcodec.Discard
	filter  avcodec.BitstreamFilter // The filter from the option -bsf, or nil.
	base    avutil.Rational         // The time base of the packets at the output of the filter.
	layers  *layers                 // The group of a base stream and an enhancement stream that contains the stream, or nil.

	decoder *decoder // It is nil if nothing needs the decoded frames.
	copies  []packetReceiver

	// These times are in microseconds. They are avutil.NoTimestamp before the first packet.
	dts, nextDTS int64
	firstDTS     int64 // The value of dts for the first packet.
	unwrapped    bool  // The times that started at zero again before the start of the file are corrected.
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
	if f.rate, err = newReadRate(o, c.warner(o)); err != nil {
		return err
	}
	options := avformat.InputOptions{
		Context: c.context, Private: maps.Clone(o.private), Hints: map[string]string{}, Warn: c.warner(o), HeaderOnly: !o.flag("find_stream_info", true),
	}
	if options.Private[cmdutil.ScanAllPrograms] == "" {
		options.Hints[cmdutil.ScanAllPrograms] = "1"
	}
	for _, name := range sharedOptions {
		if value, given := o.text(name); given {
			options.Hints[name] = value
		}
	}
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
		{"frame_size", "frame_size", "", options.Hints},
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
	// The search for the start can find more streams.
	if err := f.goToStart(); err != nil {
		return err
	}
	for index, s := range f.in.Streams {
		if err := f.addStream(s, index); err != nil {
			return err
		}
	}
	return nil
}

// goToStart goes to the start time that the user gave, and calculates the offset of the times.
func (f *inputFile) goToStart() error {
	o, in, warn := f.options, f.in, f.conversion.warner(f.options)
	if fromEnd := o.time("sseof", avutil.NoTimestamp); fromEnd != avutil.NoTimestamp {
		length := in.Duration()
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
		position += orZero(in.Start)
	}
	if f.start != avutil.NoTimestamp {
		target := position
		delayed := func(s *avformat.Stream) bool { return s.VideoDelay > 0 }
		if !in.Format.SeekToPTS && slices.ContainsFunc(in.Streams, delayed) {
			target -= 3 * 1_000_000 / 23 // The decoding time of the frame is before its presentation time.
		}
		if err := in.SeekTo(target); err != nil {
			warn(fmt.Sprintf("could not seek to position %.3f: %v", float64(position)/1e6, err))
		}
	}
	f.offset = o.time("itsoffset", 0)
	switch c := f.conversion.command; {
	case !c.flag("copyts", false):
		f.offset -= position
	case c.flag("start_at_zero", false):
		f.offset -= orZero(in.Start)
	}
	return nil
}

// addStream reads the options of a stream.
//
// Parameters:
//   - s: the stream.
//   - index: the number of the stream.
func (f *inputFile) addStream(s *avformat.Stream, index int) error {
	o := f.options.forStream(&f.in.Contents, index)
	i := &inputStream{
		Stream: s, file: f, index: index, start: s.Parameters, options: o, scale: o.number("itsscale", 1), off: f.options.disabled(s.Type),
		dts: avutil.NoTimestamp, nextDTS: avutil.NoTimestamp, firstDTS: avutil.NoTimestamp,
	}
	f.streams = append(f.streams, i)
	if name, given := o.text("c"); given {
		decoder, err := cmdutil.FindDecoder(name)
		if err != nil {
			return err
		}
		if decoder.Type != s.Type {
			return fmt.Errorf("invalid decoder type '%s' for a %s stream", name, s.Type)
		}
		s.ID = decoder.ID
	}
	if i.discard = avcodec.DiscardNone; i.off {
		i.discard = avcodec.DiscardAll
	}
	if text, given := o.text("discard"); given {
		var err error
		if i.discard, err = avformat.ParseDiscard(text); err != nil {
			return err
		}
		i.off = i.discard == avcodec.DiscardAll
	}
	if o.number("drop_changed", 0) != 0 && o.number("reinit_filter", -1) > 0 {
		return errors.New("the options -drop_changed and -reinit_filter are mutually exclusive")
	}
	if text, given := o.text("r"); given && s.Type == avcodec.Video {
		var err error
		if i.rate, err = avutil.ParseFrameRate(text); err != nil {
			return err
		}
	}
	if text, given := o.text("canvas_size"); given && s.Type == avcodec.Subtitle {
		var err error
		if s.Width, s.Height, err = avutil.ParseImageSize(text); err != nil {
			return err
		}
	}
	i.readRotation()
	if err := i.readLayout(); err != nil {
		return err
	}
	return i.openFilter()
}

// openFilter makes the filters from the option -bsf. The program then uses its own copy of the description of the stream,
// because the demuxer continues with the original one.
func (s *inputStream) openFilter() error {
	description, _ := s.options.text("bsf")
	if description == "" {
		return nil
	}
	own := *s.Stream
	if own.Aspect.Num != 0 {
		own.SampleAspect = own.Aspect
	}
	filter, format, err := s.file.conversion.newFilter(description, own.Parameters, own.TimeBase)
	if err != nil {
		return fmt.Errorf("stream #%d:%d: %w", s.file.index, s.index, err)
	}
	own.Parameters = format.Parameters
	s.Stream, s.filter, s.base = &own, filter, format.TimeBase
	return nil
}

// readRotation reads the options that replace the display matrix of the stream.
func (s *inputStream) readRotation() {
	_, rotate := s.options.text("display_rotation")
	_, horizontal := s.options.text("display_hflip")
	_, vertical := s.options.text("display_vflip")
	if s.Type != avcodec.Video || !rotate && !horizontal && !vertical {
		return
	}
	matrix := avcodec.NewRotation(-s.options.number("display_rotation", 0))
	matrix.Flip(s.options.flag("display_hflip", false), s.options.flag("display_vflip", false))
	s.SideData.Set(avcodec.SideDisplayMatrix, avcodec.PackSideData(matrix))
}

// readLayout reads the options for the channel layout. A file does not always give the layout.
func (s *inputStream) readLayout() error {
	o := s.options
	if s.Type != avcodec.Audio {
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
	} else if !s.Layout.Known() && s.Layout.Channels <= int(o.integer("guess_layout_max", 1<<30)) {
		s.Layout = avutil.DefaultLayout(s.Layout.Channels)
		s.Changed() // Otherwise, the parser gets the old layout, and copies it to the stream.
	}
	return nil
}

// findBegin finds the first time of the streams that the program uses. The other streams of a file with sudden changes of
// the times can start much earlier. Then the output must not start with a gap. Call it after [inputFile.discardUnused].
func (f *inputFile) findBegin() {
	start := f.in.Start
	if f.begin = start; start == avutil.NoTimestamp || !f.in.Format.Discontinuous {
		return
	}
	begin := int64(math.MaxInt64)
	for _, s := range f.in.Streams {
		if s.Discard != avcodec.DiscardAll && s.Start != avutil.NoTimestamp {
			begin = min(begin, avutil.RescaleTime(s.Start, s.TimeBase, avutil.Microseconds))
		}
	}
	if begin == start || begin == math.MaxInt64 {
		return
	}
	f.begin, f.offset = begin, f.options.time("itsoffset", 0)
	switch c := f.conversion.command; {
	case !c.flag("copyts", false):
		f.offset -= max(begin, start+orZero(f.start))
	case c.flag("start_at_zero", false):
		f.offset -= begin
	}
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
			c.log.Print(cmdutil.LogError, "-isync for input %d references a resynced input %d. Sync not set.", f.index, reference)
			continue
		}
		change := orZero(f.begin) - orZero(r.begin) + r.options.time("itsoffset", 0)
		if !c.command.flag("copyts", false) {
			change += orZero(f.start) - orZero(r.start)
		}
		f.offset += change
		c.log.Print(cmdutil.LogInfo, "Adjusted ts offset for Input #%d by %d us to sync with Input #%d.", f.index, change, reference)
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
		_, isClock := receiver.(clock)
		d, err := newDecoder(s, !isClock)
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

// needed tells if the program must read the stream: something needs its packets, or the packets of its base stream.
func (s *inputStream) needed() bool {
	return s.live() || s.layers != nil && s == s.layers.enhancement && s.layers.base.live()
}

// reportNewStream shows a warning for the first packet of a stream that the demuxer found after the start. The program does
// not use these streams.
//
// Parameters:
//   - p: the packet.
func (f *inputFile) reportNewStream(p *avcodec.Packet) {
	if p.Stream < f.newStreams {
		return
	}
	f.newStreams = p.Stream + 1
	s, time := f.in.Streams[p.Stream], "NOPTS"
	if p.DTS != avutil.NoTimestamp {
		time = fmt.Sprintf("%.6g", float64(p.DTS)*s.TimeBase.Float())
	}
	f.conversion.log.Print(cmdutil.LogWarning, "New %s stream with index %d at pos:%d and DTS:%ss", s.Type, p.Stream, p.Position, time)
}

// step reads one packet and sends it to its receivers.
func (f *inputFile) step() error {
	if !slices.ContainsFunc(f.streams, (*inputStream).live) {
		f.finished = true
		return nil
	}
	if f.rate != nil && f.rate.start.IsZero() {
		f.rate.start = time.Now()
	}
	var p avcodec.Packet
	defer p.Release()
	c := f.conversion
	if err := f.in.ReadPacket(&p); err != nil {
		if err != io.EOF && c.context.Err() == nil {
			// FFmpeg also keeps the part of the file that it could read.
			c.log.Print(cmdutil.LogError, "%s: %v", f.options.path, err)
			if c.command.flag("xerror", false) {
				return err
			}
		}
		if f.loops != 0 && c.context.Err() == nil {
			return f.restart()
		}
		return f.end()
	}
	if p.Stream >= len(f.streams) {
		f.reportNewStream(&p)
		return nil
	}
	s := f.streams[p.Stream]
	if !s.needed() {
		if !f.hasClock() {
			return nil
		}
		// The demuxer had this packet before it knew which streams the program uses.
		s.fixTimes(&p)
		return f.tick(&p)
	}
	if p.Corrupt {
		c.log.Print(cmdutil.LogWarning, "%s: corrupt input packet in stream %d", f.options.path, p.Stream)
		if c.command.flag("xerror", false) {
			return errors.New("the packet is corrupt")
		}
	}
	s.fixTimes(&p)
	if s.firstDTS == avutil.NoTimestamp {
		s.firstDTS = s.dts
	}
	f.waitForRate()
	if err := f.tick(&p); err != nil {
		return err
	}
	p.Opaque = s.dts // A filter can keep the packet, but the estimate must stay with it.
	if s.layers != nil {
		return s.layers.receive(s, &p)
	}
	return s.process(&p)
}

// hasClock tells if a filter graph uses a subtitle stream of the file.
func (f *inputFile) hasClock() bool {
	return slices.ContainsFunc(f.streams, func(s *inputStream) bool { return s.decoder != nil && s.decoder.hasClock() })
}

// tick sends the time of a packet to the subtitle streams that a filter graph uses.
//
// Parameters:
//   - p: the packet.
func (f *inputFile) tick(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp {
		return nil
	}
	for _, s := range f.streams {
		if s.decoder != nil {
			if err := s.decoder.tick(instant{p.PTS, f.streams[p.Stream].TimeBase}); err != nil {
				return err
			}
		}
	}
	return nil
}

// process sends a packet through the filters, if there are any, and then to all receivers of the stream.
//
// Parameters:
//   - p: the packet. Its field Opaque contains the decoding time that the program calculated.
func (s *inputStream) process(p *avcodec.Packet) error {
	if s.filter != nil {
		return s.filterPacket(p)
	}
	dts, _ := p.Opaque.(int64)
	return s.send(p, dts)
}

// filterPacket sends a packet through the filters from the option -bsf, and then to all receivers of the stream.
//
// Parameters:
//   - p: the packet, or nil at the end of the file.
func (s *inputStream) filterPacket(p *avcodec.Packet) error {
	var sendErr error
	err := s.filter.Filter(p, func(p *avcodec.Packet) error {
		p.Rescale(s.base, s.TimeBase)
		dts, _ := p.Opaque.(int64)
		sendErr = s.send(p, dts)
		return sendErr
	})
	if err == io.EOF {
		// The filter needs no more packets. As in FFmpeg, this stops the file.
		if p == nil {
			return nil
		}
		return s.file.end()
	}
	if err != nil && sendErr == nil {
		s.file.conversion.log.Print(cmdutil.LogError, "stream #%d:%d: Error applying bitstream filters to a packet: %v", s.file.index, s.index, err)
		if !s.file.conversion.command.flag("xerror", false) {
			return nil
		}
	}
	return err
}

// send gives a packet to all receivers of the stream.
//
// Parameters:
//   - p: the packet.
//   - dts: the decoding time that the program calculated for the packet, in microseconds.
func (s *inputStream) send(p *avcodec.Packet, dts int64) error {
	f := s.file
	limit := f.recording
	if limit != unlimited && f.conversion.command.flag("copyts", false) {
		limit += orZero(f.start)
		if !f.conversion.command.flag("start_at_zero", false) {
			limit += orZero(f.begin)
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
			err = receiver.receive(p, s.TimeBase, dts)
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
	if err := f.endLayers(); err != nil {
		return err
	}
	for _, s := range f.streams {
		if s.filter != nil && s.live() {
			if err := s.filterPacket(nil); err != nil {
				return err
			}
		}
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
	if err := f.endLayers(); err != nil {
		return err
	}
	for _, s := range f.streams {
		if s.filter != nil && s.live() {
			if err := s.filterPacket(nil); err != nil {
				return err
			}
			avcodec.FlushFilter(s.filter)
		}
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
	if err := f.in.SeekTo(orZero(f.in.Start)); err != nil {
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

// discardUnused tells the demuxer which streams and programs no output uses.
func (f *inputFile) discardUnused() {
	for i, s := range f.streams {
		// The filter of a stream can have its own copy of the description.
		if f.in.Streams[i].Discard = s.discard; !s.needed() {
			f.in.Streams[i].Discard = avcodec.DiscardAll
		}
	}
	for _, p := range f.in.Programs {
		p.Discard = avcodec.DiscardAll
		if slices.ContainsFunc(p.Streams, func(i int) bool { return f.streams[i].needed() }) {
			p.Discard = avcodec.DiscardDefault
		}
	}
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
	s.unwrapStart(p)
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
	p.Shift(avutil.RescaleTime(f.shift, avutil.Microseconds, base))
	if p.DTS != avutil.NoTimestamp && (s.Type == avcodec.Video || s.Type == avcodec.Audio) {
		if f.in.Format.Discontinuous {
			s.fixDiscontinuity(p)
		} else {
			s.dropBadTimes(p)
		}
		f.lastTime = avutil.RescaleTime(p.DTS, base, avutil.Microseconds)
	}
	s.updateDTS(p)
}

// unwrapStart corrects the first times if they are from before the times in the file started at zero again.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) unwrapStart(p *avcodec.Packet) {
	start, bits := s.file.in.Start, s.WrapBits
	if s.unwrapped || start == avutil.NoTimestamp || bits >= 64 {
		return
	}
	s.unwrapped = true
	start = avutil.RescaleTime(start, avutil.Microseconds, s.TimeBase)
	for _, t := range []*int64{&p.DTS, &p.PTS} {
		if *t != avutil.NoTimestamp && start+1<<bits > start && *t > start+1<<(bits-1) {
			*t -= 1 << bits
			s.unwrapped = false
		}
	}
}

// fixDiscontinuity finds a sudden change of the times, and corrects the times of this packet and the next packets.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) fixDiscontinuity(p *avcodec.Packet) {
	f, c := s.file, s.file.conversion
	time := avutil.RescaleTime(p.DTS, s.TimeBase, avutil.Microseconds)
	correct := !c.command.flag("copyts", false)
	if !correct && s.nextDTS != avutil.NoTimestamp && s.WrapBits < 60 {
		// Also correct the times if they only started at zero again.
		wrapped := avutil.RescaleTime(p.DTS+1<<s.WrapBits, s.TimeBase, avutil.Microseconds)
		correct = absolute(wrapped-s.nextDTS) < absolute(time-s.nextDTS)/10
	}
	expected := s.nextDTS
	if expected == avutil.NoTimestamp {
		expected = f.lastTime
	}
	if !correct {
		return
	}
	change := time - expected
	limit := int64(float32(c.command.number("dts_delta_threshold", 10))) * 1_000_000
	if absolute(change) <= limit && (s.nextDTS == avutil.NoTimestamp || time+100_000 >= s.dts) {
		return
	}
	f.shift -= change
	c.log.Print(cmdutil.LogWarning, "timestamp discontinuity (stream id=%d): %d, new offset= %d", s.Code, change, f.shift)
	p.Shift(-avutil.RescaleTime(change, avutil.Microseconds, s.TimeBase))
}

// absolute returns the value of a number without its sign.
//
// Parameters:
//   - n: the number.
func absolute(n int64) int64 { return max(n, -n) }

// dropBadTimes removes times that are very far from the time that the stream must have now.
//
// Parameters:
//   - p: the packet.
func (s *inputStream) dropBadTimes(p *avcodec.Packet) {
	c := s.file.conversion
	if s.nextDTS == avutil.NoTimestamp || c.command.flag("copyts", false) {
		return
	}
	limit := int64(c.errorThreshold()) * 1_000_000
	for _, t := range []*int64{&p.DTS, &p.PTS} {
		if *t == avutil.NoTimestamp {
			continue
		}
		difference := avutil.RescaleTime(*t, s.TimeBase, avutil.Microseconds) - s.nextDTS
		if difference > limit || difference < -limit {
			c.log.Print(cmdutil.LogWarning, "time %d, next:%d st:%d invalid dropping", *t, s.nextDTS, p.Stream)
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
		if s.AverageRate.Num != 0 {
			s.nextDTS = int64(float64(-s.start.VideoDelay*1_000_000) / s.AverageRate.Float())
		}
		if p.PTS != avutil.NoTimestamp {
			s.nextDTS += avutil.RescaleTime(p.PTS, s.TimeBase, avutil.Microseconds)
		}
	}
	if p.DTS != avutil.NoTimestamp {
		s.nextDTS = avutil.RescaleTime(p.DTS, s.TimeBase, avutil.Microseconds)
	}
	s.dts = s.nextDTS
	switch {
	case s.Type == avcodec.Audio && s.start.SampleRate > 0:
		s.nextDTS += int64(s.start.FrameSize) * 1_000_000 / int64(s.start.SampleRate)
	case s.Type == avcodec.Video && s.rate.Num > 0:
		frame := s.rate.Inverse()
		next := avutil.RescaleTime(s.nextDTS, avutil.Microseconds, frame)
		s.nextDTS = avutil.RescaleTime(next+1, frame, avutil.Microseconds)
	case s.Type == avcodec.Video && p.Duration == 0 && s.start.FrameRate.Num > 0:
		s.nextDTS += avutil.RescaleTime(1, s.start.FrameRate.Inverse(), avutil.Microseconds)
	case s.Type == avcodec.Video || s.Type == avcodec.Audio:
		s.nextDTS += avutil.RescaleTime(p.Duration, s.TimeBase, avutil.Microseconds)
	}
}
