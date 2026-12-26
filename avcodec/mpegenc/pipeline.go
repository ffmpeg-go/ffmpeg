// Order of the pictures and the steps to encode a picture
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_enc.c in FFmpeg 9.1.

package mpegenc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// pipeline has the pictures that wait and the state between two pictures.
type pipeline struct {
	inputs    [maxBCount + 1]*picture // The pictures in the order of the display.
	reordered [maxBCount + 1]*picture // The pictures with a type, in the order of the bitstream.
	unused    []*picture

	smallFrames []*avutil.Frame // The copies of the pictures for [encoder.countBest].

	inputCount, codedCount int
	groupPosition          int   // The number of pictures after the last I-picture.
	lastTime               int64 // The time of the last frame from the user.
	firstDelay             int64 // The time between the first two frames.
	decodeTime             int64 // The time to decode the next picture that is not a B-picture.

	lastPictureKind, lastReferenceKind avutil.PictureType
	lastLambdas                        [pictureKinds]int
	nextLambda                         int  // The factor for a picture that the encoder encodes again, or zero.
	ignoresLimit                       bool // The quantizer can be larger than the limit of the user.
	totalBits                          int64
	frameBits, stuffingBits            int
	macroblockInfo                     []byte // The positions of macroblocks in the packet. Refer to [h263Video.startMacroblock].
	delayPosition                      int    // The position of the delay of the buffer in the header.
	totalErrors                        [3]int64
	output                             []byte
	statisticsLine                     string
}

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		_, err := e.advance(frame, 0, emit)
		return err
	}
	for isCoded := true; isCoded; {
		var err error
		if isCoded, err = e.advance(nil, 0, emit); err != nil {
			return err
		}
	}
	return nil
}

// Statistics returns the results of the last picture for the second pass.
func (e *encoder) Statistics() string { return e.statisticsLine }

// advance adds a frame and encodes the next picture if it is ready. It tells if there was a picture.
//
// Parameters:
//   - frame: the frame, or nil after the last one.
//   - scale: the Lagrange factor of the frame, or zero to use the value from the options.
//   - emit: gets the packet.
func (e *encoder) advance(frame *avutil.Frame, scale int, emit func(*avcodec.Packet) error) (isCoded bool, err error) {
	e.groupPosition++
	e.ignoresLimit = false
	if err = e.addFrame(frame, scale); err != nil {
		return false, err
	}
	if err = e.selectPicture(); err != nil {
		return false, err
	}
	if e.current == nil {
		e.frameBits = 0
		return false, nil
	}
	err = e.encodeCurrent(emit)
	e.release(e.current)
	e.current = nil
	return true, err
}

// addFrame copies a frame to the queue of pictures.
//
// Parameters:
//   - frame, scale: refer to [encoder.advance].
func (e *encoder) addFrame(frame *avutil.Frame, scale int) error {
	delay := e.options.bPictures
	if delay == 0 && !e.lowDelay {
		delay = 1
	}
	shift := 1
	var p *picture
	if frame != nil {
		pts, err := e.checkTime(frame.PTS)
		if err != nil {
			return err
		}
		if frame.Width != e.width || frame.Height != e.height || frame.PixelFormat != e.parameters.PixelFormat {
			return fmt.Errorf("change of the frame format: %w", avutil.ErrUnsupported)
		}
		p = e.newPicture()
		p.references = 1
		p.pts, p.duration, p.number, p.kind = pts, frame.Duration, e.inputCount-1, frame.Picture
		p.topFieldFirst, p.sideData = frame.TopFieldFirst, frame.SideData
		if p.quality = scale; scale == 0 {
			p.quality = e.options.quality
		}
		e.copyPixels(p, frame)
	} else if e.reordered[1] == nil {
		// Move the first picture to the start of the queue.
		for shift = 0; shift < delay+1 && e.inputs[shift] == nil; {
			shift++
		}
		delay -= shift - 1
	}
	copy(e.inputs[:], e.inputs[shift:])
	clear(e.inputs[maxBCount+1-shift:])
	e.inputs[delay] = p
	return nil
}

