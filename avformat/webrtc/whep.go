// Demuxer for WHEP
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

package webrtc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avformat/rtsp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "whep", LongName: "WHEP(WebRTC-HTTP egress protocol) demuxer",
			Options: slices.Concat(avformat.OptionNames(new(whepOptions).read), network.TLSOptionNames),
		},
		NoFile: true, Schemes: []string{"whep", "wheps"}, Discontinuous: true, NoGenericSeek: true, Open: openWHEP,
	})
}

// whepOptions has the options of the demuxer.
type whepOptions struct {
	options
	queueSize int // The number of packets that wait for a packet with a lower number, or -1.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (w *whepOptions) read(o *avutil.Options) {
	w.options.read(o)
	w.queueSize = o.Int("reorder_queue_size", -1, -1, 1<<31-1)
}

// payloadFormat is a format that the program can receive.
type payloadFormat struct {
	number     int
	format     string // The name, the clock rate, and the number of channels.
	parameters string
}

// videoFormats lists the formats for video. The program prefers the first ones.
var videoFormats = []payloadFormat{
	{96, "H264/90000", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640033"},
	{98, "H264/90000", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d0033"},
	{100, "H264/90000", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e033"},
	{102, "H264/90000", "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=420033"},
	{104, "H265/90000", "level-id=186;profile-id=1;tier-flag=0;tx-mode=SRST"},
	{106, "H265/90000", "level-id=186;profile-id=2;tier-flag=0;tx-mode=SRST"},
	{108, "VP9/90000", "profile-id=0"},
	{112, "VP9/90000", "profile-id=2"},
	{114, "AV1/90000", ""},
	{116, "VP8/90000", ""},
}

// audioFormats lists the formats for audio.
var audioFormats = []payloadFormat{
	{111, "opus/48000/2", "minptime=10;stereo=1;useinbandfec=1"}, {9, "G722/8000", ""}, {0, "PCMU/8000", ""}, {8, "PCMA/8000", ""},
}

// lines returns the attributes of the format.
//
// Parameters:
//   - repeats: true if the server can send lost packets again. Then the payload type for this follows the payload type of the media.
func (f *payloadFormat) lines(repeats bool) []string {
	list := []string{fmt.Sprintf("rtpmap:%d %s", f.number, f.format)}
	if f.parameters != "" {
		list = append(list, fmt.Sprintf("fmtp:%d %s", f.number, f.parameters))
	}
	if repeats {
		list = append(list, fmt.Sprintf("rtcp-fb:%d nack", f.number), fmt.Sprintf("rtcp-fb:%d nack pli", f.number),
			fmt.Sprintf("rtpmap:%d rtx/90000", f.number+1), fmt.Sprintf("fmtp:%d apt=%d", f.number+1, f.number))
	}
	return list
}

// receivingMedia returns the lines of a stream that the program receives.
//
// Parameters:
//   - kind: "audio" or "video".
//   - name: the name of the stream.
//   - formats: the formats.
//   - repeats: refer to [payloadFormat.lines].
func (o *offer) receivingMedia(kind, name string, formats []payloadFormat, repeats bool) string {
	var numbers []int
	lines := "a=rtcp-rsize\r\n"
	for _, f := range formats {
		if numbers = append(numbers, f.number); repeats {
			numbers = append(numbers, f.number+1)
		}
		lines += "a=" + strings.Join(f.lines(repeats), "\r\na=") + "\r\n"
	}
	return o.media(kind, name, "recvonly", numbers...) + lines
}

// addOffered adds the formats of the offer that the answer does not contain. Some servers use them although the answer has only one format.
//
// Parameters:
//   - formats: the formats.
//   - repeats: refer to [payloadFormat.lines].
func (m *answerMedia) addOffered(formats []payloadFormat, repeats bool) {
	for _, f := range formats {
		if !slices.Contains(m.numbers, f.number) && !slices.Contains(m.numbers, f.number+1) {
			if m.numbers = append(m.numbers, f.number); repeats {
				m.numbers = append(m.numbers, f.number+1)
			}
			m.lines = append(m.lines, f.lines(repeats)...)
		}
	}
}

// received is a decrypted packet for one of the streams.
type received struct {
	stream int // The index of the stream in the answer.
	number int // The payload type.
	data   []byte
}

// whep gets the packets from a server. It is the [rtsp.Carrier] of the session.
type whep struct {
	*client
	streams []int          // The index of the stream in the session for each stream in the answer, or -1.
	owners  map[uint32]int // The stream in the answer for the number of a sender.
	senders map[int]uint32 // The number of the sender of the media for a stream in the answer.
	early   []received     // The packets that arrived before the program knew the formats.
	reports *rtp.Cipher    // It encrypts the reports for the server.
}

// openWHEP opens "whep://host/path" or, with the option -f whep, an address that starts with http or https.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openWHEP(in *avformat.Input, given *avutil.Options) (avformat.Demuxer, error) {
	o := new(whepOptions)
	o.read(given)
	address := in.Address
	for scheme, real := range map[string]string{"whep://": "http://", "wheps://": "https://"} {
		if rest, found := strings.CutPrefix(address, scheme); found {
			address = real + rest
		}
	}
	access := in.InnerAccess(nil)
	for _, name := range network.TLSOptionNames {
		if value := given.String(name, ""); value != "" {
			access.Options[name] = value
		}
	}
	// The files with the certificates are for DTLS.
	delete(access.Options, "cert_file")
	delete(access.Options, "key_file")
	c, err := newClient(&o.options, access, "actpass")
	if err != nil {
		return nil, err
	}
	text := c.own.header("-", "1", "-", []string{"0", "1"}) +
		c.own.receivingMedia("video", "0", videoFormats, true) + c.own.receivingMedia("audio", "1", audioFormats, false)
	if err := c.connect(address, text); err != nil {
		return nil, err
	}
	w := &whep{client: c, owners: map[uint32]int{}, senders: map[int]uint32{}}
	if w.reports, err = rtp.NewCipher(network.MediaKeySuite, c.key); err != nil {
		w.Close()
		return nil, err
	}
	for i := range c.answer.media {
		m := &c.answer.media[i]
		for _, source := range m.sources {
			w.owners[source] = i
		}
		switch m.kind {
		case "video":
			m.addOffered(videoFormats, true)
		case "audio":
			m.addOffered(audioFormats, false)
		}
	}
	numbers, err := w.chooseFormats()
	if err != nil {
		w.Close()
		return nil, err
	}
	d, err := rtsp.NewSession(in, w.description(numbers), w, o.queueSize)
	if err != nil {
		w.Close()
	}
	return d, err
}

// usualNumbers returns the payload types of a stream that contain media.
//
// Parameters:
//   - m: the stream.
func usualNumbers(m *answerMedia) []int {
	isHelper := func(number int) bool {
		switch strings.ToLower(m.codec(number)) {
		case "rtx", "red", "ulpfec", "flexfec-03", "telephone-event", "cn":
			return true
		}
		return false
	}
	return slices.DeleteFunc(slices.Clone(m.numbers), isHelper)
}

// chooseFormats finds the payload type for each stream of the answer. The first packet tells which one the server uses. If no packet arrives,
// the program selects the first one. The result is -1 for a stream that the program does not receive.
func (w *whep) chooseFormats() ([]int, error) {
	const longestWait = 3 * time.Second
	numbers := make([]int, len(w.answer.media))
	unknown := map[int]int{} // The first payload type for each stream without a packet.
	for i := range w.answer.media {
		numbers[i] = -1
		m := &w.answer.media[i]
		if usual := usualNumbers(m); !m.rejected && (m.kind == "audio" || m.kind == "video") && len(usual) > 0 {
			unknown[i] = usual[0]
		}
	}
	for expired := time.After(longestWait); len(unknown) > 0; {
		r, err := w.receive(expired)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return nil, err
		}
		if w.early = append(w.early, r); !rtp.IsReport(r.data) && numbers[r.stream] < 0 {
			numbers[r.stream] = r.number
			delete(unknown, r.stream)
		}
	}
	for i, number := range unknown {
		numbers[i] = number
	}
	return numbers, nil
}

// description returns the description of the session that the RTSP demuxer needs. It has one format for each stream.
//
// Parameters:
//   - numbers: the payload types of the streams in the answer, or -1.
func (w *whep) description(numbers []int) string {
	var text strings.Builder
	text.WriteString("v=0\r\n")
	count := 0
	for i, m := range w.answer.media {
		if numbers[i] < 0 {
			w.streams = append(w.streams, -1)
			continue
		}
		w.streams = append(w.streams, count)
		count++
		fmt.Fprintf(&text, "m=%s 9 RTP/SAVPF %d\r\n", m.kind, numbers[i])
		for _, line := range m.lines {
			for _, name := range []string{"rtpmap", "fmtp"} {
				if strings.HasPrefix(line, fmt.Sprintf("%s:%d ", name, numbers[i])) {
					fmt.Fprintf(&text, "a=%s\r\n", line)
				}
			}
		}
	}
	return text.String()
}

// Next implements [rtsp.Carrier].
func (w *whep) Next(expired <-chan time.Time) (int, []byte, error) {
	for {
		var r received
		if len(w.early) > 0 {
			r, w.early = w.early[0], w.early[1:]
		} else {
			var err error
			if r, err = w.receive(expired); err != nil {
				return 0, nil, err
			}
		}
		if stream := w.streams[r.stream]; stream >= 0 {
			return stream, r.data, nil
		}
	}
}

// receive waits for a packet of one of the streams.
//
// Parameters:
//   - expired: refer to [rtsp.Carrier].
func (w *whep) receive(expired <-chan time.Time) (received, error) {
	for {
		var packet []byte
		select {
		case packet = <-w.link.media:
		default:
			select {
			case packet = <-w.link.media:
			case <-expired:
				return received{}, os.ErrDeadlineExceeded
			case <-w.link.context.Done():
				return received{}, context.Cause(w.link.context)
			}
		}
		if r, found := w.sort(packet); found {
			return r, nil
		}
	}
}

// sort decrypts a packet, and finds its stream. The second result is false if the program does not use the packet.
//
// Parameters:
//   - packet: the packet.
func (w *whep) sort(packet []byte) (r received, found bool) {
	const mostSources, marker = 64, 0x80
	data, source, err := w.decoder.decrypt(packet)
	if err != nil {
		return r, false
	}
	r.data = data
	if rtp.IsReport(data) {
		r.stream, found = w.owners[source]
		return r, found
	}
	r.number = int(data[1] &^ marker)
	r.stream = slices.IndexFunc(w.answer.media, func(m answerMedia) bool { return slices.Contains(m.numbers, r.number) })
	if r.stream < 0 {
		return r, false
	}
	if media, again := w.answer.media[r.stream].repeats(r.number); again {
		found = w.restore(&r, media)
		return r, found
	}
	if len(w.owners) < mostSources {
		w.owners[source] = r.stream
	}
	if _, known := w.senders[r.stream]; !known && w.answer.media[r.stream].kind == "video" {
		w.askKeyFrame(source)
	}
	w.senders[r.stream] = source
	return r, true
}

// askKeyFrame asks the server for a key frame, because the program can start only with one. Refer to RFC 4585, section 6.3.1.
//
// Parameters:
//   - source: the number of the sender of the video.
func (w *whep) askKeyFrame(source uint32) {
	const ownNumber = 1
	report := binary.BigEndian.AppendUint32([]byte{0x81, 206, 0, 2}, ownNumber)
	w.Write(binary.BigEndian.AppendUint32(report, source)) // If the connection has an error, the next read operation reports it.
}

// restore makes the original packet from a packet that the server sent again. Refer to RFC 4588, section 4. The result is false if the packet
// contains no media. Some servers send such packets to measure the speed of the network.
//
// Parameters:
//   - r: the packet. The function changes it.
//   - number: the payload type of the media.
func (w *whep) restore(r *received, number int) bool {
	const hasPadding, hasExtension, sources, numberSize = 0x20, 0x10, 0x0F, 2
	b := r.data
	start := packetHeader + 4*int(b[0]&sources)
	if b[0]&hasExtension != 0 && len(b) >= start+4 {
		start += 4 + 4*int(binary.BigEndian.Uint16(b[start+2:]))
	}
	end := len(b)
	if b[0]&hasPadding != 0 {
		end -= int(b[len(b)-1])
	}
	source, known := w.senders[r.stream]
	if end-start <= numberSize || !known {
		return false
	}
	r.number, b[1] = number, b[1]&0x80|byte(number)
	copy(b[2:4], b[start:])
	binary.BigEndian.PutUint32(b[8:], source)
	r.data = slices.Delete(b, start, start+numberSize)
	return true
}

// Write implements [io.Writer]. It sends a report to the server.
func (w *whep) Write(report []byte) (int, error) {
	encrypted, err := w.reports.Encrypt(report)
	if err != nil {
		return 0, err
	}
	return len(report), w.link.send(encrypted)
}

// Close implements [io.Closer].
func (w *whep) Close() error { return w.close() }
