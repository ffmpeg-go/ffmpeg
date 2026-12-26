// HEVC decoder
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/hevcdec.c and hevc/refs.c in FFmpeg 9.1.

package hevc

import (
	"bytes"
	"errors"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/progress"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "hevc", LongName: "HEVC (High Efficiency Video Coding)", ID: avcodec.HEVC, Type: avcodec.Video,
			Options: []string{"threads", "apply_defdispwin", "strict-displaywin", "skip_frame", "skip_loop_filter", "flags", "apply_cropping"},
		},
		New: newDecoder,
	})
}

// output is a picture that waits for the user.
type output struct {
	picture *picture
	time    int64 // The decoding time of the packet that selected the picture.
	packet  int   // The number of that packet.
}

// decoder makes pictures from the packets of an HEVC stream.
type decoder struct {
	parameters avcodec.Parameters
	settings   settings
	headers    parser // Has the properties from the parameter sets for the user.
	syntax     *syntax
	setBytes   map[[2]int][]byte // The bytes of the parameter sets, for each type and number.
	layouts    map[*RawPPS]*layout
	messages   messages
	forAll     avutil.FrameDataList // The information in the extradata, which is valid for all frames.
	times      avcodec.TimeGuesser

	buffer      buffer
	sps         *RawSPS // The parameter set of the pictures in the buffer, or nil.
	recovery    int     // The position of the first correct picture in the output sequence, or a special value.
	reference   int     // The position of the last picture for which isOrderReference is true.
	afterEnd    bool    // The last packet ended a sequence.
	startsAgain bool    // The current packet starts after the end of a sequence.
	skipsLeads  bool    // The decoder ignores the pictures that depend on pictures before the last point of random access.

	// These fields are for the current packet.
	current     *picture
	layout      *layout
	kind        int // The type of the units of the current picture.
	order       int // The position of the picture in the output sequence.
	independent *slice
	slices      []*slice
	isSkipped   bool // The user does not want the picture.
	time        int64

	packets int       // The number of packets.
	outputs []output  // In the sequence for the user.
	jobs    []*job    // The pictures that other goroutines decode. The oldest one is first.
	idle    []*worker // The workers without a job.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: refer to [settings].
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		parameters: *stream, settings: readSettings(options), syntax: newSyntax(), setBytes: map[[2]int][]byte{},
		layouts: map[*RawPPS]*layout{}, recovery: recoveryUnknown, afterEnd: true,
	}
	d.syntax.sets.forDecoder = true
	d.addExtradata(stream.Extradata)
	if s := d.headers.sets.first(); s != nil {
		d.setParameters(s)
	}
	d.forAll = slices.Clip(d.messages.common.AttachGlobal(nil))
	return d, nil
}

// Parameters implements [avcodec.Decoder].
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// CodedSize implements [avcodec.SizeFinder].
func (d *decoder) CodedSize() (width, height int) {
	if d.sps == nil {
		return 0, 0
	}
	return d.sps.PicWidthInLumaSamples, d.sps.PicHeightInLumaSamples
}

// addExtradata reads the parameter sets of the stream.
//
// Parameters:
//   - data: the extradata.
func (d *decoder) addExtradata(data []byte) {
	if len(data) == 0 {
		return
	}
	d.headers.sizeBytes = AddExtradata(data, func(unit []byte) error {
		if len(unit) <= headerSize || unitLayer(unit) > 0 {
			return nil
		}
		if unitType(unit) == unitMessages {
			d.readMessages(nal.Payload(unit, headerSize)[headerSize:])
			return nil
		}
		return d.addSet(unit)
	})
}

