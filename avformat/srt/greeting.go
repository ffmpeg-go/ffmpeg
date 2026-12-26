// The first messages of an SRT connection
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

package srt

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// These are the types of a [greeting].
const (
	greetWave       = 0  // The first message if the two programs call each other.
	greetInduction  = 1  // The first message of a caller, and its answer.
	greetConclusion = -1 // The message with the options, and its answer.
	greetAgreement  = -2 // The last message if the two programs call each other.
	greetRejection  = 1000
)

// These are the parts that a [greeting] can have after its constant part.
const (
	extensionOptions       = 1
	extensionOptionsAnswer = 2
	extensionKeys          = 3
	extensionKeysAnswer    = 4
	extensionStream        = 5 // The name of the stream.
	extensionCongestion    = 6
	extensionFilter        = 7
	extensionGroup         = 8
)

// These are the flags that tell which extensions exist.
const (
	hasOptions = 1
	hasKeys    = 2
	hasConfig  = 4
)

const (
	oldVersion       = 4
	version          = 5
	magic            = 0x4A17 // It shows that the listener knows version 5.
	oldExtension     = 2
	libraryVersion   = 0x010503 // The version of the library libsrt that has the same functions.
	greetingSize     = 48
	congestionLive   = "live"
	congestionFile   = "file"
	largestStreamID  = 512
	keysNoPassword   = 3
	keysBadPassword  = 4
	largestLatency   = 65535 * time.Millisecond
	keySizeUnit      = 8
	stateMessageSize = 4
)

// These flags tell how a program sends and receives.
const (
	sendsWithTime     = 1
	receivesWithTime  = 2
	canEncrypt        = 4
	dropsLatePackets  = 8
	reportsAllLosses  = 16
	marksSentAgain    = 32
	hasStreamsOfBytes = 64
)

// extension is one part of a greeting.
type extension struct {
	kind     uint16
	contents []byte
}

// greeting is a message before the connection is open.
type greeting struct {
	version    uint32
	encryption uint16 // The size of the key, divided by 8.
	flags      uint16
	first      uint32 // The number of the first packet.
	segment    uint32 // The largest size of a packet, with the headers of the network.
	window     uint32
	kind       int32
	id         uint32 // The number of the socket of the sender.
	cookie     uint32 // The listener finds with it that the address of the caller is correct.
	address    netip.Addr
	extensions []extension
}

// append writes the message.
//
// Parameters:
//   - b: the function adds the message here.
func (g *greeting) append(b []byte) []byte {
	order := binary.BigEndian
	b = order.AppendUint32(b, g.version)
	b = order.AppendUint16(order.AppendUint16(b, g.encryption), g.flags)
	for _, v := range []uint32{g.first, g.segment, g.window, uint32(g.kind), g.id, g.cookie} {
		b = order.AppendUint32(b, v)
	}
	var ip [16]byte
	copy(ip[:], swapWords(g.address.AsSlice()))
	b = append(b, ip[:]...)
	for _, e := range g.extensions {
		b = order.AppendUint16(order.AppendUint16(b, e.kind), uint16(len(e.contents)/4))
		b = append(b, e.contents...)
	}
	return b
}

// parseGreeting reads a message.
//
// Parameters:
//   - b: the message.
func parseGreeting(b []byte) (*greeting, error) {
	if len(b) < greetingSize {
		return nil, errShort
	}
	order := binary.BigEndian
	g := &greeting{
		version: order.Uint32(b), encryption: order.Uint16(b[4:]), flags: order.Uint16(b[6:]), first: order.Uint32(b[8:]) % sequenceNumbers,
		segment: order.Uint32(b[12:]), window: order.Uint32(b[16:]), kind: int32(order.Uint32(b[20:])), id: order.Uint32(b[24:]),
		cookie: order.Uint32(b[28:]),
	}
	if g.version < version || g.kind == greetInduction || g.flags == 0 {
		return g, nil
	}
	for b = b[greetingSize:]; len(b) >= 4; {
		size := 4 + 4*int(order.Uint16(b[2:]))
		if size > len(b) {
			return nil, errShort
		}
		g.extensions = append(g.extensions, extension{order.Uint16(b), b[4:size]})
		b = b[size:]
	}
	return g, nil
}

