// Output files of the command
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

// Ported to Go from fftools/ffmpeg_mux.c and fftools/ffmpeg_mux_init.c in FFmpeg 9.1.

package ffmpeg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// outputFile is an output file and its streams.
type outputFile struct {
	conversion *conversion
	index      int
	options    *fileOptions
	format     *avformat.MuxerDescriptor
	out        *avformat.Output
	cancel     context.CancelFunc // It releases the resources of the context for the file.
	streams    []outputStream

	start    int64 // The value of the option -ss in microseconds, or avutil.NoTimestamp.
	duration int64 // The longest duration in microseconds, or unlimited.
	limit    int64 // The largest number of bytes.

	// These queues are nil if they are not necessary. The first one is before the encoders, and the second one is
	// before the muxer.
	frames  *syncQueue[*avutil.Frame]
	packets *syncQueue[*avcodec.Packet]

	opened    bool // The program made the file, and all streams have their metadata.
	hasHeader bool
	started   bool // The file has its header, and it can get packets.
	finished  bool // The file needs no more packets.
}

// outputStream is a stream of an output file. It is an [encodedStream], a [subtitleStream] or a [copiedStream].
type outputStream interface {
	// common returns the part that is the same for all streams.
	common() *streamBase
	// advance does one step of the work that makes the packets.
	advance() error
	// flush writes the packets that the stream still has at the end of the program.
	flush() error
	// close releases the resources of the stream.
	close()
}

// streamBase is the part that all output streams have in common. It sends packets to the file.
type streamBase struct {
	file    *outputFile
	index   int
	options optionSet
	source  *avformat.Stream // The stream of the input file, or nil.
	copied  bool             // The packets come from an input file.
	aspect  avutil.Rational  // The width of the image divided by its height, or zero.
	most    int64            // The largest number of frames.

	// target is the stream of the muxer. Its format is complete if ready is true. Its time base is zero if the user did not
	// give one, and then the muxer gets the time base of the packets.
	target   *avformat.Stream
	filter   avcodec.BitstreamFilter // The filter from the option -bsf, or nil.
	from, to avutil.Rational         // The time bases of the packets at the input and the output of the filter.
	ready    bool
	waiting  []*avcodec.Packet // The packets that wait for the header. A nil packet is the end of the stream.
	bytes    int               // The size of the packets that wait.
	queue    int               // The number of the stream in the queue of the file.
	progress instant           // The end of the last data that came to the stream.
	done     bool              // The stream needs no more data.
	ended    bool              // The file got the end of the stream.
	written  int64             // The number of packets in the file.
	rescaler avutil.DeltaRescaler
	last     int64 // The last decoding time in the file, or avutil.NoTimestamp.
}

// common implements [outputStream].
func (s *streamBase) common() *streamBase { return s }

// close implements [outputStream]. A stream without an encoder has no resources.
func (s *streamBase) close() {}

// live tells if the stream needs more data.
func (s *streamBase) live() bool { return !s.done && !s.file.finished }

// name returns the name of the stream for messages, such as "#0:1".
func (s *streamBase) name() string { return fmt.Sprintf("#%d:%d", s.file.index, s.index) }

