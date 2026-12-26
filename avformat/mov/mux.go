// MP4 and MOV muxer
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

// Ported to Go from libavformat/movenc.c and libavformat/movenc.h in FFmpeg 9.1.

package mov

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// outputMode is the format that the muxer writes. The values are bits.
type outputMode uint16

// These are the values of [outputMode]. 3G2 files have the bits for 3GP and 3G2.
const (
	modeMP4 outputMode = 1 << iota
	modeMOV
	mode3GP
	modePSP
	mode3G2
	modeIPod
	modeISM
	modeF4V
	modeAVIF
)

// movieFlags contains the properties of the file from the option "movflags".
type movieFlags int

// These are the values of [movieFlags].
const (
	hintTracks movieFlags = 1 << iota
	fragmented
	emptyMovie
	fragmentAtKeys
	separateFragments
	fragmentByCaller
	liveSmooth
	fastStart
	omitOffset
	omitChapters
	baseIsFragment
	dash
	discontinuous
	delayMovie
	globalIndex
	writeColor
	writeGamma
	keyedMetadata
	omitTrailer
	negativeOffsets
	fragmentAlways
	omitIndex
	cmaf
	preferProfile
	hybridFragments
)

// movieFlagNames gives the names of the flags in the option.
var movieFlagNames = map[string]movieFlags{
	"cmaf": cmaf, "dash": dash, "default_base_moof": baseIsFragment, "delay_moov": delayMovie, "disable_chpl": omitChapters,
	"empty_moov": emptyMovie, "faststart": fastStart, "frag_custom": fragmentByCaller, "frag_discont": discontinuous,
	"frag_every_frame": fragmentAlways, "frag_keyframe": fragmentAtKeys, "global_sidx": globalIndex, "isml": liveSmooth,
	"negative_cts_offsets": negativeOffsets, "omit_tfhd_offset": omitOffset, "prefer_icc": preferProfile, "rtphint": hintTracks,
	"separate_moof": separateFragments, "skip_sidx": omitIndex, "skip_trailer": omitTrailer, "use_metadata_tags": keyedMetadata,
	"write_colr": writeColor, "write_gama": writeGamma, "hybrid_fragmented": hybridFragments,
}

func init() {
	usual := []string{
		"brand", "empty_hdlr_name", "encryption_key", "encryption_kid", "encryption_scheme", "frag_duration", "frag_interleave",
		"frag_size", "fragment_index", "iods_audio_profile", "iods_video_profile", "ism_lookahead", "movflags", "moov_size",
		"min_frag_duration", "mov_gamma", "movie_timescale", "rtpflags", "skip_iods", "use_editlist",
		"use_stream_ids_as_track_ids", "video_track_timescale", "write_btrt", "write_prft", "write_tmcd",
	}
	// register adds a muxer.
	register := func(mode outputMode, extensions []string, d avformat.MuxerDescriptor) {
		if d.Extensions, d.GlobalHeader = extensions, true; d.Options == nil {
			d.Options, d.NegativeTimes = usual, mode != modeF4V
		}
		d.New = func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
			return newMuxer(mode, out, options)
		}
		avformat.RegisterMuxer(&d)
	}
	name := func(name, long string) avformat.Descriptor { return avformat.Descriptor{Name: name, LongName: long} }
	quickTimeTags := avformat.TagTables{isom.VideoTags, isom.AudioTags, isom.SubtitleTags, isom.DataTags}
	register(modeMOV, []string{"mov"}, avformat.MuxerDescriptor{
		Descriptor: name("mov", "QuickTime / MOV"), VariableRate: true,
		AudioCodec: "aac", VideoCodec: "mpeg4", PreferredVideoCodec: avcodec.H264, Tags: quickTimeTags,
	})
	register(modeMP4, []string{"mp4"}, avformat.MuxerDescriptor{
		Descriptor: name("mp4", "MP4 (MPEG-4 Part 14)"), VariableRate: true,
		AudioCodec: "aac", VideoCodec: "mpeg4", PreferredVideoCodec: avcodec.H264, Tags: avformat.TagTables{mp4Tags},
	})
	register(mode3GP, []string{"3gp"}, avformat.MuxerDescriptor{
		Descriptor: name("3gp", "3GP (3GPP file format)"), AudioCodec: "amr_nb", VideoCodec: "h263",
		Tags: avformat.TagTables{mobileTags},
	})
	register(mode3GP|mode3G2, []string{"3g2"}, avformat.MuxerDescriptor{
		Descriptor: name("3g2", "3GP2 (3GPP2 file format)"), AudioCodec: "amr_nb", VideoCodec: "h263",
		Tags: avformat.TagTables{mobileTags},
	})
	register(modePSP, []string{"mp4", "psp"}, avformat.MuxerDescriptor{
		Descriptor: name("psp", "PSP MP4 (MPEG-4 Part 14)"),
		AudioCodec: "aac", VideoCodec: "mpeg4", PreferredVideoCodec: avcodec.H264, Tags: avformat.TagTables{mp4Tags},
	})
	register(modeIPod, []string{"m4v", "m4a", "m4b"}, avformat.MuxerDescriptor{
		Descriptor: name("ipod", "iPod H.264 MP4 (MPEG-4 Part 14)"),
		AudioCodec: "aac", VideoCodec: avcodec.H264, Tags: avformat.TagTables{iPodTags},
	})
	register(modeISM, []string{"ismv", "isma"}, avformat.MuxerDescriptor{
		Descriptor: name("ismv", "ISMV/ISMA (Smooth Streaming)"),
		AudioCodec: "aac", VideoCodec: avcodec.H264, Tags: avformat.TagTables{mp4Tags, smoothTags},
	})
	register(modeF4V, []string{"f4v"}, avformat.MuxerDescriptor{
		Descriptor: name("f4v", "F4V Adobe Flash Video"), AudioCodec: "aac", VideoCodec: avcodec.H264,
		Tags: avformat.TagTables{flashTags},
	})
	pictures := name("avif", "AVIF")
	pictures.Options = []string{"movie_timescale", "loop"}
	register(modeAVIF, []string{"avif"}, avformat.MuxerDescriptor{
		Descriptor: pictures, VideoCodec: avcodec.AV1, Tags: avformat.TagTables{avifTags},
	})
}