// checkTime returns the time of a frame. If it is not known, the result is an estimate.
//
// Parameters:
//   - pts: the time from the user.
func (e *encoder) checkTime(pts int64) (int64, error) {
	e.inputCount++
	last := e.lastTime
	switch {
	case pts == avutil.NoTimestamp && last == avutil.NoTimestamp:
		return int64(e.inputCount - 1), nil
	case pts == avutil.NoTimestamp:
		pts = last + 1
	case e.isMPEG4 && max(pts, -pts) > math.MaxInt64/2/int64(e.timeBase.Num):
		return 0, fmt.Errorf("pts %d is out of the supported range", pts)
	case last != avutil.NoTimestamp && pts <= last:
		return 0, fmt.Errorf("Invalid pts (%d) <= last (%d)", pts, last)
	case last != avutil.NoTimestamp && !e.lowDelay && e.inputCount == 2:
		e.firstDelay = pts - last
	}
	e.lastTime = pts
	return pts, nil
}

// copyPixels copies the pixels of a frame and repeats the pixels at the edges.
//
// An interlaced MPEG-2 picture has an even number of macroblock rows. If the frame has an odd number of complete rows,
// FFmpeg reads memory below the frame for the last row, and thus its output is not defined. This function repeats the pixels.
//
// Parameters:
//   - p: gets the pixels.
//   - frame: the frame.
func (e *encoder) copyPixels(p *picture, frame *avutil.Frame) {
	for i := range p.source {
		width, height := e.width, e.height
		if i > 0 {
			width, height = (width+int(e.chromaColumnShift))>>e.chromaColumnShift, (height+int(e.chromaShift))>>e.chromaShift
		}
		dst := &p.source[i]
		for y := range height {
			row := y
			if e.upsideDown {
				row = height - 1 - y
			}
			copy(dst.at(0, y)[:width], frame.Data[i][row*frame.Linesize[i]:])
		}
		dst.extend(width, height)
	}
}

// selectPicture moves the next picture for the bitstream to the field current. The field is nil if no picture is ready.
func (e *encoder) selectPicture() error {
	copy(e.reordered[:], e.reordered[1:])
	e.reordered[maxBCount] = nil
	if e.reordered[0] == nil && e.inputs[0] != nil {
		if err := e.reorder(); err != nil {
			return err
		}
	}
	if e.current = e.reordered[0]; e.current != nil {
		e.reordered[0] = nil
		e.pictureNumber = e.current.number
	}
	return nil
}

// take moves a picture from the queue of inputs to the end of the reordered pictures.
//
// Parameters:
//   - from, to: the positions in the two queues.
//   - kind: the type of the picture.
func (e *encoder) take(from, to int, kind avutil.PictureType) {
	p := e.inputs[from]
	e.inputs[from], e.reordered[to] = nil, p
	p.kind, p.coded = kind, e.codedCount
	e.codedCount++
}

// reorder selects the types of the next pictures.
func (e *encoder) reorder() error {
	o := &e.options
	if (o.skipThreshold != 0 || o.skipFactor != 0) && e.groupPosition < o.pictureGroup && e.next != nil && e.canSkip(e.inputs[0]) {
		e.release(e.inputs[0])
		e.inputs[0] = nil
		e.rates.updateBuffer(0)
		return nil
	}
	if e.next == nil || e.intraOnly {
		e.take(0, 0, avutil.PictureI)
		return nil
	}
	count, err := e.countB()
	if err != nil {
		return err
	}
	kind := e.inputs[count].kind
	if kind == avutil.PictureB && count == o.bPictures {
		e.warn("warning, too many B-frames in a row")
	}
	closed := o.flags.Has(avcodec.FlagClosedGroup)
	if e.groupPosition+count >= o.pictureGroup {
		if o.has(flagStrictGroup) && o.pictureGroup > e.groupPosition {
			count = o.pictureGroup - e.groupPosition - 1
		} else {
			if closed {
				count = 0
			}
			e.inputs[count].kind = avutil.PictureI
		}
	}
	if closed && count > 0 && e.inputs[count].kind == avutil.PictureI {
		count--
	}
	if kind = e.inputs[count].kind; kind != avutil.PictureI {
		kind = avutil.PictureP
	}
	e.take(count, 0, kind)
	for i := range count {
		e.take(i, i+1, avutil.PictureB)
	}
	return nil
}

