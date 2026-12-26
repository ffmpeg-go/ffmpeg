// MP4 and QuickTime demuxer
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

// Package mov contains the demuxer for MP4 and QuickTime files.
package mov

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "mov,mp4,m4a,3gp,3g2,mj2", LongName: "QuickTime / MOV",
			Extensions: []string{
				"mov", "mp4", "m4a", "3gp", "3g2", "mj2", "psp", "m4v", "m4b", "ism", "ismv", "isma", "f4v", "avif", "heic", "heif",
			},
			Options: []string{
				"use_absolute_path", "seek_streams_individually", "ignore_editlist", "advanced_editlist", "ignore_chapters",
				"use_mfra_for", "use_tfdt", "export_all", "export_xmp", "activation_bytes", "audible_key", "audible_iv",
				"audible_fixed_key", "decryption_key", "decryption_keys", "enable_drefs", "max_stts_delta", "interleaved_read",
			},
		},
		Probe: probe, NoByteSeek: true, SeekToPTS: true, ShowCodes: true, TrustTimes: true, Open: open,
	})
}

// accessTimes tells how to use the times in the index at the end of the file.
type accessTimes int

const (
	timesAutomatic accessTimes = -1 // Do not use them.
	timesDTS       accessTimes = 1  // They are decoding times.
	timesPTS       accessTimes = 2  // They are presentation times.
)

// options contains the private options of the demuxer.
type options struct {
	absolutePaths   bool
	seekTogether    bool // Use the same position in the file for all streams after a seek.
	ignoreEdits     bool
	ignoreChapters  bool
	accessTimes     accessTimes
	fragmentTime    bool // Prefer the times in the fragments to the times in the index of the segments.
	exportAll       bool
	exportXMP       bool
	externalFiles   bool
	longestDuration uint32
	interleaved     bool
	keys            keyOptions
}

// demuxer reads MP4 and QuickTime files.
type demuxer struct {
	in      *avformat.Input
	r       *avformat.Reader // It reads the atoms. This is usually the file, but the header can be compressed.
	options options

	// This is the state while the program reads atoms.
	depth      int      // The number of atoms that contain the present atom.
	present    int      // The number of the track that the program reads, or none.
	retried    bool     // The program did not find a header, and it also searches in empty atoms.
	keyed      bool     // The metadata uses a list of keys.
	keys       []string // The keys of the metadata. The first element is empty.
	foundMovie bool     // The program found the header.
	foundData  bool     // The program found the samples.
	nextRoot   int64    // The position of the next atom that is not in a different atom, or zero.
	restarted  bool     // The resource contains different data from its start.

	hasCassette   bool     // A track has DV frames that contain the sound.
	tracks        []*track // A track with immersive audio has several streams.
	iso           bool     // The file is an MP4 file, and not a QuickTime file.
	quickTime     bool     // An MP4 file is also compatible with QuickTime.
	timeScale     int
	duration      int64
	matrix        avcodec.DisplayMatrix
	itunes        bool
	handBrake     int // The version of the program HandBrake, or zero.
	chapterTracks []uint32
	bitRates      []int64 // The bit rates of the streams from a manifest.
	fullEdits     bool    // Change the lists of samples as the edit lists tell.
	simpleEdits   bool    // The file has fragments, thus fullEdits is false.
	external      []avformat.Resource

	fragments      fragmentIndex
	fragment       fragment
	defaults       []fragmentDefaults
	searchedAccess bool  // The program searched for the index at the end of the file.
	accessSize     int64 // The size of this index, or none if it is not known.

	audible  audibleCipher
	pictures pictures
}

