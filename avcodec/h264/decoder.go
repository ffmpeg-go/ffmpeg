// H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264dec.c, h264_slice.c and h264_picture.c in FFmpeg 9.1.

package h264

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "h264", LongName: "H.264 / AVC / MPEG-4 AVC / MPEG-4 part 10", ID: avcodec.H264, Type: avcodec.Video,
			Options: []string{"is_avc", "nal_length_size", "x264_build", "skip_gray", "noref_gray", "skip_frame", "skip_pred", "skip_idct",
				"flags", "bug", "apply_cropping", "enable_er"},
		},
		New: newDecoder,
	})
}

// decoder makes pictures from the packets of an H.264 stream.
type decoder struct {
	parameters avcodec.Parameters
	width      int // The size of the visible part from the file. It is zero if the file has no size.
	height     int
	settings   settings

	sets      ParameterSets
	sizeBytes int  // The number of bytes in the size of a NAL unit.
	sized     bool // Each NAL unit has its size before it. If not, the stream has start codes.
	messages  messages

	// These fields are for the current picture or field.
	sps            *SPS // It is nil before the first picture.
	pps            *PPS
	format         pictureFormat
	current        *picture
	structure      structure
	firstField     bool // The decoder waits for the second field of the current picture.
	missingFields  int
	droppable      bool // Other pictures do not use the current picture.
	sliceCount     int
	hasSlice       bool
	marks          []mark
	explicitMarks  bool
	wasInterlaced  bool
	slice          *slice
	filter         *filter
	status         conceal.Status // Shows the damaged macroblocks.
	beforeKey      *picture       // The last reference before a key picture in the current packet, or nil.
	quantizers     map[*PPS]*quantizers
	pictures       []*picture // All pictures. The decoder uses their memory again.
	newest         *picture
	tables         []vectorTable // Tables that no picture uses.
	nextID         int32
	references     referenceBuffer
	order          order
	delay          delayFinder
	resetPending   bool // The output order starts again at the current picture.
	output         *picture
	outputPosition int32 // The position of the last picture for the user.
	times          avcodec.TimeGuesser

	recovered          recovery // The state of all subsequent pictures.
	recoveryNumber     int      // The number of the first correct frame, or -1.
	hasRecoveryPoint   bool
	validRecoveryPoint bool
	hasSamples         bool // The decoder has decoded a slice that does not use references.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: refer to [settings].
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		parameters: *stream, width: stream.Width, height: stream.Height, settings: readSettings(options),
		slice: newSlice(), delay: newDelayFinder(), quantizers: map[*PPS]*quantizers{},
		messages: newMessages(), wasInterlaced: true, recoveryNumber: -1, outputPosition: math.MinInt32,
	}
	d.delay.delay = stream.VideoDelay
	d.order.previousNumber, d.order.previousHigh, d.order.previousLow = -1, 1<<16, -1
	d.resetPending = true
	d.sized, d.sizeBytes = d.settings.sized, d.settings.sizeBytes
	d.slice.x264Build, d.slice.countsAreZero = d.settings.x264Build, d.settings.zeroCounts
	d.slice.finishRow = func() { d.filter.finishRow() }
	d.addExtradata(stream.Extradata)
	return d, nil
}

// Parameters implements [avcodec.Decoder].
func (d *decoder) Parameters() *avcodec.Parameters {
	d.parameters.VideoDelay = d.delay.delay
	return &d.parameters
}

// CodedSize implements [avcodec.SizeFinder].
func (d *decoder) CodedSize() (width, height int) { return 16 * d.format.width, 16 * d.format.height }

// DelayExact implements [avcodec.OrderFinder].
func (d *decoder) DelayExact() bool {
	return d.sps != nil && d.delay.delay != 0 && d.delay.delay == d.sps.ReorderFrames
}

