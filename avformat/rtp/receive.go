// RTP input
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtpdec.c in FFmpeg 9.1.

package rtp

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Format is the format of a stream in the description of a session.
type Format struct {
	Type       avcodec.MediaType
	Number     int      // The payload type.
	Name       string   // The name of the payload format. It can be empty if the payload type has a fixed format.
	Rate       int      // The time units in one second, or zero if the description does not give them.
	Channels   int      // The number of audio channels, or zero if the description does not give it.
	Parameters []string // The parameters of the payload format, such as "mode=20; other=1".

	Width, Height int // The size of a picture, or zero.

	Whole bool // Give a transport stream to the caller as one stream of data, and do not divide it into its streams.
}

// arrival is the useful part of an RTP packet.
type arrival struct {
	data   []byte
	marker bool // The packet is the last one of a frame.
	number uint16
	time   uint32
}

// unpacker makes the packets of a codec from the payloads of RTP packets. It calls [Receiver.emit] for each packet.
type unpacker interface {
	// unpack reads one payload.
	unpack(a *arrival) error
}

// configurable is an [unpacker] that uses the parameters of the payload format.
type configurable interface {
	// parameter reads one parameter.
	parameter(name, value string) error

	// configure completes the format of the stream after the last parameter.
	configure() error
}

// keyFrameUser is an [unpacker] that knows if the decoder cannot continue without a new key frame.
type keyFrameUser interface{ needsKeyFrame() bool }

// Receiver gets the RTP packets and the RTCP packets of one stream, puts them in the correct order, and makes media packets from them.
type Receiver struct {
	Stream *avformat.Stream // It is nil if the payloads contain a transport stream with its own streams.

	in       *avformat.Input
	format   Format
	unpacker unpacker
	cipher   *Cipher // It is nil if the packets are not encrypted.

	started   bool
	last      uint16 // The number of the last packet that the program used.
	queue     []waiting
	queueSize int               // The largest number of packets in the queue. If it is less than 2, the program does not change the order.
	ready     []*avcodec.Packet // The media packets for the caller.
	ended     bool

	current arrival // The packet that the unpacker reads.
	used    bool    // The unpacker already made a media packet from the current packet.

	reception
	clock
}

// waiting is a packet that arrived before the packets with lower numbers.
type waiting struct {
	data    []byte
	number  uint16
	arrived time.Time
}

// unpacking tells how to receive a payload format.
type unpacking struct {
	name    string // The name in a description. It is empty if only the payload type selects the format.
	kind    avcodec.MediaType
	id      avcodec.ID
	number  int // The fixed payload type, or zero.
	parsing avformat.ParseMode
	make    func(r *Receiver) (unpacker, error) // If it is nil, each payload is one packet of the codec.
}

// unpackings lists the payload formats that need special handling. The list of the fixed payload types has more formats.
var unpackings []unpacking