// muxOptions contains the options of the muxer. The value -1 of an option that is a number means that the muxer selects the
// value.
type muxOptions struct {
	flags        movieFlags
	brand        string // The main type of the file, or an empty text.
	omitHandlers bool   // Do not write the names of the handlers.

	scheme           string // The name of the encryption.
	key, keyID       []byte
	longestFragment  int // In microseconds. The limits are zero if there is no limit.
	shortestFragment int
	largestFragment  int // In bytes.
	interleave       int // The largest number of samples of a track that stay together in a fragment, or zero.
	fragment         int // The number of the next fragment.
	lookahead        int // The number of next fragments that a fragment of a Smooth Streaming file contains.
	reserved         int // The space for the header at the start of the file, or -1 to make the space at the end.
	gamma            float64
	scale            int // The number of time units in a second for the movie.
	videoScale       int // The number of time units in a second for the video tracks, or zero.
	audioProfile     int
	videoProfile     int
	omitProfiles     bool
	useEdits         int
	streamIDs        bool // Use the identifiers of the streams for the tracks.
	writeRates       bool // Write the bit rates in the sample descriptions.
	producerTime     int  // Where the time of the producer comes from, or zero.
	writeTimecodes   int
	loops            int // The number of times that a player shows an AVIF animation, or zero for no limit.
}

// These are the values of the option for the time of the producer.
const (
	producerClock = 1 + iota
	producerPTS
)

// readMuxOptions reads the options.
//
// Parameters:
//   - mode: the format.
//   - o: the options.
func readMuxOptions(mode outputMode, o *avutil.Options) (p muxOptions) {
	const most, automatic = math.MaxInt32, -1
	if mode == modeAVIF {
		p.scale, p.loops = o.Int("movie_timescale", 1000, 1, most), o.Int("loop", 0, 0, most)
		p.useEdits, p.fragment, p.omitProfiles, p.writeTimecodes = 0, 1, true, 0
		p.flags = delayMovie
		return p
	}
	binaryOption := func(name string) []byte { return avutil.Option(o, name, nil, hex.DecodeString) }
	p = muxOptions{
		flags:            avutil.Flags(o, "movflags", 0, movieFlagNames),
		brand:            o.String("brand", ""),
		omitHandlers:     o.Bool("empty_hdlr_name", false),
		scheme:           o.String("encryption_scheme", "none"),
		key:              binaryOption("encryption_key"),
		keyID:            binaryOption("encryption_kid"),
		longestFragment:  o.Int("frag_duration", 0, 0, most),
		shortestFragment: o.Int("min_frag_duration", 0, 0, most),
		largestFragment:  o.Int("frag_size", 0, 0, most),
		interleave:       o.Int("frag_interleave", 0, 0, most),
		fragment:         o.Int("fragment_index", 1, 1, most),
		lookahead:        o.Int("ism_lookahead", 0, 0, 255),
		reserved:         o.Int("moov_size", 0, 0, most),
		gamma:            o.Float("mov_gamma", 0, 0, 10),
		scale:            o.Int("movie_timescale", 0, 0, most),
		videoScale:       o.Int("video_track_timescale", 0, 0, most),
		audioProfile:     o.Int("iods_audio_profile", automatic, automatic, 255),
		videoProfile:     o.Int("iods_video_profile", automatic, automatic, 255),
		omitProfiles:     o.Bool("skip_iods", true),
		useEdits:         o.AutoBool("use_editlist"),
		streamIDs:        o.Bool("use_stream_ids_as_track_ids", false),
		producerTime:     o.NamedInt("write_prft", 0, 0, producerPTS, map[string]int{"wallclock": producerClock, "pts": producerPTS}),
		writeTimecodes:   o.AutoBool("write_tmcd"),
	}
	rates := o.AutoBool("write_btrt")
	p.writeRates = rates == 1 || rates == automatic && mode == modeMP4
	return p
}