// addSet reads a parameter set. It ignores the other types of units.
//
// Parameters:
//   - unit: the unit.
func (d *decoder) addSet(unit []byte) error {
	raw, saved := &d.syntax.sets, d.syntax.sets
	read := cbs.Unit{Type: int(unitType(unit)), Data: bytes.TrimRight(nal.Payload(unit, headerSize), "\x00")}
	if read.Type < unitVPS || read.Type > unitPPS {
		return nil
	}
	if err := cbs.Try(func() { d.syntax.Read(cbs.NewReader(read.Data), &read) }); err != nil {
		return err
	}
	id, exists := 0, false
	switch h := read.Content.(type) {
	case *RawVPS:
		id = h.VideoParameterSetID
		exists = saved.vps[id] != nil
	case *RawSPS:
		id = h.SeqParameterSetID
		exists = saved.sps[id] != nil
	case *RawPPS:
		id = h.PicParameterSetID
		exists = saved.pps[id] != nil
	}
	key := [2]int{read.Type, id}
	if exists && bytes.Equal(d.setBytes[key], read.Data) {
		*raw = saved // Many streams repeat their parameter sets. The pictures continue to use the old one.
		return nil
	}
	if err := d.headers.sets.Add(unit); err != nil {
		*raw = saved
		return err
	}
	d.setBytes[key] = bytes.Clone(read.Data)
	// The sets that refer to an old set are not valid.
	for i, s := range raw.sps {
		if read.Type == unitVPS && s != nil && s.VideoParameterSetID == id {
			raw.sps[i], d.headers.sets.SPS[i] = nil, nil
		}
	}
	for i, p := range raw.pps {
		if p != nil && (raw.sps[p.SeqParameterSetID] == nil || read.Type == unitSPS && p.SeqParameterSetID == id) {
			raw.pps[i], d.headers.sets.PPS[i] = nil, nil
		}
	}
	return nil
}

// setParameters gives the properties of the stream to the user.
//
// Parameters:
//   - s: the parameter set.
func (d *decoder) setParameters(s *SPS) {
	p := &d.parameters
	p.PixelFormat = s.Format
	p.Width, p.Height = s.Size(d.settings.recommended)
	p.VideoDelay, p.BitsPerRawSample = s.ReorderFrames, s.BitDepth
	p.Profile, p.Level = avcodec.KnownGrade(s.Profile), avcodec.KnownGrade(s.Level)
	p.SampleAspect, p.Color = s.Display.Aspect, s.Display.Color
	if !s.Display.HasSignal {
		p.Color.Range = avutil.RangeLimited
	}
	p.Color.Transfer = d.messages.common.Transfer(p.Color.Transfer)
	if rate := s.FrameRate(); rate.Num > 0 {
		p.FrameRate = rate
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		d.time = avutil.NoTimestamp
		d.selectOutputs(0, 0, false)
		return d.emit(0, emit)
	}
	if data := packet.SideData.Get(avcodec.SideNewExtradata); len(data) > 0 {
		d.addExtradata(data)
	}
	d.packets++
	d.time = packet.DTS
	d.current, d.independent, d.slices, d.isSkipped = nil, nil, nil, false
	err := d.readUnits(packet)
	if d.current != nil {
		d.startJob()
	}
	return errors.Join(err, d.emit(d.settings.threads-1, emit))
}

// readUnits reads the NAL units of a packet.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) readUnits(packet *avcodec.Packet) error {
	all := nal.Units(packet.Data)
	if size := d.headers.sizeBytes; size > 0 {
		all = nal.SizedUnits(packet.Data, size)
	}
	units := slices.Collect(all)
	d.startsAgain, d.afterEnd = d.afterEnd, false
	atStart := true
	for _, unit := range units {
		if len(unit) <= headerSize-1 {
			continue
		}
		if kind := unitType(unit); kind != unitEndOfSequence && kind != unitEndOfBitstream {
			atStart = false
		} else if atStart {
			d.startsAgain = true
		} else {
			d.afterEnd = true
		}
	}
	if d.startsAgain {
		d.recovery, d.messages.hasRecovery = recoveryUnknown, false
	}
	for _, unit := range units {
		if len(unit) <= headerSize {
			continue
		}
		if err := d.readUnit(unit, packet); errors.Is(err, avutil.ErrUnsupported) {
			return err
		}
		// The decoder ignores the damaged units.
	}
	return nil
}

