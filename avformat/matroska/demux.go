// Matroska demuxer
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "matroska,webm", LongName: "Matroska / WebM", Extensions: []string{"mkv", "mk3d", "mka", "mks", "webm"},
		},
		ContentTypes: []string{"audio/webm", "audio/x-matroska", "video/webm", "video/x-matroska"},
		Probe:        probe,
		Open: func(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
			return open(in, false)
		},
	})
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	if len(start) < 5 || binary.BigEndian.Uint32(start) != idHeader {
		return 0
	}
	contents := start[4:]
	length, size := cutNumber(contents)
	if size == 0 {
		return 0
	}
	contents = contents[size:]
	if length+1 != 1<<(7*size) { // The length is known.
		if uint64(len(contents)) < length {
			return 0
		}
		contents = contents[:length]
	}
	// It is sufficient to find the name of a known format at any position in the header.
	if text := string(contents); strings.Contains(text, docTypeMatroska) || strings.Contains(text, docTypeWebM) {
		return avformat.ProbeScoreMax
	}
	return avformat.ProbeScoreExtension
}

// topElement is the position of an element that is directly in the segment.
type topElement struct {
	id       uint32
	position int64 // Zero if it is not known.
	parsed   bool
}

// maxTopElements is the largest number of these elements. Only a damaged file has more.
const maxTopElements = 64

// cuesState tells if the demuxer read the index.
type cuesState int

const (
	cuesDone     cuesState = iota
	cuesDeferred           // The demuxer reads the index before the first seek operation.
	cuesBroken
)

// demuxer reads a Matroska file.
type demuxer struct {
	in *avformat.Input
	parser
	root    struct{ Segment segment } // The elements that the demuxer read until now.
	file    *segment                  // The segment in root.
	cluster cluster
	webM    bool

	segmentStart int64
	top          []topElement
	cues         cuesState

	queue []avcodec.Packet // The packets that the demuxer already read.
	next  int              // The position of the next packet in the queue.
	done  bool             // There are no more clusters.
	laces [256]int

	skipToKey  bool // Ignore all blocks before skipToTime, and the blocks before the next key frame.
	skipToTime int64
}

// open reads the header of a file.
//
// Parameters:
//   - in: the input.
//   - live: the file can end at any position.
func open(in *avformat.Input, live bool) (*demuxer, error) {
	d := &demuxer{in: in, cues: cuesDeferred, parser: parser{r: in.Reader, warn: in.Warn, live: live, maxTracks: in.StreamLimit()}}
	d.entered, d.file = d.enterMaster, &d.root.Segment
	if err := d.readHeader(); err != nil {
		return nil, err
	}

	// The next element is the segment. Read it until the first cluster.
	position := in.Reader.Tell()
	result, err := d.parse(segmentFileSyntax, reflect.ValueOf(&d.root).Elem())
	for result != outcomeStopped {
		if err := d.resync(position); err != nil {
			return nil, err
		}
		position = in.Reader.Tell()
		if result, err = d.parseTop(d.file); errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
	}
	if d.id == idCluster {
		in.SetDataStart(in.Reader.Tell() - 4)
	}
	d.followSeekHead()
	if err := d.readInfo(); err != nil {
		return nil, err
	}
	return d, nil
}

// readHeader reads the header before the segment.
func (d *demuxer) readHeader() error {
	var file headerFile
	h := &file.Header
	if _, err := d.parse(headerSyntax, reflect.ValueOf(&file).Elem()); err != nil || h.DocType == nil {
		return errors.Join(fmt.Errorf("EBML header parsing failed: %w", avutil.ErrInvalidData), err)
	}
	if h.Version > 1 || h.SizeLength > 8 || h.IDLength > 4 || h.DocTypeVersion > 3 {
		return fmt.Errorf("EBML version %d, doctype %s, doc version %d: %w", h.Version, *h.DocType, h.DocTypeVersion, avutil.ErrUnsupported)
	}
	if h.DocTypeVersion == 3 {
		d.in.Warn(fmt.Sprintf("EBML header using unsupported features (EBML version %d, doctype %s, doc version %d)", h.Version, *h.DocType, h.DocTypeVersion))
	}
	d.webM = *h.DocType == docTypeWebM
	if !d.webM && *h.DocType != docTypeMatroska {
		message := fmt.Sprintf("Unknown EBML doctype '%s'", *h.DocType)
		d.in.Warn(message)
		if d.in.Detection&avformat.DetectExplode != 0 {
			return fmt.Errorf("%s: %w", message, avutil.ErrInvalidData)
		}
	}
	return nil
}