// open implements the function Open of the descriptor.
func open(in *avformat.Input, o *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, r: in.Reader, present: none, accessSize: none, pictures: pictures{primary: none}}
	d.fragments.current = none
	d.fullEdits = o.Bool("advanced_editlist", true)
	d.options = options{
		absolutePaths:  o.Bool("use_absolute_path", false),
		seekTogether:   !o.Bool("seek_streams_individually", true),
		ignoreEdits:    o.Bool("ignore_editlist", false),
		ignoreChapters: o.Bool("ignore_chapters", false),
		accessTimes: avutil.Choice(o, "use_mfra_for", timesAutomatic,
			map[string]accessTimes{"auto": timesAutomatic, "dts": timesDTS, "pts": timesPTS}),
		fragmentTime:    o.Bool("use_tfdt", true),
		exportAll:       o.Bool("export_all", false),
		exportXMP:       o.Bool("export_xmp", false),
		externalFiles:   o.Bool("enable_drefs", false),
		longestDuration: uint32(o.Int("max_stts_delta", math.MaxUint32-48000*10, 0, math.MaxUint32)),
		interleaved:     o.Bool("interleaved_read", true),
		keys:            readKeyOptions(o),
	}
	if err := o.Err(); err != nil {
		return nil, err
	}
	if err := d.readHeader(); err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}

// Close closes the external files of the tracks.
func (d *demuxer) Close() (err error) {
	for _, resource := range d.external {
		err = errors.Join(err, resource.Close())
	}
	d.external = nil
	return err
}

// readHeader reads all atoms before the first sample, and completes the streams.
func (d *demuxer) readHeader() error {
	r := d.r
	size := int64(math.MaxInt64)
	if r.Seekable() {
		size = r.Size()
	}
	for {
		if d.retried {
			if err := r.SeekTo(0); err != nil {
				return err
			}
		}
		if err := d.readAtoms(atom{root, size}); err != nil {
			return err
		}
		if !r.Seekable() || d.foundMovie || d.retried || d.pictures.foundLocations && d.pictures.foundTypes {
			break
		}
		d.retried = true
	}
	if !d.foundMovie && !d.pictures.foundLocations && !d.pictures.foundTypes {
		return damaged("moov atom not found")
	}
	if d.pictures.foundLocations && d.pictures.foundTypes {
		if err := d.addPictures(); err != nil {
			return err
		}
	}
	d.pictures.foundLocations, d.pictures.foundTypes = true, true // Do not read these atoms again while the program reads packets.

	if r.Seekable() {
		if !d.options.ignoreChapters {
			d.readChapters()
		}
		for _, t := range d.tracks {
			switch t.stream.Tag {
			case timecodeTag:
				d.readTimecode(t)
			case cameraTag:
				d.readCameraTimecode(t)
			}
		}
	}
	d.shareTimecodes()
	if err := d.addGroups(); err != nil {
		return err
	}
	for _, t := range d.tracks {
		if err := d.finishTrack(t); err != nil {
			return err
		}
	}
	d.addStreamBitRates()
	d.in.GuessBaseRates()
	for _, t := range d.tracks {
		if t.stream.Type == avcodec.Audio {
			replaygain.FromMetadata(&d.in.Metadata).Export(&t.stream.Parameters)
		}
		t.addSideData()
	}
	d.separateCodes()
	for i := range d.fragments.items {
		if item := &d.fragments.items[i]; item.position <= d.fragment.position {
			item.read = true
		}
	}
	return nil
}

// finishTrack completes the properties of a stream after the header.
//
// Parameters:
//   - t: the track.
func (d *demuxer) finishTrack(t *track) error {
	s := t.stream
	d.fixTimeScale(t)

	// The first sample can use a different description than the first one.
	if len(t.runs) != 0 && t.extradata != nil {
		if first := t.runs[0].description; first > 1 && first <= t.descriptionCount {
			t.description = first - 1
			s.Extradata = t.extradataAt(t.description)
		}
	}
	switch s.Type {
	case avcodec.Audio:
		if s.ID == avcodec.AAC {
			t.skipSamples(s.InitialPadding)
		}
	case avcodec.Video:
		if t.counted > 0 && t.countedTime > 0 {
			s.AverageRate, _ = avutil.Reduce(int64(t.timeScale)*int64(t.counted), t.countedTime, math.MaxInt32)
		}
	case avcodec.Subtitle:
		if s.Width <= 0 || s.Height <= 0 {
			s.Width, s.Height = t.width, t.height
		}
		if s.ID == avcodec.DVDSubtitle && len(s.Extradata) == dvdPaletteSize {
			s.Extradata = dvdPaletteText(s.Extradata)
		}
	}
	// Old versions of HandBrake do not put one MP3 frame in each packet.
	if d.handBrake != 0 && d.handBrake <= 10002 && s.ID == avcodec.MP3 {
		s.Parsing = avformat.ParseFull
	}
	if (d.defaults != nil || d.options.accessTimes != timesAutomatic) && t.countedTime > 0 {
		rate := avutil.Rescale(t.dataSize, int64(t.timeScale)*8, t.countedTime, avutil.RoundNearest)
		if rate == math.MinInt64 {
			d.warn("Overflow during bit rate calculation %d * 8 * %d", t.dataSize, t.timeScale)
			if d.in.Detection&avformat.DetectExplode != 0 {
				return damaged("the bit rate is too large")
			}
			rate = 0
		}
		for _, stream := range t.streams() {
			stream.BitRate = rate
		}
	}
	return nil
}

