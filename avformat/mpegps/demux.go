// The demuxer for MPEG program streams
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

// Ported to Go from libavformat/mpeg.c in FFmpeg 9.1.

// Package mpegps reads and writes MPEG program streams. MPG and VOB files have this format.
package mpegps

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/mpegts"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mpeg", LongName: "MPEG-PS (MPEG-2 Program Stream)"},
		Probe:      probe, ShowCodes: true, Discontinuous: true, TimesAtEnd: true, AnalyzeLonger: 7_000_000, Open: open,
	})
}

// These are the last bytes of the start codes.
const (
	startPack     = 0xBA
	startSystem   = 0xBB
	startMap      = 0xBC
	startPrivate1 = 0xBD // The sound and the subtitles of DVDs. The first byte of the data tells which stream it is.
	startPadding  = 0xBE
	startPrivate2 = 0xBF // The navigation of DVDs.
	startAudio    = 0xC0 // 32 codes.
	startVideo    = 0xE0 // 16 codes.
	startExtended = 0xFD // The header has a different code. Discs use this for VC-1 video.
)

// startCodes is the sum of all start codes. The codec number of FFmpeg contains it if the code comes from the packet header.
const startCodes = 0x100

// isAudio tells if a start code is for audio.
//
// Parameters:
//   - code: the last byte of the start code.
func isAudio(code byte) bool { return code&0xE0 == startAudio }

// isVideo tells if a start code is for video.
//
// Parameters:
//   - code: the last byte of the start code.
func isVideo(code byte) bool { return code&0xF0 == startVideo }

// isPacket tells if data can be the header of a PES packet.
//
// Parameters:
//   - b: the data after the start code, with some more bytes after its end.
//   - size: the number of bytes without the additional bytes.
func isPacket(b []byte, size int) bool {
	mpeg2 := b[2]&0xC0 == 0x80 && b[3]&0xC0 != 0x40 && (b[3]&0xC0 == 0 || b[3]&0xC0>>2 == b[5]&0xF0)
	at := 2
	for at < size && b[at] == 0xFF {
		at++
	}
	if b[at]&0xC0 == 0x40 {
		at += 2
	}
	b = b[at:]
	var mpeg1 bool
	switch b[0] & 0xF0 {
	case 0x20:
		mpeg1 = b[0]&b[2]&b[4]&1 != 0
	case 0x30:
		mpeg1 = b[0]&b[2]&b[4]&b[5]&b[7]&b[9]&1 != 0
	default:
		mpeg1 = b[0] == 0x0F
	}
	return mpeg1 || mpeg2
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	size := len(start)
	data := append(start[:size:size], make([]byte, 32)...)
	var systems, packs, private, video, audio, invalid int
	code, endVideo := uint32(0xFFFFFFFF), 0
	for i := 0; i < size; i++ {
		code = code<<8 | uint32(data[i])
		if code>>8 != 1 {
			continue
		}
		b, kind := data[i+1:], byte(code)
		length := int(binary.BigEndian.Uint16(b))
		packet := endVideo <= i && isPacket(b, size-i-1)
		switch {
		case kind == startSystem:
			systems++
		case kind == startPack && (b[0]&0xC0 == 0x40 || b[0]&0xF0 == 0x20):
			packs++
		case isVideo(kind) && packet:
			endVideo = i + length
			video++
		// Go past the data of the other packets, because it can contain start codes by chance.
		case isAudio(kind) && packet:
			audio++
			i += length
		case kind == startPrivate1 && packet:
			private++
			i += length
		case kind == startExtended && packet:
			video++
		case isVideo(kind) || isAudio(kind) || kind == startPrivate1:
			invalid++
		}
	}

	const half = avformat.ProbeScoreExtension / 2
	// choose returns the score for a file that is certain or not.
	choose := func(certain bool, high, low int) int {
		if certain {
			return high
		}
		return low
	}
	streams := video + audio
	switch {
	case systems > invalid && systems*9 <= packs*10:
		more := choose(streams+packs > 1, 1, 0) // Then the score is higher than that of an MP3 file.
		return choose(audio > 12 || video > 3 || packs > 2, avformat.ProbeScoreExtension+2, half+more)
	case packs > invalid && (private+streams)*10 >= packs*9:
		return choose(packs > 2, avformat.ProbeScoreExtension+2, half)
	case (video > 0) != (audio > 0) && (audio > 4 || video > 1) && systems == 0 && packs == 0 && size > 2048 && streams > invalid:
		return choose(audio > 12 || video > 6+2*invalid, avformat.ProbeScoreExtension+1, half)
	}
	return choose(streams > invalid+1, half, 0)
}

// discKind tells which program made a stream. The packets with navigation data show it.
type discKind byte

const (
	discUnknown discKind = iota
	discSofdec           // A file of a game, with ADX sound.
	discOther
)

