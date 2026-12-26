// Matroska and WebM muxer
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
	"hash/crc32"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	// These codecs do not have a code, because Matroska has its own names for them.
	noAudioTag := avformat.ParseTags(strings.ReplaceAll(
		"alac atrac1 mlp opus pcm_s16be pcm_s24be pcm_s32be qdmc qdm2 ra_144 truehd ", " ", ": 0xFFFFFFFF\n"))
	noSubtitleTag := avformat.ParseTags(strings.ReplaceAll(
		"dvb_subtitle dvd_subtitle hdmv_pgs_subtitle arib_caption ", " ", ": 0xFFFFFFFF\n"))
	// register adds a muxer. All muxers write the same format with small differences.
	register := func(m avformat.MuxerDescriptor) {
		m.Options = []string{
			"reserve_index_space", "cues_to_front", "cluster_size_limit", "cluster_time_limit", "dash", "dash_track_number",
			"live", "allow_raw_vfw", "flipped_raw_rgb", "write_crc32", "default_mode",
		}
		m.GlobalHeader, m.EqualTimes, m.New = true, true, newMuxer
		avformat.RegisterMuxer(&m)
	}
	// FFmpeg uses Vorbis and Opus only if it has external libraries.
	register(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: docTypeMatroska, LongName: "Matroska", Extensions: []string{"mkv"}},
		AudioCodec: "ac3", VideoCodec: "mpeg4", PreferredVideoCodec: avcodec.H264, SubtitleCodec: "ass", VariableRate: true,
		Tags: avformat.TagTables{riff.VideoTags, riff.AudioTags, noAudioTag, noSubtitleTag},
	})
	register(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: docTypeMatroska, LongName: "Matroska Audio", Extensions: []string{"mka"}},
		Variant:    "audio", AudioCodec: "ac3", Tags: avformat.TagTables{riff.AudioTags, noAudioTag},
	})
	register(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: docTypeWebM, LongName: "WebM", Extensions: []string{"webm"}},
		AudioCodec: avcodec.Vorbis, VideoCodec: avcodec.VP8, SubtitleCodec: avcodec.WebVTT, VariableRate: true,
	})
}

// The options of the muxer that have several values select which tracks a player shows if the user selects nothing.
type defaultMode int

const (
	inferDefault           defaultMode = iota // Mark the first track of a type if no track of this type has the mark.
	inferDefaultNoSubtitle                    // The same, but only for video and audio.
	keepDefault                               // Use the disposition as it is.
)

// unsupportedCodecs lists the codecs that a demuxer can read, but that this muxer cannot write.
var unsupportedCodecs = []avcodec.ID{"atrac3", "cook", "ra_288", "sipr", "rv10", "rv20", "rv30"}

// outputTrack is a stream of the output.
type outputTrack struct {
	*avformat.Stream
	uid        uint64
	number     uint64 // The number of the track in the blocks. It is zero for an attachment.
	writeDTS   bool   // The blocks have the decoding time.
	delay      int64  // The value to add to the times for the first samples that a decoder removes.
	sampleRate int    // The sample rate from new extradata, or zero.

	// convert changes the data of a packet. It writes the result at the end of a buffer. It is nil if the data stays as
	// it is.
	convert func(dst []byte, p *avcodec.Packet) ([]byte, error)
	skip    int // The number of bytes that the file does not contain at the start of each packet.

	// These are positions in the element with the tracks, where the final values replace the first values.
	ratePosition      int
	privatePosition   int
	privateSize       int // The space for the codec configuration.
	additionsPosition int

	durationPosition int // The position of the duration in the element with the tags, or zero.

	shortDuration, longDuration int64 // The usual durations of a packet, or zero.

	hasCue      bool // The index has an entry for the present cluster.
	last        int64
	end         int64 // The end time of the last packet.
	maxAddition uint64
}

// section is an element directly in the segment that the muxer writes two times: with the known values at the start, and
// with the final values at the end.
type section struct {
	data     elements
	position int64
}

// seekTarget is an entry of the seek head.
type seekTarget struct {
	id       uint32
	position int64 // The position in the segment.
}