// addExtradata reads the parameter sets of the stream.
//
// Parameters:
//   - data: the extradata.
func (d *decoder) addExtradata(data []byte) {
	if len(data) == 0 {
		return
	}
	size := d.sets.AddExtradata(data)
	if d.sized = size > 0; d.sized {
		d.sizeBytes = size
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return d.flush(emit)
	}
	if data := packet.SideData.Get(avcodec.SideNewExtradata); len(data) > 0 {
		d.addExtradata(data)
	}
	data := packet.Data
	if d.sized && len(data) >= 9 && data[0] == 1 && data[2] == 0 && data[4]&0xFC == 0xFC && isConfiguration(data) {
		d.addExtradata(data)
		return nil
	}

	d.output, d.beforeKey = nil, nil
	last, err := d.readUnits(packet)
	if err != nil {
		return err
	}
	if d.current == nil && last == unitEndSequence {
		return d.showNext(packet.DTS, emit)
	}
	if d.current == nil || !d.hasSlice {
		if d.settings.skip >= avcodec.DiscardUnreferenced || bytes.HasPrefix(data, []byte("Q264")) {
			return nil
		}
		return invalid("packet without a picture")
	}
	d.filter.finish()
	d.repair()
	d.finishField()
	if d.output != nil {
		_, err = d.show(d.output, packet.DTS, emit)
	}
	return err
}

// isConfiguration tells if a packet contains only the parameter sets in the form of the extradata of MP4 files.
//
// Parameters:
//   - data: the packet.
func isConfiguration(data []byte) bool {
	rest := data[5:]
	for _, kind := range [2]byte{unitSPS, unitPPS} {
		if len(rest) == 0 {
			return false
		}
		count := int(rest[0])
		if kind == unitSPS {
			count &= 0x1F
		}
		if rest = rest[1:]; count == 0 {
			return false
		}
		for range count {
			if len(rest) < 3 {
				return false
			}
			size := 2 + int(binary.BigEndian.Uint16(rest))
			if size > len(rest) || rest[2]&0x9F != kind {
				return false
			}
			rest = rest[size:]
		}
	}
	return true
}

// readUnits decodes the NAL units of a packet. It returns the type of the last unit.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) readUnits(packet *avcodec.Packet) (last byte, err error) {
	data := packet.Data
	d.hasSlice, d.sliceCount = false, 0
	if !d.firstField {
		d.current = nil
		d.messages.next()
	}
	if d.sizeBytes == 4 && len(data) > 3 {
		// Some files change between the two forms of a stream.
		size := binary.BigEndian.Uint32(data)
		if len(data) > 8 && size == 1 && binary.BigEndian.Uint32(data[5:]) > uint32(len(data)) {
			d.sized = false
		} else if size > 1 && size <= uint32(len(data)) {
			d.sized = true
		}
	}
	units := nal.Units(data)
	if d.sized {
		units = nal.SizedUnits(data, d.sizeBytes)
	}

	list := slices.Collect(units)
	cleared := false
	for i := 0; i < len(list); i++ {
		unit := list[i]
		if len(unit) < 2 {
			if len(unit) == 1 {
				last = unit[0] & 0x1F
			}
			continue
		}
		kind, isReference := unit[0]&0x1F, unit[0]>>5&3 != 0
		if d.settings.skip >= avcodec.DiscardUnreferenced && !isReference && kind != unitMessages {
			continue
		}
		last = kind
		switch kind {
		case unitKeySlice:
			if unit[1]&0xFC == 0x98 {
				d.outputPosition = math.MinInt32
				return last, invalid("type of a slice in a key picture")
			}
			if !cleared {
				if short := d.references.short; len(short) > 0 && d.beforeKey == nil {
					d.beforeKey = short[0]
				}
				d.startSequence()
			}
			cleared, d.hasRecoveryPoint = true, true
			fallthrough
		case unitSlice, unitPartitionA:
			d.hasSlice = true
			if kind == unitPartitionA && d.settings.detectBugs {
				d.slice.countsAreZero = true // All known streams with partitions come from the reference encoder.
			}
			partitions := i + 1
			for kind == unitPartitionA && partitions < len(list) && isPartition(list[partitions]) {
				partitions++
			}
			// The decoder ignores a damaged slice.
			_ = d.decodeSlice(nal.Payload(unit, 1), list[i+1:partitions], packet)
		case unitMessages:
			d.messages.add(nal.Payload(unit, 1)[1:], &d.sets)
			d.hasRecoveryPoint = d.hasRecoveryPoint || d.messages.recovery >= 0
			if build := d.messages.encoderBuild; build >= 0 {
				d.slice.x264Build = build
			}
		case unitSPS, unitPPS:
			d.sets.add(unit)
		}
	}
	return last, nil
}

