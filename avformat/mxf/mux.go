// Muxer for MXF files
// Copyright (c) 2008 GUCAS, Zhentan Feng <spyfeng at gmail dot com>
// Copyright (c) 2008 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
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

// Ported to Go from libavformat/mxfenc.c in FFmpeg 9.1.

package mxf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	unitsInPart  = 250 // The number of edit units after which a new partition can start.
	gridSize     = 512 // The start of each part of the essence is a multiple of this size.
	keyAndLength = 20  // The number of bytes before the value of a part, if the length uses 4 bytes.
	soundRate    = 48000
	bodyID       = 1 // The number of the essence container.
	indexID      = 2 // The number of the index.
)

func init() {
	add := func(d avformat.MuxerDescriptor, options ...string) {
		d.Options = append(options, "signal_standard", "store_user_comments")
		d.AudioCodec, d.NoTimestamps, d.New = avcodec.PCMS16LE, true, newMuxer
		avformat.RegisterMuxer(&d)
	}
	add(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mxf", LongName: "MXF (Material eXchange Format)", Extensions: []string{"mxf"}},
		VideoCodec: avcodec.MPEG2Video, SubtitleCodec: captions,
	})
	add(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mxf_d10", LongName: "MXF (Material eXchange Format) D-10 Mapping"}, VideoCodec: avcodec.MPEG2Video,
	}, "d10_channelcount")
	add(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mxf_opatom", LongName: "MXF (Material eXchange Format) Operational Pattern Atom", Extensions: []string{"mxf"}},
		VideoCodec: "dnxhd", SubtitleCodec: captions,
	}, "mxf_audio_edit_rate")
}

// outputTrack contains the properties of a stream in the file.
type outputTrack struct {
	*avformat.Stream
	essence          *essence
	container, codec ul
	element          ul     // The key of each packet in the file.
	order            uint32 // The position of the packets in an edit unit.
	packets          int64
	size             int // The number of bytes of a packet, if all packets have the same size.
	offset           int // The position of the packets in each edit unit, if all units have the same size.

	// These properties are for video.
	picture    ul              // The key of the descriptor.
	aspect     avutil.Rational // The width of the picture divided by its height.
	interlaced bool
	first      byte   // The field that is first on the display: 1 for the top one, and 2 for the bottom one. Zero if it is not known.
	signal     byte   // The number of the standard for the video signal, or zero.
	details    subset // The type of the set with more information, or zero.
	mpeg       mpegState
	version    [2]int // The version of FFV1.
	grid       []byte // The size of the picture and of its parts in a JPEG 2000 header.
	components []byte // The sizes of the components in a JPEG 2000 header.
}

// mpegState contains the properties of an MPEG-2 video stream that the program finds in the packets.
type mpegState struct {
	reorders  bool // The stream has pictures that are not in the order of the display.
	closed    bool // The present group of pictures is closed.
	allClosed int8 // It is 1 if all groups are closed, and -1 if there is no MPEG-2 group yet.
	lowDelay  byte
	mostGOP   int // The largest number of pictures in a group.
	mostB     int // The largest number of B pictures in sequence.
}

// isPCM tells if the sample rate is also the rate of the edit units in the descriptor.
func (t *outputTrack) isPCM() bool { return t.ID == avcodec.PCMS16LE || t.ID == "pcm_s24le" }

// isData tells if the track contains data that is not video or audio.
func (t *outputTrack) isData() bool { return t.Type == avcodec.Data || t.ID == captions }

// indexUnit describes an edit unit in the index: a picture, with the audio for the same time.
type indexUnit struct {
	offset int64  // The position in the essence container.
	sound  int64  // The position of the audio after the start of the unit.
	order  uint16 // The position of the picture in the display order of its group.
	flags  byte
}

// These are the flags of an [indexUnit].
const (
	unitRandomAccess = 0x80
	unitHasHeader    = 0x40
	unitForward      = 0x20 // The picture uses earlier pictures.
	unitBackward     = 0x10 // The picture uses later pictures.
	unitBoth         = unitForward | unitBackward
	unitPredicted    = 0x33 // A picture without these flags does not use other pictures.
)

