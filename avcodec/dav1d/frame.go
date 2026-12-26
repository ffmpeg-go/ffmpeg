// dav1d, decoding of a frame
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/decode.c and src/thread_task.c in dav1d 1.6.0.

package dav1d

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/progress"
)

// errReference shows that a frame needs a frame that is not available or not correct.
var errReference = errors.New("the AV1 frame uses a reference that is not available")

// frame has the data for the decoding of one frame. The decoder uses the memory again for later frames.
//
// The decoding has three stages. The first stage reads the elements of the bitstream, the second stage makes the samples from the
// predictions and the coefficients, and the third stage applies the filters. In each stage, the tile columns are independent.
type frame struct {
	parsing
	picture     *picture // The decoded samples.
	output      *picture // The samples after super resolution. Without super resolution, this is the same picture.
	references  [references]*picture
	scales      [references][2]scaling // The horizontal and the vertical relation to each reference.
	warps       [references]bool       // The motion of the full frame can be a warp.
	pairWeights [references][references]uint8
	lines       samples // The last row of each row of superblocks before the filters. A row has 4 * stride samples.

	tiles [][]byte        // The data of each tile.
	input *model          // The probabilities at the start of each tile.
	ready <-chan struct{} // The end of the first stage of the frame before this one, or nil.
	read  chan struct{}   // The end of the first stage of this frame.

	readers  []*tileReader // One for each tile column.
	painters []painter
	filter   rowFilter
	depth    int       // The number of bits in a sample for painters and filter.
	tileRows []tileRow // The elements for each row of superblocks and each tile column.
	failed   atomic.Bool
	work     sync.WaitGroup // The goroutines of the frame.
}

// prepare sets all properties of the frame from the header.
//
// Parameters:
//   - s: the sequence header.
//   - h: the frame header.
//   - stored: the stored frames.
func (f *frame) prepare(s *sequenceHeader, h *frameHeader, stored *[storedFrames]*picture) error {
	f.geometry = newGeometry(s, h)
	f.failed.Store(false)
	f.read = make(chan struct{})
	f.scales, f.warps, f.parsing.scaled, f.orders = [references][2]scaling{}, [references]bool{}, [references]bool{}, [references]int{}
	if !h.isIntra() {
		if err := f.setReferences(stored); err != nil {
			return err
		}
	}
	f.input = nil
	if h.primary == noPrimary {
		f.input = newModel(h.quantizer.index)
	} else {
		f.input = f.references[h.primary].model
	}

	f.output = newPicture(s, h, h.width)
	f.picture = f.output.retain()
	if h.codedWidth != h.width {
		f.picture.release()
		f.picture = newPicture(s, h, h.codedWidth)
	}
	f.output.model = f.input
	if h.keepsModel {
		f.output.model = new(model)
	}
	f.setMotion()
	f.setSegments()

	f.quantizers.set(s, h, h.quantizer.index)
	f.setMatrices()
	if h.pairs {
		f.setPairWeights()
	}
	f.above = sized(f.above, h.tiles.rows*f.areaColumns)
	for i := range f.above {
		f.above[i].reset(h.isIntra())
	}
	f.resetPlan()
	f.setWorkers()
	return nil
}

// setReferences finds the references and their relation to the frame.
//
// Parameters:
//   - stored: the stored frames.
func (f *frame) setReferences(stored *[storedFrames]*picture) error {
	h := f.header
	for i, index := range h.references {
		r := stored[index]
		if r == nil || h.codedWidth*2 < r.width || h.height*2 < r.height || h.codedWidth > r.width*16 || h.height > r.height*16 ||
			!f.sequence.hasSameSamples(r.sequence) {
			return errReference
		}
		f.references[i] = r.retain()
		f.orders[i] = r.header.order
		if h.codedWidth != r.width || h.height != r.height {
			f.scales[i] = [2]scaling{newScaling(r.width, h.codedWidth), newScaling(r.height, h.height)}
			f.parsing.scaled[i] = true
		}
		global := &h.global[i]
		f.warps[i] = global.kind > warpTranslation && !h.integerVectors && global.setShear() && !f.parsing.scaled[i]
	}
	return nil
}

