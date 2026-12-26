// The muxer that writes the same streams to several outputs
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavformat/tee.c and libavformat/tee_common.c in FFmpeg 9.1.

// Package tee writes the same streams to several outputs, which can have different formats. The address is a list of the outputs, such
// as "a.mkv|[f=mpegts]udp://10.0.1.255:1234/".
package tee

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/fifo" // The option use_fifo needs it.
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "tee", LongName: "Multiple muxer tee", Options: avformat.OptionNames(new(queueOptions).read)},
		NoFile:     true, NegativeTimes: true, New: newMuxer,
	})
}

// queueOptions tells if an output has a queue. Refer to the package fifo.
type queueOptions struct {
	queue   bool
	private map[string]string // The options of the queue.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (q *queueOptions) read(o *avutil.Options) {
	q.queue, q.private = o.Bool("use_fifo", q.queue), o.Pairs("fifo_options")
}

// branch is one of the outputs.
type branch struct {
	queueOptions
	address   string
	inner     *avformat.Output // It is nil if the output is closed.
	positions []int            // The position of each stream in the output, or -1.
	filters   []filter         // One entry for each stream of the output.
	optional  bool             // The program continues without this output after an error.
}

// filter is the bitstream filter for a stream.
type filter struct {
	avcodec.BitstreamFilter // It is nil if the packets do not change.
	base                    avutil.Rational
}

// muxer writes the packets to all outputs.
type muxer struct {
	queueOptions
	out      *avformat.Output
	branches []*branch
	open     int // The number of outputs that are open.
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out}
	m.queueOptions.read(options)
	return m, options.Err()
}

// WriteHeader implements [avformat.Muxer]. It opens all outputs.
func (m *muxer) WriteHeader() error {
	for rest := m.out.Address; rest != ""; {
		b := &branch{queueOptions: m.queueOptions}
		b.address, rest = avutil.NextToken(rest, "|")
		rest = strings.TrimPrefix(rest, "|")
		m.branches = append(m.branches, b)
	}
	m.open = len(m.branches)
	for i, b := range m.branches {
		if err := b.start(m.out); err != nil {
			if err = m.fail(i, fmt.Errorf("slave '%s': %w", b.address, err)); err != nil {
				for _, other := range m.branches {
					other.close() // The first error is more important.
				}
				return err
			}
		}
	}
	for i := range m.out.Streams {
		used := false
		for _, b := range m.branches {
			used = used || b.inner != nil && b.positions[i] >= 0
		}
		if !used {
			m.out.Warn(fmt.Sprintf("Input stream #%d is not mapped to any slave.", i))
		}
	}
	return nil
}

// fail closes an output after an error. The result is nil if the program can continue with the other outputs.
//
// Parameters:
//   - index: the position of the output.
//   - err: the error.
func (m *muxer) fail(index int, err error) error {
	b := m.branches[index]
	b.close()
	m.open--
	switch {
	case m.open == 0:
		return fmt.Errorf("all tee outputs failed: %w", err)
	case !b.optional:
		return fmt.Errorf("slave muxer #%d failed, aborting: %w", index, err)
	}
	m.out.Warn(fmt.Sprintf("Slave muxer #%d failed: %v, continuing with %d/%d slaves.", index, err, m.open, len(m.branches)))
	return nil
}

// parseOptions reads the options before the address, such as "[f=mpegts:select=v]".
//
// Parameters:
//   - text: the options and the address.
func parseOptions(text string) (options avutil.Dict, address string, err error) {
	rest, found := strings.CutPrefix(text, "[")
	if !found {
		return options, text, nil
	}
	if address, empty := strings.CutPrefix(rest, "]"); empty {
		return options, address, nil
	}
	for {
		key, value, found := strings.Cut(rest, "=")
		if key = strings.TrimSpace(key); !found || key == "" || strings.ContainsAny(key, ":]") {
			return options, "", fmt.Errorf("no option found near %q", rest)
		}
		value, rest = avutil.NextToken(value, ":]")
		if rest == "" {
			return options, "", fmt.Errorf("unterminated slave options in %q", text)
		}
		options.Set(key, value)
		if rest[0] == ']' {
			return options, rest[1:], nil
		}
		rest = rest[1:]
	}
}