// muxer writes MXF files. At the end, it writes the header again, because the header contains the duration.
type muxer struct {
	*avformat.Writer
	out       *avformat.Output
	d10, atom bool // The type of the format.
	tracks    []*outputTrack

	base         avutil.Rational // The duration of an edit unit in seconds.
	time         *avutil.Timecode
	date         uint64 // Refer to unpackDate.
	packageRate  byte
	essenceCount int // The number of the types of essence.

	soundRate avutil.Rational // The number of timecodes in one second, if the file has only audio.
	strict    avutil.Compliance
	signal    int // The option for the video signal, or -1.
	channels  int // The option for the number of channels in the header, or -1.
	comments  bool

	fileNumber    [3]byte // These two numbers identify the file.
	fileID        [15]byte
	hasHeader     bool
	constant      bool // All edit units have the same size.
	unitSize      int  // The size of an edit unit, or zero if it is not constant.
	units         []indexUnit
	unitCount     int   // The number of edit units since the last part of the index.
	indexed       int   // The number of edit units before the last part of the index.
	lastKey       int   // The position of the last picture that does not use other pictures.
	bodySize      int64 // The number of bytes in the essence container.
	bodies        []int64
	footer        int64
	duration      int64
	trackCount    int // The number of tracks in the packages before the present one.
	taggedCount   int
	shownWarnings bool
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{Writer: out.Writer, out: out, d10: out.Format.Name == "mxf_d10", atom: out.Format.Name == "mxf_opatom", duration: -1}
	m.signal = options.NamedInt("signal_standard", -1, -1, 7, map[string]int{
		"bt601": 1, "bt1358": 2, "smpte347m": 3, "smpte274m": 4, "smpte296m": 5, "smpte349m": 6, "smpte428": 7,
	})
	m.comments = options.Bool("store_user_comments", !m.d10)
	m.channels = -1
	if m.d10 {
		m.channels = options.Int("d10_channelcount", -1, -1, 8)
	}
	if m.soundRate = (avutil.Rational{Num: 25, Den: 1}); m.atom {
		m.soundRate = avutil.Option(options, "mxf_audio_edit_rate", m.soundRate, avutil.ParseRational)
	}
	m.strict = options.Compliance()
	out.WaitForAll()
	return m, nil
}

// WriteHeader implements [avformat.Muxer]. It does not write the header of the file, because the header needs the properties of
// the first packet.
func (m *muxer) WriteHeader() error {
	if m.atom && len(m.out.Streams) != 1 {
		return errors.New("a file of the type mxf_opatom must have one stream")
	}
	m.comments = m.comments && len(m.userComments()) > 0
	m.time = new(avutil.Timecode)
	present := map[*essence]byte{}
	for i, s := range m.out.Streams {
		if (i == 0) != (s.Type == avcodec.Video) && !m.atom {
			return errors.New("an MXF file must have one video stream, which is the first stream")
		}
		t := &outputTrack{Stream: s}
		var err error
		switch {
		case s.Type == avcodec.Video:
			err = m.addVideo(t)
		case s.Type == avcodec.Audio:
			err = m.addAudio(t)
		case t.isData():
			err = m.addData(t)
		}
		if err != nil {
			return fmt.Errorf("stream %d: %w", i, err)
		}
		if t.essence == nil {
			if t.essence = essences[s.ID]; t.essence == nil {
				return fmt.Errorf("stream %d: the codec %s is not possible in MXF files", i, s.ID)
			}
		}
		if t.codec == (ul{}) {
			t.codec = t.essence.codec
		}
		if t.container == (ul{}) {
			t.container = t.essence.container
		}
		t.element = t.essence.element.with(15, present[t.essence])
		if m.atom && s.ID == "dnxhd" {
			t.element[14] = 0x06 // All packets are in one part of the file. This is the older value, which Avid programs accept.
		}
		present[t.essence]++
		m.tracks = append(m.tracks, t)
	}
	if m.essenceCount = len(present); m.d10 || m.atom {
		m.essenceCount = 1
	}
	for _, t := range m.tracks {
		t.element[13] = present[t.essence]
		if t.order = binary.BigEndian.Uint32(t.element[12:]); t.essence == essenceDV {
			t.order = 0x15<<24 | t.order&0xFFFFFF // The same as other video, so that it is before the audio.
		}
	}
	if !m.out.BitExact {
		seed := rand.Uint32()
		id := uint64(seed) + 0x5294713400000000
		copy(m.fileID[:], binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, id), id>>8))
		copy(m.fileNumber[:], binary.BigEndian.AppendUint32(nil, seed)[1:])
	}
	if date, found := m.out.CreationTime(); found {
		date = date.UTC()
		year, month, day := date.Date()
		m.date = uint64(year)<<48 | uint64(month)<<40 | uint64(day)<<32 | uint64(date.Hour())<<24 | uint64(date.Minute())<<16 |
			uint64(date.Second())<<8 | uint64(date.Nanosecond()/4_000_000)
	}
	return nil
}