// isPartition tells if a NAL unit has the coefficients of a slice with partitions.
//
// Parameters:
//   - unit: the unit.
func isPartition(unit []byte) bool {
	return len(unit) > 1 && (unit[0]&0x1F == unitPartitionB || unit[0]&0x1F == unitPartitionC)
}

// newUnitReader returns a reader for the contents of a unit, and the number of bits before the end marker. The reader also
// has the marker, because arithmetic decoding uses it.
//
// Parameters:
//   - payload: the unit without the bytes that prevent an incorrect start code.
func newUnitReader(payload []byte) (*bitio.Reader, int) {
	size := nal.BitLength(payload[1:])
	r := bitio.NewReader(payload[1:][:min(size>>3+1, len(payload)-1)])
	return &r, size
}

// decodeSlice decodes one slice.
//
// Parameters:
//   - payload: the unit without the bytes that prevent an incorrect start code.
//   - others: the units with the coefficients, if the slice has partitions.
//   - packet: the packet of the slice.
func (d *decoder) decodeSlice(payload []byte, others [][]byte, packet *avcodec.Packet) error {
	s := d.slice
	kind, isReference := payload[0]&0x1F, payload[0]>>5&3 != 0
	r, size := newUnitReader(payload)
	if err := s.read(r, &d.sets, kind, isReference); err != nil {
		return err
	}
	if d.sliceCount > 0 && s.frameNumber != d.order.frameNumber {
		return invalid("number of the frame in a slice")
	}
	partitions := [3]*bitio.Reader{r, r, r}
	if kind == unitPartitionA {
		if err := s.readPartition(r); err != nil {
			return err
		}
		partitions[1], partitions[2] = nil, nil
		for _, unit := range others {
			other, size := newUnitReader(nal.Payload(unit, 1))
			if !s.ownsPartition(other, size) {
				break
			}
			partitions[1+int(unit[0]&0x1F-unitPartitionB)] = other
		}
	}
	if s.redundant > 0 {
		return nil
	}
	if s.firstBlock == 0 {
		if d.sliceCount > 0 {
			// The packet contains a second picture or field.
			switch {
			case d.current != nil && d.structure != fullFrame && d.firstField:
				d.finishField()
			case d.current != nil && d.structure == fullFrame && kind == unitKeySlice:
				d.finishField()
				d.current = nil
			default:
				return invalid("position of a slice")
			}
		}
		if !d.firstField {
			d.current = nil
		}
	}
	if d.sliceCount == 0 && !d.firstField && d.settings.skips(&s.header, d.messages.recovery) {
		return nil
	}
	if d.sliceCount == 0 {
		if err := d.startField(&s.header, packet); err != nil {
			return err
		}
	} else if d.pps.SPS != s.sps || d.pps.Transform8x8 != s.pps.Transform8x8 ||
		d.structure != s.header.structure || d.droppable == isReference || d.current == nil {
		return invalid("change between slices")
	}
	if err := d.startSlice(); err != nil {
		return err
	}
	if d.settings.skipPixels {
		return nil
	}
	first := s.y*s.width + s.x
	err := s.decode(partitions, size)
	last := s.y*s.width + s.x
	if err == nil {
		last--
	} else {
		d.filter.skip(last-max(first, s.y*s.width)+1, s.x, s.y)
	}
	if d.structure == fullFrame {
		d.status.AddSlice(first, last, err != nil)
	}
	return err
}

