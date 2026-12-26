// The demuxers for RealMedia files and IVR files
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

// Ported to Go from libavformat/rmdec.c and libavformat/rm.c in FFmpeg 9.1.

package rm

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	rawPacketSize    = 1000      // The size of a packet of a RealAudio file if its header does not give one. It is a multiple of 20.
	packetHeaderSize = 12        // The size of the header of a packet in a RealMedia file.
	flagKey          = 2         // The flag of a packet that starts a key frame or a group of audio packets.
	sequenceMask     = 0x7F      // The bits with the number of a slice in its frame.
	mostSize         = 1<<31 - 1 // The largest size that the format permits.
)

var errMissingData = fmt.Errorf("the packet is too short: %w", avutil.ErrInvalidData)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rm", LongName: "RealMedia"}, Probe: probe, Open: open,
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ivr", LongName: "IVR (Internet Video Recording)", Extensions: []string{"ivr"}},
		Probe:      probeIVR, Open: openIVR,
	})
}

// probe implements the function Probe of the descriptor of RealMedia files.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) >= 6 {
		switch string(start[:4]) {
		case ".RMF", ".RMP":
			if start[4] == 0 && start[5] == 0 {
				return avformat.ProbeScoreMax
			}
		case tagAudio:
			return avformat.ProbeScoreMax
		}
	}
	return 0
}

// packets separates the data of the streams into packets. RealMedia files and IVR files contain the same data.
type packets struct {
	in    *avformat.Input
	media []*media // The state of each stream in the input.

	current  int // The number of the video stream to which the remaining bytes belong.
	left     int // The number of bytes in the present part of the file that the demuxer did not read.
	sequence int // The number of the last video slice, or 1.

	waiting     int // The number of audio packets that are ready.
	audioStream int // The stream of these packets.
}

// media is the state of a stream.
type media struct {
	order         string // The method that changes the order of the audio data. Refer to the constants with this name.
	groupHeight   int    // The number of parts in a group of audio packets.
	partSize      int
	codedSize     int
	subSize       int
	group         []byte // The audio data in the correct order.
	parts         int    // The number of parts in the group, or the number of sizes.
	sizes         [16]int
	audioTime     int64
	picture       int // The number of the present frame, or -1.
	slices        int // The number of slices that the frame can have.
	offsets       []uint32
	frame         []byte // The data of the slices.
	frameSize     int
	framePosition int64
}

// addStream adds a stream to the input.
//
// Parameters:
//   - kind: the type of the stream.
func (d *packets) addStream(kind avcodec.MediaType) *avformat.Stream {
	d.media = append(d.media, &media{picture: -1})
	return d.in.AddStream(avcodec.Parameters{Type: kind}, avutil.Rational{Num: 1, Den: 90000})
}

// takeWaiting gives the next audio packet that is ready.
//
// Parameters:
//   - p: receives the packet.
func (d *packets) takeWaiting(p *avcodec.Packet) error {
	s, m := d.in.Streams[d.audioStream], d.media[d.audioStream]
	if m.order == orderVariable || m.order == orderVariableSync {
		if err := d.in.Reader.ReadPacket(p, m.sizes[m.parts-d.waiting]); err != nil {
			return err
		}
		p.Corrupt = false // As in FFmpeg, the flag for the key frame replaces the other flags.
	} else {
		size := s.BlockAlign
		start := size * (m.groupHeight*m.partSize/size - d.waiting)
		p.Allocate(size)
		copy(p.Data, m.group[start:])
		p.Position = -1
	}
	d.waiting--
	p.Stream, p.PTS, p.Key = s.Index, m.audioTime, m.audioTime != avutil.NoTimestamp
	m.audioTime = avutil.NoTimestamp
	return nil
}

// parse reads a part of the data of a stream.
//
// Parameters:
//   - p: receives the packet.
//   - s: the stream.
//   - size: the number of bytes.
//   - time: the time of the part, or avutil.NoTimestamp.
//   - key: the part starts a key frame or a group of audio packets.
//
// The result found is false if the demuxer needs more parts, or if audio packets are ready for [packets.takeWaiting].
func (d *packets) parse(p *avcodec.Packet, s *avformat.Stream, size int, time int64, key bool) (found bool, err error) {
	r, m := d.in.Reader, d.media[s.Index]
	switch {
	case s.Type == avcodec.Video:
		d.current = s.Code
		if found, err = d.readVideo(p, m, size, &time); !found || err != nil {
			return false, err
		}
	case s.Type == avcodec.Audio && m.grouped():
		return false, d.readGroup(s, m, time, key)
	case s.Type == avcodec.Audio && (m.order == orderVariable || m.order == orderVariableSync):
		if m.parts = int(r.Big16() >> 4 & 0xF); m.parts == 0 {
			return false, nil
		}
		for i := range m.parts {
			m.sizes[i] = int(r.Big16())
		}
		d.audioStream, d.waiting, m.audioTime = s.Index, m.parts, time
		return false, nil
	default:
		if err := r.ReadPacket(p, size); err != nil {
			return false, err
		}
		if s.ID == "ac3" {
			swapBytes(p.Data)
		}
	}
	p.Stream, p.PTS, p.Key = s.Index, time, key
	return true, nil
}

