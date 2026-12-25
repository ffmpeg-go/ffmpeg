// filter graph parser
// Copyright (c) 2008 Vitor Sessak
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

// Ported to Go from libavfilter/graphparser.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// OpenPad is an input or an output that has no connection after [Graph.Parse].
type OpenPad struct {
	Label  string // The text between the brackets. It can be empty.
	Filter *Context
	Index  int
}

// Type returns the type of the pad.
//
// Parameters:
//   - input: true if the pad is an input.
func (p OpenPad) Type(input bool) avutil.MediaType {
	if input {
		return p.Filter.inputPads[p.Index].Type
	}
	return p.Filter.outputPads[p.Index].Type
}

// parsedFilter is one filter in the description of a graph.
type parsedFilter struct {
	inputs, outputs []string // The labels.
	filter          *Context
}

// Parse adds the filters in a description, such as "[0:v]scale=640:480,split[a][b]".
//
// Parameters:
//   - text: the description. A comma connects two filters. A semicolon starts a new chain.
//
// The results are the inputs and outputs that have no connection.
func (g *Graph) Parse(text string) (inputs, outputs []OpenPad, err error) {
	text = trimSpace(text)
	if strings.HasPrefix(text, "sws_flags=") {
		flags, rest, found := strings.Cut(text, ";")
		if !found {
			return nil, nil, errors.New("there is no semicolon after sws_flags")
		}
		if g.ScaleOptions, err = parseOptions(nil, strings.TrimPrefix(flags, "sws_")); err != nil {
			return nil, nil, err
		}
		text = trimSpace(rest)
	}
	var chains [][]*parsedFilter
	count := 0
	for text != "" {
		var chain []*parsedFilter
		for text != "" {
			p, rest, err := g.parseFilter(text, count)
			if err != nil {
				return nil, nil, fmt.Errorf("filter graph near %q: %w", text, err)
			}
			count++
			chain = append(chain, p)
			if rest == "" {
				text = ""
				break
			}
			if rest[0] != ',' && rest[0] != ';' {
				return nil, nil, fmt.Errorf("unexpected characters after a filter: %q", rest)
			}
			text = trimSpace(rest[1:])
			if rest[0] == ';' {
				break
			}
		}
		chains = append(chains, chain)
	}
	if chains == nil {
		return nil, nil, errors.New("the filter graph has no filters")
	}
	return connectChains(chains)
}

// trimSpace removes the spaces at the start of a text.
func trimSpace(s string) string { return strings.TrimLeft(s, " \n\t\r") }

// parseLabels reads labels such as "[in][mask]".
//
// Parameters:
//   - text: the text. It can start with a different character. Then there are no labels.
func parseLabels(text string) (labels []string, rest string, err error) {
	for strings.HasPrefix(text, "[") {
		label, after := avutil.NextToken(text[1:], "]")
		if label == "" || after == "" {
			return nil, "", fmt.Errorf("the label is empty or has no closing bracket: %q", text)
		}
		labels = append(labels, label)
		text = trimSpace(after[1:])
	}
	return labels, text, nil
}

// parseFilter reads one filter with its labels and options, and adds it to the graph.
//
// Parameters:
//   - text: the text.
//   - index: the number of the filter.
func (g *Graph) parseFilter(text string, index int) (p *parsedFilter, rest string, err error) {
	p = &parsedFilter{}
	if p.inputs, text, err = parseLabels(text); err != nil {
		return nil, "", err
	}
	name, text := avutil.NextToken(text, "=,;[")
	name, instance, hasInstance := strings.Cut(name, "@")
	d, err := ByName(name)
	if err != nil {
		return nil, "", err
	}
	options := map[string]string{}
	if name == "scale" {
		for key, value := range g.ScaleOptions {
			options[d.fullName(key)] = value
		}
	}
	if strings.HasPrefix(text, "=") {
		var list string
		list, text = avutil.NextToken(text[1:], "[],;")
		given, err := parseOptions(d, list)
		if err != nil {
			return nil, "", fmt.Errorf("filter %s: %w", name, err)
		}
		for key, value := range given {
			options[key] = value
		}
	}
	if p.outputs, text, err = parseLabels(text); err != nil {
		return nil, "", err
	}
	if hasInstance {
		name += "@" + instance
	} else {
		name = fmt.Sprintf("Parsed_%s_%d", name, index)
	}
	p.filter, err = g.Add(d, name, options)
	return p, trimSpace(text), err
}