// startSlice prepares the slice after its header.
func (d *decoder) startSlice() error {
	s, p := d.slice, d.current
	s.picture, s.motion = p, p.motion
	s.adaptive = p.adaptive
	if s.quantizers = d.quantizers[s.pps]; s.quantizers == nil {
		if len(d.quantizers) > 2*mostPPS {
			clear(d.quantizers)
		}
		s.quantizers = newQuantizers(s.pps)
		d.quantizers[s.pps] = s.quantizers
	}
	missing, err := s.setReferences(&d.references, d.settings.avoidGray && d.hasSamples)
	if missing {
		d.delay.reset()
	}
	if err != nil {
		return err
	}
	if d.sliceCount >= noOwner-1 {
		return invalid("number of slices")
	}
	if err := s.start(); err != nil {
		return err
	}
	d.sliceCount++
	s.number = uint16(d.sliceCount)
	d.filter.addSlice(s)
	if s.kind == intraSlice {
		p.gray, d.hasSamples = false, true
	} else {
		p.gray = false
		for list := range s.listCount {
			for i := range s.referenceCounts[list] {
				p.gray = p.gray || s.references[list][i].picture.gray
			}
		}
	}
	return nil
}

// startSequence prepares for a picture that starts a new sequence.
func (d *decoder) startSequence() {
	d.references.clear()
	d.order.previousNumber, d.order.previousOffset = 0, 0
	d.order.previousHigh, d.order.previousLow = 1<<16, -1
	d.delay.reset()
}

// startAgain removes the state when the format of the pictures changes. The user still gets the complete pictures.
func (d *decoder) startAgain() {
	d.outputPosition, d.wasInterlaced = math.MinInt32, true
	d.startSequence()
	d.beforeKey = nil
	d.order.previousNumber = -1
	if d.current != nil {
		d.current.used = 0
		d.references.delayed = slices.DeleteFunc(d.references.delayed, func(p *picture) bool { return p == d.current })
	}
	d.firstField, d.recoveryNumber, d.recovered = false, -1, 0
	d.sliceCount, d.resetPending = 0, true
}

// withoutRange returns the usual pixel format for a format that also shows the range of the values.
//
// Parameters:
//   - f: the pixel format.
func withoutRange(f avutil.PixelFormat) avutil.PixelFormat {
	switch f {
	case avutil.PixelFormatYUVJ420P:
		return avutil.PixelFormatYUV420P
	case avutil.PixelFormatYUVJ422P:
		return avutil.PixelFormatYUV422P
	case avutil.PixelFormatYUVJ444P:
		return avutil.PixelFormatYUV444P
	}
	return f
}