// swapBytes changes the order of the bytes in each word of 16 bits. If the number of bytes is odd, a zero replaces the last byte.
//
// Parameters:
//   - data: the bytes.
func swapBytes(data []byte) {
	for i := 0; i+1 < len(data); i += 2 {
		data[i], data[i+1] = data[i+1], data[i]
	}
	if len(data)&1 != 0 {
		data[len(data)-1] = 0
	}
}

// grouped tells if the file has a different order of the audio data than the codec.
func (m *media) grouped() bool {
	return m.order == orderGeneral || m.order == orderFrames || m.order == orderSipr
}

// readGroup reads a part of a group of audio packets, and puts its data in the correct order.
//
// Parameters:
//   - s: the stream.
//   - m: its state.
//   - time: the time of the part.
//   - start: the part starts a new group.
func (d *packets) readGroup(s *avformat.Stream, m *media, time int64, start bool) error {
	if start {
		m.parts = 0
	}
	height, y := m.groupHeight, m.parts
	if y == 0 {
		m.audioTime = time
	}
	if m.group == nil {
		m.group = make([]byte, height*m.partSize)
	}
	switch m.order {
	case orderFrames:
		for x := range height / 2 {
			d.fill(m.group[x*2*m.partSize+y*m.codedSize:][:m.codedSize])
		}
	case orderGeneral:
		// The parts with an even number are before the parts with an odd number.
		row := y/2 + y&1*((height+1)/2)
		for x := range m.partSize / m.subSize {
			d.fill(m.group[m.subSize*(height*x+row):][:m.subSize])
		}
	case orderSipr:
		d.fill(m.group[y*m.partSize:][:m.partSize])
	}
	if m.parts++; m.parts < height {
		return nil
	}
	if m.order == orderSipr {
		ReorderSipr(m.group, height*m.partSize)
	}
	m.parts = 0
	d.audioStream, d.waiting = s.Index, height*m.partSize/s.BlockAlign
	return nil
}

// fill reads bytes. Zeros replace the bytes after the end of the file.
//
// Parameters:
//   - data: receives the bytes.
func (d *packets) fill(data []byte) {
	if n := d.in.Reader.Read(data); n < len(data) {
		clear(data[n:])
		d.in.Warn("Failed to fully read block")
	}
}

// number reads a number of 2 bytes or 4 bytes.
//
// Parameters:
//   - size: the function subtracts the number of bytes from this value.
func (d *packets) number(size *int) int {
	r := d.in.Reader
	*size -= 2
	n := int(r.Big16() & 0x7FFF)
	if n >= 0x4000 {
		return n - 0x4000
	}
	*size -= 2
	return n<<16 | int(r.Big16())
}

// These are the types of the video data. They are in the two highest bits of the header.
const (
	videoSlice      = 0
	videoFrame      = 1
	videoLastSlice  = 2
	videoSmallFrame = 3 // One of several frames in the same part of the file.
)

