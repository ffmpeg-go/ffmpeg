// Control messages of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"fmt"
	"io"
	"math"
)

// messageKind is the type of a control message. Refer to section 9 of the transport specification.
type messageKind uint64

// These are the control messages.
const (
	requestUpdate      messageKind = 0x02
	subscribe          messageKind = 0x03
	subscribeOK        messageKind = 0x04
	requestError       messageKind = 0x05
	publishNamespace   messageKind = 0x06
	requestOK          messageKind = 0x07
	namespaceFound     messageKind = 0x08
	publishDone        messageKind = 0x0B
	namespaceDone      messageKind = 0x0E
	goAway             messageKind = 0x10
	fetch              messageKind = 0x16
	publish            messageKind = 0x1D
	publishStateNotify messageKind = 0x22
	trackStatus        messageKind = 0x0D
	subscribeNamespace messageKind = 0x50
	subscribeTracks    messageKind = 0x51
	setup              messageKind = 0x2F00
)

// part is one field of a control message.
type part int

// These are the parts of the control messages.
const (
	requestPart part = iota
	namespacePart
	namePart
	aliasPart
	parametersPart
	propertiesPart
	codePart
	countPart
	reasonPart
	addressPart
)

// layouts lists the parts of each control message in their order.
var layouts = map[messageKind][]part{
	setup:              {propertiesPart},
	goAway:             {addressPart, countPart},
	requestOK:          {parametersPart, propertiesPart},
	requestError:       {codePart, countPart, reasonPart, propertiesPart},
	requestUpdate:      {requestPart, parametersPart},
	subscribe:          {requestPart, namespacePart, namePart, parametersPart},
	subscribeOK:        {aliasPart, parametersPart, propertiesPart},
	publish:            {requestPart, namespacePart, namePart, aliasPart, parametersPart, propertiesPart},
	publishDone:        {codePart, countPart, reasonPart},
	publishStateNotify: {parametersPart},
	fetch:              {requestPart, namespacePart, namePart, parametersPart},
	trackStatus:        {requestPart, namespacePart, namePart, parametersPart},
	publishNamespace:   {requestPart, namespacePart, parametersPart},
	subscribeNamespace: {requestPart, namespacePart, parametersPart},
	subscribeTracks:    {requestPart, namespacePart, parametersPart},
	namespaceFound:     {namespacePart},
	namespaceDone:      {namespacePart},
}

// message is a control message. A message uses only the fields that are in its layout.
type message struct {
	kind       messageKind
	request    uint64 // The number of the request. The numbers of a client are even, and the numbers of a server are odd.
	track      trackName
	alias      uint64 // The number that replaces the name of the track in the media streams.
	parameters []parameter
	properties properties
	code       uint64 // The reason for an error or for the end of a track.
	count      uint64 // A time limit or a number of streams.
	reason     string
	address    string
}

// These are the limits of a control message.
const (
	largestMessage = math.MaxUint16
	longestReason  = 1024
	longestAddress = 8192
)

// appendTo writes the message at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
func (m *message) appendTo(dst []byte) []byte {
	var body []byte
	for _, p := range layouts[m.kind] {
		switch p {
		case requestPart:
			body = appendNumber(body, m.request)
		case namespacePart:
			body = appendNamespace(body, m.track.namespace)
		case namePart:
			body = appendBytes(body, m.track.name)
		case aliasPart:
			body = appendNumber(body, m.alias)
		case parametersPart:
			body = appendParameters(body, m.parameters)
		case propertiesPart:
			body = m.properties.appendTo(body)
		case codePart:
			body = appendNumber(body, m.code)
		case countPart:
			body = appendNumber(body, m.count)
		case reasonPart:
			body = appendBytes(body, m.reason)
		case addressPart:
			body = appendBytes(body, m.address)
		}
	}
	return appendBytes(appendNumber(dst, uint64(m.kind)), body)
}

// readMessage reads a control message from a stream. The error is [io.EOF] if the stream ends before the message.
//
// Parameters:
//   - r: the stream.
func readMessage(r byteReader) (*message, error) {
	kind, err := readNumber(r)
	if err != nil {
		return nil, err
	}
	return readBody(r, messageKind(kind))
}

// readBody reads a control message after its type.
//
// Parameters:
//   - r: the stream.
//   - kind: the type of the message.
func readBody(r byteReader, kind messageKind) (*message, error) {
	layout, known := layouts[kind]
	if !known {
		return nil, &sessionError{code: unexpectedMessage, text: fmt.Sprintf("the type %#x of a message is not known", uint64(kind))}
	}
	size, err := readNumber(r)
	if err != nil {
		return nil, incomplete(err)
	}
	if size > largestMessage {
		return nil, &sessionError{code: fieldTooLong, text: "a control message is too long"}
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, incomplete(err)
	}
	return parseBody(kind, layout, body)
}

// parseBody reads the parts of a control message.
//
// Parameters:
//   - kind: the type of the message.
//   - layout: the parts.
//   - body: the data.
func parseBody(kind messageKind, layout []part, body []byte) (*message, error) {
	f, m := fields{data: body}, &message{kind: kind}
	for _, p := range layout {
		switch p {
		case requestPart:
			m.request = f.number()
		case namespacePart:
			m.track.namespace = f.namespace()
		case namePart:
			m.track.name = string(f.bytes(longestName))
		case aliasPart:
			m.alias = f.number()
		case parametersPart:
			m.parameters = f.parameters()
		case propertiesPart:
			m.properties = f.properties()
		case codePart:
			m.code = f.number()
		case countPart:
			m.count = f.number()
		case reasonPart:
			m.reason = string(f.bytes(longestReason))
		case addressPart:
			m.address = string(f.bytes(longestAddress))
		}
	}
	if f.err == nil && len(f.data) > 0 {
		f.fail(malformedMessage, "a message is too long")
	}
	return m, f.err
}