// useSets selects the parameter sets for a picture. It prepares the tables if the format changes.
//
// Parameters:
//   - pps: the picture parameter set.
func (d *decoder) useSets(pps *PPS) error {
	s, p := pps.SPS, &d.parameters
	first := d.sps == nil
	changed := first
	d.pps, d.sps = pps, s
	p.Profile, p.Level = s.Grade(), avcodec.KnownGrade(int(s.Level))
	p.BitsPerRawSample = int(s.BitDepth)
	color := s.Display.Color
	if s.Display.HasSignal {
		p.Color.Range = color.Range
		if s.Display.HasColor {
			changed = changed || p.Color.Space != color.Space
			p.Color.Primaries, p.Color.Transfer, p.Color.Space = color.Primaries, color.Transfer, color.Space
		}
	}
	p.Color.Transfer = d.messages.common.Transfer(p.Color.Transfer)
	p.Color.Location = color.Location

	format := pictureFormat{pixelFormat(s, p.Color), s.WidthInBlocks, s.HeightInBlocks, s.ChromaFormat, s.BitDepth}
	if format.pixels == avutil.PixelNone {
		d.sps = nil
		return invalid("depth of the samples")
	}
	if withoutRange(format.pixels) == withoutRange(d.format.pixels) {
		format.pixels = d.format.pixels
	}
	if !changed && format == d.format && s.Display.Aspect == p.SampleAspect {
		return nil
	}
	if !first {
		d.startAgain()
	}
	format.pixels = pixelFormat(s, p.Color)
	d.format, p.PixelFormat, p.SampleAspect = format, format.pixels, s.Display.Aspect
	if s.HasTiming {
		units := int64(s.TimeScale)
		if build := d.slice.x264Build; build >= 0 && build < 44 {
			units *= 2 // Old versions of x264 wrote an incorrect value.
		}
		p.FrameRate, _ = avutil.Reduce(units, int64(s.UnitsInTick)*2, 1<<30)
	}
	d.firstField, d.wasInterlaced = false, true
	d.slice.grid = newGrid(format.width, format.height)
	d.tables = nil
	d.slice.painter = newPainter(format.depth)
	d.slice.emptyBits = 0
	if format.depth == 8 {
		d.slice.emptyBits = 16
	}
	d.filter = newFilter(d.slice.grid, d.slice.painter)
	return nil
}

// visible returns the part of the pictures that the user sees.
func (d *decoder) visible() avutil.Crop {
	s := d.sps
	width, height := s.Size()
	align := func(v int) int { return (v + 15) &^ 15 }
	// The file can have a smaller visible part than the codec.
	if d.width > 0 && d.height > 0 && s.CropTop == 0 && s.CropLeft == 0 && align(d.width) == align(width) &&
		align(d.height) == align(height) && d.width <= width && d.height <= height {
		return avutil.Crop{Right: 16*s.WidthInBlocks - d.width, Bottom: 16*s.HeightInBlocks - d.height}
	}
	d.width, d.height = 0, 0
	return avutil.Crop{Left: s.CropLeft, Top: s.CropTop, Right: s.CropRight, Bottom: s.CropBottom}
}

// unusedPicture returns a picture with tables for the motion. The repair of damaged pictures can use old vectors in these
// tables, thus the order in which the decoder uses the tables again is the same as in FFmpeg.
func (d *decoder) unusedPicture() *picture {
	size := d.slice.grid.size()
	var p *picture
	var late []vectorTable
	for _, old := range d.pictures {
		if old.used != 0 || old == d.beforeKey {
			continue
		}
		old.release()
		if old.motion != nil && len(old.motion.types) == size {
			if old == d.newest {
				late = old.motion.takeTables(late) // FFmpeg keeps these until it has the tables for the new picture.
			} else {
				d.tables = old.motion.takeTables(d.tables)
			}
		} else {
			old.motion = nil
		}
		if p == nil {
			p = old
		}
	}
	if p == nil {
		p = &picture{}
		d.pictures = append(d.pictures, p)
	}
	if p.motion == nil {
		p.motion = &motion{types: make([]blockType, size), qp: make([]int8, size)}
	}
	for list := range 2 {
		table := vectorTable{}
		if last := len(d.tables) - 1; last >= 0 {
			table, d.tables = d.tables[last], d.tables[:last]
		}
		if len(table.vectors) != size {
			table = vectorTable{make([][16]vector, size), make([][4]int8, size)}
		}
		p.motion.vectors[list], p.motion.references[list] = table.vectors, table.references
	}
	d.tables = append(d.tables, late...)
	d.newest = p
	return p
}

