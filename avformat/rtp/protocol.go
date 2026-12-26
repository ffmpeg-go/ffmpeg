// SRTP protocol
// Copyright (c) 2012 Martin Storsjo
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

// Ported to Go from libavformat/srtpproto.c in FFmpeg 9.1.

package rtp

import (
	"cmp"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "srtp", Options: avformat.OptionNames(new(cipherOptions).read), Open: openEncrypted})
}

// cipherOptions has the options of the protocol "srtp".
type cipherOptions struct{ inputSuite, inputKey, outputSuite, outputKey string }

// read reads the options.
//
// Parameters:
//   - o: the options.
func (c *cipherOptions) read(o *avutil.Options) {
	c.inputSuite, c.inputKey = o.String("srtp_in_suite", ""), o.String("srtp_in_params", "")
	c.outputSuite, c.outputKey = o.String("srtp_out_suite", ""), o.String("srtp_out_params", "")
}

// encrypted is an RTP connection that encrypts and decrypts the packets.
type encrypted struct {
	avformat.Resource // The RTP connection.
	cipherOptions
	input, output *Cipher // They are nil if the user did not give a key.
	packet        []byte  // The memory for a packet.
	rest          []byte  // The part of the last packet that did not fit in the buffer.
	limit         int
}

// openEncrypted opens "srtp://host:port".
//
// Parameters: refer to [avformat.Protocol].
func openEncrypted(address string, a *avformat.Access) (avformat.Resource, error) {
	const largestPacket, overhead = 1500, 14 // The encryption adds 14 bytes to the reports.
	e := &encrypted{packet: make([]byte, 1<<16)}
	if err := a.ReadOptions(address, e.read); err != nil {
		return nil, err
	}
	for _, d := range []struct {
		suite, key string
		target     **Cipher
	}{{e.inputSuite, e.inputKey, &e.input}, {e.outputSuite, e.outputKey, &e.output}} {
		if d.suite == "" || d.key == "" {
			continue
		}
		c, err := NewCipher(d.suite, d.key)
		if err != nil {
			return nil, fmt.Errorf("SRTP: %w", err)
		}
		*d.target = c
	}
	lower := avformat.SplitAddress(address)
	lower.Scheme = "rtp"
	var err error
	if e.Resource, err = a.Open(lower.String()); err != nil {
		return nil, err
	}
	e.limit = largestPacket
	if r, ok := e.Resource.(avformat.PacketResource); ok {
		e.limit = min(cmp.Or(r.MaxPacketSize(), largestPacket), largestPacket)
	}
	e.limit -= overhead
	return e, nil
}

// encryption implements [encryptedResource].
func (e *encrypted) encryption() (suite, key string) { return e.outputSuite, e.outputKey }

// MaxPacketSize implements [avformat.PacketResource].
func (e *encrypted) MaxPacketSize() int { return e.limit }

// Read implements [avformat.Resource]. It ignores packets that have a wrong signature.
func (e *encrypted) Read(b []byte) (int, error) {
	if e.input == nil {
		return e.Resource.Read(b)
	}
	for len(e.rest) == 0 {
		n, err := e.Resource.Read(e.packet)
		if err != nil {
			return 0, err
		}
		if n >= 2 {
			if data, err := e.input.Decrypt(e.packet[:n]); err == nil {
				e.rest = data
			}
		}
	}
	n := copy(b, e.rest)
	e.rest = e.rest[n:]
	return n, nil
}

// Write implements [avformat.Resource]. It sends one packet.
func (e *encrypted) Write(b []byte) (int, error) {
	if e.output == nil {
		return e.Resource.Write(b)
	}
	data, err := e.output.Encrypt(b)
	if err != nil {
		return 0, err
	}
	if _, err := e.Resource.Write(data); err != nil {
		return 0, err
	}
	return len(b), nil
}