// countB selects the number of B-pictures before the next picture of a different type.
func (e *encoder) countB() (count int, err error) {
	o := &e.options
	if entries := e.rates.entries; entries != nil {
		for i, p := range e.inputs[:o.bPictures+1] {
			number := e.inputs[0].number + i
			if number >= len(entries) {
				break
			}
			if p == nil {
				entries[number-1].kind = 2
				break
			}
			p.kind = avutil.PictureType("?IPB"[entries[number].kind])
		}
	}
	switch o.bStrategy {
	case 0:
		for count = o.bPictures; count > 0 && e.inputs[count] == nil; {
			count--
		}
	case 1:
		count = e.countSimilar()
	case 2:
		if count, err = e.countBest(); err != nil {
			e.release(e.inputs[0])
			e.inputs[0] = nil
			return 0, err
		}
	}
	if m, isMPEG4 := e.format.(*mpeg4); isMPEG4 {
		for count > 0 && e.inputs[count].pts*int64(e.timeBase.Num)-m.lastTime > math.MaxUint16 {
			count--
		}
	}
	for i := count - 1; i >= 0; i-- {
		if kind := e.inputs[i].kind; kind != avutil.PictureUnknown && kind != avutil.PictureB {
			count = i
		}
	}
	return count, nil
}

// countSimilar counts the pictures before a picture that is very different.
func (e *encoder) countSimilar() int {
	inputs := e.inputs[:e.options.bPictures+1]
	for i, p := range inputs {
		if i > 0 && p != nil && p.intraScore == 0 {
			p.intraScore = e.countIntra(&p.source[0], &inputs[i-1].source[0]) + 1
		}
	}
	end := 0
	for end < len(inputs) && inputs[end] != nil && inputs[end].intraScore-1 <= e.mbCount/e.options.bSensitivity {
		end++
	}
	count := max(0, end-1)
	for _, p := range inputs[:count+1] {
		p.intraScore = 0
	}
	return count
}

// countIntra counts the macroblocks that are easier to encode without the last picture.
//
// Parameters:
//   - source, reference: the luma of the two pictures.
func (e *encoder) countIntra(source, reference *plane) (count int) {
	for y := 0; y+16 <= e.height; y += 16 {
		for x := 0; x+16 <= e.width; x += 16 {
			pixels := source.at(x, y)
			difference := sad16.Best(pixels, reference.at(x, y), e.stride, 16)
			mean := (addPixels16.Best(pixels, e.stride) + 128) >> 8
			noise := 0
			for row := range 16 {
				for _, v := range pixels[row*e.stride:][:16] {
					noise += absolute(int(v) - mean)
				}
			}
			if noise+500 < difference {
				count++
			}
		}
	}
	return count
}

// countBest encodes small copies of the next pictures with each possible number of B-pictures, and selects the best number.
func (e *encoder) countBest() (int, error) {
	o, limit := &e.options, e.options.bPictures
	pLambda, bLambda := e.lastLambdas[2], e.lastLambdas[3]
	if bLambda == 0 {
		bLambda = pLambda
	}
	lambda2 := (bLambda*bLambda + lambdaScale/2) >> lambdaShift
	if e.smallFrames == nil {
		e.smallFrames = make([]*avutil.Frame, limit+2)
		for i := range e.smallFrames {
			f := &avutil.Frame{PixelFormat: avutil.PixelFormatYUV420P, Width: e.width >> o.bScale, Height: e.height >> o.bScale, PTS: avutil.NoTimestamp}
			if err := f.AllocateImage(); err != nil {
				return 0, err
			}
			e.smallFrames[i] = f
		}
	}
	frames := e.smallFrames
	shrink(frames[0], &e.next.planes, o.bScale)
	for i, f := range frames[1:] {
		if p := e.inputs[i]; p != nil {
			shrink(f, &p.source, o.bScale)
		} // As in FFmpeg, the frame keeps the pixels of the last call after the end of the video.
	}

	best, bestScore := -1, int64(math.MaxInt64)
	for count := range limit + 1 {
		if e.inputs[count] == nil {
			break
		}
		size, score := 0, int64(0)
		small, err := e.newSmallEncoder(frames[0])
		if err != nil {
			return 0, err
		}
		add := func(p *avcodec.Packet) error {
			size += len(p.Data)
			return nil
		}
		frames[0].Picture = avutil.PictureI
		if _, err := small.advance(frames[0], qpToLambda, add); err != nil {
			return 0, err
		}
		for i, f := range frames[1:] {
			lambda := bLambda
			if f.Picture = avutil.PictureB; i%(count+1) == count || i == limit {
				f.Picture, lambda = avutil.PictureP, pLambda
			}
			size = 0
			if _, err := small.advance(f, lambda, add); err != nil {
				return 0, err
			}
			score += int64(size*lambda2) >> (lambdaShift - 3)
		}
		size = 0
		if err := small.Encode(nil, add); err != nil {
			return 0, err
		}
		score += int64(size*lambda2) >> (lambdaShift - 3)
		for _, v := range small.totalErrors {
			score += v
		}
		if score < bestScore {
			best, bestScore = count, score
		}
	}
	return best, nil
}