// hasSameSamples tells if the frames of two sequences have the same format.
//
// Parameters:
//   - t: the other header.
func (s *sequenceHeader) hasSameSamples(t *sequenceHeader) bool {
	return s.depth == t.depth && s.monochrome == t.monochrome && s.smallX == t.smallX && s.smallY == t.smallY
}

// hasCodedSize tells if a reference has the same size as the frame, in units of 8 samples.
//
// Parameters:
//   - r: the reference.
func (f *frame) hasCodedSize(r *picture) bool {
	return (r.header.codedWidth+7)>>3<<1 == f.columns && (r.height+7)>>3<<1 == f.rows
}

// setMotion prepares the vectors for this frame and for later frames.
func (f *frame) setMotion() {
	h, m := f.header, &f.motion
	f.output.hasMotion, f.output.orders = !h.isIntra(), f.orders
	if h.isIntra() && !h.copiesFrame {
		return
	}
	var further [references][references]int
	m.stored = [references][]storedVector{}
	if h.storedVectors {
		for i, r := range f.references {
			further[i] = r.orders
			if r.hasMotion && f.hasCodedSize(r) {
				m.stored[i] = r.motion
			}
		}
	}
	m.reset(f.sequence, h, f.orders, &further)
	f.output.motion = sized(f.output.motion, 16*f.areaRows*m.stride)
	m.output = f.output.motion
}

// setSegments prepares the numbers of the segments.
func (f *frame) setSegments() {
	h := &f.header.segments
	f.segments, f.oldSegments = nil, nil
	if !h.enabled {
		return
	}
	if primary := f.header.primary; primary != noPrimary && (h.temporal || !h.updatesMap) {
		if r := f.references[primary]; f.hasCodedSize(r) {
			f.oldSegments = r.segments
		}
	}
	f.segments = f.oldSegments
	if h.updatesMap || len(f.segments) == 0 {
		f.segments = make([]uint8, f.stride*32*f.areaRows)
	}
	f.output.segments = f.segments
}

// setMatrices finds the weights of the quantizers.
func (f *frame) setMatrices() {
	q := &f.header.quantizer
	for size := range f.matrices {
		for plane := range f.matrices[size] {
			f.matrices[size][plane] = nil
			if q.hasMatrices {
				f.matrices[size][plane] = quantizerMatrix(q.matrices[plane], plane > 0, size)
			}
		}
	}
}

// setPairWeights finds the weights for a mix of two predictions from the distances of the references.
func (f *frame) setPairWeights() {
	// steps has the relations of the distances where the weights change.
	steps := [3][2]int{{2, 3}, {2, 5}, {2, 7}}
	weights := [4][2]uint8{{9, 7}, {11, 5}, {12, 4}, {13, 3}}
	distance := func(i int) int { return min(abs(f.sequence.distance(f.orders[i], f.header.order)), 31) }
	for i := range references {
		for j := i + 1; j < references; j++ {
			first, second := distance(i), distance(j)
			order := number(second <= first)
			k := 0
			for k < 3 {
				a, b := second*steps[k][order], first*steps[k][1-order]
				if order == 0 && a < b || order == 1 && a > b {
					break
				}
				k++
			}
			f.pairWeights[i][j] = weights[k][order]
		}
	}
}

