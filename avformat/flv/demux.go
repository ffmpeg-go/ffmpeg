// FLV demuxer
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavformat/flvdec.c and libavformat/flv.h in FFmpeg 9.1.

// Package flv reads and writes FLV files (Flash Video). It also reads FLV streams from RTMP servers, and KUX files, which contain an FLV
// file after a header of a constant size.
//
// A file is a list of tags. Each tag has one audio packet, one video packet or a script with metadata, and the size of the
// tag follows it. The extension "enhanced RTMP" adds more codecs, and tags with packets of several tracks.
package flv

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of tags.
const (
	tagAudio  = 8
	tagVideo  = 9
	tagScript = 18
)

// tagHeaderSize is the number of bytes before the contents of a tag.
const tagHeaderSize = 11

// These flags in the header of the file tell which streams the file has.
const (
	hasVideo = 1
	hasAudio = 4
)

// These are the frame types in the first byte of a video tag.
const (
	frameTypeMask   = 0x70
	frameKey        = 0x10
	frameDisposable = 0x30
	frameCommand    = 0x50
)

// These are the packet types of tags with the header of enhanced RTMP. Zero is the configuration of the codec.
const (
	packetCodedFrames       = 1 // The packet has a composition time.
	packetMetadata          = 4
	packetMultitrack        = 6
	packetModifier          = 7 // More data comes before the real packet type.
	packetAudioChannels     = 4
	packetAudioMultitrack   = 5
	modifierNanoseconds     = 0
	channelOrderNative      = 1
	channelOrderCustom      = 2
	tracksSeveral           = 0x10 // Several tracks with one codec.
	tracksWithSeveralCodecs = 0x20
)

// kuxHeaderSize is the position of the FLV file in a KUX file.
const kuxHeaderSize = 0xE40000

func init() {
	options := []string{"flv_metadata", "flv_full_metadata", "flv_ignore_prevtag"}
	for _, f := range []struct {
		name, longName, extension string
		probe                     func([]byte) int
		live                      bool
		analyze                   int64
	}{
		{"flv", "FLV (Flash Video)", "flv", func(start []byte) int { return probe(start, false) }, false, 90_000_000},
		{"live_flv", "live RTMP FLV (Flash Video)", "flv", func(start []byte) int { return probe(start, true) }, true, 0},
		{"kux", "KUX (YouKu)", "kux", probeKUX, false, 0},
	} {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{
				Name: f.name, LongName: f.longName, Extensions: []string{f.extension}, Options: options,
			},
			// FFmpeg uses the other values only for the format "flv".
			Probe: f.probe, Discontinuous: f.live, TrustTimes: f.name == "flv", AnalyzeLonger: f.analyze, Open: open,
		})
	}
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
//   - live: true to find only streams from an RTMP server.
func probe(start []byte, live bool) int {
	if len(start) < 9 || string(start[:3]) != "FLV" || start[3] >= 5 || start[5] != 0 {
		return 0
	}
	offset := int64(binary.BigEndian.Uint32(start[5:]))
	if offset <= 8 || offset+100 >= int64(len(start)) || bytes.HasPrefix(start[offset+40:], []byte("NGINX RTMP")) != live {
		return 0
	}
	return avformat.ProbeScoreMax
}

// probeKUX examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probeKUX(start []byte) int {
	if bytes.HasPrefix(start, []byte("KDK\x00\x00")) {
		return avformat.ProbeScoreExtension + 1
	}
	return 0
}

// streamKind selects the stream to which a packet belongs.
type streamKind int

const (
	kindVideo streamKind = iota
	kindAudio
	kindText
	kindData
	kindCount
)

// mediaTypes gives the media type for each [streamKind].
var mediaTypes = [kindCount]avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle, avcodec.Data}

// audioFormat is the sample rate and the number of channels in the header of an audio tag.
type audioFormat struct{ rate, channels int }

