// MPEG-1 and MPEG-2 video decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12dec.c in FFmpeg 9.1.

package mpegvideo

import (
	"bytes"
	"math"
	"runtime"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	common := []string{"flags", "flags2", "skip_frame", "skip_idct", "threads"}
	for _, description := range []avcodec.Descriptor{
		{Name: "mpeg1video", LongName: "MPEG-1 video", ID: avcodec.MPEG1Video, Options: common},
		{Name: "mpeg2video", LongName: "MPEG-2 video", ID: avcodec.MPEG2Video, Options: append([]string{"cc_format"}, common...),
			Preferred: true},
		{Name: "mpegvideo", LongName: "MPEG-1 video", ID: avcodec.MPEG2Video, Options: common},
	} {
		description.Type = avcodec.Video
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: description, New: newDecoder})
	}
}

// These are the codes for special types of streams in some files.
const (
	tagVCR2 = 'V' | 'C'<<8 | 'R'<<16 | '2'<<24 // ATI VCR 2. It has no sequence headers, and the chroma planes are exchanged.
	tagBW10 = 'B' | 'W'<<8 | '1'<<16 | '0'<<24 // Broadway MPEG. It has no sequence headers.
	tagSLIF = 'S' | 'L'<<8 | 'I'<<16 | 'F'<<24 // Pinnacle Studio.
	tagAVmp = 'A' | 'V'<<8 | 'm'<<16 | 'p'<<24 // Avid.
)

// stage tells which part of a picture the decoder found last.
type stage int

const (
	stageHeaders stage = iota // No picture yet.
	stagePicture              // The header of a picture.
	stageSlices
)

// settings has the options of the decoder.
type settings struct {
	lowDelay      bool // The output is in the order of the stream.
	showAll       bool // Also show the pictures before the first I picture.
	skipPictures  avcodec.Discard
	skipTransform avcodec.Discard
	threads       int
}

// decoder makes pictures from the packets of an MPEG-1 or MPEG-2 stream.
type decoder struct {
	parameters avcodec.Parameters
	settings   settings
	times      avcodec.TimeGuesser

	// These fields have the elements in the headers.
	sequence sequence
	coding   coding
	pan      avcodec.FramePanScan
	user     userData
	timecode int64 // The time code of the last group. It is negative if a picture got it already.

	stage         stage
	isReady       bool // The layout is known.
	isFirstField  bool // The last picture is a field, and the second field did not start.
	isNewPicture  bool // The current picture has no slice yet.
	isClosedGroup bool // The B pictures after the first I picture do not use the last group.
	isSynchronous bool // The decoder found a position where the decoding can start.
	hasExtradata  bool // The decoder must read the extradata before the first packet.
	usesTMPGEnc   bool // The encoder is TMPGEnc. The headers have incorrect values.
	isRepaired    bool // The current picture needs no more repair.

	layout              layout
	current, last, next *picture // The picture that the decoder makes, and the two pictures for its predictions.
	pictures            []*picture

	// These fields are for the repair of damaged pictures. The index is the number of a macroblock.
	status  conceal.Status
	types   []macroblockType
	skipped []bool // The macroblock has no data in the stream, or is in a B picture.

	workers []*slice
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: cc_format is the format of the closed captions. The value auto selects the first format in the stream.
//     skip_frame and skip_idct tell which pictures the user does not need, or needs only without details. threads is the
//     number of slices that the decoder decodes at the same time.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	const showAll = 1 << 22
	flags := avutil.Flags(options, "flags2", 0, map[string]int{"showall": showAll})
	d := &decoder{
		parameters: *stream,
		settings: settings{
			lowDelay: avcodec.ReadFlags(options).Has(avcodec.FlagLowDelay), showAll: flags&showAll != 0,
			skipPictures: avcodec.ReadDiscard(options, "skip_frame"), skipTransform: avcodec.ReadDiscard(options, "skip_idct"),
			threads: options.NamedInt("threads", 0, 0, math.MaxUint16, map[string]int{"auto": 0}),
		},
		hasExtradata: len(stream.Extradata) > 0,
	}
	d.parameters.RateLimits = avcodec.RateLimits{}
	d.user.format = avutil.Choice(options, "cc_format", captionsAuto, captionFormats)
	d.user.active = -1
	d.sequence.chroma = 1
	d.parameters.Color.Range = avutil.RangeLimited
	if d.settings.threads == 0 {
		d.settings.threads = runtime.GOMAXPROCS(0)
	}
	return d, nil
}

