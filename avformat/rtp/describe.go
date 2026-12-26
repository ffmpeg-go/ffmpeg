// RTP session descriptions
// Copyright (c) 2007 Luca Abeni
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

// Ported to Go from libavformat/sdp.c in FFmpeg 9.1.

package rtp

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avcodec/vp3"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// session is the part of a description that is for all streams. Refer to RFC 8866.
type session struct {
	name   string
	origin destination // The address of the sender.
	target destination // The address of the receiver, if it is the same for all streams.
}

// destination is the address of one side of a session.
type destination struct {
	address string // It is empty if it is not known.
	ttl     int    // The lifetime of the packets for a multicast group, or zero.
}

// family returns the name of the type of the address.
func (d destination) family() string {
	if strings.Contains(d.address, ":") {
		return "IP6"
	}
	return "IP4"
}

// line returns the line that gives the address of the receiver. It is empty if the address is not known.
func (d destination) line() string {
	if d.address == "" {
		return ""
	}
	limit := ""
	if d.ttl > 0 && d.family() == "IP4" {
		limit = fmt.Sprintf("/%d", d.ttl)
	}
	return fmt.Sprintf("c=IN %s %s%s\r\n", d.family(), d.address, limit)
}

// header returns the first lines of the description.
func (s *session) header() string {
	return fmt.Sprintf("v=0\r\no=- 0 0 IN %s %s\r\ns=%s\r\n%st=0 0\r\na=tool:libavformat %s\r\n",
		s.origin.family(), s.origin.address, s.name, s.target.line(), strings.TrimPrefix(avformat.EncoderName, "Lavf"))
}

// unnamed is the name of a session without a name.
const unnamed = "No Name"

// sessionName returns the title of an output.
//
// Parameters:
//   - out: the output.
func sessionName(out *avformat.Output) string {
	if title, _ := out.Metadata.Get("title"); title != "" {
		return title
	}
	return unnamed
}

// sender describes one stream of a session.
type sender struct {
	stream  *avformat.Stream
	payload int
	flags   muxFlags
	port    int
	target  destination
}

// encryptedResource is a resource that encrypts the packets.
type encryptedResource interface {
	// encryption returns the name of the algorithm and the key, or empty texts.
	encryption() (suite, key string)
}

// Describe returns the description of a session in the format SDP. A receiver needs it, because the packets do not tell the format of
// the streams.
//
// Parameters:
//   - ctx: the context that stops the search for the addresses.
//   - outputs: outputs with the format "rtp" that already have their headers.
func Describe(ctx context.Context, outputs []*avformat.Output) (string, error) {
	if len(outputs) == 0 {
		return "", errNoOutput
	}
	if len(outputs) == 1 {
		return DescribeAt(ctx, outputs[0].Address, sessionName(outputs[0]), outputs)
	}
	s := session{name: sessionName(outputs[0]), origin: destination{address: "127.0.0.1"}}
	return s.describe(outputs, func(out *avformat.Output) (int, destination) { return targetOf(ctx, out.Address) })
}

// DescribeAt returns the description of a session in which all streams have the same target.
//
// Parameters:
//   - ctx: the context that stops the search for the address.
//   - address: the address of the target.
//   - name: the name of the session, or empty.
//   - outputs: refer to [Describe].
func DescribeAt(ctx context.Context, address, name string, outputs []*avformat.Output) (string, error) {
	port, target := targetOf(ctx, address)
	s := session{name: cmp.Or(name, unnamed), origin: destination{address: "127.0.0.1"}, target: target}
	if target.address != "" && target.family() == "IP6" {
		s.origin.address = "::1"
	}
	return s.describe(outputs, func(*avformat.Output) (int, destination) { return port, destination{} })
}

// errNoOutput is the error if there is nothing to describe.
var errNoOutput = errors.New("there is no RTP output for the session description")

