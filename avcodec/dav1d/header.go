// dav1d, frame header
// Copyright © 2018-2020, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from include/dav1d/headers.h and src/obu.c in dav1d 1.6.0.

package dav1d

import "math"

// frameType is the type of a frame.
type frameType uint8

const (
	frameKey frameType = iota
	frameInter
	frameIntra
	frameSwitch
)

// transformMode tells how a block selects the size of its transforms.
type transformMode uint8

const (
	transformSmallest transformMode = iota // All transforms have 4x4 samples.
	transformLargest
	transformSwitchable
)

// frameHeader has the properties of one frame.
type frameHeader struct {
	temporal, spatial int // The layer of the frame.
	showsStored       bool
	stored            int // The index of the stored frame to show.
	number            int
	kind              frameType
	isShown           bool
	isShowable        bool // The decoder can show the frame later.
	resilient         bool // The frame does not use the state of other frames.
	fixedModel        bool // The probabilities do not change in the frame.
	screenTools       bool
	integerVectors    bool
	hasSize           bool // The size of the frame can be different from the size of the sequence.
	order             int  // The position in the display order.
	primary           int  // The reference whose state is the start state of this frame.
	refresh           uint8

	codedWidth, width, height int // The coded width is less than the width if the frame uses super resolution.
	renderWidth, renderHeight int
	scale                     int // The width is multiplied by scale / 8.

	copiesFrame   bool // Blocks can use an earlier part of the same frame.
	references    [references]int
	eighths       bool // The vectors have a precision of one eighth of a sample.
	filter        uint8
	motionModes   bool
	storedVectors bool
	keepsModel    bool // Other frames can use the probabilities at the end of this frame.

	tiles      tileLayout
	quantizer  quantizerHeader
	segments   segmentHeader
	changes    changeHeader
	lossless   bool // All blocks are lossless.
	deblocking deblockingHeader

	directional directionalHeader
	restoration restorationHeader

	transforms     transformMode
	pairs          bool // A block can use two references.
	skipModes      bool // A block can use the references in skipReferences without other elements.
	skipReferences [2]int
	warpedMotion   bool
	fewTransforms  bool // The set of the transform types is small.
	global         [references]warp
	grain          grainHeader
}

// tileLayout has the positions of the tiles.
type tileLayout struct {
	uniform              bool
	sizeBytes            int // The number of bytes for the size of a tile.
	log2Columns, columns int
	log2Rows, rows       int
	columnStarts         [maxTilesSide + 1]int // In superblocks.
	rowStarts            [maxTilesSide + 1]int
	last                 int // The tile whose probabilities are the start values for other frames.
}

// quantizerHeader has the quantizers of a frame.
type quantizerHeader struct {
	index       int
	meanDelta   [3]int // The difference for the mean coefficient of each plane.
	delta       [3]int
	hasMatrices bool
	matrices    [3]int
}

// segmentHeader has the properties of the segments.
type segmentHeader struct {
	enabled, updatesMap, temporal, updatesData bool
	data                                       segmentData
	lossless                                   [maxSegments]bool
	quantizers                                 [maxSegments]int
}

// segmentData has the features of all segments.
type segmentData struct {
	segments  [maxSegments]segment
	beforeAll bool // The number of the segment comes before the other elements of a block.
	last      int  // The last segment that has a feature.
}

// segment has the features of one segment.
type segment struct {
	quantizer int
	levels    [4]int // The changes of the filter level: luma for the two directions and the two planes for chroma.
	reference int    // The value is -1 if the segment does not set the reference.
	skip      bool
	global    bool
}

// changeHeader tells which properties can change in a frame.
type changeHeader struct {
	quantizer      bool
	quantizerShift int
	filter         bool
	filterShift    int
	separate       bool // The change of the filter level is different for each plane and direction.
}

// levelDeltas has the changes of the filter level for the types of the blocks.
type levelDeltas struct {
	modes      [2]int
	references [1 + references]int
}

// defaultDeltas has the initial changes of the filter level.
var defaultDeltas = levelDeltas{references: [1 + references]int{1, 0, 0, 0, -1, 0, -1, -1}}