// start opens the output and writes its header.
//
// Parameters:
//   - out: the output with all streams.
func (b *branch) start(out *avformat.Output) error {
	given, address, err := parseOptions(b.address)
	if err != nil {
		return err
	}
	options := map[string]string{}
	_, hasFormat := given.Get("f")
	take := func(name string) string {
		value, _ := given.Get(name)
		given.Delete(name)
		return value
	}
	format, selected := take("f"), take("select")
	if err := b.readPolicy(take); err != nil {
		return err
	}
	var filters [][2]string
	for name, value := range given.All() {
		if len(name) >= len("bsfs") && strings.EqualFold(name[:len("bsfs")], "bsfs") {
			filters = append(filters, [2]string{name[len("bsfs"):], value})
		} else {
			options[name] = value
		}
	}
	if b.queue {
		options, format = b.queueFor(options, format), "fifo"
		hasFormat = true
	}
	var descriptor *avformat.MuxerDescriptor
	if hasFormat {
		descriptor, err = avformat.MuxerByName(format)
	} else {
		descriptor, err = avformat.GuessMuxer(address)
	}
	if err != nil {
		return err
	}
	keep, err := parseSelection(out, selected)
	if err != nil {
		return err
	}
	inner, positions := out.Mirror(descriptor, keep)
	inner.InOrder = false
	if _, given := options["max_delay"]; !given {
		options["max_delay"] = "-1" // As in FFmpeg, this option of the tee output has no effect.
	}
	if err := out.OpenNested(inner, address, options); err != nil {
		return err
	}
	b.inner, b.positions = inner, positions
	return b.addFilters(out, filters)
}

// readPolicy reads the options that tell how the muxer operates this output.
//
// Parameters:
//   - take: returns the value of an option, or an empty text, and removes the option.
func (b *branch) readPolicy(take func(name string) string) error {
	switch policy := strings.ToLower(take("onfail")); policy {
	case "", "abort":
	case "ignore":
		b.optional = true
	default:
		return errors.New("invalid onfail option value, valid options are 'abort' and 'ignore'")
	}
	own := map[string]string{}
	for _, name := range []string{"use_fifo", "fifo_options"} {
		if value := take(name); value != "" {
			own[name] = value
		}
	}
	options, usual := avutil.NewOptions(own), b.private
	b.queueOptions.read(options)
	for name, value := range usual {
		if _, given := b.private[name]; !given {
			b.private[name] = value
		}
	}
	return options.Err()
}

// queueFor returns the options for a queue before the output.
//
// Parameters:
//   - options: the options of the output.
//   - format: the format of the output. It can be empty.
func (b *branch) queueFor(options map[string]string, format string) map[string]string {
	own := map[string]string{}
	for name, value := range b.private {
		own[name] = value
	}
	if len(options) > 0 {
		own["format_opts"] = avutil.JoinPairs(options, "=", ":")
	}
	if format != "" {
		own["fifo_format"] = format
	}
	return own
}

// parseSelection returns the function that tells if an output has a stream.
//
// Parameters:
//   - out: the output with all streams.
//   - text: the stream specifiers with commas between them. If it is empty, the output has all streams.
func parseSelection(out *avformat.Output, text string) (func(s *avformat.Stream) bool, error) {
	if text == "" {
		return nil, nil
	}
	var specifiers []cmdutil.StreamSpecifier
	for part := range strings.SplitSeq(text, ",") {
		if part == "" {
			continue
		}
		specifier, err := parseSpecifier(part)
		if err != nil {
			return nil, err
		}
		specifiers = append(specifiers, specifier)
	}
	return func(s *avformat.Stream) bool {
		for i := range specifiers {
			if specifiers[i].Matches(&out.Contents, s.Index) {
				return true
			}
		}
		return false
	}, nil
}

