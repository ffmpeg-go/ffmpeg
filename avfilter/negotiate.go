// format negotiation
// Copyright (c) 2008 Vitor Sessak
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

// Ported to Go from libavfilter/avfiltergraph.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// property is a format property that the two ends of a link must have in common.
type property interface {
	// converter returns the name of the filter that changes the property.
	converter() string
	// state tells if both ends of a link have a list, and if they share it.
	state(l *Link) (ready, shared bool)
	// compatible tells if the lists of the two ends have a common value.
	compatible(l *Link) bool
	// merge makes the two ends share a list. The result is false if they have no common value.
	merge(l *Link) bool
	// reduce copies the value of an input to the outputs, if they support it. The result is true if a list
	// became shorter.
	reduce(c *Context) bool
	// describe returns the name of the property and the lists of a link.
	describe(l *Link) string
}

// listProperty is a [property] with values of type T.
type listProperty[T comparable] struct {
	name      string
	filter    string // The conversion filter.
	media     avutil.MediaType
	lists     func(f *Formats) **List[T]
	intersect func(a, b *List[T]) ([]T, scope)
}

func (p listProperty[T]) converter() string { return p.filter }

// ends returns the lists of the two ends of a link.
func (p listProperty[T]) ends(l *Link) (from, to *List[T]) {
	return (*p.lists(&l.From)).resolve(), (*p.lists(&l.To)).resolve()
}

func (p listProperty[T]) state(l *Link) (ready, shared bool) {
	from, to := p.ends(l)
	return from != nil && to != nil, from == to
}

func (p listProperty[T]) compatible(l *Link) bool {
	values, scope := p.intersect(p.ends(l))
	return scope != listed || len(values) > 0
}

func (p listProperty[T]) merge(l *Link) bool {
	from, to := p.ends(l)
	if from == to {
		return true
	}
	values, scope := p.intersect(from, to)
	if scope == listed && len(values) == 0 {
		return false
	}
	replace(from, to, values, scope)
	return true
}

func (p listProperty[T]) reduce(c *Context) bool {
	reduced := false
	for _, in := range c.Inputs {
		_, to := p.ends(in)
		if in.Type != p.media || !to.single() {
			continue
		}
		v := to.values[0]
		for _, out := range c.Outputs {
			from, _ := p.ends(out)
			if out.Type != p.media || from.single() {
				continue
			}
			supported := slices.Contains(from.values, v)
			if from.scope != listed {
				values, _ := p.intersect(from, NewList(v))
				supported = len(values) > 0
			}
			if supported {
				from.keep(v)
				reduced = true
			}
		}
	}
	return reduced
}

// layoutProperty is the property for the channel layouts.
type layoutProperty struct {
	listProperty[avutil.ChannelLayout]
}

// compatible is [listProperty.compatible]. As in FFmpeg, it also merges the lists if one of them has all layouts. Thus the
// first input of a filter usually selects the layout, although the input needs a conversion of a different property.
func (p layoutProperty) compatible(l *Link) bool {
	if from, to := p.ends(l); from.scope != listed || to.scope != listed {
		return p.merge(l)
	}
	return p.listProperty.compatible(l)
}

func (p listProperty[T]) describe(l *Link) string {
	from, to := p.ends(l)
	text := func(list *List[T]) string {
		if list.scope != listed {
			return "all"
		}
		return strings.Trim(fmt.Sprint(list.values), "[]")
	}
	return fmt.Sprintf("%s: %s supports %s; %s supports %s", p.name, l.Src.Name, text(from), l.Dst.Name, text(to))
}