// complete adds the flags that other options make necessary, and examines the options.
//
// Parameters:
//   - mode: the format.
//   - out: the output. The function can change how the output prevents negative times.
//   - warn: the function that gets messages.
func (p *muxOptions) complete(mode outputMode, out *avformat.Output, warn func(string, ...any)) error {
	if p.flags&hintTracks != 0 {
		return fmt.Errorf("hint tracks for RTP: %w", avutil.ErrUnsupported)
	}
	if p.flags&delayMovie != 0 && mode != modeAVIF {
		p.flags |= emptyMovie
	}
	if p.flags&hybridFragments != 0 && !out.Writer.Seekable() {
		warn("The output is not seekable. The file keeps its fragments, as with the flag frag_keyframe.")
		p.flags = p.flags&^hybridFragments | fragmented
	}
	const starts = fragmentAtKeys | fragmentByCaller | fragmentAlways
	if p.longestFragment != 0 || p.largestFragment != 0 || p.flags&(emptyMovie|starts|hybridFragments) != 0 {
		p.flags |= fragmented
	}
	if p.flags&hybridFragments != 0 && p.flags&fastStart != 0 {
		return errors.New("setting both hybrid_fragmented and faststart is not supported")
	}
	if mode == modeISM {
		p.flags |= emptyMovie | separateFragments | fragmented | negativeOffsets
	}
	if p.flags&dash != 0 {
		p.flags |= fragmented | emptyMovie | baseIsFragment
	}
	if p.flags&cmaf != 0 {
		p.flags |= fragmented | emptyMovie | baseIsFragment | negativeOffsets
	}
	if p.flags&emptyMovie != 0 {
		out.Flags &^= avformat.FlagAutoFilters // The filters can change the header, which is already in the file.
	}
	if p.flags&globalIndex != 0 && p.flags&omitIndex != 0 {
		warn("Global SIDX enabled; Ignoring skip_sidx option")
		p.flags &^= omitIndex
	}
	if p.flags&fastStart != 0 {
		p.reserved = -1
	}
	p.completeEdits(out, warn)
	if p.flags&baseIsFragment != 0 {
		p.flags &^= omitOffset
	}
	if p.interleave != 0 && p.flags&(omitOffset|separateFragments) != 0 {
		return errors.New("sample interleaving in fragments is mutually exclusive with omit_tfhd_offset and separate_moof")
	}
	if !out.Writer.Seekable() && (p.flags&fragmented == 0 || p.lookahead != 0 || mode == modeAVIF) {
		return errors.New("muxer does not support non seekable output")
	}
	if p.flags&fragmented != 0 && p.flags&starts == 0 && p.longestFragment == 0 && p.largestFragment == 0 {
		p.flags |= fragmentAtKeys
	}
	return nil
}

// completeEdits selects if the file has edit lists, which tell when a track starts.
//
// Parameters:
//   - out: the output.
//   - warn: the function that gets messages.
func (p *muxOptions) completeEdits(out *avformat.Output, warn func(string, ...any)) {
	if p.useEdits < 0 {
		p.useEdits = 1
		if p.flags&fragmented != 0 && p.flags&delayMovie == 0 &&
			(out.Avoid == avformat.AvoidAuto || out.Avoid == avformat.AvoidNonZero) {
			p.useEdits = 0 // A shift of the times is better than an edit list in a file with fragments.
		}
	}
	if p.flags&emptyMovie != 0 && p.flags&delayMovie == 0 && p.useEdits != 0 {
		warn("No meaningful edit list will be written when using empty_moov without delay_moov")
	}
	if p.flags&cmaf != 0 && p.useEdits != 0 {
		p.flags &^= negativeOffsets
	}
	if p.useEdits == 0 && out.Avoid == avformat.AvoidAuto && p.flags&negativeOffsets == 0 {
		out.Avoid = avformat.AvoidNonZero
	}
}

// channelMix tells how a mono track belongs to the other audio tracks.
type channelMix uint8

const (
	mixCenter   channelMix = 1 + iota // The track is the center. The other tracks are other channels of the same layout.
	mixSeparate                       // A language has several mono tracks. Their positions are not known.
)

// reference is a box that connects a track with other tracks.
type reference struct {
	name   string
	tracks []uint32
}