// readUnit reads one NAL unit.
//
// Parameters:
//   - unit: the unit.
//   - packet: the packet of the unit.
func (d *decoder) readUnit(unit []byte, packet *avcodec.Packet) error {
	kind := unitType(unit)
	if unitLayer(unit) > 0 && kind != unitVPS {
		return nil
	}
	switch {
	case kind == unitMessages:
		d.readMessages(nal.Payload(unit, headerSize)[headerSize:])
	case isSlice(kind):
		if skip := d.settings.skip; skip >= avcodec.DiscardAll || skip >= avcodec.DiscardUnreferenced && isUnreferenced(int(kind)) {
			return nil
		}
		return d.readSlice(unit, packet)
	default:
		return d.addSet(unit)
	}
	return nil
}

// readSlice reads the header of a slice. The first slice also starts a picture.
//
// Parameters:
//   - unit: the unit.
//   - packet: the packet of the unit.
func (d *decoder) readSlice(unit []byte, packet *avcodec.Packet) error {
	isFirst := unit[headerSize]&0x80 != 0
	if d.isSkipped && !isFirst {
		return nil
	}
	independent := d.independent
	d.independent = nil
	read := cbs.Unit{Type: int(unitType(unit)), Data: bytes.TrimRight(nal.Payload(unit, headerSize), "\x00")}
	if err := cbs.Try(func() { d.syntax.Read(cbs.NewReader(read.Data), &read) }); err != nil {
		return err
	}
	h := read.Content.(*RawSlice)
	pps := d.syntax.sets.pps[h.PicParameterSetID]
	if h.DependentSliceSegmentFlag {
		if independent == nil || d.current == nil || pps != d.layout.pps {
			return invalid("sequence of the slices")
		}
		d.independent = independent
		d.slices = append(d.slices, independent.continueWith(h))
		return nil
	}

	isKey := isRandomAccess(h.NALUnitType)
	if isSkippedLead := h.NALUnitType == unitSkippedLeadRef || h.NALUnitType == unitSkippedLeadRef-1; d.skipsLeads && isSkippedLead ||
		discards(d.settings.skip, h, isKey) {
		d.isSkipped = d.isSkipped || isFirst
		return nil
	}
	if isKey && h.SliceType != sliceI {
		return invalid("type of a slice in a key picture")
	}
	if isFirst {
		if d.isSkipped = false; d.current != nil {
			return invalid("sequence of the slices")
		}
		if err := d.startPicture(h, pps, int(unit[1]&7)-1, packet); err != nil {
			d.current = nil
			return err
		}
	} else if d.current == nil || h.NALUnitType != d.kind || pps != d.layout.pps {
		return invalid("sequence of the slices")
	}

	s, err := newSlice(h, d.layout)
	if err != nil {
		return err
	}
	if err = s.setReferences(h, &d.buffer.sets, d.current); err != nil {
		return err
	}
	s.skipsFilters = discards(d.settings.skipFilter, h, isInstant(h.NALUnitType))
	s.skipsDeblocking = s.skipsDeblocking || s.skipsFilters
	s.owner = uint16(len(d.current.lists))
	d.current.lists = append(d.current.lists, *s.referenceLists)
	d.slices, d.independent = append(d.slices, s), s
	return nil
}

// isInstant tells if no picture after the current one can use the pictures before it.
//
// Parameters:
//   - kind: the type of the unit.
func isInstant(kind int) bool { return kind == unitInstantRefresh || kind == unitInstantLast }

// findLayout returns the tables for a parameter set.
//
// Parameters:
//   - pps: the parameter set.
//   - format: the format of the samples.
func (d *decoder) findLayout(pps *RawPPS, format avutil.PixelFormat) (*layout, error) {
	if l := d.layouts[pps]; l != nil {
		return l, nil
	}
	l, err := newLayout(d.syntax.sets.sps[pps.SeqParameterSetID], pps, format)
	if err != nil {
		return nil, err
	}
	if len(d.layouts) > 2*mostPPS {
		clear(d.layouts)
	}
	d.layouts[pps] = l
	return l, nil
}

