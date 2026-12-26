// format lists of filters
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/formats.c in FFmpeg 9.1.

package avfilter

import (
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// List contains the values of a property that a filter supports, with the best one first. The two ends of a link
// share a list after the negotiation. An input and an output that must have the same value also share a list.
type List[T comparable] struct {
	values []T
	scope  scope
	merged *List[T] // The list that replaces this one, or nil.
}

// scope tells which values a list contains in addition to its elements.
type scope int

const (
	listed      scope = iota // Only the elements.
	knownValues              // All values. For channel layouts, the positions of the channels must be known.
	allValues                // All values.
)

// NewList makes a list.
//
// Parameters:
//   - values: the values, with the best one first.
func NewList[T comparable](values ...T) *List[T] { return &List[T]{values: slices.Clone(values)} }

// AnyRate returns a list with all sample rates.
func AnyRate() *List[int] { return &List[int]{scope: allValues} }

// AnyLayout returns a list with all channel layouts.
func AnyLayout() *List[avutil.ChannelLayout] {
	return &List[avutil.ChannelLayout]{scope: allValues}
}

// AnyKnownLayout returns a list with all channel layouts that have positions for the channels.
func AnyKnownLayout() *List[avutil.ChannelLayout] {
	return &List[avutil.ChannelLayout]{scope: knownValues}
}

// AnyPixelFormat returns a list with all pixel formats that satisfy a condition.
//
// Parameters:
//   - condition: the condition. If it is nil, the list has all formats.
func AnyPixelFormat(condition func(d *avutil.PixelDescriptor) bool) *List[avutil.PixelFormat] {
	l := &List[avutil.PixelFormat]{}
	for _, f := range avutil.PixelFormats() {
		if condition == nil || condition(f.Descriptor()) {
			l.values = append(l.values, f)
		}
	}
	return l
}

// PixelFormatsByName returns the pixel formats in a list.
//
// Parameters:
//   - names: the names with spaces between them. An unknown name is an error in the program.
func PixelFormatsByName(names string) (formats []avutil.PixelFormat) {
	for name := range strings.FieldsSeq(names) {
		format, err := avutil.ParsePixelFormat(name)
		if err != nil {
			panic(err)
		}
		formats = append(formats, format)
	}
	return formats
}

// AnySampleFormat returns a list with all sample formats.
func AnySampleFormat() *List[avutil.SampleFormat] { return NewList(avutil.SampleFormats()...) }

// resolve returns the list that is valid now.
func (l *List[T]) resolve() *List[T] {
	for l != nil && l.merged != nil {
		l = l.merged
	}
	return l
}

// Values returns the elements. It is empty if the list has all values.
func (l *List[T]) Values() []T { return l.resolve().values }

// Limit removes values from the list. All links that share the list lose these values.
//
// Parameters:
//   - keep: tells if a value stays in the list.
func (l *List[T]) Limit(keep func(v T) bool) {
	l = l.resolve()
	l.values = slices.DeleteFunc(slices.Clone(l.values), func(v T) bool { return !keep(v) })
	l.scope = listed
}

// single tells if the list has only one value.
func (l *List[T]) single() bool { return l.scope == listed && len(l.values) == 1 }

// keep makes the list contain only one value.
func (l *List[T]) keep(v T) { l.values, l.scope = []T{v}, listed }

// Formats contains the lists for one end of a link. A nil list shows that the filter did not decide yet. The
// graph then uses all values.
type Formats struct {
	SampleFormats *List[avutil.SampleFormat]
	Rates         *List[int]
	Layouts       *List[avutil.ChannelLayout]

	PixelFormats *List[avutil.PixelFormat]
	Spaces       *List[avutil.ColorSpace]
	Ranges       *List[avutil.ColorRange]
	Alphas       *List[avutil.AlphaMode]
	Locations    *List[avutil.ChromaLocation]
}

// SetCommon gives the inputs and outputs of a filter the same lists. It does not change lists that are not nil.
//
// Parameters:
//   - f: the lists. A nil list has no effect.
func (c *Context) SetCommon(f Formats) {
	for _, link := range c.Inputs {
		link.To.setMissing(f, link.Type)
	}
	for _, link := range c.Outputs {
		link.From.setMissing(f, link.Type)
	}
}

// setMissing copies lists to the fields that are nil.
//
// Parameters:
//   - f: the lists.
//   - t: the type of the link.
func (dst *Formats) setMissing(f Formats, t avutil.MediaType) {
	if t == avutil.MediaAudio {
		setIfNil(&dst.SampleFormats, f.SampleFormats)
		setIfNil(&dst.Rates, f.Rates)
		setIfNil(&dst.Layouts, f.Layouts)
		return
	}
	setIfNil(&dst.PixelFormats, f.PixelFormats)
	setIfNil(&dst.Spaces, f.Spaces)
	setIfNil(&dst.Ranges, f.Ranges)
	setIfNil(&dst.Alphas, f.Alphas)
	setIfNil(&dst.Locations, f.Locations)
}

// setIfNil changes a pointer that is nil.
func setIfNil[T any](dst **T, src *T) {
	if *dst == nil {
		*dst = src
	}
}

// AnyVideo returns lists with all values of the video properties. Hardware formats are included.
func AnyVideo() Formats {
	return Formats{
		PixelFormats: AnyPixelFormat(nil), Spaces: AnySpace(), Ranges: AnyRange(), Alphas: AnyAlpha(), Locations: AnyLocation(),
	}
}

// AnyAudio returns lists with all values of the audio properties.
func AnyAudio() Formats {
	return Formats{SampleFormats: AnySampleFormat(), Rates: AnyRate(), Layouts: AnyLayout()}
}

// AnySpace returns a list with all color spaces.
func AnySpace() *List[avutil.ColorSpace] { return withDefault(avutil.ColorSpaces()) }

// AnyRange returns a list with all color ranges.
func AnyRange() *List[avutil.ColorRange] {
	return NewList(avutil.RangeUnknown, avutil.RangeLimited, avutil.RangeFull)
}

// AnyAlpha returns a list with all alpha modes.
func AnyAlpha() *List[avutil.AlphaMode] {
	return NewList(avutil.AlphaUnspecified, avutil.AlphaPremultiplied, avutil.AlphaStraight)
}

// AnyLocation returns a list with all positions of the chroma samples.
func AnyLocation() *List[avutil.ChromaLocation] {
	l := &List[avutil.ChromaLocation]{}
	for v := avutil.ChromaUnspecified; v <= avutil.ChromaBottom; v++ {
		l.values = append(l.values, v)
	}
	return l
}

// withDefault returns a list with the zero value first.
//
// Parameters:
//   - values: the values.
func withDefault[T comparable](values []T) *List[T] {
	var zero T
	l := NewList(zero)
	for _, v := range values {
		if v != zero {
			l.values = append(l.values, v)
		}
	}
	return l
}

// replace makes two lists use the same values.
//
// Parameters:
//   - a, b: the lists.
//   - values, scope: the new contents.
func replace[T comparable](a, b *List[T], values []T, scope scope) {
	a.values, a.scope = values, scope
	b.merged, b.values = a, nil
}

// intersection returns the values that are in both lists. The order is the order of the first list.
func intersection[T comparable](a, b *List[T]) ([]T, scope) {
	switch {
	case a.scope != listed && b.scope != listed:
		return nil, min(a.scope, b.scope)
	case a.scope != listed:
		return b.values, listed
	case b.scope != listed:
		return a.values, listed
	}
	var common []T
	for _, v := range a.values {
		if slices.Contains(b.values, v) {
			common = append(common, v)
		}
	}
	return common, listed
}

// pixelIntersection is [intersection] for pixel formats. The result is empty if the lists have color or alpha
// formats, but the common formats do not. Then a conversion keeps more information.
func pixelIntersection(a, b *List[avutil.PixelFormat]) ([]avutil.PixelFormat, scope) {
	common, scope := intersection(a, b)
	color := func(f avutil.PixelFormat) bool { return f.Descriptor().Components > 1 }
	alpha := func(f avutil.PixelFormat) bool { return f.Descriptor().HasAlpha() }
	for _, property := range []func(avutil.PixelFormat) bool{color, alpha} {
		if slices.ContainsFunc(a.values, property) && slices.ContainsFunc(b.values, property) && !slices.ContainsFunc(common, property) {
			return nil, listed
		}
	}
	return common, scope
}

// layoutIntersection is [intersection] for channel layouts. A layout without positions agrees with each layout
// that has the same number of channels.
func layoutIntersection(a, b *List[avutil.ChannelLayout]) ([]avutil.ChannelLayout, scope) {
	if a.scope != listed && b.scope != listed {
		return nil, min(a.scope, b.scope)
	}
	known := func(l avutil.ChannelLayout) bool { return l.Mask != 0 }
	if a.scope < b.scope {
		a, b = b, a
	}
	if a.scope == allValues {
		return b.values, listed
	}
	if a.scope == knownValues {
		return slices.DeleteFunc(slices.Clone(b.values), func(l avutil.ChannelLayout) bool { return !known(l) }), listed
	}
	var common []avutil.ChannelLayout
	for _, l := range a.values {
		if known(l) && slices.Contains(b.values, l) {
			common = append(common, l)
		}
	}
	for _, pair := range [][2]*List[avutil.ChannelLayout]{{a, b}, {b, a}} {
		for _, l := range pair[0].values {
			if known(l) && !slices.Contains(common, l) && slices.Contains(pair[1].values, avutil.ChannelLayout{Channels: l.Channels}) {
				common = append(common, l)
			}
		}
	}
	for _, l := range a.values {
		if !known(l) && slices.Contains(b.values, l) {
			common = append(common, l)
		}
	}
	return common, listed
}