// outputTrack is a track of the output. Some tracks have no stream, because the muxer makes them.
type outputTrack struct {
	stream   *avformat.Stream // It is nil for chapters. A track with timecodes has the stream of the video.
	format   *avcodec.Parameters
	mode     outputMode
	tag      uint32
	id       uint32 // The number of the track in the file.
	scale    int64  // The number of time units in a second.
	language uint16
	height   int
	enabled  bool // A player uses the track if the user makes no selection.
	mix      channelMix

	descriptions       [][]byte // The extradata of each sample description.
	description        int      // The index of the present sample description.
	descriptionVersion byte

	samples     []outputSample // The samples in the present fragment, or all samples.
	written     []outputSample // The samples of the fragments before, if the muxer needs them at the end.
	sampleCount int
	chunks      int
	keys        int // The number of key frames.
	offset      int64

	start     int64 // The first decoding time, or avutil.NoTimestamp.
	first     int64 // The difference between the presentation time and the decoding time at the start, or avutil.NoTimestamp.
	duration  int64 // The sum of the durations of the samples.
	end       int64 // The last presentation time, or avutil.NoTimestamp.
	editEnd   int64 // The same, without the packets that a player does not show.
	shift     int64 // The value to add to the decoding times, or avutil.NoTimestamp.
	endExact  bool  // The end time in the present fragment is exact.
	restarted bool  // The next fragment does not continue the fragment before.

	hasOffsets, hasPartialSync, hasDisposable bool

	sampleSize   int  // The size of a sample if it is constant, or zero.
	variableSize bool // The samples are packets with different sizes.

	sources    []*outputTrack // The tracks to which this track refers.
	references []reference

	palette      isom.Palette
	hasPalette   bool
	isAligned    bool   // The rows of raw video have a size that is a multiple of 2 bytes in the file.
	flags        uint32 // The flags of a timecode.
	endsWithGap  bool   // The last sample is an empty subtitle.
	cover        *avcodec.Packet
	dolby        *dolbyInfo
	windowsMedia windowsMediaInfo
	apv          isom.APVRecord
	encryptor    *encryptor
	immersive    *immersiveWriter

	data      []byte // The data of the present fragment.
	flushed   int    // The number of samples whose data is already in the buffer of the muxer.
	defaults  runDefaults
	fragments []fragmentInfo
}

// isCover tells if the track is a picture for the metadata.
func (t *outputTrack) isCover() bool {
	return t.stream != nil && t.stream.Disposition == avformat.DispositionAttachedPicture
}

// isHint tells if the track has instructions for a server.
func (t *outputTrack) isHint() bool { return t.tag == tagHint }

// isCaption tells if the track has closed captions.
func (t *outputTrack) isCaption() bool { return t.tag == tagEIA608 || t.tag == tagEIA708 }

// extradata returns the configuration of the codec in the present sample description.
func (t *outputTrack) extradata() []byte { return t.descriptions[t.description] }

// refer adds a reference to a different track.
//
// Parameters:
//   - name: the purpose of the reference.
//   - id: the number of the other track.
func (t *outputTrack) refer(name string, id uint32) {
	i := slices.IndexFunc(t.references, func(r reference) bool { return r.name == name })
	if i < 0 {
		i = len(t.references)
		t.references = append(t.references, reference{name: name})
	}
	if r := &t.references[i]; !slices.Contains(r.tracks, id) {
		r.tracks = append(r.tracks, id)
	}
}

// muxer writes a file.
type muxer struct {
	muxOptions
	out        *avformat.Output
	mode       outputMode
	encryption *encryptionScheme // It is nil if the file is not encrypted.

	tracks    []*outputTrack // The tracks of the streams, the chapters and the timecodes.
	streams   int            // The number of tracks with streams.
	byStream  []*outputTrack // The track of each stream, or nil.
	chapters  *outputTrack   // The track with the names of the chapters, or nil.
	timecodes int            // The number of timecode tracks that the muxer makes.
	time      uint64         // The creation time in seconds since 1904, or zero.
	perStream bool           // Each stream has its own alternate group.
	numbered  bool           // The tracks have their numbers.

	mediaPosition  int64 // The position of the box with the data of the packets.
	mediaSize      int64
	headerPosition int64 // The position for the header, if the muxer writes it later at the start of the file.
	moviePosition  int64 // The position of the header while the muxer makes it.
	hasMovie       bool  // The header is in the file.

	data            []byte // The data of the packets before the header, or the data of a fragment with mixed tracks.
	converted       []byte // A buffer for the data of a changed packet.
	warnedDurations bool

	pictures pictureState
}

// has tells if an option is active.
//
// Parameters:
//   - flag: the option.
func (m *muxer) has(flag movieFlags) bool { return m.flags&flag != 0 }

// warn makes a message.
//
// Parameters:
//   - format, values: refer to [fmt.Sprintf].
func (m *muxer) warn(format string, values ...any) { m.out.Warn(fmt.Sprintf(format, values...)) }