// demuxer reads a file.
type demuxer struct {
	in *avformat.Input

	// These are the options of the user.
	trustMetadata bool // Add the streams that the metadata describes.
	fullMetadata  bool // Also show the metadata that describes the streams.
	trustSizes    bool // Do not compare the size after a tag with the size in the tag.

	missing int // The flags hasVideo and hasAudio for the streams that are not there yet.

	extradata      [kindCount][]byte // The new configuration of a codec, which belongs to the next packet.
	trackExtradata map[byte][]byte   // The same for tags with several tracks.
	lastAudio      audioFormat

	index keyframeIndex

	searchedEnd bool  // The program tried to find the duration at the end of the file.
	brokenSizes bool  // The program that made the file writes incorrect sizes after the tags.
	totalSize   int64 // The sum of the sizes of all tags. Some programs write it after a tag.

	videoBitRate, audioBitRate int64
	frameRate                  avutil.Rational

	// These fields correct the times after a second FLV file in the same file.
	timeOffset, offsetStart int64
	warnedTimes             bool

	color colorInfo
}

// open reads the header.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{
		in: in, trackExtradata: map[byte][]byte{},
		trustMetadata: options.Bool("flv_metadata", false),
		fullMetadata:  options.Bool("flv_full_metadata", false),
		trustSizes:    options.Bool("flv_ignore_prevtag", false),
	}
	d.index.stream = -1
	r := in.Reader
	if in.Format.Name == "kux" {
		r.Skip(kuxHeaderSize)
	}
	r.Skip(4) // The signature and the version.
	d.missing = int(r.Byte()) & (hasVideo | hasAudio)
	in.MoreStreams, in.NoHeader = d.missing != 0, true
	r.SeekTo(int64(r.Big32()))
	if r.Big32() != 0 {
		in.Warn("Read FLV header error, input file is not a standard flv format, first PreviousTagSize0 always is 0")
	}
	in.Start = 0
	return d, options.Err()
}

// addStream adds a stream.
//
// Parameters:
//   - kind: the type of the stream.
//   - track: the number of the track.
func (d *demuxer) addStream(kind streamKind, track byte) *avformat.Stream {
	s := d.in.AddStream(avcodec.Parameters{Type: mediaTypes[kind]}, avutil.Rational{})
	s.Code = int(track)
	s.SetTimeBase(32, 1, 1000)
	if track != 0 {
		return s
	}
	streams := d.in.Streams
	isMedia := func(s *avformat.Stream) bool { return s.Type != avcodec.Subtitle && s.Type != avcodec.Data }
	if len(streams) >= 3 || len(streams) == 2 && isMedia(streams[0]) && isMedia(streams[1]) {
		d.in.NoHeader = false
	}
	switch kind {
	case kindAudio:
		s.BitRate = d.audioBitRate
		d.missing &^= hasAudio
	case kindVideo:
		s.BitRate, s.AverageRate = d.videoBitRate, d.frameRate
		d.missing &^= hasVideo
	}
	d.in.MoreStreams = d.missing != 0
	d.index.stream = s.Index
	d.addIndex()
	return s
}

// tag is the state of the tag that the demuxer reads.
type tag struct {
	kind     streamKind
	position int64
	next     int64 // The position after the contents.
	size     int   // The number of bytes that the program did not read yet.
	flags    byte  // The first byte of the contents.
	enhanced bool
	packet   byte // The packet type of an enhanced tag.
	codec    uint32
	layout   byte // The value tracksSeveral, tracksWithSeveralCodecs, or zero for one track.
	multiple bool // The tag gives the number of the track.
	track    byte
	dts, pts int64

	audio     audioFormat
	unchecked bool // The program must not examine the size after the tag.
}

// isKey tells if a decoder can start with the packet.
func (t *tag) isKey() bool { return t.kind != kindVideo || t.flags&frameTypeMask == frameKey }

// ReadPacket implements [avformat.Demuxer]. The packets go to the queue of the input, because a tag can have several packets.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		t := tag{position: r.Tell(), pts: avutil.NoTimestamp}
		kind, size := r.Byte()&0x1F, int(r.Big24())
		d.totalSize += int64(size) + tagHeaderSize
		t.dts = int64(r.Big24())
		t.dts |= int64(r.Byte()) << 24
		if r.EOF() {
			return io.EOF
		}
		r.Skip(3) // The number of the stream is always zero.
		t.size, t.next = size, r.Tell()+int64(size)
		d.checkIndex(&t)
		err := avformat.ErrAgain
		if size > 0 {
			err = d.readTag(p, &t, kind)
		}
		if t.unchecked {
			return err
		}

		last := int(int32(r.Big32()))
		if d.trustSizes || last == size+tagHeaderSize || last == size+tagHeaderSize-1 || r.EOF() ||
			last == size && last != 0 || int64(last) == d.totalSize || d.brokenSizes {
			return err
		}
		d.in.Warn("Packet mismatch")
		r.SeekTo(t.position + 1)
		if !d.resync() {
			return io.EOF
		}
	}
}

