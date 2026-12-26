// Blocks of the Matroska muxer
// Copyright (c) 2007 David Conrad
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

// Ported to Go from libavformat/matroskaenc.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/opus"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the numbers of the elements in a cluster.
const (
	idClusterTime = 0xE7
	idSimpleBlock = 0xA3
	idBlockGroup  = 0xA0
	idBlock       = 0xA1
)

// selectConversion selects the function that changes the packets of a track.
//
// Parameters:
//   - t: the track.
func (m *muxer) selectConversion(t *outputTrack) {
	switch t.ID {
	case "wavpack":
		t.convert = splitWavPack
	case "h264", "hevc", "vvc":
		if len(t.Extradata) > 6 && nal.HasStartCode(t.Extradata) {
			t.convert = func(dst []byte, p *avcodec.Packet) ([]byte, error) { return nal.AppendWithSizes(dst, p.Data), nil }
		}
	case "prores":
		t.skip = 8 // The first QuickTime atom.
	case avcodec.AV1:
		t.convert = func(dst []byte, p *avcodec.Packet) ([]byte, error) { return av1.AppendStored(dst, p.Data) }
	case avcodec.WebVTT:
		t.convert = joinWebVTT
	}
}

// splitWavPack removes the parts of the headers of WavPack blocks that a Matroska file does not contain. Refer to
// joinWavPack, which does the opposite.
//
// Parameters:
//   - dst: the buffer for the result.
//   - p: the packet.
func splitWavPack(dst []byte, p *avcodec.Packet) ([]byte, error) {
	const headerSize, first, last = 32, 0x800, 0x1000
	order := binary.LittleEndian
	for data := p.Data; len(data) >= headerSize; {
		size := int64(order.Uint32(data[4:])) - (headerSize - 8)
		if string(data[:4]) != "wvpk" || size < 0 || size > int64(len(data)-headerSize) {
			return dst, fmt.Errorf("a WavPack block is not correct: %w", avutil.ErrInvalidData)
		}
		flags := order.Uint32(data[24:])
		if flags&first != 0 {
			dst = append(dst, data[20:24]...) // The number of samples.
		}
		dst = append(dst, data[24:32]...) // The flags and the checksum.
		if flags&first == 0 || flags&last == 0 {
			dst = order.AppendUint32(dst, uint32(size))
		}
		data = data[headerSize:]
		dst, data = append(dst, data[:size]...), data[size:]
	}
	return dst, nil
}

// joinWebVTT adds the lines with the identifier and the settings of a subtitle before its text.
//
// Parameters:
//   - dst: the buffer for the result.
//   - p: the packet.
func joinWebVTT(dst []byte, p *avcodec.Packet) ([]byte, error) {
	dst = append(append(dst, p.SideData.Get(avcodec.SideWebVTTIdentifier)...), '\n')
	dst = append(append(dst, p.SideData.Get(avcodec.SideWebVTTSettings)...), '\n')
	return append(dst, p.Data...), nil
}

// WritePacket implements [avformat.Muxer].
//
// The muxer keeps each audio packet until the next packet. Thus an audio packet with the time of a video key frame is in the
// same cluster as the key frame, as WebM recommends.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	t := m.tracks[p.Stream]
	if err := m.readNewExtradata(t, p); err != nil {
		return err
	}
	if m.clusterPosition >= 0 && m.needsCluster(t, p) {
		m.endCluster()
	}
	if err := m.writeWaitingAudio(); err != nil {
		return err
	}
	if t.Type == avcodec.Audio {
		if len(p.Data) > 0 {
			m.audio = p.Share()
		}
		return m.out.Writer.Err()
	}
	if err := m.writeBlock(t, p); err != nil {
		return err
	}
	return m.out.Writer.Err()
}

// writeWaitingAudio writes the audio packet that waits, if there is one.
func (m *muxer) writeWaitingAudio() error {
	if m.audio == nil {
		return nil
	}
	p := m.audio
	m.audio = nil
	defer p.Release()
	return m.writeBlock(m.tracks[p.Stream], p)
}

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error {
	m.endCluster()
	return m.out.Writer.Err()
}

// blockTime returns the time of a packet in the file before the value for the codec delay.
//
// Parameters:
//   - p: the packet.
func (t *outputTrack) blockTime(p *avcodec.Packet) int64 {
	if t.writeDTS {
		return p.DTS
	}
	return p.PTS
}

// needsCluster tells if a packet must start a new cluster.
//
// Parameters:
//   - t: the track of the packet.
//   - p: the packet.
func (m *muxer) needsCluster(t *outputTrack, p *avcodec.Packet) bool {
	late := t.blockTime(p)-m.clusterTime+t.delay > m.timeLimit
	if m.dash {
		// Each cluster of a DASH video starts with a key frame.
		return t.Type == avcodec.Video && p.Key || t.Type == avcodec.Audio && late
	}
	size := len(m.cluster)
	return size > m.clusterLimit || late || t.Type == avcodec.Video && p.Key && size > 4*1024
}

// startCluster starts a cluster.
//
// Parameters:
//   - time: the time of the first block.
func (m *muxer) startCluster(time int64) {
	m.cluster = m.newSection(m.cluster)
	m.clusterPosition, m.clusterTime = m.out.Writer.Tell(), max(time, 0)
	m.cluster.uint(idClusterTime, uint64(m.clusterTime))
}

// endCluster writes the cluster, if there is one.
func (m *muxer) endCluster() {
	if m.clusterPosition < 0 {
		return
	}
	if !m.hasVideo {
		for _, t := range m.tracks {
			t.hasCue = false
		}
	}
	m.writeSection(idCluster, m.cluster, 0)
	m.clusterPosition = -1
}