// deblockingHeader has the properties of the filter for the edges of the blocks.
type deblockingHeader struct {
	luma      [2]int // The levels for the vertical and the horizontal edges.
	chroma    [2]int // The levels for the two planes.
	hasDeltas bool
	deltas    levelDeltas
	sharpness int
}

// directionalHeader has the properties of the directional filter.
type directionalHeader struct {
	damping      int
	bits         int
	luma, chroma [8]int
}

// restorationType is the type of a restoration filter.
type restorationType uint8

const (
	restorationNone restorationType = iota
	restorationSwitchable
	restorationWiener
	restorationGuided
)

// restorationHeader has the properties of the restoration filters.
type restorationHeader struct {
	types    [3]restorationType
	unitLog2 [2]int // The size of a unit for luma and for chroma.
}

// isOn tells if a plane uses a restoration filter.
func (h *restorationHeader) isOn() bool { return h.types != [3]restorationType{} }

// grainHeader has the properties of the film grain.
type grainHeader struct {
	present bool
	grainData
}

// grainData has the parameters of the film grain.
type grainData struct {
	seed             uint32
	lumaPoints       [][2]uint8
	chromaPoints     [2][][2]uint8
	fromLuma         bool // The scale of the chroma grain comes from the luma samples.
	scaleShift       int
	lag              int
	lumaFactors      [24]int8
	chromaFactors    [2][25]int8
	factorShift      uint
	grainShift       int
	chromaGain       [2]int
	chromaLumaGain   [2]int
	chromaOffset     [2]int
	overlap, limited bool
}

// isIntra tells if the frame does not use other frames.
func (h *frameHeader) isIntra() bool { return h.kind&1 == 0 }

// frameReader reads a frame header.
type frameReader struct {
	*headerReader
	*frameHeader
	sequence *sequenceHeader
	stored   *[storedFrames]*frameHeader // The headers of the stored frames. A frame that is not available is nil.
}

// readFrame reads a frame header.
//
// Parameters:
//   - r: the reader.
//   - s: the sequence header.
//   - stored: the headers of the stored frames.
//   - temporal, spatial: the layer of the frame.
func readFrame(r *headerReader, s *sequenceHeader, stored *[storedFrames]*frameHeader, temporal, spatial int) (*frameHeader, error) {
	f := frameReader{r, &frameHeader{temporal: temporal, spatial: spatial}, s, stored}
	if !f.read() {
		return nil, errFrame
	}
	return f.frameHeader, nil
}

// primaryFrame returns the header of the frame whose state is the start state of this frame. It returns nil if the frame does
// not exist.
func (f *frameReader) primaryFrame() *frameHeader { return f.stored[f.references[f.primary]] }

// read reads all elements. The result is false if the header is incorrect.
func (f *frameReader) read() bool {
	s := f.sequence
	if !s.reduced {
		f.showsStored = f.Flag()
	}
	if f.showsStored {
		f.frameHeader.stored = f.bits(3)
		f.readPresentationTime()
		if s.hasFrameNumbers {
			f.number = f.bits(s.numberBits)
			stored := f.stored[f.frameHeader.stored]
			return stored != nil && stored.number == f.number
		}
		return true
	}
	if s.reduced {
		f.kind, f.isShown = frameKey, true
	} else {
		f.kind, f.isShown = frameType(f.bits(2)), f.Flag()
	}
	if f.isShown {
		f.readPresentationTime()
		f.isShowable = f.kind != frameKey
	} else {
		f.isShowable = f.Flag()
	}
	f.resilient = f.kind == frameKey && f.isShown || f.kind == frameSwitch || s.reduced || f.Flag()
	f.fixedModel = f.Flag()
	f.screenTools = s.screenTools.decide(f.headerReader)
	if f.screenTools {
		f.integerVectors = s.integerVectors.decide(f.headerReader)
	}
	if f.isIntra() {
		f.integerVectors = true
	}
	if s.hasFrameNumbers {
		f.number = f.bits(s.numberBits)
	}
	if !s.reduced {
		f.hasSize = f.kind == frameSwitch || f.Flag()
	}
	if s.hasOrder {
		f.order = f.bits(s.orderBits)
	}
	f.primary = noPrimary
	if !f.resilient && !f.isIntra() {
		f.primary = f.bits(3)
	}
	if s.hasModel {
		f.skipRemovalTimes()
	}
	if f.isIntra() {
		if !f.readIntra() {
			return false
		}
	} else if !f.readInter() {
		return false
	}
	if !s.reduced && !f.fixedModel {
		f.keepsModel = !f.Flag()
	}
	if !f.readTiles() {
		return false
	}
	f.readQuantizer()
	if !f.readSegments() {
		return false
	}
	f.readChanges()
	f.findLossless()
	if !f.readDeblocking() {
		return false
	}
	if !f.lossless && s.directionalFilter && !f.copiesFrame {
		f.readDirectional()
	}
	if (!f.lossless || f.codedWidth != f.width) && s.restoration && !f.copiesFrame {
		f.readRestoration()
	}
	if !f.lossless {
		f.transforms = transformLargest
		if f.Flag() {
			f.transforms = transformSwitchable
		}
	}
	if !f.isIntra() {
		f.pairs = f.Flag()
		if f.pairs && s.hasOrder && !f.readSkipMode() {
			return false
		}
		f.warpedMotion = !f.resilient && s.warpedMotion && f.Flag()
	}
	f.fewTransforms = f.Flag()
	if !f.readGlobalMotion() {
		return false
	}
	return !s.grain || !f.isShown && !f.isShowable || f.readGrain()
}