// Parameters implements [avcodec.Decoder].
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// CodedSize implements [avcodec.SizeFinder]. FFmpeg does not include the margin of the picture for these codecs.
func (d *decoder) CodedSize() (width, height int) { return d.layout.width, d.layout.height }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	time := int64(avutil.NoTimestamp)
	if packet != nil {
		time = packet.DTS
	}
	if packet == nil || len(packet.Data) == 0 || bytes.Equal(packet.Data, []byte{0, 0, 1, codeSequenceEnd & 0xFF}) {
		if d.sequence.lowDelay || d.next == nil {
			return nil
		}
		final := d.next
		d.next = nil
		return d.show(final, time, emit)
	}
	if tag := d.parameters.Tag; !d.isReady && (tag == tagVCR2 || tag == tagBW10) {
		d.startWithoutHeaders()
	}
	if d.hasExtradata {
		d.hasExtradata = false
		_, _ = d.decodeUnits(d.parameters.Extradata, nil)
	}
	shown, err := d.decodeUnits(packet.Data, packet)
	if err != nil {
		d.current = nil
		return err
	}
	if shown == nil {
		return nil
	}
	d.current = nil
	if f := &shown.frame; d.timecode >= 0 {
		code := avcodec.FrameGroupTimecode{Code: d.timecode}
		f.SideData = append(f.SideData, code)
		f.Metadata.Set("timecode", code.String())
		d.timecode = -1
	}
	return d.show(shown, time, emit)
}

// decodeUnits decodes all parts of a packet. It returns the picture that the user gets next, or nil.
//
// Parameters:
//   - data: the data.
//   - packet: the packet with the data. It is nil for the extradata.
func (d *decoder) decodeUnits(data []byte, packet *avcodec.Packet) (*picture, error) {
	d.stage = stageHeaders
	skips, hasPicture := false, false
	c := &d.coding
	for at := 0; ; {
		used, code := avcodec.NextCode(data[at:], 0xFFFFFFFF)
		at += used
		if code >= codeNone {
			var shown *picture
			if !skips {
				shown = d.finishPicture()
			}
			c.kind = avutil.PictureUnknown
			return shown, nil
		}
		unit := data[at:]
		switch {
		case code == codeSequence && d.stage == stageHeaders:
			r := bitio.NewReader(unit)
			_ = d.readSequence(&r) // The decoder possibly knows the old header.
			d.isSynchronous = d.isSynchronous || packet != nil
		case code == codePicture:
			if hasPicture && c.structure == avcodec.StructureFrame {
				continue // This header is not correct. There are streams that have it.
			}
			hasPicture = true
			if packet == nil {
				if d.parameters.Tag == tagAVmp {
					continue
				}
				return nil, invalid("position of a picture")
			}
			if err := d.readPictureHeader(unit); err != nil {
				return nil, err
			}
		case code == codeExtension:
			d.readExtension(unit)
		case code == codeUserData:
			const mark, searched = "\x00TMPGEXS\x00", 28
			if len(unit) > searched+1 && bytes.Contains(unit[:searched], []byte(mark)) {
				d.usesTMPGEnc = true
			}
			d.user.read(unit, c.topFieldFirst)
		case code == codeGroup && d.stage == stageHeaders:
			d.readGroup(unit)
		case code >= codeFirstSlice && code <= codeLastSlice && d.stage != stageHeaders:
			if d.stage == stagePicture {
				d.checkPictureHeader()
			}
			d.stage = stageSlices
			y, err := d.findRow(code, unit)
			if err != nil {
				return nil, err
			}
			if d.skipsPicture() {
				skips = true
				continue
			}
			if !d.isReady || c.kind == avutil.PictureUnknown {
				continue
			}
			if d.isNewPicture {
				skips, d.isNewPicture = false, false
				if err := d.startPicture(packet, len(data)); err != nil {
					return nil, err
				}
				if size := d.decodeParallel(data, at, y); size > 0 {
					at += size
					continue
				}
			}
			if d.current == nil {
				return nil, invalid("slice without a picture")
			}
			at += d.decodeSlice(unit, y)
		}
	}
}

// readPictureHeader reads the header of a picture. It also uses the headers of the sequence.
//
// Parameters:
//   - data: the data after the start code.
func (d *decoder) readPictureHeader(data []byte) error {
	if d.sequence.width <= 0 || d.sequence.height <= 0 {
		return invalid("size of the pictures")
	}
	if d.usesTMPGEnc {
		d.coding.precision, d.coding.intraWeights[0][0] = 3, 1
	}
	if d.stage == stagePicture {
		return nil
	}
	if err := d.useSequence(); err != nil {
		return err
	}
	r := bitio.NewReader(data)
	d.coding.readPicture(&r)
	d.isNewPicture = true
	d.stage = stagePicture
	return nil
}