// openOutput opens an output file and selects its streams.
//
// Parameters:
//   - o: the options of the file.
func (c *conversion) openOutput(o *fileOptions) error {
	f := &outputFile{conversion: c, index: len(c.outputs), options: o, start: o.time("ss", avutil.NoTimestamp), limit: o.integer("fs", unlimited)}
	var err error
	if f.duration, err = o.length(c.warner(o)); err != nil {
		return err
	}
	path := o.path
	if path == "-" {
		path = "pipe:"
	}
	if name, given := o.text("f"); given {
		f.format, err = avformat.MuxerByName(name)
	} else {
		f.format, err = avformat.GuessMuxer(path)
	}
	if err != nil {
		return err
	}
	f.out = avformat.NewOutput(nil, f.format)
	f.out.Address = path
	f.out.BitExact = o.bitExact()
	f.out.Warn = c.warner(o)
	if f.duration != unlimited {
		f.out.Duration = f.duration
	}
	if err := f.selectStreams(); err != nil {
		return err
	}
	if err := f.attachFiles(); err != nil {
		return err
	}
	if len(f.streams) == 0 && !f.format.NoStreams {
		return errors.New("output file does not contain any stream")
	}
	f.addPadding()
	if f.format.FixedFrameSize {
		for i := range f.streams {
			f.fixFrameSize(i)
		}
	}
	o.privateFor(&f.format.Descriptor, avformat.OutputOptionNames)
	// An interrupt stops the attempt to open the file, but after that the program must be able to complete the file.
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	defer context.AfterFunc(c.context, cancel)()
	f.out.Access = avformat.Access{
		Direction: avformat.ForWriting, Context: ctx, Options: o.protocolOptions(f.format), Warn: f.out.Warn,
	}
	if err := o.checkPrivate(f.out.Warn); err != nil {
		return err
	}

	_, notNumbered := avformat.NumberedAddress(path, 0)
	if !f.format.NoFile || f.format.Sequence && notNumbered != nil {
		if err := c.checkOverwrite(path); err != nil {
			return err
		}
	}
	if !f.format.NoFile {
		resource, err := f.out.Access.Open(path)
		if err != nil {
			return err
		}
		f.out.Writer = avformat.NewWriter(resource)
	}
	c.outputs = append(c.outputs, f)
	if err := f.setMetadata(); err != nil {
		return err
	}
	if err := f.setDispositions(); err != nil {
		return err
	}
	f.opened = true
	f.makeQueues()
	return nil
}

// checkOverwrite returns an error if the output file exists and the user did not permit its replacement.
//
// Parameters:
//   - path: the address of the output.
func (c *conversion) checkOverwrite(path string) error {
	info, err := os.Stat(strings.TrimPrefix(path, "file:"))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	for _, f := range c.inputs {
		if input, err := os.Stat(strings.TrimPrefix(f.options.path, "file:")); err == nil && os.SameFile(info, input) {
			return errors.New("the output file is the same as the input file; the program cannot edit files in place")
		}
	}
	if !c.command.flag("y", false) {
		return errors.New("the file already exists; use -y to replace it")
	}
	return nil
}

// makeQueues makes the queues for the options -shortest and -frames.
func (f *outputFile) makeQueues() {
	shortest := f.options.flag("shortest", false)
	streams := slices.DeleteFunc(slices.Clone(f.streams), func(s outputStream) bool { return s.common().target.Type == avcodec.Attachment })
	encoded, limited, limitedEncoder := 0, false, false
	for _, stream := range streams {
		s := stream.common()
		limited = limited || s.most != unlimited
		if _, ok := stream.(*encodedStream); ok {
			encoded++
			limitedEncoder = limitedEncoder || s.most != unlimited
		}
	}
	if !limited && !(shortest && len(streams) > 1) {
		return
	}
	longest := int64(f.options.number("shortest_buf_duration", 10) * 1e6)
	if shortest && encoded > 1 || limitedEncoder {
		f.frames = newSyncQueue[*avutil.Frame](longest)
	}
	if len(streams) > encoded {
		f.packets = newSyncQueue[*avcodec.Packet](longest)
	}
	for _, stream := range streams {
		s := stream.common()
		limiting := shortest || s.most != unlimited
		if e, ok := stream.(*encodedStream); ok && f.frames != nil {
			e.frameQueue = f.frames.add(limiting, s.most)
		}
		if f.packets != nil {
			s.queue = f.packets.add(limiting, s.most)
		}
	}
	if f.frames != nil {
		f.frames.limit()
	}
	if f.packets != nil {
		f.packets.limit()
	}
}