// parseTop reads one element that is directly in the segment.
//
// Parameters:
//   - to: the structure that gets the contents, or nil to ignore them.
func (d *demuxer) parseTop(to *segment) (outcome, error) {
	if to == nil {
		return d.parse(segmentSyntax, reflect.Value{})
	}
	return d.parse(segmentSyntax, reflect.ValueOf(to).Elem())
}

// enterMaster remembers the positions of important elements.
//
// Parameters:
//   - e: the element.
//   - position: the position of the element.
//   - start: the position of its contents.
func (d *demuxer) enterMaster(e *element, position, start int64) {
	switch e.id {
	case idSegment:
		d.segmentStart = start
	case idCues:
		d.cues = cuesDone
	}
	if !e.top {
		return
	}
	if t := d.findTop(e.id, position); t != nil {
		if t.position == 0 {
			t.position = position
		} else if t.position != position {
			d.in.Warn("Duplicate element")
		}
		t.parsed = true
	}
}

// findTop returns the entry for an element that is directly in the segment. It adds the entry if it does not exist. The
// result is nil if the element is not important.
//
// Parameters:
//   - id: the number of the element.
//   - position: the position of the element.
func (d *demuxer) findTop(id uint32, position int64) *topElement {
	// The first bits of a correct number give its size. Some files have entries for all clusters, but they are not useful.
	last := bits.Len32(id) - 1
	if id == 0 || (last+7)/8 != 8-last%8 || id == idCluster {
		return nil
	}
	for i := range d.top {
		// Only two types of elements can occur several times.
		if t := &d.top[i]; t.id == id && (t.position == position || id != idSeekHead && id != idTags) {
			return t
		}
	}
	if len(d.top) >= maxTopElements {
		d.in.Warn("Too many level1 elements.")
		return nil
	}
	d.top = append(d.top, topElement{id: id})
	return &d.top[len(d.top)-1]
}

// resync finds the next element that is directly in the segment after an error.
//
// Parameters:
//   - last: the position of the last correct element.
func (d *demuxer) resync(last int64) error {
	r := d.in.Reader
	if last < r.Tell() && r.SeekTo(last+1) != nil {
		d.in.Warn("Seek to desired resync point failed. Seeking to earliest point available instead.")
		_ = r.SeekTo(max(r.Earliest(), last+1)) // The search continues at the present position after an error.
	}
	for id := r.Big32(); !r.EOF(); id = id<<8 | uint32(r.Byte()) {
		if e := segmentSyntax.find(id); e != nil {
			// Do not trust the length of the segment after an error.
			err := d.reset(id, -1)
			d.levels[0].length = unknownLength
			return err
		}
	}
	d.done = true
	return d.ended(true)
}

// parseAt reads an element that is directly in the segment. Then it goes back to the present position.
//
// Parameters:
//   - position: the position of the element.
func (d *demuxer) parseAt(position int64) error {
	id, before := d.id, d.in.Reader.Tell()
	var err error
	if d.in.Reader.SeekTo(position) == nil {
		if len(d.levels) == maxDepth {
			err = avutil.ErrInvalidData
		} else {
			// This level replaces the segment. Its length is not known, so that the length of the segment has no effect.
			d.levels, d.id = append(d.levels, level{0, unknownLength}), 0
			var result outcome
			if result, err = d.parseTop(d.file); err == nil && result == outcomeEnded {
				err = io.EOF // The position is after the end of the file.
			}
		}
	}
	return errors.Join(err, d.reset(id, before))
}

// followSeekHead reads the elements that are after the first cluster, such as the tags.
func (d *demuxer) followSeekHead() {
	if !d.in.Reader.Seekable() {
		return
	}
	// The list can become longer while the loop operates.
	for i := 0; i < len(d.file.SeekHead.Entries); i++ {
		e := d.file.SeekHead.Entries[i]
		id, position := uint32(e.ID), int64(e.Position)+d.segmentStart
		if uint64(id) != e.ID || position < d.segmentStart {
			continue
		}
		t := d.findTop(id, position)
		if t == nil || t.parsed {
			continue
		}
		t.position = position
		if id == idCues {
			continue // Read the index only if it is necessary.
		}
		index := slices.IndexFunc(d.top, func(other topElement) bool { return other.id == id && other.position == position })
		if d.parseAt(position) != nil {
			d.cues = cuesBroken
			return
		}
		d.top[index].parsed = true
	}
}