var (
	audioProperties = []property{
		layoutProperty{listProperty[avutil.ChannelLayout]{"channel layouts", "aresample", avutil.MediaAudio,
			func(f *Formats) **List[avutil.ChannelLayout] { return &f.Layouts }, layoutIntersection}},
		listProperty[int]{"sample rates", "aresample", avutil.MediaAudio,
			func(f *Formats) **List[int] { return &f.Rates }, intersection[int]},
		listProperty[avutil.SampleFormat]{"sample formats", "aresample", avutil.MediaAudio,
			func(f *Formats) **List[avutil.SampleFormat] { return &f.SampleFormats }, intersection[avutil.SampleFormat]},
	}
	videoProperties = []property{
		listProperty[avutil.PixelFormat]{"pixel formats", "scale", avutil.MediaVideo,
			func(f *Formats) **List[avutil.PixelFormat] { return &f.PixelFormats }, pixelIntersection},
		listProperty[avutil.ColorSpace]{"color spaces", "scale", avutil.MediaVideo,
			func(f *Formats) **List[avutil.ColorSpace] { return &f.Spaces }, intersection[avutil.ColorSpace]},
		listProperty[avutil.ColorRange]{"color ranges", "scale", avutil.MediaVideo,
			func(f *Formats) **List[avutil.ColorRange] { return &f.Ranges }, intersection[avutil.ColorRange]},
		listProperty[avutil.AlphaMode]{"alpha modes", "premultiply_dynamic", avutil.MediaVideo,
			func(f *Formats) **List[avutil.AlphaMode] { return &f.Alphas }, intersection[avutil.AlphaMode]},
		listProperty[avutil.ChromaLocation]{"chroma locations", "scale", avutil.MediaVideo,
			func(f *Formats) **List[avutil.ChromaLocation] { return &f.Locations }, intersection[avutil.ChromaLocation]},
	}
)

// properties returns the properties of a link, in the order of the negotiation.
func (l *Link) properties() []property {
	if l.Type == avutil.MediaAudio {
		return audioProperties
	}
	return videoProperties
}

// declared tells if the filter has all its lists.
func (c *Context) declared() bool {
	complete := func(f *Formats, t avutil.MediaType) bool {
		if t == avutil.MediaAudio {
			return f.SampleFormats != nil && f.Rates != nil && f.Layouts != nil
		}
		return f.PixelFormats != nil && f.Spaces != nil && f.Ranges != nil && f.Alphas != nil && f.Locations != nil
	}
	for _, in := range c.Inputs {
		if !complete(&in.To, in.Type) {
			return false
		}
	}
	for _, out := range c.Outputs {
		if !complete(&out.From, out.Type) {
			return false
		}
	}
	return true
}

// negotiate asks the filter for its lists. The other lists get all values.
func (c *Context) negotiate() error {
	if n, ok := c.filter.(Negotiator); ok {
		if err := n.Negotiate(); err == ErrAgain {
			return err
		} else if err != nil {
			return fmt.Errorf("filter %s: %w", c.Name, err)
		}
	}
	c.SetCommon(AnyAudio())
	c.SetCommon(AnyVideo())
	return nil
}

// negotiateFormats selects the formats of all links. It adds conversion filters where they are necessary.
func (g *Graph) negotiateFormats() error {
	for {
		progress, delayed := false, false
		for _, c := range g.Filters {
			if c.declared() {
				continue
			}
			switch err := c.negotiate(); err {
			case nil:
				progress = true
			case ErrAgain:
			default:
				return err
			}
		}
		for i := 0; i < len(g.Filters); i++ {
			for _, link := range g.Filters[i].Inputs {
				result, err := g.mergeLink(link)
				if err != nil {
					return err
				}
				progress = progress || result.changed
				delayed = delayed || result.delayed
				if result.converted {
					i = -1 // Look at all links again, because the new filters can also need conversions.
					break
				}
			}
		}
		if !delayed {
			break
		}
		if !progress {
			return errors.New("some filters could not choose their formats; use the filter format or aformat near them")
		}
	}
	g.reduceFormats()
	for _, c := range g.Filters {
		c.preferSampleFormat()
		c.preferRate()
		c.preferLayout()
	}
	return g.pickFormats()
}

// mergeResult tells what [Graph.mergeLink] did.
type mergeResult struct {
	changed   bool // Some lists are now shared.
	delayed   bool // Some lists do not exist yet.
	converted bool // The function added conversion filters.
}