// newSmallEncoder makes an encoder of the same type for an experiment.
//
// Parameters:
//   - frame: a frame with the size of the pictures.
func (e *encoder) newSmallEncoder(frame *avutil.Frame) (*encoder, error) {
	o, number := &e.options, func(v int) string { return fmt.Sprint(v) }
	flags := avcodec.FlagQuality | avcodec.FlagPSNR | o.flags&avcodec.FlagQuarterPixel
	made, err := e.remake(&avcodec.Parameters{
		Type: avcodec.Video, PixelFormat: frame.PixelFormat, Width: frame.Width, Height: frame.Height, TimeBase: e.timeBase,
	}, avutil.NewOptions(map[string]string{
		"flags": number(int(flags)), "mbd": number(int(o.decision)), "bf": number(o.bPictures), "threads": "1",
		"cmp": number(int(o.compareFull)), "mbcmp": number(int(o.compareFinal)), "subcmp": number(int(o.compareSub)),
	}))
	if err != nil {
		return nil, err
	}
	return made.(*encoder), nil
}

// shrink copies a picture and makes it smaller.
//
// Parameters:
//   - dst: gets the picture.
//   - src: the picture.
//   - scale: the number of times to divide the size by two.
func shrink(dst *avutil.Frame, src *[3]plane, scale uint) {
	for i := range src {
		width, height := dst.Width, dst.Height
		if i > 0 {
			width, height = width/2, height/2
		}
		size := 1 << scale
		for y := range height {
			row := dst.Data[i][y*dst.Linesize[i]:][:width]
			for x := range row {
				sum := 1 << (2 * scale) >> 1
				for line := range size {
					for _, v := range src[i].at(x*size, y*size+line)[:size] {
						sum += int(v)
					}
				}
				row[x] = byte(sum >> (2 * scale))
			}
		}
	}
}

// canSkip tells if a picture is almost the same as the last picture in the bitstream.
//
// Parameters:
//   - p: the picture.
func (e *encoder) canSkip(p *picture) bool {
	exponent := absolute(e.options.skipExponent)
	compare := e.compareSkip.difference[blocks.Size8]
	score := int64(0)
	for i := range p.source {
		a, b := &p.source[i], &e.next.planes[i]
		columns, rows := e.mbWidth, e.mbHeight
		if i == 0 {
			columns, rows = columns*2, rows*2
		}
		for y := range rows {
			for x := range columns {
				v := int64(compare(e.slices[0], a.at(8*x, 8*y), b.at(8*x, 8*y), a.stride, 8))
				switch exponent {
				case 0:
					score = max(score, v)
				case 1:
					score += max(v, -v)
				case 2:
					score += v * v
				case 3:
					score += max(v*v*v, -v*v*v)
				case 4:
					score += v * v * v * v
				}
			}
		}
	}
	if e.options.skipExponent < 0 {
		score = int64(libm.Pow(float64(score)/float64(e.mbCount), -1/float64(e.options.skipExponent)))
	}
	return score < int64(e.options.skipThreshold) || score < int64(e.options.skipFactor)*int64(e.base.lambda)>>8
}

// startCurrent updates the reference pictures and the noise reduction for the current picture.
func (e *encoder) startCurrent() {
	p := e.current
	e.kind, e.topFieldFirst = p.kind, p.topFieldFirst
	if e.kind != avutil.PictureB {
		e.release(e.previous)
		e.previous, e.next = e.next, p
		p.references++
	}
	if e.options.noiseReduction == 0 {
		return
	}
	noise := &e.slices[0].noise
	for kind := range 2 {
		sums := &noise.sums[kind]
		if noise.counts[kind] > 1<<16 {
			noise.counts[kind] >>= 1
			for i := range sums {
				sums[i] >>= 1
			}
		}
		for i, sum := range sums {
			e.noiseOffsets[kind][i] = (e.options.noiseReduction*noise.counts[kind] + int(sum/2)) / int(sum+1)
		}
	}
}