// readPresentationTime reads the time to show the frame. The decoder does not use it.
func (f *frameReader) readPresentationTime() {
	if f.sequence.hasModel && !f.sequence.equalTimes {
		f.Bits(f.sequence.presentationBits)
	}
}

// skipRemovalTimes reads the times for the model of the decoder. The decoder does not use them.
func (f *frameReader) skipRemovalTimes() {
	if !f.Flag() {
		return
	}
	for i := range f.sequence.points {
		p := &f.sequence.operatingPoints[i]
		if p.hasDelays && (p.layers == 0 || p.contains(f.temporal, f.spatial)) {
			f.Bits(f.sequence.removalBits)
		}
	}
}

// contains tells if a layer is part of the operating point.
//
// Parameters:
//   - temporal, spatial: the layer.
func (p *operatingPoint) contains(temporal, spatial int) bool {
	return p.layers>>uint(temporal)&1 != 0 && p.layers>>uint(spatial+8)&1 != 0
}

// skipOrders reads the positions of the stored frames. The decoder does not use them.
func (f *frameReader) skipOrders() {
	if f.resilient && f.sequence.hasOrder {
		for range storedFrames {
			f.bits(f.sequence.orderBits)
		}
	}
}

// readIntra reads the elements that are only for frames without motion.
func (f *frameReader) readIntra() bool {
	f.refresh = 0xff
	if f.kind != frameKey || !f.isShown {
		f.refresh = uint8(f.bits(8))
	}
	if f.refresh != 0xff {
		f.skipOrders()
	}
	if !f.readSize(false) {
		return false
	}
	f.copiesFrame = f.screenTools && f.codedWidth == f.width && f.Flag()
	return true
}

// readInter reads the elements that are only for frames with motion.
func (f *frameReader) readInter() bool {
	s := f.sequence
	f.refresh = 0xff
	if f.kind != frameSwitch {
		f.refresh = uint8(f.bits(8))
	}
	f.skipOrders()
	isShort := s.hasOrder && f.Flag()
	if isShort {
		last, golden := f.bits(3), f.bits(3)
		if !f.findReferences(last, golden) {
			return false
		}
	}
	for i := range f.references {
		if !isShort {
			f.references[i] = f.bits(3)
		}
		if s.hasFrameNumbers {
			distance := f.bits(s.numberDistanceBits) + 1
			number := (f.number + 1<<uint(s.numberBits) - distance) & (1<<uint(s.numberBits) - 1)
			if stored := f.stored[f.references[i]]; stored == nil || stored.number != number {
				return false
			}
		}
	}
	if !f.readSize(!f.resilient && f.hasSize) {
		return false
	}
	f.eighths = !f.integerVectors && f.Flag()
	f.filter = tapsSwitchable
	if !f.Flag() {
		f.filter = uint8(f.bits(2))
	}
	f.motionModes = f.Flag()
	f.storedVectors = !f.resilient && s.storedVectors && s.hasOrder && f.Flag()
	return true
}

