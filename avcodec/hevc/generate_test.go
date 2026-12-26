// Random streams for the tests of the HEVC decoder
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

package hevc

import (
	"math/bits"
	"math/rand/v2"
	"reflect"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cabac"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// streamWriter writes pictures with random data after the headers of the slices. Thus the decoder uses all tools and all sizes of
// the blocks, and also uncommon combinations. The writer decodes each slice to find the block at which the random data ends it.
type streamWriter struct {
	bitio.Writer
	random  *rand.Rand
	stream  []byte
	decoder *decoder
	tree    tree // It reads the elements of the slices.

	format, depth int
	blockBits     uint
	columns, rows int // The size in coding tree blocks.
	tools         streamTools
	kept          []keptPicture
	end           segmentEnd // The end of the last segment.
	whole         part       // The current slice.
	isWrong       bool       // The random data has an incorrect element.
	mostTransform int        // The logarithm of the largest transform.
}

// streamTools has the flags of the parameter sets that have an effect on the slices.
type streamTools struct {
	offsets, vectorsFromTime, farPictures                            bool
	dependentSlices, startsContexts, chromaOffsets, weighsP, weighsB bool
	filtersAcross, controlsDeblocking, changesLists, hasSubstreams   bool
}

// keptPicture is a picture that the subsequent pictures can use.
type keptPicture struct {
	order int
	isFar bool // The picture is a long-term reference.
	used  bool // The current picture uses it.
}

// RandomStream makes a stream with random blocks.
//
// Parameters:
//   - seed: the start of the random numbers.
//   - pictures: the number of pictures.
func RandomStream(seed uint64, pictures int) []byte {
	stream := avcodec.Parameters{Type: avcodec.Video, ID: avcodec.HEVC}
	d, err := newDecoder(&stream, avutil.NewOptions(nil))
	if err != nil {
		panic(err)
	}
	w := &streamWriter{random: rand.New(rand.NewPCG(seed, 0)), decoder: d.(*decoder)}
	w.decoder.settings.threads = 1
	w.tree.painter = readsOnly{}
	w.format = int(seed % 4)
	w.depth = []int{8, 10, 12}[w.random.IntN(3)]
	w.videoSet()
	w.sequenceSet()
	w.pictureSet()
	for i := range pictures {
		w.picture(i)
	}
	return w.stream
}

// chance returns true for one of n calls.
//
// Parameters:
//   - n: the mean number of calls.
func (w *streamWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// flag writes a random flag and returns it.
//
// Parameters:
//   - n: the mean number of calls for one flag that is true.
func (w *streamWriter) flag(n int) bool {
	v := w.chance(n)
	w.Flag(v)
	return v
}

// flags writes flags.
//
// Parameters:
//   - list: the flags.
func (w *streamWriter) flags(list ...bool) {
	for _, v := range list {
		w.Flag(v)
	}
}

// numbers writes numbers with a variable length.
//
// Parameters:
//   - list: the numbers.
func (w *streamWriter) numbers(list ...int) {
	for _, v := range list {
		n := bits.Len(uint(v + 1))
		w.Bits(n-1, 0)
		w.Bits(n, uint32(v+1))
	}
}

// signed writes a random signed number with a variable length.
//
// Parameters:
//   - least, most: the limits.
func (w *streamWriter) signed(least, most int) {
	v := least + w.random.IntN(most-least+1)
	if v > 0 {
		w.numbers(2*v - 1)
	} else {
		w.numbers(-2 * v)
	}
}

// unit makes a NAL unit from the bits, and starts again.
//
// Parameters:
//   - kind: the type of the unit.
//   - data: the bytes after the bits.
func (w *streamWriter) unit(kind int, data []byte) []byte {
	w.Flag(true)
	payload := slices.Concat(w.Bytes(), data)
	w.Writer = bitio.Writer{}
	return append([]byte{byte(kind << 1), 1}, nal.AppendPayload(nil, payload)...)
}

// parameterSet writes a parameter set to the stream and to the decoder.
//
// Parameters:
//   - kind: the type of the unit.
func (w *streamWriter) parameterSet(kind int) {
	unit := w.unit(kind, nil)
	w.stream = nal.AppendLong(w.stream, unit)
	if err := w.decoder.readUnit(unit, &avcodec.Packet{}); err != nil {
		panic(err)
	}
}

// profile writes the profile and the level.
func (w *streamWriter) profile() {
	w.Bits(8, profileRangeExtensions)
	w.Bits(32, 1<<(31-profileRangeExtensions))
	w.Bits(4, 0b1001) // The pictures are frames.
	w.Bits(32, 0)
	w.Bits(12, 0)
	w.Bits(8, 93)
}

// ordering writes the number of pictures in the buffer.
func (w *streamWriter) ordering() {
	w.Flag(true)
	w.numbers(5, 2, 0)
}

// videoSet writes the video parameter set.
func (w *streamWriter) videoSet() {
	w.Bits(4, 0)
	w.Bits(2, 0b11)
	w.Bits(9, 0)
	w.Bits(17, 0x1FFFF)
	w.profile()
	w.ordering()
	w.Bits(6, 0)
	w.numbers(0)
	w.Bits(2, 0)
	w.parameterSet(unitVPS)
}

// sequenceSet writes the sequence parameter set.
func (w *streamWriter) sequenceSet() {
	w.blockBits = uint(4 + w.random.IntN(3))
	width, height := 8*(8+w.random.IntN(9)), 8*(8+w.random.IntN(9))
	w.columns, w.rows = (width-1)>>w.blockBits+1, (height-1)>>w.blockBits+1
	w.Bits(4, 0)
	w.Bits(4, 1)
	w.profile()
	w.numbers(0, w.format)
	if w.format == 3 {
		w.Flag(false)
	}
	w.numbers(width, height)
	w.Flag(false)
	w.numbers(w.depth-8, w.depth-8, 4) // The numbers of the pictures have 8 bits.
	w.ordering()
	w.mostTransform = 3 + w.random.IntN(min(int(w.blockBits), 5)-2)
	w.numbers(0, int(w.blockBits)-3, 0, w.mostTransform-2)
	w.numbers(w.random.IntN(int(w.blockBits)-1), w.random.IntN(int(w.blockBits)-1))
	if w.flag(2) {
		w.Flag(false) // The scaling lists have their usual values.
	}
	w.flag(2)
	w.tools.offsets = w.flag(2)
	if w.flag(2) {
		w.Bits(4, uint32(w.random.IntN(w.depth)))
		w.Bits(4, uint32(w.random.IntN(w.depth)))
		w.numbers(0, w.random.IntN(min(int(w.blockBits), 5)-2))
		w.Flag(!w.damagesOffsets() && w.chance(2))
	}
	w.numbers(0)
	if w.tools.farPictures = w.flag(2); w.tools.farPictures {
		w.numbers(0)
	}
	w.tools.vectorsFromTime = w.flag(2)
	w.flag(2)
	w.Bits(2, 0b01)
	w.Bits(8, 0b10000000)
	w.flag(3)
	w.flag(3)
	w.Bits(3, 0) // The port and FFmpeg have different results for the differences between the samples of a residual.
	w.flag(3)
	w.Flag(w.depth == 8 && w.chance(3)) // FFmpeg ignores this flag, which has an effect only if the depth is larger.
	w.flag(2)
	w.Flag(false)
	w.parameterSet(unitSPS)
}

// damagesOffsets tells if the last filter of FFmpeg does not restore all samples of the blocks without a loss. The cause is that it
// uses the size of the chroma block for luma.
func (w *streamWriter) damagesOffsets() bool {
	return w.tools.offsets && (w.format == 1 || w.format == 2)
}

// pictureSet writes the picture parameter set.
func (w *streamWriter) pictureSet() {
	w.numbers(0, 0)
	w.tools.dependentSlices = w.flag(2)
	w.Bits(4, 0)
	w.flag(2)
	w.tools.startsContexts = w.flag(2)
	w.numbers(0, 0)
	w.signed(-10, 10)
	w.flag(4)
	skips := w.flag(2)
	// For samples of 12 bits, the tables of FFmpeg do not have values for the quantizers 50 and 51, thus the stream must not use them.
	changesQuantizer := w.depth < 12 && w.chance(2)
	if w.Flag(changesQuantizer); changesQuantizer {
		w.numbers(w.random.IntN(int(w.blockBits) - 2))
	}
	w.signed(-6, 6)
	w.signed(-6, 6)
	w.tools.chromaOffsets = w.flag(2)
	w.tools.weighsP, w.tools.weighsB = w.flag(2), w.flag(2)
	w.Flag(!w.damagesOffsets() && w.chance(3))
	tiles := w.chance(3) && w.columns > 1 && w.rows > 1
	synchronizes := !tiles && w.chance(3)
	w.flags(tiles, synchronizes)
	w.tools.hasSubstreams = tiles || synchronizes
	if tiles {
		w.numbers(w.random.IntN(w.columns), w.random.IntN(w.rows))
		w.Flag(true)
		w.flag(2)
	}
	w.tools.filtersAcross = w.flag(2)
	if w.tools.controlsDeblocking = w.flag(2); w.tools.controlsDeblocking {
		w.Bits(2, 0b10)
		w.signed(-6, 6)
		w.signed(-6, 6)
	}
	w.Flag(false)
	w.tools.changesLists = w.flag(2)
	w.numbers(w.random.IntN(int(w.blockBits) - 1))
	w.Bits(2, 0b01)
	w.Bits(8, 0b10000000)
	if skips {
		w.numbers(w.random.IntN(w.mostTransform - 1))
	}
	w.Flag(w.format == 3 && w.chance(2))
	w.Flag(false)
	most := max(w.depth-10, 0)
	w.numbers(w.random.IntN(most+1), w.random.IntN(most+1))
	w.parameterSet(unitPPS)
}

// picture writes a picture.
//
// Parameters:
//   - number: the number of the picture in the stream.
func (w *streamWriter) picture(number int) {
	// The pictures are in groups of four. The last one of a group comes first.
	order := number
	if number > 0 {
		order = (number-1)/4*4 + [...]int{4, 2, 1, 3}[(number-1)%4]
	}
	w.selectReferences()
	kind := unitInstantRefresh
	if number > 0 {
		kind = 1
	}
	d, t := w.decoder, &w.tree
	d.current, d.independent, d.slices = nil, nil, nil
	usesTime := w.tools.vectorsFromTime && w.chance(2)
	w.end, w.whole = segmentEnd{next: 0}, part{}
	for blocks := w.columns * w.rows; w.end.next < blocks; {
		address, position := w.end.next, 0
		if address > 0 {
			position = int(t.positions[address])
		}
		continues := w.end.mustContinue || w.end.canContinue && w.chance(2)
		w.slice(position, order, kind, continues, usesTime)
		if !continues {
			w.whole = part{}
		}
		w.randomBlocks(kind, address)
	}
	d.startJob()
	d.finishJob()
	d.selectOutputs(2, 5, true)
	d.outputs = nil
	w.kept = append(w.kept, keptPicture{order: order})
}

// part tells which tiles a slice or a segment has. If it starts in a tile, but not at its first block, it must end in the same tile.
// If it has blocks of two tiles, it must have all blocks of the last tile. The same is applicable to a row of blocks if the
// arithmetic decoding starts again at each row.
type part struct {
	startsInside bool // The first block is not the first one of a tile or of a row.
	hasMoreTiles bool // The part has blocks of two tiles.
}

// segmentEnd is the end of a slice segment.
type segmentEnd struct {
	next         int  // The address of the subsequent block.
	canContinue  bool // The subsequent segment can have the parameters of the last one.
	mustContinue bool
}

// randomBlocks adds random data to the last slice segment, and sets the end of the segment.
//
// Parameters:
//   - kind: the type of the unit.
//   - first: the address of the first block.
func (w *streamWriter) randomBlocks(kind, first int) {
	d, t, header := w.decoder, &w.tree, w.unit(kind, nil)
	if err := d.readUnit(append(slices.Clone(header), 1), &avcodec.Packet{}); err != nil {
		panic(err)
	}
	t.layout, t.picture = d.layout, d.current
	last := d.slices[len(d.slices)-1]
	last.data = make([]byte, 1<<17)
	for i := range last.data {
		last.data[i] = byte(w.random.Uint32())
	}
	length, seed, whole := 1+w.random.IntN(2*w.columns*w.rows), w.random.Uint64(), w.whole
	for ok := false; !ok; {
		// The tables do not have the blocks of the last test.
		t.prepare(t.layout)
		for _, s := range d.slices[:len(d.slices)-1] {
			if err := t.decodeSlice(s, func(int) {}); err != nil {
				panic(err)
			}
		}
		w.whole = whole
		ok = w.decodeSegment(last, first, length)
		if !ok && w.isWrong {
			// The data has an incorrect element. Other data comes after the first bytes.
			seed++
			w.isWrong = false
			random := rand.New(rand.NewPCG(seed, 0))
			for i := range last.data {
				last.data[i] = byte(random.Uint32())
			}
		}
	}
	rest, _ := t.coder.Skip(0)
	last.data = append(last.data[:len(last.data)-cap(rest)], 0x80)
	w.stream = nal.AppendLong(w.stream, append(header, nal.AppendPayload(nil, last.data)...))
}

// decodeSegment decodes a slice segment with random data. The result is false if the function changed the data. Then the decoding must
// start again.
//
// Parameters:
//   - s: the segment.
//   - first: the address of the first block.
//   - length: the number of blocks, if it is possible.
func (w *streamWriter) decodeSegment(s *slice, first, length int) bool {
	t, data := &w.tree, s.data
	t.slice, t.firstGroup, t.chromaOffsets = s, !s.dependent, [3]int{}
	if !t.pps.CuQPDeltaEnabledFlag {
		t.currentQuantizer = s.quantizer
	}
	if w.isWrong = !t.coder.Open(data); w.isWrong {
		return false
	}
	starts := func(address int) (tile, row bool) { return t.startsPart(int(t.positions[address]), address) }
	tile, row := starts(first)
	segment := part{startsInside: first > 0 && !tile && !row && w.tools.hasSubstreams}
	if !s.dependent {
		w.whole = segment
	}
	for address := first; ; address++ {
		if w.isWrong = t.decodeTreeBlock(address, address == first) != nil; w.isWrong {
			return false
		}
		next := address + 1
		if next == len(t.positions) {
			w.end = segmentEnd{next: next}
			return setEnd(&t.coder, data, true)
		}
		tile, row := starts(next)
		var isEnd bool
		if tile || row {
			isEnd = next-first >= length || segment.startsInside || w.whole.startsInside
			w.end = segmentEnd{next: next, canContinue: w.tools.dependentSlices && !w.whole.startsInside}
		} else {
			w.end = segmentEnd{next, w.tools.dependentSlices, w.whole.hasMoreTiles}
			isEnd = next-first >= length && !segment.hasMoreTiles && (w.tools.dependentSlices || !w.whole.hasMoreTiles)
		}
		if !setEnd(&t.coder, data, isEnd) {
			return false
		}
		if isEnd {
			return true
		}
		if tile || row {
			// The decoder reads one more symbol at the end of a part.
			if coder := t.coder; !setEnd(&coder, data, true) {
				return false
			}
			segment.hasMoreTiles, w.whole.hasMoreTiles = segment.hasMoreTiles || tile, w.whole.hasMoreTiles || tile
		}
	}
}

// setEnd reads the symbol that shows the end of the data. If it is not the necessary one, the function changes the data and returns
// false. The change does not have an effect on the symbols before this one.
//
// Parameters:
//   - coder: the arithmetic decoder.
//   - data: all data of the slice.
//   - isEnd: the necessary symbol.
func setEnd(coder *cabac.Decoder, data []byte, isEnd bool) bool {
	before := *coder
	if coder.End() == isEnd {
		return true
	}
	// The symbol is an end if the value is in the last two steps of the range.
	fields := reflect.ValueOf(before)
	field := func(name string) int { return int(fields.FieldByName(name).Uint()) }
	target := field("width") - 1
	if !isEnd {
		target /= 2
	}
	change := target - field("value")>>uint(fields.FieldByName("spare").Int())
	// The last bit of the value is before the position. The decoder has the end of the data after a new start.
	at := (len(data)-fields.FieldByName("data").Len())*8 + before.Position() - 1
	change <<= uint(7 - at&7)
	for i := at >> 3; change != 0; i-- {
		change += int(data[i])
		data[i] = byte(change)
		change >>= 8
	}
	return false
}

// selectReferences selects the pictures that the next pictures can use.
func (w *streamWriter) selectReferences() {
	for len(w.kept) > 1+w.random.IntN(4) {
		w.kept = slices.Delete(w.kept, 0, 1)
	}
	for i := range w.kept {
		p := &w.kept[i]
		p.isFar = p.isFar || w.tools.farPictures && w.chance(6)
		p.used = i == len(w.kept)-1 || !w.chance(4)
	}
}

// slice writes the header of a slice. The last bit is not in the output, because it is the same as that at the end of a unit.
//
// Parameters:
//   - position: the position of the first coding tree block.
//   - order: the position of the picture in the output.
//   - kind: the type of the unit.
//   - continues: true if the slice has the parameters of the previous one.
//   - usesTime: true if the picture can use the vectors of a different picture.
func (w *streamWriter) slice(position, order, kind int, continues, usesTime bool) {
	w.Flag(position == 0)
	if kind == unitInstantRefresh {
		w.Flag(false)
	}
	w.numbers(0)
	if position > 0 {
		if w.tools.dependentSlices {
			w.Flag(continues)
		}
		w.Bits(bits.Len(uint(w.columns*w.rows-1)), uint32(position))
	}
	if !continues {
		w.independent(order, kind, usesTime)
	}
	if w.tools.hasSubstreams {
		w.numbers(0) // A decoder with one thread does not use the positions of the parts.
	}
}

// independent writes the part of the header that is not in the slices with the parameters of the previous slice.
//
// Parameters: refer to [streamWriter.slice].
func (w *streamWriter) independent(order, kind int, usesTime bool) {
	slice := sliceI
	if kind != unitInstantRefresh && !w.chance(5) {
		slice = w.random.IntN(2)
	}
	w.numbers(slice)
	used := 0
	if kind != unitInstantRefresh {
		w.Bits(8, uint32(order))
		used = w.references(order)
		if w.tools.vectorsFromTime {
			w.Flag(usesTime)
		}
	}
	hasOffsets := false
	if w.tools.offsets {
		hasOffsets = w.flag(2)
		if w.format > 0 {
			hasOffsets = w.flag(2) || hasOffsets
		}
	}
	if slice != sliceI {
		w.motion(slice, used, usesTime)
	}
	if w.depth == 12 {
		w.signed(-8, -3)
	} else {
		w.signed(-8, 8)
	}
	if w.tools.chromaOffsets {
		w.signed(-6, 6)
		w.signed(-6, 6)
	}
	deblocks := true
	if w.tools.controlsDeblocking && w.flag(2) {
		if deblocks = !w.flag(3); deblocks {
			w.signed(-6, 6)
			w.signed(-6, 6)
		}
	}
	if w.tools.filtersAcross && (hasOffsets || deblocks) {
		w.Flag(true)
	}
}

// references writes the pictures that the decoder keeps. It returns the number of pictures that the current picture uses.
//
// Parameters:
//   - order: the position of the current picture in the output.
func (w *streamWriter) references(order int) (used int) {
	var before, after, far []keptPicture
	for _, p := range w.kept {
		if p.used {
			used++
		}
		switch {
		case p.isFar:
			far = append(far, p)
		case p.order < order:
			before = append(before, p)
		default:
			after = append(after, p)
		}
	}
	// The nearest picture is the first one.
	slices.SortFunc(before, func(a, b keptPicture) int { return b.order - a.order })
	slices.SortFunc(after, func(a, b keptPicture) int { return a.order - b.order })
	w.Flag(false)
	w.numbers(len(before), len(after))
	for i, list := range [2][]keptPicture{before, after} {
		last := order
		for _, p := range list {
			distance := p.order - last
			if i == 0 {
				distance = -distance
			}
			w.numbers(distance - 1)
			w.Flag(p.used)
			last = p.order
		}
	}
	if w.tools.farPictures {
		w.numbers(len(far))
		for _, p := range far {
			w.Bits(8, uint32(p.order))
			w.flags(p.used, false)
		}
	}
	return used
}

// motion writes the elements of a slice with motion.
//
// Parameters:
//   - slice: the type of the slice.
//   - used: the number of pictures that the slice can use.
//   - usesTime: true if the slice can use the vectors of a different picture.
func (w *streamWriter) motion(slice, used int, usesTime bool) {
	counts := []int{1 + w.random.IntN(4)}
	if slice == sliceB {
		counts = append(counts, 1+w.random.IntN(4))
	}
	w.Flag(true)
	for _, n := range counts {
		w.numbers(n - 1)
	}
	if w.tools.changesLists && used > 1 {
		for _, n := range counts {
			if w.flag(2) {
				for range n {
					w.Bits(bits.Len(uint(used-1)), uint32(w.random.IntN(used)))
				}
			}
		}
	}
	if slice == sliceB {
		w.flag(2)
	}
	if w.tools.startsContexts {
		w.flag(2)
	}
	if usesTime {
		list := 0
		if slice == sliceB && !w.flag(2) {
			list = 1
		}
		if n := counts[list]; n > 1 {
			w.numbers(w.random.IntN(n))
		}
	}
	if slice == sliceP && w.tools.weighsP || slice == sliceB && w.tools.weighsB {
		w.weights(counts)
	}
	w.numbers(w.random.IntN(5))
}

// weights writes the parameters for the brightness of the predictions.
//
// Parameters:
//   - counts: the number of pictures in each list.
func (w *streamWriter) weights(counts []int) {
	lumaShift := w.random.IntN(8)
	w.numbers(lumaShift)
	if w.format > 0 {
		w.signed(-lumaShift, 7-lumaShift)
	}
	const half = 128
	for _, n := range counts {
		luma, chroma := make([]bool, n), make([]bool, n)
		for i := range luma {
			luma[i] = w.flag(2)
		}
		if w.format > 0 {
			for i := range chroma {
				chroma[i] = w.flag(2)
			}
		}
		for i := range luma {
			if luma[i] {
				w.signed(-128, 127)
				w.signed(-half, half-1)
			}
			if chroma[i] {
				for range 2 {
					w.signed(-128, 127)
					w.signed(-4*half, 4*half-1)
				}
			}
		}
	}
}

// readsOnly is a [painter] that does not make samples.
type readsOnly struct{}

func (readsOnly) start(*tree)                                             {}
func (readsOnly) paintIntra(*tree, int, int, int, uint, uint8)            {}
func (readsOnly) paintInter(*tree, *predictionBlock, *motion)             {}
func (readsOnly) addResidual(*tree, int, int, int, uint, *[32 * 32]int16) {}
func (readsOnly) deblockRow(*tree, int)                                   {}
func (readsOnly) addOffsets(*tree, int)                                   {}
func (readsOnly) paintRaw(t *tree, r *bitio.Reader, depths *[3]int) {
	for plane := range t.planes {
		r.Skip(t.size >> t.shiftX[plane] * (t.size >> t.shiftY[plane]) * depths[plane])
	}
}