// newPicture returns a picture with memory for the samples.
//
// Parameters:
//   - h: the header of the first slice.
//   - packet: the packet of the picture.
func (d *decoder) newPicture(h *header, packet *avcodec.Packet) *picture {
	p := d.unusedPicture()
	*p = picture{pictureFormat: d.format, motion: p.motion, referenceKeys: p.referenceKeys}
	for field := range p.referenceKeys {
		for list := range p.referenceKeys[field] {
			p.referenceKeys[field][list] = p.referenceKeys[field][list][:0]
		}
	}
	p.allocate(d.nextID)
	d.nextID++
	if !d.droppable {
		p.used = d.structure
	}
	p.fieldPicture = d.structure != fullFrame
	p.adaptive = !p.fieldPicture && d.sps.AdaptiveFields
	p.frameNumber = d.order.frameNumber
	p.fieldOrders = [2]int32{unknownPosition, unknownPosition}
	p.order = unknownPosition
	p.recoveryTime = d.messages.recovery
	crop := d.visible()
	d.parameters.Width = 16*d.format.width - crop.Left - crop.Right
	d.parameters.Height = 16*d.format.height - crop.Top - crop.Bottom
	p.frame = avutil.Frame{
		PTS: packet.PTS, Duration: packet.Duration, Source: packet.Source(), Picture: h.pictureType, PixelFormat: d.format.pixels,
		Width: 16 * d.format.width, Height: 16 * d.format.height, Crop: crop,
		SampleAspect: d.parameters.SampleAspect, Color: d.parameters.Color,
	}
	p.discard = packet.Discard
	d.current, d.output = p, nil
	d.status.Start(d.format.width, d.format.height)
	return p
}

// startField prepares for the first slice of a picture or of a field.
//
// Parameters:
//   - h: the header of the slice.
//   - packet: the packet of the slice.
func (d *decoder) startField(h *header, packet *avcodec.Packet) error {
	if err := d.useSets(h.pps); err != nil {
		return err
	}
	s, o := d.sps, &d.order
	if s.HasRestrictions {
		d.delay.delay = max(d.delay.delay, s.ReorderFrames)
	}
	lastStructure, lastDroppable := d.structure, d.droppable
	d.structure, d.droppable = h.structure, !h.isReference
	isField := d.structure != fullFrame
	o.frameNumber, o.low, o.bottomDelta, o.deltas = h.frameNumber, h.low, h.bottomDelta, h.deltas

	if d.firstField && isField && d.structure != lastStructure && d.current.frameNumber == h.frameNumber &&
		lastDroppable != d.droppable {
		d.structure, d.droppable = lastStructure, lastDroppable
		return invalid("pair of fields")
	}
	d.fillGap(h, packet)

	switch {
	case !d.firstField:
		d.firstField = isField
	case !isField || d.structure == lastStructure:
		// The last field has no second field. Do not show it, but keep it as a reference.
		d.missingFields++
		d.current, d.firstField = nil, isField
	default:
		d.missingFields = 0
		if d.current.frameNumber != h.frameNumber || d.current.used&waiting != 0 {
			d.current = nil // This is not the second field of the same picture.
		} else {
			d.firstField = false
		}
	}
	if !isField || d.firstField {
		d.newPicture(h, packet)
	}
	p := d.current
	d.filter.start(p, d.structure)

	fields, correct := o.calculate(s, d.structure, h.isReference)
	if !correct {
		return invalid("position of a picture")
	}
	for i, field := range [2]structure{topField, bottomField} {
		if d.structure&field != 0 {
			p.fieldOrders[i] = int32(fields[i])
		}
	}
	p.order = min(p.fieldOrders[0], p.fieldOrders[1])
	d.marks, d.explicitMarks = append(d.marks[:0], h.marks...), h.explicitMarks
	d.updateRecovery(h)

	// The user gets the picture after its second field.
	if !isField || !d.firstField || d.missingFields > 1 {
		d.setProperties(p)
		d.selectOutput()
	}
	return nil
}