// findReferences finds the references from the display order of the stored frames.
//
// Parameters:
//   - last, golden: the references that the header contains.
func (f *frameReader) findReferences(last, golden int) bool {
	const used = math.MinInt
	var distances [storedFrames]int
	first := 0
	for i, stored := range f.stored {
		if stored == nil {
			return false
		}
		distances[i] = f.sequence.distance(stored.order, f.order)
		if distances[i] < distances[first] {
			first = i
		}
	}
	distances[last], distances[golden] = used, used
	f.references = [references]int{last, -1, -1, golden, -1, -1, -1}

	// latest finds the last frame that is not used yet and whose distance has the correct sign. It returns -1 if there is none.
	latest := func(isBefore bool) int {
		found := -1
		for i, d := range distances {
			if d != used && d < 0 == isBefore && (found < 0 || d >= distances[found]) {
				found = i
			}
		}
		return found
	}
	// earliest finds the first frame after the present frame that is not used yet.
	earliest := func() int {
		found := -1
		for i, d := range distances {
			if d >= 0 && (found < 0 || d < distances[found]) {
				found = i
			}
		}
		return found
	}
	set := func(reference, found int) {
		f.references[reference] = found
		if found >= 0 {
			distances[found] = used
		}
	}
	set(6, latest(false))
	set(4, earliest())
	set(5, earliest())
	for i := range f.references {
		if f.references[i] < 0 {
			if set(i, latest(true)); f.references[i] < 0 {
				f.references[i] = first
			}
		}
	}
	return true
}

// readSize reads the size of the frame.
//
// Parameters:
//   - fromReference: true if the size can be the same as that of a reference.
func (f *frameReader) readSize(fromReference bool) bool {
	s := f.sequence
	if fromReference {
		for _, reference := range f.references {
			if !f.Flag() {
				continue
			}
			stored := f.stored[reference]
			if stored == nil {
				return false
			}
			f.width, f.height = stored.width, stored.height
			f.renderWidth, f.renderHeight = stored.renderWidth, stored.renderHeight
			if f.width > s.width || f.height > s.height {
				return false
			}
			f.readScale()
			return true
		}
	}
	f.width, f.height = s.width, s.height
	if f.hasSize {
		f.width, f.height = f.bits(s.widthBits)+1, f.bits(s.heightBits)+1
		if f.width > s.width || f.height > s.height {
			return false
		}
	}
	f.readScale()
	f.renderWidth, f.renderHeight = f.width, f.height
	if f.Flag() {
		f.renderWidth, f.renderHeight = f.bits(16)+1, f.bits(16)+1
	}
	return true
}

// readScale reads the scale of the super resolution.
func (f *frameReader) readScale() {
	f.scale, f.codedWidth = 8, f.width
	if f.sequence.superResolution && f.Flag() {
		f.scale = 9 + f.bits(3)
		f.codedWidth = max((f.width*8+f.scale>>1)/f.scale, min(16, f.width))
	}
}

// log2Tiles returns the smallest logarithm for which size << logarithm is not less than the target.
//
// Parameters:
//   - size: the size.
//   - target: the target.
func log2Tiles(size, target int) int {
	k := 0
	for size<<uint(k) < target {
		k++
	}
	return k
}