func init() {
	const video, audio = avcodec.Video, avcodec.Audio
	const full, headers = avformat.ParseFull, avformat.ParseHeaders
	unpackings = []unpacking{
		{"AC3", audio, "ac3", 0, full, newAC3Unpacker},
		{"AMR", audio, "amr_nb", 0, 0, newAMRUnpacker(&amrSizes)},
		{"AMR-WB", audio, "amr_wb", 0, 0, newAMRUnpacker(&amrWideSizes)},
		{"AV1", video, "av1", 0, full, newAV1Unpacker},
		{"DV", video, "dvvideo", 0, full, newFrameUnpacker},
		{"GSM", audio, "gsm", 0, 0, nil},
		{"H261", video, "h261", 31, full, newH261Unpacker},
		{"H263-1998", video, "h263", 0, full, newH263Unpacker},
		{"H263-2000", video, "h263", 0, full, newH263Unpacker},
		{"", video, "h263", 34, full, newOldH263Unpacker},
		{"H264", video, "h264", 0, full, newAVCUnpacker},
		{"H265", video, "hevc", 0, full, newHEVCUnpacker},
		{"iLBC", audio, "ilbc", 0, 0, newILBCUnpacker},
		{"JPEG", video, "mjpeg", 26, 0, newJPEGUnpacker},
		{"L24", audio, "pcm_s24be", 0, 0, nil},
		{"MP4A-LATM", audio, "aac", 0, 0, newLATMUnpacker},
		{"MP4V-ES", video, "mpeg4", 0, full, newMPEG4Unpacker},
		{"mpa-robust", audio, "mp3adu", 0, headers, newADUUnpacker},
		{"", audio, "mp3", 14, full, newMPEGUnpacker},
		{"", video, "mpeg2video", 32, full, newMPEGUnpacker},
		{"mpeg4-generic", audio, "aac", 0, headers, newAACUnpacker},
		{"opus", audio, "opus", 0, 0, newOpusUnpacker},
		{"raw", video, avcodec.None, 0, 0, newLineUnpacker},
		{"speex", audio, "speex", 0, 0, nil},
		{"t140", avcodec.Subtitle, "text", 0, 0, nil},
		{"theora", video, "theora", 0, 0, newXiphUnpacker},
		{"VC2", video, "dirac", 0, 0, newVC2Unpacker},
		{"vorbis", audio, "vorbis", 0, headers, newXiphUnpacker},
		{"VP8", video, "vp8", 0, 0, newVP8Unpacker},
		{"VP9", video, "vp9", 0, 0, newVP9Unpacker},
		{"x-Purevoice", audio, "qcelp", 12, 0, newQCELPUnpacker},
		{"X-MP3-draft-00", audio, "mp3adu", 0, 0, nil},
		{"X-QDM", audio, avcodec.None, 0, 0, newQDM2Unpacker},
		{"X-SV3V-ES", video, avcodec.None, 0, 0, newSVQ3Unpacker},
	}
	for bits := 2; bits <= 5; bits++ {
		big, little := fmt.Sprintf("AAL2-G726-%d", bits*8), fmt.Sprintf("G726-%d", bits*8)
		unpackings = append(unpackings,
			unpacking{big, audio, "adpcm_g726", 0, 0, newG726Unpacker(bits)},
			unpacking{little, audio, "adpcm_g726le", 0, 0, newG726Unpacker(bits)})
	}
}

// NewReceiver adds a stream to an input, and makes its receiver.
//
// Parameters:
//   - in: the input.
//   - format: the format from the description of the session.
//   - queueSize: the largest number of packets that wait for a packet with a lower number.
func NewReceiver(in *avformat.Input, format Format, queueSize int) (*Receiver, error) {
	r := &Receiver{in: in, format: format, queueSize: queueSize}
	r.reception.reset(0)
	if IsTransport(format.Number) {
		r.unpacker = &wholeUnpacker{r}
		if format.Whole {
			r.Stream = in.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "mpegts"}, avutil.Rational{Num: 1, Den: 90000})
		}
		return r, nil
	}
	const usualVideoRate, usualAudioRate = 90000, 8000
	p := avcodec.Parameters{Type: format.Type, ID: avcodec.None}
	how := r.selectFormat(&p)
	rate := format.Rate
	switch {
	case format.Type != avcodec.Audio:
		if rate <= 0 {
			rate = usualVideoRate
		}
		p.Width, p.Height = format.Width, format.Height
	case format.Name != "" || rate > 0:
		if rate <= 0 {
			rate = usualAudioRate
		}
		p.SampleRate, p.Layout = rate, avutil.DefaultLayout(max(format.Channels, 1))
	case p.SampleRate > 0:
		rate = p.SampleRate
	default:
		rate = usualVideoRate
	}
	switch p.ID {
	case "adpcm_g722":
		// The clock of the packets has half of the sample rate. Refer to RFC 3551, section 4.5.2.
		if p.SampleRate == 8000 {
			p.SampleRate = 16000
		}
	case "pcm_mulaw":
		p.BitsPerCodedSample = 8
		p.BlockAlign = p.Layout.Channels
		p.BitRate = int64(p.BlockAlign) * 8 * int64(p.SampleRate)
	}
	r.Stream = in.AddStream(p, avutil.Rational{Num: 1, Den: rate})
	r.Stream.SetTimeBase(32, 1, int64(rate))
	r.unpacker = &wholeUnpacker{r}
	if how != nil {
		if r.Stream.Parsing = how.parsing; how.make != nil {
			u, err := how.make(r)
			if err != nil {
				return nil, err
			}
			r.unpacker = u
		}
	}
	return r, r.configure()
}

// IsTransport tells if a payload type contains a transport stream of MPEG-2.
//
// Parameters:
//   - number: the payload type.
func IsTransport(number int) bool { return payloadName(number) == "MP2T" }