// addSideData gives the properties of the picture to the stream.
func (t *track) addSideData() {
	s := t.stream
	if s.Type != avcodec.Video {
		return
	}
	addSide(s, avcodec.SideDisplayMatrix, t.matrix)
	addSide(s, avcodec.SideStereo3D, t.stereo)
	addSide(s, avcodec.SideSpherical, t.spherical)
	addSide(s, avcodec.SideMasteringDisplay, t.mastering)
	addSide(s, avcodec.SideContentLightLevel, t.light)
	addSide(s, avcodec.SideAmbientViewing, t.ambient)
}

// addSide adds side data to a stream.
//
// Parameters:
//   - s: the stream.
//   - kind: the type of the side data.
//   - value: the side data. If it is nil, the function does nothing.
func addSide[T any](s *avformat.Stream, kind avcodec.SideDataType, value *T) {
	if value != nil {
		s.SideData.Set(kind, avcodec.PackSideData(*value))
	}
}

// extradataAt returns the extradata of a sample description.
//
// Parameters:
//   - i: the number of the description. The numbers start at 0.
func (t *track) extradataAt(i int) []byte {
	if i < len(t.extradata) {
		return t.extradata[i]
	}
	return nil
}

// nextTrack returns the track with the next sample, or nil at the end.
func (d *demuxer) nextTrack() (best *track) {
	const second = 1000000
	seekable := d.in.Reader.Seekable()
	byPosition := !d.options.interleaved || !seekable
	bestTime := int64(math.MaxInt64)
	var bestPosition int64
	for _, t := range d.tracks {
		if t.reader == nil || t.sample >= len(t.stream.Entries) {
			continue
		}
		e := &t.stream.Entries[t.sample]
		time := avutil.Rescale(e.Time, second, int64(t.timeScale), avutil.RoundNearest)
		better := best == nil || byPosition && e.Position < bestPosition
		if !better && seekable {
			// Select the sample with the earliest time. If the times are almost equal, read the file without a change of the
			// position, which is faster.
			switch distance := max(bestTime, time) - min(bestTime, time); {
			case t.reader != d.in.Reader:
				better = time < bestTime
			case time == avutil.NoTimestamp:
			case distance >= 0 && distance <= second:
				better = e.Position < bestPosition
			default:
				better = time < bestTime && d.options.interleaved
			}
		}
		if better {
			best, bestTime, bestPosition = t, time, e.Position
		}
	}
	return best
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.restarted {
		d.restarted = false
		if err := d.switchRoot(none, none); err != nil {
			return err
		}
	}
	for {
		t := d.nextTrack()
		if t == nil || d.nextRoot != 0 && t.stream.Entries[t.sample].Position > d.nextRoot {
			if d.nextRoot == 0 {
				return io.EOF
			}
			if err := d.switchRoot(d.nextRoot, none); err != nil {
				return err
			}
			continue
		}
		sample := t.sample
		entry := &t.stream.Entries[sample]
		t.sample++ // The program must not read the same sample again after an error.
		if d.nextRoot != 0 {
			entry.Position = min(entry.Position, d.nextRoot)
			entry.Size = min(entry.Size, int(min(d.nextRoot-entry.Position, math.MaxInt32)))
		}

		s := t.stream
		if s.Discard == avcodec.DiscardAll && t.immersive == nil {
			t.finishPacket(p, sample, d.fragment.found)
			p.Release()
			d.resetPacket(p)
			continue
		}
		if err := t.reader.SeekTo(entry.Position); err != nil {
			t.sample = sample
			return damaged("stream %d, offset 0x%x: partial file", s.Index, entry.Position)
		}
		if s.Discard == avcodec.DiscardNonKey && !entry.Key {
			continue
		}
		if t.immersive != nil {
			t.finishPacket(p, sample, d.fragment.found)
			err := d.readSample(t, p, entry.Size)
			if err != avformat.ErrAgain && !t.reader.EOF() {
				t.sample = sample
			}
			return err
		}
		if err := d.readData(t, p, entry.Size); err != nil {
			if !t.reader.EOF() {
				t.sample = sample
			}
			return err
		}
		if t.palette != nil {
			p.SideData.Set(avcodec.SidePalette, t.palette)
			t.palette = nil
		}
		if s.ID == avcodec.MP3 && s.Parsing == avformat.ParseNone && len(p.Data) > 4 && !mpegaudio.CheckHeader(binary.BigEndian.Uint32(p.Data)) {
			s.Parsing = avformat.ParseFull // The stream does not have one frame in each packet.
		}
		t.finishPacket(p, sample, d.fragment.found)
		d.audible.decrypt(p.Data)
		return d.decrypt(t, p, t.original(sample))
	}
}