// setAspect calculates the shape of a pixel if the user gave the shape of the image.
//
// Parameters:
//   - p: gets the shape of a pixel.
func (s *streamBase) setAspect(p *avcodec.Parameters) {
	if s.aspect.Num != 0 {
		p.SampleAspect = s.aspect.Mul(avutil.Rational{Num: p.Height, Den: p.Width})
	}
}

// setReady tells the file that the format of a stream is complete. The function starts the file if all streams are
// ready.
//
// Parameters:
//   - base: the time base of the packets.
func (s *streamBase) setReady(base avutil.Rational) error {
	t := s.target
	if s.ready = true; t.TimeBase.Num == 0 {
		t.TimeBase = base
	}
	s.setAspect(&t.Parameters)
	t.Aspect = t.SampleAspect
	if err := s.openFilter(); err != nil {
		return err
	}
	if err := s.setStereo(); err != nil {
		return err
	}
	if s.source != nil && s.source.Duration > 0 {
		t.Duration = avutil.RescaleTime(s.source.Duration, s.source.TimeBase, t.TimeBase)
	}
	return s.file.startIfReady()
}

// startIfReady writes the header if all streams are ready, and then the packets that wait.
func (f *outputFile) startIfReady() error {
	// The streams that copy packets are ready before the file opens.
	if f.hasHeader || !f.opened || slices.ContainsFunc(f.streams, func(s outputStream) bool { return !s.common().ready }) {
		return nil
	}
	if err := f.out.WriteHeader(f.muxerOptions()); err != nil {
		return fmt.Errorf("could not write header: %w", err)
	}
	f.hasHeader = true
	c := f.conversion
	c.log.Print(cmdutil.LogInfo, "Output #%d: %s, %s", f.index, f.format.Name, f.options.path)
	for _, stream := range f.streams {
		s := stream.common()
		c.log.Print(cmdutil.LogInfo, "  Stream %s: %s", s.name(), cmdutil.Describe(&s.target.Parameters))
	}
	if !c.needsDescription() {
		return f.begin()
	}
	// A receiver needs the description of all outputs before their first packets.
	if slices.ContainsFunc(c.outputs, func(f *outputFile) bool { return !f.hasHeader }) {
		return nil
	}
	if err := c.describeSession(); err != nil {
		return fmt.Errorf("writing the session description: %w", err)
	}
	for _, f := range c.outputs {
		if err := f.begin(); err != nil {
			return err
		}
	}
	return nil
}

// begin starts to write packets. The first packets are those that wait.
func (f *outputFile) begin() error {
	f.started = true
	return f.writeWaiting()
}

// muxerOptions returns the options for the file format.
func (f *outputFile) muxerOptions() map[string]string {
	selected := f.options.privateFor(&f.format.Descriptor, avformat.OutputOptionNames)
	// microseconds sets an option from an option of this command that has its value in seconds.
	microseconds := func(name, option string, standard float64) {
		if _, given := selected[name]; !given {
			selected[name] = strconv.FormatInt(int64(f.options.number(option, standard)*1e6), 10)
		}
	}
	microseconds("max_delay", "muxdelay", 0.7)
	if _, given := f.options.text("muxpreload"); given && f.format.HasOption("preload") {
		microseconds("preload", "muxpreload", 0)
	}
	return selected
}

// openFilter makes the filters from the option -bsf.
func (s *streamBase) openFilter() error {
	description, _ := s.options.text("bsf")
	if description == "" {
		return nil
	}
	filter, format, err := s.file.conversion.newFilter(description, s.target.Parameters, s.target.TimeBase)
	if err != nil {
		return fmt.Errorf("stream %s: %w", s.name(), err)
	}
	s.filter, s.from, s.to = filter, s.target.TimeBase, format.TimeBase
	s.target.Parameters, s.target.TimeBase = format.Parameters, format.TimeBase
	return nil
}