// find returns the contents of an extension, or nil.
//
// Parameters:
//   - kind: the type of the extension.
func (g *greeting) find(kind uint16) []byte {
	for _, e := range g.extensions {
		if e.kind == kind {
			return e.contents
		}
	}
	return nil
}

// add adds an extension.
//
// Parameters:
//   - kind: the type.
//   - contents: the contents. The size must be a multiple of 4.
//   - flag: tells that this extension exists.
func (g *greeting) add(kind uint16, contents []byte, flag uint16) {
	g.extensions = append(g.extensions, extension{kind, contents})
	g.flags |= flag
}

// swapWords changes the order of the bytes in each group of 4 bytes. The protocol has texts and addresses in this order.
//
// Parameters:
//   - b: the bytes. The function adds zeros if the last group is not complete.
func swapWords(b []byte) []byte {
	b = append(slices.Clone(b), make([]byte, -len(b)&3)...)
	for group := range slices.Chunk(b, 4) {
		slices.Reverse(group)
	}
	return b
}

// text returns the text in an extension.
//
// Parameters:
//   - kind: the type of the extension.
func (g *greeting) text(kind uint16) string {
	return string(bytes.TrimRight(swapWords(g.find(kind)), "\x00"))
}

// rejection is the error if the other program does not accept the connection.
type rejection int

// These are the reasons for a rejection.
const (
	rejectUnknown     rejection = 0
	rejectOther       rejection = 2
	rejectBadMessage  rejection = 4
	rejectOldVersion  rejection = 8
	rejectCookie      rejection = 9
	rejectBadPassword rejection = 10
	rejectNoPassword  rejection = 11
	rejectMode        rejection = 12
	rejectCongestion  rejection = 13
	rejectFilter      rejection = 14
	rejectGroup       rejection = 15
)

// rejections has the texts of the reasons, in the order of their numbers.
var rejections = []string{
	"unknown reason", "an error of its system", "it does not want this connection", "it has not sufficient resources", "a message is not correct",
	"it has too many connections", "an internal error", "it ends its work", "the version is too old", "the two programs have the same number",
	"the password is not correct", "only one of the two programs has a password", "a different mode for messages", "a different type of transmission",
	"an unknown packet filter", "it does not know groups of connections", "the time ended", "the encryption mode is different",
}

// Error implements the interface error.
func (r rejection) Error() string {
	if r >= 0 && int(r) < len(rejections) {
		return "the other program rejected the connection: " + rejections[r]
	}
	const firstPublic, firstPrivate = 1000, 2000
	if r >= firstPublic && r < firstPrivate {
		return fmt.Sprintf("the server rejected the connection with the status %d", r-firstPublic)
	}
	return fmt.Sprintf("the other program rejected the connection with the number %d", int(r))
}

// settings is the result of the first messages.
type settings struct {
	peer                 uint32 // The number of the other socket.
	first, peerFirst     uint32 // The numbers of the first packets in the two directions.
	window               int    // The number of packets for which the other program has memory.
	peerStart            time.Time
	latency, peerLatency time.Duration
	keys                 *keys  // It is nil without encryption.
	answer               []byte // The last message. The program sends it again if the other program did not get it.
}

// extension returns the extension with the options.
//
// Parameters:
//   - latency: the delay of the packets that this program receives.
//   - peerLatency: the delay of the packets that it sends.
func (o *options) extension(latency, peerLatency time.Duration) []byte {
	flags := uint32(canEncrypt | marksSentAgain)
	if !o.isFile {
		flags |= sendsWithTime | receivesWithTime
		if o.dropsLate {
			flags |= dropsLatePackets
		}
	}
	if o.reportsLoss {
		flags |= reportsAllLosses
	}
	if !o.hasMessages {
		flags |= hasStreamsOfBytes
	}
	delays := uint32(latency.Milliseconds())<<16 | uint32(peerLatency.Milliseconds())
	order := binary.BigEndian
	return order.AppendUint32(order.AppendUint32(order.AppendUint32(nil, libraryVersion), flags), delays)
}

