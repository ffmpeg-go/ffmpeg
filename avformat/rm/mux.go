// The muxer for RealMedia files
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/rmenc.c in FFmpeg 9.1.

package rm

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	mostVideoData = math.MaxUint16 - 23 // The size of a video packet without the longest header.
	largeFrame    = 0x4000              // The sizes of these frames have 4 bytes.
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rm", LongName: "RealMedia", Extensions: []string{"rm", "ra"}},
		AudioCodec: "ac3", VideoCodec: "rv10", Tags: avformat.TagTables{codecTags}, New: newMuxer,
	})
}

// track is the state of a stream that the muxer writes.
type track struct {
	*avformat.Stream
	rate    avutil.Rational // The number of packets in each second.
	packets int
	bytes   int
	largest int // The size of the largest packet.
	total   int // The number of packets if it is known.

}

// muxer writes RealMedia files.
type muxer struct {
	out    *avformat.Output
	tracks []track
	data   int64 // The position of the part with the packets.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	if len(out.Streams) > 2 {
		return nil, errors.New("at most 2 streams are currently supported for muxing in RM")
	}
	return &muxer{out: out}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	for _, s := range m.out.Streams {
		t := track{Stream: s}
		switch s.Type {
		case avcodec.Audio:
			t.rate, t.largest = avutil.Rational{Num: s.SampleRate, Den: int(s.SamplesIn(0))}, 1024
		case avcodec.Video:
			t.rate, t.largest = avutil.Rational{Num: s.TimeBase.Den, Den: s.TimeBase.Num}, 4096
		default:
			return fmt.Errorf("the format cannot contain a %s stream", s.Type)
		}
		m.tracks = append(m.tracks, t)
	}
	return m.writeHeader(0)
}

// milliseconds returns the time of a packet.
//
// Parameters:
//   - packets: the number of packets before it.
func (t *track) milliseconds(packets int) int {
	if t.rate.Num <= 0 {
		return 0
	}
	return int(int32(avutil.Rescale(int64(packets), int64(t.rate.Den)*1000, int64(t.rate.Num), avutil.RoundZero)))
}

// writeHeader writes all parts before the packets. The muxer writes them again at the end of the file.
//
// Parameters:
//   - size: the number of bytes in the packets.
func (m *muxer) writeHeader(size int) error {
	w, count := m.out.Writer, len(m.tracks)
	var bitRate, largest, packets, bytes, duration int
	for i := range m.tracks {
		t := &m.tracks[i]
		bitRate += int(t.BitRate)
		largest = max(largest, t.largest)
		packets += t.packets
		bytes += t.bytes
		duration = max(duration, t.milliseconds(t.total))
	}
	flags := uint16(1 | 2) // The user can save and play the file.
	if !w.Seekable() {
		flags |= 4 // A live broadcast.
	}

	w.WriteString(".RMF")
	w.Big32(18)
	w.Zeros(6)
	w.Big32(uint32(4 + count)) // The number of headers.

	w.WriteString("PROP")
	w.Big32(50)
	w.Big16(0)
	w.Big32(uint32(bitRate)) // The highest value and the mean value.
	w.Big32(uint32(bitRate))
	w.Big32(uint32(largest))
	w.Big32(uint32(bytes / max(packets, 1)))
	w.Big32(uint32(packets))
	w.Big32(uint32(duration))
	w.Zeros(8) // The time to fill the buffer, and the position of the index.
	dataField := w.Tell()
	w.Big32(0)
	w.Big16(uint16(count))
	w.Big16(flags)
	m.writeMetadata()
	for i := range m.tracks {
		if err := m.writeTrack(i); err != nil {
			return err
		}
	}

	m.data = w.Tell()
	w.SeekTo(dataField)
	w.Big32(uint32(m.data))
	w.SeekTo(m.data)
	w.WriteString(tagData)
	w.Big32(uint32(size + 18))
	w.Big16(0)
	w.Big32(uint32(packets))
	w.Big32(0) // The position of the next data.
	return nil
}

// writeMetadata writes the tags of the file.
func (m *muxer) writeMetadata() {
	w := m.out.Writer
	var values [len(metadataNames)]string
	size := 10
	for i, name := range metadataNames {
		values[i], _ = m.out.Metadata.Get(name)
		size += 2 + len(values[i])
	}
	w.WriteString("CONT")
	w.Big32(uint32(size))
	w.Big16(0)
	for _, value := range values {
		w.Big16(uint16(len(value)))
		w.WriteString(value)
	}
}

// writeTrack writes the description of a stream.
//
// Parameters:
//   - number: the number of the stream.
func (m *muxer) writeTrack(number int) error {
	w, t := m.out.Writer, &m.tracks[number]
	name, kind, codecSize := "The Video Stream", "video/x-pn-realvideo", 34
	if t.Type == avcodec.Audio {
		name, kind, codecSize = "The Audio Stream", "audio/x-pn-realaudio", 73
	}
	duration := 3600 * 1000 // The usual value if the duration is not known.
	if w.Seekable() && t.total != 0 {
		duration = t.milliseconds(t.total)
	}
	w.WriteString("MDPR")
	w.Big32(uint32(46 + len(name) + len(kind) + codecSize))
	w.Big16(0)
	w.Big16(uint16(number))
	w.Big32(uint32(t.BitRate)) // The highest value and the mean value.
	w.Big32(uint32(t.BitRate))
	w.Big32(uint32(t.largest))
	w.Big32(uint32(t.bytes / max(t.packets, 1)))
	w.Zeros(8) // The time of the start, and the time to fill the buffer.
	w.Big32(uint32(duration))
	for _, text := range []string{name, kind} {
		w.Byte(byte(len(text)))
		w.WriteString(text)
	}
	w.Big32(uint32(codecSize))
	if t.Type == avcodec.Audio {
		return m.writeAudioCodec(t)
	}
	return m.writeVideoCodec(t)
}

