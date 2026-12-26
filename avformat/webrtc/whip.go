// Muxer for WHIP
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

// Ported to Go from libavformat/whip.c in FFmpeg 9.1.

package webrtc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "whip", LongName: "WHIP(WebRTC-HTTP ingestion protocol) muxer",
			Options: slices.Concat(avformat.OptionNames(new(whipOptions).read), network.TLSOptionNames),
		},
		AudioCodec: avcodec.Opus, VideoCodec: avcodec.H264, OnlyUsualCodecs: true, OneStreamPerType: true, NoFile: true,
		GlobalHeader: true, New: newWHIP,
	})
}

// These are the payload types. Chrome uses the same numbers.
const (
	repeatPayload = 105
	videoPayload  = 106
	audioPayload  = 111
)

// These are parts of the packets of RTP and RTCP.
const (
	packetHeader      = 12
	transportFeedback = 205
	missingPackets    = 1 // The format of the feedback about missing packets.
)

// senderName identifies the streams of this program in the packets and in the description.
const senderName = "FFmpeg"

// whipOptions has the options of the muxer.
type whipOptions struct {
	options
	active  bool // This program starts the handshake of DTLS.
	history int  // The number of packets that the program can send again.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (w *whipOptions) read(o *avutil.Options) {
	w.options.read(o)
	w.active = avutil.Flags(o, "whip_flags", 0, map[string]int{"dtls_active": 1}) != 0
	w.history = o.Int("rtp_history", 512, 64, 2048)
}

// history keeps the last packets of a stream, because the server can ask for them again.
type history struct {
	guard   sync.Mutex
	packets [][]byte
}

// numberOf returns the number of an RTP packet.
//
// Parameters:
//   - packet: the packet.
func numberOf(packet []byte) uint16 { return binary.BigEndian.Uint16(packet[2:]) }

// store keeps a copy of a packet.
//
// Parameters:
//   - packet: the packet.
func (h *history) store(packet []byte) {
	h.guard.Lock()
	defer h.guard.Unlock()
	at := int(numberOf(packet)) % len(h.packets)
	h.packets[at] = append(h.packets[at][:0], packet...)
}

// find adds a packet to a buffer. If the packet is too old, the result is an empty buffer.
//
// Parameters:
//   - buffer: the memory for the result.
//   - number: the number of the packet.
func (h *history) find(buffer []byte, number uint16) []byte {
	h.guard.Lock()
	defer h.guard.Unlock()
	packet := h.packets[int(number)%len(h.packets)]
	if len(packet) < packetHeader || numberOf(packet) != number {
		return buffer[:0]
	}
	return append(buffer[:0], packet...)
}

// whip sends the streams to a server.
type whip struct {
	rtp.Senders
	whipOptions
	out     *avformat.Output
	client  *client
	writers []*rtp.PacketWriter
	audio   *avformat.Stream // It is nil if there is no audio.
	video   *avformat.Stream // It is nil if there is no video.

	source       uint32 // The number of the audio stream. The video stream and the repeated packets have the next numbers.
	sent         history
	repeatNumber uint16 // The number of the next repeated packet.
	repeatType   int    // The payload type of the repeated packets. If it is zero, the program sends the same packet again.
	cipher       *rtp.Cipher
	packet       []byte // The memory for a repeated packet.
}

// newWHIP makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newWHIP(out *avformat.Output, given *avutil.Options) (avformat.Muxer, error) {
	const goodSize, proofSize = 532, 16
	w := &whip{out: out}
	w.read(given)
	if w.packetSize <= packetHeader+proofSize {
		return nil, fmt.Errorf("the packet size %d is too small", w.packetSize)
	}
	if w.packetSize < goodSize {
		out.Warn(fmt.Sprintf("pkt_size=%d(<%d) is too small, may cause packet loss", w.packetSize, goodSize))
	}
	for _, s := range out.Streams {
		if err := w.addStream(s); err != nil {
			return nil, err
		}
	}
	access := out.Access.With(avformat.ForWriting, nil)
	for _, name := range network.TLSOptionNames {
		// The files with the certificates are for DTLS.
		if value := given.String(name, ""); value != "" && name != "cert_file" && name != "key_file" {
			access.Options[name] = value
		}
	}
	delete(access.Options, "cert_file")
	delete(access.Options, "key_file")
	access.Warn = out.Warn
	role := "passive"
	if w.active {
		role = "active"
	}
	var err error
	if w.client, err = newClient(&w.options, access, role); err != nil {
		return nil, err
	}
	rtp.SetStartDate(out)
	w.sent.packets = make([][]byte, w.history)
	w.source = rand.Uint32N(1<<32 - 2)
	first := rand.IntN(1 << 12)
	for _, s := range out.Streams {
		payload, source, number := audioPayload, w.source, first
		if s == w.video {
			payload, source, number = videoPayload, w.source+1, first+1
		}
		writer := &rtp.PacketWriter{Limit: w.packetSize - proofSize}
		// The packets of H.264 always have start codes here. If not, the sender would use the extradata to find the sizes of the units.
		extradata := s.Extradata
		if s == w.video {
			s.Extradata = nil
		}
		sender, err := rtp.NewSender(out, s, writer, map[string]string{
			"payload_type": strconv.Itoa(payload), "ssrc": strconv.FormatUint(uint64(source), 10), "seq": strconv.Itoa(number),
			"cname": senderName,
		})
		s.Extradata = extradata
		if err != nil {
			return nil, err
		}
		w.Senders, w.writers = append(w.Senders, sender), append(w.writers, writer)
	}
	return w, nil
}