// describe returns the text of the description.
//
// Parameters:
//   - outputs: refer to [Describe].
//   - locate: returns the port of an output, and its target if this is not the target of the session.
func (s *session) describe(outputs []*avformat.Output, locate func(out *avformat.Output) (port int, target destination)) (string, error) {
	var text strings.Builder
	text.WriteString(s.header())
	for i, out := range outputs {
		m, isRTP := out.Muxer().(*muxer)
		if !isRTP {
			return "", fmt.Errorf("the format of the output %s is not RTP", out.Address)
		}
		port, target := locate(out)
		d := sender{stream: m.stream, payload: m.payload, flags: m.flags, port: port, target: target}
		lines, err := d.describe()
		if err != nil {
			return "", err
		}
		text.WriteString(lines)
		if port == 0 {
			fmt.Fprintf(&text, "a=control:streamid=%d\r\n", i)
		}
		if r, ok := out.Writer.Resource().(encryptedResource); ok {
			if suite, key := r.encryption(); suite != "" {
				fmt.Fprintf(&text, "a=crypto:1 %s inline:%s\r\n", suite, key)
			}
		}
	}
	return text.String(), nil
}

// targetOf returns the port and the numeric address of the receiver. The port is zero if the protocol is not RTP.
//
// Parameters:
//   - ctx: the context that stops the search.
//   - address: the address of the output.
func targetOf(ctx context.Context, address string) (port int, d destination) {
	const usualLifetime = 5
	parts := avformat.SplitAddress(address)
	if d.address = numericAddress(ctx, parts.Host); parts.Scheme != "rtp" && parts.Scheme != "srtp" {
		return 0, d
	}
	if ip, err := netip.ParseAddr(d.address); err == nil && ip.IsMulticast() && strings.Contains(address, "?") {
		var a avformat.Access
		d.ttl = usualLifetime
		a.ReadOptions(address, func(o *avutil.Options) { d.ttl = o.Int("ttl", usualLifetime, -1, 255) })
	}
	return max(parts.Port, 0), d
}

// numericAddress returns the IP address of a host. If the search fails, it returns the name.
//
// Parameters:
//   - ctx: the context that stops the search.
//   - host: the name.
func numericAddress(ctx context.Context, host string) string {
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return host
	}
	target, err := network.Resolve(ctx, host, 0)
	if err != nil {
		return host
	}
	return target.Addr().String()
}

// describe returns the lines for the stream.
func (d *sender) describe() (string, error) {
	kind := "application"
	switch d.stream.Type {
	case avcodec.Video:
		kind = "video"
	case avcodec.Audio:
		kind = "audio"
	case avcodec.Subtitle:
		kind = "text"
	}
	var text strings.Builder
	fmt.Fprintf(&text, "m=%s %d RTP/AVP %d\r\n%s", kind, d.port, d.payload, d.target.line())
	if d.stream.BitRate > 0 {
		fmt.Fprintf(&text, "b=AS:%d\r\n", d.stream.BitRate/1000)
	}
	if rate := d.stream.Parameters.FrameRate; rate.Num > 0 && rate.Den > 0 {
		fmt.Fprintf(&text, "a=framerate:%.6g\r\n", rate.Float())
	}
	f, err := d.format()
	if err != nil {
		return "", err
	}
	if f.name != "" {
		fmt.Fprintf(&text, "a=rtpmap:%d %s\r\n", d.payload, f.name)
	}
	if f.frameSize {
		fmt.Fprintf(&text, "a=framesize:%d %d-%d\r\n", d.payload, d.stream.Width, d.stream.Height)
	}
	if f.parameters != "" {
		fmt.Fprintf(&text, "a=fmtp:%d %s\r\n", d.payload, f.parameters)
	}
	return text.String(), nil
}

// format is the description of a codec.
type format struct {
	name       string // The name and the clock rate.
	parameters string
	frameSize  bool // The description gives the size of the picture. Some receivers of 3GPP need it.
}