// resetPacket gives a packet the values that it has before the demuxer uses it.
//
// Parameters:
//   - p: the packet.
func (d *demuxer) resetPacket(p *avcodec.Packet) {
	p.PTS, p.DTS, p.Position = avutil.NoTimestamp, avutil.NoTimestamp, -1
}

// readData reads the data of a sample.
//
// Parameters:
//   - t: the track.
//   - p: the packet that gets the data.
//   - size: the number of bytes in the file.
func (d *demuxer) readData(t *track, p *avcodec.Packet, size int) error {
	switch {
	case t.stream.ID == "eia_608" && size > 8:
		return readCaptions(t.reader, p, size)
	case t.stream.ID == "apv" && size > 4: // The size of the frame is before it.
		size -= 4
		if frame := t.reader.Big32(); uint64(frame) > uint64(size) {
			d.warn("APV au_size %d exceeds sample body %d", frame, size)
			if d.in.Detection&avformat.DetectExplode != 0 {
				return damaged("the size of a frame is not correct")
			}
		} else {
			size = int(frame)
		}
	}
	if err := t.reader.ReadPacket(p, size); err != nil || t.cassette == nil {
		return err
	}
	// Replace the DV frame by the first pair of its audio channels.
	if err := t.cassette.Split(p); err != nil {
		return err
	}
	if !t.cassette.NextAudio(p) {
		return damaged("a DV frame does not contain sound")
	}
	return nil
}

// readCaptions reads closed captions, and converts them to the format of the decoder. A sample contains atoms with pairs of
// bytes. The decoder needs a byte with the number of the field before each pair.
//
// Parameters:
//   - r: the reader.
//   - p: the packet that gets the data.
//   - size: the number of bytes in the file.
func readCaptions(r *avformat.Reader, p *avcodec.Packet, size int) error {
	if size < 10 {
		return damaged("the closed captions are too short")
	}
	data := make([]byte, 0, (size-8)/2*3)
	for size >= 10 {
		length, kind := int(int32(r.Big32()-8)), r.Tag()
		size -= 8
		if length < 2 || length > size || length%2 != 0 {
			p.Data = data
			r.Skip(int64(size))
			return damaged("the size of the closed captions is not correct")
		}
		size -= length
		field := byte(0xFC) // The marker for valid captions of the first field.
		switch kind {
		case "cdat":
		case "cdt2":
			field++
		default:
			r.Skip(int64(length))
			continue
		}
		for range length / 2 {
			data = append(data, field, r.Byte(), r.Byte())
		}
	}
	r.Skip(int64(size))
	p.Data = data
	return nil
}