// setStereo applies the option -stereo3d to the format of the stream.
func (s *streamBase) setStereo() error {
	text, given := s.options.text("stereo3d")
	if !given {
		return nil
	}
	return fmt.Errorf("the option -stereo3d %s: %w", text, avutil.ErrUnsupported)
}

// writeWaiting writes the packets that came before the header, in the order of time.
func (f *outputFile) writeWaiting() error {
	for {
		var first *streamBase
		var time instant
		for _, stream := range f.streams {
			s := stream.common()
			if len(s.waiting) == 0 {
				continue
			}
			p := s.waiting[0]
			if p == nil || p.DTS == avutil.NoTimestamp {
				first = s
				break
			}
			if t := (instant{p.DTS, p.TimeBase}); first == nil || t.before(time) {
				first, time = s, t
			}
		}
		if first == nil {
			return nil
		}
		p := first.waiting[0]
		first.waiting = first.waiting[1:]
		if err := first.send(p); err != nil && err != errFinished {
			return err
		}
	}
}

// write gives a packet to the file. The packet waits if the file has no header yet.
//
// Parameters:
//   - p: the packet, or nil at the end of the stream. It belongs to the function.
//
// The error is errFinished if the stream needs no more packets.
func (s *streamBase) write(p *avcodec.Packet) error {
	if s.file.started {
		return s.send(p)
	}
	if p != nil {
		s.bytes += len(p.Data)
	}
	if s.waiting = append(s.waiting, p); len(s.waiting) > 128 && s.bytes > 50<<20 {
		return errors.New("too many packets wait for an output stream that has no data")
	}
	return nil
}

// send gives a packet to the bitstream filter, and then to the queue of the file.
//
// Parameters:
//   - p: the packet, or nil at the end of the stream. It belongs to the function.
//
// The error is errFinished if the stream needs no more packets.
func (s *streamBase) send(p *avcodec.Packet) error {
	if s.filter == nil {
		return s.submit(p)
	}
	if p != nil {
		defer p.Release()
		p.Rescale(p.TimeBase, s.from)
	}
	var writeErr error
	err := s.filter.Filter(p, func(p *avcodec.Packet) error {
		own := p.Take()
		own.TimeBase = s.to
		writeErr = s.submit(own)
		return writeErr
	})
	if writeErr != nil {
		return writeErr
	}
	if err == io.EOF {
		return cmp.Or(s.submit(nil), errFinished)
	}
	if err != nil {
		// The packet is probably damaged. The other packets can be good.
		s.file.out.Warn(fmt.Sprintf("stream %s: Error applying bitstream filters to a packet: %v", s.name(), err))
		if s.file.conversion.command.flag("xerror", false) {
			return err
		}
	}
	if p == nil {
		return s.submit(nil)
	}
	return nil
}

// submit gives a packet to the queue of the file, and writes the packets that are ready.
//
// Parameters:
//   - p: the packet, or nil at the end of the stream. It belongs to the function.
//
// The error is errFinished if the stream needs no more packets.
func (s *streamBase) submit(p *avcodec.Packet) error {
	f := s.file
	if f.finished || s.ended {
		if p != nil {
			p.Release()
		}
		return errFinished
	}
	s.ended = p == nil
	if f.packets == nil {
		if p == nil {
			return nil
		}
		return s.mux(p)
	}
	if p == nil {
		f.packets.finish(s.queue)
	} else {
		end := instant{p.PTS, p.TimeBase}
		if end.known() {
			end.time += p.Duration
		}
		if err := f.packets.send(s.queue, p, end); err != nil {
			s.ended = true
			return err
		}
	}
	for {
		p, index, err := f.packets.receive()
		switch err {
		case nil:
			if err := f.streams[index].common().mux(p); err != nil {
				return err
			}
		case errWait:
			return nil
		default:
			f.finished = true
			return err
		}
	}
}