// resyncSize is the largest distance between the tags that the search for the next tag examines.
const resyncSize = 1 << 20

// resync finds the next position at which two tags have the correct sizes. The result is false at the end of the file.
func (d *demuxer) resync() bool {
	r := d.in.Reader
	start := r.Tell()
	history := make([]byte, resyncSize) // The last bytes that the loop read.
	// number returns the bytes from a position as a big-endian number.
	number := func(position int64, count int) (value int64) {
		for k := range int64(count) {
			value = value<<8 | int64(history[(position+k)&(resyncSize-1)])
		}
		return value
	}
	for i := int64(0); !r.EOF(); i++ {
		history[i&(resyncSize-1)] = r.Byte()
		if i >= 8 && start != 0 && number(i-8, 3) == 'F'<<16|'L'<<8|'V' && number(i-5, 1) < 5 && number(i-3, 1) == 0 {
			d.in.Warn("Concatenated FLV detected, might fail to demux, decode and seek")
			// FFmpeg uses the time of the last packet, but the packet is already empty at this point.
			d.timeOffset, d.offsetStart = avutil.NoTimestamp+1, r.Tell()
		}
		if i <= 22 {
			continue
		}
		most := min(i, resyncSize)
		second := number(i-4, 4)
		if second < tagHeaderSize || second+8 >= most {
			continue
		}
		first := number(i-second-8, 4)
		if first < tagHeaderSize || first+8+second >= most {
			continue
		}
		if number(i-first-second-7, 3) == first-tagHeaderSize && number(i-second-3, 3) == second-tagHeaderSize {
			r.SeekTo(start + i - first - second - 8)
			return true
		}
	}
	return false
}

// errTag is the error for a tag with incorrect sizes.
var errTag = errors.Join(errors.New("flv: the size of the tag is not correct"), avutil.ErrInvalidData)

// readTag reads the contents of a tag.
//
// Parameters:
//   - p: the packet.
//   - t: the tag. Its header is complete.
//   - kind: the type of the tag.
func (d *demuxer) readTag(p *avcodec.Packet, t *tag, kind byte) error {
	r := d.in.Reader
	var skip bool
	var err error
	switch kind {
	case tagAudio:
		err = d.readAudioHeader(t)
	case tagVideo:
		skip, err = d.readVideoHeader(t)
	case tagScript:
		t.kind = kindText
		if t.size <= 13+1+4 {
			break
		}
		start := r.Tell()
		switch script := d.readScript(t.next); script {
		case scriptText, scriptCaption:
			t.unchecked = true
			return d.readText(p, t)
		case scriptMetadata, scriptDamaged:
			skip = script == scriptDamaged || t.dts == 0
			if script == scriptDamaged {
				d.index.correct(t)
			}
		case scriptUnknown:
			t.kind = kindData
		}
		if !skip {
			r.SeekTo(start)
		}
	default:
		skip = true
	}
	if err != nil {
		return err
	}
	if skip {
		if r.SeekTo(t.next) != nil {
			t.unchecked = true
			return errTag
		}
		return avformat.ErrAgain
	}
	if t.size == 0 {
		return avformat.ErrAgain
	}
	if d.offsetStart <= t.position {
		t.dts += d.timeOffset
	}
	return d.readTracks(p, t)
}

// readAudioHeader reads the start of an audio tag.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readAudioHeader(t *tag) error {
	r := d.in.Reader
	t.kind, t.flags = kindAudio, r.Byte()
	t.size--
	if t.flags&audioCodecMask != audioEnhanced {
		return nil
	}
	t.enhanced, t.packet = true, t.flags&^audioCodecMask
	if err := d.readModifiers(t); err != nil {
		return err
	}
	if t.packet == packetAudioMultitrack {
		d.readTrackLayout(t)
	}
	d.readCodec(t)
	return nil
}