// setWorkers prepares the objects for the stages.
func (f *frame) setWorkers() {
	if columns := f.header.tiles.columns; len(f.readers) < columns || f.depth != f.sequence.depth {
		f.readers, f.painters, f.depth = f.readers[:0], nil, f.sequence.depth
		for range columns {
			f.readers = append(f.readers, newTileReader(&f.parsing))
			if f.depth == 8 {
				f.painters = append(f.painters, new(samplePainter[uint8]))
			} else {
				f.painters = append(f.painters, new(samplePainter[uint16]))
			}
		}
		f.filter = new(sampleFilter[uint16])
		if f.depth == 8 {
			f.filter = new(sampleFilter[uint8])
		}
	}
	size := f.squareRows*4*f.stride + vectorPadding
	for plane := range f.picture.planes {
		if f.depth == 8 {
			f.lines.bytes[plane] = sized(f.lines.bytes[plane], size)
		} else {
			f.lines.words[plane] = sized(f.lines.words[plane], size)
		}
	}
	f.filter.reset(f)
}

// decode decodes the frame. The frame can be in use after this function. Refer to finish.
//
// Parameters:
//   - parallel: true if the function starts goroutines and does not wait for them.
func (f *frame) decode(parallel bool) {
	columns := f.header.tiles.columns
	rows := 1
	if parallel {
		rows = f.squareRows
	}
	if n := rows * columns; len(f.tileRows) < n {
		f.tileRows = append(f.tileRows, make([]tileRow, n-len(f.tileRows))...)
	}
	if !parallel {
		f.decodeRows()
		return
	}

	parsed := make([]progress.Rows, columns)
	painted := make([]progress.Rows, columns)
	var parsing sync.WaitGroup
	parsing.Add(columns)
	f.work.Add(2*columns + 2)
	for column := range columns {
		go func() {
			defer f.work.Done()
			f.start()
			for row := range f.squareRows {
				if f.failed.Load() || !f.readRow(row, column, &f.tileRows[row*columns+column]) {
					break
				}
				parsed[column].Report(row + 1)
			}
			parsed[column].Report(progress.All)
			parsing.Done()
		}()
		go func() {
			defer f.work.Done()
			for row := range f.squareRows {
				if parsed[column].Wait(row + 1); f.failed.Load() {
					break
				}
				f.paintRow(row, column, &f.tileRows[row*columns+column])
				painted[column].Report(row + 1)
			}
			painted[column].Report(progress.All)
		}()
	}
	go func() {
		defer f.work.Done()
		parsing.Wait()
		f.finishParsing()
	}()
	go func() {
		defer f.work.Done()
		for row := range f.squareRows {
			for column := range painted {
				painted[column].Wait(row + 1)
			}
			if f.failed.Load() {
				break
			}
			f.filterRow(row)
		}
		f.finishPicture()
	}()
}

// decodeRows decodes the frame without other goroutines.
func (f *frame) decodeRows() {
	f.start()
	for row := 0; row < f.squareRows && !f.failed.Load(); row++ {
		for column := range f.header.tiles.columns {
			if !f.readRow(row, column, &f.tileRows[column]) {
				break
			}
			f.paintRow(row, column, &f.tileRows[column])
		}
		if !f.failed.Load() {
			f.filterRow(row)
		}
	}
	f.finishParsing()
	f.finishPicture()
}

// start waits until the frame before this one has all data that this frame needs for the first stage. The frame is incorrect if a
// reference is incorrect.
func (f *frame) start() {
	if f.ready != nil {
		<-f.ready
	}
	for _, r := range f.references {
		if r != nil && r.failed.Load() {
			f.failed.Store(true)
		}
	}
}

// readRow does the first stage for a row of superblocks in a tile column. The result is false after an error.
//
// Parameters:
//   - row: the row of superblocks.
//   - column: the tile column.
//   - to: receives the elements.
func (f *frame) readRow(row, column int, to *tileRow) bool {
	tiles := &f.header.tiles
	tile := 0
	for tile+1 < tiles.rows && tiles.rowStarts[tile+1] <= row {
		tile++
	}
	t := f.readers[column]
	if row == tiles.rowStarts[tile] {
		t.start(f.tiles[tile*tiles.columns+column], f.input, column, tile)
	}
	to.clear()
	if err := t.readRow(row<<uint(f.squareLog2), to); err != nil {
		f.failed.Store(true)
		return false
	}
	isLast := row+1 == f.squareRows || tile+1 < tiles.rows && row+1 == tiles.rowStarts[tile+1]
	if isLast && f.header.keepsModel && tile*tiles.columns+column == tiles.last {
		*f.output.model = *f.input
		f.output.model.update(&t.model, !f.header.isIntra())
	}
	return true
}

