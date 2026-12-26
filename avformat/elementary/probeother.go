// The examination of the start of files with less common video codecs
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

// Ported to Go from libavformat/avs2dec.c, avs3dec.c, cavsvideodec.c, diracdec.c, dnxhddec.c, mj2kdec.c and vc1dec.c in FFmpeg 9.1.

package elementary

import (
	"bytes"
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// These are the start codes of the AVS standards. The codes before the first one are slices.
const (
	avsSequence = 0xB0
	avsEnd      = 0xB1
	avsIntra    = 0xB3
	avsReserved = 0xB4
	avsInter    = 0xB6
	avsEdit     = 0xB7
)

// countAVS counts the sequences and the pictures in a file with AVS video.
//
// Parameters:
//   - data: the start of the file.
//   - profiles: the profiles that the decoder knows.
//
// The last result is false if the file has a different format.
func countAVS(data []byte, profiles ...byte) (sequences, pictures int, correct bool) {
	slice := byte(0)
	for code, rest := range codes(data) {
		if code >= avsSequence {
			slice = 0
		} else if code < slice {
			return 0, 0, false // The slices must be in order.
		} else {
			slice = code
		}
		switch {
		case code == avsSequence:
			sequences++
			if len(rest) == 0 || !slices.Contains(profiles, rest[0]) {
				return 0, 0, false
			}
		case code == avsIntra, code == avsInter:
			pictures++
		case code == avsReserved, code > avsEdit:
			return 0, 0, false
		}
	}
	return sequences, pictures, true
}

// probeCAVS is the Probe function for the first AVS standard.
//
// Parameters:
//   - data: the start of the file.
func probeCAVS(data []byte) int {
	if sequences, pictures, correct := countAVS(data, 0x20, 0x48); correct && sequences > 0 && sequences*9 <= pictures*10 {
		return aboveExtension
	}
	return 0
}

// probeAVS3 is the ProbeFile function for AVS3. The name of the file is necessary because the format is similar to AVS.
//
// Parameters:
//   - name: the name of the file.
//   - data: the start of the file.
func probeAVS3(name string, data []byte) int {
	sequences, pictures, correct := countAVS(data, 0x20, 0x22)
	if correct && sequences > 0 && pictures > 0 && avformat.HasExtension(name, "avs3") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// probeAVS2 is the Probe function for AVS2.
//
// Parameters:
//   - data: the start of the file.
func probeAVS2(data []byte) int {
	const leastHeader = 21 // The number of bytes between the first sequence header and the end of the next start code.
	if !bytes.HasPrefix(data, []byte{0, 0, 1, avsSequence}) {
		return 0
	}
	header, sequence, hasPicture := 0, -1, false
	for code, rest := range codes(data) {
		if code < avsSequence || code == avsReserved || code > avsEdit {
			continue
		}
		at := len(data) - len(rest)
		if sequence >= 0 && header == 0 {
			header = at - sequence
		}
		if code == avsEnd {
			break
		}
		switch code {
		case avsSequence:
			if len(rest) == 0 || rest[0]&^0x12 != 0x20 {
				return 0 // The profile is not known.
			}
			sequence = at
		case avsIntra, avsInter:
			hasPicture = true
		}
	}
	if header >= leastHeader && hasPicture {
		return aboveExtension + 1 // This is more than for the first AVS standard.
	}
	return 0
}

// probeDirac is the Probe function for Dirac.
//
// Parameters:
//   - data: the start of the file.
func probeDirac(data []byte) int {
	const signature, headerSize = "BBCD", 13
	if len(data) < headerSize || string(data[:4]) != signature {
		return 0
	}
	size := int64(binary.BigEndian.Uint32(data[5:])) // The position of the next unit.
	switch {
	case size < headerSize:
		return 0
	case size+headerSize > int64(len(data)):
		return avformat.ProbeScoreMax / 4
	case string(data[size:][:4]) != signature:
		return 0
	}
	return avformat.ProbeScoreMax
}

// probeDNxHD is the Probe function for DNxHD and DNxHR.
//
// Parameters:
//   - data: the start of the file.
func probeDNxHD(data []byte) int {
	const headerSize = 0x2C
	if len(data) < headerSize {
		return 0
	}
	order := binary.BigEndian
	size := order.Uint32(data) // The size of the header.
	isHD := size == 0x280 && (data[4] == 1 || data[4] == 2)
	isHR := size >= 0x280 && size <= 0x2170 && size%4 == 0 && data[4] == 3
	height, width, compression := order.Uint16(data[0x18:]), order.Uint16(data[0x1A:]), order.Uint32(data[0x28:])
	isKnown := compression >= 1235 && compression <= 1260 || compression >= 1270 && compression <= 1274
	if !isHD && !isHR || width == 0 || height == 0 || !isKnown {
		return 0
	}
	return avformat.ProbeScoreMax
}

// probeMJPEG2000 is the Probe function for a series of JPEG 2000 pictures.
//
// Parameters:
//   - data: the start of the file.
func probeMJPEG2000(data []byte) int {
	start := []byte{0xFF, 0x4F, 0xFF, 0x51}
	frames, invalid := 0, 0
	for i := bytes.Index(data, start); i >= 0 && i < len(data)-5; {
		if next := i + 4 + int(binary.BigEndian.Uint16(data[i+4:])); next < len(data) {
			if data[next] == 0xFF {
				frames++
			} else {
				invalid++
			}
		}
		more := bytes.Index(data[i+1:], start)
		if more < 0 {
			break
		}
		i += 1 + more
	}
	switch {
	case invalid*4+1 >= frames:
		return 0
	case invalid == 0 && frames > 2:
		return avformat.ProbeScoreExtension / 2
	}
	return avformat.ProbeScoreExtension / 4
}

// probeVC1 is the Probe function for VC-1.
//
// Parameters:
//   - data: the start of the file.
func probeVC1(data []byte) int {
	const (
		slice, field, frame, entryPoint, sequence = 0x0B, 0x0C, 0x0D, 0x0E, 0x0F // The start codes.

		lastLevel = 4
	)
	size := len(data)
	data = append(data[:size:size], make([]byte, 32)...)
	hasSequence, hasEntry := false, false
	frames, invalid := 0, 0
	for i := 0; i < size+5; i++ {
		code := binary.BigEndian.Uint32(data[i:])
		if code&^0x1F != 0x100 {
			continue
		}
		i += 4
		switch code & 0x1F {
		case sequence:
			// The header must have the advanced profile, a correct level and chroma with half of the size.
			if b := data[i]; b>>6 != 3 || b>>3&7 > lastLevel || b>>1&3 != 1 {
				hasSequence = false
				invalid++
				continue
			}
			hasSequence = true
			i += 6
		case entryPoint:
			if !hasSequence {
				invalid++
				continue
			}
			hasEntry = true
			i += 2
		case frame, field, slice:
			if hasSequence && hasEntry {
				frames++
			}
		}
	}
	switch {
	case frames > 1 && frames/2 > invalid:
		return avformat.ProbeScoreExtension/2 + 1
	case frames >= 1:
		return avformat.ProbeScoreExtension / 4
	}
	return 0
}
