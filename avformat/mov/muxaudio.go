// Sample descriptions of audio in MP4 files for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// isLongPCM tells if a codec is PCM with more than 16 bits. The result isLittle gives the byte order.
//
// Parameters:
//   - id: the codec.
func isLongPCM(id avcodec.ID) (isLong, isLittle bool) {
	switch id {
	case "pcm_s24le", "pcm_s32le", "pcm_f32le", "pcm_f64le":
		return true, true
	case "pcm_s24be", "pcm_s32be", "pcm_f32be", "pcm_f64be":
		return true, false
	}
	return false, false
}

// linearFlags returns the flags of PCM in the second version of the QuickTime sample description. The result is zero for
// other codecs.
//
// Parameters:
//   - id: the codec.
func linearFlags(id avcodec.ID) uint32 {
	switch id {
	case "pcm_f32be", "pcm_f64be":
		return 11
	case "pcm_f32le", "pcm_f64le":
		return 9
	case "pcm_u8":
		return 10
	case "pcm_s16be", "pcm_s24be", "pcm_s32be":
		return 14
	case "pcm_s8", "pcm_s16le", "pcm_s24le", "pcm_s32le":
		return 12
	}
	return 0
}

// audioVersion returns the version of the sample description for a track.
//
// Parameters:
//   - t: the track.
func audioVersion(t *outputTrack) uint16 {
	f := t.format
	channels := f.Layout.Channels
	switch t.mode {
	case modeMP4:
		if f.SampleRate > math.MaxUint16 && (t.tag == tagIPCM || t.tag == tagFPCM) {
			return 1
		}
	case modeMOV:
		if f.SampleRate > math.MaxUint16 || channels == 0 || channels > 2 || f.ID == avcodec.EAC3 {
			return 2
		}
		if isLong, _ := isLongPCM(f.ID); isLong || t.variableSize ||
			slices.Contains([]avcodec.ID{"adpcm_ms", "adpcm_ima_wav", "qdm2"}, f.ID) {
			return 1
		}
	}
	return 0
}

// audioDescription writes the sample description of an audio track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) audioDescription(b *boxes, t *outputTrack) error {
	version, tag := audioVersion(t), t.tag
	if version == 2 && linearFlags(t.format.ID) != 0 {
		tag = avformat.MakeTag("lpcm")
	}
	name := tagText(tag)
	if m.encryption != nil {
		name = "enca"
	}
	var err error
	b.box(name, func() {
		b.zeros(6)
		b.u16(1) // The index of the data reference.
		b.u16(version)
		b.zeros(6)
		if version == 2 {
			t.longAudioHeader(b)
		} else {
			t.audioHeader(b)
		}
		if t.mode == modeMOV && version == 1 {
			packet := uint32(t.format.FrameSize)
			if isLong, _ := isLongPCM(t.format.ID); isLong {
				packet = 1
			}
			// These are the sizes of a packet, a frame and a sample.
			b.numbers(packet, uint32(t.sampleSize/t.format.Layout.Channels), uint32(t.sampleSize), 2)
		}
		if err = m.audioConfiguration(b, t, version); err != nil {
			return
		}
		switch t.mode {
		case modeMP4:
			m.soundField(b, t)
			t.descriptionVersion = byte(version)
		case modeMOV:
			m.channelBox(b, t)
		}
		if m.encryption != nil {
			m.encryption.writeScheme(b, t.tag)
		}
		if m.writeRates {
			t.rateBox(b)
		}
	})
	return err
}

// audioHeader writes the format of the audio.
//
// Parameters:
//   - b: the function adds the fields to this buffer.
func (t *outputTrack) audioHeader(b *boxes) {
	f := t.format
	channels, rate, bits, compression := f.Layout.Channels, f.SampleRate, 16, 0
	if t.mode == modeMOV {
		switch f.ID {
		case "pcm_u8", "pcm_s8":
			bits = 8
		case "adpcm_g726":
			bits = f.BitsPerCodedSample
		}
		if t.variableSize {
			compression = -2
		}
	} else {
		if f.ID == avcodec.FLAC || f.ID == avcodec.ALAC {
			bits = f.BitsPerRawSample
		}
		for rate > math.MaxUint16 {
			rate >>= 1
		}
	}
	switch {
	case t.tag == tagIAMF: // The reader finds the format in the audio data.
		channels, rate = 0, 0
	case f.ID == avcodec.Opus:
		rate = 48000
	}
	b.halves(uint16(channels), uint16(bits), uint16(compression), 0)
	if f.ID == "truehd" && t.tag != tagIAMF {
		b.u32(uint32(f.SampleRate))
	} else {
		b.halves(uint16(rate), 0)
	}
}