// muxer writes a Matroska or WebM file.
type muxer struct {
	out      *avformat.Output
	webM     bool
	seekable bool // The muxer can change the data at the start of the file.
	tracks   []*outputTrack
	id       [16]byte // The identifier of the segment.
	hasVideo bool

	attachments    int
	chaptersExist  bool // The chapters are in the file.
	tagsExist      bool // The tags are in the file.
	info           section
	trackList      section
	tags           section
	durationOffset int   // The position of the duration in the information.
	end            int64 // The end time of the last packet of all tracks.

	segment      int64 // The position of the contents of the segment.
	seekHead     int64 // The position of the seek head.
	seekTargets  []seekTarget
	cues         []outputCue
	cuesPosition int64 // The position of the space for the index.

	cluster         elements
	clusterPosition int64 // The position of the cluster in the file, or -1 if there is no cluster.
	clusterTime     int64
	payload         []byte          // The memory for changed data.
	extras          elements        // The memory for the elements after a block.
	audio           *avcodec.Packet // An audio packet that waits for the next packet.

	// These fields are options.
	reservedCues  int // The size of the space for the index. It is negative if the space is not possible.
	cuesToFront   bool
	clusterLimit  int   // The largest size of a cluster.
	timeLimit     int64 // The longest duration of a cluster in milliseconds.
	dash          bool
	dashNumber    int
	live          bool
	allowRawVideo bool
	flippedRGB    bool
	checksums     bool
	defaults      defaultMode
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, webM: out.Format.Name == docTypeWebM, clusterPosition: -1}
	m.reservedCues = options.Int("reserve_index_space", 0, 0, math.MaxInt32)
	m.cuesToFront = options.Bool("cues_to_front", false)
	m.clusterLimit = options.Int("cluster_size_limit", -1, -1, math.MaxInt32)
	m.timeLimit = int64(options.Int("cluster_time_limit", -1, -1, math.MaxInt))
	m.dash = options.Bool("dash", false)
	m.dashNumber = options.Int("dash_track_number", 1, 1, math.MaxInt32)
	m.live = options.Bool("live", false)
	m.allowRawVideo = options.Bool("allow_raw_vfw", false)
	m.flippedRGB = options.Bool("flipped_raw_rgb", false)
	m.checksums = options.Bool("write_crc32", true) && !m.webM
	m.defaults = avutil.Choice(options, "default_mode", keepDefault, map[string]defaultMode{
		"infer": inferDefault, "infer_no_subs": inferDefaultNoSubtitle, "passthrough": keepDefault,
	})
	m.seekable = out.Writer.Seekable() && !m.live
	if out.Avoid == avformat.AvoidAuto {
		out.Avoid, out.AvoidByPTS = avformat.AvoidNegative, true
	}
	if !out.BitExact {
		for i := 0; i < len(m.id); i += 4 {
			binary.LittleEndian.PutUint32(m.id[i:], rand.Uint32())
		}
	}
	return m, m.prepareTracks()
}

// prepareTracks makes the tracks from the streams.
func (m *muxer) prepareTracks() error {
	count := 0
	for _, s := range m.out.Streams {
		if slices.Contains(unsupportedCodecs, s.ID) {
			return fmt.Errorf("the Matroska muxer does not yet support muxing %s", s.ID)
		}
		t := &outputTrack{Stream: s, uid: uint64(s.Index) + 1}
		if !m.out.BitExact {
			for t.uid = 0; t.uid == 0 || slices.ContainsFunc(m.tracks, func(o *outputTrack) bool { return o.uid == t.uid }); {
				t.uid = rand.Uint64()
			}
		}
		m.tracks = append(m.tracks, t)
		m.selectConversion(t)
		s.SetTimeBase(64, 1, 1000)
		if s.Type == avcodec.Attachment {
			m.attachments++
			if m.webM {
				m.out.Warn(fmt.Sprintf("Stream %d will be ignored as WebM doesn't support attachments.", s.Index))
			} else if mimeType(s) == "" {
				return fmt.Errorf("attachment stream %d has no mimetype tag and it cannot be deduced from the codec id", s.Index)
			}
			continue
		}
		count++
		if t.number = uint64(count); m.dash {
			t.number = uint64(m.dashNumber)
		}
	}
	if m.dash && count != 1 {
		return errors.New("a DASH file must have one stream")
	}
	return nil
}

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	filter := ""
	switch {
	case s.ID == avcodec.VP9:
		filter = "vp9_superframe"
	case s.ID == "aac" && len(p.Data) > 2 && binary.BigEndian.Uint16(p.Data)&0xFFF0 == 0xFFF0:
		filter = "aac_adtstoasc"
	case s.ID == "hdmv_pgs_subtitle":
		filter = "pgs_frame_merge"
	}
	if filter == "" {
		return true, nil
	}
	return true, m.out.AddFilter(s, filter, nil)
}

// newSection returns the memory for an element directly in the segment. It has space for the checksum.
//
// Parameters:
//   - memory: memory that the function can use again, or nil.
func (m *muxer) newSection(memory elements) elements {
	if memory = memory[:0]; m.checksums {
		memory.void(checksumSize)
	}
	return memory
}