// addStream examines the format of a stream.
//
// Parameters:
//   - s: the stream.
func (w *whip) addStream(s *avformat.Stream) error {
	const channels, rate = 2, 48000
	if s.Type == avcodec.Audio {
		w.audio = s
		if s.Layout.Channels != channels {
			return fmt.Errorf("WebRTC does not support %d audio channels; use stereo", s.Layout.Channels)
		}
		if s.SampleRate != rate {
			return fmt.Errorf("WebRTC does not support the audio sample rate %d; use %d", s.SampleRate, rate)
		}
		return nil
	}
	w.video = s
	if s.VideoDelay > 0 {
		return errors.New("WebRTC does not support B-frames")
	}
	_, err := w.profile()
	return err
}

// profile returns the profile, the limits and the level of the video as hexadecimal digits.
func (w *whip) profile() (string, error) {
	const constrained, intra, profileMask = 1 << 9, 1 << 11, 0xFF
	s := w.video
	if s.Profile.Known() && s.Level.Known() {
		profile, limits := s.Profile.Or(0), 0
		if profile&constrained != 0 {
			limits |= 1 << 6
		}
		if profile&intra != 0 {
			limits |= 1 << 4
		}
		return fmt.Sprintf("%02x%02x%02x", profile&profileMask, limits, s.Level.Or(0)), nil
	}
	set := rtp.FirstH264SPS(s.Extradata)
	if set == nil {
		return "", errors.New("the profile of the video is not known, because the extradata has no sequence parameter set")
	}
	return fmt.Sprintf("%02x", set[1:4]), nil
}

// description returns the description of the streams for the server.
func (w *whip) description() (string, error) {
	const sessionNumber = "4489045141692799359" // The number has no use without a second description.
	var names []string
	if w.audio != nil {
		names = append(names, "0")
	}
	if w.video != nil {
		names = append(names, "1")
	}
	own := &w.client.own
	text := own.header(senderName, sessionNumber, "FFmpegPublishSession", names)
	if w.audio != nil {
		text += own.media("audio", "0", "sendonly", audioPayload)
		text += fmt.Sprintf("a=msid:FFmpeg audio\r\na=rtpmap:%d opus/%d/%d\r\na=ssrc:%d cname:%s\r\na=ssrc:%[4]d msid:FFmpeg audio\r\n",
			audioPayload, w.audio.SampleRate, w.audio.Layout.Channels, w.source, senderName)
	}
	if w.video != nil {
		profile, err := w.profile()
		if err != nil {
			return "", err
		}
		text += own.media("video", "1", "sendonly", videoPayload, repeatPayload)
		// FFmpeg does not describe the sender of the repeated packets. Chrome rejects such a description.
		text += fmt.Sprintf("a=msid:FFmpeg video\r\na=rtcp-rsize\r\na=rtpmap:%d H264/90000\r\n"+
			"a=fmtp:%[1]d level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=%s\r\na=rtcp-fb:%[1]d nack\r\n"+
			"a=rtpmap:%[3]d rtx/90000\r\na=fmtp:%[3]d apt=%[1]d\r\na=ssrc-group:FID %[4]d %[5]d\r\na=ssrc:%[4]d cname:%[6]s\r\n"+
			"a=ssrc:%[4]d msid:FFmpeg video\r\na=ssrc:%[5]d cname:%[6]s\r\na=ssrc:%[5]d msid:FFmpeg video\r\n", videoPayload, profile, repeatPayload, w.source+1, w.source+2, senderName)
	}
	return text, nil
}

// WriteHeader implements [avformat.Muxer].
func (w *whip) WriteHeader() error {
	text, err := w.description()
	if err != nil {
		return err
	}
	if err := w.client.connect(w.out.Address, text); err != nil {
		return err
	}
	for _, m := range w.client.answer.media {
		if m.rejected {
			w.out.Warn(fmt.Sprintf("the server does not accept the %s stream", m.kind))
		}
		if number, supported := m.repeater(videoPayload); supported {
			w.repeatType = number
		}
	}
	for i, writer := range w.writers {
		// Each stream has its own cipher, because each stream counts its packets.
		cipher, err := rtp.NewCipher(network.MediaKeySuite, w.client.key)
		if err != nil {
			return err
		}
		isVideo := w.out.Streams[i] == w.video
		writer.Send = func(packet []byte) error { return w.send(cipher, packet, isVideo) }
	}
	if w.cipher, err = rtp.NewCipher(network.MediaKeySuite, w.client.key); err != nil {
		return err
	}
	w.client.link.workers.Go(w.readFeedback)
	return nil
}

