// Bitstream filters that read and write headers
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

// Ported to Go from libavcodec/cbs_bsf.c, libavcodec/bsf/trace_headers.c and libavcodec/bsf/filter_units.c in FFmpeg 9.1.

package cbs

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	supported := []avcodec.ID{
		avcodec.APV, avcodec.AV1, avcodec.H264, avcodec.HEVC, avcodec.VVC, avcodec.LCEVC, avcodec.MJPEG, avcodec.MPEG2Video,
		avcodec.VP8, avcodec.VP9,
	}
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{Name: "trace_headers", Codecs: supported, New: newTracer})
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "filter_units", Codecs: supported, Options: []string{"pass_types", "remove_types", "discard", "discard_flags"},
		New: newUnitFilter,
	})
}

// Update changes the units of a packet for [NewFilter]. It returns the new list of units.
//
// Parameters:
//   - units: the units.
//   - p: the packet, or nil if the units are from a global header.
type Update func(units []Unit, p *avcodec.Packet) ([]Unit, error)

// NewFilter makes a bitstream filter that reads each packet, changes its units, and writes it again. It also changes the
// global header.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
//   - update: changes the units.
func NewFilter(format *avcodec.BitstreamFormat, update Update) (avcodec.BitstreamFilter, error) {
	// The two directions keep different headers, because the filter can change them.
	input, err := NewStream(format.ID)
	if err != nil {
		return nil, err
	}
	output, _ := NewStream(format.ID)
	change := func(data []byte, header bool, p *avcodec.Packet) ([]byte, error) {
		units, err := input.Read(data, header)
		if err != nil {
			return nil, err
		}
		if len(units) == 0 && !header {
			return nil, fmt.Errorf("the packet has no units: %w", avutil.ErrInvalidData)
		}
		if units, err = update(units, p); err != nil {
			return nil, err
		}
		return output.Write(units)
	}
	if len(format.Extradata) > 0 {
		if format.Extradata, err = change(format.Extradata, true, nil); err != nil {
			return nil, fmt.Errorf("the global header: %w", err)
		}
	}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		if data := p.SideData.Get(avcodec.SideNewExtradata); data != nil {
			header, err := change(data, true, nil)
			if err != nil {
				return fmt.Errorf("the new global header: %w", err)
			}
			p.SideData.Set(avcodec.SideNewExtradata, header)
		}
		data, err := change(p.Data, false, p)
		if err == nil {
			p.SetBuffer(nil, data)
		}
		return err
	}), nil
}

// Element tells a filter what to do with a part of the stream.
type Element int

// These are the values of [Element].
const (
	Pass Element = iota
	Insert
	Remove
	Extract
)

// ElementOption reads an option that selects the change to a part of the stream.
//
// Parameters:
//   - options: the options.
//   - name: the name of the option.
//   - more: extra values. A filter that supports it gives [Extract].
func ElementOption(options *avutil.Options, name string, more ...Element) Element {
	values := map[string]Element{"pass": Pass, "insert": Insert, "remove": Remove}
	if slices.Contains(more, Extract) {
		values["extract"] = Extract
	}
	return avutil.Choice(options, name, Pass, values)
}

// newTracer makes the filter trace_headers. It shows all elements of the headers and does not change the packets.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newTracer(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	s, err := NewStream(format.ID)
	if err != nil {
		return nil, err
	}
	s.Log = format.Info
	if len(format.Extradata) > 0 {
		s.Log("Extradata")
		if _, err := s.Read(format.Extradata, true); err != nil {
			return nil, err
		}
	}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		s.Log(describe(p))
		if data := p.SideData.Get(avcodec.SideNewExtradata); data != nil {
			s.Log("Side data:")
			if _, err := s.Read(data, true); err != nil {
				return err
			}
			s.Log("Payload:")
		}
		_, err := s.Read(p.Data, false)
		return err
	}), nil
}