// readVideo reads a frame or a slice.
//
// Parameters:
//   - p: receives the packet.
//   - m: the state of the stream.
//   - size: the number of bytes.
//   - time: the time. The function changes it if the frame has a different time.
//
// The result found is false if the packet is not complete.
func (d *packets) readVideo(p *avcodec.Packet, m *media, size int, time *int64) (found bool, err error) {
	r := d.in.Reader
	header := r.Byte()
	size--
	kind := int(header >> 6)
	var sequence, length, position, picture int
	if kind != videoSmallFrame {
		sequence = int(r.Byte())
		size--
	}
	if kind != videoFrame {
		length = d.number(&size)
		position = d.number(&size)
		picture = int(r.Byte())
		size--
	}
	if size < 0 {
		d.in.Warn("Insufficient data")
		return false, nil
	}
	d.left = size
	if kind == videoFrame || kind == videoSmallFrame {
		if kind == videoSmallFrame {
			size, *time = length, int64(position)
		}
		if d.left < size {
			d.in.Warn("Insufficient remaining len")
			return false, nil
		}
		d.left -= size
		// The decoders need a list of the slices before the data. This frame has one slice.
		p.SetBuffer(nil, append(make([]byte, 0, size+9), 0, 1, 0, 0, 0, 0, 0, 0, 0))
		if err := r.AppendPacket(p, size); err != nil && size > 0 || p.Corrupt {
			p.Release()
			return false, errMissingData
		}
		p.Position = -1
		return true, nil
	}

	d.sequence = sequence
	if sequence&sequenceMask == 1 || m.picture != picture {
		if left := r.Size() - r.Tell(); r.Size() >= 0 && int64(length) > max(left, 1) {
			return false, fmt.Errorf("impossibly sized packet: %w", avutil.ErrInvalidData)
		}
		m.slices = int(header&0x3F)<<1 + 1
		m.offsets, m.frame, m.frameSize, m.picture, m.framePosition = m.offsets[:0], nil, length, picture, r.Tell()
	}
	if kind == videoLastSlice {
		size = min(size, position)
	}
	if len(m.offsets) >= m.slices {
		d.in.Warn(fmt.Sprintf("cur slice %d, too large", len(m.offsets)+1))
		return false, nil
	}
	m.offsets = append(m.offsets, uint32(len(m.frame)))
	if len(m.frame)+size > m.frameSize {
		d.in.Warn("outside videobufsize")
		return false, nil
	}
	data := r.Next(size)
	if len(data) < size {
		return false, errMissingData
	}
	m.frame = append(m.frame, data...)
	d.left -= size
	if kind != videoLastSlice && len(m.frame) < m.frameSize {
		return false, nil
	}
	m.finishFrame(p)
	return true, nil
}

// finishFrame makes a packet from the slices. The packet starts with a list of the slices.
//
// Parameters:
//   - p: receives the packet.
func (m *media) finishFrame(p *avcodec.Packet) {
	p.Allocate(1 + 8*len(m.offsets) + len(m.frame))
	b := append(p.Data[:0], byte(len(m.offsets)-1))
	for _, offset := range m.offsets {
		b = little.AppendUint32(b, 1)
		b = little.AppendUint32(b, offset)
	}
	copy(p.Data[len(b):], m.frame)
	p.Position = m.framePosition
	m.slices, m.offsets, m.frame = 0, m.offsets[:0], nil
}

// demuxer reads RealMedia files and RealAudio files.
type demuxer struct {
	packets
	audioFile bool // The file is a RealAudio file. It contains only the data of one stream.
}

// part is a part of the file that belongs to a stream.
type part struct {
	stream   *avformat.Stream
	size     int
	time     int64
	key      bool
	position int64
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	d.sequence = 1
	for first := true; ; {
		var x part
		if d.waiting > 0 {
			if err := d.takeWaiting(p); err != nil {
				return err
			}
			x.stream = d.in.Streams[d.audioStream]
		} else {
			var err error
			if d.audioFile {
				x, err = d.audioPart(first)
				first = false
			} else {
				x, err = d.findPart()
			}
			if r.EOF() {
				return io.EOF
			}
			if err != nil {
				return err
			}
			found, err := d.parse(p, x.stream, x.size, x.time, x.key)
			if err != nil {
				return err
			}
			if x.key && d.sequence&sequenceMask == 1 && !d.audioFile {
				x.stream.AddEntry(avformat.IndexEntry{Position: x.position, Time: x.time, Key: true})
			}
			if !found {
				continue
			}
		}
		if discard := x.stream.Discard; discard >= avcodec.DiscardNonKey && !x.key || discard >= avcodec.DiscardAll {
			p.Release()
			p.PTS, p.DTS, p.Position = avutil.NoTimestamp, avutil.NoTimestamp, -1
			continue
		}
		return nil
	}
}

// audioPart returns the next part of a RealAudio file.
//
// Parameters:
//   - key: the part starts a group.
func (d *demuxer) audioPart(key bool) (part, error) {
	m, size := d.media[0], int64(rawPacketSize)
	if m.partSize != 0 {
		size = int64(m.codedSize) * int64(m.groupHeight) / 2
	}
	if size <= 0 || size > mostSize {
		return part{}, avutil.ErrInvalidData
	}
	return part{d.in.Streams[0], int(size), avutil.NoTimestamp, key, d.in.Reader.Tell()}, nil
}