// longAudioHeader writes the format of the audio in the second version of the QuickTime sample description.
//
// Parameters:
//   - b: the function adds the fields to this buffer.
func (t *outputTrack) longAudioHeader(b *boxes) {
	f := t.format
	b.halves(3, 16, 0xFFFE, 0)
	b.numbers(1<<16, 72)
	b.u64(math.Float64bits(float64(f.SampleRate)))
	b.numbers(uint32(f.Layout.Channels), 0x7F000000, uint32(f.ID.BitsPerSample()), linearFlags(f.ID),
		uint32(t.sampleSize), uint32(t.samplesPerPacket()))
}

// audioConfiguration writes the box with the configuration of the codec.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
//   - version: the version of the sample description.
func (m *muxer) audioConfiguration(b *boxes, t *outputTrack, version uint16) error {
	id := t.format.ID
	if isLong, _ := isLongPCM(id); t.mode == modeMOV && (isLong && version == 1 || slices.Contains([]avcodec.ID{
		"aac", avcodec.AC3, avcodec.EAC3, "amr_nb", avcodec.ALAC, "adpcm_ms", "adpcm_ima_wav", "qdm2",
	}, id)) {
		m.waveBox(b, t)
		return nil
	}
	switch {
	case t.tag == tagMP4A:
		t.streamBox(b)
		return nil
	case t.tag == tagIAMF:
		return t.immersive.writeBox(b)
	}
	switch id {
	case "amr_nb":
		t.adaptiveBox(b)
	case avcodec.AC3:
		return t.ac3Box(b)
	case avcodec.EAC3:
		return t.eac3Box(b)
	case avcodec.ALAC:
		b.bytes(t.extradata())
	case "wmapro":
		return m.waveHeader(b, "wfex", *t.format, true)
	case avcodec.FLAC:
		return t.flacBox(b)
	case avcodec.Opus:
		return t.opusBox(b)
	case "truehd":
		return t.trueHDBox(b)
	case "mpegh_3d_audio":
		return t.mpeghBox(b)
	default:
		if t.tag == tagIPCM || t.tag == tagFPCM {
			return t.linearBoxes(b)
		}
		if len(t.extradata()) > 0 {
			b.simpleBox("glbl", t.extradata())
		}
	}
	return nil
}

// waveBox writes the box that contains the configuration of the codec in QuickTime files.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) waveBox(b *boxes, t *outputTrack) {
	id := t.format.ID
	b.box("wave", func() {
		if id != "qdm2" {
			b.box("frma", func() { b.tag(t.tag) })
		}
		// If the configuration is not correct, the box does not have it.
		switch isLong, isLittle := isLongPCM(id); {
		case id == "aac":
			b.box("mp4a", func() { b.u32(0) }) // Some players need this empty box.
			t.streamBox(b)
		case isLong:
			b.box("enda", func() {
				if isLittle {
					b.u16(1)
				} else {
					b.u16(0)
				}
			})
		case id == "amr_nb":
			t.adaptiveBox(b)
		case id == avcodec.AC3:
			_ = t.ac3Box(b)
		case id == avcodec.EAC3:
			_ = t.eac3Box(b)
		case id == avcodec.ALAC || id == "qdm2":
			b.bytes(t.extradata())
		case id == "adpcm_ms" || id == "adpcm_ima_wav":
			format := *t.format
			code := t.tag >> 16
			format.Tag = code>>8&0xFF | code&0xFF<<8 // The code in RIFF files is in the last two characters.
			_ = m.waveHeader(b, tagText(t.tag), format, false)
		}
		b.numbers(8, 0) // The end of the list.
	})
}

// waveHeader writes a box with the header of a RIFF file.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - name: the name of the box.
//   - format: the format of the audio.
//   - extended: true to write the size of the extradata also if there is no extradata.
func (m *muxer) waveHeader(b *boxes, name string, format avcodec.Parameters, extended bool) (err error) {
	w := avformat.NewMemoryWriter()
	if err = riff.WriteWaveHeader(w, &format, riff.WaveOptions{Extended: extended, Warn: m.out.Warn}); err == nil {
		b.simpleBox(name, w.Contents())
	}
	return err
}