// useSequence changes the format of the pictures to agree with the headers.
func (d *decoder) useSequence() error {
	s, p := &d.sequence, &d.parameters
	p.SampleAspect = s.sampleAspect()
	if avutil.CheckAspect(s.width, s.height, p.SampleAspect) != nil {
		p.SampleAspect = avutil.Rational{Den: 1}
	}
	if s.hasColor {
		p.Color.Primaries, p.Color.Transfer, p.Color.Space = s.color.Primaries, s.color.Transfer, s.color.Space
	}
	l := newLayout(s)
	if old := d.layout; d.isReady && old.width == l.width && old.height == l.height && old.pixels == l.pixels && old.rows == l.rows {
		return nil
	}
	if d.isReady {
		d.dropPictures()
		d.isReady = false
	}
	if err := avutil.CheckImageSize(s.width, s.height); err != nil {
		return err
	}
	d.start(l)
	s.describe(p)
	p.FrameRate, p.ID = s.frameRate(), avcodec.MPEG1Video
	if s.isMPEG2 {
		p.ID = avcodec.MPEG2Video
	} else if s.bitRate != 0 {
		p.BitRate = 400 * int64(s.bitRate)
	}
	return nil
}

// start prepares for pictures with a different format.
//
// Parameters:
//   - l: the format.
func (d *decoder) start(l layout) {
	d.layout, d.isReady = l, true
	d.workers = nil
	d.types, d.skipped = make([]macroblockType, l.columns*l.rows), make([]bool, l.columns*l.rows)
	d.status.Skipped = d.skipped
}

// startWithoutHeaders prepares for a stream without sequence headers.
func (d *decoder) startWithoutHeaders() {
	p, c := &d.parameters, &d.coding
	if avutil.CheckImageSize(p.Width, p.Height) != nil {
		return
	}
	s := &d.sequence
	*s = sequence{
		width: p.Width, height: p.Height, chroma: 1, progressive: true, lowDelay: true, isMPEG2: p.Tag == tagVCR2,
		aspect: s.aspect, rate: s.rate, color: s.color, hasColor: s.hasColor, displayed: s.displayed,
	}
	c.resetWeights(true)
	c.resetWeights(false)
	c.isMPEG2, c.progressive, c.frameOnly, c.structure = s.isMPEG2, true, true, avcodec.StructureFrame
	d.isFirstField = false
	d.start(newLayout(s))
	p.VideoDelay, p.PixelFormat = 0, s.format()
}

// checkPictureHeader corrects the elements of a header that do not agree. It also finds which field the picture is.
func (d *decoder) checkPictureHeader() {
	c := &d.coding
	if d.sequence.progressive {
		c.progressive = true
	}
	if c.structure == avcodec.StructureUnknown || c.progressive {
		c.structure = avcodec.StructureFrame
	}
	d.isFirstField = c.structure != avcodec.StructureFrame && !d.isFirstField
	if c.structure != avcodec.StructureFrame {
		clear(d.skipped)
	}
}

// mostRows is the largest number of rows for which the start code of a slice has the complete position.
const mostRows = 2800 / blockSize

// findRow returns the row of the first macroblock of a slice in the frame.
//
// Parameters:
//   - code: the start code.
//   - data: the data after the code.
func (d *decoder) findRow(code uint32, data []byte) (int, error) {
	if len(data) < 2 {
		return 0, invalid("size of a slice")
	}
	y := int(code - codeFirstSlice)
	if d.coding.isMPEG2 && d.layout.rows > mostRows {
		y += int(data[0]&0xE0) << 2
	}
	switch d.coding.structure {
	case avcodec.StructureTopField:
		y *= 2
	case avcodec.StructureBottomField:
		y = 2*y + 1
	}
	if y >= d.layout.rows {
		return 0, invalid("position of a slice")
	}
	return y, nil
}

// skipsPicture tells if the decoder must ignore the current picture, because its references are not known or because the
// user does not need it.
func (d *decoder) skipsPicture() bool {
	kind := d.coding.kind
	if d.last == nil && kind == avutil.PictureB && !d.isClosedGroup {
		return true
	}
	if kind == avutil.PictureI || d.settings.showAll {
		d.isSynchronous = true
	}
	if d.next == nil && kind == avutil.PictureP && !d.isSynchronous {
		return true
	}
	return skips(d.settings.skipPictures, kind)
}

// skips tells if a level includes a picture.
//
// Parameters:
//   - level: the pictures that the user does not need.
//   - kind: the type of the picture.
func skips(level avcodec.Discard, kind avutil.PictureType) bool {
	return level >= avcodec.DiscardUnreferenced && kind == avutil.PictureB ||
		level >= avcodec.DiscardNonKey && kind != avutil.PictureI || level >= avcodec.DiscardAll
}

// finishPicture completes the current picture. It returns the picture that the user gets next, or nil.
func (d *decoder) finishPicture() *picture {
	if !d.isReady || d.current == nil || d.isFirstField || d.isNewPicture {
		return nil
	}
	d.repair()
	if d.coding.kind == avutil.PictureB || d.sequence.lowDelay {
		return d.current
	}
	if d.last != nil && !d.last.dummy {
		return d.last
	}
	return nil
}