// encodeCurrent encodes the current picture and makes its packet.
//
// Parameters:
//   - emit: gets the packet.
func (e *encoder) encodeCurrent(emit func(*avcodec.Packet) error) error {
	e.startCurrent()
	first := e.slices[0]
	for {
		if err := e.encodePicture(); err != nil {
			return err
		}
		e.lastPictureKind = e.kind
		e.lastLambdas[kindIndex(e.kind)] = e.current.quality
		if e.kind != avutil.PictureB {
			e.lastReferenceKind = e.kind
			if e.unrestricted && !e.intraOnly {
				for i := range e.current.planes {
					p := &e.current.planes[i]
					p.extend(p.width, p.height)
				}
			}
		}
		if !e.isTooLarge(first.bits[0].Len()) {
			break
		}
		e.prepareRetry()
	}
	e.base = quality{first.qscale, first.lambda, first.lambda2}

	if e.options.flags.Has(avcodec.FlagFirstPass) {
		e.writeStatistics()
	}
	errorCount := 0
	if e.options.flags.Has(avcodec.FlagPSNR) {
		errorCount = 3
		for i, v := range first.errors {
			e.totalErrors[i] += int64(v)
		}
	}
	w := &first.bits[0]
	e.frameBits = w.Len()
	stuffing := e.rates.updateBuffer(e.frameBits)
	if stuffing > 0 && !e.format.writeStuffing(w, stuffing) {
		e.warn("vbv buffer overflow")
		stuffing = 0
	}
	e.stuffingBits, e.frameBits = 8*stuffing, w.Len()
	e.output = w.Bytes()

	p := &avcodec.Packet{PTS: e.current.pts, DTS: e.current.pts, Duration: e.current.duration, Key: e.kind == avutil.PictureI}
	if e.macroblockInfo != nil {
		p.SideData.Set(avcodec.SideH263Macroblocks, e.macroblockInfo)
		e.macroblockInfo = nil
	}
	p.SideData.Set(avcodec.SideQualityStats, makeQualityStats(e.current.quality, first.errors[:errorCount], e.kind))
	e.setBufferDelay(p)
	e.totalBits += int64(e.frameBits)
	if !e.lowDelay && e.kind != avutil.PictureB {
		if p.DTS = e.decodeTime; e.current.coded == 0 {
			p.DTS = p.PTS - e.firstDelay
		}
		e.decodeTime = p.PTS
	}
	p.Allocate(len(e.output))
	copy(p.Data, e.output)
	defer p.Release()
	return emit(p)
}

// makeQualityStats makes the side data with the quality of a picture.
//
// Parameters:
//   - lambda: the Lagrange factor.
//   - squares: the sum of the squared errors of each plane. It is empty if the user does not need it.
//   - kind: the type of the picture.
func makeQualityStats(lambda int, squares []int, kind avutil.PictureType) []byte {
	data := binary.LittleEndian.AppendUint32(nil, uint32(lambda))
	data = append(data, byte(kindIndex(kind)), byte(len(squares)), 0, 0)
	for _, v := range squares {
		data = binary.LittleEndian.AppendUint64(data, uint64(v))
	}
	return data
}

// isTooLarge tells if a picture does not fit in the buffer of the decoder and a larger quantizer is possible.
//
// Parameters:
//   - size: the number of bits.
func (e *encoder) isTooLarge(size int) bool {
	o := &e.options.rates
	if o.buffer == 0 {
		return false
	}
	level := e.rates.buffer
	limit := int(max(float64(level*float64(o.bufferUse)), level-500))
	return size > limit && e.slices[0].lambda < o.highest
}

// prepareRetry selects a larger quantizer and removes the changes that the encoder made for the picture.
func (e *encoder) prepareRetry() {
	s := e.slices[0]
	step := (1 << (lambdaShift + 7)) / 139
	if e.options.decision == decideRate || e.options.trellis {
		step = 1
	}
	increase := func(lambda int) int { return max(lambda+step, lambda*(s.qscale+1)/s.qscale) }
	e.nextLambda = increase(s.lambda)
	if e.adaptive {
		for i, v := range e.lambdas {
			e.lambdas[i] = increase(v)
		}
	}
	if e.kind == avutil.PictureP && e.alternatesRounding {
		e.noRounding = !e.noRounding
	}
	if e.kind != avutil.PictureB {
		e.format.restorePicture(e)
	}
	e.ignoresLimit = true
	e.base = quality{s.qscale, s.lambda, s.lambda2}
}