// addVideo sets the properties of a video track.
//
// Parameters:
//   - t: the track.
func (m *muxer) addVideo(t *outputTrack) error {
	if t.PixelFormat == avutil.PixelNone {
		return errors.New("the pixel format is not known")
	}
	rate := t.AverageRate
	if rate.Num <= 0 || rate.Den <= 0 {
		rate = t.BaseRate
	}
	if rate.Num <= 0 || rate.Den <= 0 {
		return errors.New("the frame rate is not known")
	}
	if t.SampleAspect.Num != 0 && t.SampleAspect.Den != 0 {
		t.aspect = t.SampleAspect.Mul(avutil.Rational{Num: t.Width, Den: t.Height})
	}
	if err := m.startTimecode(t, rate); err != nil {
		return err
	}
	m.base = rate.Inverse()
	t.SetTimeBase(64, int64(m.base.Num), int64(m.base.Den))
	t.picture = keyPictureDescriptor
	if t.ID == avcodec.MPEG2Video {
		t.mpeg.allClosed = -1
	}
	m.constant = m.d10 || t.ID == "dnxhd" || t.ID == "dvvideo"
	if m.d10 {
		if err := m.addD10Video(t); err != nil {
			return err
		}
	}
	if m.signal >= 0 {
		t.signal = byte(m.signal)
	}
	return nil
}

// addD10Video sets the properties of the video track in a D-10 file. This format has six types.
//
// Parameters:
//   - t: the track.
func (m *muxer) addD10Video(t *outputTrack) error {
	if t.ID != avcodec.MPEG2Video {
		return errors.New("a D-10 file must have MPEG-2 video")
	}
	const slowNTSC = 49999840
	kind, ntsc := byte(0), m.base.Den != 25
	switch rate := t.BitRate; {
	case rate == 50_000_000, rate == slowNTSC && ntsc:
		kind = 1
	case rate == 40_000_000:
		kind = 3
	case rate == 30_000_000:
		kind = 5
	default:
		return errors.New("the bit rate of a D-10 file must be 30, 40 or 50 Mbit/s")
	}
	if ntsc {
		kind++
	}
	t.essence, t.codec, t.container = essenceD10Video, d10Codec.with(15, kind), d10Container.with(14, kind)
	t.signal = 1
	t.size = int(t.BitRate * int64(m.base.Num) / int64(8*m.base.Den))
	return nil
}

// addAudio sets the properties of an audio track.
//
// Parameters:
//   - t: the track.
func (m *muxer) addAudio(t *outputTrack) error {
	if t.SampleRate != soundRate {
		return fmt.Errorf("the sample rate must be %d", soundRate)
	}
	t.SetTimeBase(64, 1, soundRate)
	// samples returns the number of samples for each picture.
	samples := func() int {
		return int(avutil.Rescale(soundRate, int64(m.base.Num), int64(m.base.Den), avutil.RoundUp))
	}
	sampleSize := t.ID.BitsPerSample() / 8 * t.Layout.Channels
	switch {
	case (m.d10 || m.atom) && !t.isPCM():
		return errors.New("the audio codec must be pcm_s16le or pcm_s24le")
	case m.d10:
		if t.Index != 1 {
			return errors.New("a D-10 file can have only one audio stream")
		}
		if t.Layout.Channels > d10Channels {
			return fmt.Errorf("a D-10 file can have a maximum of %d channels", d10Channels)
		}
		t.essence, t.container = essenceD10Audio, m.tracks[0].container
		t.size = 4 + d10Channels*samples()*4
	case m.atom:
		if t.Layout.Channels != 1 {
			return errors.New("an audio file of the type mxf_opatom must have one channel")
		}
		m.base = t.TimeBase
		if err := m.startTimecode(t, m.soundRate); err != nil {
			return err
		}
		m.unitSize, t.essence = sampleSize, essenceWave
	default:
		t.size = samples() * sampleSize
	}
	return m.out.AddFilter(t.Stream, "pcm_rechunk", map[string]string{"r": m.time.Rate.String()})
}

