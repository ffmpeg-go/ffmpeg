// The messages in the H.264 stream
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

// Ported to Go from encoder/set.c in x264 core 165, commit b35605ac.

package x264

import "bytes"

// These are the numbers that identify the data of a user in a message.
const (
	versionIdentifier  = "\xdc\x45\xe9\xbd\xe6\xd9\x48\xb7\x96\x2c\xd8\x20\xd9\x23\xee\xef"
	avcIntraIdentifier = "\xf7\x49\x3e\xb3\xd4\x00\x47\x96\x86\x86\xc9\x70\x7b\x64\x37\x2a"
)

// version is the text that identifies the encoder. Some decoders use the number of the version to select the correct behavior.
const version = "x264 - core 165 r3222 b35605a - H.264/MPEG-4 AVC codec - Copyleft 2003-2025 - " +
	"http://www.videolan.org/x264.html - options: "

// clockCounts has the number of time stamps for each structure of a picture.
var clockCounts = [10]int{0, 1, 1, 1, 2, 2, 3, 3, 2, 3}

// writeMessage writes a unit with a message. It returns the number of bytes.
//
// Parameters:
//   - kind: the type of the message.
//   - data: the message.
func (h *coder[P]) writeMessage(kind int, data []byte) int {
	h.units.begin(UnitMessage, priorityDisposable)
	h.units.message(kind, data)
	return h.units.end() + h.messageOverhead()
}

// writeFields writes a unit with a message that has fields of bits. It returns the number of bytes.
//
// Parameters:
//   - kind: the type of the message.
//   - write: writes the fields.
func (h *coder[P]) writeFields(kind int, write func(w *bitWriter)) int {
	var fields bitWriter
	write(&fields)
	h.units.begin(UnitMessage, priorityDisposable)
	h.units.messageBits(kind, &fields)
	return h.units.end() + h.messageOverhead()
}

// writeVersion writes the version and the settings of the encoder. It returns the number of bytes.
func (h *coder[P]) writeVersion() int {
	return h.writeMessage(messageUserData, []byte(versionIdentifier+version+h.param.text(false)+"\x00"))
}

// writeBufferingPeriod writes the delay before the decoder starts. It returns the number of bytes.
func (h *coder[P]) writeBufferingPeriod() int {
	return h.writeFields(messageBufferingPeriod, func(w *bitWriter) {
		w.unsigned(h.sps.id)
		if h.sps.hrdPresent {
			w.Bits(h.sps.hrd.initialDelayLength, uint32(h.initialDelay))
			w.Bits(h.sps.hrd.initialDelayLength, uint32(h.initialOffset))
		}
	})
}

// writeRecoveryPoint tells when the decoder has correct pictures if it starts here. It returns the number of bytes.
//
// Parameters:
//   - count: the number of pictures until then.
func (h *coder[P]) writeRecoveryPoint(count int) int {
	return h.writeFields(messageRecoveryPoint, func(w *bitWriter) {
		w.unsigned(count)
		w.Bits(4, 8) // The pictures are exact, no link is broken, and the groups of slices do not change.
	})
}

// writePictureTiming writes the times and the structure of the picture. It returns the number of bytes.
func (h *coder[P]) writePictureTiming() int {
	return h.writeFields(messagePictureTiming, func(w *bitWriter) {
		if h.sps.hrdPresent {
			w.Bits(h.sps.hrd.removalDelayLength, uint32(h.source.removalDelay-h.refreshOffset))
			w.Bits(h.sps.hrd.outputDelayLength, uint32(h.source.outputDelay))
		}
		if h.sps.structurePresent {
			w.Bits(4, uint32(h.source.structure-1))
			w.Bits(clockCounts[h.source.structure], 0)
		}
	})
}

// writeFramePacking tells how the pictures contain the two views of a stereoscopic video. It returns the number of bytes.
func (h *coder[P]) writeFramePacking() int {
	kind := h.param.FramePacking
	return h.writeFields(messageFramePacking, func(w *bitWriter) {
		const checkerboard, notStereoscopic, alternating = 0, 6, 5
		w.unsigned(0)
		w.Flag(false)
		w.Bits(7, uint32(kind))
		w.Flag(kind == checkerboard)
		w.Bits(6, uint32(toInt(kind != notStereoscopic)))
		w.Bits(3, 0)
		w.Flag(kind == alternating && h.source.index&1 == 0)
		w.Bits(2, 0)
		if kind != checkerboard && kind != alternating {
			w.Bits(16, 0) // The positions in the grid.
		}
		w.Bits(8, 0)
		w.unsigned(toInt(kind != alternating))
		w.Flag(false)
	})
}

// writeColorMessages writes the messages about the screen and the light. It returns the number of bytes.
func (h *coder[P]) writeColorMessages() (size int) {
	if m := &h.param.MasteringDisplay; m.Present {
		size += h.writeFields(messageMasteringDisplay, func(w *bitWriter) {
			for _, v := range [8]int{m.GreenX, m.GreenY, m.BlueX, m.BlueY, m.RedX, m.RedY, m.WhiteX, m.WhiteY} {
				w.Bits(16, uint32(v))
			}
			w.Bits(32, uint32(m.LuminanceMax))
			w.Bits(32, uint32(m.LuminanceMin))
		})
	}
	if c := &h.param.ContentLight; c.Present {
		size += h.writeFields(messageContentLight, func(w *bitWriter) {
			w.Bits(16, uint32(c.MaxContentLevel))
			w.Bits(16, uint32(c.MaxAverage))
		})
	}
	if transfer := h.param.AlternativeTransfer; transfer != 2 {
		size += h.writeMessage(messageAlternativeTransfer, []byte{byte(transfer)})
	}
	return size
}

// writeMarkingRepetition writes the removals of the reference pictures from a picture before again. It returns the number of
// bytes.
func (h *coder[P]) writeMarkingRepetition() int {
	old := h.headerBackup
	return h.writeFields(messageMarkingRepetition, func(w *bitWriter) {
		w.Flag(false)
		w.unsigned(old.number)
		if !h.sps.progressive {
			w.Flag(false)
		}
		old.writeRemovals(w)
	})
}

// writeFiller writes a unit without information. It returns the number of bytes.
//
// Parameters:
//   - count: the number of bytes in the unit.
func (h *coder[P]) writeFiller(count int) int {
	h.units.begin(UnitFiller, priorityDisposable)
	h.units.Append(bytes.Repeat([]byte{0xff}, count))
	h.units.trail()
	return h.units.end() + unitOverhead
}

// writeAVCIntraMessages writes the units that a decoder for the AVC-Intra format expects. It returns the number of bytes.
func (h *coder[P]) writeAVCIntraMessages() int {
	size := h.writeFiller(0)
	identified := func(length int, name string) []byte {
		data := bytes.Repeat([]byte{0xff}, length)
		copy(data, avcIntraIdentifier)
		copy(data[16:], name)
		return data
	}
	data := identified(497, "UMID")
	for _, i := range [16]int{22, 23, 25, 26, 30, 31, 33, 34, 62, 63, 65, 66, 70, 71, 73, 74} {
		data[i] = 0
	}
	data[20], data[28], data[36], data[41], data[60], data[68] = 0x13, 0x14, 0x60, 0x22, 0x62, 0x63
	size += h.writeMessage(messageUserData, data)

	length, total := 2900, 9*512
	if h.param.Height == 1080 {
		length, total = 5780, 17*512
	}
	h.writeMessage(messageUserData, identified(length, "VANC"))
	last := &h.units.list[len(h.units.list)-1]
	last.Padding = total - len(last.Data) - h.messageOverhead()
	return size + total
}