// setBufferDelay writes the level of the buffer of the decoder to the header if the bit rate is constant.
//
// Parameters:
//   - p: gets the value as side data.
func (e *encoder) setBufferDelay(p *avcodec.Packet) {
	o := &e.options.rates
	if e.family != familyMPEG || o.largest == 0 || o.smallest != o.largest || 90000*int64(o.buffer-1) > o.largest*0xFFFF {
		return
	}
	size := e.frameBits - 8*(e.delayPosition-1)
	bits := e.rates.buffer + float64(size) - float64(float64(o.largest)*e.timeBase.Float())
	if bits < 0 {
		e.warn("Internal error, negative bits")
	}
	delay := int(float64(bits*90000) / float64(o.largest))
	delay = max(delay, int((int64(size)*90000+o.largest-1)/o.largest))
	at := e.output[e.delayPosition:]
	at[0] = at[0]&0xF8 | byte(delay>>13)
	at[1] = byte(delay >> 5)
	at[2] = at[2]&7 | byte(delay<<3)
	p.SideData.Set(avcodec.SideCPBProperties, avcodec.PackSideData(avcodec.CodedPicture{Delay: uint64(delay) * 300}))
}

// writeStatistics makes the line with the results of the picture for the second pass.
func (e *encoder) writeStatistics() {
	s := &e.slices[0].statistics
	e.statisticsLine = fmt.Sprintf("in:%d out:%d type:%d q:%d itex:%d ptex:%d mv:%d misc:%d "+
		"fcode:%d bcode:%d mc-var:%d var:%d icount:%d hbits:%d;\n",
		e.current.number, e.current.coded, kindIndex(e.kind), e.current.quality, s.intraBits, s.interBits, s.vectorBits, s.otherBits,
		e.forwardCode, e.backwardCode, e.differenceSum, e.varianceSum, s.intraCount, e.headerBits)
}

// updateQuantizer calculates the quantizer of the picture from the Lagrange factor.
//
// Parameters:
//   - lambda: the factor.
func (q *quality) update(e *encoder, lambda int) {
	high := e.options.largestQuantizer
	if e.ignoresLimit {
		high = 31
	}
	q.lambda = lambda
	q.qscale = min(max((lambda*139+lambdaScale*64)>>(lambdaShift+7), e.options.smallestQuantizer), high)
	q.lambda2 = (lambda*lambda + lambdaScale/2) >> lambdaShift
}

// estimateScale selects the quantizer of the picture and of its macroblocks.
//
// Parameters:
//   - isEstimate: true before the search for vectors.
func (e *encoder) estimateScale(isEstimate bool) error {
	if e.nextLambda != 0 {
		e.current.quality = e.nextLambda
		if !isEstimate {
			e.nextLambda = 0
		}
	} else if !e.fixedScale {
		lambda, err := e.rates.selectScale(isEstimate)
		if err != nil {
			return err
		}
		e.current.quality = lambda
	}
	lambda := e.current.quality
	if e.adaptive {
		for y := range e.mbHeight {
			for x := range e.mbWidth {
				xy := e.mbIndex(x, y)
				q := (e.lambdas[xy]*139 + lambdaScale*64) >> (lambdaShift + 7)
				e.qscales[xy] = min(max(q, e.options.smallestQuantizer), e.options.largestQuantizer)
			}
		}
		e.format.limitQuantizers(e)
		lambda = e.lambdas[e.mbIndex(0, 0)]
	}
	e.base.update(e, lambda)
	return nil
}