// newMuxer makes the muxer and selects the format of each track.
//
// Parameters:
//   - mode: the format.
//   - out: the output.
//   - options: the options.
func newMuxer(mode outputMode, out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{muxOptions: readMuxOptions(mode, options), out: out, mode: mode}
	if err := m.complete(mode, out, m.warn); err != nil {
		return nil, err
	}
	if mode == modeAVIF {
		if err := m.checkPictures(); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(m.selectEncryption(), m.makeTracks()); err != nil {
		return nil, err
	}
	m.selectScale()
	for _, s := range out.Streams {
		if t := m.byStream[s.Index]; t != nil {
			if err := m.startTrack(t, s); err != nil {
				return nil, fmt.Errorf("stream %d: %w", s.Index, err)
			}
		}
	}
	if err := m.connectTracks(); err != nil {
		return nil, err
	}
	m.enableTracks()
	if mode == modeAVIF {
		return &pictureMuxer{m}, nil
	}
	return m, nil
}

// timedID3 is a codec for metadata with a time. Its packets are not in a track.
const timedID3 avcodec.ID = "timed_id3"

// makeTracks makes the tracks of the streams. All streams of immersive audio have one track.
func (m *muxer) makeTracks() error {
	m.byStream = make([]*outputTrack, len(m.out.Streams))
	add := func(s *avformat.Stream) *outputTrack {
		t := &outputTrack{stream: s, format: &s.Parameters, mode: m.mode, descriptions: [][]byte{nil}}
		m.tracks = append(m.tracks, t)
		return t
	}
	if err := m.makeImmersiveTrack(add); err != nil {
		return err
	}
	for _, s := range m.out.Streams {
		if s.ID != timedID3 && m.byStream[s.Index] == nil {
			m.byStream[s.Index] = add(s)
		} else if s.ID == timedID3 && s.TimeBase.Num != 1 {
			return fmt.Errorf("the time base %v of timed ID3 metadata is not correct", s.TimeBase)
		}
	}
	m.streams = len(m.tracks)
	return m.countTimecodes()
}

// selectScale selects the number of time units in a second for the movie.
func (m *muxer) selectScale() {
	const least = 1000
	if m.scale != 0 {
		return
	}
	common := int64(1) // The least common multiple of the time scales, or zero if it is too large.
	for _, s := range m.out.Streams {
		if den := int64(s.TimeBase.Den); m.byStream[s.Index] != nil && common != 0 {
			if common = common / avutil.GCD(common, den) * den; common >= math.MaxInt32 {
				common = 0
			}
		}
	}
	m.scale = int(max(common, least))
}

// startTrack selects the format of a track.
//
// Parameters:
//   - t: the track.
//   - s: its stream.
func (m *muxer) startTrack(t *outputTrack, s *avformat.Stream) (err error) {
	language, ok := s.Metadata.Get("language")
	if !ok {
		language = "und"
	}
	if t.language, ok = isom.LanguageCode(language, m.mode != modeMOV); !ok {
		t.language = math.MaxInt16
	}
	if t.tag == 0 {
		t.tag = m.selectTag(t)
	}
	if t.tag == 0 {
		return tagError(s)
	}
	t.start, t.first, t.end, t.shift = avutil.NoTimestamp, avutil.NoTimestamp, avutil.NoTimestamp, avutil.NoTimestamp
	t.scale = int64(s.TimeBase.Den)
	switch s.Type {
	case avcodec.Video:
		err = m.startVideo(t)
	case avcodec.Audio:
		err = m.startAudio(t, s)
	case avcodec.Subtitle:
		err = m.startSubtitle(t)
	case avcodec.Data:
		if len(s.Extradata) >= 8 && t.tag == tagTimecode {
			t.flags = uint32(s.Extradata[4])<<24 | uint32(s.Extradata[5])<<16 | uint32(s.Extradata[6])<<8 | uint32(s.Extradata[7])
		}
	default:
		t.scale = int64(m.scale)
	}
	if err != nil {
		return err
	}
	if t.height == 0 {
		t.height = s.Height
	}
	if m.mode == modeISM && (s.Type != avcodec.Video || m.videoScale == 0) {
		t.scale = 10000000 // The specification recommends this value.
	}
	s.SetTimeBase(64, 1, t.scale)
	// A file cannot tell that a text is encrypted. FFmpeg encrypts it, and then no program can read it.
	if m.encryption != nil && (s.Type == avcodec.Video || s.Type == avcodec.Audio) {
		t.encryptor, err = m.encryption.newEncryptor(t.format.ID, m.out.BitExact)
	}
	return err
}

// startVideo selects the format of a video track.
//
// Parameters:
//   - t: the track.
func (m *muxer) startVideo(t *outputTrack) error {
	f := t.format
	switch tag := tagText(t.tag); tag {
	case "mx3p", "mx3n", "mx4p", "mx4n", "mx5p", "mx5n":
		if f.Width != 720 || f.Height != 608 && f.Height != 512 {
			return errors.New("D-10/IMX must use 720x608 or 720x512 video resolution")
		}
		if t.height = 576; tag[3] == 'n' {
			t.height = 486
		}
	}
	if m.videoScale != 0 {
		t.scale = int64(m.videoScale)
		if m.mode == modeISM && m.videoScale != 10000000 {
			m.warn("Warning: some tools, like mp4split, assume a timescale of 10000000 for ISMV.")
		}
	}
	for m.videoScale == 0 && t.scale < 10000 {
		t.scale *= 2
	}
	if f.Width > math.MaxUint16 || f.Height > math.MaxUint16 {
		return fmt.Errorf("resolution %dx%d too large for mov/mp4", f.Width, f.Height)
	}
	if m.mode == modeMOV && t.scale > 100000 {
		m.warn("WARNING codec timebase is very high. If duration is too long,\n" +
			"file may not be playable by quicktime. Specify a shorter timebase\nor choose different container.")
	}
	if m.mode == modeMOV && f.ID == avcodec.RawVideo && t.tag == tagRaw {
		t.isAligned = f.PixelFormat == avutil.PixelNone && f.BitsPerCodedSample == 1 ||
			slices.Contains([]avutil.PixelFormat{
				avutil.PixelFormatRGB24, avutil.PixelFormatBGR24, avutil.PixelFormatPAL8, avutil.PixelFormatGRAY8,
				avutil.PixelFormatMONOWHITE, avutil.PixelFormatMONOBLACK,
			}, f.PixelFormat)
	}
	switch {
	case f.ID == avcodec.VP9 && m.mode != modeMP4:
		return fmt.Errorf("%s only supported in MP4", f.ID)
	case f.ID == avcodec.AV1 && m.mode&(modeMP4|modeAVIF) == 0:
		return fmt.Errorf("%s only supported in MP4 and AVIF", f.ID)
	case f.ID == avcodec.VP8:
		return fmt.Errorf("VP8 muxing is currently not supported: %w", avutil.ErrUnsupported)
	}
	return nil
}

// startAudio selects the format of an audio track.
//
// Parameters:
//   - t: the track.
//   - s: the stream.
func (m *muxer) startAudio(t *outputTrack, s *avformat.Stream) error {
	bits := s.ID.BitsPerSample()
	t.scale = int64(s.SampleRate)
	switch {
	case s.FrameSize == 0 && bits == 0:
		m.warn("track %d: codec frame size is not set", s.Index)
		t.variableSize = true
	case s.ID == "adpcm_ms" || s.ID == "adpcm_ima_wav" || s.ID == "ilbc":
		if t.sampleSize = s.BlockAlign; t.sampleSize == 0 {
			return errors.New("codec block align is not set for adpcm")
		}
	case s.FrameSize > 1:
		t.variableSize = true
	default:
		t.sampleSize = bits / 8 * s.Layout.Channels
	}
	if s.ID == "ilbc" || s.ID == "adpcm_ima_qt" {
		t.variableSize = true
	}
	if m.mode != modeMOV && t.format.ID == avcodec.MP3 && t.scale < 16000 {
		if m.out.Strict >= avutil.ComplianceNormal {
			return fmt.Errorf("muxing mp3 at %dhz is not standard, to mux anyway set strict to -1", s.SampleRate)
		}
		m.warn("track %d: muxing mp3 at %dhz is not standard in MP4", s.Index, s.SampleRate)
	}
	switch id := t.format.ID; id {
	case avcodec.FLAC, "truehd", avcodec.Opus:
		if m.mode != modeMP4 {
			return fmt.Errorf("%s only supported in MP4", id)
		}
		if id == "truehd" && m.out.Strict > avutil.ComplianceExperimental {
			return fmt.Errorf("%s in MP4 support is experimental, add '-strict -2' if you want to use it", id)
		}
	}
	return nil
}

// startSubtitle examines the format of a subtitle track.
//
// Parameters:
//   - t: the track.
func (m *muxer) startSubtitle(t *outputTrack) error {
	const fromEncoder = "lavc-ttmlenc"
	switch {
	case t.format.ID != "ttml":
		return nil
	case len(t.format.Extradata) >= len(fromEncoder) && string(t.format.Extradata[:len(fromEncoder)]) == fromEncoder:
		return fmt.Errorf("TTML packets that are not complete documents: %w", avutil.ErrUnsupported)
	case t.mode != modeISM && t.format.Tag == tagTTMLISM && m.out.Strict > avutil.ComplianceUnofficial:
		return errors.New("ISMV style TTML support with the 'dfxp' tag in non-ISMV formats is not officially supported. " +
			"Add '-strict unofficial' if you want to use it")
	}
	return nil
}

// connectTracks reads the groups of streams that describe which tracks belong together.
func (m *muxer) connectTracks() error {
	for _, g := range m.out.Groups {
		if slices.ContainsFunc(g.Entries, func(e avformat.GroupEntry) bool { return e.Stream == nil }) {
			return fmt.Errorf("the stream group %d contains a group", g.Code)
		}
		switch p := g.Parameters.(type) {
		case *avformat.LayeredVideo:
			if p.Kind != avformat.LayerLCEVC {
				continue
			}
			if len(g.Entries) != 2 || p.Enhancement > 1 {
				return errors.New("exactly two streams are supported for stream groups of type LCEVC")
			}
			s := g.Entries[p.Enhancement].Stream
			t := m.byStream[s.Index]
			if s.ID != "lcevc" {
				return fmt.Errorf("stream %d is not an LCEVC stream", s.Index)
			}
			t.sources = []*outputTrack{m.byStream[g.Entries[1-p.Enhancement].Stream.Index]}
			t.format.Width, t.format.Height, t.height = p.Width, p.Height, p.Height
		case *avformat.TrackReference:
			if p.Metadata >= len(g.Entries) || m.byStream[g.Entries[p.Metadata].Stream.Index] == nil {
				return errors.New("a stream group for metadata is not correct")
			}
			t := m.byStream[g.Entries[p.Metadata].Stream.Index]
			for i, e := range g.Entries {
				if source := m.byStream[e.Stream.Index]; i != p.Metadata && source != nil {
					t.sources = append(t.sources, source)
				}
			}
		}
	}
	for _, t := range m.tracks[:m.streams] {
		if t.format.Tag == tagTimecode && len(t.sources) == 0 {
			t.sources = []*outputTrack{m.tracks[0]}
		}
	}
	return nil
}

// enableTracks selects the tracks that a player uses. QuickTime does not play a track that is not enabled. Thus a minimum of
// one track of each type is enabled.
func (m *muxer) enableTracks() {
	for _, kind := range []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle, avcodec.Data} {
		var first *outputTrack
		count := 0
		for _, t := range m.tracks[:m.streams] {
			if t.stream.Type != kind || t.isCover() {
				continue
			}
			if first == nil {
				first = t
			}
			if t.stream.Disposition&avformat.DispositionDefault != 0 {
				t.enabled = true
				count++
			}
		}
		switch {
		case kind == avcodec.Data:
		case count > 1:
			m.perStream = true
		case count == 0 && first != nil:
			first.enabled = true
		}
	}
}

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	switch {
	case s.ID == "aac" && isADTS(p.Data):
		return true, m.out.AddFilter(s, "aac_adtstoasc", nil)
	case s.ID == avcodec.VP9:
		return true, m.out.AddFilter(s, "vp9_superframe", nil)
	}
	return true, nil
}