// startPicture prepares for the first slice of a picture.
//
// Parameters:
//   - h: the header of the slice.
//   - pps: the parameter set of the picture.
//   - layer: the temporal layer.
//   - packet: the packet of the picture.
func (d *decoder) startPicture(h *RawSlice, pps *RawPPS, layer int, packet *avcodec.Packet) error {
	known := d.headers.sets.PPS[h.PicParameterSetID].SPS
	l, err := d.findLayout(pps, known.Format)
	if err != nil {
		return err
	}
	kind, isKey := h.NALUnitType, isRandomAccess(h.NALUnitType)
	isBrokenLink := kind >= unitBrokenLink && kind <= unitBrokenLinkEnd
	newSequence := isInstant(kind) || isBrokenLink || d.startsAgain
	if d.sps != l.sps {
		d.buffer.clearReferences()
		d.sps, newSequence = l.sps, true
		d.setParameters(known)
	}
	if isInstant(kind) {
		d.buffer.clearReferences()
	}
	d.kind, d.layout, d.order = kind, l, 0
	if !isInstant(kind) {
		d.order = pictureOrder(d.reference, h.PicOrderCntLsb, l.sps.Log2MaxPicOrderCntLsbMinus4+4, byte(kind))
	}
	if isOrderReference(layer, byte(kind)) {
		d.reference = d.order
	}
	d.updateRecovery(isKey, isInstant(kind) || isBrokenLink)
	if newSequence {
		d.selectOutputs(0, 0, h.NoOutputOfPriorPicsFlag || kind == unitCleanRandom && d.startsAgain)
	}
	d.parameters.Color.Transfer = d.messages.common.Transfer(d.parameters.Color.Transfer)

	if d.buffer.find(int32(d.order), -1, nil) != nil {
		return invalid("position of a picture")
	}
	p := d.newPicture(l)
	d.current = p
	p.order, p.keep = int32(d.order), keepNear
	hidden := !isKey && d.isRecovering() && d.order < d.recovery && !d.settings.showDamaged
	if !hidden && (h.PicOutputFlag || !pps.OutputFlagPresentFlag) {
		p.keep |= keepForOutput
	}
	if err = d.findReferences(h, l, isKey); err != nil {
		p.keep = 0
		return err
	}
	d.setProperties(p, known, pictureTypes[h.SliceType], packet)
	limits := &l.sps.Ordering.SubLayers[l.sps.MaxSubLayersMinus1]
	d.selectOutputs(limits.MaxNumReorderPics, limits.MaxDecPicBufferingMinus1+1, false)
	return nil
}

// isRecovering tells if the decoder started at a picture that is not a point of random access, and the stream tells when the
// pictures are correct again.
func (d *decoder) isRecovering() bool {
	return d.recovery != recoveryUnknown && d.recovery != recoveryEnd
}

// updateRecovery finds out if the current picture is correct.
//
// Parameters:
//   - isKey: true if decoding can start at the picture.
//   - isStart: true if the pictures after it in the stream never use the pictures before it.
func (d *decoder) updateRecovery(isKey, isStart bool) {
	if isKey {
		d.skipsLeads = isStart || d.startsAgain
		d.recovery = recoveryEnd
		if d.skipsLeads {
			d.messages.common.StartSequence()
		}
	}
	if d.recovery != recoveryEnd && d.messages.hasRecovery {
		if d.recovery == recoveryUnknown {
			d.recovery = d.order + d.messages.recovery
		} else if d.order >= d.recovery {
			d.recovery = recoveryEnd
		}
	}
}