// describe returns the line about a packet for the filter trace_headers.
//
// Parameters:
//   - p: the packet.
func describe(p *avcodec.Packet) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Packet: %d bytes", len(p.Data))
	if p.Key {
		text.WriteString(", key frame")
	}
	if p.Corrupt {
		text.WriteString(", corrupt")
	}
	for _, time := range []struct {
		name  string
		value int64
	}{{"pts", p.PTS}, {"dts", p.DTS}} {
		if time.value == avutil.NoTimestamp {
			text.WriteString(", no " + time.name)
		} else {
			fmt.Fprintf(&text, ", %s %d", time.name, time.value)
		}
	}
	if p.Duration > 0 {
		fmt.Fprintf(&text, ", duration %d", p.Duration)
	}
	return text.String() + "."
}

// discardFlags contains the values of the option discard_flags of the filter filter_units.
type discardFlags int

// keepOthers keeps the units that are not part of a picture.
const keepOthers discardFlags = 1

// newUnitFilter makes the filter filter_units. It removes units from the packets.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newUnitFilter(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	pass, remove := options.String("pass_types", ""), options.String("remove_types", "")
	level := avutil.Choice(options, "discard", avcodec.DiscardNone, map[string]avcodec.Discard{
		"none": avcodec.DiscardNone, "default": avcodec.DiscardDefault, "nonref": avcodec.DiscardUnreferenced,
		"bidir": avcodec.DiscardBidirectional, "nonintra": avcodec.DiscardNonIntra, "nonkey": avcodec.DiscardNonKey,
		"all": avcodec.DiscardAll,
	})
	flags := avutil.Flags(options, "discard_flags", discardFlags(0), map[string]discardFlags{"keep_non_vcl": keepOthers})
	if pass != "" && remove != "" {
		return nil, errors.New("use only one of the options pass_types and remove_types")
	}
	if pass == "" && remove == "" && level == avcodec.DiscardNone {
		return avcodec.PacketFilter(func(*avcodec.Packet) error { return nil }), nil
	}
	types, err := parseTypes(pass + remove)
	if err != nil {
		return nil, err
	}
	s, err := NewStream(format.ID)
	if err != nil {
		return nil, err
	}
	if level == avcodec.DiscardNone {
		s.Types = []int{} // The elements are not necessary.
	}
	if len(format.Extradata) > 0 {
		// An error is not important, because this only gives the header its usual form.
		if units, err := s.Read(format.Extradata, true); err == nil {
			if header, err := s.Write(units); err == nil {
				format.Extradata = header
			}
		}
	}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		units, err := s.Read(p.Data, false)
		if err != nil {
			return err
		}
		units = s.discard(units, level, flags)
		if pass+remove != "" {
			units = slices.DeleteFunc(units, func(u Unit) bool { return slices.Contains(types, u.Type) == (remove != "") })
		}
		if len(units) == 0 {
			return avcodec.ErrDropped
		}
		data, err := s.Write(units)
		if err == nil {
			p.SetBuffer(nil, data)
		}
		return err
	}), nil
}

// discard removes the units of pictures that are not necessary.
//
// Parameters:
//   - units: the units.
//   - level: the pictures that are not necessary.
//   - flags: the options.
func (s *Stream) discard(units []Unit, level avcodec.Discard, flags discardFlags) []Unit {
	d, ok := s.Codec.(Discarder)
	if !ok {
		return units
	}
	count := len(units)
	units = slices.DeleteFunc(units, func(u Unit) bool { return d.Discards(&u, level) })
	if len(units) < count && flags&keepOthers == 0 {
		return nil
	}
	return units
}

// parseTypes reads a list of the types of units, such as "1-5|7".
//
// Parameters:
//   - text: the list.
func parseTypes(text string) (types []int, err error) {
	if text == "" {
		return nil, nil
	}
	for part := range strings.SplitSeq(text, "|") {
		first, last, isRange := strings.Cut(part, "-")
		low, err := strconv.ParseUint(strings.TrimSpace(first), 0, 8)
		if err != nil {
			return nil, fmt.Errorf("the types of units %q are not correct", text)
		}
		high := low
		if isRange {
			if high, err = strconv.ParseUint(strings.TrimSpace(last), 0, 8); err != nil {
				return nil, fmt.Errorf("the types of units %q are not correct", text)
			}
		}
		for ; low <= high; low++ {
			types = append(types, int(low))
		}
	}
	return types, nil
}
