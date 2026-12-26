// Random units of LCEVC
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

package cbstest

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/lcevc"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
)

// LCEVC makes units with random blocks. Each packet has one unit.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of packets.
//   - extended: true if the profile and the level can have more elements. FFmpeg does not write these elements correctly.
func LCEVC(tb testing.TB, seed uint64, count int, extended bool) (packets [][]cbs.Unit) {
	const (
		mostBytes = 80 // The largest configuration has 51 bytes.
		mostKind  = 8  // This number and the number before it are unknown types.
		mostData  = 10 // The number of bytes after the elements of the encoded data, without the last byte.
		mostMore  = 4  // The number of blocks after the necessary ones.
	)
	g := NewGenerator(tb, avcodec.LCEVC, seed)
	block := func(kind int) []byte {
		data := g.bytes(mostBytes)
		switch kind {
		case lcevc.Filler:
			for i := range data {
				data[i] = 0xAA
			}
		case lcevc.AdditionalInfo:
			data[0] = byte(g.number(0, 2))
			if len(data) > 1 && data[0] == lcevc.InfoMessage {
				data[1] = byte(g.number(1, 6))
			}
		}
		data[len(data)-1] |= 1 // An end marker.
		return append([]byte{7<<5 | byte(kind), byte(len(data))}, data...)
	}
	for i := range count {
		kinds := []int{lcevc.PictureConfig, lcevc.EncodedData}
		unit := nal.LCEVCSlice
		if i == 0 || g.flag() {
			kinds = []int{lcevc.SequenceConfig, lcevc.GlobalConfig, lcevc.PictureConfig, lcevc.EncodedData}
			unit = nal.LCEVCKeySlice
		}
		necessary := len(kinds)
		for range g.number(0, mostMore) {
			kinds = append(kinds, g.number(0, mostKind))
		}
		begin := func() ([]byte, int) {
			data := []byte{0x40 | byte(unit)<<1, 0xFF}
			for _, kind := range kinds {
				data = append(data, block(kind)...)
			}
			return append(data, 0x80), 0
		}
		packets = append(packets, []cbs.Unit{g.AnyUnit(tb, int(unit), begin, func(u *cbs.Unit) bool {
			h := u.Content.(*lcevc.RawUnit)
			for _, b := range h.Blocks {
				switch p := b.Payload.(type) {
				case *lcevc.RawEncodedData:
					p.Data = append(p.Data[:min(len(p.Data), mostData)], 1)
				case *lcevc.RawSequenceConfig:
					if !extended {
						p.ProfileIDC, p.LevelIDC = g.number(0, 14), g.number(0, 14)
					}
				}
			}
			return len(h.Blocks) >= necessary
		})})
	}
	return packets
}