// addIndexEntries adds the index of the file to the streams.
func (d *demuxer) addIndexEntries() {
	points := d.file.Cues.Points
	if d.in.Flags&avformat.FlagIgnoreIndex != 0 || len(points) < 2 {
		return
	}
	if float64(points[1].Time) > 1e14/float64(d.file.Info.TimeScale) {
		d.in.Warn("Dropping apparently-broken index.")
		return
	}
	for _, point := range points {
		for _, position := range point.Positions {
			if t := d.trackByNumber(position.Track); t != nil && t.stream != nil {
				t.stream.AddEntry(avformat.IndexEntry{
					Position: int64(position.Cluster) + d.segmentStart, Time: int64(point.Time), Key: true,
				})
			}
		}
	}
}

// readCues reads the index if the demuxer did not read it yet.
func (d *demuxer) readCues() {
	if d.in.Flags&avformat.FlagIgnoreIndex != 0 {
		return
	}
	for i := range d.top {
		if t := &d.top[i]; t.id == idCues && !t.parsed {
			if d.parseAt(t.position) != nil {
				d.cues = cuesBroken
			}
			d.top[i].parsed = true
			break
		}
	}
	d.addIndexEntries()
}

// trackByNumber returns the track with a number, or nil.
//
// Parameters:
//   - number: the number.
func (d *demuxer) trackByNumber(number uint64) *track {
	for i := range d.file.Tracks.Entries {
		if t := &d.file.Tracks.Entries[i]; t.Number == number {
			return t
		}
	}
	d.in.Warn(fmt.Sprintf("Invalid track number %d", number))
	return nil
}

// epoch is the date from which the dates in a file count, in microseconds since 1970.
var epoch = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()

// readInfo makes the streams, the chapters and the metadata from the elements of the file.
func (d *demuxer) readInfo() error {
	info, tags := &d.file.Info, &d.in.Metadata
	if info.TimeScale == 0 {
		info.TimeScale = 1_000_000
	}
	scale := float64(info.TimeScale)
	if !(info.Duration >= 0 && info.Duration < math.MaxInt64/scale) {
		info.Duration = 0
	}
	if info.Duration != 0 {
		d.in.SetDuration(int64(info.Duration * scale * 1000 / 1e6))
	}
	setText(tags, "title", info.Title)
	setText(tags, "encoder", info.Program)
	if len(info.Date.Data) == 8 {
		date := int64(binary.BigEndian.Uint64(info.Date.Data))/1000 + epoch
		tags.Set("creation_time", avutil.FormatDate(time.UnixMicro(date)))
	}
	if err := d.addTracks(); err != nil {
		return err
	}
	for i := range d.file.Attachments.Files {
		d.addAttachment(&d.file.Attachments.Files[i])
	}
	last := uint64(0)
	for i := range d.file.Chapters.Edition.Atoms {
		c := &d.file.Chapters.Edition.Atoms[i]
		if int64(c.Start) != avutil.NoTimestamp && c.UID != 0 && (last == 0 || c.Start > last) {
			c.chapter = d.in.AddChapter(int64(c.UID), nanoseconds, int64(c.Start), int64(c.End), text(c.Display.Title))
			last = c.Start
		}
	}
	d.addIndexEntries()
	d.readTags()
	d.groupDolbyVision()
	return nil
}

// groupDolbyVision makes a group from the two layers of a Dolby Vision video. The file does not tell which streams belong
// together. Thus there must be only two HEVC streams, and one of them must be an enhancement layer.
func (d *demuxer) groupDolbyVision() {
	var bases, enhancements []*avformat.Stream
	for _, s := range d.in.Streams {
		if s.ID != avcodec.HEVC {
			continue
		}
		config, found := avcodec.UnpackSideData[avcodec.DolbyVision](s.SideData.Get(avcodec.SideDolbyVision))
		// Some files tell that the enhancement layer also contains the base layer. Thus do not examine this flag.
		if found && config.Profile == 7 && config.HasEnhancement != 0 {
			enhancements = append(enhancements, s)
		} else {
			bases = append(bases, s)
		}
	}
	if len(bases) == 1 && len(enhancements) == 1 {
		base := bases[0]
		layers := &avformat.LayeredVideo{Kind: avformat.LayerDolbyVision, Enhancement: 1, Width: base.Width, Height: base.Height}
		d.in.AddGroup(int64(enhancements[0].Code), layers).AddStreams(base, enhancements[0])
	}
}

