// Timed Text Markup Language (TTML) documents
// Copyright (C) 2015-2018 VLC authors and VideoLAN
// Copyright (C) 2017-2018 VideoLabs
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

// Ported to Go from modules/codec/ttml/ttml.c, modules/codec/ttml/genttml.c and modules/codec/ttml/ttml.h in VLC 4.0
// (development version).

// Package ttml contains the parts of TTML that the demuxer and the decoder use: the tree of a document and its times.
package ttml

import (
	"encoding/xml"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/xmltree"
)

// These are the namespaces.
const (
	Space          = "http://www.w3.org/ns/ttml"
	SpaceParameter = Space + "#parameter"
	SpaceStyling   = Space + "#styling"
	SpaceXML       = "http://www.w3.org/XML/1998/namespace"
	spaceImages    = "http://www.smpte-ra.org/schemas/2052-1/2010/smpte-tt"
)

// OldSpaces contains the namespaces of old versions of the format.
var OldSpaces = []string{"http://www.w3.org/2004/11/ttaf1", "http://www.w3.org/2006/04/ttaf1", "http://www.w3.org/2006/10/ttaf1"}

// Forever is the end of an element without an end.
const Forever = time.Duration(math.MaxInt64)

// longestTime is the largest time in a document. It prevents an overflow.
const longestTime = 10000 * time.Hour

// Document is a TTML document.
type Document struct {
	*xmltree.Document
	head  *xmltree.Node
	body  *element
	clock clock
}

// element is a part of the body with its times.
type element struct {
	*xmltree.Node
	begin, end time.Duration
	children   []*element
	hasContent bool // The element itself has a text or an image. The value does not refer to the elements in it.

	latest   []time.Duration // The latest end of the children up to each child.
	isSorted bool            // The children are in the order of their begins.
}

// Parse reads a document. As in [xmltree.Parse], the result of a document with an error is the part before the error.
//
// Parameters:
//   - data: the document.
func Parse(data []byte) (*Document, error) {
	tree, err := xmltree.Parse(data)
	if tree == nil {
		return nil, err
	}
	d := &Document{Document: tree}
	d.clock = newClock(tree.Root)
	d.head = tree.Root.Find("head")
	if body := tree.Root.Find("body"); body != nil {
		d.body = d.resolve(body, 0, Forever, false)
	}
	return d, err
}

// NormalSpace returns the usual namespace for a namespace of an old version, or for a prefix that the document does not declare.
//
// Parameters:
//   - space: the namespace.
func NormalSpace(space string) string {
	switch space {
	case "tts":
		return SpaceStyling
	case "ttp":
		return SpaceParameter
	}
	for _, old := range OldSpaces {
		if rest, ok := strings.CutPrefix(space, old); ok {
			if rest == "#style" {
				return SpaceStyling
			}
			return Space + rest
		}
	}
	return space
}

// Attribute returns the value of an attribute of an element, or an empty text.
//
// Parameters:
//   - n: the element.
//   - space: the namespace.
//   - name: the name.
func Attribute(n *xmltree.Node, space, name string) string {
	for i := range n.Attributes {
		if a := &n.Attributes[i]; a.Name.Local == name && NormalSpace(a.Name.Space) == space {
			return a.Value
		}
	}
	return ""
}

