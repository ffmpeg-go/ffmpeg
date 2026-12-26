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
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

// Options holds the private options of a component as text. The component reads each option with its default
// value. The caller then uses Err to find bad values and options that the component does not have.
type Options struct {
	values map[string]string
	used   map[string]bool
	errs   []error

	// Warnings contains problems that do not stop the component. The caller shows them to the user.
	Warnings []string
}

// NewOptions returns a set of options.
//
// Parameters:
//   - values: the names and values. The map can be nil.
func NewOptions(values map[string]string) *Options {
	return &Options{values: values, used: map[string]bool{}}
}

// Set changes the value of an option.
//
// Parameters:
//   - name: the name of the option.
//   - value: the text.
func (o *Options) Set(name, value string) { o.values[name] = value }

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

// String reads an option that is a text.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
func (o *Options) String(name, value string) string {
	return Option(o, name, value, func(s string) (string, error) { return s, nil })
}

// Int reads an integer option. The text can be an expression.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func (o *Options) Int(name string, value, low, high int) int {
	return o.NamedInt(name, value, low, high, nil)
}

// NamedInt reads an integer option for which some values have a name.
//
// Parameters:
//   - name, value, low, high: refer to [Options.Int].
//   - names: the names and their values.
func (o *Options) NamedInt(name string, value, low, high int, names map[string]int) int {
	return Option(o, name, value, func(s string) (int, error) {
		if n, ok := names[s]; ok {
			return n, nil
		}
		if n, err := strconv.Atoi(s); err == nil && n >= low && n <= high {
			return n, nil
		}
		v, err := eval.Calculate(s, nil, nil)
		v = math.RoundToEven(v)
		if err != nil || !(v >= float64(low) && v <= float64(high)) {
			return 0, fmt.Errorf("%q is not an integer from %d to %d", s, low, high)
		}
		return int(min(v, math.MaxInt64-1023)), nil
	})
}

// Float reads an option that is a number. The text can be an expression.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func (o *Options) Float(name string, value, low, high float64) float64 {
	return Option(o, name, value, func(s string) (float64, error) {
		v, err := eval.Calculate(s, nil, nil)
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
		if v, ok := boolNames[s]; ok && v >= 0 {
			return v == 1, nil
		}
		return false, fmt.Errorf("%q is not a Boolean value", s)
	})
}

// AutoBool reads a Boolean option for which the program can select the value. The result is -1 in this case, and 1 or 0 if
// the user gives a value.
//
// Parameters:
//   - name: the name of the option.
func (o *Options) AutoBool(name string) int { return o.NamedInt(name, -1, -1, 1, boolNames) }

// boolNames gives the texts for a Boolean value. The value -1 means that the program selects the value.
var boolNames = map[string]int{
	"1": 1, "true": 1, "yes": 1, "on": 1, "y": 1, "enable": 1, "enabled": 1,
	"0": 0, "false": 0, "no": 0, "off": 0, "n": 0, "disable": 0, "disabled": 0,
	"auto": -1,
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

// Flags reads an option that is a set of named bits. The text contains names or numbers with "+" or "-" before each
// one. A sign before the first name keeps the default bits, and then adds or removes the bits of that name.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the default value.
//   - names: the names and their bits.
func Flags[T ~int](o *Options, name string, value T, names map[string]T) T {
	return Option(o, name, value, func(s string) (T, error) {
		bits := value
		if s == "" || s[0] != '+' && s[0] != '-' {
			bits, s = 0, "+"+s
		}
		for s != "+" && s != "" {
			sign := s[0]
			part := s[1:]
			if end := strings.IndexAny(part, "+-"); end >= 0 {
				part = part[:end]
			}
			s = s[1+len(part):]
			flag, ok := names[part]
			if !ok {
				n, err := strconv.ParseInt(part, 0, 64)
				if err != nil {
					return 0, fmt.Errorf("%q is not one of %v", part, slices.Sorted(maps.Keys(names)))
				}
				flag = T(n)
			}
			if sign == '+' {
				bits |= flag
			} else {
				bits &^= flag
			}
		}
		return bits, nil
	})
}

// Duration reads an option that is a time. The result is in microseconds.
//
// Parameters:
//   - name: the name of the option.
//   - value: the default value.
func (o *Options) Duration(name string, value int64) int64 {
	return Option(o, name, value, ParseDuration)
}

// Pairs reads an option that contains other options, such as "movflags=dash:brand=mp42". The result is never nil.
//
// Parameters:
//   - name: the name of the option.
func (o *Options) Pairs(name string) map[string]string {
	values := map[string]string{}
	pairs := Option(o, name, nil, func(text string) ([][2]string, error) { return ParsePairs(text, "=", ":") })
	for _, p := range pairs {
		values[p[0]] = p[1]
	}
	return values
}

// List reads an option that has several values.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - separator: the text between two values.
//   - parse: a function that converts one value.
//
// The result is nil if the option is not in the set.
func List[T any](o *Options, name, separator string, parse func(string) (T, error)) []T {
	return Option(o, name, nil, func(s string) ([]T, error) {
		var values []T
		for part := range strings.SplitSeq(s, separator) {
			v, err := parse(part)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return values, nil
	})
}

// Names returns the names of the options that a component read, in alphabetical order.
func (o *Options) Names() []string { return slices.Sorted(maps.Keys(o.used)) }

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

// Compliance tells how strictly the program must follow the standards. A larger value is stricter.
type Compliance int

// These are the values of [Compliance].
const (
	ComplianceExperimental Compliance = -2
	ComplianceUnofficial   Compliance = -1
	ComplianceNormal       Compliance = 0
	ComplianceStrict       Compliance = 1
	ComplianceVeryStrict   Compliance = 2
)

// Compliance returns the value of the option "strict".
func (o *Options) Compliance() Compliance {
	return Choice(o, "strict", ComplianceNormal, map[string]Compliance{
		"very": ComplianceVeryStrict, "strict": ComplianceStrict, "normal": ComplianceNormal,
		"unofficial": ComplianceUnofficial, "experimental": ComplianceExperimental,
	})
}
