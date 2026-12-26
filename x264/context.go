// The state of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/common.h in x264 core 165, commit b35605ac.

package x264

import (
	"fmt"
	"sync"
)

// sliceHeader is the header of a slice.
type sliceHeader struct {
	kind              sliceType
	first             int // The first macroblock.
	last              int // The last macroblock.
	number            int // The number of the reference picture.
	mbaff             bool
	idrID             int
	poc               int
	bottomDifference  int
	directSpatial     bool
	overrideCounts    bool
	counts            [2]int // The number of references in each list.
	reorder           [2]bool
	order             [2][maxReferences]struct{ operation, argument int }
	weights           [2 * maxReferences][3]weight
	weighted          bool
	removals          int // The number of entries in remove.
	removeFromEnd     int
	remove            [maxReferences]struct{ difference, poc int }
	cabacTable        int
	quantizer         int
	deltaQuantizer    int
	disableDeblocking int
	alphaC0Offset     int
	betaOffset        int
	unitPriority      int
}

// frameStatistics has the statistics of a picture.
type frameStatistics struct {
	vectorBits, textureBits, otherBits int
	macroblocks                        [macroblockTypes]int
	intra, inter, skipped              int
	transform8x8                       [2]int
	references                         [2][2 * maxReferences]int
	partitions                         [partitions]int
	patterns                           [6]int
	modes                              [4][13]int
	fields                             [3]int
	directScores                       [2]int
	squaredErrors                      [3]int64
	ssim                               float64
	ssimCount                          int
}

// statistics has the statistics of all pictures. The first index is the type of the slice.
type statistics struct {
	frames         [3]int
	sizes          [3]int64
	quantizers     [3]float64
	consecutiveB   [maxBFrames + 1]int
	squaredErrors  [3]float64
	psnr           [3]float64
	psnrPlanes     [3][3]float64
	ssim           [3]float64
	durations      [3]float64
	macroblocks    [3][macroblockTypes]int64
	partitions     [2][partitions]int64
	transform8x8   [2]int64
	references     [2][2][2 * maxReferences]int64
	patterns       [6]int64
	modes          [4][13]int64
	fields         [3]int64
	directScores   [2]int
	directFrames   [2]int
	weightedFrames [2]int
}

// costTables has the number of bits for the decisions, multiplied by lambda. The first index is the quantizer.
type costTables struct {
	vectors      [quantizers][]uint16 // The costs of the components of a vector. The middle is the value zero.
	wholeVectors [quantizers][4][]uint16
	references   [quantizers][3][33]uint16
}

// frameState has the fields of the encoder that a thread gets from the thread of the picture before.
type frameState[P sample] struct {
	frameIndex           int
	frameNumber          int
	frameThreads         int // The number of pictures that the threads encode at the same time.
	unitType             UnitType
	unitPriority         int
	displayedFields      int64
	lastDisplayedFields  int
	previousDuration     int64
	codedFields          int64
	removalDelay         int64
	codedFieldsLookahead int64
	removalLookahead     int64
	refreshOffset        int64
	refreshOffsetNext    int64
	queuedRefresh        bool
	lastIDRTime          int64
	idrID                int

	matrices        *matrixTables
	costs           *costTables
	chromaQuantizer []uint8 // The quantizer of the chroma for each quantizer of the luma.

	header       sliceHeader
	sps          *sequence
	pps          *pictureSet
	headerBackup *sliceHeader // The header of the picture before, if the stream needs it again.

	frames struct {
		reference           frameList[P]
		lastKeyframe        int
		lastIDR             int
		lastOpenPOC         int
		input               int
		buffer              int
		mostReferences      [2]int
		delay               int
		delayB              int
		delayTime           int64
		firstPTS            int64
		previousPTS         [2]int64
		largestPTS          int64
		secondPTS           int64
		haveLow             bool
		haveSmallExhaustive bool
	}

	source          *frame[P]
	output          *frame[P]
	referenceCounts [2]int
	references      [2][maxReferences + 3]*frame[P]
	nearest         [2]*frame[P]
	reordered       [2]bool
	initialDelay    int
	initialOffset   int
	reorderedDelay  int64
}

