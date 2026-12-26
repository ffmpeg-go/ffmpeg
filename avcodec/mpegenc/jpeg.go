// MJPEG encoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/mjpegenc.c and libavcodec/sp5x.h in FFmpeg 9.1.

package mpegenc

import (
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// intraNames has the options of the formats that have only I-pictures.
var intraNames = slices.DeleteFunc(slices.Clone(optionNames), func(name string) bool {
	return slices.Contains([]string{"motion_est", "mepc", "mepre", "intra_penalty", "sc_threshold", "b_strategy", "b_sensitivity", "brd_scale"}, name)
})

func init() {
	full := []avutil.ColorRange{avutil.RangeFull}
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "mjpeg", LongName: "MJPEG (Motion JPEG)", ID: avcodec.MJPEG, Type: avcodec.Video,
			Options: append(slices.Clone(intraNames), "chroma_intra_matrix", "huffman", "force_duplicated_matrix", "xmp_gain_map", "intra_dc_precision", "thread_type"),
		},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{
				avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUVJ422P, avutil.PixelFormatYUVJ444P,
				avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P,
			},
			Ranges: full, UnofficialRanges: []avutil.ColorRange{avutil.RangeLimited, avutil.RangeFull},
		},
		New: newMotionJPEG,
	})
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor:   avcodec.Descriptor{Name: "amv", LongName: "AMV Video", ID: avcodec.AMV, Type: avcodec.Video, Options: slices.Clone(intraNames)},
		VideoSupport: avcodec.VideoSupport{PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUVJ420P}, Ranges: full},
		New:          newAMV,
	})
}

// jpegScale is the quantizer of all pictures. In JPEG, the encoder changes the matrices, and not the quantizer.
const jpegScale = 8

// jpeg has the parts that are common to Motion JPEG and AMV.
//
// Each slice makes the symbols for the Huffman codes, but it does not write them. If the user does not select the number of
// slices, the picture has one part. Then, the encoder joins the symbols of all slices, and the number of slices does not change
// the output. If the user selects more than one slice, there is a marker after each row of macroblocks. A decoder can start at
// each marker, and thus the slices write their parts.
type jpeg struct {
	plainFormat
	picture       mjpeg.Picture
	matrices      [2][64]byte // The matrices in the order of the bitstream.
	tables        mjpeg.Tables
	isOptimal     bool // Calculate the best Huffman tables for each picture.
	lengths       [2]lengthTable
	symbolLengths [2][256]uint8 // The length of the last code of each symbol for the luma and the chroma.
	firstMeans    [3]int        // The predictions of the mean values of the first blocks.
	order         []int         // The order of the blocks in a macroblock.
	optionalFrom  int           // The position in the order of the blocks that a narrow macroblock at the right edge does not have.
	parts         []jpegPart
	coded         bitio.Writer // The codes of a joined picture.
	warned        bool
}

// jpegPart has the symbols of a slice, or of a row of macroblocks if the picture has markers.
type jpegPart struct {
	symbols     []jpegSymbol
	first       [3]int // The positions of the symbols for the first mean value of each component.
	firstValues [3]int
	coded       bitio.Writer
	end         int // The end of the last part in the output in bytes.
}

// jpegSymbol is a symbol for one of the four Huffman tables.
type jpegSymbol struct {
	mjpeg.Coefficient
	table uint8 // The number of the component type, plus 2 if the coefficient is not a mean value.
}

