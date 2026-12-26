// Probe functions of video streams without a container
// Copyright (c) 2002-2003 Fabrice Bellard
// Copyright (c) 2006 Aurelien Jacobs
// Copyright (c) 2006-2009 Michael Niedermayer
// Copyright (c) 2008 Baptiste Coudurier
// Copyright (c) 2009 Michael Niedermayer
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

// Ported to Go from libavformat/rawdec.c, h261dec.c, h263dec.c, h264dec.c, hevcdec.c, vvcdec.c, m4vdec.c and mpegvideodec.c in FFmpeg 9.1.

package elementary

import (
	"bytes"
	"iter"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// aboveExtension is the score for a file that certainly has the format. It is one more than for the extension "mpg".
const aboveExtension = avformat.ProbeScoreExtension + 1

// codes returns each byte that is after a start code, and the bytes after it.
//
// Parameters:
//   - data: the start of the file.
func codes(data []byte) iter.Seq2[byte, []byte] {
	return func(yield func(byte, []byte) bool) {
		for position, code := range nal.StartCodes(data) {
			if !yield(code, data[position+4:]) {
				return
			}
		}
	}
}

// probeH264 is the Probe function for H.264.
//
// Parameters:
//   - data: the start of the file.
func probeH264(data []byte) int {
	const mostSPS, mostPPS = 32, 256
	// roles tells if each type of unit must be a reference (1), must not be a reference (-1), or is reserved (2).
	roles := [32]int8{2, 0, 0, 0, 0, -1, 1, -1, -1, 1, 1, 1, 1, -1, 2, 2, 2, 2, 2, 0}
	for i := 20; i < len(roles); i++ {
		roles[i] = 2
	}
	var hasSPS [mostSPS + 1]bool
	var hasPPS [mostPPS + 1]bool
	sps, pps, keySlices, slices, reserved := 0, 0, 0, 0, 0
	for code, rest := range codes(data) {
		if len(rest) < 2 {
			break
		}
		reference, kind := code>>5&3 != 0, code&0x1F
		if code&0x80 != 0 || roles[kind] == 1 && reference || roles[kind] == -1 && !reference {
			return 0
		}
		if roles[kind] == 2 && (code != 0 || rest[0] != 0 || rest[1] != 0) {
			reserved++
		}
		r := bitio.NewReader(rest)
		switch kind {
		case 1, 5: // Slices.
			r.UE()
			if r.UE() > 9 {
				return 0
			}
			id := r.UE()
			if id > mostPPS {
				return 0
			}
			if hasPPS[id] && kind == 1 {
				slices++
			} else if hasPPS[id] {
				keySlices++
			}
		case 7:
			r.Skip(14)
			if r.Bits(2) != 0 {
				return 0
			}
			r.Skip(8)
			id := r.UE()
			if id > mostSPS {
				return 0
			}
			hasSPS[id] = true
			sps++
		case 8:
			id := r.UE()
			if id > mostPPS {
				return 0
			}
			sequence := r.UE()
			if sequence > mostSPS {
				return 0
			}
			if hasSPS[sequence] {
				hasPPS[id] = true
				pps++
			}
		}
	}
	if sps > 0 && pps > 0 && (keySlices > 0 || slices > 3) && reserved < sps+pps+keySlices {
		return aboveExtension
	}
	return 0
}

// probeHEVC is the Probe function for HEVC.
//
// Parameters:
//   - data: the start of the file.
func probeHEVC(data []byte) int {
	vps, sps, pps, key := false, false, false, false
	for code, rest := range codes(data) {
		if len(rest) == 0 {
			break
		}
		if code&0x81 != 0 || rest[0]&0xF8 != 0 {
			return 0 // These bits are always zero in the first layer.
		}
		switch kind := code >> 1; kind {
		case 32:
			vps = true
		case 33:
			sps = true
		case 34:
			pps = true
		default:
			key = key || kind >= 16 && kind <= 21
		}
	}
	if vps && sps && pps && key {
		return aboveExtension
	}
	return 0
}

// probeVVC is the Probe function for VVC.
//
// Parameters:
//   - data: the start of the file.
func probeVVC(data []byte) int {
	const (
		firstKey, lastKey = 7, 10
		lastReservedKey   = 11
		unitOPI, unitSPS  = 12, 15
		unitPPS           = 16
		unitEnd, unitLast = 21, 22 // The end of the sequence and the end of the stream.
	)
	hasSPS, hasPPS, hasKey, ordered := false, false, false, false
	inOrder := false // A picture parameter set comes after a sequence parameter set.
	for code, rest := range codes(data) {
		if len(rest) == 0 {
			break
		}
		kind, temporal := rest[0]>>3, rest[0]&7
		if code&0x80 != 0 || code&0x3F > 55 || temporal == 0 {
			return 0
		}
		isFirstLayerOnly := kind >= firstKey && kind <= lastReservedKey || kind >= unitOPI && kind <= unitSPS ||
			kind == unitEnd || kind == unitLast
		if temporal != 1 && isFirstLayerOnly {
			return 0
		}
		switch {
		case kind == unitSPS:
			hasSPS = true
		case kind == unitPPS:
			hasPPS = true
			inOrder = inOrder || hasSPS
		case kind >= firstKey && kind <= lastKey:
			hasKey = true
			ordered = ordered || inOrder
		}
	}
	switch {
	case ordered:
		return aboveExtension
	case hasSPS && hasPPS && hasKey:
		return avformat.ProbeScoreExtension / 2
	case hasSPS || hasPPS || hasKey:
		return avformat.ProbeScoreExtension / 4
	}
	return 0
}

// probeMPEG4 is the Probe function for MPEG-4.
//
// Parameters:
//   - data: the start of the file.
func probeMPEG4(data []byte) int {
	objects, layers, pictures, headers, reserved, reservedMain := 0, 0, 0, 0, 0, 0
	state := ^uint32(0)
	for _, b := range data {
		state = state<<8 | uint32(b)
		if state&^0x1FF != 0 || state < 2 {
			continue
		}
		switch code := state & 0xFF; {
		case state < 0x100:
			reserved++
		case code == 0xB6:
			pictures++
		case code == 0xB5:
			headers++
		case code < 0x20:
			objects++
		case code < 0x30:
			layers++
		case code == 0xB7, code == 0xB8:
			reservedMain++
		case (code < 0xB0 || code > 0xB6) && (code < 0xBA || code > 0xC3):
			reserved++
		}
	}
	if 2*reservedMain < pictures {
		reserved += reservedMain // These codes are correct only in the main profile.
	}
	switch many := pictures+objects > 4; {
	case pictures < headers, pictures < layers, objects < layers, layers == 0:
		return 0
	case reserved == 0 && many:
		return avformat.ProbeScoreExtension
	case reserved == 0:
		return avformat.ProbeScoreExtension / 2
	case many:
		return avformat.ProbeScoreExtension / 10
	}
	return 0
}

// probeMPEG is the Probe function for MPEG-1 and MPEG-2.
//
// Parameters:
//   - data: the start of the file.
func probeMPEG(data []byte) int {
	pictures, sequences, slices, unordered, videoPackets := 0, 0, 0, 0, 0
	last := byte(0)
	isSlice := func(code byte) bool { return code >= 1 && code <= 0xAF }
	for code, rest := range codes(data) {
		switch {
		case code == 0xB3:
			if isMPEGSequence(rest) {
				sequences++
			}
		case code == 0:
			pictures++
		case code == 0xBA, code == 0xB6, code&0xE0 == 0xC0:
			return 0 // This is a program stream or a different codec.
		case isSlice(code):
			first := byte(1) // The smallest number that is in order.
			if isSlice(last) {
				first = last
			}
			if code == first || code > first && isSlice(last) {
				slices++
			} else {
				unordered++
			}
		case code&0xF0 == 0xE0:
			videoPackets++
		}
		last = code
	}
	switch {
	case sequences == 0, sequences*9 > pictures*10, pictures*9 > slices*10, slices <= unordered:
		return 0
	case videoPackets > 0:
		return avformat.ProbeScoreExtension / 4
	case pictures > 1:
		return aboveExtension
	}
	return avformat.ProbeScoreExtension / 2
}

// isMPEGSequence tells if a sequence header is correct.
//
// Parameters:
//   - data: the bytes after the start code.
func isMPEGSequence(data []byte) bool {
	const matrixSize = 64
	at := func(i int) byte { // The bytes after the data are zero.
		if i < len(data) {
			return data[i]
		}
		return 0
	}
	if at(6)&0x20 == 0 {
		return false
	}
	end := 7
	for _, mask := range []byte{2, 1} { // The matrices of the quantizer.
		if at(end)&mask != 0 {
			end += matrixSize
		}
		if end-8 >= len(data) {
			return false
		}
	}
	// The next start code.
	return at(end+1) == 0 && at(end+2) == 0 && at(end+3)&0xFE == 0
}

// probeH263 is the Probe function for H.263.
//
// Parameters:
//   - data: the start of the file.
func probeH263(data []byte) int {
	correct, incorrect, changes := 0, 0, 0
	lastFormat, lastTime, lastGroup := -1, -1, 0
	state := ^uint64(0)
	for _, b := range data {
		state = state<<8 | uint64(b)
		if state&0xFFFF80000000 != 0x80000000 {
			continue
		}
		if state&0x7C000000 != 0 { // A group of blocks.
			if group := int(state >> 26 & 0x1F); group < lastGroup {
				incorrect++
			} else {
				lastGroup = group
			}
			continue
		}
		time, format := int(state>>18&0xFF), int(state>>10&7)
		if format != lastFormat && lastFormat > 0 && lastFormat < 6 && format < 6 {
			changes++
		}
		if time == lastTime || format != 7 && state&(1<<9) == 0 && state&(1<<5) != 0 {
			incorrect++
			continue
		}
		if state&0x30000 == 0x20000 && format != 0 {
			correct++
			lastGroup = 0
		} else {
			incorrect++
		}
		lastFormat, lastTime = format, time
	}
	switch {
	case correct > 2*incorrect+2*changes+3:
		return avformat.ProbeScoreExtension
	case correct > 2*incorrect:
		return avformat.ProbeScoreExtension / 2
	}
	return 0
}

// probeH261 is the Probe function for H.261.
//
// Parameters:
//   - data: the start of the file.
func probeH261(data []byte) int {
	const none = 16
	// These tables give the number of the next group for the picture sizes QCIF and CIF.
	next := [2][16]byte{
		{1, 3, none, 5, none, 0, none, none, none, none, none, none, none, none, none, none},
		{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 0, none, none, none},
	}
	correct, incorrect, size := 0, 0, 0
	expected := byte(0)
	for i := 0; i+1 < len(data); i++ {
		if data[i] != 0 || data[i+1] == 0 {
			continue
		}
		// The start code is 15 zeros and a one at any position.
		shift := bits.Len8(data[i+1]) - 1
		window := uint64(0)
		for j := range 8 {
			window <<= 8
			if position := max(i-1, 0) + j; position < len(data) {
				window |= uint64(data[position])
			}
		}
		code := uint32(window >> (24 + shift))
		if code>>16 != 1 {
			continue
		}
		group := byte(code >> 12 & 0xF)
		if group == 0 {
			size = int(code >> 3 & 1)
		}
		if group == expected {
			correct++
		} else {
			incorrect++
		}
		expected = next[size][group]
	}
	switch {
	case correct > 2*incorrect+6:
		return avformat.ProbeScoreExtension
	case correct > 2*incorrect+2:
		return avformat.ProbeScoreExtension / 2
	}
	return 0
}

// probeMJPEG is the Probe function for motion JPEG.
//
// Parameters:
//   - data: the start of the file.
func probeMJPEG(data []byte) int {
	const (
		none = iota
		start
		frame
		scan
	)
	state, frames, incorrect := none, 0, 0
	// enter goes to the next state if the present state is correct.
	enter := func(from, to int) {
		if state == from {
			state = to
		} else {
			incorrect++
		}
	}
	for i := 0; i+1 < len(data); i++ {
		if data[i] != 0xFF {
			continue
		}
		switch code := data[i+1]; {
		case code == 0xD8:
			state = start
		case code >= 0xC0 && code <= 0xC3, code >= 0xC5 && code <= 0xC7, code == 0xF7:
			enter(start, frame)
		case code == 0xDA:
			enter(frame, scan)
		case code == 0xD9:
			if state == scan {
				frames++
			}
			enter(scan, none)
		case code >= 2 && code <= 0xBF, code == 0xC8:
			incorrect++
		}
	}
	switch header := []byte("\r\nContent-Type: image/jpeg\r\n"); {
	case incorrect*4+1 < frames && bytes.Contains(data[:min(len(data), 100+len(header))], header):
		return avformat.ProbeScoreExtension
	case incorrect == 0 && frames > 2:
		return avformat.ProbeScoreExtension / 2
	case incorrect*4+1 < frames, incorrect == 0 && frames > 0:
		return avformat.ProbeScoreExtension / 4
	}
	return 0
}