// sharedState has the data that all threads share.
type sharedState[P sample] struct {
	current        frameList[P] // The pictures that have a type.
	mutex          sync.Mutex   // It locks the lists of the free pictures and the number of users of each picture.
	unused         [2]frameList[P]
	blankUnused    frameList[P]
	lookahead      *lookahead[P]
	threads        []*coder[P]
	lookaheadCoder []*coder[P]
}

// coefficients has the coefficients of a macroblock.
type coefficients struct {
	means16     [3]block4
	chromaMeans [2][8]int32
	large       [12]block8
	small       [48]block4
}

// coder encodes the pictures of one thread.
type coder[P sample] struct {
	frameState[P]
	k *kernels[P]

	// The comparisons for the decisions, and for the search of vectors with complete pixels.
	compare, compareWhole *[blockSizes]compareFunc[P]
	compareSATD           bool // compare uses the transform and compareWhole does not.

	param  *Parameters
	shared *sharedState[P]

	active     bool
	index      int
	sliceStart int // The first row of macroblocks of the thread.
	knownRows  int // The number of complete rows of macroblocks in the reference pictures, if the program uses threads for pictures.
	sliceEnd   int
	slicePass  int
	mutex      sync.Mutex
	changed    sync.Cond
	done       chan struct{} // The thread sends a value after its slices are complete.

	units  unitWriter
	cabac  cabacCoder[P]
	cavlc  cavlcCoder[P]
	writer entropyCoder // The coder that writes the slice: cabac or cavlc.

	// The coders that count the bits for the mode decision.
	cabacSizer cabacCoder[P]
	cavlcSizer cavlcCoder[P]
	sizer      entropyCoder // One of the two.
	rate       *rateControl[P]
	totals     statistics
	stat       frameStatistics

	dct coefficients
	mb  macroblock[P]

	noiseOffsets   *[4][64]uint32
	noiseSums      *[4][64]uint32
	noiseCount     *[4]uint32
	denoiseOffsets [4][64]uint32
	noiseSumBuffer [2][4][64]uint32
	noiseCounts    [2][4]uint32

	chromaShiftX, chromaShiftY int
	chromaSizes                [blockSizes]blockSize // The size of the chroma for each size of the luma.
	scratch                    scratchBuffers
	block                      [16 * 16]P     // Temporary memory for one prediction.
	whole                      wholeSearch[P] // The search that operates now.
	borders                    [5][3][]P      // The last rows of the macroblocks above, before the deblocking filter. They start at borderStart.
	strengths                  [2][]strengths
	predict16                  *[7]predictFunc[P]
	predictChroma              *[7]predictFunc[P]
	predict4                   *[12]predictFunc[P]
	trellisStates              trellisBuffers
	pairs                      *pairBuffers[P]
	black                      [8 * outputStride]P // Samples with the value zero.
	decision                   *analysis[P]
	slice                      sliceWriter[P]
}

// scratchBuffers has memory for results that a function needs only for a short time.
type scratchBuffers struct {
	half    []int32
	trellis trellis
	numbers []int
	costs   []int16
	found   []int16
	matches []match
}

// borderStart is the position of the first macroblock in the borders.
const borderStart = 16

// logf sends a message to the program.
//
// Parameters:
//   - level: the importance.
//   - format, args: the message.
func (h *coder[P]) logf(level LogLevel, format string, args ...any) {
	if level <= h.param.LogLevel && h.param.Log != nil {
		h.param.Log(level, fmt.Sprintf(format, args...))
	}
}

// strengthsAt returns the strengths of the edges of a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (h *coder[P]) strengthsAt(x, y int) *strengths {
	if h.param.SlicedThreads {
		x += y * h.mb.stride
	}
	return &h.strengths[y&1][x]
}

// broadcastPass tells the other threads that this thread is complete with a pass of its slice.
//
// Parameters:
//   - pass: the number of the pass.
func (h *coder[P]) broadcastPass(pass int) {
	h.mutex.Lock()
	h.slicePass = pass
	h.changed.Broadcast()
	h.mutex.Unlock()
}

// waitPass waits until the thread is complete with a pass of its slice.
//
// Parameters:
//   - pass: the number of the pass.
func (h *coder[P]) waitPass(pass int) {
	h.mutex.Lock()
	for h.slicePass < pass {
		h.changed.Wait()
	}
	h.mutex.Unlock()
}