// readTiles reads the positions of the tiles.
func (f *frameReader) readTiles() bool {
	t := &f.tiles
	t.uniform = f.Flag()
	size := 6 + number(f.sequence.largeSquares)
	columns, rows := (f.codedWidth+1<<uint(size)-1)>>uint(size), (f.height+1<<uint(size)-1)>>uint(size)
	mostWidth := 4096 >> uint(size)
	mostArea := 4096 * 2304 >> uint(2*size)
	leastColumns := log2Tiles(mostWidth, columns)
	least := max(log2Tiles(mostArea, columns*rows), leastColumns)
	if t.uniform {
		// split divides a side of the frame in equal parts.
		split := func(starts *[maxTilesSide + 1]int, length, least int) (log2Count, count int) {
			most := log2Tiles(1, min(length, maxTilesSide))
			log2Count = least
			for log2Count < most && f.Flag() {
				log2Count++
			}
			size := 1 + (length-1)>>uint(log2Count)
			for position := 0; position < length; position += size {
				starts[count] = position
				count++
			}
			return log2Count, count
		}
		t.log2Columns, t.columns = split(&t.columnStarts, columns, leastColumns)
		t.log2Rows, t.rows = split(&t.rowStarts, rows, max(least-t.log2Columns, 0))
	} else {
		// split reads the size of each tile.
		split := func(starts *[maxTilesSide + 1]int, length, most int) (log2Count, count, widest int) {
			for position := 0; position < length && count < maxTilesSide; count++ {
				size := 1 + f.uniform(min(length-position, most))
				starts[count] = position
				position += size
				widest = max(widest, size)
			}
			return log2Tiles(1, count), count, widest
		}
		var widest int
		t.log2Columns, t.columns, widest = split(&t.columnStarts, columns, mostWidth)
		area := columns * rows
		if least > 0 {
			area >>= uint(least + 1)
		}
		t.log2Rows, t.rows, _ = split(&t.rowStarts, rows, max(area/widest, 1))
	}
	t.columnStarts[t.columns], t.rowStarts[t.rows] = columns, rows
	if t.log2Columns > 0 || t.log2Rows > 0 {
		t.last = f.bits(t.log2Columns + t.log2Rows)
		if t.last >= t.columns*t.rows {
			return false
		}
		t.sizeBytes = f.bits(2) + 1
	}
	return true
}

// readQuantizer reads the quantizers.
func (f *frameReader) readQuantizer() {
	q := &f.quantizer
	q.index = f.bits(8)
	q.meanDelta[0] = f.signedIfSet(7)
	if !f.sequence.monochrome {
		isSeparate := f.sequence.separateChromaQuantity && f.Flag()
		q.meanDelta[1], q.delta[1] = f.signedIfSet(7), f.signedIfSet(7)
		q.meanDelta[2], q.delta[2] = q.meanDelta[1], q.delta[1]
		if isSeparate {
			q.meanDelta[2], q.delta[2] = f.signedIfSet(7), f.signedIfSet(7)
		}
	}
	if q.hasMatrices = f.Flag(); q.hasMatrices {
		q.matrices[0], q.matrices[1] = f.bits(4), f.bits(4)
		q.matrices[2] = q.matrices[1]
		if f.sequence.separateChromaQuantity {
			q.matrices[2] = f.bits(4)
		}
	}
}

// readSegments reads the features of the segments.
func (f *frameReader) readSegments() bool {
	h := &f.segments
	if h.enabled = f.Flag(); !h.enabled {
		for i := range h.data.segments {
			h.data.segments[i].reference = -1
		}
		return true
	}
	h.updatesMap, h.updatesData = true, true
	if f.primary != noPrimary {
		h.updatesMap = f.Flag()
		h.temporal = h.updatesMap && f.Flag()
		h.updatesData = f.Flag()
	}
	if !h.updatesData {
		// The data are the same as in the primary frame.
		primary := f.primaryFrame()
		if primary == nil {
			return false
		}
		h.data = primary.segments.data
		return true
	}
	h.data.last = -1
	for i := range h.data.segments {
		s := &h.data.segments[i]
		if f.Flag() {
			s.quantizer, h.data.last = int(f.Signed(9)), i
		}
		for k := range s.levels {
			if f.Flag() {
				s.levels[k], h.data.last = int(f.Signed(7)), i
			}
		}
		s.reference = -1
		if f.Flag() {
			s.reference = f.bits(3)
		}
		s.skip, s.global = f.Flag(), f.Flag()
		if s.reference >= 0 || s.skip || s.global {
			h.data.last, h.data.beforeAll = i, true
		}
	}
	return true
}