// newJPEG makes the encoder. The caller must add the scales of the mean values and set up the encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
//   - j: the format.
//   - id: the codec.
func newJPEG(frames *avcodec.Parameters, o *avutil.Options, j *jpeg, id avcodec.ID) (*encoder, error) {
	e := &encoder{options: readOptions(o)}
	if e.options.has(flagRateQuantizer) {
		return nil, errors.New("QP RD is no longer compatible with MJPEG or AMV")
	}
	if err := mjpeg.CheckFormat(frames, e.options.compliance); err != nil {
		return nil, err
	}
	e.properties = properties{
		family: familyJPEG, mpegMatrix: true, joinsSlices: true, lowDelay: true, progressive: true,
		vectorCosts: &costs261, smallestRange: 16, scan: newScan(mpegtables.ZigzagOrder), unquantize: unquantizeMPEG1,
		lengths: codeLengths{
			intra: runLengths{&j.lengths[0], &j.lengths[0]}, intraChroma: &runLengths{&j.lengths[1], &j.lengths[1]},
		},
		tables: quantizerTables{minLevel: -1023, maxLevel: 1023, chroma: new(chromaTables)},
	}
	e.options.pictureGroup, e.options.packetSize = 0, 0 // All pictures are I-pictures, and there are no packets.
	e.parameters.ID = id
	j.tables = mjpeg.Usual
	j.picture = mjpeg.Picture{
		Format: &e.parameters, BitExact: e.options.flags.Has(avcodec.FlagBitExact), Matrices: &j.matrices, Tables: &j.tables,
	}
	switch frames.PixelFormat.Descriptor().ChromaShiftX + frames.PixelFormat.Descriptor().ChromaShiftY {
	case 0:
		j.order, j.optionalFrom = []int{0, 2, 4, 8, 5, 9, 1, 3, 6, 10, 7, 11}, 6
	case 1:
		j.order = []int{0, 1, 2, 3, 4, 6, 5, 7}
	default:
		j.order = []int{0, 1, 2, 3, 4, 5}
	}
	j.setLengths()
	return e, nil
}

// setLengths calculates the lengths of the codes for the trellis quantizer from the Huffman tables.
func (j *jpeg) setLengths() {
	for i, codes := range j.tables.Details {
		// A symbol that is not in the last picture keeps the length of its last code.
		for symbol, length := range codes.Lengths {
			if length != 0 {
				j.symbolLengths[i][symbol] = length
			}
		}
		symbols := &j.symbolLengths[i]
		for run := range 64 {
			for level := -maxLevel; level < maxLevel; level++ {
				if level != 0 {
					c := mjpeg.NewCoefficient(run&15, level)
					j.lengths[i][run*2*maxLevel+maxLevel+level] = uint8(run>>4)*symbols[longRun] + symbols[c.Symbol] + c.Symbol&15
				}
			}
		}
	}
}

// longRun is the symbol for 16 zeros.
const longRun = 0xF0

// selectFactors calculates the factors of the quantizer from the matrices.
//
// Parameters:
//   - e: the encoder.
func (j *jpeg) selectFactors(e *encoder) {
	t := &e.tables
	for i, k := range mpegtables.ZigzagOrder {
		j.matrices[0][i], j.matrices[1][i] = byte(t.intraMatrix[k]), byte(t.chroma.matrix[k])
	}
	for i := range 64 {
		t.intraFactors[jpegScale][i] = quantizerFactor(2*jpegScale, t.intraMatrix[i])
		t.chroma.factors[jpegScale][i] = quantizerFactor(2*jpegScale, t.chroma.matrix[i])
	}
	e.base.qscale = jpegScale
}

// writePictureHeader implements [format].
func (j *jpeg) writePictureHeader(s *slice) error {
	if j.parts == nil {
		j.parts = make([]jpegPart, len(s.slices))
	}
	if !s.hasPackets {
		return nil // The header needs the Huffman tables. Refer to endPicture.
	}
	return j.writeHeader(s.encoder)
}

// writeHeader writes the header of the picture.
//
// Parameters:
//   - e: the encoder.
func (j *jpeg) writeHeader(e *encoder) error {
	w := &e.slices[0].bits[0]
	if e.parameters.ID == avcodec.AMV {
		w.Append(mjpeg.StartOfPicture)
		return nil
	}
	j.picture.SideData, j.picture.IsSplit = e.current.sideData, e.hasPackets
	if gain, found := avutil.FindFrameData[avcodec.FrameGainMap](e.current.sideData); found && j.picture.GainMapXMP == mjpeg.Automatic && !j.warned {
		if _, ok := gain.XMP(); !ok {
			j.warned = true
			e.warn(mjpeg.ErrGainMapXMP.Error())
		}
	}
	header, err := j.picture.AppendHeader(nil)
	w.Append(header)
	return err
}

