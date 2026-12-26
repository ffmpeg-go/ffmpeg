// Errors of Media over QUIC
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
	"errors"
	"fmt"
	"io"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/webtransport-go"
)

// closeCode is the reason for the end of a session. Refer to section 12.2 of the transport specification.
type closeCode uint64

// These are the reasons that the program uses.
const (
	noError             closeCode = 0x0
	internalError       closeCode = 0x1
	unauthorized        closeCode = 0x2
	protocolViolation   closeCode = 0x3
	badRequestNumber    closeCode = 0x4
	duplicateAlias      closeCode = 0x5
	malformedProperty   closeCode = 0x6
	invalidPath         closeCode = 0x8
	malformedPath       closeCode = 0x9
	goAwayTimeout       closeCode = 0x10
	messageTimeout      closeCode = 0x11
	streamTimeout       closeCode = 0x12
	invalidAuthority    closeCode = 0x19
	malformedAuthority  closeCode = 0x1A
	badStreamHeader     closeCode = 0x200
	malformedObject     closeCode = 0x201
	badObjectStatus     closeCode = 0x202
	truncatedObject     closeCode = 0x203
	malformedMessage    closeCode = 0x300
	invalidField        closeCode = 0x301
	badNamespace        closeCode = 0x302
	unexpectedMessage   closeCode = 0x303
	roleViolation       closeCode = 0x304
	badParameter        closeCode = 0x305
	closedControlStream closeCode = 0x306
	deltaOverflow       closeCode = 0x400
	fieldTooLong        closeCode = 0x401
)

// closeNames has the descriptions of the reasons.
var closeNames = map[closeCode]string{
	internalError: "internal error", unauthorized: "the user or the password is not correct", protocolViolation: "protocol violation",
	badRequestNumber: "incorrect request number", duplicateAlias: "two tracks have the same number", malformedProperty: "incorrect property",
	invalidPath: "the server does not have this path", malformedPath: "incorrect path", goAwayTimeout: "the client did not go to a different server",
	messageTimeout: "no answer to a message", streamTimeout: "a stream stopped", invalidAuthority: "the server does not have this host name",
	malformedAuthority: "incorrect host name", badStreamHeader: "incorrect stream header", malformedObject: "incorrect object",
	badObjectStatus: "incorrect object status", truncatedObject: "incomplete object", malformedMessage: "incorrect message",
	invalidField: "incorrect field", badNamespace: "incorrect namespace", unexpectedMessage: "unexpected message",
	roleViolation: "a message is not permitted here", badParameter: "incorrect parameter", closedControlStream: "the control stream is closed",
	deltaOverflow: "a number is too large", fieldTooLong: "a field is too long",
}

// sessionError is a problem that ends the session.
type sessionError struct {
	code closeCode
	text string
}

// Error implements [error].
func (e *sessionError) Error() string { return "MoQ: " + e.text }

// requestCode is the reason why the other side rejects a request. Refer to section 12.3 of the transport specification.
type requestCode uint64

// These are the reasons that the program sends.
const (
	requestNotSupported requestCode = 0x3
	requestUnavailable  requestCode = 0xA
	requestUnknownTrack requestCode = 0x10
	requestUninterested requestCode = 0x20
)

// requestNames has the descriptions of the reasons.
var requestNames = map[requestCode]string{
	0x0: "internal error", 0x1: "the user or the password is not correct", 0x2: "timeout", requestNotSupported: "not supported",
	0x4: "incorrect password", 0x5: "the password is too old", 0x6: "the server stops", 0x9: "the server is too busy", requestUnavailable: "not available",
	requestUnknownTrack: "the track does not exist", 0x11: "incorrect range", 0x12: "the track is damaged",
	requestUninterested: "the receiver does not want the track", 0x31: "the namespace has too many tracks", 0x33: "a property is not supported",
	0x34: "the track is on a different server", 0x35: "the filters conflict", 0x36: "incorrect filter",
}

// refusal is the error if the other side rejects a request.
type refusal struct {
	code   requestCode
	reason string
}

// Error implements [error].
func (r *refusal) Error() string {
	name := requestNames[r.code]
	if name == "" {
		name = fmt.Sprintf("error %#x", uint64(r.code))
	}
	if r.reason != "" {
		name += " (" + r.reason + ")"
	}
	return name
}

// explain changes the error of the connection into a description. The result is [io.EOF] if the other side ended the session without a problem.
//
// Parameters:
//   - err: the error.
func explain(err error) error {
	var code closeCode
	var text string
	var native *quic.ApplicationError
	var web *webtransport.SessionError
	switch {
	case errors.As(err, &native) && native.Remote:
		code, text = closeCode(native.ErrorCode), native.ErrorMessage
	case errors.As(err, &web) && web.Remote:
		code, text = closeCode(web.ErrorCode), web.Message
	default:
		return err
	}
	if code == noError {
		return io.EOF
	}
	name := closeNames[code]
	if name == "" {
		name = fmt.Sprintf("error %#x", uint64(code))
	}
	if text != "" {
		name += " (" + text + ")"
	}
	return fmt.Errorf("MoQ: the other side closed the session: %s", name)
}