// readChanges reads which properties can change in the frame.
func (f *frameReader) readChanges() {
	c := &f.changes
	if f.quantizer.index == 0 {
		return
	}
	if c.quantizer = f.Flag(); !c.quantizer {
		return
	}
	c.quantizerShift = f.bits(2)
	if f.copiesFrame {
		return
	}
	if c.filter = f.Flag(); c.filter {
		c.filterShift, c.separate = f.bits(2), f.Flag()
	}
}

// findLossless calculates the quantizers of the segments and finds the segments that are lossless.
func (f *frameReader) findLossless() {
	q := &f.quantizer
	noDelta := q.meanDelta == [3]int{} && q.delta == [3]int{}
	f.lossless = true
	for i := range f.segments.quantizers {
		index := q.index
		if f.segments.enabled {
			index = clip(index+f.segments.data.segments[i].quantizer, 0, 255)
		}
		f.segments.quantizers[i] = index
		f.segments.lossless[i] = index == 0 && noDelta
		f.lossless = f.lossless && f.segments.lossless[i]
	}
}

// readDeblocking reads the properties of the filter for the edges of the blocks.
func (f *frameReader) readDeblocking() bool {
	d := &f.deblocking
	d.deltas = defaultDeltas
	if f.lossless || f.copiesFrame {
		d.hasDeltas = true
		return true
	}
	d.luma = [2]int{f.bits(6), f.bits(6)}
	if !f.sequence.monochrome && d.luma != [2]int{} {
		d.chroma = [2]int{f.bits(6), f.bits(6)}
	}
	d.sharpness = f.bits(3)
	if f.primary != noPrimary {
		primary := f.primaryFrame()
		if primary == nil {
			return false
		}
		d.deltas = primary.deblocking.deltas
	}
	if d.hasDeltas = f.Flag(); d.hasDeltas && f.Flag() {
		for _, deltas := range [][]int{d.deltas.references[:], d.deltas.modes[:]} {
			for i := range deltas {
				if f.Flag() {
					deltas[i] = int(f.Signed(7))
				}
			}
		}
	}
	return true
}

// readDirectional reads the properties of the directional filter.
func (f *frameReader) readDirectional() {
	d := &f.directional
	d.damping, d.bits = f.bits(2)+3, f.bits(2)
	for i := range 1 << uint(d.bits) {
		d.luma[i] = f.bits(6)
		if !f.sequence.monochrome {
			d.chroma[i] = f.bits(6)
		}
	}
}

// readRestoration reads the properties of the restoration filters.
func (f *frameReader) readRestoration() {
	s, h := f.sequence, &f.restoration
	planes := 3
	if s.monochrome {
		planes = 1
	}
	for i := range planes {
		h.types[i] = restorationType(f.bits(2))
	}
	if !h.isOn() {
		h.unitLog2[0] = 8
		return
	}
	h.unitLog2[0] = 6 + number(s.largeSquares)
	if f.Flag() {
		h.unitLog2[0]++
		if !s.largeSquares {
			h.unitLog2[0] += f.bits(1)
		}
	}
	h.unitLog2[1] = h.unitLog2[0]
	if (h.types[1] != restorationNone || h.types[2] != restorationNone) && s.smallX && s.smallY {
		h.unitLog2[1] -= f.bits(1)
	}
}

// readSkipMode finds the two references for the skip mode and reads if blocks can use the mode.
func (f *frameReader) readSkipMode() bool {
	s := f.sequence
	var orders [references]int
	before, after := -1, -1
	for i, reference := range f.references {
		stored := f.stored[reference]
		if stored == nil {
			return false
		}
		orders[i] = stored.order
		switch d := s.distance(orders[i], f.order); {
		case d > 0:
			if after < 0 || s.distance(orders[after], orders[i]) > 0 {
				after = i
			}
		case d < 0:
			if before < 0 || s.distance(orders[i], orders[before]) > 0 {
				before = i
			}
		}
	}
	other := after
	if before >= 0 && after < 0 {
		// Use the two nearest references before the present frame.
		for i, order := range orders {
			if s.distance(order, orders[before]) < 0 && (other < 0 || s.distance(order, orders[other]) > 0) {
				other = i
			}
		}
	}
	if before >= 0 && other >= 0 {
		f.skipReferences = [2]int{min(before, other), max(before, other)}
		f.skipModes = f.Flag()
	}
	return true
}

