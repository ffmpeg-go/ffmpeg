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

package avutil

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// Options holds the private options of a component as text. The component reads each option with its default
// value. The caller then uses Err to find bad values and options that the component does not have.
type Options struct {
	values map[string]string
	used   map[string]bool
	errs   []error
}

// NewOptions returns a set of options.
//
// Parameters:
//   - values: the names and values. The map can be nil.
func NewOptions(values map[string]string) *Options {
	return &Options{values: values, used: map[string]bool{}}
}

// Option reads an option.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the default value.
//   - parse: a function that converts the text.
func Option[T any](o *Options, name string, value T, parse func(string) (T, error)) T {
	o.used[name] = true
	text, ok := o.values[name]
	if !ok {
		return value
	}
	parsed, err := parse(text)
	if err != nil {
		o.errs = append(o.errs, fmt.Errorf("option %s: %w", name, err))
		return value
	}
	return parsed
}

// Int reads an integer option.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func (o *Options) Int(name string, value, low, high int) int {
	return Option(o, name, value, func(s string) (int, error) {
		n, err := strconv.Atoi(s)
		if err != nil || n < low || n > high {
			return 0, fmt.Errorf("%q is not an integer from %d to %d", s, low, high)
		}
		return n, nil
	})
}

// Float reads an option that is a number.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func (o *Options) Float(name string, value, low, high float64) float64 {
	return Option(o, name, value, func(s string) (float64, error) {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || !(v >= low && v <= high) {
			return 0, fmt.Errorf("%q is not a number from %g to %g", s, low, high)
		}
		return v, nil
	})
}

// Bool reads a Boolean option.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
func (o *Options) Bool(name string, value bool) bool {
	return Option(o, name, value, func(s string) (bool, error) {
		switch s {
		case "1", "true", "yes", "on", "y", "enable", "enabled":
			return true, nil
		case "0", "false", "no", "off", "n", "disable", "disabled":
			return false, nil
		}
		return false, fmt.Errorf("%q is not a Boolean value", s)
	})
}

// Choice reads an option that has named values. The text can be a name or the number of the value.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the default value.
//   - names: the names and their values.
func Choice[T ~int](o *Options, name string, value T, names map[string]T) T {
	return Option(o, name, value, func(s string) (T, error) {
		if v, ok := names[s]; ok {
			return v, nil
		}
		if n, err := strconv.Atoi(s); err == nil {
			for _, v := range names {
				if int(v) == n {
					return v, nil
				}
			}
		}
		return 0, fmt.Errorf("%q is not one of %v", s, slices.Sorted(maps.Keys(names)))
	})
}

// Err returns an error for each bad value and for each option that no component read.
func (o *Options) Err() error {
	errs := slices.Clone(o.errs)
	for _, name := range slices.Sorted(maps.Keys(o.values)) {
		if !o.used[name] {
			errs = append(errs, fmt.Errorf("option %s not found", name))
		}
	}
	return errors.Join(errs...)
}