// resolve calculates the times of an element and of its children.
//
// Parameters:
//   - n: the element.
//   - reference: the time to which the times of the element refer.
//   - latest: the end of the element that contains this one.
//   - inText: true if the element is in a paragraph. The function ignores all other text.
func (d *Document) resolve(n *xmltree.Node, reference, latest time.Duration, inText bool) *element {
	e := &element{Node: n, begin: reference, end: latest, isSorted: true}
	e.hasContent = n.Attribute(spaceImages, "backgroundImage") != ""
	if t, ok := d.clock.read(n.Attribute("", "begin")); ok {
		e.begin = add(reference, t)
	}
	if t, ok := d.clock.read(n.Attribute("", "end")); ok {
		e.end = min(e.end, add(reference, t))
	}
	if t, ok := d.clock.read(n.Attribute("", "dur")); ok {
		e.end = min(e.end, add(e.begin, t))
	}
	isSequence := n.Attribute("", "timeContainer") == "seq"
	next, ends := e.begin, time.Duration(0)
	inText = inText || n.Name == "p"
	for _, child := range n.Children {
		if child.Name == "metadata" || child.Name == "" && !inText {
			continue
		}
		e.hasContent = e.hasContent || strings.TrimSpace(child.Text) != ""
		c := d.resolve(child, next, e.end, inText)
		if isSequence && child.Name != "" {
			next = c.end
		}
		if last := len(e.children) - 1; last >= 0 && e.children[last].begin > c.begin {
			e.isSorted = false
		}
		ends = max(ends, c.end)
		e.children, e.latest = append(e.children, c), append(e.latest, ends)
	}
	return e
}

// add returns the sum of two times.
//
// Parameters:
//   - a, b: the times. If the first one is [Forever], the result is the same.
func add(a, b time.Duration) time.Duration {
	if a > Forever-b {
		return Forever
	}
	return a + b
}

// Points returns the times at which the text on the screen can change, in their order. The last one is [Forever] if a text
// has no end.
func (d *Document) Points() []time.Duration {
	var points []time.Duration
	var visit func(e *element, inText bool)
	visit = func(e *element, inText bool) {
		if e.begin >= e.end {
			return
		}
		inText = inText || e.Name == "p"
		// The other elements only contain the elements that have a content.
		if e.hasContent || inText && e.Name == "set" {
			points = append(points, e.begin, e.end)
		}
		for _, child := range e.children {
			if child.Name != "" {
				visit(child, inText)
			}
		}
	}
	if d.body != nil {
		visit(d.body, false)
	}
	slices.Sort(points)
	return slices.Compact(points)
}

// Snapshot returns the parts of the body that are on the screen at a time. The elements have no times. The result is nil if
// there is no text and no image.
//
// Parameters:
//   - at: the time.
func (d *Document) Snapshot(at time.Duration) *xmltree.Node {
	if d.body == nil {
		return nil
	}
	body, hasContent := d.body.snapshot(at)
	if !hasContent {
		return nil
	}
	return body
}

// snapshot is [Document.Snapshot] for one element. The second result tells if there is a text or an image.
//
// Parameters:
//   - at: the time.
func (e *element) snapshot(at time.Duration) (n *xmltree.Node, hasContent bool) {
	if at < e.begin || at >= e.end {
		return nil, false
	}
	if e.Name == "" {
		return e.Node, false
	}
	hasContent = e.hasContent
	n = &xmltree.Node{Name: e.Name, Space: e.Space}
	for _, a := range e.Attributes {
		if a.Name.Space != "" || !slices.Contains([]string{"begin", "end", "dur", "timeContainer"}, a.Name.Local) {
			n.Attributes = append(n.Attributes, a)
		}
	}
	// All children before the first one of this loop ended before the time.
	first := sort.Search(len(e.latest), func(i int) bool { return e.latest[i] > at })
	for _, child := range e.children[first:] {
		if child.begin > at && e.isSorted {
			break
		}
		if copied, has := child.snapshot(at); copied != nil {
			n.Children = append(n.Children, copied)
			hasContent = hasContent || has
		}
	}
	return n, hasContent
}

// Part returns a document for one part of the time.
//
// Parameters:
//   - body: the result of [Document.Snapshot] for the start.
//   - start, end: the times. The end can be [Forever].
func (d *Document) Part(body *xmltree.Node, start, end time.Duration) []byte {
	timed := *body
	timed.Attributes = append(slices.Clip(body.Attributes), timeAttribute("begin", start))
	if end != Forever {
		timed.Attributes = append(timed.Attributes, timeAttribute("end", end))
	}
	root := *d.Root
	root.Children = nil
	if d.head != nil {
		root.Children = append(root.Children, d.head)
	}
	root.Children = append(root.Children, &timed)
	return d.Write(&root)
}

