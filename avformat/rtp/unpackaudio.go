// RTP audio input
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2010 Fabrice Bellard
// Copyright (c) 2010 Romain Degez
// Copyright (c) 2015 Gilles Chanteperdrix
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

// Ported to Go from libavformat/rtpdec_ac3.c, rtpdec_amr.c, rtpdec_g726.c, rtpdec_ilbc.c,
// rtpdec_latm.c, rtpdec_mpa_robust.c, rtpdec_mpeg4.c and rtpdec_opus.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// number reads the value of a parameter. As in FFmpeg, a value that is not a number is zero.
//
// Parameters:
//   - value: the text.
func number(value string) int {
	n, _ := strconv.Atoi(value)
	return n
}

// ac3Unpacker receives AC-3. Refer to RFC 4184.
type ac3Unpacker struct {
	*Receiver
	assembly
	parts, expected int // The number of parts that arrived, and the number of parts of the frame.
}

// newAC3Unpacker makes an [ac3Unpacker].
//
// Parameters:
//   - r: the receiver.
func newAC3Unpacker(r *Receiver) (unpacker, error) { return &ac3Unpacker{Receiver: r}, nil }

// unpack implements [unpacker].
func (c *ac3Unpacker) unpack(a *arrival) error {
	const headerSize = 2
	if len(a.data) <= headerSize {
		return errShort
	}
	kind, count, data := a.data[0]&3, int(a.data[1]), a.data[headerSize:]
	switch kind {
	case 0: // Complete frames.
		if count == 0 {
			return errSize
		}
		c.emit(data)
		return nil
	case 1, 2: // The first part.
		c.start(a.time, data)
		c.parts, c.expected = 1, count
		return nil
	}
	if count != c.expected {
		c.open = false
		return errSize
	}
	if err := c.add(a.time, data); err != nil {
		return err
	}
	if c.parts++; !a.marker {
		return nil
	}
	frame := c.close()
	if c.parts != c.expected {
		return fmt.Errorf("%d parts of a frame are missing", c.expected-c.parts)
	}
	c.emit(frame)
	return nil
}

// These are the sizes of the frames of AMR without the first byte.
var (
	amrSizes     = [16]int{12, 13, 15, 17, 19, 20, 26, 31, 5}
	amrWideSizes = [16]int{17, 23, 32, 36, 40, 46, 50, 58, 60, 5, 5}
)

// amrUnpacker receives AMR. Refer to RFC 4867.
type amrUnpacker struct {
	*Receiver
	sizes    *[16]int
	aligned  bool // Each frame starts at a byte. The program does not support the other form.
	advanced bool // The stream uses a function that the program does not support.
}

// newAMRUnpacker returns the function that makes an [amrUnpacker].
//
// Parameters:
//   - sizes: the sizes of the frames.
func newAMRUnpacker(sizes *[16]int) func(r *Receiver) (unpacker, error) {
	return func(r *Receiver) (unpacker, error) {
		if r.Stream.Layout.Channels != 1 {
			return nil, errors.New("only AMR with one channel is supported")
		}
		return &amrUnpacker{Receiver: r, sizes: sizes}, nil
	}
}

// parameter implements [configurable].
func (m *amrUnpacker) parameter(name, value string) error {
	isSet := value == "" || number(value) != 0 // Some servers give "octet-align" without a value.
	switch name {
	case "octet-align":
		m.aligned = isSet
	case "crc", "interleaving":
		m.advanced = m.advanced || isSet
	case "channels":
		m.advanced = m.advanced || value != "" && number(value) != 1
	}
	return nil
}

// configure implements [configurable].
func (m *amrUnpacker) configure() error {
	if !m.aligned || m.advanced {
		return fmt.Errorf("this form of AMR: %w", avutil.ErrUnsupported)
	}
	return nil
}

// unpack implements [unpacker]. After the first byte come the headers of all frames, and then the contents of all frames.
func (m *amrUnpacker) unpack(a *arrival) error {
	const isNotLast, headerBits = 0x80, 0x7C
	count := 1
	for count < len(a.data) && a.data[count]&isNotLast != 0 {
		count++
	}
	if 1+count >= len(a.data) {
		return errShort
	}
	headers, speech := a.data[1:1+count], a.data[1+count:]
	frames := make([]byte, 0, len(a.data))
	for _, header := range headers {
		size := m.sizes[header>>3&15]
		if size > len(speech) {
			m.warn("RTP: an AMR packet is too short for its frames")
			break
		}
		frames = append(append(frames, header&headerBits), speech[:size]...)
		speech = speech[size:]
	}
	m.emit(frames)
	return nil
}

// newG726Unpacker returns the function that makes the unpacker for G.726.
//
// Parameters:
//   - bits: the number of bits in each sample.
func newG726Unpacker(bits int) func(r *Receiver) (unpacker, error) {
	return func(r *Receiver) (unpacker, error) {
		r.Stream.BitsPerCodedSample = bits
		r.Stream.BitRate = int64(bits) * int64(r.Stream.SampleRate)
		return &wholeUnpacker{r}, nil
	}
}