// parseSpecifier reads a stream specifier. No text can be after it.
//
// Parameters:
//   - text: the specifier.
func parseSpecifier(text string) (cmdutil.StreamSpecifier, error) {
	specifier, rest, err := cmdutil.ParseSpecifier(text)
	if err == nil && rest != "" {
		err = fmt.Errorf("%q is after the end of the specifier", rest)
	}
	if err != nil {
		err = fmt.Errorf("invalid stream specifier '%s': %w", text, err)
	}
	return specifier, err
}

// addFilters makes the bitstream filters from the options that start with "bsfs".
//
// Parameters:
//   - out: the output with all streams.
//   - given: the end of the name of each option, which is empty or a slash and a stream specifier, and its value.
func (b *branch) addFilters(out *avformat.Output, given [][2]string) error {
	descriptions := make([]string, len(b.inner.Streams))
	for _, option := range given {
		text, found := strings.CutPrefix(option[0], "/")
		if !found && text != "" {
			return fmt.Errorf("specifier separator in 'bsfs%s' is '%c', but only the character '/' is allowed", text, text[0])
		}
		specifier, err := parseSpecifier(text)
		if err != nil {
			return err
		}
		for i := range b.inner.Streams {
			if !specifier.Matches(&b.inner.Contents, i) {
				continue
			}
			if descriptions[i] != "" {
				out.Warn(fmt.Sprintf("Duplicate bsfs specification associated to stream %d of slave output '%s', filters will be ignored", i, b.inner.Address))
				continue
			}
			descriptions[i] = option[1]
		}
	}
	b.filters = make([]filter, len(b.inner.Streams))
	for i, position := range b.positions {
		if position < 0 {
			continue
		}
		s, f := out.Streams[i], &b.filters[position]
		f.base = s.TimeBase
		if descriptions[position] == "" {
			continue
		}
		format := avcodec.BitstreamFormat{Parameters: s.Parameters, TimeBase: s.TimeBase, Info: func(string) {}, Warn: out.Warn}
		var err error
		if f.BitstreamFilter, err = avcodec.ParseBitstreamFilters(descriptions[position], &format); err != nil {
			return fmt.Errorf("the bitstream filters '%s' for stream %d: %w", descriptions[position], position, err)
		}
		f.base = format.TimeBase
	}
	return nil
}

// write writes a packet to the output.
//
// Parameters:
//   - p: the packet. It does not change.
func (b *branch) write(p *avcodec.Packet) error {
	position := b.positions[p.Stream]
	if position < 0 {
		return nil
	}
	f := b.filters[position]
	if f.BitstreamFilter == nil {
		return avformat.Forward(b.inner, position, p, f.base)
	}
	shared := p.Share()
	defer shared.Release()
	return f.Filter(shared, func(p *avcodec.Packet) error { return avformat.Forward(b.inner, position, p, f.base) })
}

// close completes the output and closes it.
func (b *branch) close() error {
	if b.inner == nil {
		return nil
	}
	err := b.inner.Close()
	b.inner = nil
	return err
}

// each does an operation for each open output, and returns the first error after which the program cannot continue.
//
// Parameters:
//   - operation: the operation.
func (m *muxer) each(operation func(b *branch) error) error {
	var first error
	for i, b := range m.branches {
		if b.inner == nil {
			continue
		}
		if err := operation(b); err != nil {
			if err = m.fail(i, err); first == nil {
				first = err
			}
		}
	}
	return first
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	return m.each(func(b *branch) error { return b.write(p) })
}

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error {
	return m.each(func(b *branch) error { return b.inner.FlushPackets() })
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error { return m.each((*branch).close) }