// writeAudioCodec writes the header of the codec of an audio stream.
//
// Parameters:
//   - t: the stream.
func (m *muxer) writeAudioCodec(t *track) error {
	if t.Tag == 0 {
		return errors.New("invalid codec tag")
	}
	w := m.out.Writer
	frame := 0
	if t.SampleRate > 0 {
		frame = int(t.BitRate * int64(t.rate.Den) / int64(8*t.SampleRate))
	}
	if frame == 557 {
		frame-- // The size of an AC-3 frame with 128 kbit/s is even.
	}
	bytes := uint32(t.BitRate / 8 * 60) // In a minute.
	w.WriteString(tagAudio)
	w.Big32(0x00040000) // The version.
	w.WriteString(".ra4")
	w.Big32(0x01B53530)
	w.Big16(4)
	w.Big32(0x39)
	w.Big16(rateFamily(t.SampleRate))
	w.Big32(uint32(frame))
	w.Big32(0x51540)
	w.Big32(bytes)
	w.Big32(bytes)
	w.Big16(1)
	w.Big16(uint16(frame))
	w.Big32(0)
	w.Big16(uint16(t.SampleRate))
	w.Big32(0x10)
	w.Big16(uint16(t.Layout.Channels))
	w.Byte(4)
	w.WriteString(orderNone)
	w.Byte(4)
	w.Uint32(t.Tag)
	w.Zeros(7) // Empty metadata.
	return nil
}

// rateFamily returns the number of the family of a sample rate, as AC-3 uses it.
//
// Parameters:
//   - rate: the sample rate.
func rateFamily(rate int) uint16 {
	switch rate {
	case 48000, 24000, 12000:
		return 1
	case 32000, 16000, 8000:
		return 3
	}
	return 2
}

// writeVideoCodec writes the header of the codec of a video stream.
//
// Parameters:
//   - t: the stream.
func (m *muxer) writeVideoCodec(t *track) error {
	w, code, version := m.out.Writer, "RV20", uint32(0x20103001)
	if t.ID == avcodec.RV10 {
		code, version = "RV10", 0x10000000
	}
	rate := t.rate.Num / max(t.rate.Den, 1)
	if rate > math.MaxUint16 {
		return fmt.Errorf("frame rate %d is too high", rate)
	}
	w.Big32(34)
	w.WriteString("VIDO")
	w.WriteString(code)
	w.Big16(uint16(t.Width))
	w.Big16(uint16(t.Height))
	w.Big16(uint16(rate))
	w.Big32(0)
	w.Big16(uint16(rate))
	w.Big32(0)
	w.Big16(8)
	w.Big32(version)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	w, t := m.out.Writer, &m.tracks[p.Stream]
	if last := &m.tracks[len(m.tracks)-1]; last.Type == t.Type {
		t = last // As in FFmpeg, all packets go to the last stream if the two streams have the same type.
	}
	if t.Type == avcodec.Audio {
		m.writePacketHeader(t, len(p.Data), p.Key)
		if t.ID == avcodec.AC3 {
			// The bytes of each word have the opposite order.
			data := append([]byte(nil), p.Data...)
			swapBytes(data[:len(data)&^1])
			w.Write(data)
		} else {
			w.Write(p.Data)
		}
		return nil
	}

	size := len(p.Data)
	if size > mostVideoData {
		return fmt.Errorf("muxing packets larger than 64 kB (%d) is not supported", size)
	}
	number := byte(t.packets)
	header := 7
	if size >= largeFrame {
		header += 4
	}
	m.writePacketHeader(t, size+header, p.Key)
	w.Byte(videoLastSlice<<6 | 1)
	if p.Key {
		w.Byte(0x81) // The first slice of a key frame.
	} else {
		w.Byte(0x01)
	}
	// The size of the frame, and the number of bytes to its end.
	for range 2 {
		if size >= largeFrame {
			w.Big32(uint32(size))
		} else {
			w.Big16(uint16(largeFrame | size))
		}
	}
	w.Byte(number)
	w.Write(p.Data)
	return nil
}

// writePacketHeader writes the header of a packet and counts the packet.
//
// Parameters:
//   - t: the stream.
//   - size: the number of bytes after the header.
//   - key: the packet is a key frame.
func (m *muxer) writePacketHeader(t *track, size int, key bool) {
	w := m.out.Writer
	w.Big16(0)
	w.Big16(uint16(size + packetHeaderSize))
	w.Big16(uint16(t.Index))
	w.Big32(uint32(t.milliseconds(t.packets)))
	w.Byte(0)
	if key {
		w.Byte(flagKey)
	} else {
		w.Byte(0)
	}
	t.packets++
	t.bytes += size
	t.largest = max(t.largest, size)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	end := w.Tell()
	w.Zeros(8)
	if !w.Seekable() {
		return nil
	}
	for i := range m.tracks {
		m.tracks[i].total = m.tracks[i].packets
	}
	size := int(end - m.data)
	w.SeekTo(0)
	return m.writeHeader(size)
}