// selectFormat finds the codec for the format, and how to receive it. The second result is nil if each payload is one packet.
//
// Parameters:
//   - p: gets the codec.
func (r *Receiver) selectFormat(p *avcodec.Parameters) *unpacking {
	f := &r.format
	if f.Number < FirstDynamic {
		describePayload(f.Number, p)
		if i := slices.IndexFunc(unpackings, func(u unpacking) bool {
			return u.number > 0 && u.number == f.Number && u.kind == f.Type
		}); i >= 0 {
			p.ID = unpackings[i].id
			return &unpackings[i]
		}
		if f.Name != "" {
			p.ID = codecNamed(f.Name, f.Type)
		}
	}
	if (p.ID == avcodec.None || p.ID == "") && f.Name != "" {
		if i := slices.IndexFunc(unpackings, func(u unpacking) bool {
			return u.name != "" && strings.EqualFold(u.name, f.Name) && u.kind == f.Type
		}); i >= 0 {
			p.ID = unpackings[i].id
			return &unpackings[i]
		}
		p.ID = codecNamed(f.Name, f.Type)
	}
	if p.ID == "" {
		p.ID = avcodec.None
	}
	// The type comes from the description, because a fixed number can have a different use.
	p.Type = f.Type
	return nil
}

// configure gives the parameters of the format to the unpacker.
func (r *Receiver) configure() error {
	u, ok := r.unpacker.(configurable)
	if !ok {
		return nil
	}
	for _, line := range r.format.Parameters {
		for part := range strings.SplitSeq(line, ";") {
			name, value, _ := strings.Cut(part, "=")
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			if err := u.parameter(name, strings.TrimSpace(value)); err != nil {
				return fmt.Errorf("the parameter %s of the payload format %s: %w", name, r.format.Name, err)
			}
		}
	}
	if len(r.format.Parameters) == 0 {
		return nil
	}
	if err := u.configure(); err != nil {
		return fmt.Errorf("payload format %s: %w", r.format.Name, err)
	}
	return nil
}

// Decrypt makes the receiver decrypt the packets.
//
// Parameters:
//   - suite: the name of the encryption, such as "AES_CM_128_HMAC_SHA1_80".
//   - key: the key and the salt in the form base64.
func (r *Receiver) Decrypt(suite, key string) (err error) {
	r.cipher, err = NewCipher(suite, key)
	return err
}

// decodeBase64 decodes a text. It also accepts a text without padding.
//
// Parameters:
//   - text: the text.
func decodeBase64(text string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(text, "="))
}

// Receive reads one packet of the network. Then [Receiver.Next] returns the media packets that are complete.
//
// Parameters:
//   - packet: the packet. The function can change it, and does not keep it.
func (r *Receiver) Receive(packet []byte) {
	if r.cipher != nil {
		var err error
		if packet, err = r.cipher.Decrypt(packet); err != nil {
			r.warn("cannot decrypt an RTP packet: %v", err)
			return
		}
	}
	const rtcpHeader = 4
	if len(packet) < rtcpHeader || packet[0]>>6 != version>>6 {
		return
	}
	if IsReport(packet) {
		r.readReports(packet)
		return
	}
	if len(packet) < headerSize || int(packet[1]&0x7F) != r.format.Number {
		return
	}
	number := binary.BigEndian.Uint16(packet[2:])
	if r.Stream != nil {
		r.measure(binary.BigEndian.Uint32(packet[4:]), r.Stream.TimeBase)
	}
	if !r.started || r.queueSize <= 1 {
		r.read(packet)
	} else if distance := int16(number - r.last); distance < 0 {
		r.warn("RTP: dropping old packet received too late")
	} else if distance == 1 {
		r.read(packet)
	} else if distance > 1 {
		at := len(r.queue)
		for at > 0 && int16(number-r.queue[at-1].number) < 0 {
			at--
		}
		// A network can deliver a packet two times. FFmpeg uses both.
		if at == 0 || r.queue[at-1].number != number {
			r.queue = slices.Insert(r.queue, at, waiting{slices.Clone(packet), number, time.Now()})
		}
		if len(r.queue) >= r.queueSize {
			r.warn("jitter buffer full")
			r.SkipMissing()
		}
	}
	r.readQueue()
}

// readQueue uses the packets in the queue until a number is missing.
func (r *Receiver) readQueue() {
	for len(r.queue) > 0 && r.queue[0].number == r.last+1 {
		r.readFirst()
	}
}

