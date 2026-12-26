// Protocols
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/avio.c and libavformat/utils.c in FFmpeg 9.1.

package avformat

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// Direction tells if a program reads a resource or writes to it. A connection can have the two directions.
type Direction int

// These are the values of [Direction].
const (
	ForReading Direction = 1 << iota
	ForWriting
)

// Access tells how to open an address. The zero value of each field is a good default.
type Access struct {
	Direction Direction // The default is ForReading.

	// Context stops all operations of the resource, also an operation that waits for data. It can be nil.
	Context context.Context

	// Options has the options of the protocols. A protocol ignores the options of other protocols.
	Options map[string]string

	// Allowed and Blocked are lists of protocols with commas between them. If Allowed is empty, the first protocol
	// selects the protocols that it can use. Thus a file from the network cannot open the files of the computer.
	Allowed, Blocked string

	// Closed prevents that the program opens an address.
	Closed bool

	// Shared is data that the resources of one program have in common, such as the connections to a web server. It belongs to
	// the protocols, and it can be nil. Only one goroutine can use such resources.
	Shared any

	// Warn gets messages about problems that do not stop the operation. It can be nil.
	Warn func(message string)
}

// errClosed is the error for an address in a file that must not refer to other files.
var errClosed = errors.New("a file inside a different file cannot open more files, for security reasons")

// Protocol opens the addresses that start with its name and a colon.
type Protocol struct {
	Name    string
	Options []string // The names of the options, also those of the protocols that this protocol uses.
	Allowed string   // The usual value for [Access.Allowed], or empty if the protocol does not open other addresses.

	// Nested tells that a different protocol can follow the name and a plus sign, such as "crypto+http://host/file".
	Nested bool

	// Open opens an address. For output, it makes a new resource. All fields of the parameter have a value.
	Open func(address string, a *Access) (Resource, error)
}

// HasOption tells if the protocol has an option.
//
// Parameters:
//   - name: the name of the option.
func (p *Protocol) HasOption(name string) bool {
	return slices.Contains(accessOptions, name) || slices.Contains(p.Options, name)
}

// accessOptions lists the options that all protocols have.
var accessOptions = []string{"protocol_whitelist", "protocol_blacklist", "rw_timeout"}

var protocols registry.Registry[Protocol]

// RegisterProtocol adds a protocol. Call it only from an init function.
func RegisterProtocol(p *Protocol) { protocols.Add(p.Name, p) }

// Protocols returns the names of all protocols in order.
func Protocols() []string {
	var names []string
	for p := range protocols.All() {
		names = append(names, p.Name)
	}
	return names
}

// IsProtocolOption tells if one of the protocols has an option.
//
// Parameters:
//   - name: the name of the option.
func IsProtocolOption(name string) bool {
	for p := range protocols.All() {
		if p.HasOption(name) {
			return true
		}
	}
	return false
}

// ProtocolOf returns the protocol of an address. The part before the first colon selects the protocol. An address
// without a known form of protocol name is the path of a file.
//
// Parameters:
//   - address: the address, such as "sound.wav", "file:sound.wav" or "pipe:1".
func ProtocolOf(address string) (*Protocol, error) {
	name := "file"
	if prefix, _, found := strings.Cut(address, ":"); found && isProtocolName(prefix) {
		name = prefix
	}
	if p := protocols.Get(name); p != nil {
		return p, nil
	}
	if outer, _, found := strings.Cut(name, "+"); found {
		if p := protocols.Get(outer); p != nil && p.Nested {
			return p, nil
		}
	}
	return nil, fmt.Errorf("protocol %q not found", name)
}

// OpenResource opens an address with the default options.
//
// Parameters:
//   - address: the address. Refer to [ProtocolOf].
//   - write: true for output.
func OpenResource(address string, write bool) (Resource, error) {
	a := Access{Direction: ForReading}
	if write {
		a.Direction = ForWriting
	}
	return a.Open(address)
}

// Open opens an address.
//
// Parameters:
//   - address: the address. Refer to [ProtocolOf].
func (a *Access) Open(address string) (Resource, error) {
	p, err := ProtocolOf(address)
	if err != nil {
		return nil, err
	}
	if a.Closed {
		return nil, fmt.Errorf("%s: %w", address, errClosed)
	}
	own := *a
	if own.Direction == 0 {
		own.Direction = ForReading
	}
	if own.Context == nil {
		own.Context = context.Background()
	}
	if own.Warn == nil {
		own.Warn = func(string) {}
	}
	// The limits of the program have priority, because a file must not change them.
	if own.Allowed == "" {
		own.Allowed = own.Options["protocol_whitelist"]
	}
	if own.Blocked == "" {
		own.Blocked = own.Options["protocol_blacklist"]
	}
	if err := own.Permits(p.Name); err != nil {
		return nil, err
	}
	if own.Allowed == "" {
		own.Allowed = p.Allowed
	}
	if err := own.Context.Err(); err != nil {
		return nil, err
	}
	return p.Open(address, &own)
}

// Permits returns an error if the lists do not permit a protocol.
//
// Parameters:
//   - name: the name of the protocol.
func (a *Access) Permits(name string) error {
	if a.Allowed != "" && !inList(name, a.Allowed) {
		return fmt.Errorf("protocol %q is not on the list of permitted protocols %q", name, a.Allowed)
	}
	if inList(name, a.Blocked) {
		return fmt.Errorf("protocol %q is on the list of blocked protocols %q", name, a.Blocked)
	}
	return nil
}

// With returns a copy with different options, to open an address that is a part of this one.
//
// Parameters:
//   - direction: the direction of the new resource.
//   - options: the options that replace or complete the options of the user.
func (a *Access) With(direction Direction, options map[string]string) *Access {
	own := *a
	own.Direction = direction
	own.Options = map[string]string{}
	maps.Copy(own.Options, a.Options)
	maps.Copy(own.Options, options)
	return &own
}

// ReadOptions reads the options of a protocol. The options in the address have priority.
//
// Parameters:
//   - address: the address. The options are after a question mark, such as "udp://host:1?ttl=2". It can be empty.
//   - read: the function that reads the options.
func (a *Access) ReadOptions(address string, read func(o *avutil.Options)) error {
	names, values := OptionNames(read), map[string]string{}
	for _, name := range names {
		if value, given := a.Options[name]; given {
			values[name] = value
		}
	}
	_, query, _ := strings.Cut(address, "?")
	for part := range strings.SplitSeq(query, "&") {
		name, value, hasValue := strings.Cut(part, "=")
		if !slices.Contains(names, name) {
			continue
		}
		if !hasValue {
			value = "1"
		} else if text, err := url.QueryUnescape(value); err == nil {
			value = text
		}
		values[name] = value
	}
	o := avutil.NewOptions(values)
	read(o)
	return o.Err()
}

// inList tells if a text is in a list.
//
// Parameters:
//   - text: the text.
//   - list: the list, with commas between its entries.
func inList(text, list string) bool { return slices.Contains(strings.Split(list, ","), text) }

// isProtocolName tells if the text before a colon can be the name of a protocol.
//
// Parameters:
//   - s: the text. One letter is a Windows drive, not a protocol.
func isProtocolName(s string) bool {
	if len(s) < 2 {
		return false
	}
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("+-.", c) >= 0) {
			return false
		}
	}
	return true
}