// addAttachment makes the stream for an attachment.
//
// Parameters:
//   - a: the attachment.
func (d *demuxer) addAttachment(a *attachment) {
	if a.Name == nil || a.MIMEType == nil || len(a.Data.Data) == 0 {
		d.in.Warn("incomplete attachment")
		return
	}
	if id := findCodec(*a.MIMEType, pictureTypes); id != avcodec.None {
		a.stream = d.in.AddPicture(id, a.Data.Data)
	} else {
		a.stream = d.in.AddStream(avcodec.Parameters{
			Type: avcodec.Attachment, ID: findCodec(*a.MIMEType, attachmentTypes), Extradata: a.Data.Data,
		}, avutil.Rational{Num: 1, Den: 90000})
	}
	a.stream.Metadata.Set("filename", *a.Name)
	a.stream.Metadata.Set("mimetype", *a.MIMEType)
	setText(&a.stream.Metadata, "title", a.Description)
}

// tagNames connects names of tags in Matroska files with the general names.
var tagNames = []avutil.TagName{{Native: "LEAD_PERFORMER", Generic: "performer"}, {Native: "PART_NUMBER", Generic: "track"}}

// readTags adds the tags to the metadata of their targets.
func (d *demuxer) readTags() {
	for i := range d.file.Tags.Entries {
		t := &d.file.Tags.Entries[i]
		var targets []*avutil.Dict
		kind, uid := "", uint64(0)
		switch {
		case t.Targets.Attachment != 0:
			kind, uid = "attachment", t.Targets.Attachment
			for j := range d.file.Attachments.Files {
				if a := &d.file.Attachments.Files[j]; a.UID == uid && a.stream != nil {
					targets = append(targets, &a.stream.Metadata)
				}
			}
		case t.Targets.Chapter != 0:
			kind, uid = "chapter", t.Targets.Chapter
			for j := range d.file.Chapters.Edition.Atoms {
				if c := &d.file.Chapters.Edition.Atoms[j]; c.UID == uid && c.chapter != nil {
					targets = append(targets, &c.chapter.Metadata)
				}
			}
		case t.Targets.Track != 0:
			kind, uid = "track", t.Targets.Track
			for j := range d.file.Tracks.Entries {
				if other := &d.file.Tracks.Entries[j]; other.UID == uid && other.stream != nil {
					targets = append(targets, &other.stream.Metadata)
				}
			}
		default:
			d.convertTags(&d.in.Metadata, t.Values, t.Targets.Type)
			continue
		}
		if len(targets) == 0 {
			d.in.Warn(fmt.Sprintf("The tags at index %d refer to a non-existent %s %d.", i, kind, uid))
		}
		for _, target := range targets {
			d.convertTags(target, t.Values, nil)
		}
	}
}

// maxTagKey is the largest size of the key of a tag. The program removes the other letters.
const maxTagKey = 1023

// convertTags adds tags to the metadata.
//
// Parameters:
//   - to: the metadata.
//   - values: the tags.
//   - prefix: the name of the tag that contains these tags, or nil.
func (d *demuxer) convertTags(to *avutil.Dict, values []simpleTag, prefix *string) {
	for i := range values {
		v := &values[i]
		if v.Name == nil {
			d.in.Warn("Skipping invalid tag with no TagName.")
			continue
		}
		key := *v.Name
		if prefix != nil {
			key = *prefix + "/" + key
		}
		set := func(key string) {
			key = key[:min(len(key), maxTagKey)]
			if v.Text != nil {
				to.Set(key, *v.Text)
			} else {
				to.Delete(key)
			}
			if len(v.Values) > 0 {
				d.convertTags(to, v.Values, &key)
			}
		}
		foreign := v.Language != nil && *v.Language != "und"
		if v.Default != 0 || !foreign {
			set(key)
		}
		if foreign {
			set(key[:min(len(key), maxTagKey)] + "-" + *v.Language)
		}
	}
	to.ToGeneric(tagNames)
}