// demuxer reads program streams.
type demuxer struct {
	in        *avformat.Input
	r         *avformat.Reader
	types     [256]byte // The type of each stream from the program map, or zero.
	disc      discKind
	dvd       bool // The file has the navigation data of a DVD.
	camera    bool // The file is from a surveillance camera, with the start IMKH.
	directAC3 bool // The last packet has AC-3 sound without the header of DVDs.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, r: in.Reader}
	in.NoHeader = true
	d.readMark()
	return d, nil
}

// readMark reads the text at the start of the files of some programs.
func (d *demuxer) readMark() {
	switch start := d.r.Peek(6); {
	case bytes.HasPrefix(start, []byte("IMKH")):
		d.camera = true
		d.r.Next(6)
	case bytes.Equal(start, []byte("Sofdec")):
		d.disc = discSofdec
		d.r.Next(6)
	}
}

// findStart goes to the byte after the next start code. The error is [avformat.ErrAgain] if there is none in the next bytes.
func (d *demuxer) findStart() (byte, error) {
	const most = 100000
	state := uint32(0xFF)
	for range most {
		if d.r.EOF() {
			break
		}
		b := d.r.Byte()
		if state == 1 {
			return b, nil
		}
		state = (state<<8 | uint32(b)) & 0xFFFFFF
	}
	if d.r.EOF() {
		return 0, io.EOF
	}
	return 0, avformat.ErrAgain
}

// readMap reads a program map. It gives the types of the streams.
func (d *demuxer) readMap() {
	r := d.r
	size := int(r.Big16())
	r.Skip(2)
	description := int(r.Big16())
	r.Skip(int64(description) + 2)
	for left := size - description - 10; left >= 4 && !r.EOF(); {
		kind, code := r.Byte(), r.Byte()
		d.types[code] = kind
		length := int(r.Big16())
		r.Skip(int64(length))
		left -= 4 + length
	}
	r.Skip(4) // The checksum.
}

// isClock tells if data starts with a correct time of DVD navigation data.
//
// Parameters:
//   - b: the hours, the minutes and the seconds. Each digit has 4 bits.
func isClock(b []byte) bool {
	for i, most := range [3]int{23, 59, 59} {
		if tens, ones := int(b[i]>>4), int(b[i]&15); ones > 9 || 10*tens+ones > most {
			return false
		}
	}
	return true
}

// readNavigation examines a packet with navigation data. The result is true if the file is from a DVD. Then the program is
// again at the size of the packet, because the packet belongs to a stream.
func (d *demuxer) readNavigation() bool {
	size := int64(d.r.Big16())
	if d.disc != discUnknown && !d.dvd {
		d.r.Skip(size)
		return false
	}
	if d.disc != discSofdec {
		data, err := d.r.Bytes(size)
		if err != nil || int64(len(data)) < size {
			return false
		}
		d.disc = discOther
		if at := bytes.IndexByte(data[:max(len(data)-5, 0)], 'S'); at >= 0 && string(data[at+1:at+6]) == "ofdec" {
			d.disc = discSofdec
		} else if size == 980 && data[0] == 0 { // The information for the presentation.
			d.dvd = isClock(data[0x19:]) && binary.BigEndian.Uint32(data[0x11:]) >= binary.BigEndian.Uint32(data[0x0D:])
		} else if size == 1018 && data[0] == 1 { // The information for a search.
			d.dvd = isClock(data[0x1D:])
		}
		if !d.dvd || d.r.Skip(-size) != nil {
			return false
		}
	}
	return d.r.Skip(-2) == nil
}

// header is the contents of the header of a packet.
type header struct {
	code     int   // The number of the stream. FFmpeg shows it as the ID.
	size     int   // The number of bytes after the header.
	position int64 // The position of the start code.
	pts, dts int64
}

// PacketReader finds the packets of a program stream for a demuxer that uses such a stream for its data.
type PacketReader struct{ d demuxer }

// NewPacketReader makes a reader.
//
// Parameters:
//   - r: the program stream. The program can change its position.
//   - warn: gets the messages about problems.
func NewPacketReader(r *avformat.Reader, warn func(message string)) *PacketReader {
	p := &PacketReader{demuxer{in: &avformat.Input{Reader: r, Warn: warn}, r: r}}
	p.d.readMark()
	return p
}

// Header describes a packet.
type Header struct {
	Code int // The number of the stream.
	Size int // The number of bytes after the header.
}

// Next goes to the first byte after the header of the next packet.
func (p *PacketReader) Next() (Header, error) {
	h, err := p.d.readHeader()
	return Header{h.code, h.size}, err
}