// writeBlock writes one packet.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) writeBlock(t *outputTrack, p *avcodec.Packet) error {
	time := t.blockTime(p)
	if time == avutil.NoTimestamp {
		return errors.New("a packet without a time is not possible")
	}
	time += t.delay
	if difference := time - m.clusterTime; m.clusterPosition >= 0 && difference != int64(int16(difference)) {
		m.out.Warn(fmt.Sprintf("Starting new cluster due to a timestamp jump in stream %d: timestamp %d ms, current cluster timestamp %d ms",
			t.Index, time, m.clusterTime))
		m.endCluster()
	}
	if m.clusterPosition < 0 {
		m.startCluster(time)
	}
	isSubtitle := t.Type == avcodec.Subtitle
	key, duration := isSubtitle || p.Key, max(p.Duration, 0)
	position := int64(len(m.cluster))
	if err := m.addBlock(t, p, key, time, duration); err != nil {
		return err
	}
	if key && m.seekable && (t.Type == avcodec.Video || isSubtitle || !m.hasVideo && !t.hasCue) {
		c := outputCue{track: t, time: time, cluster: m.clusterPosition - m.segment, block: position}
		if isSubtitle {
			c.duration = duration
		}
		m.addCue(c)
		t.hasCue = true
	}
	t.last = time
	m.end, t.end = max(m.end, time+duration), max(t.end, time+duration)
	return nil
}

// addBlock adds a block to the cluster. It is a simple block if no other data is necessary, or a group.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
//   - key: true for a key frame.
//   - time: the time of the block.
//   - duration: the duration of the packet, or zero.
func (m *muxer) addBlock(t *outputTrack, p *avcodec.Packet, key bool, time, duration int64) error {
	payload := p.Data
	if t.skip <= len(payload) {
		payload = payload[t.skip:]
	}
	if t.convert != nil {
		var err error
		if m.payload, err = t.convert(m.payload[:0], p); err != nil {
			return fmt.Errorf("error when reformatting data of a packet from stream %d: %w", t.Index, err)
		}
		payload = m.payload
	}
	m.extras = m.extras[:0]
	if needsDuration(t, p, duration) {
		m.extras.uint(0x9B, uint64(duration))
	}
	if p.SkipEnd > 0 {
		padding := avutil.RescaleTime(int64(p.SkipEnd), avutil.Rational{Num: 1, Den: t.SampleRate}, nanoseconds)
		m.extras.int(0x75A2, padding)
	}
	if err := m.addBlockAdditions(t, p); err != nil {
		return err
	}
	size := numberSize(t.number) + 3 + len(payload)
	id, flags := uint32(idSimpleBlock), byte(0)
	// WebM needs a group for each WebVTT subtitle.
	if len(m.extras) > 0 || t.ID == avcodec.WebVTT {
		id = idBlock
		if !key {
			m.extras.int(0xFB, t.last-time)
		}
		m.cluster.start(idBlockGroup, 1+lengthSize(size)+size+len(m.extras))
	} else if key {
		flags = 0x80
	}
	e := &m.cluster
	e.start(id, size)
	e.number(t.number, numberSize(t.number))
	*e = binary.BigEndian.AppendUint16(*e, uint16(time-m.clusterTime))
	*e = append(append(append(*e, flags), payload...), m.extras...)
	return nil
}

// needsDuration tells if the file must have the duration of a packet, because a demuxer cannot calculate it.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
//   - duration: the duration, or zero.
func needsDuration(t *outputTrack, p *avcodec.Packet, duration int64) bool {
	unusual := t.longDuration > 0 && duration != t.longDuration && duration != t.shortDuration
	if duration > 0 && (t.Type == avcodec.Subtitle || unusual) {
		return true
	}
	if t.ID != avcodec.Opus {
		return false
	}
	samples, correct := opus.PacketDuration(p.Data)
	return correct && avutil.RescaleTime(samples, avutil.Rational{Num: 1, Den: opus.SampleRate}, t.TimeBase) != duration
}

// addBlockAdditions adds the additional data of a packet to the elements after the block.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) addBlockAdditions(t *outputTrack, p *avcodec.Packet) error {
	if len(p.SideData) == 0 {
		return nil
	}
	e := &m.extras
	var err error
	// add adds one part of the data.
	add := func(id uint64, parts ...[]byte) {
		var data []byte
		for _, part := range parts {
			data = append(data, part...)
		}
		e.master(0xA6, func() {
			e.uint(0xEE, id)
			e.binary(0xA5, data)
		})
		t.maxAddition = max(t.maxAddition, id)
	}
	e.optional(0x75A1, func() {
		opaque := p.SideData.Get(avcodec.SideMatroskaBlockAdditional)
		if len(opaque) >= 8 && binary.BigEndian.Uint64(opaque) == additionOpaque {
			add(additionOpaque, opaque[8:])
		}
		if t.Type != avcodec.Video {
			return
		}
		var message []byte
		if metadata, found := avcodec.UnpackSideData[avcodec.HDR10Plus](p.SideData.Get(avcodec.SideHDR10Plus)); found {
			if message, err = metadata.Pack(); err != nil {
				return
			}
			add(additionT35, []byte{countryUS, 0, providerSamsung, 0, 1, 4}, message)
		}
		if metadata, found := avcodec.UnpackSideData[avcodec.HDR2094App5](p.SideData.Get(avcodec.SideHDR2094App5)); found {
			if message, err = metadata.Pack(); err != nil {
				return
			}
			add(additionT35, []byte{countryUS, 0, providerSMPTE, 0, 1}, message)
		}
		if enhancement := p.SideData.Get(avcodec.SideLCEVC); enhancement != nil {
			add(additionT35, []byte{countryUK, 0, providerVNova >> 8, providerVNova & 0xFF}, enhancement)
		}
	})
	return err
}