// isADTS tells if a packet of AAC has the header for a stream without a container.
//
// Parameters:
//   - data: the packet.
func isADTS(data []byte) bool { return len(data) > 2 && data[0] == 0xFF && data[1]&0xF0 == 0xF0 }

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	for _, t := range m.tracks[:m.streams] {
		if data := t.stream.Extradata; len(data) > 0 {
			switch {
			case t.stream.ID == avcodec.DVDSubtitle:
				t.readDVDSubtitle(data)
			case !isAVCIntra(t.tag) && t.stream.ID != "dnxhd":
				t.descriptions[t.description] = slices.Clone(data)
			}
		}
	}
	m.mixTracks()
	w := m.out.Writer
	if !m.has(delayMovie) || m.has(hybridFragments) {
		if err := m.writeIdentification(); err != nil {
			return err
		}
	}
	if m.reserved != 0 {
		m.headerPosition = w.Tell()
		w.Zeros(m.reserved)
	}
	if err := m.startMedia(); err != nil {
		return err
	}
	m.readCreationTime()
	if m.mode&(modeMP4|modeMOV|modeIPod) != 0 && len(m.out.Chapters) > 0 {
		if err := m.makeChapterTrack(); err != nil {
			return err
		}
	}
	if err := m.makeTimecodeTracks(); err != nil {
		return err
	}
	if m.has(liveSmooth) {
		m.writeManifest()
	}
	if m.has(emptyMovie) && !m.has(delayMovie) {
		if err := m.writeMovie(); err != nil {
			return err
		}
		m.hasMovie = true
		if m.has(globalIndex) {
			m.headerPosition = w.Tell()
		}
	}
	return w.Err()
}

