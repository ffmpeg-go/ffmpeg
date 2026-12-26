// Tracks of MP4 and QuickTime files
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

// Ported to Go from libavformat/mov.c and libavformat/isom.h in FFmpeg 9.1.

package mov

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/dv"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// durationRun gives the duration of some samples that follow each other.
type durationRun struct{ count, duration uint32 }

// offsetRun gives the difference between the two times of some samples that follow each other.
type offsetRun struct {
	count  uint32
	offset int32
}

// sampleTime gives the times of one sample.
type sampleTime struct {
	duration uint32
	offset   int32 // The difference between the presentation time and the decoding time.
}

// chunkRun describes some chunks that follow each other. A chunk is a group of samples without other data between them.
type chunkRun struct {
	first       int // The number of the first chunk. The numbers start at 1.
	samples     int // The number of samples in each chunk.
	description int // The number of the sample description. The numbers start at 1.
}

// edit is one part of the media on the time line of the file.
type edit struct {
	duration int64 // In the time base of the file.
	time     int64 // The start in the media, or -1 if this part has no media.
	rate     float32
}

// groupRun gives the number of the group for some samples that follow each other.
type groupRun struct{ count, group uint32 }

// dataReference is a different file that contains the samples of a track.
type dataReference struct {
	path, directory string
	volume, name    string
	up, down        int16 // The number of levels from the alias to the common directory, and from there to the file.
}

// trackReference is a list of tracks to which a track refers.
type trackReference struct {
	kind   string
	tracks []uint32
}

// track is the state of one stream. The fields that only the header needs are in the type sampleTables.
type track struct {
	stream *avformat.Stream
	reader *avformat.Reader // The file that contains the samples. It is nil if the program cannot read this file.
	id     int              // The number of the track in the file.
	sampleTables

	format     string // The code of the sample description.
	timeScale  int    // The number of time units in one second.
	timeOffset int64  // The first presentation time from the edit list.
	dtsShift   int64  // The value that makes all presentation times later than the decoding times.

	times        []sampleTime // One element for each sample in the index.
	hasDurations bool         // The file gives the durations of the samples.
	hasOffsets   bool         // The file gives the presentation times.

	minimumPTS int64         // The smallest presentation time that the edit list shows.
	ranges     []sampleRange // The numbers of the samples in the file. It is nil if the edit list did not change the index.
	sample     int           // The position of the next sample in the index.

	dependencies []byte // One element for each sample.
	chunkCount   int
	runIndex     int // The position of the next sample in the table of the chunks.
	runSample    int
	extradata    [][]byte // One element for each sample description.
	description  int      // The position of the present sample description.
	onlyFormat   int      // The program reads only the samples with this sample description. It reads all if this is -1.
	reference    int      // The number of the external file.
	references   []dataReference
	trackLinks   []trackReference
	openKeys     []sampleRange // The key frames after which some frames need the frames before.
	leadOffsets  []int32
	shortest     uint32 // The smallest duration of a sample.
	endTime      int64  // The time after the last fragment.
	dataSize     int64
	countedTime  int64
	counted      int
	segmentIndex bool // The file has an index of the fragments of this track.

	width, height   int // The size on the display.
	aspect          avutil.Rational
	palette         []byte // It is not nil until the first packet has it.
	timecodeFlags   uint32
	timecodeFrames  uint8 // The number of frames in one second of the timecode.
	audioID         int16 // The type of the compression in the sample description.
	matrix          *avcodec.DisplayMatrix
	stereo          *avcodec.Stereo3D
	spherical       *avcodec.Spherical
	mastering       *avcodec.MasteringDisplay
	light           *avcodec.ContentLight
	ambient         *avcodec.AmbientViewing
	bytesPerFrame   uint32
	samplesPerFrame uint32

	protection protection
	cassette   *dv.Splitter    // It is nil if the samples are not DV frames that contain the sound.
	immersive  *immersiveTrack // It is nil if the track does not have immersive audio.
}

// sampleTables contains the tables of the header that are not necessary after the program made the index.
type sampleTables struct {
	chunks           []int64
	runs             []chunkRun
	durations        []durationRun
	offsets          []offsetRun
	edits            []edit
	sampleSize       uint32 // The size from the sample description, or from the table.
	fixedSize        uint32 // The size of all samples from the table, or zero.
	sampleCount      uint32
	sizes            []uint32
	keysMissing      bool // The file has a table of the key frames, but it is empty.
	keys             []int32
	partialKeys      []uint32
	randomGroups     []groupRun
	syncGroups       []groupRun
	syncTypes        []byte // The types of the NAL units for each group of key frames.
	version          int    // The version of the table with the sample descriptions.
	descriptionCount int
}

// newTrack adds the state for a stream that the demuxer added.
//
// Parameters:
//   - s: the stream.
func (d *demuxer) newTrack(s *avformat.Stream) *track {
	t := &track{stream: s, id: s.Code, onlyFormat: 0}
	d.tracks = append(d.tracks, t)
	return t
}

// last returns the track that the file describes at present. It is nil if there is no track.
func (d *demuxer) last() *track {
	if len(d.tracks) == 0 {
		return nil
	}
	return d.tracks[len(d.tracks)-1]
}