// finishPacket sets the times and the flags of a packet.
//
// Parameters:
//   - p: the packet.
//   - sample: the position of the sample in the index.
//   - fragmented: the file has fragments.
func (t *track) finishPacket(p *avcodec.Packet, sample int, fragmented bool) {
	s := t.stream
	entry := &s.Entries[sample]
	p.Stream, p.Position = s.Index, entry.Position
	p.Key, p.Discard = p.Key || entry.Key, entry.Discard
	p.DTS, p.PTS = entry.Time, entry.Time
	timed := sample < len(t.times)
	if timed && t.hasDurations {
		p.Duration = int64(t.times[sample].duration)
	}
	if timed && t.hasOffsets {
		p.PTS = avutil.AddSaturated(p.DTS, t.dtsShift+int64(t.times[sample].offset))
	} else if p.Duration == 0 {
		next := s.Duration
		if sample+1 < len(s.Entries) {
			next = s.Entries[sample+1].Time
		}
		if next >= p.DTS {
			p.Duration = next - p.DTS
		}
	}
	if s.Type == avcodec.Audio && !fragmented && sample+1 >= len(s.Entries) {
		t.trimEnd(p)
	}
	if sample < len(t.dependencies) {
		const independent = 2 // No other sample needs this one.
		p.Disposable = t.dependencies[sample]>>2&3 == independent
	}

	// Change the extradata if the sample uses a different sample description.
	if len(t.runs) == 0 {
		return
	}
	if i := t.runs[t.runIndex].description - 1; i >= 0 && i < t.descriptionCount && i != t.description {
		t.description = i
		if extradata := t.extradataAt(i); len(extradata) > 0 && s.Discard != avcodec.DiscardAll {
			p.SideData.Set(avcodec.SideNewExtradata, extradata)
		}
	}
	if t.runSample++; t.runIndex+1 < len(t.runs) && t.samplesIn(t.runIndex) == t.runSample {
		t.runIndex++
		t.runSample = 0
	}
}

// trimEnd removes the samples of the last packet that are after the end of the track.
//
// Parameters:
//   - p: the packet.
func (t *track) trimEnd(p *avcodec.Packet) {
	s := t.stream
	if s.SampleRate <= 0 {
		return
	}
	unit := avutil.Rational{Num: 1, Den: s.SampleRate}
	duration := int64(0)
	if s.Duration >= p.PTS {
		duration = p.Duration
		if left := uint64(s.Duration) - uint64(p.PTS); left < uint64(duration) {
			duration = int64(left)
		}
	}
	first := avutil.AddSaturated(avutil.RescaleTime(p.PTS, s.TimeBase, unit), avutil.RescaleTime(duration, s.TimeBase, unit))
	s.TrimEnd(first, avutil.RescaleTime(s.Duration, s.TimeBase, unit))
}

// Restarted implements [avformat.Restarter]. It discards the index, because the samples are at different positions.
func (d *demuxer) Restarted() {
	d.fragments = fragmentIndex{current: none}
	for _, t := range d.tracks {
		t.stream.Entries, t.times, t.ranges = nil, nil, nil
		t.setSample(0)
	}
	d.restarted = true
}

// switchRoot reads the atoms at a position in the file, until the next samples.
//
// Parameters:
//   - position: the position in the file. It has no effect if index is the number of a fragment.
//   - index: the number of a fragment, or none.
func (d *demuxer) switchRoot(position int64, index int) error {
	items := d.fragments.items
	if index >= 0 && index < len(items) {
		position = items[index].position
	}
	if position >= 0 {
		if err := d.in.Reader.SeekTo(position); err != nil {
			return damaged("root atom offset 0x%x: partial file", position)
		}
	}
	d.nextRoot = 0
	if i, found := d.fragments.at(position); found {
		if i+1 < len(items) {
			d.nextRoot = items[i+1].position
		}
		if items[i].read {
			return nil
		}
		items[i].read = true
	}
	d.foundData = false
	if err := d.readAtoms(atom{root, math.MaxInt64}); err != nil {
		return err
	}
	if d.in.Reader.EOF() {
		return io.EOF
	}
	return nil
}