// format returns the description of the codec.
func (d *sender) format() (f format, err error) {
	p := &d.stream.Parameters
	rate := fmt.Sprintf("/%d/%d", p.SampleRate, p.Layout.Channels)
	// fixed removes the name if the number of the payload type is sufficient.
	fixed := func(name string) string {
		if d.payload < FirstDynamic {
			return ""
		}
		return name
	}
	switch p.ID {
	case avcodec.AV1:
		f.name = "AV1/90000"
		if len(p.Extradata) > 0 {
			f.parameters, err = av1Parameters(p.Extradata)
		}
	case "dirac":
		f.name = "VC2/90000"
	case avcodec.H264:
		f.name = "H264/90000"
		f.parameters, err = d.h264Parameters()
	case "h261":
		f.name = fixed("H261/90000")
		switch [2]int{p.Width, p.Height} {
		case [2]int{176, 144}:
			f.parameters = "QCIF=1"
		case [2]int{352, 288}:
			f.parameters = "CIF=1"
		}
	case "h263", "h263p":
		if p.ID == "h263p" || d.flags&useRFC2190 == 0 {
			f = format{name: "H263-2000/90000", frameSize: true}
		}
	case avcodec.HEVC:
		f.name = "H265/90000"
		if len(p.Extradata) > 0 {
			f.parameters, err = hevcParameters(p.Extradata)
		}
	case avcodec.MPEG4:
		f = format{name: "MP4V-ES/90000", parameters: "profile-level-id=1"}
		if len(p.Extradata) > 0 {
			f.parameters += "; config=" + hexadecimal(p.Extradata)
		}
	case "aac":
		return d.aacFormat(rate)
	case "pcm_s16be":
		f.name = fixed("L16" + rate)
	case "pcm_s24be":
		f.name = fixed("L24" + rate)
	case avcodec.PCMMulaw:
		f.name = fixed("PCMU" + rate)
	case avcodec.PCMAlaw:
		f.name = fixed("PCMA" + rate)
	case "amr_nb":
		f = format{name: "AMR" + rate, parameters: "octet-align=1"}
	case "amr_wb":
		f = format{name: "AMR-WB" + rate, parameters: "octet-align=1"}
	case "vorbis":
		f.name = "vorbis" + rate
		f.parameters, err = xiphParameters(p.Extradata, vorbis.HeaderSize)
	case "theora":
		f.name = "theora/90000"
		sampling, known := map[avutil.PixelFormat]string{
			avutil.PixelFormatYUV420P: "YCbCr-4:2:0", avutil.PixelFormatYUV422P: "YCbCr-4:2:2", avutil.PixelFormatYUV444P: "YCbCr-4:4:4",
		}[p.PixelFormat]
		if !known {
			return f, fmt.Errorf("RTP does not support Theora with the pixel format %s", p.PixelFormat)
		}
		f.parameters, err = xiphParameters(p.Extradata, vp3.TheoraHeaderSize)
		f.parameters = fmt.Sprintf("delivery-method=inline; width=%d; height=%d; sampling=%s; %s", p.Width, p.Height, sampling, f.parameters)
	case "bitpacked", "rawvideo":
		group := lineFormats[p.PixelFormat]
		f.name = "raw/90000"
		f.parameters = fmt.Sprintf("sampling=%s; width=%d; height=%d; depth=%d", group.sampling, p.Width, p.Height, group.depth)
		if isInterlaced(p) {
			f.parameters += "; interlace"
		}
	case "vp8":
		f.name = "VP8/90000"
	case avcodec.VP9:
		f.name = "VP9/90000"
	case "mjpeg":
		f.name = fixed("JPEG/90000")
	case "adpcm_g722":
		f.name = fixed(fmt.Sprintf("G722/8000/%d", p.Layout.Channels))
	case "adpcm_g726":
		f.name = fixed(fmt.Sprintf("AAL2-G726-%d/%d", p.BitsPerCodedSample*8, p.SampleRate))
	case "adpcm_g726le":
		f.name = fixed(fmt.Sprintf("G726-%d/%d", p.BitsPerCodedSample*8, p.SampleRate))
	case "ilbc":
		f = format{name: fmt.Sprintf("iLBC/%d", p.SampleRate), parameters: "mode=30"}
		if p.BlockAlign == 38 {
			f.parameters = "mode=20"
		}
	case "speex":
		f.name = fmt.Sprintf("speex/%d", p.SampleRate)
	case "opus":
		// The name always has two channels, because each receiver must accept them. The parameter tells if the stream has them.
		if f.name = "opus/48000/2"; p.Layout.Channels == 2 {
			f.parameters = "sprop-stereo=1"
		}
	}
	return f, err
}