// mergeLink makes the two ends of a link share their lists.
//
// Parameters:
//   - link: the link.
func (g *Graph) mergeLink(link *Link) (result mergeResult, err error) {
	var converters []string
	var reasons []string
	addConverter := func(p property) {
		if !slices.Contains(converters, p.converter()) {
			converters = append(converters, p.converter())
		}
		reasons = append(reasons, p.describe(link))
	}
	for _, p := range link.properties() {
		if ready, shared := p.state(link); ready && !shared && !p.compatible(link) {
			addConverter(p)
		}
	}
	for _, p := range link.properties() {
		switch ready, shared := p.state(link); {
		case !ready:
			result.delayed = true
		case shared || len(converters) > 0:
		case p.merge(link):
			result.changed = true
		default:
			addConverter(p)
		}
	}
	if len(converters) == 0 {
		return result, nil
	}
	if g.NoConversion {
		return result, fmt.Errorf("the filters '%s' and '%s' do not have a common format and automatic conversion is off (%s)",
			link.Src.Name, link.Dst.Name, strings.Join(reasons, "; "))
	}
	src, dst := link.Src.Name, link.Dst.Name
	impossible := func() error {
		return fmt.Errorf("impossible to convert between the formats supported by the filter '%s' and the filter '%s' (%s)",
			src, dst, strings.Join(reasons, "; "))
	}
	added := make([]*Context, len(converters))
	for i, name := range slices.Backward(converters) {
		d, err := ByName(name)
		if err != nil {
			return result, fmt.Errorf("%w: %w", impossible(), err)
		}
		options := map[string]string(nil)
		if d.Name == "scale" {
			options = g.ScaleOptions
		} else if d.Name == "aresample" {
			options = g.ResampleOptions
		}
		c, err := g.Add(d, fmt.Sprintf("auto_%s_%d", name, g.converters), options)
		if err != nil {
			return result, err
		}
		g.converters++
		if err := insert(link, c); err != nil {
			return result, err
		}
		if err := c.negotiate(); err != nil {
			return result, err
		}
		added[i] = c
	}
	for i, c := range added {
		for _, p := range link.properties() {
			if p.converter() == converters[i] && !(p.merge(c.Inputs[0]) && p.merge(c.Outputs[0])) {
				return result, impossible()
			}
		}
	}
	result.changed, result.converted = true, true
	return result, nil
}

// reduceFormats keeps the format of an input for the outputs of a filter where this is possible.
func (g *Graph) reduceFormats() {
	for reduced := true; reduced; {
		reduced = false
		for _, c := range g.Filters {
			for _, p := range slices.Concat(audioProperties, videoProperties) {
				reduced = p.reduce(c) || reduced
			}
		}
	}
}

// singleInput returns the first audio input for which the format, the rate or the layout is final.
//
// Parameters:
//   - single: the function that examines the lists.
func (c *Context) singleInput(single func(f *Formats) bool) *Link {
	for _, in := range c.Inputs {
		if in.Type == avutil.MediaAudio && single(&in.To) {
			return in
		}
	}
	return nil
}

// prefer moves the best value of the audio outputs of a filter to the start of the list.
//
// Parameters:
//   - c: the filter.
//   - list: the function that returns the list.
//   - score: the function that returns a larger number for a better value.
func prefer[T comparable](c *Context, list func(f *Formats) *List[T], score func(v T) int) {
	for _, out := range c.Outputs {
		if out.Type != avutil.MediaAudio {
			continue
		}
		values := list(&out.From).resolve().values
		best, bestScore := 0, math.MinInt
		for i, v := range values {
			if s := score(v); s > bestScore {
				best, bestScore = i, s
			}
		}
		if len(values) > 1 {
			values[0], values[best] = values[best], values[0]
		}
	}
}

// preferSampleFormat selects the sample format that is the most similar to the format of the input.
func (c *Context) preferSampleFormat() {
	in := c.singleInput(func(f *Formats) bool { return f.SampleFormats.resolve().single() })
	if in == nil {
		return
	}
	src := in.To.SampleFormats.Values()[0]
	prefer(c, func(f *Formats) *List[avutil.SampleFormat] { return f.SampleFormats }, func(f avutil.SampleFormat) int {
		size, difference := src.Size(), f.Size()-src.Size()
		switch {
		case f.Packed() == src.Packed(),
			size == 4 && f.Size() == 8: // This keeps all information of 32-bit samples.
			return math.MaxInt
		case difference >= 0:
			return math.MaxInt32 - difference
		}
		return difference
	})
}