// startsPacket implements [format].
func (*jpeg) startsPacket(s *slice, wanted bool) bool { return wanted || s.mbX == 0 && s.mbY != 0 }

// startMacroblock implements [format].
func (j *jpeg) startMacroblock(s *slice) {
	if s.mbX == 0 && s.mbY == s.startY {
		j.parts[s.index].symbols = j.parts[s.index].symbols[:0]
		j.parts[s.index].end = s.bits[0].Len() / 8
		s.lastMeans = j.firstMeans
	}
}

// writeMacroblock implements [format].
func (j *jpeg) writeMacroblock(s *slice, _ point) {
	order := j.order
	if j.optionalFrom != 0 && 16*s.mbX+8 >= s.width {
		order = order[:j.optionalFrom]
	}
	part := &j.parts[s.index]
	isFirst := len(part.symbols) == 0
	for _, n := range order {
		component := 0
		if n > 3 {
			component = n&1 + 1
		}
		mean := int(s.coefficients[n][0])
		if isFirst && (n == 0 || n == 4 || n == 5) {
			part.first[component], part.firstValues[component] = len(part.symbols), mean
		}
		part.addBlock(s, n, mean-s.lastMeans[component])
		s.lastMeans[component] = mean
	}
}

// addBlock adds the symbols of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
//   - difference: the difference of the mean values.
func (p *jpegPart) addBlock(s *slice, n, difference int) {
	b, last, table, symbols := &s.coefficients[n], s.lastIndex[n], uint8(0), p.symbols
	if n > 3 {
		table = 1
	}
	symbols = append(symbols, jpegSymbol{mjpeg.NewCoefficient(0, difference), table})
	table += 2
	run := 0
	for _, i := range s.scan.order[1 : max(last, 0)+1] {
		level := int(b[i])
		if level == 0 {
			run++
			continue
		}
		for ; run >= 16; run -= 16 {
			symbols = append(symbols, jpegSymbol{mjpeg.Coefficient{Symbol: longRun}, table})
		}
		symbols = append(symbols, jpegSymbol{mjpeg.NewCoefficient(run, level), table})
		run = 0
	}
	if last < 63 || run != 0 {
		symbols = append(symbols, jpegSymbol{table: table}) // This is the end of the block.
	}
	p.symbols = symbols
}

// write writes the codes of the symbols.
//
// Parameters:
//   - w: the output.
//   - tables: the Huffman tables.
func (p *jpegPart) write(w *bitio.Writer, tables *mjpeg.Tables) {
	codes := [4]*mjpeg.Codes{tables.Means[0], tables.Means[1], tables.Details[0], tables.Details[1]}
	for _, symbol := range p.symbols {
		codes[symbol.table&3].Write(w, symbol.Coefficient)
	}
}

// endPacket implements [format]. It writes a row of macroblocks and the marker after it.
func (j *jpeg) endPacket(s *slice) {
	if !s.hasPackets {
		return
	}
	part, w := &j.parts[s.index], &s.bits[0]
	part.coded = bitio.NewWriter(part.coded.Bytes())
	part.write(&part.coded, &j.tables)
	s.intraBits += part.coded.Len()
	s.lastBits += part.coded.Len()
	// If the user wants a bitstream with errors, the encoder can remove a row. FFmpeg then does not escape the start of the
	// subsequent row, and the decoder finds more errors.
	mjpeg.AppendEscaped(w, &part.coded, part.end-w.Len()/8)
	row := s.mbY
	if s.mbX == 0 {
		row-- // The encoder is at the start of the subsequent row.
	}
	if row < s.mbHeight-1 {
		w.Append(mjpeg.RestartMarker(row))
	}
	part.symbols, part.end = part.symbols[:0], w.Len()/8
	s.lastMeans = j.firstMeans
}