// readFirst uses the first packet in the queue.
func (r *Receiver) readFirst() {
	first := r.queue[0]
	r.queue = slices.Delete(r.queue, 0, 1)
	r.read(first.data)
}

// SkipMissing continues with the first packet in the queue, although packets before it did not arrive.
func (r *Receiver) SkipMissing() {
	if len(r.queue) == 0 {
		return
	}
	if missing := r.queue[0].number - r.last - 1; missing > 0 {
		r.warn("RTP: missed %d packets", missing)
	}
	r.readFirst()
	r.readQueue()
}

// WaitsSince returns the time at which the first packet in the queue arrived. The result is zero if the queue is empty.
func (r *Receiver) WaitsSince() time.Time {
	if len(r.queue) == 0 {
		return time.Time{}
	}
	return r.queue[0].arrived
}

// Next returns the next media packet, or nil. The caller must release it.
func (r *Receiver) Next() *avcodec.Packet {
	if len(r.ready) == 0 {
		return nil
	}
	p := r.ready[0]
	r.ready = r.ready[1:]
	return p
}

// Ended tells if the sender said that the stream ended.
func (r *Receiver) Ended() bool { return r.ended }

// Reset removes all packets that wait. Use it after a change of the position.
func (r *Receiver) Reset() {
	for _, p := range r.ready {
		p.Release()
	}
	r.ready, r.queue, r.started, r.ended = nil, nil, false, false
	r.clock.restart()
}

// warn sends a message to the user.
//
// Parameters: refer to [fmt.Sprintf].
func (r *Receiver) warn(format string, values ...any) { r.in.Warn(fmt.Sprintf(format, values...)) }

// read gives the payload of a packet to the unpacker.
//
// Parameters:
//   - packet: the packet.
func (r *Receiver) read(packet []byte) {
	const hasPadding, hasExtension, sources = 0x20, 0x10, 0x0F
	first := packet[0]
	r.source = binary.BigEndian.Uint32(packet[8:])
	r.current = arrival{
		marker: packet[1]&0x80 != 0, number: binary.BigEndian.Uint16(packet[2:]), time: binary.BigEndian.Uint32(packet[4:]),
	}
	if !r.accept(r.current.number) {
		r.warn("RTP: PT=%02x: bad cseq %04x expected=%04x", r.format.Number, r.current.number, r.last+1)
		return
	}
	r.started, r.last = true, r.current.number
	if padding := int(packet[len(packet)-1]); first&hasPadding != 0 && len(packet) >= headerSize+padding {
		packet = packet[:len(packet)-padding]
	}
	start := headerSize + 4*int(first&sources)
	if first&hasExtension != 0 && len(packet) >= start+4 {
		start += 4 + 4*int(binary.BigEndian.Uint16(packet[start+2:]))
	}
	if start > len(packet) {
		r.warn("RTP: the header is longer than the packet")
		return
	}
	r.current.data, r.used = packet[start:], false
	if err := r.unpacker.unpack(&r.current); err != nil {
		r.warn("RTP: %v", err)
	}
}

// emit makes a media packet. The first packet from one payload gets the time of the RTP packet. The time of the other packets is not known.
//
// Parameters:
//   - parts: the data. The function makes a copy.
func (r *Receiver) emit(parts ...[]byte) *avcodec.Packet {
	timed := !r.used
	r.used = true
	return r.emitAt(r.current.time, timed, parts...)
}

// emitAt makes a media packet with a different time.
//
// Parameters:
//   - moment: the time in the units of the RTP packets.
//   - timed: false if the time is not known.
//   - parts: the data. The function makes a copy.
func (r *Receiver) emitAt(moment uint32, timed bool, parts ...[]byte) *avcodec.Packet {
	size := 0
	for _, part := range parts {
		size += len(part)
	}
	p := &avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
	p.Allocate(size)
	at := 0
	for _, part := range parts {
		at += copy(p.Data[at:], part)
	}
	if r.Stream != nil {
		p.Stream = r.Stream.Index
		if r.clock.attachReport(p); timed {
			p.PTS = r.clock.convert(p, moment, r.Stream.TimeBase, len(r.in.Streams) > 1)
		}
	}
	r.ready = append(r.ready, p)
	return p
}

// wholeUnpacker is the unpacker for the formats in which each payload is one packet.
type wholeUnpacker struct{ *Receiver }

// unpack implements [unpacker].
func (w *wholeUnpacker) unpack(a *arrival) error {
	w.emit(a.data)
	return nil
}