// preferRate selects the sample rate that is the nearest to the rate of the input.
func (c *Context) preferRate() {
	in := c.singleInput(func(f *Formats) bool { return f.Rates.resolve().single() })
	if in == nil {
		return
	}
	src := in.To.Rates.Values()[0]
	prefer(c, func(f *Formats) *List[int] { return f.Rates }, func(rate int) int { return -max(rate-src, src-rate) })
}

// These are the masks of channel pairs, and of the channels in the center.
const (
	frontPair    = 0x3
	frontCenter  = 0x4
	lowFrequency = 0x8
	backPair     = 0x30
	centerPair   = 0xc0
	backCenter   = 0x100
	sidePair     = 0x600
	widePair     = 0x180000000
	directPair   = 0x600000000
)

// channelSubstitutes lists the channels that can replace other channels, in the order of their priority.
var channelSubstitutes = [][2]uint64{
	{frontPair, centerPair}, {frontPair, widePair}, {frontPair, frontCenter},
	{centerPair, frontPair}, {centerPair, widePair}, {centerPair, frontCenter},
	{widePair, frontPair}, {widePair, centerPair}, {widePair, frontCenter},
	{frontCenter, frontPair}, {frontCenter, centerPair}, {frontCenter, widePair},
	{sidePair, directPair}, {sidePair, backPair}, {sidePair, backCenter},
	{backPair, directPair}, {backPair, sidePair}, {backPair, backCenter},
	{backCenter, backPair}, {backCenter, directPair}, {backCenter, sidePair},
}

// preferLayout selects the channel layout that is the most similar to the layout of the input.
func (c *Context) preferLayout() {
	in := c.singleInput(func(f *Formats) bool { return f.Layouts.resolve().single() })
	if in == nil {
		return
	}
	src := in.To.Layouts.Values()[0]
	prefer(c, func(f *Formats) *List[avutil.ChannelLayout] { return f.Layouts }, func(l avutil.ChannelLayout) int {
		// If two layouts are equally good, prefer the one with fewer channels.
		return layoutScore(src, l)*1000 - l.Channels
	})
}

// layoutScore returns a number that is larger if two layouts are more similar.
//
// Parameters:
//   - in, out: the layouts.
func layoutScore(in, out avutil.ChannelLayout) int {
	score := 100000
	a, b := in.Mask, out.Mask
	if a == 0 || b == 0 {
		score -= 10000 + max(out.Channels-in.Channels, in.Channels-out.Channels)
		if in.Channels > out.Channels {
			score -= 10000
		}
		return score
	}
	for _, s := range channelSubstitutes {
		if a&s[0] != 0 && b&s[0] == 0 && b&s[1] != 0 && a&s[1] == 0 {
			a, b = a&^s[0], b&^s[1]
			score += 10*bits.OnesCount64(s[1]) - 2
		}
	}
	if a&b&lowFrequency != 0 {
		score += 10
	}
	a, b = a&^lowFrequency, b&^lowFrequency
	return score + 10*bits.OnesCount64(a&b) - 5*bits.OnesCount64(b&^a)
}