// described returns the track that the file describes at present. It is nil if there is none. The track of a still picture is not
// always the last one.
func (d *demuxer) described() *track {
	switch {
	case d.pictures.edited != nil:
		return d.pictures.edited.track
	case len(d.tracks) == 0 || d.pictures.editing:
		return nil
	case d.present < 0:
		d.warn("Sample description atom outside TRAK")
		return nil
	}
	return d.last()
}

// link adds a track to the references of a type.
//
// Parameters:
//   - kind: the type.
//   - id: the number of the track.
func (t *track) link(kind string, id uint32) {
	i := slices.IndexFunc(t.trackLinks, func(r trackReference) bool { return r.kind == kind })
	if i < 0 {
		i = len(t.trackLinks)
		t.trackLinks = append(t.trackLinks, trackReference{kind: kind})
	}
	if r := &t.trackLinks[i]; !slices.Contains(r.tracks, id) {
		r.tracks = append(r.tracks, id)
	}
}

// links returns the references of a type.
//
// Parameters:
//   - kind: the type.
func (t *track) links(kind string) []uint32 {
	for _, r := range t.trackLinks {
		if r.kind == kind {
			return r.tracks
		}
	}
	return nil
}

// readTrack reads a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTrack(a atom) error {
	s := d.in.AddStream(avcodec.Parameters{Type: avcodec.Data}, avutil.Rational{})
	s.Code = -1
	t := d.newTrack(s)
	d.present = len(d.tracks) - 1
	if err := d.readAtoms(a); err != nil {
		return err
	}
	d.present = -1

	// A table of chunks without chunks is not correct, but it does no damage if there are also no samples.
	if len(t.chunks) == 0 && len(t.durations) == 0 {
		t.runs = nil
	}
	if missing, contradiction := t.check(); missing {
		d.warn("stream %d, missing mandatory atoms, broken header", s.Index)
		return nil
	} else if contradiction {
		return damaged("stream %d, contradictionary STSC and STCO", s.Index)
	}
	d.fixTimeScale(t)
	s.SetTimeBase(64, 1, int64(t.timeScale))

	// The tables are empty in the header of a file with fragments. Then the full edit lists cannot operate.
	if len(t.durations) == 0 && d.fullEdits {
		d.fullEdits, d.simpleEdits = false, true
	}
	d.buildIndex(t)
	t.updateDurations()
	if t.immersive != nil {
		t.immersive.shareIndex()
	}
	d.openReference(t)

	if s.Type == avcodec.Video {
		t.finishVideo()
	}
	switch s.ID {
	case avcodec.H261, avcodec.H263, avcodec.MPEG4:
		if _, err := avcodec.FindDecoder(s.ID); err == nil {
			s.Width, s.Height = 0, 0 // The decoder finds the size.
		}
	case avcodec.MP3:
		// If the duration of the packets changes, a packet can contain several frames.
		if t.timeScale == s.SampleRate && !t.constantRate(len(t.times)) {
			s.Parsing = avformat.ParseFull
		}
	}
	t.sampleTables = sampleTables{sampleSize: t.sampleSize, descriptionCount: t.descriptionCount, runs: t.runs}
	return nil
}

// check examines if the tables of a track agree.
func (t *track) check() (missing, contradiction bool) {
	sized := t.sampleSize != 0
	if len(t.chunks) != 0 && (len(t.durations) == 0 || len(t.runs) == 0 || !sized && t.sampleCount == 0) ||
		t.sampleCount != 0 && (len(t.chunks) == 0 || !sized && t.sizes == nil) {
		return true, false
	}
	return false, len(t.runs) != 0 && t.runs[len(t.runs)-1].first > len(t.chunks)
}

// fixTimeScale sets a correct time scale if the track does not have it.
//
// Parameters:
//   - t: the track.
func (d *demuxer) fixTimeScale(t *track) {
	if t.timeScale <= 0 {
		d.warn("stream %d, timescale not set", t.stream.Index)
		t.timeScale = max(d.timeScale, 1)
	}
}

// constantRate tells if some samples have the same duration.
//
// Parameters:
//   - count: the number of elements in the table of the times to examine.
func (t *track) constantRate(count int) bool {
	if len(t.durations) == 0 {
		return true
	}
	for i := 1; i < count; i++ {
		if t.times[i].duration != t.times[0].duration {
			return false
		}
	}
	return true
}

// finishVideo finds the shape of the pixels and the frame rate.
func (t *track) finishVideo() {
	s := t.stream
	if t.aspect.Num > 0 && t.aspect.Den > 0 {
		s.Aspect, _ = avutil.Reduce(int64(t.aspect.Num), int64(t.aspect.Den), math.MaxInt32)
	}
	if s.Aspect.Num == 0 && s.Width != 0 && s.Height != 0 && t.width != 0 && t.height != 0 &&
		(s.Width != t.width || s.Height != t.height) {
		s.Aspect, _ = avutil.Reduce(int64(s.Height)*int64(t.width), int64(s.Width)*int64(t.height), math.MaxInt32)
	}
	if len(t.durations) != 0 && len(t.times) != 0 && t.constantRate(len(t.times)-1) {
		s.BaseRate, _ = avutil.Reduce(int64(t.timeScale), int64(t.times[0].duration), math.MaxInt32)
	}
}