// setSample selects the next sample of a track.
//
// Parameters:
//   - sample: the position in the index.
func (t *track) setSample(sample int) {
	t.sample = sample
	if t.chunkCount == 0 {
		return
	}
	for i := range t.runs {
		count := t.samplesIn(i)
		if sample < count {
			t.runIndex, t.runSample = i, sample
			return
		}
		sample -= count
	}
}

// seekTrack goes to a time in one track.
//
// Parameters:
//   - t: the track.
//   - time: the presentation time.
//   - flags: refer to [avformat.Seeker].
//
// The result is the position of the sample in the index.
func (d *demuxer) seekTrack(t *track, time int64, flags avformat.SeekFlags) (int, error) {
	s := t.stream
	time -= t.minimumPTS + t.dtsShift
	if d.fragments.complete && len(d.fragments.items) != 0 {
		i := max(d.searchFragment(t, time), 0)
		if !d.fragments.items[i].read {
			if err := d.switchRoot(none, i); err != nil {
				return 0, err
			}
		} else if i+1 < len(d.fragments.items) {
			d.nextRoot = d.fragments.items[i+1].position
		}
	}
	var sample int
	for {
		sample = s.Entries.Search(time, flags)
		if sample < 0 && len(s.Entries) != 0 && time < s.Entries[0].Time {
			sample = 0
		}
		if sample < 0 {
			return 0, damaged("stream %d has no sample for the time %d", s.Index, time)
		}
		if sample == 0 || t.canStart(sample, time) {
			break
		}
		earlier := time - max(int64(t.shortest), 1)
		next := s.Entries.Search(earlier, flags)
		if next < 0 {
			return 0, damaged("stream %d has no sample for the time %d", s.Index, earlier)
		}
		// If two key frames are not good, a further search would frequently go to the start of the file.
		if next != sample && !t.canStart(next, earlier) {
			break
		}
		time = earlier
	}
	t.setSample(sample)
	return sample, nil
}

// canStart tells if a decoder can show a time after it starts at a sample. After some key frames of HEVC, there are frames
// that need earlier frames.
//
// Parameters:
//   - sample: the position of the key frame in the index.
//   - time: the time to show.
func (t *track) canStart(sample int, time int64) bool {
	if sample >= len(t.leadOffsets) || t.stream.Entries[sample].Time+int64(t.leadOffsets[sample])+t.dtsShift <= time {
		return true
	}
	for _, r := range t.openKeys {
		if sample < r.end {
			return sample < r.start
		}
	}
	return true
}

// skipAt returns the number of samples that a decoder must remove after it starts at a position.
//
// Parameters:
//   - sample: the position in the index.
func (t *track) skipAt(sample int) int {
	s := t.stream
	if s.Type != avcodec.Audio || s.SampleRate <= 0 {
		return 0
	}
	passed := avutil.RescaleTime(s.Entries[sample].Time-s.Entries[0].Time, s.TimeBase, avutil.Rational{Num: 1, Den: s.SampleRate})
	return int(max(int64(s.InitialPadding)-passed, 0))
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	selected := d.trackOf(s)
	sample, err := d.seekTrack(selected, time, flags)
	if err != nil {
		return err
	}
	if d.options.seekTogether {
		return d.seekTogether(selected, sample)
	}
	found := s.Entries[sample].Time
	selected.skipSamples(selected.skipAt(sample))
	for _, t := range d.tracks {
		if t == selected {
			continue
		}
		if sample, err := d.seekTrack(t, avutil.RescaleTime(found, s.TimeBase, t.stream.TimeBase), flags); err == nil {
			t.skipSamples(t.skipAt(sample))
		}
	}
	return nil
}

// seekTogether goes to a sample of one track. The position of each other track is the sample that the program would read
// after this sample.
//
// Parameters:
//   - selected: the track.
//   - sample: the position of the sample in the index.
func (d *demuxer) seekTogether(selected *track, sample int) error {
	for _, t := range d.tracks {
		t.setSample(0)
	}
	for {
		t := d.nextTrack()
		if t == nil {
			return damaged("the sample does not exist")
		}
		if t == selected && t.sample == sample {
			break
		}
		t.sample++
	}
	for _, t := range d.tracks {
		t.setSample(t.sample)
	}
	return nil
}