// setProperties sets the information about the current picture for the user.
//
// Parameters:
//   - p: the picture.
//   - s: the parameter set.
//   - kind: the type of the first slice.
//   - packet: the packet of the picture.
func (d *decoder) setProperties(p *picture, s *SPS, kind avutil.PictureType, packet *avcodec.Packet) {
	f := &p.frame
	f.PTS, f.Duration, f.Picture, f.Key = packet.PTS, packet.Duration, kind, isRandomAccess(d.kind)
	f.Source = packet.Source()
	f.SampleAspect, f.Color = d.parameters.SampleAspect, d.parameters.Color
	w := s.window(d.settings.recommended)
	f.Crop = avutil.Crop{Left: w.Left, Right: w.Right, Top: w.Top, Bottom: w.Bottom}
	f.TopFieldFirst = d.headers.structure == int(avcodec.StructureTopField)
	f.Interlaced = f.TopFieldFirst || d.headers.structure == int(avcodec.StructureBottomField)
	f.SideData = d.forAll
	d.messages.attach(f, d.parameters.FrameRate)
	p.discard = packet.Discard
}

// newPicture returns a picture with memory for the samples.
//
// Parameters:
//   - l: the format.
func (d *decoder) newPicture(l *layout) *picture {
	var p *picture
	for _, old := range d.buffer.pictures {
		if old.keep == 0 && old.jobs == 0 {
			p = old
			break
		}
	}
	if p == nil {
		p = new(picture)
		d.buffer.pictures = append(d.buffer.pictures, p)
	}
	p.release()
	p.allocate(l)
	return p
}

// selectOutputs selects the pictures that the user gets.
//
// Parameters:
//   - mostWaiting, mostKept: refer to [buffer.next].
//   - discard: true if the user does not get the pictures.
func (d *decoder) selectOutputs(mostWaiting, mostKept int, discard bool) {
	for p := d.buffer.next(mostWaiting, mostKept); p != nil; p = d.buffer.next(mostWaiting, mostKept) {
		if !discard {
			p.jobs++
			d.outputs = append(d.outputs, output{p, d.time, d.packets})
		}
	}
}

// startJob decodes the current picture. If the decoder has more than one thread, a different goroutine decodes it.
func (d *decoder) startJob() {
	j := &job{layout: d.layout, picture: d.current, slices: d.slices, uses: []*picture{d.current}, done: make(chan struct{})}
	for _, set := range d.buffer.sets {
		for _, r := range set {
			j.uses = append(j.uses, r.picture)
		}
	}
	for _, p := range j.uses {
		p.jobs++
	}
	for len(d.jobs) >= d.settings.threads {
		d.finishJob()
	}
	d.jobs = append(d.jobs, j)
	w := &worker{}
	if last := len(d.idle) - 1; last >= 0 {
		w, d.idle = d.idle[last], d.idle[:last]
	}
	j.worker = w
	if d.settings.threads > 1 {
		go w.run(j)
	} else {
		w.run(j)
	}
}

// finishJob waits for the oldest picture that a goroutine decodes.
func (d *decoder) finishJob() {
	j := d.jobs[0]
	d.jobs = d.jobs[1:]
	<-j.done
	d.idle = append(d.idle, j.worker)
	for _, p := range j.uses {
		p.jobs--
	}
}

// emit gives the selected pictures to the user.
//
// Parameters:
//   - lag: the number of the last packets for which the user does not get the pictures yet. Thus the goroutines can continue to
//     decode them.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) emit(lag int, emit func(*avutil.Frame) error) error {
	for len(d.outputs) > 0 && d.outputs[0].packet+lag <= d.packets {
		o := d.outputs[0]
		d.outputs = d.outputs[1:]
		for !o.picture.rows.Has(progress.All) {
			d.finishJob()
		}
		o.picture.jobs--
		if err := d.show(o.picture, o.time, emit); err != nil {
			return err
		}
	}
	return nil
}

// show gives a picture to the user.
//
// Parameters:
//   - p: the picture.
//   - time: the decoding time of the packet that selected the picture.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) show(p *picture, time int64, emit func(*avutil.Frame) error) error {
	if p.discard {
		return nil
	}
	f := p.frame
	f.PTS = d.times.Guess(f.PTS, time)
	f.SetBuffer(p.buffer)
	if d.settings.crop {
		f.ApplyCrop(d.settings.unaligned)
	}
	defer f.Release()
	return emit(&f)
}