// adaptiveBox writes the configuration of AMR.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) adaptiveBox(b *boxes) {
	name := "damr"
	if t.mode == modeMOV {
		name = "samr"
	}
	b.box(name, func() {
		b.text("FFMP")
		// These are the version of the decoder, all modes of AMR-NB, no limit for changes, and one frame for each sample.
		b.bytes([]byte{0, 0x81, 0xFF, 0, 1})
	})
}

// flacBox writes the configuration of FLAC.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) flacBox(b *boxes) error {
	const streamInfoSize, last = 34, 0x80
	if len(t.extradata()) != streamInfoSize {
		return fmt.Errorf("the FLAC configuration is not correct: %w", avutil.ErrInvalidData)
	}
	b.fullBox("dfLa", 0, 0, func() {
		b.u32(last<<24 | streamInfoSize)
		b.bytes(t.extradata())
	})
	return nil
}

// opusBox writes the configuration of Opus. It has the same fields as the header in Ogg files, but it is big-endian.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) opusBox(b *boxes) error {
	const headerSize = 19
	header := t.extradata()
	if len(header) < headerSize || header[18] != 0 && len(header) < headerSize+2+int(header[9]) {
		return fmt.Errorf("invalid extradata size: %w", avutil.ErrInvalidData)
	}
	channels, family, little := header[9], header[18], binary.LittleEndian
	b.box("dOps", func() {
		b.byte(0) // The version.
		b.byte(channels)
		b.u16(little.Uint16(header[10:]))
		b.u32(little.Uint32(header[12:]))
		b.u16(little.Uint16(header[16:]))
		b.byte(family)
		if family != 0 {
			b.bytes(header[headerSize : headerSize+2+int(channels)])
		}
	})
	return nil
}

// errEarlyHeader is the error for a header that needs data from the first packets.
var errEarlyHeader = errors.New("the file header is before the first packets. Set the delay_moov flag to fix this")

// trueHDBox writes the configuration of TrueHD.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) trueHDBox(b *boxes) error {
	const headerSize, sync = 20, 0xF8726FBA
	data, big := t.extradata(), binary.BigEndian
	if len(data) < headerSize {
		return fmt.Errorf("cannot write the TrueHD configuration: %w", errEarlyHeader)
	}
	size := int(big.Uint16(data)&0xFFF) * 2
	if size < headerSize || size > len(data) || big.Uint32(data[4:]) != sync {
		return fmt.Errorf("the TrueHD configuration is not correct: %w", avutil.ErrInvalidData)
	}
	b.box("dmlp", func() {
		b.u32(big.Uint32(data[8:]))
		b.u16(big.Uint16(data[18:]) << 1)
		b.u32(0)
	})
	return nil
}

// mpeghBox writes the configuration of MPEG-H 3D Audio.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) mpeghBox(b *boxes) error {
	size := len(t.extradata())
	if size == 0 || size > math.MaxUint16 {
		return fmt.Errorf("invalid extradata size %d for MPEG-H stream", size)
	}
	const unknown = -99 // The value in FFmpeg.
	b.box("mhaC", func() {
		b.byte(1) // The version.
		b.byte(byte(t.format.Profile.Or(unknown)*5 + t.format.Level.Or(unknown)))
		b.byte(byte(max(slices.IndexFunc(codePoints[:], func(name string) bool {
			layout, err := avutil.ParseLayout(name)
			return name != "" && err == nil && slices.Equal(layout.List(), t.format.Layout.List())
		}), 0)))
		b.u16(uint16(size))
		b.bytes(t.extradata())
	})
	return nil
}

// linearBoxes writes the configuration of PCM in MP4 files.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
func (t *outputTrack) linearBoxes(b *boxes) error {
	f := t.format
	if f.SampleRate > math.MaxUint16 {
		b.fullBox("srat", 0, 0, func() { b.u32(uint32(f.SampleRate)) })
	}
	if f.Layout.Channels > 1 {
		contents, ok := isom.AppendChannelLayout(nil, f.Layout)
		if !ok {
			return fmt.Errorf("unsupported channel layout %s", f.Layout)
		}
		b.fullBox("chnl", 0, 0, func() { b.bytes(contents) })
	}
	b.fullBox("pcmC", 0, 0, func() {
		if _, isLittle := isLongPCM(f.ID); isLittle || f.ID == "pcm_s16le" {
			b.byte(1)
		} else {
			b.byte(0)
		}
		bits := f.BitsPerRawSample
		if bits == 0 {
			bits = f.ID.ExactBitsPerSample()
		}
		b.byte(byte(bits))
	})
	return nil
}

