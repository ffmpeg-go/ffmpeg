// Filters for encoded streams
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

// Ported to Go from libavcodec/bsf.c, libavcodec/bitstream_filters.c and libavcodec/bsf.h in FFmpeg 9.1.

package avcodec

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// BitstreamFilter changes packets without a decoder.
type BitstreamFilter interface {
	// Filter changes one packet and calls emit for each complete packet.
	//
	// Parameters:
	//   - p: the packet. The function can move or change its contents. It is nil at the end of the stream.
	//   - emit: gets the packets. A packet is valid only until emit returns, but emit can move its contents.
	//
	// The error is [io.EOF] if the filter does not need more packets. Then its last packets are already complete.
	Filter(p *Packet, emit func(*Packet) error) error
}

// Flusher is a bitstream filter that keeps data from earlier packets.
type Flusher interface {
	// Flush discards the data. The program calls it when it goes to a different time.
	Flush()
}

// BitstreamFormat describes the packets at the input or the output of a bitstream filter.
type BitstreamFormat struct {
	Parameters
	TimeBase avutil.Rational

	// These functions get the messages of a filter. The program can set them. A filter always gets functions that are not
	// nil.
	Info, Warn func(text string)
}

// BitstreamFilterDescriptor describes a bitstream filter.
type BitstreamFilterDescriptor struct {
	Name    string
	Codecs  []ID     // The codecs that the filter supports. It is empty if the filter supports all codecs.
	Options []string // The names of the options. The first one is for a value without a name.

	// New makes a filter. The function changes format from the format of the input to the format of the output. It must not
	// change the bytes of the slices.
	New func(format *BitstreamFormat, options *avutil.Options) (BitstreamFilter, error)
}

// Supports tells if the filter can operate on a codec.
//
// Parameters:
//   - id: the codec.
func (d *BitstreamFilterDescriptor) Supports(id ID) bool {
	return len(d.Codecs) == 0 || slices.Contains(d.Codecs, id)
}

var bitstreamFilters registry.Registry[BitstreamFilterDescriptor]

// RegisterBitstreamFilter adds a bitstream filter. Call it only from an init function.
func RegisterBitstreamFilter(d *BitstreamFilterDescriptor) { bitstreamFilters.Add(d.Name, d) }

// BitstreamFilters returns all bitstream filters in the order of their names.
func BitstreamFilters() iter.Seq[*BitstreamFilterDescriptor] { return bitstreamFilters.All() }

// BitstreamFilterByName returns the bitstream filter with a name.
func BitstreamFilterByName(name string) (*BitstreamFilterDescriptor, error) {
	if d := bitstreamFilters.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown bitstream filter %q", name)
}

// NewBitstreamFilter makes one bitstream filter.
//
// Parameters:
//   - name: the name of the filter.
//   - format: the format of the input. The function changes it to the format of the output.
//   - options: the options of the filter. The map can be nil.
func NewBitstreamFilter(name string, format *BitstreamFormat, options map[string]string) (BitstreamFilter, error) {
	d, err := BitstreamFilterByName(name)
	if err != nil {
		return nil, err
	}
	if !d.Supports(format.ID) {
		return nil, fmt.Errorf("the bitstream filter %s does not support the codec %s; it supports %v", name, format.ID, d.Codecs)
	}
	values := avutil.NewOptions(options)
	info, warn := format.Info, format.Warn
	format.Info, format.Warn = named(name, info), named(name, warn)
	f, err := d.New(format, values)
	format.Info, format.Warn = info, warn
	// A bad option is frequently the cause of the other error. Thus report it first.
	if optionErr := values.Err(); optionErr != nil {
		err = optionErr
	}
	if err != nil {
		return nil, fmt.Errorf("bitstream filter %s: %w", name, err)
	}
	return f, nil
}

// named returns a function that adds the name of a filter to each message.
//
// Parameters:
//   - name: the name.
//   - log: gets the messages. If it is nil, the result does nothing.
func named(name string, log func(text string)) func(text string) {
	if log == nil {
		return func(string) {}
	}
	return func(text string) { log("[" + name + "] " + text) }
}

// ParseBitstreamFilters makes a list of bitstream filters from its description.
//
// Parameters:
//   - description: the filters, such as "chomp,noise=amount=2:dropamount=3".
//   - format: the format of the input. The function changes it to the format of the output.
func ParseBitstreamFilters(description string, format *BitstreamFormat) (BitstreamFilter, error) {
	var chain filterChain
	for rest := description; ; {
		part, after := avutil.NextToken(rest, ",")
		name, text, _ := strings.Cut(part, "=")
		if name == "" {
			return nil, fmt.Errorf("the list of bitstream filters %q has an empty name", description)
		}
		d, err := BitstreamFilterByName(name)
		if err != nil {
			return nil, err
		}
		options, err := avutil.ParseOptionList(text, d.Options[:min(len(d.Options), 1)], func(name string) string { return name })
		if err != nil {
			return nil, fmt.Errorf("bitstream filter %s: %w", name, err)
		}
		f, err := NewBitstreamFilter(name, format, options)
		if err != nil {
			return nil, err
		}
		chain = append(chain, f)
		if after == "" {
			break
		}
		rest = after[1:]
	}
	if len(chain) == 1 {
		return chain[0], nil
	}
	return chain, nil
}

// filterChain sends the packets through several filters.
type filterChain []BitstreamFilter

// Filter implements [BitstreamFilter].
func (c filterChain) Filter(p *Packet, emit func(*Packet) error) error {
	if len(c) == 0 {
		if p == nil {
			return nil
		}
		return emit(p)
	}
	err := c[0].Filter(p, func(p *Packet) error { return c[1:].Filter(p, emit) })
	if p == nil || err == io.EOF {
		// The next filters can have packets that wait for the end of the stream. They also send them if there was an error.
		if endErr := c[1:].Filter(nil, emit); err == nil || err == io.EOF {
			err = cmp.Or(endErr, err)
		}
	}
	return err
}

// Flush implements [Flusher].
func (c filterChain) Flush() {
	for _, f := range c {
		FlushFilter(f)
	}
}

// FlushFilter discards the data that a filter keeps from earlier packets.
//
// Parameters:
//   - f: the filter.
func FlushFilter(f BitstreamFilter) {
	if flusher, ok := f.(Flusher); ok {
		flusher.Flush()
	}
}

// PacketFilter is a bitstream filter that makes a maximum of one packet from each packet. The function changes the packet.
// It returns the error [ErrDropped] to remove the packet.
type PacketFilter func(p *Packet) error

// ErrDropped tells [PacketFilter] to remove a packet from the stream.
var ErrDropped = errors.New("the filter removes the packet")

// Filter implements [BitstreamFilter].
func (f PacketFilter) Filter(p *Packet, emit func(*Packet) error) error {
	if p == nil {
		return nil
	}
	switch err := f(p); err {
	case nil:
		return emit(p)
	case ErrDropped:
		return nil
	default:
		return err
	}
}