// startMedia writes the start of the box with the data of the packets.
func (m *muxer) startMedia() error {
	w := m.out.Writer
	space := "free" // A box that can become the header of a larger box.
	if m.mode == modeMOV {
		space = "wide"
	}
	if m.has(fragmented) && !m.has(hybridFragments) || m.mode == modeAVIF {
		return nil
	}
	if m.has(fastStart) {
		m.headerPosition = w.Tell()
	}
	w.Big32(8)
	w.WriteString(space)
	m.mediaPosition = w.Tell()
	w.Big32(0)
	if !m.has(hybridFragments) {
		w.WriteString("mdat")
		return nil
	}
	// At the end, this box becomes the box with the data. Then it hides the first header and all fragments. It contains the
	// type of the file, so that a program can still get the file with fragments from it.
	w.WriteString(space)
	if err := m.writeIdentification(); err != nil {
		return err
	}
	end := w.Tell()
	w.SeekTo(m.mediaPosition)
	w.Big32(uint32(end - m.mediaPosition))
	w.SeekTo(end)
	return nil
}

// mixTracks finds the mono tracks that belong together.
func (m *muxer) mixTracks() {
	mono := avutil.DefaultLayout(1).String()
	isMono := func(t *outputTrack) bool { return t.format.Layout.String() == mono }
	for _, t := range m.tracks[:m.streams] {
		if t.stream.Type != avcodec.Audio || !isMono(t) {
			continue
		}
		others, separate := 0, false
		for _, other := range m.tracks[:m.streams] {
			switch {
			case other == t || other.stream.Type != avcodec.Audio:
			case isMono(other):
				others = math.MinInt32
				separate = separate || other.language == t.language && other.tag == t.tag
			case other.format.Layout.Channels != 1:
				others = math.MinInt32
			default:
				others++
			}
		}
		if separate {
			t.mix = mixSeparate
		} else if others > 0 {
			t.mix = mixCenter
		}
	}
}