// hexadecimal returns data as digits.
//
// Parameters:
//   - data: the data.
func hexadecimal(data []byte) string { return strings.ToUpper(hex.EncodeToString(data)) }

// av1Parameters returns the profile, the level and the tier of AV1.
//
// Parameters:
//   - extradata: the configuration record, or the units of the stream.
func av1Parameters(extradata []byte) (string, error) {
	const recordSize, isRecord = 4, 0x80
	if len(extradata) >= recordSize && extradata[0]&isRecord != 0 {
		extradata = extradata[recordSize:]
	}
	s, err := av1.FindSequence(extradata)
	return fmt.Sprintf("profile=%d;level-idx=%d;tier=%d", s.Profile, s.Level, s.Tier), err
}

// h264Parameters returns the parameter sets of H.264.
func (d *sender) h264Parameters() (string, error) {
	text := "packetization-mode=1"
	if d.flags&singleNALUnits != 0 {
		text = "packetization-mode=0"
	}
	extradata := d.stream.Extradata
	if len(extradata) == 0 {
		return text, nil
	}
	units, err := avcUnits(extradata)
	if err != nil {
		return "", err
	}
	var sets [][]byte
	for _, unit := range units {
		if nal.H264.IsParameterSet(unit[0] & 0x1F) {
			sets = append(sets, unit)
		}
	}
	text += "; sprop-parameter-sets=" + base64List(sets)
	if first := FirstH264SPS(extradata); first != nil {
		text += "; profile-level-id=" + hexadecimal(first[1:4])
	}
	return text, nil
}

// base64List returns NAL units as text with commas between them.
//
// Parameters:
//   - units: the units.
func base64List(units [][]byte) string {
	list := make([]string, len(units))
	for i, unit := range units {
		list[i] = base64.StdEncoding.EncodeToString(unit)
	}
	return strings.Join(list, ",")
}

// avcUnits returns the parameter sets from the extradata of H.264.
//
// Parameters:
//   - extradata: a configuration record, or units with start codes.
func avcUnits(extradata []byte) ([][]byte, error) {
	if extradata[0] != 1 {
		return completeUnits(extradata), nil
	}
	if len(extradata) < 7 {
		return nil, errRecord
	}
	units, rest, err := recordUnits(nil, extradata[6:], int(extradata[5]&0x1F))
	if err != nil || len(rest) == 0 {
		return nil, errRecord
	}
	units, _, err = recordUnits(units, rest[1:], int(rest[0]))
	return units, err
}

// FirstH264SPS returns the first sequence parameter set of H.264, or nil if there is none that has a profile and a level.
//
// Parameters:
//   - extradata: a configuration record, or units with start codes.
func FirstH264SPS(extradata []byte) []byte {
	const smallest = 4
	if len(extradata) == 0 {
		return nil
	}
	units, err := avcUnits(extradata)
	if err != nil {
		return nil
	}
	at := slices.IndexFunc(units, func(unit []byte) bool { return len(unit) >= smallest && unit[0]&0x1F == nal.H264SPS })
	if at < 0 {
		return nil
	}
	return units[at]
}

// errRecord is the error for a configuration record that is not complete.
var errRecord = fmt.Errorf("the configuration record is not correct: %w", avutil.ErrInvalidData)

// completeUnits returns the units with start codes that are not empty.
//
// Parameters:
//   - data: the units.
func completeUnits(data []byte) [][]byte {
	return slices.DeleteFunc(slices.Collect(nal.Units(data)), func(unit []byte) bool { return len(unit) == 0 })
}

// recordUnits reads units that have a size of 2 bytes. The results are the list and the data after the units.
//
// Parameters:
//   - units: the function adds the units to this list.
//   - data: the data.
//   - count: the number of units.
func recordUnits(units [][]byte, data []byte, count int) (result [][]byte, rest []byte, err error) {
	for range count {
		if len(data) < 2 {
			return units, nil, errRecord
		}
		size := int(binary.BigEndian.Uint16(data))
		if data = data[2:]; size == 0 || size > len(data) {
			return units, nil, errRecord
		}
		units, data = append(units, data[:size]), data[size:]
	}
	return units, data, nil
}