// addData sets the properties of a track with data that belongs to the pictures, such as captions.
//
// Parameters:
//   - t: the track.
func (m *muxer) addData(t *outputTrack) error {
	if kind, _ := t.Metadata.Get("data_type"); kind != "vbi_vanc_smpte_436M" && t.ID != ancillaryData && t.ID != captions {
		return errors.New("this type of data is not possible in MXF files")
	}
	if t.Index != len(m.out.Streams)-1 {
		return errors.New("the data must be the last stream")
	}
	if t.essence = essenceData; t.ID != captions {
		return nil
	}
	options := map[string]string{}
	if m.base.Num != 0 && m.base.Den != 0 {
		options["cdp_frame_rate"] = m.base.Inverse().String()
	}
	return m.out.AddFilter(t.Stream, "eia608_to_smpte436m", options)
}

// startTimecode finds the timecode of the first picture.
//
// Parameters:
//   - t: the track that can have the timecode in its metadata.
//   - rate: the number of pictures in one second.
func (m *muxer) startTimecode(t *outputTrack, rate avutil.Rational) (err error) {
	reduced, _ := avutil.Reduce(int64(rate.Num), int64(rate.Den), math.MaxInt32)
	if m.packageRate = packageRates[reduced]; m.packageRate == 0 {
		if m.strict > avutil.ComplianceUnofficial {
			return fmt.Errorf("the standard does not permit the frame rate %v. Use the option \"strict\" with the value \"unofficial\" to permit it", rate)
		}
		m.out.Warn(fmt.Sprintf("Unofficial frame rate %v.", rate))
	}
	text, found := m.out.Metadata.Get("timecode")
	if !found {
		text, found = t.Metadata.Get("timecode")
	}
	if found {
		m.time, err = avutil.ParseTimecode(rate, text)
	} else {
		m.time, err = avutil.NewTimecode(rate, false)
	}
	return err
}

// PreparePacket implements [avformat.Interleaver]. The time of a packet is the number of its edit unit.
func (m *muxer) PreparePacket(p *avcodec.Packet) {
	t := m.tracks[p.Stream]
	p.PTS, p.DTS = t.packets, t.packets
	t.packets++
}

// Before implements [avformat.Interleaver].
func (m *muxer) Before(a, b *avcodec.Packet) bool {
	return a.DTS < b.DTS || a.DTS == b.DTS && m.tracks[a.Stream].order < m.tracks[b.Stream].order
}

// StartsUnit implements [avformat.UnitMuxer].
func (m *muxer) StartsUnit(p *avcodec.Packet) bool { return p.Stream == 0 }

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	if s.ID != avcodec.H264 || m.d10 || len(p.Data) < 5 || nal.HasStartCode(p.Data) {
		return true, nil
	}
	return true, m.out.AddFilter(s, "h264_mp4toannexb", nil)
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	t := m.tracks[p.Stream]
	if !m.hasHeader && p.Stream != 0 {
		return fmt.Errorf("the first packet is not video: %w", avutil.ErrInvalidData)
	}
	var unit indexUnit
	if t.essence.examine != nil {
		if err := t.essence.examine(m, t, p, &unit); err != nil {
			return fmt.Errorf("the header of a %s packet is not correct: %w", t.ID, err)
		}
	}
	if m.constant {
		if t.Type == avcodec.Video && len(p.Data) != t.size {
			return fmt.Errorf("the video packets must have the same size, but there is one with %d bytes and one with %d bytes", t.size, len(p.Data))
		}
		if !m.hasHeader {
			m.findUnitSize()
		}
	}
	if m.atom {
		return m.writeAtomPacket(p, unit)
	}
	if err := m.startUnit(t, unit); err != nil {
		return err
	}
	m.align()
	m.Write(t.element[:])
	if m.d10 && t.Type == avcodec.Audio {
		m.writeD10Audio(t, p.Data)
		return m.Err()
	}
	m.Write(appendLongLength(nil, len(p.Data)))
	m.Write(p.Data)
	size := keyAndLength + int64(len(p.Data))
	m.bodySize += size + int64(fillSize(size))
	return m.Err()
}