// endPicture implements [format].
func (j *jpeg) endPicture(e *encoder) error {
	first := e.slices[0]
	w := &first.bits[0]
	if !e.hasPackets {
		j.join(e)
		if j.isOptimal {
			j.optimize()
		}
		if err := j.writeHeader(e); err != nil {
			return err
		}
		e.headerBits = w.Len()
		j.coded = bitio.NewWriter(j.coded.Bytes())
		for i := range j.parts {
			j.parts[i].write(&j.coded, &j.tables)
		}
		first.intraBits = j.coded.Len()
		mjpeg.AppendEscaped(w, &j.coded, 0)
		first.otherBits = w.Len() - e.headerBits - first.intraBits
	}
	w.Append(mjpeg.EndOfPicture)
	return nil
}

// join corrects the first mean values of each slice. Their prediction is in the slice before it.
//
// Parameters:
//   - e: the encoder.
func (j *jpeg) join(e *encoder) {
	for i := 1; i < len(j.parts); i++ {
		part := &j.parts[i]
		for component, mean := range part.firstValues {
			part.symbols[part.first[component]].Coefficient = mjpeg.NewCoefficient(0, mean-e.slices[i-1].lastMeans[component])
		}
	}
}

// optimize calculates the best Huffman tables for the symbols of the picture.
func (j *jpeg) optimize() {
	var counts [4][256]int
	for i := range j.parts {
		for _, symbol := range j.parts[i].symbols {
			counts[symbol.table&3][symbol.Symbol]++
		}
	}
	for i := range 2 {
		j.tables.Means[i], j.tables.Details[i] = mjpeg.NewCodes(&counts[i]), mjpeg.NewCodes(&counts[i+2])
	}
	j.setLengths() // The quantizer uses these lengths for the next picture.
}

// motionJPEG is the [format] of Motion JPEG.
type motionJPEG struct {
	jpeg
	precision                int        // The number of additional bits for the mean values.
	lumaMatrix, chromaMatrix [64]uint16 // The matrices before the multiplication by the quantizer.
}

// newMotionJPEG makes an encoder for Motion JPEG.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newMotionJPEG(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	j := &motionJPEG{precision: o.Int("intra_dc_precision", 0, 0, 3), lumaMatrix: mpegtables.IntraMatrix, chromaMatrix: mpegtables.IntraMatrix}
	e, err := newJPEG(frames, o, &j.jpeg, avcodec.MJPEG)
	if err != nil {
		return nil, err
	}
	if o.String("thread_type", "") == "slice" && e.options.slices == 0 {
		e.options.slices = e.options.threads
	}
	e.format, e.hasSlices, e.joinsSlices, e.remake = j, true, e.options.slices <= 1, newMotionJPEG
	e.lumaMeanScales, e.chromaMeanScales = &mpeg12MeanScales[j.precision], &mpeg12MeanScales[j.precision]
	first := 128 << j.precision
	j.firstMeans = [3]int{first, first, first}
	j.isOptimal = o.NamedInt("huffman", 1, 0, 1, map[string]int{"default": 0, "optimal": 1}) == 1
	j.picture.RepeatsAll = o.Bool("force_duplicated_matrix", false)
	j.picture.GainMapXMP = mjpeg.Choice(o.NamedInt("xmp_gain_map", int(mjpeg.Automatic), int(mjpeg.Automatic), int(mjpeg.Always), map[string]int{
		"auto": int(mjpeg.Automatic), "false": int(mjpeg.Never), "true": int(mjpeg.Always),
	}))
	for _, m := range []struct {
		values   []uint16
		matrices []*[64]uint16
	}{{e.options.intraMatrix, []*[64]uint16{&j.lumaMatrix, &j.chromaMatrix}}, {readMatrix(o, "chroma_intra_matrix"), []*[64]uint16{&j.chromaMatrix}}} {
		if m.values == nil {
			continue
		}
		if len(m.values) != 64 {
			return nil, errors.New("a matrix must have 64 values")
		}
		for _, matrix := range m.matrices {
			copy(matrix[:], m.values)
		}
	}
	return e, e.setUp(frames, o)
}