// send encrypts and sends a packet.
//
// Parameters:
//   - cipher: the cipher of the stream.
//   - packet: the packet.
//   - isVideo: true for the video stream. The server can ask for its packets again.
func (w *whip) send(cipher *rtp.Cipher, packet []byte, isVideo bool) error {
	encrypted, err := cipher.Encrypt(packet)
	if err != nil {
		return err
	}
	if isVideo && !rtp.IsReport(packet) {
		if w.repeatType == 0 {
			packet = encrypted
		}
		w.sent.store(packet)
	}
	err = w.client.link.send(encrypted)
	if errors.Is(err, io.EOF) {
		return errors.New("the server ended the session")
	}
	return err
}

// readFeedback reads the reports from the server until the end of the connection.
func (w *whip) readFeedback() {
	for {
		select {
		case packet := <-w.client.link.media:
			if packet, _, err := w.client.decoder.decrypt(packet); err == nil && rtp.IsReport(packet) {
				w.useFeedback(packet)
			}
		case <-w.client.link.context.Done():
			return
		}
	}
}

// useFeedback sends the packets that the server did not get. Refer to RFC 4585, section 6.2.1.
//
// Parameters:
//   - b: some RTCP packets.
func (w *whip) useFeedback(b []byte) {
	order := binary.BigEndian
	for len(b) >= 4 {
		size := min(len(b), 4+4*int(order.Uint16(b[2:])))
		part := b[:size]
		b = b[size:]
		if part[1] != transportFeedback || part[0]&0x1F != missingPackets || size < packetHeader || order.Uint32(part[8:]) != w.source+1 {
			continue
		}
		for list := part[packetHeader:]; len(list) >= 4; list = list[4:] {
			first, more := order.Uint16(list), order.Uint16(list[2:])
			w.repeat(first)
			for i := range uint16(16) {
				if more>>i&1 != 0 {
					w.repeat(first + 1 + i)
				}
			}
		}
	}
}

// repeat sends a packet again. Refer to RFC 4588, section 4.
//
// Parameters:
//   - number: the number of the packet.
func (w *whip) repeat(number uint16) {
	w.packet = w.sent.find(w.packet, number)
	packet := w.packet
	if len(packet) == 0 {
		return
	}
	if w.repeatType != 0 {
		const marker = 0x80
		packet = slices.Insert(packet, packetHeader, packet[2:4]...)
		packet[1] = packet[1]&marker | byte(w.repeatType)
		binary.BigEndian.PutUint16(packet[2:], w.repeatNumber)
		binary.BigEndian.PutUint32(packet[8:], w.source+2)
		w.repeatNumber++
		var err error
		if packet, err = w.cipher.Encrypt(packet); err != nil {
			return
		}
	}
	// If the connection has an error, the next packet of the stream reports it.
	w.client.link.send(packet)
}

// CheckStream implements [avformat.StreamChecker].
func (w *whip) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	if s != w.video || nal.HasStartCode(p.Data) && (len(s.Extradata) == 0 || s.Extradata[0] != 1) {
		return true, nil
	}
	return true, w.out.AddFilter(s, "h264_mp4toannexb", nil)
}

// WritePacket implements [avformat.Muxer].
func (w *whip) WritePacket(p *avcodec.Packet) error {
	if l := w.client.link; l.context.Err() != nil {
		if err := context.Cause(l.context); !errors.Is(err, io.EOF) {
			return err
		}
		return errors.New("the server ended the session")
	}
	if w.out.Streams[p.Stream] == w.video {
		w.addParameterSets(p)
	}
	return w.Senders.WritePacket(p)
}

// addParameterSets adds the parameter sets from the extradata to a key frame that does not have them. A viewer can start only with them.
//
// Parameters:
//   - p: a packet with start codes.
func (w *whip) addParameterSets(p *avcodec.Packet) {
	if !nal.HasStartCode(w.video.Extradata) {
		return // The filter for sizes adds them.
	}
	hasSets, hasKeyPicture := [2]bool{}, false
	for unit := range nal.Units(p.Data) {
		if len(unit) == 0 {
			continue
		}
		switch unit[0] & 0x1F {
		case nal.H264SPS:
			hasSets[0] = true
		case nal.H264PPS:
			hasSets[1] = true
		case nal.H264KeySlice:
			hasKeyPicture = true
		}
	}
	if !hasKeyPicture || hasSets[0] && hasSets[1] {
		return
	}
	data := slices.Concat(w.video.Extradata, p.Data)
	p.Allocate(len(data))
	copy(p.Data, data)
}

// WriteTrailer implements [avformat.Muxer].
func (w *whip) WriteTrailer() error { return errors.Join(w.Senders.Close(), w.client.close()) }