// readCluster reads the next block, or the start of a cluster.
func (d *demuxer) readCluster() error {
	c := &d.cluster
	var err error
	if len(d.levels) == 1 {
		var result outcome
		if result, err = d.parseTop(nil); err == nil && result == outcomeStopped {
			c.position = d.in.Reader.Tell() - 4 // The parser already read the number of the cluster.
			var start struct{ Cluster clusterStart }
			if _, err = d.parse(clusterStartSyntax, reflect.ValueOf(&start).Elem()); err != nil {
				return err
			}
			c.Time = start.Cluster.Time
		}
	}
	switch len(d.levels) {
	case 0:
		if r := d.in.Reader; !r.EOF() {
			if r.Byte(); !r.EOF() {
				d.in.Warn("File extends beyond end of segment.")
				return avutil.ErrInvalidData
			}
		}
		d.done = true
		return io.EOF
	case 2:
		if _, err = d.parse(clusterSyntax, reflect.ValueOf(c).Elem()); err == nil {
			b, simple := block{blob: c.Simple}, true
			if len(c.Group.Block.Data) > 0 {
				b = block{
					blob: c.Group.Block, duration: c.Group.Duration, key: c.Group.Reference.Count == 0,
					additions: c.Group.Additions.More, discardPadding: c.Group.DiscardPadding,
				}
				simple = false
			}
			if len(b.Data) > 0 {
				err = d.readBlock(&b, simple)
			}
		}
		c.Simple.release()
		c.Group.Block.release()
		c.Group = blockGroup{}
	}
	return err
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.lastGood < 0 {
		d.lastGood = d.in.Reader.Tell()
	}
	var last error
	for len(d.queue) == 0 {
		if d.done {
			if last != nil {
				return last
			}
			return io.EOF
		}
		if d.readCluster() != nil && !d.done {
			last = d.resync(d.lastGood) // Thus the packets after damaged data are available.
		}
	}
	*p = d.queue[d.next]
	d.queue[d.next] = avcodec.Packet{}
	if d.next++; d.next == len(d.queue) {
		d.queue, d.next = d.queue[:0], 0
	}
	for i := range d.file.Tracks.Entries {
		if t := &d.file.Tracks.Entries[i]; t.palette != nil && t.stream != nil && t.stream.Index == p.Stream {
			p.SideData.Set(avcodec.SidePalette, t.palette.Bytes())
			t.palette = nil
		}
	}
	return nil
}

// clearQueue releases the packets that the demuxer already read.
func (d *demuxer) clearQueue() {
	for i := range d.queue {
		d.queue[i].Release()
	}
	d.queue, d.next = d.queue[:0], 0
}

// Close implements [io.Closer].
func (d *demuxer) Close() error {
	d.clearQueue()
	return nil
}

// Repositioned implements [avformat.Repositioner].
func (d *demuxer) Repositioned() {
	_ = d.reset(0, -1) // The position does not change. Thus there is no error.
	d.lastGood = -1
	d.clearQueue()
	d.skipToKey, d.done = false, false
}

// errNoIndex is the error if the index does not have the necessary time.
var errNoIndex = errors.New("cannot find the time in the index")

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	entry, err := d.findEntry(s, &time, flags)
	d.clearQueue()
	if err != nil {
		d.Repositioned()
		s.DropToKey(false)
		return err
	}
	for i := range d.file.Tracks.Entries {
		t := &d.file.Tracks.Entries[i]
		if t.end = 0; t.real != nil {
			t.real.reset()
		}
	}
	if err := d.reset(0, entry.Position); err != nil {
		return err
	}
	any := flags&avformat.SeekAny != 0
	s.DropToKey(!any)
	if d.skipToTime = entry.Time; any {
		d.skipToTime = time
	}
	d.skipToKey, d.done = true, false
	d.in.SetNextTimes(s, entry.Time)
	return nil
}

// findEntry finds the cluster for a time. It reads the clusters after the end of the index if this is necessary.
//
// Parameters:
//   - s: the stream.
//   - time: the time. The function makes it larger if it is before the first entry.
//   - flags: the flags for the search in the index.
func (d *demuxer) findEntry(s *avformat.Stream, time *int64, flags avformat.SeekFlags) (avformat.IndexEntry, error) {
	if d.cues == cuesDeferred {
		d.cues = cuesDone
		d.readCues()
	}
	if len(s.Entries) == 0 {
		return avformat.IndexEntry{}, errNoIndex
	}
	*time = max(*time, s.Entries[0].Time)
	atEnd := func(i int) bool { return i < 0 || i == len(s.Entries)-1 }
	i := s.Entries.Search(*time, flags)
	if atEnd(i) {
		if err := d.reset(0, s.Entries[len(s.Entries)-1].Position); err != nil {
			return avformat.IndexEntry{}, err
		}
		for i = s.Entries.Search(*time, flags); atEnd(i); i = s.Entries.Search(*time, flags) {
			d.clearQueue()
			if d.readCluster() != nil {
				break
			}
		}
	}
	if i < 0 || d.cues == cuesBroken && atEnd(i) {
		return avformat.IndexEntry{}, errNoIndex
	}
	return s.Entries[i], nil
}