// prepareQuantizer implements [format]. It multiplies the matrices by the quantizer of the picture.
func (j *motionJPEG) prepareQuantizer(e *encoder) error {
	qscale := e.base.qscale
	smallest := uint16((7 + qscale) / qscale)
	for _, m := range [2]struct {
		name     string
		from, to *[64]uint16
	}{{"Intra", &j.lumaMatrix, &e.tables.intraMatrix}, {"Chroma Intra", &j.chromaMatrix, &e.tables.chroma.matrix}} {
		for i, v := range m.from {
			if v < smallest {
				return fmt.Errorf("%s matrix[%d] is %d which is out of the allowed range [%d-65535]", m.name, i, v, smallest)
			}
			m.to[i] = uint16(min(int(v)*qscale>>3, 255))
		}
		m.to[0] = 8 >> j.precision
	}
	j.selectFactors(e)
	return nil
}

// amv is the [format] of AMV. A decoder knows the matrices and the Huffman tables, thus they are not in the bitstream.
type amv struct{ jpeg }

// These are the scales of the mean values of AMV.
const (
	amvLumaScale   = 13
	amvChromaScale = 14
)

// amvScales has the scale of the luma and of the chroma for each quantizer.
var amvScales = func() (scales [2][32]uint8) {
	for q := range scales[0] {
		scales[0][q], scales[1][q] = amvLumaScale, amvChromaScale
	}
	return scales
}()

// amvMatrices has the matrices of AMV for the luma and the chroma in the order of the bitstream.
var amvMatrices = [2][64]uint16{
	{
		13, 9, 10, 11, 10, 8, 13, 11, 10, 11, 14, 14, 13, 15, 19, 32, 21, 19, 18, 18, 19, 39, 28, 30, 23, 32, 46, 41, 49,
		48, 46, 41, 45, 44, 51, 58, 74, 62, 51, 54, 70, 55, 44, 45, 64, 87, 65, 70, 76, 78, 82, 83, 82, 50, 62, 90, 97, 90,
		80, 96, 74, 81, 82, 79,
	},
	{
		14, 14, 14, 19, 17, 19, 38, 21, 21, 38, 79, 53, 45, 53, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79,
		79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79, 79,
		79, 79, 79, 79, 79, 79,
	},
}

// newAMV makes an encoder for AMV.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newAMV(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	a := &amv{}
	e, err := newJPEG(frames, o, &a.jpeg, avcodec.AMV)
	if err != nil {
		return nil, err
	}
	if frames.Height%16 != 0 && e.options.compliance > avutil.ComplianceUnofficial {
		return nil, fmt.Errorf("Heights which are not a multiple of 16 might fail with some decoders, use vstrict=-1 / -strict -1 to use %d anyway.",
			frames.Height)
	}
	e.format, e.upsideDown, e.remake = a, true, newAMV
	e.lumaMeanScales, e.chromaMeanScales = &amvScales[0], &amvScales[1]
	a.firstMeans = [3]int{128 * 8 / amvLumaScale, 128 * 8 / amvChromaScale, 128 * 8 / amvChromaScale}
	for i, k := range mpegtables.ZigzagOrder {
		e.tables.intraMatrix[k], e.tables.chroma.matrix[k] = amvMatrices[0][i], amvMatrices[1][i]
	}
	return e, e.setUp(frames, o)
}

// prepareQuantizer implements [format].
func (a *amv) prepareQuantizer(e *encoder) error {
	a.selectFactors(e)
	return nil
}