// timeAttribute returns an attribute with a time.
//
// Parameters:
//   - name: the name.
//   - t: the time.
func timeAttribute(name string, t time.Duration) xml.Attr {
	seconds := int64(t / time.Second)
	text := fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	if fraction := (t % time.Second).Microseconds(); fraction > 0 {
		text += "." + strings.TrimRight(fmt.Sprintf("%06d", fraction), "0")
	}
	return xml.Attr{Name: xml.Name{Local: name}, Value: text}
}

// clock contains the parameters of a document that have an effect on its times.
type clock struct {
	frameRate, subFrameRate, tickRate float64
}

// newClock reads the parameters.
//
// Parameters:
//   - root: the root of the document.
func newClock(root *xmltree.Node) clock {
	// parameter returns the value of a parameter, or the usual value.
	parameter := func(name string, usual float64) float64 {
		if v, err := strconv.ParseFloat(Attribute(root, SpaceParameter, name), 64); err == nil && v >= 1 && v <= 1e9 {
			return v
		}
		return usual
	}
	c := clock{frameRate: parameter("frameRate", 30), subFrameRate: parameter("subFrameRate", 1)}
	usualTicks := 1.0
	if Attribute(root, SpaceParameter, "frameRate") != "" {
		usualTicks = c.frameRate * c.subFrameRate
	}
	c.tickRate = parameter("tickRate", usualTicks)
	multiplier := strings.Fields(strings.ReplaceAll(Attribute(root, SpaceParameter, "frameRateMultiplier"), ":", " "))
	if len(multiplier) == 2 {
		up, err := strconv.Atoi(multiplier[0])
		down, err2 := strconv.Atoi(multiplier[1])
		if err == nil && err2 == nil && up > 0 && down > 0 {
			c.frameRate *= float64(up) / float64(down)
		}
	}
	return c
}

// ParseClock reads a time without frames, such as "00:01:02.5" or "62.5s".
//
// Parameters:
//   - text: the time.
func ParseClock(text string) (time.Duration, bool) {
	return clock{frameRate: 30, subFrameRate: 1, tickRate: 1}.read(text)
}

// read reads a time.
//
// Parameters:
//   - text: the time.
func (c clock) read(text string) (time.Duration, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, false
	}
	var seconds float64
	var hours, minutes, whole, frames, parts int
	if strings.Contains(text, ":") {
		if cscan.Scan(text, "%d:%2d:%2d", &hours, &minutes, &whole) != 3 {
			return 0, false
		}
		seconds = float64(float64(hours)*3600) + float64(minutes*60+whole)
		if _, fraction, ok := strings.Cut(text, "."); ok && strings.Count(text, ":") == 2 {
			if part, err := strconv.ParseFloat("0."+fraction, 64); err == nil {
				seconds += part
			}
		} else if cscan.Scan(text, "%*d:%*d:%*d:%d.%d", &frames, &parts) > 0 {
			seconds += (float64(frames) + float64(parts)/c.subFrameRate) / c.frameRate
		}
	} else {
		number := strings.TrimRight(text, "abcdefghijklmnopqrstuvwxyz")
		value, err := strconv.ParseFloat(number, 64)
		if err != nil {
			return 0, false
		}
		switch text[len(number):] {
		case "h":
			value *= 3600
		case "m":
			value *= 60
		case "s", "":
		case "ms":
			value /= 1000
		case "f":
			value /= c.frameRate
		case "t":
			value /= c.tickRate
		default:
			return 0, false
		}
		seconds = value
	}
	if !(seconds >= 0) || seconds > longestTime.Seconds() {
		return 0, false
	}
	return time.Duration(math.Round(seconds*1e6)) * time.Microsecond, true
}
