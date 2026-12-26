// Commands that change the options of a filter while the graph runs
// Copyright (c) 2007 Bobby Bingham
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/avfilter.c and libavfilter/avfiltergraph.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Successor is a filter that has a state. After a command, the graph makes a new filter with the new options. The new filter
// then gets the state of the previous one.
type Successor interface {
	// Succeed takes the state from the previous filter, which has the same type. The function gets it after the
	// configuration.
	Succeed(previous Filter)
}

// ErrNoCommand shows that a filter does not have a command.
var ErrNoCommand = errors.New("the filter does not have this command")

// AllOptions is a value for the field Commands of a [Descriptor]. All options can change.
func AllOptions(string) bool { return true }

// Only returns a value for the field Commands of a [Descriptor].
//
// Parameters:
//   - options: the options that can change.
func Only(options ...string) func(string) bool {
	return func(name string) bool { return slices.Contains(options, name) }
}

// Except returns a value for the field Commands of a [Descriptor].
//
// Parameters:
//   - options: the options that cannot change. All others can.
func Except(options ...string) func(string) bool {
	return func(name string) bool { return !slices.Contains(options, name) }
}

// permits tells if an option can change while the filter runs.
//
// Parameters:
//   - option: the full name.
func (d *Descriptor) permits(option string) bool {
	return d.Commands != nil && slices.Contains(d.Options, option) && d.Commands(option)
}

// Command sends a command to a filter while the graph runs. Most commands change the option with the same name.
//
// Parameters:
//   - name: the option, or "ping" for a message from the filter.
//   - value: the new value of the option.
func (c *Context) Command(name, value string) error {
	if name == "ping" {
		c.Log("pong from:%s %s", c.Type.Name, c.Name)
		return nil
	}
	name = c.Type.fullName(name)
	if name == "enable" && c.Type.Timeline == NoTimeline {
		return fmt.Errorf("the filter %s does not support the option enable", c.Type.Name)
	}
	if name != "enable" && !c.Type.permits(name) {
		return ErrNoCommand
	}
	options := maps.Clone(c.options)
	if options == nil {
		options = map[string]string{}
	}
	options[name] = value
	if name == "enable" {
		enable, err := newTimeline(value)
		if err == nil {
			c.enable, c.options = enable, options
		}
		return err
	}
	if err := c.replace(options); err != nil {
		return fmt.Errorf("filter %s: %w", c.Name, err)
	}
	return nil
}

// replace changes the options of a filter. After an error, the filter does not change.
//
// Parameters:
//   - options: the full names and the values of all options.
func (c *Context) replace(options map[string]string) error {
	previous := c.filter
	next, err := c.create(options)
	if err != nil {
		return err
	}
	c.filter = next
	if n, ok := next.(Negotiator); ok {
		err = n.Negotiate() // Some filters keep the result. The formats of the links cannot change now.
	}
	for _, in := range c.Inputs {
		if f, ok := next.(InputConfigurer); ok && err == nil {
			err = f.ConfigureInput(in)
		}
	}
	for _, out := range c.Outputs {
		if f, ok := next.(OutputConfigurer); ok && err == nil {
			properties := out.Properties
			err = f.ConfigureOutput(out)
			out.Properties = properties // The next filters know only these.
		}
	}
	if err != nil {
		c.filter = previous
		return err
	}
	if s, ok := next.(Successor); ok {
		s.Succeed(previous)
	}
	c.options = options
	return nil
}

// Command sends a command to the first filter that has it.
//
// Parameters:
//   - target: the name of a filter or of a type of filter, or "all".
//   - name, value: refer to [Context.Command].
//
// The error is [ErrNoCommand] if there is no such filter.
func (g *Graph) Command(target, name, value string) error {
	for _, c := range g.Filters {
		if target != "all" && target != c.Name && target != c.Type.Name {
			continue
		}
		if err := c.Command(name, value); err != ErrNoCommand {
			return err
		}
	}
	return ErrNoCommand
}