// parseOptions reads options such as "640:480:flags=bilinear".
//
// Parameters:
//   - d: the type of the filter. The first options can be without a name. If d is nil, all options need a name.
//   - text: the options.
func parseOptions(d *Descriptor, text string) (map[string]string, error) {
	var unnamed []string
	if d != nil {
		unnamed = d.Options
		if d.Unnamed != 0 {
			unnamed = unnamed[:d.Unnamed]
		}
	}
	options := map[string]string{}
	for text != "" {
		name, rest, named := cutOptionName(text)
		switch {
		case named:
			unnamed = nil // After this option, all options need a name.
			if d != nil {
				name = d.fullName(name)
			}
		case len(unnamed) > 0:
			name, rest = unnamed[0], text
			unnamed = unnamed[1:]
		default:
			return nil, fmt.Errorf("there is no option name near %q", text)
		}
		options[name], text = avutil.NextToken(rest, ":")
		text = strings.TrimPrefix(text, ":")
	}
	return options, nil
}

// cutOptionName separates the name of an option from the rest of the text.
//
// Parameters:
//   - text: the text.
//
// The result found is false if the text does not start with a name and an equals sign.
func cutOptionName(text string) (name, rest string, found bool) {
	name, rest, found = strings.Cut(text, "=")
	name = strings.Trim(name, " \n\t\r")
	bad := strings.ContainsFunc(name, func(r rune) bool {
		return (r|32 < 'a' || r|32 > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("-_/.", r)
	})
	return name, rest, found && !bad
}

// connectChains connects the filters of a description.
//
// Parameters:
//   - chains: the filters.
func connectChains(chains [][]*parsedFilter) (inputs, outputs []OpenPad, err error) {
	all := slices.Concat(chains...)
	position := 0
	for _, chain := range chains {
		for i, p := range chain {
			c := p.filter
			if len(p.inputs) > len(c.Inputs) || len(p.outputs) > len(c.Outputs) {
				return nil, nil, fmt.Errorf("filter %s has %d inputs and %d outputs, but the description has more labels",
					c.Name, len(c.Inputs), len(c.Outputs))
			}
			later := all[position:] // This filter and the filters after it.
			position++
			for pad, link := range c.Inputs {
				if link != nil {
					continue
				}
				label := labelAt(p.inputs, pad)
				if src, output := findLabel(later, label, false); src != nil {
					err = Connect(src, output, c, pad)
				} else {
					inputs = append(inputs, OpenPad{label, c, pad})
				}
				if err != nil {
					return nil, nil, err
				}
			}
			for pad, link := range c.Outputs {
				if link != nil {
					continue
				}
				label := labelAt(p.outputs, pad)
				dst, input := findLabel(later, label, true)
				if label == "" && i+1 < len(chain) {
					dst, input = chain[i+1].openInput()
				}
				if dst != nil {
					err = Connect(c, pad, dst, input)
				} else {
					outputs = append(outputs, OpenPad{label, c, pad})
				}
				if err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return inputs, outputs, nil
}

// labelAt returns the label of a pad, or an empty text.
//
// Parameters:
//   - labels: the labels of the first pads.
//   - pad: the index of the pad.
func labelAt(labels []string, pad int) string {
	if pad < len(labels) {
		return labels[pad]
	}
	return ""
}

// findLabel returns the first pad that has a label and no connection. The filter is nil if there is none.
//
// Parameters:
//   - filters: the filters to examine.
//   - label: the label.
//   - input: true if the function must find an input.
func findLabel(filters []*parsedFilter, label string, input bool) (*Context, int) {
	if label == "" {
		return nil, 0
	}
	for _, p := range filters {
		labels, links := p.outputs, p.filter.Outputs
		if input {
			labels, links = p.inputs, p.filter.Inputs
		}
		for i, l := range labels {
			if l == label && i < len(links) && links[i] == nil {
				return p.filter, i
			}
		}
	}
	return nil, 0
}

// openInput returns the first input that has no label and no connection. The filter is nil if there is none.
func (p *parsedFilter) openInput() (*Context, int) {
	for i, link := range p.filter.Inputs {
		if link == nil && labelAt(p.inputs, i) == "" {
			return p.filter, i
		}
	}
	return nil, 0
}