// readTime reads a time. The result is [avutil.NoTimestamp] at the end of the input.
//
// Parameters:
//   - first: bytes of the time that the program read before.
func (d *demuxer) readTime(first ...byte) int64 {
	b := append(first, d.r.Next(5-len(first))...)
	if len(b) < 5 {
		return avutil.NoTimestamp
	}
	return mpegts.ReadTime(b)
}

// readHeader goes to the next packet and reads its header.
func (d *demuxer) readHeader() (header, error) {
	r := d.r
	for {
		start, err := d.findStart()
		if err != nil {
			return header{}, err
		}
		after := r.Tell()
		switch start {
		case startPadding:
			r.Skip(int64(r.Big16()))
			continue
		case startMap:
			d.readMap()
			continue
		case startPrivate2:
			if !d.readNavigation() {
				continue
			}
		case startPrivate1, startExtended:
		default:
			if !isAudio(start) && !isVideo(start) {
				continue
			}
		}

		h := header{code: startCodes | int(start), position: r.Tell() - 4, pts: avutil.NoTimestamp, dts: avutil.NoTimestamp}
		h.size = int(r.Big16())
		if start != startPrivate2 {
			found, correct := d.readProperties(&h)
			if !correct {
				r.SeekTo(after)
			}
			if !found {
				continue
			}
		}
		if h.code == startCodes|startPrivate1 {
			b := r.Peek(2)
			if d.directAC3 = len(b) == 2 && b[0] == 0x0B && b[1] == 0x77; d.directAC3 {
				h.code = 0x80
			} else {
				h.code = int(r.Byte())
				if h.code != 0x0B {
					h.size--
				}
			}
		}
		if h.size < 0 {
			r.SeekTo(after)
			continue
		}
		if h.dts != avutil.NoTimestamp && r.Seekable() {
			if s := d.stream(h.code); s != nil {
				d.in.ReduceIndex(s)
				s.AddEntry(avformat.IndexEntry{Position: h.position, Time: h.dts, Key: true})
			}
		}
		return h, nil
	}
}

// readProperties reads the part of the header after the size.
//
// Parameters:
//   - h: the header. The function sets the times and changes the size and the code.
//
// The first result is false if this is not a packet. The second result is false if the packet is damaged. Then the next packet
// can be in it.
func (d *demuxer) readProperties(h *header) (found, correct bool) {
	r := d.r
	c := byte(0xFF)
	for c == 0xFF { // Go past the additional bytes.
		if h.size < 1 {
			return false, false
		}
		c = r.Byte()
		h.size--
	}
	if c&0xC0 == 0x40 { // The size of the buffer.
		r.Byte()
		c = r.Byte()
		h.size -= 2
	}
	switch {
	case c&0xE0 == 0x20: // An MPEG-1 packet with times.
		h.pts = d.readTime(c)
		h.dts = h.pts
		h.size -= 4
		if c&0x10 != 0 {
			h.dts = d.readTime()
			h.size -= 5
		}
	case c&0xC0 == 0x80:
		return d.readMPEG2Properties(h)
	case c != 0x0F:
		return false, true
	}
	return true, true
}

// readMPEG2Properties reads the header of an MPEG-2 packet. Refer to [demuxer.readProperties].
//
// Parameters:
//   - h: the header.
func (d *demuxer) readMPEG2Properties(h *header) (found, correct bool) {
	r := d.r
	flags, left := r.Byte(), int(r.Byte())
	h.size -= 2
	if left > h.size {
		return false, false
	}
	h.size -= left
	if flags&0x80 != 0 {
		h.pts = d.readTime()
		h.dts = h.pts
		left -= 5
		if flags&0x40 != 0 {
			h.dts = d.readTime()
			left -= 5
		}
	}
	if flags&0x3F != 0 && left == 0 {
		flags &= 0xC0
		d.in.Warn("Further flags set but no bytes left")
	}
	if flags&1 != 0 { // The extension.
		extension := r.Byte()
		left--
		// Go past the private data, the sequence counter and the size of the buffer.
		skip := int(extension >> 4 & 0xB)
		skip += skip & 9
		if extension&0x40 != 0 || skip > left {
			d.in.Warn("the header of a packet has an invalid extension")
			extension, skip = 0, 0
		}
		r.Skip(int64(skip))
		left -= skip
		if extension&1 != 0 { // The second extension can have a code for the stream.
			size := r.Byte()
			left--
			if size&0x7F > 0 {
				if code := r.Byte(); code&0x80 == 0 {
					h.code = h.code&0xFF<<8 | int(code)
				}
				left--
			}
		}
	}
	if left < 0 {
		return false, false
	}
	r.Skip(int64(left))
	return true, true
}

// stream returns the stream with a code, or nil.
//
// Parameters:
//   - code: the code.
func (d *demuxer) stream(code int) *avformat.Stream {
	for _, s := range d.in.Streams {
		if s.Code == code {
			return s
		}
	}
	return nil
}