// readVideoHeader reads the start of a video tag.
//
// Parameters:
//   - t: the tag.
//
// The first result is true if the tag has no packet.
func (d *demuxer) readVideoHeader(t *tag) (skip bool, err error) {
	t.kind, t.flags = kindVideo, d.in.Reader.Byte()
	t.size--
	command := t.flags&frameTypeMask == frameCommand
	if t.enhanced = t.flags&videoEnhanced != 0; !t.enhanced {
		t.codec = uint32(t.flags & videoCodecMask)
		return command, nil
	}
	t.packet = t.flags & videoCodecMask
	if err := d.readModifiers(t); err != nil {
		return false, err
	}
	if command && t.packet != packetMetadata {
		return true, nil
	}
	if t.packet == packetMultitrack {
		d.readTrackLayout(t)
	}
	d.readCodec(t)
	if command && t.packet == packetMetadata {
		err = d.readColor(t.next)
	}
	return command, err
}

// readTrackLayout reads the byte that tells how the tracks are in the tag.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readTrackLayout(t *tag) {
	types := d.in.Reader.Byte()
	t.multiple, t.layout, t.packet = true, types&0xF0, types&0x0F
	t.size--
}

// readCodec reads the code of the codec and the number of the track in an enhanced tag.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readCodec(t *tag) {
	t.codec = d.in.Reader.Big32()
	t.size -= 4
	if t.multiple {
		t.track = d.in.Reader.Byte()
		t.size--
	}
}

// readModifiers reads the additional data before the real packet type.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readModifiers(t *tag) error {
	r := d.in.Reader
	for t.packet == packetModifier {
		size := int(r.Byte()) + 1
		t.size--
		if size == 256 {
			size = int(r.Big16()) + 1
			t.size -= 2
		}
		if size >= t.size {
			d.in.Warn("ModEx size larger than remaining data!")
			return errTag
		}
		data, err := r.Bytes(int64(size))
		if err != nil {
			return err
		}
		kind := r.Byte()
		t.size -= size + 1
		t.packet = kind & 0x0F
		if kind&0xF0 == modifierNanoseconds && size == 3 {
			// The times have a precision of one millisecond.
			t.dts += int64(uint32(data[0])<<16|uint32(data[1])<<8|uint32(data[2])) / 1000000
		}
	}
	return nil
}

// readTracks reads the packets of all tracks in a tag.
//
// Parameters:
//   - p: the packet.
//   - t: the tag, after its header.
func (d *demuxer) readTracks(p *avcodec.Packet, t *tag) error {
	r := d.in.Reader
	result := error(nil)
	for {
		if t.size < 0 {
			return avformat.ErrAgain
		}
		size := t.size
		if t.layout != 0 {
			size = int(r.Big24())
			t.size -= 3
		}
		left := t.size - size // The number of bytes after this track.
		t.size = size
		queued, err := d.readTrack(p, t, left)
		if err != nil {
			return err
		}
		if queued {
			result = avformat.ErrAgain
		}
		if t.size != 0 && !r.EOF() {
			d.in.Warn("Track size mismatch")
			if t.size < 0 {
				return avformat.ErrAgain
			}
			r.Skip(int64(t.size))
			t.size = 0
		}
		if t.size += left; t.size == 0 {
			return result
		}
		if t.layout == 0 {
			d.in.Warn("Attempted to read next track in single-track mode.")
			return avformat.ErrAgain
		}
		if t.layout == tracksWithSeveralCodecs {
			t.codec = r.Big32()
			t.size -= 4
		}
		t.track = r.Byte()
		t.size--
		if r.EOF() {
			d.in.Warn("Premature EOF")
			t.unchecked = true
			return avformat.ErrAgain
		}
	}
}

// findStream returns the stream for a tag. It adds the stream if it does not exist.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) findStream(t *tag) *avformat.Stream {
	for _, s := range d.in.Streams {
		if s.Type != mediaTypes[t.kind] {
			continue
		}
		switch t.kind {
		case kindAudio:
			if s.Code == int(t.track) && sameAudioCodec(&s.Parameters, t.flags, t.codec) {
				return s
			}
		case kindVideo:
			if s.Code == int(t.track) && sameVideoCodec(&s.Parameters, t.codec) {
				return s
			}
		default:
			return s
		}
	}
	return d.addStream(t.kind, t.track)
}