// mux corrects the times of a packet and gives it to the muxer.
//
// Parameters:
//   - p: the packet. It belongs to the function.
func (s *streamBase) mux(p *avcodec.Packet) error {
	defer p.Release()
	f := s.file
	size := f.out.Writer.Size()
	if size == 0 {
		size = f.out.Writer.Tell()
	}
	if size >= f.limit {
		f.finished = true
		return errFinished
	}
	s.convertTimes(p)
	if !f.format.NoTimestamps {
		s.fixTimes(p)
	}
	s.last = p.DTS
	s.written++
	p.Stream = s.index
	if err := f.out.WritePacket(p); err != nil {
		return fmt.Errorf("stream %s: %w", s.name(), err)
	}
	return nil
}

// convertTimes converts the times of a packet to the time base of the file.
//
// Parameters:
//   - p: the packet.
func (s *streamBase) convertTimes(p *avcodec.Packet) {
	from, to := p.TimeBase, s.target.TimeBase
	if s.copied && s.target.Type == avcodec.Audio {
		unit := avutil.Rational{Num: 1, Den: s.target.SampleRate}
		p.DTS = s.rescaler.Rescale(p.DTS, from, s.target.SamplesIn(len(p.Data)), unit, to)
		p.PTS = p.DTS
	} else {
		p.PTS, p.DTS = avutil.RescaleTime(p.PTS, from, to), avutil.RescaleTime(p.DTS, from, to)
	}
	p.Duration, p.TimeBase = avutil.RescaleTime(p.Duration, from, to), to
}

// fixTimes changes the times that a file cannot have.
//
// Parameters:
//   - p: the packet with times in the time base of the file.
func (s *streamBase) fixTimes(p *avcodec.Packet) {
	warn := s.file.out.Warn
	if p.DTS != avutil.NoTimestamp && p.PTS != avutil.NoTimestamp && p.DTS > p.PTS {
		warn(fmt.Sprintf("Invalid DTS: %d PTS: %d, replacing by guess", p.DTS, p.PTS))
		low, high := p.PTS-1, p.DTS-1
		// The new time is between the two times, and after the last packet if possible.
		p.PTS = min(max(s.last, low), high) + 1
		p.DTS = p.PTS
	}
	if s.target.Type == avcodec.Data || p.DTS == avutil.NoTimestamp || s.last == avutil.NoTimestamp {
		return
	}
	next := s.last
	if !s.file.format.EqualTimes {
		next++
	}
	if p.DTS < next {
		if next-p.DTS > 2 || s.target.Type == avcodec.Video {
			warn(fmt.Sprintf("Non-monotonic DTS; previous: %d, current: %d; changing to %d. "+
				"This may result in incorrect timestamps in the output file.", s.last, p.DTS, next))
		}
		if p.PTS >= p.DTS {
			p.PTS = max(p.PTS, next)
		}
		p.DTS = next
	}
}

// close writes the data that the streams still have, completes the file and closes it.
//
// Parameters:
//   - failed: true if there was an error. Then the function does not make more messages about an incomplete file.
func (f *outputFile) close(failed bool) error {
	var err error
	if !failed {
		for _, s := range f.streams {
			if flushErr := s.flush(); flushErr != nil && flushErr != errFinished {
				err = errors.Join(err, flushErr)
			}
		}
	}
	for _, stream := range f.streams {
		stream.close()
		for _, p := range stream.common().waiting {
			if p != nil {
				p.Release()
			}
		}
	}
	if f.frames != nil {
		f.frames.release()
	}
	if f.packets != nil {
		f.packets.release()
	}
	closeErr := f.out.Close()
	f.cancel()
	if failed || err != nil {
		return errors.Join(err, closeErr)
	}
	if !f.started {
		return errors.Join(errors.New("nothing was written into output file, because at least one of its streams received no packets"), closeErr)
	}
	if !slices.ContainsFunc(f.streams, func(s outputStream) bool { return s.common().written > 0 }) {
		f.out.Warn("Output file is empty, nothing was encoded (check -ss / -t / -frames parameters if used)")
	}
	return closeErr
}