// encodePicture encodes the current picture. The first slice gets the output.
func (e *encoder) encodePicture() error {
	e.format.startPicture(e)
	if e.kind == avutil.PictureI {
		e.noRounding = e.startsRoundingDown
	} else if e.kind != avutil.PictureB && e.alternatesRounding {
		e.noRounding = !e.noRounding
	}
	e.keepsPicture = e.keepsAll || !e.intraOnly && e.kind != avutil.PictureB

	for _, s := range e.slices {
		s.searchCodes = [2]int{e.forwardCode, e.backwardCode}
	}
	if entries := e.rates.entries; entries != nil {
		if e.pictureNumber >= len(entries) {
			return errors.New("Input is longer than 2-pass log file")
		}
		if err := e.estimateScale(true); err != nil {
			return err
		}
		e.forwardCode, e.backwardCode = entries[e.pictureNumber].forwardCode, entries[e.pictureNumber].backwardCode
		e.slices[0].searchCodes = [2]int{e.forwardCode, e.backwardCode} // FFmpeg does not change the other slices.
	} else if !e.fixedScale {
		kind := e.lastReferenceKind
		if e.kind == avutil.PictureB {
			kind = e.kind
		}
		e.base.update(e, e.lastLambdas[max(kindIndex(kind), 0)])
	}

	e.findVectors()
	if !e.unlimitedVectors {
		e.selectCodes()
	}
	if err := e.estimateScale(false); err != nil {
		return err
	}
	if e.base.qscale < 3 && e.tables.maxLevel <= 128 && e.kind == avutil.PictureI && !e.fixedScale {
		e.base.qscale = 3 // This decreases the number of coefficients that are too large.
	}
	if e.current.kind = e.kind; e.kind == avutil.PictureI {
		e.groupPosition = 0
	}

	if err := e.format.prepareQuantizer(e); err != nil {
		return err
	}
	first := e.slices[0]
	for _, s := range e.slices {
		for i := range s.bits {
			s.bits[i] = bitio.NewWriter(s.bits[i].Bytes())
		}
		s.qscale, s.lambda, s.lambda2 = e.base.qscale, e.base.lambda, e.base.lambda2
	}
	if err := e.format.writePictureHeader(first); err != nil {
		return err
	}
	e.headerBits = first.bits[0].Len()
	if e.filtersEdges || e.overlapsMotion {
		e.runInOrder((*slice).encode) // The slices read and change data of the slices near them.
	} else {
		e.run((*slice).encode)
	}
	for _, s := range e.slices[1:] {
		first.merge(s)
	}
	return e.format.endPicture(e)
}

// merge adds the output and the statistics of a different slice.
//
// Parameters:
//   - other: the slice.
func (s *slice) merge(other *slice) {
	s.statistics.add(&other.statistics)
	for i, v := range other.errors {
		s.errors[i] += v
	}
	for kind := range other.noise.sums {
		s.noise.counts[kind] += other.noise.counts[kind]
		other.noise.counts[kind] = 0
		for i, v := range other.noise.sums[kind] {
			s.noise.sums[kind][i] += v
		}
		other.noise.sums[kind] = [64]int32{}
	}
	s.bits[0].Append(other.bits[0].Bytes())
}

// findVectors finds the vectors and the types of all macroblocks. It changes a P-picture after a change of the scene to an
// I-picture.
func (e *encoder) findVectors() {
	mode := blocks.Put
	if e.noRounding {
		mode = blocks.PutNoRound
	}
	for i, s := range e.slices {
		s.intra = false // For the methods that compare the coefficients.
		s.setQuantizer(e.base.qscale)
		s.lambda, s.lambda2 = e.base.lambda, e.base.lambda2
		if scale := e.options.penaltyScale; i == 0 && e.kind != avutil.PictureI {
			s.lambda, s.lambda2 = (s.lambda*scale+128)>>8, (s.lambda2*scale+128)>>8
		}
		m := &s.motion
		m.varianceSum, m.differenceSum, m.sceneChange, m.pixelMode = 0, 0, 0, mode
	}
	first := e.slices[0]
	if e.kind == avutil.PictureI {
		e.fillIntra()
		if !e.fixedScale {
			e.run((*slice).measureVariances)
		}
	} else {
		run := e.run
		if e.options.predictors > 0 {
			run = e.runInOrder // The slices read the vectors of the other slices.
		}
		if e.kind == avutil.PictureP && (e.options.prePass != 0 && e.lastReferenceKind == avutil.PictureI || e.options.prePass == 2) {
			// A slice reads the vectors of the row above it. The slices are not parallel, thus these vectors are complete.
			e.runInOrder((*slice).prepareVectors)
		}
		run((*slice).findVectors)
		e.base.lambda, e.base.lambda2 = first.lambda, first.lambda2
	}
	sceneChange := 0
	e.differenceSum, e.varianceSum = 0, 0
	for _, s := range e.slices {
		sceneChange += s.motion.sceneChange
		e.differenceSum += int64(s.motion.differenceSum)
		e.varianceSum += int64(s.motion.varianceSum)
	}
	if sceneChange > e.options.sceneThreshold && e.kind == avutil.PictureP {
		e.kind = avutil.PictureI
		e.noRounding = e.noRounding || e.startsRoundingDown
		e.fillIntra()
	}
}