// findPart finds the next part of a stream. It searches for a header that can be correct.
func (d *demuxer) findPart() (part, error) {
	r := d.in.Reader
	state := uint32(math.MaxUint32) // The last 4 bytes.
	for !r.EOF() {
		x := part{position: r.Tell() - 3, time: avutil.NoTimestamp}
		var number int
		if d.left > 0 {
			number, x.size = d.current, d.left
		} else {
			state = state<<8 + uint32(r.Byte())
			switch state {
			case tagNumber(tagIndex):
				size, err := d.indexSize()
				if err != nil {
					return x, err
				}
				if size >= 0 {
					r.Skip(size)
					d.left = 0
				}
				continue
			case tagNumber(tagData):
				d.in.Warn("DATA tag in middle of chunk, file may be broken.")
			}
			if state > math.MaxUint16 || state <= packetHeaderSize {
				continue
			}
			x.size, state = int(state)-packetHeaderSize, math.MaxUint32
			number = int(r.Big16())
			x.time = int64(r.Big32())
			number += max(int(r.Byte()>>1)-1, 0) << 16 // The number of the variant of a stream with several bit rates.
			x.key = r.Byte()&flagKey != 0
		}
		for _, s := range d.in.Streams {
			if s.Code == number {
				x.stream = s
				return x, nil
			}
		}
		r.Skip(int64(x.size)) // A stream that is not known.
		d.left = 0
	}
	return part{}, avutil.ErrInvalidData
}

// indexSize reads the header of an index between the packets. It returns the number of the bytes after the header, or -1 if the
// size is not correct.
func (d *demuxer) indexSize() (int64, error) {
	r := d.in.Reader
	size, version := int64(int32(r.Big32())), r.Big16()
	if version != 0 && version != 2 {
		return 0, avutil.ErrInvalidData
	}
	count := int64(int32(r.Big32()))
	expected := 20 + count*14
	if version == 2 {
		expected = 24 + count*18
	}
	if size == 20 && expected <= mostSize {
		size = expected // Some files do not include the entries in the size.
	} else if size != expected {
		d.in.Warn(fmt.Sprintf("Index size %d (%d pkts) is wrong, should be %d.", size, int32(count), expected))
	}
	return max(int64(int32(size))-14, -1), nil
}

// ReadTime implements [avformat.TimeReader]. It finds the next key frame of a stream.
//
// Parameters:
//   - s: the stream.
//   - position: the position at which the search starts.
func (d *demuxer) ReadTime(s *avformat.Stream, position, _ int64) (at, time int64) {
	r := d.in.Reader
	if d.audioFile || r.SeekTo(position) != nil {
		return position, avutil.NoTimestamp
	}
	d.left = 0
	for {
		x, err := d.findPart()
		if err != nil {
			return position, avutil.NoTimestamp
		}
		sequence := byte(1)
		if x.stream.Type == avcodec.Video {
			x.size--
			if header := r.Byte(); header&(videoFrame<<6) == 0 {
				sequence = r.Byte()
				x.size--
			}
		}
		if x.key && sequence&sequenceMask == 1 {
			x.stream.AddEntry(avformat.IndexEntry{Position: x.position, Time: x.time, Key: true})
			if x.stream == s {
				return x.position, x.time
			}
		}
		r.Skip(int64(x.size))
	}
}

// Seek implements [avformat.Seeker].
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: they tell which packet to use if no packet has this time.
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if err := d.in.SeekBinary(d, s, time, flags); err != nil {
		return err
	}
	d.waiting = 0
	return nil
}

// ivrDemuxer reads IVR files.
type ivrDemuxer struct {
	packets
	done bool // The demuxer found the mark at the end of the data.
}

// errPartialPacket is the error if the data ends in a frame.
var errPartialPacket = errors.New("the last packet is not complete")

// ReadPacket implements [avformat.Demuxer].
func (d *ivrDemuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	if r.EOF() || d.done {
		return io.EOF
	}
	position, atEnd := r.Tell(), io.EOF
	for {
		if d.waiting > 0 {
			return d.takeWaiting(p)
		}
		if d.left > 0 {
			r.Skip(int64(d.left))
			d.left = 0
		}
		if r.EOF() {
			return io.EOF
		}
		switch code := r.Byte(); code {
		case 2: // A packet.
			time, index := int64(r.Big32()), int(r.Big16())
			if index >= len(d.in.Streams) {
				return avutil.ErrInvalidData
			}
			r.Skip(4)
			size := r.Big32()
			r.Skip(4)
			if size < 1 || size > mostSize/4 {
				return fmt.Errorf("size %d is invalid: %w", size, avutil.ErrInvalidData)
			}
			found, err := d.parse(p, d.in.Streams[index], int(size), time, false)
			if err != nil {
				return err
			}
			if !found {
				atEnd = errPartialPacket
				continue
			}
			p.Position, p.PTS = position, time
			return nil
		case 7: // The end of the data.
			d.done = r.Big64() == 0
			if d.done {
				return io.EOF
			}
			return atEnd
		default:
			return fmt.Errorf("unsupported opcode %d at %X: %w", code, r.Tell()-1, avutil.ErrInvalidData)
		}
	}
}