// findUnitSize calculates the size of the edit units from the sizes of the packets.
func (m *muxer) findUnitSize() {
	if m.atom {
		m.unitSize = m.tracks[0].size
		return
	}
	m.unitSize = gridSize // The system item.
	for _, t := range m.tracks {
		t.offset = m.unitSize
		m.unitSize += keyAndLength + t.size
		m.unitSize += fillSize(int64(m.unitSize))
	}
}

// startUnit writes the parts of the file before a packet: the header, a new partition, and the system item.
//
// Parameters:
//   - t: the track of the packet.
//   - unit: the entry for the index.
func (m *muxer) startUnit(t *outputTrack, unit indexUnit) error {
	if !m.hasHeader {
		if err := m.writeHeaderPartition(&keyOpenHeader); err != nil {
			return err
		}
		m.hasHeader = true
	}
	switch {
	case t.Index == 0:
		if m.unitSize == 0 && (m.unitCount == 0 || m.unitCount > unitsInPart) && unit.flags&unitPredicted == 0 {
			m.align()
			m.writePartition(&keyBody, bodyID, indexID, false)
			m.align()
			if err := m.writeIndex(); err != nil {
				return err
			}
		}
		m.align()
		m.writeSystemItem()
		if m.unitSize == 0 {
			unit.offset = m.bodySize
			m.units = append(m.units, unit)
			m.bodySize += gridSize
		}
		m.unitCount++
	case m.unitSize == 0 && t.Index == 1:
		last := &m.units[len(m.units)-1]
		last.sound = m.bodySize - last.offset
	}
	return nil
}

// writeHeaderPartition writes the first partition. If the edit units have the same size, it also contains the index and the essence.
//
// Parameters:
//   - key: the key.
func (m *muxer) writeHeaderPartition(key *ul) error {
	if m.unitSize == 0 || m.atom {
		m.writePartition(key, 0, 0, true)
		return nil
	}
	m.writePartition(key, bodyID, indexID, true)
	m.align()
	return m.writeIndex()
}

// writeAtomPacket writes a packet to a file of the type OPAtom. One part of the file contains the data of all packets.
//
// Parameters:
//   - p: the packet.
//   - unit: the entry for the index.
func (m *muxer) writeAtomPacket(p *avcodec.Packet, unit indexUnit) error {
	if !m.hasHeader {
		if err := m.writeHeaderPartition(&keyOpenHeader); err != nil {
			return err
		}
		m.align()
		m.writeAtomBody()
		m.hasHeader = true
	}
	if m.unitSize == 0 {
		unit.offset = m.bodySize
		m.units = append(m.units, unit)
	}
	m.unitCount++
	m.Write(p.Data)
	m.bodySize += int64(len(p.Data))
	return m.Err()
}

// writeAtomBody writes the partition for the essence of an OPAtom file, and the header of the essence. The program writes them
// again when it knows the size of the essence.
func (m *muxer) writeAtomBody() {
	m.writePartition(&keyBody, bodyID, 0, false)
	m.align()
	m.Write(m.tracks[0].element[:])
	m.Byte(0x88) // The length has 8 bytes.
	m.Big64(uint64(m.bodySize))
}

const (
	d10Channels = 8
	d10Samples  = 1920 // The number of samples in each edit unit for 25 pictures in one second.
)