// updateRecovery finds out if the current picture is correct.
//
// Parameters:
//   - h: the header of the first slice.
func (d *decoder) updateRecovery(h *header) {
	p, number := d.current, d.order.frameNumber
	mask := 1<<d.sps.FrameNumberBits - 1
	if count := d.messages.recovery; count >= 0 {
		if number != count || h.kind != intraSlice {
			d.validRecoveryPoint = true
		}
		if d.recoveryNumber < 0 || (d.recoveryNumber-number)&mask > count {
			d.recoveryNumber = (number + count) & mask
			if !d.validRecoveryPoint {
				d.recoveryNumber = number
			}
		}
	}
	if h.key {
		p.frame.Key = true
		p.recovered |= recoveredKey
		d.recovered |= recoveredKey
	}
	if d.recoveryNumber == number && h.isReference {
		d.recoveryNumber = -1
		p.recovered |= recoveredMessage
	}
	p.recovered |= d.recovered
}

// fillGap makes pictures for the frame numbers that are absent in the stream.
//
// Parameters:
//   - h: the header of the current slice.
//   - packet: the packet of the slice.
func (d *decoder) fillGap(h *header, packet *avcodec.Packet) {
	s, o, b := d.sps, &d.order, &d.references
	limit := 1 << s.FrameNumberBits
	if o.frameNumber != o.previousNumber {
		// Do not make pictures that leave the buffer again before the current picture.
		previous := o.previousNumber
		if previous > o.frameNumber {
			previous -= limit
		}
		if o.frameNumber-previous > s.ReferenceFrames {
			if previous = o.frameNumber - s.ReferenceFrames - 1; previous < 0 {
				previous += limit
			}
			o.previousNumber = previous
		}
	}
	for !d.firstField && o.frameNumber != o.previousNumber && o.frameNumber != (o.previousNumber+1)%limit {
		var previous *picture
		if len(b.short) > 0 {
			previous = b.short[0]
		}
		if !s.GapsAllowed {
			d.delay.reset()
		}
		p := d.newPicture(h, packet)
		o.previousNumber = (o.previousNumber + 1) % limit
		p.frameNumber, p.gap = o.previousNumber, !s.GapsAllowed
		d.markReferences(nil, false)
		if len(b.short) == 0 {
			continue
		}
		p = b.short[0]
		if previous != nil && previous.pictureFormat == p.pictureFormat {
			if previous != p {
				p.share(previous)
			}
			p.order = int32(uint32(previous.order) + 2)
			p.fieldOrders = [2]int32{p.order, p.order}
			p.gray = previous.gray
		} else if d.recovered == 0 {
			p.fillGray(0)
			p.gray = true
		}
		p.frameNumber = o.previousNumber
	}
}

// finishField completes the current picture or field.
func (d *decoder) finishField() {
	if !d.settings.skipPixels {
		d.filter.finish()
	}
	o := &d.order
	if !d.droppable {
		d.markReferences(d.marks, d.explicitMarks)
		o.previousHigh, o.previousLow = o.high, o.low
	}
	o.previousOffset, o.previousNumber = o.numberOffset, o.frameNumber
	d.sliceCount = 0
}

// nextDelayed returns the index of the next picture in the output order.
func (d *decoder) nextDelayed() int {
	list, best := d.references.delayed, 0
	for i := 1; i < len(list) && !list[i].startsOrder(); i++ {
		if list[i].order < list[best].order {
			best = i
		}
	}
	return best
}

// startsOrder tells if the output order starts again at a picture.
func (p *picture) startsOrder() bool { return p.frame.Key || p.reset }

// takeDelayed removes a picture from the list of the pictures that the decoder must still show.
//
// Parameters:
//   - i: the index.
func (d *decoder) takeDelayed(i int) *picture {
	b := &d.references
	p := b.delayed[i]
	b.delayed = slices.Delete(b.delayed, i, i+1)
	return p
}