// soundField writes the box SA3D that describes a sound field. The user gives the layout in the metadata.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) soundField(b *boxes, t *outputTrack) {
	text, ok := t.stream.Metadata.Get("SA3D")
	if !ok {
		return
	}
	layout, err := avutil.ParseLayout(text)
	channels := layout.List()
	field, order := 0, -1 // The number of channels with a part of the sound field.
	for field < len(channels) && channels[field] == avutil.ChannelAmbisonic+avutil.Channel(field) {
		field++
	}
	for (order+2)*(order+2) <= field {
		order++
	}
	others := channels[field:]
	if err != nil || len(channels) != t.stream.Layout.Channels || order < 0 || (order+1)*(order+1) != field ||
		len(others) != 0 && !slices.Equal(others, avutil.DefaultLayout(2).List()) {
		m.warn("Invalid SA3D layout: %q", text)
		return
	}
	b.box("SA3D", func() {
		b.byte(0) // The version.
		if len(others) > 0 {
			b.byte(0x80) // The last two channels do not follow the head of the user.
		} else {
			b.byte(0)
		}
		b.u32(uint32(order))
		b.zeros(2) // The usual order and the usual amplitude of the channels.
		b.u32(uint32(len(channels)))
		for i := range channels {
			b.u32(uint32(i))
		}
	})
}

// channelBox writes the layout of the channels in QuickTime files.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) channelBox(b *boxes, t *outputTrack) {
	if t.mix == mixSeparate {
		return
	}
	contents, ok := isom.AppendChannels(nil, t.format)
	if !ok {
		m.warn("not writing 'chan' tag due to lack of channel information")
		return
	}
	const unknown, mono, center = 0xFFFF << 16, 100<<16 | 1, 3
	switch binary.BigEndian.Uint32(contents) {
	case unknown:
		return
	case mono:
		if t.mix == mixCenter { // This track is one channel of a layout with a center.
			var label boxes
			label.numbers(0, 0, 1, center, 0, 0, 0, 0)
			contents = label
		}
	}
	b.fullBox("chan", 0, 0, func() { b.bytes(contents) })
}

// dolbyInfo collects the information about an AC-3 or E-AC-3 stream from its packets.
type dolbyInfo struct {
	header   ac3.Header // The first header.
	known    bool       // The header is known.
	rate     int        // The largest bit rate in kbit/s.
	rateCode int        // The largest code of the bit rate in AC-3, or -1.
	objects  int        // The complexity of the objects.

	dependents int    // The number of dependent frames in the first packet.
	locations  uint16 // The channels in the dependent frames.

	pending *avcodec.Packet // The packet that does not yet have all its blocks, or nil.
	blocks  int             // The number of its blocks.
	ended   bool            // There are no more packets. The muxer writes the pending packet as it is.
}

// packetBlocks is the number of blocks that a packet must have in MP4 files.
const packetBlocks = 6

// add reads a packet and combines packets until they have the correct number of blocks. The result is the packet to write,
// or nil if there is none now.
//
// Parameters:
//   - m: the muxer.
//   - t: the track.
//   - p: the packet.
func (d *dolbyInfo) add(m *muxer, t *outputTrack, p *avcodec.Packet) (*avcodec.Packet, error) {
	if d.ended {
		return p, nil
	}
	h, err := ac3.ParseHeader(p.Data)
	if err != nil {
		if len(t.samples) == 0 {
			m.warn("Dropping invalid packet from start of the stream")
			return nil, nil
		}
		return nil, err
	}
	d.rate, d.rateCode, d.objects = max(d.rate, int(h.BitRate/1000)), max(d.rateCode, h.BitRateCode), h.Complexity
	if !d.known {
		if d.header.Version != 0 {
			d.known = true // The first packet has all frames that belong together.
		} else if err := d.addFirst(t, h, p.Data); err != nil {
			return nil, err
		}
	}
	switch {
	case d.blocks == 0 && h.Blocks == packetBlocks:
		return p, nil
	case d.blocks+h.Blocks > packetBlocks:
		return nil, fmt.Errorf("the E-AC-3 packets do not have the usual number of blocks: %w", avutil.ErrInvalidData)
	case d.blocks == 0:
		d.pending, d.blocks = p.Share(), h.Blocks
		return nil, nil
	}
	return d.combine(t, p, h.Blocks), nil
}