// parameter is an option of a request. Only the other side of the connection gets it.
type parameter struct {
	kind  uint64
	value uint64      // For a number, a byte, or the group of a location.
	more  uint64      // For the object of a location.
	data  []byte      // For data with a length.
	list  []uint64    // For a filter: its type and the numbers after it.
	inner []parameter // For the parameters of a part of the request.
}

// These are the numbers of the parameters that the program uses.
const (
	tokenParameter         = 0x03
	largestObjectParameter = 0x09
	pausedParameter        = 0x11
	filterParameter        = 0x21
	fillParameter          = 0x23
)

// parameterForm tells how a message contains the value of a parameter.
type parameterForm int

// These are the values of [parameterForm].
const (
	numberForm parameterForm = iota + 1
	byteForm
	locationForm
	dataForm
	filterForm
	innerForm
	namespaceForm
)

// parameterForms lists all parameters. There is no way to ignore a parameter that is not known, because it can have each form.
var parameterForms = map[uint64]parameterForm{
	0x02: numberForm,                                                               // The time limit for an object.
	0x04: numberForm,                                                               // The time limit for the start of the track.
	0x06: numberForm,                                                               // The time limit for a subgroup.
	0x08: numberForm,                                                               // The time until the end of the request.
	0x0A: numberForm,                                                               // The time limit for the older objects.
	0x20: byteForm,                                                                 // The priority.
	0x22: byteForm,                                                                 // The order of the groups.
	0x25: dataForm, 0x26: dataForm, 0x27: dataForm, 0x28: dataForm, 0x29: dataForm, // The filters for numbers and properties.
	0x32:                   numberForm, // A request to start a new group.
	0x34:                   namespaceForm,
	0x35:                   byteForm,   // Tells if the answer contains the properties of the track.
	0x36:                   numberForm, // The number of the request that caused this message.
	tokenParameter:         dataForm,
	largestObjectParameter: locationForm,
	pausedParameter:        byteForm,
	filterParameter:        filterForm,
	fillParameter:          innerForm,
}

// filterSizes contains the number of fields after each type of a location filter.
var filterSizes = [6]int{0, 1, 2, 3, 4, 0}

// fromCurrentGroup is a filter that starts at the first object of the current group.
var fromCurrentGroup = parameter{kind: filterParameter, list: []uint64{1, 1}}

// appendParameters writes the number of parameters and the parameters at the end of a buffer. Their numbers must be in ascending order.
//
// Parameters:
//   - dst: the buffer.
//   - list: the parameters.
func appendParameters(dst []byte, list []parameter) []byte {
	dst = appendNumber(dst, uint64(len(list)))
	last := uint64(0)
	for _, p := range list {
		dst = appendNumber(dst, p.kind-last)
		last = p.kind
		switch parameterForms[p.kind] {
		case numberForm:
			dst = appendNumber(dst, p.value)
		case byteForm:
			dst = append(dst, byte(p.value))
		case locationForm:
			dst = appendNumber(appendNumber(dst, p.value), p.more)
		case dataForm:
			dst = appendBytes(dst, p.data)
		case filterForm:
			for _, v := range p.list {
				dst = appendNumber(dst, v)
			}
		case innerForm:
			dst = appendParameters(dst, p.inner)
		case namespaceForm:
			dst = append(dst, p.data...)
		}
	}
	return dst
}

// parameters reads the number of parameters and the parameters.
func (f *fields) parameters() []parameter { return f.someParameters(true) }

// someParameters reads parameters.
//
// Parameters:
//   - permitsInner: true if a parameter can contain other parameters.
func (f *fields) someParameters(permitsInner bool) (list []parameter) {
	count, kind := f.number(), uint64(0)
	for i := uint64(0); i < count && f.err == nil; i++ {
		delta := f.number()
		if delta > math.MaxUint64-kind {
			f.fail(deltaOverflow, "the number of a parameter is too large")
			break
		}
		kind += delta
		p := parameter{kind: kind}
		switch form := parameterForms[kind]; {
		case form == numberForm:
			p.value = f.number()
		case form == byteForm:
			if b := f.take(1); b != nil {
				p.value = uint64(b[0])
			}
		case form == locationForm:
			p.value, p.more = f.number(), f.number()
		case form == dataForm:
			p.data = f.bytes(largestMessage)
		case form == filterForm:
			p.list = f.filter()
		case form == innerForm && permitsInner:
			p.inner = f.someParameters(false)
		case form == namespaceForm:
			p.data = appendNamespace(nil, f.namespace())
		default:
			f.fail(badParameter, fmt.Sprintf("the parameter %#x is not known", kind))
		}
		list = append(list, p)
	}
	return list
}

// filter reads the type of a location filter and its fields.
func (f *fields) filter() []uint64 {
	kind := f.number()
	if kind >= uint64(len(filterSizes)) {
		f.fail(badParameter, "the type of a location filter is not correct")
		return nil
	}
	list := []uint64{kind}
	for range filterSizes[kind] {
		list = append(list, f.number())
	}
	return list
}

// parameter returns a parameter of the message, or nil.
//
// Parameters:
//   - kind: the number of the parameter.
func (m *message) parameter(kind uint64) *parameter {
	for i := range m.parameters {
		if m.parameters[i].kind == kind {
			return &m.parameters[i]
		}
	}
	return nil
}