// selectOutput finds the picture that the user gets after the current packet.
func (d *decoder) selectOutput() {
	b, p := &d.references, d.current
	p.reset, d.resetPending = d.resetPending, false
	if d.delay.add(d.sps, int(p.order), p.frame.Picture == avutil.PictureB) {
		p.reset = true
	}
	delay := d.delay.delay
	b.delayed = append(b.delayed, p)
	if p.used == 0 {
		p.used = waiting
	}
	next, count := d.nextDelayed(), len(b.delayed)
	if delay == 0 && b.delayed[0].startsOrder() {
		d.outputPosition = math.MinInt32
	}
	late := b.delayed[next].order < d.outputPosition
	if !late && count <= delay {
		return
	}
	out := d.takeDelayed(next)
	out.used &^= waiting
	if late || count <= delay {
		return
	}
	d.outputPosition = out.order
	if next == 0 && len(b.delayed) > 0 && b.delayed[0].startsOrder() {
		d.outputPosition = math.MinInt32
	}
	if d.useRecovery(out) {
		d.output = out
	}
}

// useRecovery updates the state of the subsequent pictures. It tells if the user can get the picture.
//
// Parameters:
//   - p: the picture.
func (d *decoder) useRecovery(p *picture) bool {
	d.recovered |= p.recovered
	p.recovered |= d.recovered & recoveredMessage
	return p.recovered != 0 || d.settings.showDamaged
}

// flush gives all remaining pictures to the user.
//
// Parameters:
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) flush(emit func(*avutil.Frame) error) error {
	for len(d.references.delayed) > 0 {
		if err := d.showNext(avutil.NoTimestamp, emit); err != nil {
			return err
		}
	}
	return nil
}

// showNext gives the next picture to the user without a new packet.
//
// Parameters:
//   - time: the decoding time of the packet.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) showNext(time int64, emit func(*avutil.Frame) error) error {
	d.current, d.firstField = nil, false
	for len(d.references.delayed) > 0 {
		p := d.takeDelayed(d.nextDelayed())
		p.used &^= waiting
		if !d.useRecovery(p) {
			continue
		}
		if shown, err := d.show(p, time, emit); shown || err != nil {
			return err
		}
	}
	return nil
}

// show gives a picture to the user. It returns false if the user does not want the picture.
//
// Parameters:
//   - p: the picture.
//   - time: the decoding time of the packet that completed the output of the picture.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) show(p *picture, time int64, emit func(*avutil.Frame) error) (bool, error) {
	if d.settings.skipGray && d.hasSamples && p.gray {
		return false, nil
	}
	if p.discard {
		return true, nil
	}
	if !d.settings.skipPixels && (p.fieldOrders[0] == unknownPosition || p.fieldOrders[1] == unknownPosition) {
		p.repeatField(boolInt(p.fieldOrders[0] == unknownPosition))
	}
	f := p.frame
	f.PTS = d.times.Guess(f.PTS, time)
	f.Key = f.Key || p.recoveryTime == 0
	// A later message can have the colors that were not known at the start of the picture.
	color := d.parameters.Color
	color.Override(f.Color)
	f.Color = color
	if mode := d.messages.common.StereoMode(); mode != "" {
		f.Metadata.Set("stereo_mode", mode)
	}
	f.Data = nil
	sampleSize := 1
	if p.depth > 8 {
		sampleSize = 2
	}
	for plane, data := range p.planes {
		f.Data = append(f.Data, data)
		f.Linesize[plane] = p.strides[plane] * sampleSize
	}
	f.SetBuffer(p.buffer)
	if d.settings.crop {
		f.ApplyCrop(d.settings.unaligned)
	}
	defer f.Release()
	return true, emit(&f)
}

// repeatField copies the rows of one field to the other field.
//
// Parameters:
//   - missing: the field that the picture does not have. 0 is the top field.
func (p *picture) repeatField(missing int) {
	for plane, data := range p.planes {
		stride := len(data) / p.rows(plane)
		for y := missing; y < p.rows(plane); y += 2 {
			copy(data[y*stride:][:stride], data[(y^1)*stride:])
		}
	}
}

// rows returns the number of rows in a plane.
//
// Parameters:
//   - plane: the plane.
func (f *pictureFormat) rows(plane int) int {
	_, height := f.planeSize(plane)
	return height
}