// request adds the extensions of the program that starts the connection.
//
// Parameters:
//   - g: gets the extensions.
//   - k: the keys, or nil.
func (o *options) request(g *greeting, k *keys) error {
	g.add(extensionOptions, o.extension(o.receiveLatency, o.sendLatency), hasOptions)
	if o.streamID != "" {
		g.add(extensionStream, swapWords([]byte(o.streamID)), hasConfig)
	}
	if o.isFile {
		g.add(extensionCongestion, swapWords([]byte(congestionFile)), hasConfig)
	}
	if k == nil {
		return nil
	}
	message, err := k.message(evenKey)
	if err != nil {
		return err
	}
	g.encryption = uint16(k.size() / keySizeUnit)
	g.add(extensionKeys, message, hasKeys)
	return nil
}

// readOptions reads the extension with the options. The result is a [rejection] if this program cannot accept them.
//
// Parameters:
//   - g: the message of the other program.
//   - kind: extensionOptions or extensionOptionsAnswer.
//   - r: gets the values. The delays are those of the other program.
func (o *options) readOptions(g *greeting, kind uint16, r *settings) error {
	b := g.find(kind)
	const size = 12
	if len(b) < size {
		return rejectBadMessage
	}
	order := binary.BigEndian
	if number := order.Uint32(b); number < uint32(o.leastVersion) {
		return rejectOldVersion
	}
	flags, delays := order.Uint32(b[4:]), order.Uint32(b[8:])
	if kind == extensionOptions && (flags&hasStreamsOfBytes == 0) != o.hasMessages { // An answer does not always have the flag.
		return rejectMode
	}
	r.latency, r.peerLatency = time.Duration(delays&0xFFFF)*time.Millisecond, time.Duration(delays>>16)*time.Millisecond
	r.peer, r.peerFirst, r.window = g.id, g.first, int(min(g.window, sequenceNumbers/4))
	return nil
}

// answer examines the request of the other program, and adds the answers.
//
// Parameters:
//   - g: the request.
//   - to: gets the extensions of the answer.
func (o *options) answer(g, to *greeting) (r settings, err error) {
	switch {
	case g.find(extensionGroup) != nil:
		return r, rejectGroup
	case g.find(extensionFilter) != nil:
		return r, rejectFilter
	}
	if err := o.readOptions(g, extensionOptions, &r); err != nil {
		return r, err
	}
	mode := g.text(extensionCongestion)
	if mode == "" {
		mode = congestionLive
	}
	if mode == congestionLive == o.isFile {
		return r, rejectCongestion
	}
	r.latency, r.peerLatency = max(r.latency, o.receiveLatency), max(r.peerLatency, o.sendLatency)
	to.add(extensionOptionsAnswer, o.extension(r.latency, r.peerLatency), hasOptions)
	if o.isFile {
		to.add(extensionCongestion, swapWords([]byte(congestionFile)), hasConfig)
	}

	message := g.find(extensionKeys)
	if message == nil {
		if o.password != "" && o.needsEncryption {
			return r, rejectNoPassword
		}
		return r, nil
	}
	state, reason := uint32(keysNoPassword), rejectNoPassword
	if o.password != "" {
		k := &keys{password: o.password}
		if k.read(message) == nil {
			r.keys = k
			to.encryption = uint16(k.size() / keySizeUnit)
			to.add(extensionKeysAnswer, message, hasKeys)
			return r, nil
		}
		state, reason = keysBadPassword, rejectBadPassword
	}
	if o.needsEncryption {
		return r, reason
	}
	to.add(extensionKeysAnswer, binary.BigEndian.AppendUint32(nil, state), hasKeys)
	return r, nil
}

// conclude examines the answer of the other program.
//
// Parameters:
//   - g: the answer.
//   - k: the keys from the request, or nil.
func (o *options) conclude(g *greeting, k *keys) (r settings, err error) {
	if err := o.readOptions(g, extensionOptionsAnswer, &r); err != nil {
		return r, err
	}
	r.keys = k
	message := g.find(extensionKeysAnswer)
	switch {
	case !o.needsEncryption:
	case k == nil && len(message) > stateMessageSize, k != nil && message == nil:
		return r, rejectNoPassword
	case k != nil && len(message) == stateMessageSize:
		if binary.BigEndian.Uint32(message) == keysNoPassword {
			return r, rejectNoPassword
		}
		return r, rejectBadPassword
	}
	return r, nil
}