// paintRow does the second stage for a row of superblocks in a tile column.
//
// Parameters:
//   - row: the row of superblocks.
//   - column: the tile column.
//   - from: the elements.
func (f *frame) paintRow(row, column int, from *tileRow) {
	tiles, log2 := &f.header.tiles, uint(f.squareLog2)
	tile := 0
	for tile+1 < tiles.rows && tiles.rowStarts[tile+1] <= row {
		tile++
	}
	columns := span{tiles.columnStarts[column] << log2, min(tiles.columnStarts[column+1]<<log2, f.columns)}
	rows := span{tiles.rowStarts[tile] << log2, min(tiles.rowStarts[tile+1]<<log2, f.rows)}
	f.painters[column].paintRow(f, from, columns, rows, row<<log2)
	from.coefficients.release()
}

// filterRow does the third stage for a row of superblocks. Then other frames can use the rows.
//
// Parameters:
//   - row: the row of superblocks.
func (f *frame) filterRow(row int) {
	f.filter.filterRow(row)
	if row+1 < f.squareRows {
		f.output.rows.Report(4*f.square*(row+1) - 8)
	}
}

// finishParsing tells the next frame that the first stage is complete. Only this stage can find errors.
func (f *frame) finishParsing() {
	f.output.failed.Store(f.failed.Load())
	close(f.read)
}

// finishPicture completes the picture. No goroutine waits for the picture after this.
func (f *frame) finishPicture() { f.output.rows.Report(progress.All) }

// finish waits for all goroutines and releases the pictures.
func (f *frame) finish() {
	f.work.Wait()
	for i := range f.tileRows {
		if f.failed.Load() {
			f.tileRows[i].coefficients = coefficientList{} // Some coefficients are not zero.
		}
	}
	f.release()
}

// release releases the pictures.
func (f *frame) release() {
	for i := range f.references {
		f.references[i].release()
		f.references[i] = nil
	}
	f.motion.stored = [references][]storedVector{}
	f.picture.release()
	f.output.release()
	f.picture, f.output, f.tiles, f.input = nil, nil, nil, nil
}

// checkSize returns an error if a frame is too large.
//
// Parameters:
//   - h: the frame header.
func checkSize(h *frameHeader) error { return avutil.CheckImageSize(h.width, h.height) }

// setTiles finds the data of each tile. The result is false if a size is not correct.
//
// Parameters:
//   - groups: the tile groups. In each group, the size comes before each tile, but not before the last one.
func (f *frame) setTiles(groups []tileGroup) bool {
	size := f.header.tiles.sizeBytes
	for _, g := range groups {
		data := g.data
		for i := g.first; i < g.last; i++ {
			if len(data) < size {
				return false
			}
			length := 1
			for k, v := range data[:size] {
				length += int(v) << uint(8*k)
			}
			if data = data[size:]; length > len(data) {
				return false
			}
			f.tiles = append(f.tiles, data[:length])
			data = data[length:]
		}
		f.tiles = append(f.tiles, data)
	}
	return true
}

// inParallel calls a function for each number and uses all processors.
//
// Parameters:
//   - n: the number of calls.
//   - call: the function. Its parameter is a number from 0 to n - 1.
func inParallel(n int, call func(i int)) {
	var next atomic.Int32
	var group sync.WaitGroup
	for range min(n, runtime.GOMAXPROCS(0)) {
		group.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				call(i)
			}
		})
	}
	group.Wait()
}