// ilbcUnpacker receives iLBC. Refer to RFC 3952.
type ilbcUnpacker struct{ wholeUnpacker }

// newILBCUnpacker makes an [ilbcUnpacker].
//
// Parameters:
//   - r: the receiver.
func newILBCUnpacker(r *Receiver) (unpacker, error) { return &ilbcUnpacker{wholeUnpacker{r}}, nil }

// parameter implements [configurable].
func (l *ilbcUnpacker) parameter(name, value string) error {
	if name != "mode" {
		return nil
	}
	switch value {
	case "20":
		l.Stream.BlockAlign = 38
	case "30":
		l.Stream.BlockAlign = 50
	default:
		return fmt.Errorf("the iLBC mode %q is not correct", value)
	}
	return nil
}

// configure implements [configurable].
func (l *ilbcUnpacker) configure() error {
	if l.Stream.BlockAlign == 0 {
		return errors.New("the iLBC mode is missing")
	}
	return nil
}

// opusUnpacker receives Opus. Refer to RFC 7587.
type opusUnpacker struct{ *Receiver }

// newOpusUnpacker makes an [opusUnpacker] and the header of the stream.
//
// Parameters:
//   - r: the receiver.
func newOpusUnpacker(r *Receiver) (unpacker, error) {
	const rate = 48000
	channels := r.Stream.Layout.Channels
	if channels > 2 {
		return nil, fmt.Errorf("RTP does not support Opus with %d channels", channels)
	}
	header := append([]byte("OpusHead"), 1, byte(channels), 0, 0)
	header = binary.LittleEndian.AppendUint32(header, rate)
	r.Stream.Extradata = append(header, 0, 0, 0)
	return &opusUnpacker{r}, nil
}

// parameter implements [configurable].
func (o *opusUnpacker) parameter(name, value string) error {
	if name == "sprop-maxcapturerate" {
		rate := number(value)
		if rate < 8000 || rate > 48000 {
			return fmt.Errorf("the rate %q is not from 8000 to 48000", value)
		}
		o.Stream.SampleRate = rate
	}
	return nil
}

// configure implements [configurable].
func (*opusUnpacker) configure() error { return nil }

// unpack implements [unpacker].
func (o *opusUnpacker) unpack(a *arrival) error {
	if len(a.data) == 0 {
		return errShort
	}
	o.emit(a.data).Duration = opusDuration(a.data)
	return nil
}

// opusDuration returns the number of samples in an Opus packet, or zero if it is not known. Refer to RFC 6716, section 3.1.
//
// Parameters:
//   - data: the packet. It must not be empty.
func opusDuration(data []byte) int64 {
	mode, count := int(data[0]>>3), int64(data[0]&3)
	var samples int64
	switch {
	case mode < 12:
		samples = max(480, int64(960*(mode&3)))
	case mode < 16:
		samples = 480 << (mode & 1)
	default:
		samples = 120 << (mode & 3)
	}
	switch count {
	case 0:
		return samples
	case 3:
		if len(data) < 2 {
			return 0
		}
		return samples * int64(data[1]&0x3F)
	}
	return samples * 2
}

// latmUnpacker receives AAC in the format LATM. Refer to RFC 6416.
type latmUnpacker struct {
	*Receiver
	assembly
}

// newLATMUnpacker makes a [latmUnpacker].
//
// Parameters:
//   - r: the receiver.
func newLATMUnpacker(r *Receiver) (unpacker, error) { return &latmUnpacker{Receiver: r}, nil }

// parameter implements [configurable].
func (l *latmUnpacker) parameter(name, value string) error {
	switch name {
	case "cpresent":
		if number(value) != 0 {
			l.warn("RTP: the program does not support LATM with the configuration in the stream")
		}
	case "config":
		config, err := hex.DecodeString(value)
		if err != nil {
			return err
		}
		r := bitio.NewReader(config)
		version, sameTime := r.Bits(1), r.Bits(1)
		r.Skip(6) // The number of frames in each packet.
		if programs, layers := r.Bits(4), r.Bits(3); version != 0 || sameTime != 1 || programs != 0 || layers != 0 {
			return fmt.Errorf("this LATM configuration: %w", avutil.ErrUnsupported)
		}
		if r.Left() <= 0 {
			return errShort
		}
		w := bitio.NewWriter(nil)
		for left := r.Left(); left > 0; left -= 8 {
			w.Bits(8, r.Bits(8))
		}
		l.Stream.Extradata = w.Bytes()
	}
	return nil
}

// configure implements [configurable].
func (*latmUnpacker) configure() error { return nil }