// writeSection writes an element directly in the segment, with its checksum.
//
// Parameters:
//   - id: the number of the element.
//   - data: the contents.
//   - size: the number of bytes for the size of the element, or zero for the smallest number.
func (m *muxer) writeSection(id uint32, data elements, size int) {
	var header elements
	header.id(id)
	if size == 0 {
		size = lengthSize(len(data))
	}
	header.number(uint64(len(data)), size)
	if m.checksums {
		data = data[checksumSize:]
		header.binary(idCRC, binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(data)))
	}
	m.out.Writer.Write(header)
	m.out.Writer.Write(data)
}

// writeListed is [muxer.writeSection] for an element that is also in the seek head.
//
// Parameters: refer to [muxer.writeSection].
func (m *muxer) writeListed(id uint32, data elements, size int) {
	m.addSeekTarget(id)
	m.writeSection(id, data, size)
}

// writeFirst writes an element for the first time. If the output is seekable, the muxer writes it again at the end.
//
// Parameters:
//   - id: the number of the element.
//   - s: the element.
func (m *muxer) writeFirst(id uint32, s *section) {
	if !m.seekable {
		m.writeListed(id, s.data, 0)
		s.data = nil
		return
	}
	s.position = m.out.Writer.Tell()
	m.addSeekTarget(id)
	var header elements
	header.start(id, len(s.data))
	m.out.Writer.Write(header)
	m.out.Writer.Write(s.data)
}

// writeAgain writes the final contents of an element. It does nothing if there is no element.
//
// Parameters:
//   - id: the number of the element.
//   - s: the element.
func (m *muxer) writeAgain(id uint32, s *section) {
	if s.data != nil {
		m.out.Writer.SeekTo(s.position)
		m.writeSection(id, s.data, 0)
	}
}

// addSeekTarget adds an entry with the present position to the seek head.
//
// Parameters:
//   - id: the number of the element.
func (m *muxer) addSeekTarget(id uint32) {
	m.seekTargets = append(m.seekTargets, seekTarget{id, m.out.Writer.Tell() - m.segment})
}

// These are the sizes of the space for the seek head. It can have one entry for each other element of the segment, and two
// entries for the tags.
const (
	maxSeekTargets = 7
	maxSeekEntry   = 21
	seekHeadSize   = maxSeekTargets*maxSeekEntry + 14
)

// writeSeekHead writes the seek head in the space for it. Then it continues at the present position.
func (m *muxer) writeSeekHead() error {
	w := m.out.Writer
	end := w.Tell()
	if w.SeekTo(m.seekHead); w.Err() != nil {
		return w.Err()
	}
	data := m.newSection(nil)
	for _, target := range m.seekTargets {
		data.master(0x4DBB, func() {
			var number elements
			number.id(target.id)
			data.binary(0x53AB, number)
			data.uint(0x53AC, uint64(target.position))
		})
	}
	m.writeSection(idSeekHead, data, 0)
	var rest elements
	rest.void(int(m.seekHead + seekHeadSize - w.Tell()))
	w.Write(rest)
	w.SeekTo(end)
	return w.Err()
}

// version returns the version of the format that the file needs.
func (m *muxer) version() uint64 {
	// needsNew tells if metadata has an element of the new version.
	needsNew := func(metadata *avutil.Dict) bool {
		_, stereo := metadata.Get("stereo_mode")
		_, alpha := metadata.Get("alpha_mode")
		return stereo || alpha
	}
	if !m.webM || needsNew(&m.out.Metadata) ||
		slices.ContainsFunc(m.out.Streams, func(s *avformat.Stream) bool { return s.ID == avcodec.Opus || needsNew(&s.Metadata) }) {
		return 4
	}
	return 2
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w := m.out.Writer
	var start elements
	start.master(idHeader, func() {
		start.uint(0x4286, 1) // The version of EBML.
		start.uint(0x42F7, 1) // The version that a program needs to read EBML.
		start.uint(0x42F2, 4) // The largest size of the number of an element.
		start.uint(0x42F3, 8) // The largest size of the size of an element.
		start.text(0x4282, m.out.Format.Name)
		start.uint(0x4287, m.version())
		start.uint(0x4285, 2) // The version that a program needs to read the file.
	})
	start.id(idSegment)
	start = append(start, 1, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF) // The size is not known.
	w.Write(start)
	m.segment, m.seekHead = w.Tell(), w.Tell()
	w.Write(emptySpace(seekHeadSize))

	m.writeInfo()
	if err := m.writeTracks(); err != nil {
		return err
	}
	if err := m.writeChapters(); err != nil {
		return err
	}
	if err := m.writeAttachments(); err != nil {
		return err
	}
	m.writeTags()
	if !m.seekable {
		// If the start is not in the buffer now, the file has no seek head.
		if w.CanSeekTo(m.seekHead) {
			if err := m.writeSeekHead(); err != nil {
				return err
			}
		}
	}
	if m.out.HeaderPadding > 0 {
		w.Write(emptySpace(max(m.out.HeaderPadding, 2)))
	}
	m.reserveCues()
	m.setClusterLimits()
	return w.Err()
}