// runInOrder calls a function for each slice, one after the other.
//
// Parameters:
//   - f: the function.
func (e *encoder) runInOrder(f func(s *slice)) {
	for _, s := range e.slices {
		f(s)
	}
}

// fillIntra sets the type of all macroblocks to intra.
func (e *encoder) fillIntra() {
	for i := range e.candidates {
		e.candidates[i] = candidateIntra
	}
}

// measureVariances measures the noise of the macroblocks of the slice.
func (s *slice) measureVariances() {
	for y := s.startY; y < s.endY; y += s.rowStep {
		s.mbY = y
		for x := range s.mbWidth {
			s.setPosition(x)
			block := s.current.source[0].at(16*x, 16*y)
			s.measureVariance(block, addPixels16.Best(block, s.stride))
		}
	}
}

// prepareVectors runs the first search for the macroblocks of the slice.
func (s *slice) prepareVectors() {
	s.motion.prePass = true
	s.motion.diameter = s.options.preDiameter
	s.firstLine = true
	for y := s.endY - 1; y >= s.startY; y-- {
		s.mbY = y
		for x := s.mbWidth - 1; x >= 0; x-- {
			s.setPosition(x)
			s.estimateFirst()
		}
		s.firstLine = false
	}
	s.motion.prePass = false
}

// findVectors finds the vectors for the macroblocks of the slice.
func (s *slice) findVectors() {
	s.motion.diameter = s.options.diameter
	s.firstLine = true
	for y := s.startY; y < s.endY; y++ {
		s.mbY = y
		for x := range s.mbWidth {
			s.setPosition(x)
			if s.kind == avutil.PictureB {
				s.estimateB()
			} else {
				s.estimateInter()
			}
		}
		s.firstLine = false
	}
}

// selectCodes selects the codes for the range of the vectors, and removes the vectors that are too long.
func (e *encoder) selectCodes() {
	t, hasFields := &e.vectors, e.options.flags.Has(avcodec.FlagFieldMotion)
	switch e.kind {
	case avutil.PictureP:
		e.forwardCode = e.bestCode(t.inter, candidateInter)
		if hasFields {
			e.forwardCode = max(e.forwardCode, e.bestCode(t.interFields[0][0], candidateInterFields),
				e.bestCode(t.interFields[1][1], candidateInterFields))
		}
		truncate, kind := e.options.intraPenalty != 0, candidateIntra
		if truncate {
			kind = candidateInter
		}
		e.removeLongBlocks(kind)
		e.removeLong(t.inter, nil, 0, e.forwardCode, candidateInter, truncate)
		if hasFields {
			e.removeLongFields(&t.interFields, &t.interSelect, e.forwardCode, candidateInterFields, truncate)
		}
	case avutil.PictureB:
		e.forwardCode = max(e.bestCode(t.forward, candidateForward), e.bestCode(t.bothForward, candidateBoth))
		e.backwardCode = max(e.bestCode(t.backward, candidateBackward), e.bestCode(t.bothBackward, candidateBoth))
		e.removeLong(t.forward, nil, 0, e.forwardCode, candidateForward, true)
		e.removeLong(t.backward, nil, 0, e.backwardCode, candidateBackward, true)
		e.removeLong(t.bothForward, nil, 0, e.forwardCode, candidateBoth, true)
		e.removeLong(t.bothBackward, nil, 0, e.backwardCode, candidateBoth, true)
		if hasFields {
			e.removeLongFields(&t.bFields[0], &t.bSelect[0], e.forwardCode, candidateForwardFields|candidateBothFields, true)
			e.removeLongFields(&t.bFields[1], &t.bSelect[1], e.backwardCode, candidateBackwardFields|candidateBothFields, true)
		}
	}
}

// removeLongFields calls [encoder.removeLong] for the vectors of all fields.
//
// Parameters:
//   - tables, selections: refer to [motionTables].
//   - code, kinds, truncate: refer to [encoder.removeLong].
func (e *encoder) removeLongFields(tables *fieldVectors, selections *[2][]uint8, code int, kinds candidates, truncate bool) {
	for i := range 2 {
		for j := range 2 {
			e.removeLong(tables[i][j], selections[i], j, code, kinds, truncate)
		}
	}
}