// discards tells if the user does not want a packet.
//
// Parameters:
//   - s: the stream.
//   - t: the tag.
func discards(s *avformat.Stream, t *tag) bool {
	key := t.kind == kindAudio || t.flags&frameTypeMask == frameKey
	disposable := t.kind == kindVideo && t.flags&frameTypeMask == frameDisposable
	return s.Discard >= avcodec.DiscardNonKey && !key || s.Discard >= avcodec.DiscardBidirectional && disposable ||
		s.Discard >= avcodec.DiscardAll
}

// hasConfiguration tells if the tags of a codec have a type, so that a tag can contain the extradata.
//
// Parameters:
//   - id: the codec.
func hasConfiguration(id avcodec.ID) bool {
	switch id {
	case avcodec.AAC, avcodec.Opus, avcodec.FLAC, avcodec.H264, avcodec.MPEG4, avcodec.HEVC, avcodec.VVC, avcodec.AV1, avcodec.VP9:
		return true
	}
	return false
}

// readTrack reads the packet of one track. Afterwards, the field size of the tag is the number of bytes that remain in the
// track.
//
// Parameters:
//   - p: the packet.
//   - t: the tag. Its size is the size of the track.
//   - left: the number of bytes after the track. It is negative if the size of the track is not correct.
//
// The result is true if the function found a packet.
func (d *demuxer) readTrack(p *avcodec.Packet, t *tag, left int) (queued bool, err error) {
	r := d.in.Reader
	s := d.findStream(t)
	if r.Seekable() && (t.kind == kindAudio || t.flags&frameTypeMask == frameKey) {
		s.AddEntry(avformat.IndexEntry{Position: t.position, Time: t.dts, Size: t.size, Key: true})
	}
	if discards(s, t) {
		r.SeekTo(t.next)
		return false, avformat.ErrAgain
	}
	d.findDuration()

	switch t.kind {
	case kindAudio:
		configured, err := d.setAudio(s, t)
		if configured || err != nil {
			return false, err
		}
	case kindVideo:
		if err := setVideoCodec(s, t.codec, func() byte { t.size--; return r.Byte() }); err != nil {
			t.unchecked = true
			return false, err
		}
	case kindText:
		s.ID = avcodec.Text
	case kindData:
		s.ID = avcodec.None
	}

	if hasConfiguration(s.ID) {
		done, err := d.readConfiguration(s, t, left)
		if done {
			return false, err
		}
	}
	if t.size+left <= 0 || t.size < 0 {
		return false, avformat.ErrAgain
	}
	if t.size == 0 {
		return false, nil
	}
	if err := r.ReadPacket(p, t.size); err != nil {
		t.unchecked = true
		return false, err
	}
	t.size -= len(p.Data)
	d.finishPacket(p, s, t)
	d.in.QueuePacket(p)
	return true, nil
}

// readConfiguration reads the type of the data, the composition time and the extradata.
//
// Parameters:
//   - s: the stream.
//   - t, left: refer to readTrack.
//
// The result done is true if there is no packet after them. Then the error tells how to continue.
func (d *demuxer) readConfiguration(s *avformat.Stream, t *tag, left int) (done bool, err error) {
	r := d.in.Reader
	kind := t.packet
	if !t.enhanced {
		kind = r.Byte()
		t.size--
	}
	if t.size < 0 || t.size+left < 0 {
		return true, errTag
	}
	if t.enhanced && t.kind == kindVideo {
		d.color.apply(s)
	}
	units := s.ID == avcodec.H264 || s.ID == avcodec.VVC || s.ID == avcodec.HEVC
	if s.ID == avcodec.MPEG4 || units && (!t.enhanced || kind == packetCodedFrames) {
		if t.size < 3 || t.size+left < 3 {
			return true, errTag
		}
		d.readCompositionTime(t)
	}
	if kind != 0 || s.ID == avcodec.MPEG4 && s.Extradata != nil {
		return false, nil
	}
	data := make([]byte, 0)
	if s.Extradata != nil {
		if t.size > 0 {
			data = make([]byte, t.size)
			r.Read(data)
			if t.multiple {
				d.trackExtradata[t.track] = data
			} else {
				d.extradata[t.kind] = data
			}
		}
		return true, avformat.ErrAgain
	}
	if t.size > 0 {
		if data, err = r.Bytes(int64(t.size)); err != nil {
			t.unchecked = true
			return true, err
		}
		s.Extradata = data
		s.Changed()
	}
	// The AAC configuration of this encoder has incorrect data at its end.
	if encoder, _ := d.in.Metadata.Get("Encoder"); s.ID == avcodec.AAC && encoder == "Omnia A/XE" {
		s.Extradata = s.Extradata[:min(2, len(s.Extradata))]
	}
	return true, avformat.ErrAgain
}