// hevcParameters returns the parameter sets of HEVC.
//
// Parameters:
//   - extradata: a configuration record, or units with start codes.
func hevcParameters(extradata []byte) (string, error) {
	const recordSize = 23
	units := completeUnits(extradata)
	if extradata[0] == 1 {
		if units = nil; len(extradata) < recordSize {
			return "", errRecord
		}
		rest := extradata[recordSize:]
		for range extradata[recordSize-1] {
			var err error
			if len(rest) < 3 {
				return "", errRecord
			}
			if units, rest, err = recordUnits(units, rest[3:], int(binary.BigEndian.Uint16(rest[1:]))); err != nil {
				return "", err
			}
		}
	}
	names := []string{"sprop-vps", "sprop-sps", "sprop-pps"}
	const firstSet = 32 // The type of the first of the three parameter sets.
	for i, name := range names {
		var sets [][]byte
		for _, unit := range units {
			if int(unit[0]>>1&0x3F) == firstSet+i {
				sets = append(sets, unit)
			}
		}
		if len(sets) == 0 {
			return "", fmt.Errorf("the HEVC extradata does not have all parameter sets: %w", avutil.ErrInvalidData)
		}
		names[i] = name + "=" + base64List(sets)
	}
	return strings.Join(names, "; "), nil
}

// aacFormat returns the description of AAC.
//
// Parameters:
//   - rate: the sample rate and the number of channels.
func (d *sender) aacFormat(rate string) (format, error) {
	p := &d.stream.Parameters
	if d.flags&useLATM == 0 {
		if len(p.Extradata) == 0 {
			return format{}, errors.New("the session description needs the AAC configuration: use an MP4 input or encode the audio again")
		}
		return format{
			name: "MPEG4-GENERIC" + rate,
			parameters: "profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3; config=" +
				hexadecimal(p.Extradata),
		}, nil
	}
	index := slices.Index(mpeg4audio.SampleRates[:], p.SampleRate)
	if index < 0 {
		return format{}, fmt.Errorf("RTP does not support AAC with a sample rate of %d Hz", p.SampleRate)
	}
	// The profile of AAC-LC depends on the sample rate and on the number of channels.
	level, channels := 0x2B, p.Layout.Channels
	switch {
	case p.SampleRate <= 24000 && channels <= 2:
		level = 0x28
	case p.SampleRate > 24000 && p.SampleRate <= 48000 && channels <= 2:
		level = 0x29
	case p.SampleRate > 24000 && p.SampleRate <= 48000 && channels <= 5:
		level = 0x2A
	}
	config := []byte{0x40, 0, 0x20 | byte(index), byte(channels << 4), 0x3F, 0xC0}
	return format{
		name:       "MP4A-LATM" + rate,
		parameters: fmt.Sprintf("profile-level-id=%d;cpresent=0;config=%x", level, config),
	}, nil
}

// xiphParameters returns the headers of Vorbis or Theora. Refer to RFC 5215, section 3.2.1.
//
// Parameters:
//   - extradata: the three headers.
//   - first: the size of the first header.
func xiphParameters(extradata []byte, first int) (string, error) {
	headers, err := xiph.Split(extradata, first)
	if err != nil {
		return "", err
	}
	size := len(headers[0]) + len(headers[2])
	const (
		headerCount = 2 // The number of headers minus one. The header with the comments is empty.
		comments    = 0
	)
	data := []byte{0, 0, 0, 1, xiphIdentifier >> 16, xiphIdentifier >> 8 & 0xFF, xiphIdentifier & 0xFF,
		byte(size >> 8), byte(size), headerCount, byte(len(headers[0])), comments}
	data = append(append(data, headers[0]...), headers[2]...)
	return "configuration=" + base64.StdEncoding.EncodeToString(data), nil
}
