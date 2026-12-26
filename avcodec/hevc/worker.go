// HEVC decoding of complete pictures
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

// Ported to Go from libavcodec/hevc/hevcdec.c in FFmpeg 9.1.

package hevc

import "github.com/avsuite-go/ffmpeg/internal/progress"

// job is the decoding of a picture after its headers.
type job struct {
	layout  *layout
	picture *picture
	slices  []*slice
	uses    []*picture // The picture and its references.
	worker  *worker
	done    chan struct{}
}

// worker decodes pictures. It keeps its memory for the subsequent picture.
type worker struct {
	tree     tree
	depth    int     // The depth of the samples for the painter.
	finished []int32 // The number of complete blocks in each row of coding tree blocks.
	decoded  int     // The number of rows, from the top, with only complete blocks.
}

// run decodes a picture.
//
// Parameters:
//   - j: the job.
func (w *worker) run(j *job) {
	// The other goroutines must not wait for a picture that is damaged.
	defer func() {
		j.picture.rows.Report(progress.All)
		close(j.done)
	}()
	t := &w.tree
	t.layout, t.picture = j.layout, j.picture
	if t.painter == nil || w.depth != j.layout.depth {
		t.painter, w.depth = newPainter(j.layout.depth), j.layout.depth
	}
	t.prepare(j.layout)
	t.painter.start(t)
	w.finished, w.decoded = cleared(w.finished, t.rows), 0

	next := 0 // The address of the first block that is not complete.
	for _, s := range j.slices {
		if int(t.addresses[s.start]) < next {
			continue // The stream has this part of the picture two times.
		}
		// The decoder ignores a damaged slice.
		_ = t.decodeSlice(s, func(position int) {
			next = int(t.addresses[position]) + 1
			w.finish(position / t.columns)
		})
	}
	for w.decoded < t.rows {
		w.finishRow()
	}
}

// finish counts the complete blocks in a row, and operates the filters after the last one.
//
// Parameters:
//   - row: the row of the block.
func (w *worker) finish(row int) {
	w.finished[row]++
	for w.decoded < w.tree.rows && int(w.finished[w.decoded]) == w.tree.columns {
		w.finishRow()
	}
}

// finishRow operates the filters after a complete row. They cannot change this row, because the prediction of the subsequent row
// uses its samples.
func (w *worker) finishRow() {
	w.decoded++
	if w.decoded > 1 {
		w.filterRow(w.decoded - 2)
	}
	if w.decoded == w.tree.rows {
		w.filterRow(w.decoded - 1)
	}
}

// filterRow operates the filters on a row of coding tree blocks.
//
// Parameters:
//   - row: the row.
func (w *worker) filterRow(row int) {
	t := &w.tree
	t.painter.deblockRow(t, row)
	if t.sps.SampleAdaptiveOffsetEnabledFlag {
		t.painter.addOffsets(t, row)
	}
	t.picture.rows.Report((row+1)<<t.blockBits - offsetBorder)
}