// readCompositionTime reads the difference between the presentation time and the decoding time.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readCompositionTime(t *tag) {
	offset := int64(int32(d.in.Reader.Big24()<<8) >> 8)
	t.size -= 3
	t.pts = avutil.AddSaturated(t.dts, offset)
	switch {
	case offset < 0:
		if !d.warnedTimes {
			d.in.Warn("Negative cts, previous timestamps might be wrong.")
		}
		d.warnedTimes = true
	case t.pts-t.dts > 1000*60*15:
		d.in.Warn("invalid timestamps")
		t.dts, t.pts = avutil.NoTimestamp, avutil.NoTimestamp
	}
}

// finishPacket sets the times and the side data of a packet.
//
// Parameters:
//   - p: the packet.
//   - s: the stream.
//   - t: the tag.
func (d *demuxer) finishPacket(p *avcodec.Packet, s *avformat.Stream, t *tag) {
	p.DTS, p.PTS = t.dts, t.pts
	if t.pts == avutil.NoTimestamp {
		p.PTS = t.dts
	}
	p.Stream, p.Position, p.Key = s.Index, t.position, t.isKey()
	if t.multiple {
		if data := d.trackExtradata[t.track]; data != nil {
			p.SideData.Set(avcodec.SideNewExtradata, data)
			delete(d.trackExtradata, t.track)
		}
	} else if data := d.extradata[t.kind]; data != nil {
		p.SideData.Set(avcodec.SideNewExtradata, data)
		d.extradata[t.kind] = nil
	}
	if t.kind == kindAudio && !t.enhanced && t.audio != d.lastAudio {
		const changedRate = 4 // The flag for a new sample rate.
		d.lastAudio = t.audio
		change := []byte{changedRate, 0, 0, 0}
		if t.audio.rate == 0 {
			change[0] = 0
		} else {
			change = binary.LittleEndian.AppendUint32(change, uint32(t.audio.rate))
		}
		p.SideData.Set(avcodec.SideParameterChange, change)
	}
}

// findDuration finds the duration from the time of the last tag if the metadata does not give it.
func (d *demuxer) findDuration() {
	r := d.in.Reader
	if !r.Seekable() || d.in.Duration() != 0 || d.searchedEnd {
		return
	}
	d.searchedEnd = true
	position := r.Tell()
	for end := r.Size(); ; {
		r.SeekTo(end - 4)
		size := int64(int32(r.Big32()))
		if size <= 0 || size >= end {
			break
		}
		r.SeekTo(end - 3 - size)
		if size != int64(r.Big24())+tagHeaderSize {
			break
		}
		time := int64(r.Big24())
		time |= int64(r.Byte()) << 24
		if time != 0 {
			d.in.SetDuration(time * 1000)
			break
		}
		if end < 8 || end-8 < size {
			break
		}
		end -= size + 4
	}
	r.SeekTo(position)
}

// Seek implements [avformat.Seeker]. If the input is a server that can go to a time, it does this. For the other inputs, the
// program must use the index of the stream.
//
// Parameters: refer to [avformat.Seeker].
func (d *demuxer) Seek(_ *avformat.Stream, at int64, _ avformat.SeekFlags) error {
	d.index.checks = nil
	return d.in.Reader.SeekToTime(time.Duration(max(at, 0)) * time.Millisecond)
}