// pickFormats selects one value of each list and copies it to the links.
func (g *Graph) pickFormats() error {
	pick := func(link, reference *Link, changed *bool) error {
		if link.picked {
			return nil
		}
		*changed = true
		return link.pick(reference)
	}
	single := func(l *Link) bool {
		if l.Type == avutil.MediaAudio {
			return len(l.From.SampleFormats.Values()) == 1
		}
		return len(l.From.PixelFormats.Values()) == 1
	}
	for changed := true; changed; {
		changed = false
		for _, c := range g.Filters {
			for _, link := range slices.Concat(c.Inputs, c.Outputs) {
				if single(link) {
					if err := pick(link, nil, &changed); err != nil {
						return err
					}
				}
			}
			if len(c.Inputs) > 0 && c.Inputs[0].picked {
				for _, out := range c.Outputs {
					if err := pick(out, c.Inputs[0], &changed); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, c := range g.Filters {
		for _, link := range slices.Concat(c.Inputs, c.Outputs) {
			var changed bool
			if err := pick(link, nil, &changed); err != nil {
				return err
			}
		}
	}
	return nil
}

// first makes a list contain only its best value.
//
// Parameters:
//   - l: the list.
//   - dst: receives the value.
func first[T comparable](l *List[T], dst *T) error {
	l = l.resolve()
	if len(l.values) == 0 {
		return fmt.Errorf("cannot select a value of type %T", *dst)
	}
	*dst = l.values[0]
	l.keep(*dst)
	return nil
}

// pick selects the formats of a link.
//
// Parameters:
//   - reference: a link with a format that is similar if possible, or nil.
func (l *Link) pick(reference *Link) error {
	l.picked = true
	var err error
	if l.Type == avutil.MediaAudio {
		err = l.pickAudio(reference)
	} else {
		err = l.pickVideo(reference)
	}
	if err != nil {
		return fmt.Errorf("link between the filters %s and %s: %w", l.Src.Name, l.Dst.Name, err)
	}
	return nil
}

// pickAudio is [Link.pick] for audio.
func (l *Link) pickAudio(reference *Link) error {
	formats := l.From.SampleFormats.resolve()
	if reference != nil && reference.Type == avutil.MediaAudio {
		src := reference.SampleFormat
		best := formats.values[0]
		for _, f := range formats.values[1:] {
			if sampleFormatLoss(f, src) <= sampleFormatLoss(best, src) {
				best = f
			}
		}
		formats.keep(best)
	}
	return errors.Join(first(formats, &l.SampleFormat), first(l.From.Rates, &l.SampleRate), first(l.From.Layouts, &l.Layout))
}

// sampleFormatLoss returns a number that is smaller if a conversion keeps more information.
//
// Parameters:
//   - dst, src: the formats.
func sampleFormatLoss(dst, src avutil.SampleFormat) int {
	loss := 0
	if dst.Planar() != src.Planar() {
		loss++
	}
	if dst.Size() < src.Size() {
		loss += 100 * (src.Size() - dst.Size())
	} else {
		loss += 10 * (dst.Size() - src.Size())
	}
	if dst.Packed() == avutil.SampleS32 && src.Packed() == avutil.SampleFloat {
		loss += 20
	}
	if dst.Packed() == avutil.SampleFloat && src.Packed() == avutil.SampleS32 {
		loss += 2
	}
	return loss
}

// pickVideo is [Link.pick] for video.
func (l *Link) pickVideo(reference *Link) error {
	formats := l.From.PixelFormats.resolve()
	if reference != nil && reference.Type == avutil.MediaVideo {
		src := reference.PixelFormat
		formats.keep(avutil.BestPixelFormat(formats.values, src, src.Descriptor().Components%2 == 0))
	}
	if err := first(formats, &l.PixelFormat); err != nil {
		return err
	}
	d := l.PixelFormat.Descriptor()
	if d.Flags&avutil.PixelHardware != 0 {
		// The format of the pixels in the device is not known yet.
		d = avutil.PixelFormatYUV420P.Descriptor()
	}
	var err error
	if d.IsYUV() {
		err = first(l.From.Spaces, &l.Color.Space)
		if d.ForcedFullRange() {
			l.Color.Range = avutil.RangeFull
		} else {
			err = errors.Join(err, first(l.From.Ranges, &l.Color.Range))
		}
	} else {
		// These properties have only one possible value for the other formats.
		if d.Flags&avutil.PixelFloat == 0 {
			l.Color.Range = avutil.RangeFull
		}
		if d.Flags&(avutil.PixelRGB|avutil.PixelXYZ) != 0 {
			l.Color.Space = avutil.SpaceRGB
		}
	}
	if d.HasAlpha() {
		err = errors.Join(err, first(l.From.Alphas, &l.Color.Alpha))
	}
	if d.ChromaShiftX != 0 || d.ChromaShiftY != 0 {
		err = errors.Join(err, first(l.From.Locations, &l.Color.Location))
	}
	return err
}