// combine adds a packet to the packet that waits. The result is the complete packet, or nil.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
//   - blocks: its number of blocks.
func (d *dolbyInfo) combine(t *outputTrack, p *avcodec.Packet, blocks int) *avcodec.Packet {
	duration := p.Duration
	if p.SkipStart != 0 || p.SkipEnd != 0 {
		d.pending.SkipStart, d.pending.SkipEnd = p.SkipStart, p.SkipEnd
		if size := int64(t.format.FrameSize); size != 0 {
			rate := avutil.Rational{Num: 1, Den: t.format.SampleRate}
			duration = max(duration, avutil.RescaleTime(size, rate, t.stream.TimeBase))
		}
	}
	joined := slices.Concat(d.pending.Data, p.Data)
	d.pending.SetBuffer(nil, joined)
	d.pending.Duration += duration
	if d.blocks += blocks; d.blocks != packetBlocks {
		return nil
	}
	d.blocks = 0
	return d.pending.Take()
}

// addFirst uses the first packet. A packet of E-AC-3 can have frames with more channels.
//
// Parameters:
//   - t: the track.
//   - h: the first header in the packet.
//   - data: the packet.
func (d *dolbyInfo) addFirst(t *outputTrack, h ac3.Header, data []byte) error {
	d.header = h
	if t.format.ID == avcodec.AC3 {
		d.known = true
		return nil
	}
	for position := h.FrameSize; position != len(data); position += h.FrameSize {
		var err error
		if h, err = ac3.ParseHeader(data[min(position, len(data)):]); err != nil {
			return err
		}
		if h.FrameType != ac3.Dependent {
			return fmt.Errorf("an E-AC-3 packet has several independent frames: %w", avutil.ErrInvalidData)
		}
		d.dependents++
		if h.ChannelMap == 0 {
			d.locations |= uint16(h.Mode)
			continue
		}
		// The box has a different order of the bits, and it does not have the channel at bit 2.
		for bit := range 8 {
			d.locations |= h.ChannelMap >> (10 - bit) & 1 << bit
		}
		d.locations |= h.ChannelMap >> 1 & 1 << 8
	}
	return nil
}

// ac3Box writes the configuration of AC-3.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) ac3Box(b *boxes) error {
	d := t.dolby
	const lastVersion = 8
	switch {
	case d == nil || !d.known:
		return fmt.Errorf("cannot write the AC-3 configuration: %w", errEarlyHeader)
	case d.header.Version > lastVersion:
		return fmt.Errorf("MP4 files cannot contain AC-3 with the bit stream identifier %d", d.header.Version)
	case d.rateCode < 0:
		return fmt.Errorf("there is no AC-3 code for the bit rate %d kbit/s", d.rate)
	}
	w := bitio.NewWriter(nil)
	d.writeFormat(&w, false)
	w.Bits(5, uint32(d.rateCode))
	w.Bits(5, 0)
	b.simpleBox("dac3", w.Bytes())
	return nil
}

// writeFormat writes the format of the independent frames.
//
// Parameters:
//   - w: the function adds the bits to this writer.
//   - enhanced: true for E-AC-3, which has two more bits.
func (d *dolbyInfo) writeFormat(w *bitio.Writer, enhanced bool) {
	w.Bits(2, uint32(d.header.SampleRateCode))
	w.Bits(5, uint32(d.header.Version))
	if enhanced {
		w.Bits(2, 0)
	}
	w.Bits(3, uint32(d.header.Service))
	w.Bits(3, uint32(d.header.Mode))
	w.Flag(d.header.HasLowFrequency)
}

// eac3Box writes the configuration of E-AC-3.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (t *outputTrack) eac3Box(b *boxes) error {
	d := t.dolby
	if d == nil {
		return fmt.Errorf("cannot write the E-AC-3 configuration: %w", errEarlyHeader)
	}
	w := bitio.NewWriter(nil)
	w.Bits(13, uint32(d.rate))
	w.Bits(3, 0) // The number of independent streams minus one.
	d.writeFormat(&w, true)
	w.Bits(3, 0)
	w.Bits(4, uint32(d.dependents))
	if d.dependents == 0 {
		w.Bits(1, 0)
	} else {
		w.Bits(9, uint32(d.locations))
	}
	if d.objects != 0 {
		w.Bits(8, 1) // The stream has objects.
		w.Bits(8, uint32(d.objects))
	}
	b.simpleBox("dec3", w.Bytes())
	return nil
}