// unpack implements [unpacker]. Before each frame is its size. The size is the sum of the bytes until a byte is not 255.
func (l *latmUnpacker) unpack(a *arrival) error {
	if l.dropOld(a.time); !l.open {
		l.start(a.time)
	}
	if err := l.add(a.time, a.data); err != nil || !a.marker {
		return err
	}
	for data := l.close(); len(data) > 0; {
		size, last := 0, byte(255)
		for ; len(data) > 0 && last == 255; data = data[1:] {
			last = data[0]
			size += int(last)
		}
		if size > len(data) {
			return errSize
		}
		l.emit(data[:size])
		data = data[size:]
	}
	return nil
}

// aduUnpacker receives MP3 in a form in which each frame has all its data. Refer to RFC 5219.
type aduUnpacker struct {
	*Receiver
	assembly
	size int // The size of the open frame.
}

// newADUUnpacker makes an [aduUnpacker].
//
// Parameters:
//   - r: the receiver.
func newADUUnpacker(r *Receiver) (unpacker, error) { return &aduUnpacker{Receiver: r}, nil }

// unpack implements [unpacker].
func (u *aduUnpacker) unpack(a *arrival) error {
	const isContinuation, isLong = 0x80, 0x40
	for data := a.data; len(data) > 0; {
		if len(data) < 2 {
			return errShort
		}
		flags, size, header := data[0], int(data[0]&0x3F), 1
		if flags&isLong != 0 {
			size, header = int(binary.BigEndian.Uint16(data)&0x3FFF), 2
		}
		data = data[header:]
		switch {
		case flags&isContinuation != 0:
			if u.open && size != u.size {
				u.open = false
				return errSize
			}
			if err := u.add(a.time, data); err != nil {
				return err
			}
			if len(u.data) >= u.size {
				u.emit(u.close())
			}
			return nil
		case size > len(data):
			u.start(a.time, data)
			u.size = size
			return nil
		}
		u.emit(data[:size])
		data = data[size:]
	}
	return nil
}

// auHeader is the header of an access unit.
type auHeader struct{ size, index int }

// aacUnpacker receives AAC. Refer to RFC 3640.
type aacUnpacker struct {
	mpeg4Unpacker
	assembly
	sizeBits, indexBits int // The number of bits for each part of a header.
	size                int // The size of the open frame.
}

// newAACUnpacker makes an [aacUnpacker].
//
// Parameters:
//   - r: the receiver.
func newAACUnpacker(r *Receiver) (unpacker, error) {
	return &aacUnpacker{mpeg4Unpacker: mpeg4Unpacker{wholeUnpacker{r}}}, nil
}

// parameter implements [configurable].
func (c *aacUnpacker) parameter(name, value string) error {
	bits := map[string]*int{"sizelength": &c.sizeBits, "indexlength": &c.indexBits}
	if target := bits[strings.ToLower(name)]; target != nil {
		n, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		if n < 0 || n > 32 {
			return fmt.Errorf("the value %d is not from 0 to 32", n)
		}
		*target = n
		return nil
	}
	if name == "bitrate" {
		c.Stream.BitRate = int64(number(value))
	}
	return c.mpeg4Unpacker.parameter(name, value)
}

// headers reads the headers of the access units.
//
// Parameters:
//   - data: the payload.
//
// The second result is the data after the headers.
func (c *aacUnpacker) headers(data []byte) ([]auHeader, []byte, error) {
	if len(data) < 2 {
		return nil, nil, errShort
	}
	bits := int(binary.BigEndian.Uint16(data))
	size, each := (bits+7)/8, c.sizeBits+c.indexBits
	if data = data[2:]; bits == 0 || size > len(data) || each == 0 || bits%each != 0 {
		return nil, nil, fmt.Errorf("the headers of the access units: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data[:size])
	units := make([]auHeader, bits/each)
	for i := range units {
		units[i] = auHeader{int(r.Bits64(c.sizeBits)), int(r.Bits64(c.indexBits))}
	}
	return units, data[size:], nil
}

// unpack implements [unpacker].
func (c *aacUnpacker) unpack(a *arrival) error {
	const largestFrame = 8191
	units, data, err := c.headers(a.data)
	if err != nil {
		return err
	}
	if size := units[0].size; len(units) == 1 && len(data) < size {
		// The packet has a part of a frame. Each part has the header of the full frame.
		if !c.open {
			if size > largestFrame {
				return errSize
			}
			c.start(a.time)
			c.size = size
		}
		if size != c.size {
			c.open = false
			return errSize
		}
		if err := c.add(a.time, data); err != nil || !a.marker {
			return err
		}
		if frame := c.close(); len(frame) == c.size {
			c.emit(frame)
			return nil
		}
		return errSize
	}
	for _, u := range units {
		if u.size > len(data) {
			return errSize
		}
		c.emit(data[:u.size])
		data = data[u.size:]
	}
	return nil
}