// emptySpace returns an empty element.
//
// Parameters:
//   - size: the size of the element.
func emptySpace(size int) (e elements) {
	e.void(size)
	return e
}

// reserveCues makes space for the index at the start of the file, if the user wants it.
func (m *muxer) reserveCues() {
	if m.reservedCues == 0 && !m.cuesToFront {
		return
	}
	if !m.seekable {
		m.reservedCues = -1
		return
	}
	m.cuesPosition = m.out.Writer.Tell()
	if m.reservedCues > 0 {
		m.reservedCues = max(m.reservedCues, 2)
		m.out.Writer.Write(emptySpace(m.reservedCues))
	}
}

// setClusterLimits sets the limits that the user did not give.
func (m *muxer) setClusterLimits() {
	size, duration := 32*1024, int64(1000)
	if m.seekable {
		size, duration = 5*1024*1024, 5000
	}
	if m.clusterLimit < 0 {
		m.clusterLimit = size
	}
	if m.timeLimit < 0 {
		m.timeLimit = duration
	}
}

// writeInfo writes the information about the file.
func (m *muxer) writeInfo() {
	m.info.data = m.newSection(nil)
	e := &m.info.data
	e.uint(0x2AD7B1, 1_000_000) // The unit of time is a millisecond.
	if title, found := m.out.Metadata.Get("title"); found {
		e.text(0x7BA9, title)
	}
	const muxingApp, writingApp = 0x4D80, 0x5741
	if m.out.BitExact {
		e.text(muxingApp, "Lavf")
		e.text(writingApp, "Lavf")
	} else {
		e.text(muxingApp, m.out.Vendor())
		tool, found := m.out.Metadata.Get("encoding_tool")
		if !found {
			tool = m.out.Vendor()
		}
		e.text(writingApp, tool)
		if !m.webM {
			e.binary(0x73A4, m.id[:])
		}
	}
	if text, found := m.out.Metadata.Get("creation_time"); found {
		if date, err := avutil.ParseDate(text); err != nil {
			m.out.Warn("Failed to parse creation_time " + text)
		} else {
			const start = 978307200 // The date 2001-01-01.
			e.uid(0x4461, uint64((date.UnixMicro()-start*1_000_000)*1000))
		}
	}
	m.durationOffset = len(*e)
	if !m.live {
		duration := m.out.Duration
		if duration <= 0 {
			duration = m.metadataDuration()
		}
		if duration > 0 {
			e.float(idDuration, float64(avutil.Rescale(duration, 1000, 1_000_000, avutil.RoundNearest)))
		} else if m.out.Writer.Seekable() {
			e.void(durationSize)
		}
	}
	m.writeFirst(idInfo, &m.info)
}

// These are the number and the size of the element with the duration of the file.
const (
	idDuration   = 0x4489
	durationSize = 11
)

// metadataDuration returns the duration in the metadata in microseconds, or zero.
func (m *muxer) metadataDuration() (longest int64) {
	// read returns the duration in one list of metadata.
	read := func(metadata *avutil.Dict) int64 {
		text, _ := metadata.Get("DURATION")
		duration, err := avutil.ParseDuration(text)
		if err != nil {
			return 0
		}
		return duration
	}
	if longest = read(&m.out.Metadata); longest > 0 {
		return longest
	}
	longest = 0
	for _, s := range m.out.Streams {
		longest = max(longest, read(&s.Metadata))
	}
	return longest
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	if err := m.writeWaitingAudio(); err != nil {
		return err
	}
	m.endCluster()
	if err := m.writeChapters(); err != nil {
		return err
	}
	if !m.seekable {
		return w.Err()
	}
	end, cuesErr := m.writeCues()
	if cuesErr != nil && !errors.Is(cuesErr, errNoSpace) {
		return cuesErr
	}
	w.SeekTo(m.segment - 8)
	var size elements
	size.number(uint64(end-m.segment), 8)
	w.Write(size)
	if err := m.writeSeekHead(); err != nil {
		return err
	}
	if m.info.data != nil {
		m.info.data.replace(m.durationOffset, func(e *elements) { e.float(idDuration, float64(m.end)) })
	}
	m.writeAgain(idInfo, &m.info)
	if m.trackList.data != nil {
		m.completeTracks()
	}
	m.writeAgain(idTracks, &m.trackList)
	if m.tags.data != nil {
		m.completeTags()
	}
	m.writeAgain(idTags, &m.tags)
	w.SeekTo(end)
	return errors.Join(cuesErr, w.Err())
}