// writeD10Audio writes samples as in AES3 audio. Each sample has 32 bits, and there are always 8 channels.
//
// Parameters:
//   - t: the track.
//   - data: the samples.
func (m *muxer) writeD10Audio(t *outputTrack, data []byte) {
	channels, sampleBytes := t.Layout.Channels, t.ID.BitsPerSample()/8
	count := len(data) / max(t.BlockAlign, 1)
	block := appendLongLength(make([]byte, 0, 8+count*d10Channels*4), 4+count*d10Channels*4)
	// For other rates, the number of samples changes in a sequence of five units.
	position := byte(0)
	if count != d10Samples {
		position = byte((m.unitCount-1)%5 + 1)
	}
	block = binary.LittleEndian.AppendUint16(append(block, position), uint16(count))
	block = append(block, byte(1<<channels-1))
	for ; len(data) >= channels*sampleBytes; data = data[channels*sampleBytes:] {
		for i := range uint32(d10Channels) {
			sample := i
			if at := int(i) * sampleBytes; int(i) < channels {
				// The highest bit of a sample is the bit 27.
				for n, b := range data[at : at+sampleBytes] {
					sample |= uint32(b) << (28 - 8*sampleBytes + 8*n)
				}
			}
			block = binary.LittleEndian.AppendUint32(block, sample)
		}
	}
	m.Write(block)
}

// writeSystemItem writes the first part of an edit unit. It contains the timecode.
func (m *muxer) writeSystemItem() {
	const contentSize, packageSize = 57, 35
	contents := byte(0x58) // The names of the parts, the time and a picture.
	for _, t := range m.tracks {
		switch {
		case t.Type == avcodec.Audio:
			contents |= 0x04
		case t.isData():
			contents |= 0x02
		}
	}
	container := severalEssences
	if m.essenceCount == 1 {
		container = m.tracks[0].container
	}
	frame := m.indexed + m.unitCount
	hours, minutes, seconds, number := m.time.Digits(frame)

	b := appendLongLength(append(make([]byte, 0, gridSize), keySystemPack[:]...), contentSize)
	b = append(b, contents, m.packageRate, 0, 0, 0)
	b = binary.BigEndian.AppendUint16(b, uint16(frame))
	b = append(append(b, container[:]...), make([]byte, 17)...) // A creation date that is not known.
	b = append(b, 0x81)                                         // A timecode of SMPTE ST 12-1.
	b = binary.BigEndian.AppendUint32(b, uint32(avutil.NewBinaryTimecode(m.time.Rate, m.time.Drop, hours, minutes, seconds, number)))
	b = append(b, make([]byte, 12)...) // Data of the user, and more bytes that are not used.

	b = appendLongLength(append(b, keySystemPackage[:]...), packageSize)
	b = append(b, 0x83, 0, 32) // The identifier of a package.
	m.Write(append(b, m.packageID(filePackage)...))
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if !m.hasHeader {
		return errors.New("an MXF file must have a packet")
	}
	m.duration = int64(m.indexed + m.unitCount)
	m.align()
	m.footer = m.Tell()
	if m.unitSize != 0 && !m.atom {
		m.writePartition(&keyFooter, 0, 0, false)
	} else {
		m.writePartition(&keyFooter, 0, indexID, false)
		m.align()
		if err := m.writeIndex(); err != nil {
			return err
		}
	}
	m.align()
	m.writeRandomIndex()
	if !m.Seekable() {
		return m.Err()
	}

	// Write the header again, and give the position of the footer to each partition.
	end := m.Tell()
	if m.atom {
		m.SeekTo(m.bodies[0])
		m.writeAtomBody()
	}
	m.SeekTo(0)
	if err := m.writeHeaderPartition(&keyClosedHeader); err != nil {
		return err
	}
	for _, position := range m.bodies {
		const footerField = 44
		m.SeekTo(position + footerField)
		m.Big64(uint64(m.footer))
	}
	m.SeekTo(end)
	return m.Err()
}

// writeRandomIndex writes the positions of all partitions at the end of the file.
func (m *muxer) writeRandomIndex() {
	first := uint32(0)
	if m.unitSize != 0 && !m.atom {
		first = bodyID
	}
	var list []byte
	add := func(sid uint32, position int64) {
		list = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint32(list, sid), uint64(position))
	}
	add(first, 0)
	for _, position := range m.bodies {
		add(bodyID, position)
	}
	add(0, m.footer)
	block := append(appendLength(keyRandomIndex[:], len(list)+4), list...)
	m.Write(binary.BigEndian.AppendUint32(block, uint32(len(block)+4)))
}