// readCreationTime reads the creation time from the metadata.
func (m *muxer) readCreationTime() {
	const key = "creation_time"
	text, found := m.out.Metadata.Get(key)
	if !found {
		return
	}
	date, err := avutil.ParseDate(text)
	if err != nil {
		m.warn("Failed to parse %s %s", key, text)
		return
	}
	if seconds := date.Unix(); seconds != 0 {
		m.time = uint64(seconds + epoch)
	}
}

// finishTracks writes the last samples of the tracks.
func (m *muxer) finishTracks() error {
	for _, t := range m.tracks {
		if t.format.ID == avcodec.MovText && !t.endsWithGap {
			if err := m.endSubtitle(t, t.duration); err != nil {
				return err
			}
		}
	}
	for _, t := range m.tracks {
		if d := t.dolby; t.format.ID == avcodec.EAC3 && d != nil && d.pending != nil && len(d.pending.Data) > 0 {
			d.ended = true
			if err := m.writeSample(t, d.pending.Take()); err != nil {
				return err
			}
		}
	}
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if err := m.finishTracks(); err != nil {
		return err
	}
	if m.has(fragmented) && !m.has(hybridFragments) {
		return m.finishFragments()
	}
	// A program can add the chapters while it writes the packets.
	if m.chapters == nil && !m.has(fragmented) && m.mode&(modeMP4|modeMOV|modeIPod) != 0 && len(m.out.Chapters) > 0 {
		if err := m.makeChapterTrack(); err != nil {
			return err
		}
	}
	w := m.out.Writer
	if m.has(hybridFragments) {
		if err := m.joinFragments(); err != nil {
			return err
		}
	}
	position := w.Tell()
	if !m.has(hybridFragments) {
		m.writeMediaSize()
		w.SeekTo(position)
	}
	var err error
	switch {
	case m.has(fastStart):
		err = m.writeMovieFirst()
	case m.reserved > 0:
		err = m.writeReservedMovie()
		w.SeekTo(position)
	default:
		err = m.writeMovie()
	}
	if err != nil {
		return err
	}
	if m.has(hybridFragments) {
		end := w.Tell()
		m.writeMediaSize() // If the program stops before this, the file is still a correct file with fragments.
		w.SeekTo(end)
	}
	return w.Err()
}

// writeMovieFirst puts the header at the start of the file. The data of the packets moves.
func (m *muxer) writeMovieFirst() error {
	w := m.out.Writer
	m.moviePosition = m.headerPosition
	movie, err := m.placeMovie()
	if err != nil {
		return err
	}
	if err := w.MakeSpace(m.headerPosition, int64(len(movie))); err != nil {
		return err
	}
	w.SeekTo(m.headerPosition)
	w.Write(movie)
	return w.Err()
}

// writeReservedMovie writes the header into the space for it at the start of the file.
func (m *muxer) writeReservedMovie() error {
	w := m.out.Writer
	w.SeekTo(m.headerPosition)
	if err := m.writeMovie(); err != nil {
		return err
	}
	left := int64(m.reserved) - (w.Tell() - m.headerPosition)
	if left < 8 {
		return fmt.Errorf("reserved_moov_size is too small, needed %d additional", 8-left)
	}
	w.Big32(uint32(left))
	w.WriteString("free")
	w.Zeros(int(left - 8))
	return w.Err()
}

// writeMediaSize writes the size of the box with the data of the packets.
func (m *muxer) writeMediaSize() {
	w := m.out.Writer
	if m.mediaSize+8 <= math.MaxUint32 {
		w.SeekTo(m.mediaPosition)
		w.Big32(uint32(m.mediaSize + 8))
		w.WriteString("mdat")
		return
	}
	// The box before it has the space for the long size.
	w.SeekTo(m.mediaPosition - 8)
	w.Big32(1)
	w.WriteString("mdat")
	w.Big64(uint64(m.mediaSize + 16))
}