// readGlobalMotion reads the motion of the full frame for each reference.
func (f *frameReader) readGlobalMotion() bool {
	for i := range f.global {
		f.global[i] = noWarp
	}
	if f.isIntra() {
		return true
	}
	for i := range f.global {
		w := &f.global[i]
		switch {
		case !f.Flag():
			continue
		case f.Flag():
			w.kind = warpRotation
		case f.Flag():
			w.kind = warpTranslation
		default:
			w.kind = warpAffine
		}
		reference := &noWarp
		if f.primary != noPrimary {
			primary := f.primaryFrame()
			if primary == nil {
				return false
			}
			reference = &primary.global[i]
		}
		// read reads one element of the matrix.
		read := func(k, bits, shift int) {
			one := noWarp.matrix[k]
			w.matrix[k] = int32(f.near(int(reference.matrix[k]-one)>>uint(shift), bits))<<uint(shift) + one
		}
		bits, shift := 9-number(!f.eighths), 13+number(!f.eighths)
		if w.kind >= warpRotation {
			read(2, 12, 1)
			read(3, 12, 1)
			bits, shift = 12, 10
		}
		if w.kind == warpAffine {
			read(4, 12, 1)
			read(5, 12, 1)
		} else {
			w.matrix[4], w.matrix[5] = -w.matrix[3], w.matrix[2]
		}
		read(0, bits, shift)
		read(1, bits, shift)
	}
	return true
}

// readGrain reads the parameters of the film grain.
func (f *frameReader) readGrain() bool {
	s, g := f.sequence, &f.grain
	if g.present = f.Flag(); !g.present {
		return true
	}
	seed := f.Bits(16)
	if f.kind == frameInter && !f.Flag() {
		// The parameters are the same as in a reference.
		reference := f.bits(3)
		for _, index := range f.references {
			if index == reference && f.stored[reference] != nil {
				g.grainData = f.stored[reference].grain.grainData
				g.seed = seed
				return true
			}
		}
		return false
	}
	g.seed = seed
	// points reads the points of a function that gives the strength of the grain.
	points := func(most int) (list [][2]uint8, ok bool) {
		n := f.bits(4)
		if n > most {
			return nil, false
		}
		for i := range n {
			list = append(list, [2]uint8{uint8(f.bits(8)), uint8(f.bits(8))})
			if i > 0 && list[i-1][0] >= list[i][0] {
				return nil, false
			}
		}
		return list, true
	}
	var ok bool
	if g.lumaPoints, ok = points(14); !ok {
		return false
	}
	g.fromLuma = !s.monochrome && f.Flag()
	isSmall := s.smallX && s.smallY
	if !s.monochrome && !g.fromLuma && (!isSmall || len(g.lumaPoints) > 0) {
		for plane := range g.chromaPoints {
			if g.chromaPoints[plane], ok = points(10); !ok {
				return false
			}
		}
	}
	if isSmall && len(g.chromaPoints[0]) > 0 != (len(g.chromaPoints[1]) > 0) {
		return false
	}
	g.scaleShift, g.lag = f.bits(2)+8, f.bits(2)
	factors := 2 * g.lag * (g.lag + 1)
	if len(g.lumaPoints) > 0 {
		for i := range factors {
			g.lumaFactors[i] = int8(f.bits(8) - 128)
		}
		factors++ // The last factor for chroma is for the luma grain.
	}
	for plane := range g.chromaFactors {
		if len(g.chromaPoints[plane]) > 0 || g.fromLuma {
			for i := range factors {
				g.chromaFactors[plane][i] = int8(f.bits(8) - 128)
			}
		}
	}
	g.factorShift, g.grainShift = uint(f.bits(2)+6), f.bits(2)
	for plane := range g.chromaPoints {
		if len(g.chromaPoints[plane]) > 0 {
			g.chromaGain[plane], g.chromaLumaGain[plane] = f.bits(8)-128, f.bits(8)-128
			g.chromaOffset[plane] = f.bits(9) - 256
		}
	}
	g.overlap, g.limited = f.Flag(), f.Flag()
	return true
}
